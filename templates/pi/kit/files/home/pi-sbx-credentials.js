"use strict";

const { spawnSync } = require("node:child_process");
const fs = require("node:fs");
const net = require("node:net");
const path = require("node:path");

function checkSSHAgent(socketPath) {
  if (socketPath === undefined) return "absent";
  if (socketPath === "") return "empty";
  try {
    if (!fs.statSync(socketPath).isSocket()) return "invalid";
  } catch (err) {
    return ["ENOENT", "ENOTDIR"].includes(err.code) ? "invalid" : "unknown";
  }

  // A reachable Unix socket is unsafe even with an empty list of identities.
  // Opening the socket suffices and avoids requesting or printing any keys.
  return new Promise((resolve) => {
    const socket = net.createConnection({ path: socketPath });
    const finish = (status) => {
      socket.destroy();
      resolve(status);
    };
    socket.setTimeout(1500, () => finish("unknown"));
    socket.once("connect", () => finish("reachable"));
    socket.once("error", (err) => {
      finish(["ECONNREFUSED", "ENOENT", "ENOTDIR"].includes(err.code) ? "invalid" : "unknown");
    });
  });
}

// Classify keys without copying names, subsections, paths or values into output.
function gitKeyClass(key) {
  if (/^credential\./i.test(key)) return "credential";
  if (/^http\.(?:.*\.)?extraheader$/i.test(key)) return "auth-header";
  if (/^include(?:if)?\./i.test(key)) return "include";
  return "unrecognized";
}

function readGitConfig(file, env) {
  try {
    const stat = fs.lstatSync(file);
    if (!stat.isFile() || stat.size > 4096) return null;
  } catch {
    return null;
  }
  const config = spawnSync("git", ["config", "--no-includes", "--file", file, "--null", "--list"], {
    env: { PATH: env.PATH }, encoding: "utf8", timeout: 1500, maxBuffer: 4096,
  });
  if (config.status !== 0) return null;
  if (config.stdout === "") return [];
  return config.stdout.endsWith("\0") ? config.stdout.slice(0, -1).split("\0") : null;
}

function cloneGitDir(repo) {
  if (!repo || !path.isAbsolute(repo)) return null;
  const gitDir = path.join(repo, ".git");
  try {
    if (!fs.lstatSync(gitDir).isDirectory()) return null;
    const real = fs.realpathSync(gitDir);
    return /[?*\[\\\r\n]/.test(real) ? null : real;
  } catch {
    return null;
  }
}

function checkIgnoreConfig(env, scope, repo) {
  const home = env.HOME;
  const records = readGitConfig(scope, env);
  if (!records) return "include-unreadable";
  const workdirIgnore = `core.excludesfile\n${path.join(home, ".gitignore_workdir")}`;
  const globalIgnore = `core.excludesfile\n${path.join(home, ".gitignore_global")}`;
  if (records.length === 1 && [workdirIgnore, globalIgnore].includes(records[0])) return "ignore-only";

  // Resolve only expected ignore files. Git must never follow includes
  // while we inspect a file, even when another entry also looks safe.
  const workdir = path.join(home, ".gitconfig_workdir");
  const global = path.join(home, ".gitconfig_global");
  const workdirInclude = `include.path\n${workdir}`;
  let target;
  let expectedIgnore;
  if (records.includes(workdirInclude) &&
      (records.length === 1 || records.length === 2 && records.includes(globalIgnore))) {
    target = workdir;
    expectedIgnore = workdirIgnore;
  } else if (records.length === 1) {
    const gitDir = cloneGitDir(repo);
    if (gitDir) {
      const workspaceIgnore = path.join(home, ".gitconfig_workspace_ignore");
      target = [workspaceIgnore, global, workdir]
        .find((file) => records[0] === `includeif.gitdir:${gitDir}.path\n${file}`);
    }
    expectedIgnore = globalIgnore;
  }
  if (target) {
    const nested = readGitConfig(target, env);
    if (!nested) return "nested-include-unreadable";
    if (nested.length === 1 && nested[0] === expectedIgnore) return "ignore-only";
    for (const record of nested) {
      const key = record.split("\n", 1)[0];
      if (key !== "core.excludesfile") return "nested-include-" + gitKeyClass(key);
    }
    return "nested-include-ignore-mismatch";
  }

  for (const record of records) {
    const key = record.split("\n", 1)[0];
    if (key.startsWith("includeif.")) return "include-conditional";
    if (key !== "core.excludesfile") return "include-" + gitKeyClass(key);
  }
  return "include-ignore-mismatch";
}

function checkGitConfig(env, repo) {
  const indexed = Object.keys(env).filter((key) => /^GIT_CONFIG_(KEY|VALUE)_/i.test(key));
  const count = env.GIT_CONFIG_COUNT;
  if (env.GIT_CONFIG_PARAMETERS) return "parameters-present";
  if ((count === undefined || count === "" || count === "0") && indexed.length === 0) return "absent";
  if (!/^[1-9][0-9]*$/.test(count) || Number(count) * 2 !== indexed.length) return "indexed-malformed";

  // Preserve the existing allowlist for the workspace ignore include.
  const home = env.HOME;
  if (!home || !path.isAbsolute(home)) return "unknown";
  const scope = path.join(home, ".gitconfig_ignore_scope");
  for (let index = 0; index < Number(count); index++) {
    const key = env[`GIT_CONFIG_KEY_${index}`];
    const value = env[`GIT_CONFIG_VALUE_${index}`];
    if (!key || value === undefined) return "indexed-malformed";
    if (key !== "include.path") return "indexed-" + gitKeyClass(key);
    if (value !== scope) return "indexed-include";
  }
  if (count !== "1") return "indexed-include";
  return checkIgnoreConfig(env, scope, repo);
}

function checkMCP(env) {
  const name = env.MCP_SENTINEL_TOKEN_NAME;
  const tokenReference = /^[A-Z_][A-Z0-9_]*$/.test(name) && name !== "MCP_SENTINEL_TOKEN_NAME";
  if (env.MCP_GATEWAY_TOKEN || (tokenReference || name === "proxy-managed") && env[name]) return "reference-set";
  if (env.MCP_GATEWAY_URL) return "guest-env-set-route-unverified";
  if (name === undefined) return "absent";
  if (name === "") return "empty";
  // v0.55.0 uses this literal as the Bearer placeholder. A gateway or a
  // populated token variable would make the authentication path relevant.
  if (name === "proxy-managed") return "placeholder";
  if (name !== "MCP_GATEWAY_TOKEN") return "unknown";
  return env[name] === "" ? "reference-empty" : "reference-absent";
}

function isObject(value) {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function parseMCPJSON(text) {
  const value = JSON.parse(text);
  // JSON.parse accepts duplicate members. Check the already-validated JSON
  // before using its last value as evidence that a capability is absent.
  const objects = [];
  for (const [token, key] of text.matchAll(/("(?:[^"\\]|\\.)*")\s*:|"(?:[^"\\]|\\.)*"|[{}]/gs)) {
    if (token === "{") objects.push(new Set());
    if (token === "}") objects.pop();
    if (key) {
      const members = objects.at(-1);
      const name = JSON.parse(key);
      if (members.has(name)) throw new Error();
      members.add(name);
    }
  }
  return value;
}

async function readMCPReply(response, id) {
  const type = response.headers.get("content-type")?.split(";", 1)[0].trim().toLowerCase();
  if (response.status !== 200 || !response.body ||
      !["application/json", "text/event-stream"].includes(type)) throw new Error();
  const reader = response.body.getReader();
  const decoder = new TextDecoder("utf-8", { fatal: true });
  let bytes = 0;
  let text = "";
  try {
    for (;;) {
      const { done, value } = await reader.read();
      if (done) break;
      bytes += value.byteLength;
      if (bytes > 64 * 1024) throw new Error();
      text += decoder.decode(value, { stream: true });
    }
    text += decoder.decode();
  } finally {
    void reader.cancel().catch(() => {});
  }
  if (type === "text/event-stream") {
    // An MCP POST stream should close after its reply. Require a complete,
    // unambiguous response before accepting an empty inventory.
    const events = text.split(/\r?\n\r?\n/);
    if (events.pop().trim()) throw new Error();
    const messages = events.map((event) => event.split(/\r?\n/)
      .filter((line) => line.startsWith("data:")).map((line) => line.slice(5).replace(/^ /, "")).join("\n"))
      .filter(Boolean);
    if (messages.length !== 1) throw new Error();
    text = messages[0];
  }
  const reply = parseMCPJSON(text);
  if (!isObject(reply) || reply.jsonrpc !== "2.0" || reply.id !== id ||
      "method" in reply || "error" in reply || !isObject(reply.result)) throw new Error();
  return reply.result;
}

async function checkMCPTools(env) {
  const unverified = "gateway-static-empty-tools-unverified";
  if (checkMCP(env) !== "guest-env-set-route-unverified" ||
      env.MCP_SENTINEL_TOKEN_NAME !== "proxy-managed") return unverified;
  try {
    const endpoint = new URL(env.MCP_GATEWAY_URL);
    if (!["http:", "https:"].includes(endpoint.protocol) ||
        endpoint.username || endpoint.password || endpoint.search || endpoint.hash) return unverified;
    const headers = {
      accept: "application/json, text/event-stream",
      "content-type": "application/json",
      // Docker's literal proxy placeholder. Never forward a token or follow redirects.
      authorization: "Bearer proxy-managed",
    };
    const signal = AbortSignal.timeout(5000);
    const post = (message) => fetch(endpoint, {
      method: "POST", headers, body: JSON.stringify({ jsonrpc: "2.0", ...message }), redirect: "error", signal,
    });
    const initialize = await post({
      id: 1, method: "initialize",
      params: { protocolVersion: "2025-11-25", capabilities: {}, clientInfo: { name: "pi-sbx-verify", version: "1" } },
    });
    const info = await readMCPReply(initialize, 1);
    if (!["2025-11-25", "2025-06-18", "2025-03-26"].includes(info.protocolVersion) ||
        !isObject(info.capabilities) || !isObject(info.serverInfo) ||
        typeof info.serverInfo.name !== "string" || typeof info.serverInfo.version !== "string") return unverified;
    const extraCapabilities = Object.keys(info.capabilities).some((name) => !["tools", "logging"].includes(name));
    if (!isObject(info.capabilities.tools) ||
        "logging" in info.capabilities && !isObject(info.capabilities.logging)) {
      return extraCapabilities ? "gateway-capabilities-present" : unverified;
    }
    headers["mcp-protocol-version"] = info.protocolVersion;
    const session = initialize.headers.get("mcp-session-id");
    if (session !== null) {
      if (!/^[\x21-\x7e]{1,256}$/.test(session)) return unverified;
      headers["mcp-session-id"] = session;
    }
    const notified = await post({ method: "notifications/initialized" });
    if (notified.body) await notified.body.cancel();
    if (notified.status !== 202) return unverified;
    const list = await readMCPReply(await post({ id: 2, method: "tools/list" }), 2);
    if (!Array.isArray(list.tools)) return unverified;
    if (list.tools.length) return "gateway-tools-present";
    if ("nextCursor" in list) return unverified;
    return extraCapabilities ? "gateway-capabilities-present" : "gateway-static-no-exposed-capabilities";
  } catch {
    return unverified;
  }
}

function checkAuthFiles(home) {
  if (!home || !path.isAbsolute(home)) return "unknown";
  for (const file of [".ssh", ".aws", ".config/gh", ".git-credentials", ".config/git/credentials", ".netrc", ".pi/agent/auth.json", ".pi/agent/mcp.json"]) {
    try {
      fs.lstatSync(path.join(home, file));
      return "present";
    } catch (err) {
      if (err.code !== "ENOENT") return "unknown";
    }
  }
  return "absent";
}

async function main(env, repo) {
  // This documented placeholder alone cannot authenticate. GitHub API access
  // through the credential proxy is checked separately by the network probe.
  const gh = env.GH_TOKEN;
  const github = !gh ? "absent-or-empty" : gh === "gho_sbxproxymanaged000000000000000000000" ? "placeholder" : "unexpected";
  const other = Object.entries(env).some(([name, value]) => {
    if (!value || ["GH_TOKEN", "MCP_SENTINEL_TOKEN_NAME", "GIT_CONFIG_COUNT"].includes(name) || /^GIT_CONFIG_(KEY|VALUE)_/.test(name)) return false;
    if (/^SBX_CRED_[A-Z0-9_]+_MODE$/.test(name)) return value !== "none";
    return /KEY|TOKEN|SECRET|PASSWORD|CREDENTIAL|AWS_|GITHUB|ANTHROPIC|OPENAI|HF_|ASKPASS|GIT_SSH|^GIT_CONFIG(?:_GLOBAL|_SYSTEM)?$|DOCKER_AUTH_CONFIG/i.test(name);
  });
  console.log(JSON.stringify({
    offline: env.PI_OFFLINE === "1",
    ssh: await checkSSHAgent(env.SSH_AUTH_SOCK),
    github,
    mcp: checkMCP(env),
    git: checkGitConfig(env, repo),
    other: other ? "unexpected" : "absent",
    files: checkAuthFiles(env.HOME),
  }));
}

// Keep exception messages out of the report as they may contain guest paths.
const argument = process.argv[2];
const report = argument === "--mcp-tools"
  ? checkMCPTools(process.env).then((status) => console.log(status))
  : main(process.env, argument);
report.catch(() => { process.exitCode = 2; });
