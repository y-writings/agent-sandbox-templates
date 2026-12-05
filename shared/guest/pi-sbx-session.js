"use strict";

const { spawn } = require("node:child_process");
const fs = require("node:fs");
const http = require("node:http");
const net = require("node:net");
const os = require("node:os");
const path = require("node:path");

const home = "/home/agent";
const socketPath = "/run/pi-sbx/lmstudio.sock";
const localPort = 1234;

function run(command, args) {
  return new Promise((resolve, reject) => {
    const child = spawn(command, args, { stdio: "inherit" });
    child.once("error", reject);
    child.once("exit", (code, signal) => resolve(code ?? 128 + os.constants.signals[signal]));
  });
}

function listen(server, ...args) {
  return new Promise((resolve, reject) => {
    server.once("error", reject);
    server.listen(...args, resolve);
  });
}

function relay(port) {
  return http.createServer((req, res) => {
    const models = ["GET", "HEAD"].includes(req.method) && req.url === "/v1/models";
    const chat = req.method === "POST" && req.url === "/v1/chat/completions";
    if (!models && !chat) {
      res.writeHead(403, { "content-type": "text/plain" }).end("Denied by pi-sbx LM Studio relay\n");
      return;
    }

    // Construct a fresh request. Client headers, authority, and redirects
    // never change the destination or acquire Docker proxy credentials.
    const upstream = http.request({
      hostname: "host.docker.internal", port, path: req.url, method: req.method,
      headers: chat ? { "content-type": "application/json" } : undefined,
    }, (reply) => {
      const type = reply.headers["content-type"];
      reply.on("error", () => res.destroy());
      res.writeHead(reply.statusCode, type ? { "content-type": type } : {});
      reply.pipe(res);
    });
    upstream.setTimeout(300_000, () => upstream.destroy());
    upstream.on("error", () => {
      if (res.headersSent) res.destroy();
      else res.writeHead(502).end();
    });
    res.once("close", () => upstream.destroy());
    req.on("error", () => upstream.destroy());
    if (chat) req.pipe(upstream);
    else {
      req.resume();
      upstream.end();
    }
  });
}

function within(parent, child) {
  return child === parent || child.startsWith(parent + "/");
}

function workspaceBinds(repo, mounts) {
  if (!Array.isArray(mounts)) throw new Error("expected a list of external mounts");
  const targets = [];
  const args = [];
  for (const { target, mode } of mounts) {
    if (typeof target !== "string" || !target.startsWith("/mnt/") ||
        target.split("/").slice(1).some((part) => !part || part === "." || part === "..") ||
        /[:\p{Cc}]/u.test(target) || (mode !== "ro" && mode !== "rw") ||
        [repo, ...targets].some((dir) => within(dir, target) || within(target, dir))) {
      throw new Error(`invalid external mount at ${JSON.stringify(target)}`);
    }
    if (!fs.lstatSync(target, { throwIfNoEntry: false })?.isDirectory() || fs.realpathSync(target) !== target) {
      throw new Error(`external mount is not a directory at ${JSON.stringify(target)}`);
    }
    targets.push(target);
    args.push(mode === "ro" ? "--ro-bind" : "--bind", target, target);
  }
  return args;
}

function inside(repo, directory, mounts, command) {
  // Never let a workspace bind replace system binaries or a private mount.
  const system = ["/usr", "/etc", "/opt", "/bin", "/sbin", "/lib", "/lib64"];
  const reserved = [...system, "/run", "/proc", "/dev", "/sys"];
  if (!path.isAbsolute(repo) || repo === "/" || fs.realpathSync(repo) !== repo ||
      !fs.lstatSync(path.join(repo, ".git")).isDirectory() ||
      reserved.some((dir) => within(repo, dir) || within(dir, repo)) ||
      within(repo, home) || within(directory, repo) || within(repo, directory)) {
    throw new Error("unsupported clone path for the network namespace");
  }
  if (process.getuid() !== 1000 || process.env.HOME !== home) {
    throw new Error("expected the unprivileged sandbox agent");
  }

  const args = [
    "--unshare-user", "--unshare-net", "--unshare-pid", "--unshare-ipc", "--unshare-uts",
    "--disable-userns", "--new-session", "--die-with-parent", "--cap-drop", "ALL",
  ];
  for (const dir of system) {
    const info = fs.lstatSync(dir, { throwIfNoEntry: false });
    if (info?.isSymbolicLink()) args.push("--symlink", fs.readlinkSync(dir), dir);
    else if (info?.isDirectory()) args.push("--ro-bind", dir, dir);
  }
  args.push(
    "--dev", "/dev", "--proc", "/proc", "--tmpfs", "/tmp", "--dir", "/var/tmp",
    "--bind", home, home, "--bind", repo, repo,
    "--ro-bind", "/run/sandbox/source", "/run/sandbox/source",
    "--ro-bind", path.join(directory, "lmstudio.sock"), socketPath,
    ...workspaceBinds(repo, mounts),
    "--chdir", repo, "--clearenv",
  );
  for (const [key, value] of Object.entries(process.env)) {
    if (["HOME", "USER", "LOGNAME", "SHELL", "PATH", "LANG", "LC_ALL", "TERM", "COLORTERM",
      "PI_OFFLINE", "PI_TELEMETRY", "PI_SKIP_VERSION_CHECK", "GIT_CONFIG_COUNT"].includes(key) ||
      /^GIT_CONFIG_(KEY|VALUE)_[0-9]+$/.test(key)) {
      args.push("--setenv", key, value);
    }
  }
  args.push("--", "/usr/bin/node", __filename, "--inside", fs.readlinkSync("/proc/self/ns/net"), ...command);
  return args;
}

async function runInside(outerNet, command) {
  const devices = Object.keys(os.networkInterfaces());
  const status = fs.readFileSync("/proc/self/status", "utf8");
  if (fs.readlinkSync("/proc/self/ns/net") === outerNet ||
      devices.length !== 1 || devices[0] !== "lo" ||
      !/^NoNewPrivs:\s+1$/m.test(status) || !/^CapEff:\s+0+$/m.test(status)) {
    throw new Error("could not establish an unprivileged loopback-only network namespace");
  }
  const clients = new Set();
  const bridge = net.createServer((client) => {
    clients.add(client);
    const upstream = net.createConnection(socketPath);
    client.on("error", () => upstream.destroy());
    upstream.on("error", () => client.destroy());
    client.once("close", () => {
      clients.delete(client);
      upstream.destroy();
    });
    upstream.once("close", () => client.destroy());
    client.pipe(upstream).pipe(client);
  });
  await listen(bridge, localPort, "127.0.0.1");
  try {
    return await run(command[0], command.slice(1));
  } finally {
    bridge.close();
    for (const client of clients) client.destroy();
  }
}

async function main([port, repo, ...command]) {
  if (port === "--inside") return runInside(repo, command);
  let mounts = [];
  if (command[0] === "--mounts") {
    mounts = JSON.parse(command[1]);
    command = command.slice(2);
  }
  if (!/^[1-9][0-9]{0,4}$/.test(port) || Number(port) > 65535 || !command.length) {
    throw new Error("invalid session arguments");
  }
  const directory = fs.mkdtempSync("/tmp/pi-sbx-");
  const server = relay(Number(port));
  try {
    await listen(server, path.join(directory, "lmstudio.sock"));
    return await run("/usr/bin/bwrap", inside(repo, directory, mounts, command));
  } finally {
    server.close();
    server.closeAllConnections();
    fs.rmSync(directory, { recursive: true, force: true });
  }
}

if (require.main === module) {
  main(process.argv.slice(2)).then((code) => {
    process.exitCode = code;
  }).catch((error) => {
    console.error("pi-sbx session:", error.message);
    process.exitCode = 1;
  });
}

module.exports = { relay, workspaceBinds };
