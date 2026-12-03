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

function checkGitConfig(env) {
  const indexed = Object.keys(env).filter((key) => /^GIT_CONFIG_(KEY|VALUE)_/i.test(key));
  const count = env.GIT_CONFIG_COUNT;
  if (env.GIT_CONFIG_PARAMETERS) return "parameters-present";
  if ((count === undefined || count === "" || count === "0") && indexed.length === 0) return "absent";
  if (!/^[1-9][0-9]*$/.test(count) || Number(count) * 2 !== indexed.length) return "indexed-malformed";

  // sbx v0.55.0 injects this include to configure workspace ignore handling.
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
  try {
    if (!fs.lstatSync(scope).isFile()) return "include-unreadable";
  } catch {
    return "include-unreadable";
  }
  const config = spawnSync("git", ["config", "--no-includes", "--file", scope, "--null", "--list"], {
    env: { PATH: env.PATH }, encoding: "utf8", timeout: 1500, maxBuffer: 4096,
  });
  if (config.status !== 0) return "include-unreadable";
  for (const ignore of [".gitignore_workdir", ".gitignore_global"]) {
    if (config.stdout === `core.excludesfile\n${path.join(home, ignore)}\0`) return "ignore-only";
  }
  for (const record of config.stdout.split("\0")) {
    if (!record) continue;
    const key = record.split("\n", 1)[0];
    if (key !== "core.excludesfile") return "include-" + gitKeyClass(key);
  }
  return "include-ignore-mismatch";
}

function checkMCP(env) {
  const name = env.MCP_SENTINEL_TOKEN_NAME;
  if (name === undefined) return "absent";
  if (name === "") return "empty";
  // v0.55.0 uses this literal as the Bearer placeholder. A gateway or a
  // populated token variable would make the authentication path relevant.
  if (name === "proxy-managed") return env[name] || env.MCP_GATEWAY_TOKEN ? "reference-set" : "placeholder";
  if (name === "MCP_SENTINEL_TOKEN_NAME" || !/^[A-Z_][A-Z0-9_]*$/.test(name)) return "unknown";
  if (env[name]) return "reference-set";
  if (name !== "MCP_GATEWAY_TOKEN") return "unknown";
  return env[name] === "" ? "reference-empty" : "reference-absent";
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

async function main(env) {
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
    gateway: env.MCP_GATEWAY_URL ? "guest-env-set-route-unverified" : "guest-env-unset-or-empty-route-unverified",
    git: checkGitConfig(env),
    other: other ? "unexpected" : "absent",
    files: checkAuthFiles(env.HOME),
  }));
}

// Keep exception messages out of the report as they may contain guest paths.
main(process.env).catch(() => { process.exitCode = 2; });
