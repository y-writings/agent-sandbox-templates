<!-- markdownlint-configure-file { "MD013": { "tables": false } } -->

# Sandbox templates

pi を Docker Sandboxes (`sbx`) の中で動かし、到達先はホストの LM Studio
（OpenAI 互換の `/v1`、既定ポート 1234）だけにする。秘密情報はこの git ツリーに
置かない。初期設定は `pi-sbx setup` だけで、他のコマンドは自動では行わない。

This repository holds sandbox templates for coding agents. The only template
that runs today is pi. It starts the pi coding agent inside a Docker Sandboxes
microVM and lets that VM talk only to LM Studio on the host. Model ids, repo
paths, and credentials are local config, not files in git.

Run `pi-sbx verify` on the Mac Studio for microVM acceptance. The original
template's Linux verification is recorded in
[templates/pi/evidence/linux-vm.txt](templates/pi/evidence/linux-vm.txt).

## Quickstart

Build with Go 1.25 or later from the repository root.

```bash
go install ./cmd/pi-sbx
```

Add the Go binary directory to `PATH` (`$GOBIN` or `$(go env GOPATH)/bin`).
The binary embeds the kit and policy. It runs on macOS and Linux with `sbx`
and `git` on `PATH`. If you used the Bash version, point the old `pi-sbx`
symlink at the installed binary. You can keep your existing
config, verification stamp, and sandbox records.

With LM Studio serving on `127.0.0.1:1234` on the host, run:

```bash
pi-sbx setup
# edit ~/.config/pi-sbx/config.env: repo, context_window, max_tokens
pi-sbx build
pi-sbx verify
pi-sbx run --name task-a
pi-sbx collect task-a
pi-sbx rm task-a --preserve
```

`pi-sbx` with no arguments is `run`. Until `setup` has written its stamp,
every other command exits and tells you to run `pi-sbx setup`. `run` also
refuses to start pi until `verify` has passed for this `sbx` version, image
digest, port, and policy file.

`repo` is the git checkout the agent clones. Keep secrets, inputs, outputs,
and model files in a sibling directory, for example `~/work/imggen` as the
checkout and `~/work/imggen-data` for everything else. The sibling is not
mounted.

## Layout

```text
cmd/pi-sbx/                CLI entry point
internal/pisbx/            setup, policy, guard, lifecycle, verify, update
shared/policies/           the only network rules
templates/pi/              schemaVersion 2 kit, digest pin, probe
templates/opencode/        stub
templates/codex/           stub
templates/claude-code/     stub
config.env.example         keys the local file may set
```

`~/.config/pi-sbx/` (or `$PI_SBX_HOME`) holds `config.env`, the rendered kit,
per-sandbox records, the optional replacement digest, and `verified.stamp`.
None of that is committed.

## Commands

<!-- prettier-ignore -->
| Command | What it does |
| --- | --- |
| `pi-sbx setup` | Signs in must already have succeeded. Sets the host switches below, initializes deny-all if no preset exists, and may record `model_id` when `/v1/models` lists one id. |
| `pi-sbx setup --check` | Reads the switches and the preset. Changes nothing. |
| `pi-sbx setup --set-preset deny-all` | If the preset is not deny-all, runs `sbx policy reset --force` and then `sbx policy init deny-all`. Reset deletes every local rule and stops running sandboxes. |
| `pi-sbx build` | Renders the kit under `~/.config/pi-sbx/kit` and runs `sbx kit validate --offline`. No sandbox. |
| `pi-sbx verify [--keep]` | Probes a throwaway clone-mode sandbox and writes the stamp after every check passes. `--keep` keeps the verification files and any sandbox left after an early failure. |
| `pi-sbx` / `pi-sbx run --name NAME` | Fresh sandbox. Refuses a name that already exists. |
| `pi-sbx attach NAME` | Reuses a sandbox this tool created in clone mode, after checking policy again. Refuses when that sandbox was created for a different LM Studio port. |
| `pi-sbx collect NAME` | `git fetch` only, then commits, diffs, and paths that can run on the host. |
| `pi-sbx stop NAME` | Stops the VM. Commits stay. |
| `pi-sbx rm NAME` | Refuses while uncollected commits or a dirty tree exist. |
| `pi-sbx rm NAME --preserve` | Creates `preserve/<name>/<branch>` on the host, then removes the sandbox. |
| `pi-sbx rm NAME --discard` | Removes the sandbox anyway. |
| `pi-sbx update` | Records the current `docker.io/sbx/pi-image:latest` index digest locally and deletes the stamp. Does not edit git and does not start a VM. |
| `pi-sbx ls` | `sbx ls` plus this tool's records. |

## Config

`config.env` is parsed as `key=value`. It is not sourced. Unknown keys are an
error, so the file cannot add hosts, mounts, published ports, or a direct-mode
switch. Allowed keys are `repo`, `lmstudio_port` (default 1234), `model_id`,
`context_window`, `max_tokens`, `cpus` (1–32, not 0), and `memory` (`512m`
through `32g`). `context_window` and `max_tokens` have no default: set them to
the context you loaded in LM Studio.

## What setup changes

These `sbx settings` apply to every local sandbox, not only pi. `setup` prints
each effect and then sets it. A daemon restart follows, which drops existing
sandbox proxy connections.

<!-- prettier-ignore -->
| Setting | Value | Effect on other sandboxes |
| --- | --- | --- |
| `ssh.agentForwardingEnabled` | false | They cannot ask the host SSH agent, including 1Password, to sign. |
| `browser.enabled` | false | They cannot open a host browser, including localhost OAuth. |
| `skills.defaultMode` | off | New sandboxes do not mount the shared skills store. Ones already created keep their mount. `create` also passes `--skills off`. |
| `model.server.enabled` | false | Bundled llmman does not start and does not download a runtime. `sbx run --model` stops working, except `--provider ollama`. |
| `telemetry.disabled` | true | CLI and daemon telemetry stay off. |
| `diagnostics.autoUpload` | no | No automatic diagnostic upload and no consent prompt. |
| `clipboard.imagePaste` | false | They cannot read host clipboard images. |
| `clipboard.textCopy` | false | They cannot write the host clipboard. |
| `clone.legacyTcpRemote` | false | Clone-mode fetch stays on the user-only daemon socket. `true` would expose the repo to other local accounts. |
| `feature.udp-egress` | stays off | Outbound UDP stays blocked. |

`sandbox.fuse` is left alone. Turning it off would drop `/dev/fuse` for every
new sandbox. `kit.allowedSources` is left alone.

deny-all is global. It removes the balanced baseline (GitHub, package
registries, model APIs) for every sandbox on the machine. Kit rules still
apply on top of the preset; this kit adds none. The LM Studio allows are
scoped with `--sandbox`, and sbx drops those rules when the sandbox is
removed. Other sandboxes do not gain LM Studio.

If a preset already exists and is not deny-all, setup stops. Re-run with
`--set-preset deny-all` only when deleting every local rule is acceptable.

## Threat model

Protected when verify has passed and you have not approved an `sbx policy
approval` prompt:

- The agent edits a clone. The host checkout at `/run/sandbox/source` is
  read-only. New host commits do not appear in an existing clone.
- Writes cannot land in the host worktree or the host `.git`.
- Files outside the git root are not mounted. A secret next to the repo is
  not part of the clone and not part of the source mount.
- The host Docker socket is not mounted. The VM's own engine is not the host
  engine. Stdio MCP servers are the documented exception that runs on the
  host; create passes `--static-mcp none`, so none are loaded.
- Outbound TCP is denied unless a rule allows it. The only allows this tool
  will accept are `GET,HEAD localhost:<port>/v1/models` and
  `POST localhost:<port>/v1/chat/completions`. That includes rules added by
  hand, by a kit, or by approving a prompt. Anything else refuses to start
  pi. Guest traffic uses `host.docker.internal`, which the proxy rewrites to
  `localhost` before the policy match.
- Explicit denies cover LM Studio's `/api/**`, `/mcp`, and the extra `/v1`
  write routes listed in `shared/policies/lmstudio.rules`.
- UDP stays off unless `feature.udp-egress` is enabled. ICMP is blocked by sbx.
- The kit declares no credentials, so the proxy has nothing to inject for
  Anthropic, OpenAI, or GitHub. Create passes no `--env` and no `--publish`.
- SSH agent forwarding, the host browser, clipboard image read, clipboard
  text write, and the shared skills mount are turned off before a sandbox
  is created.
- pi is not started if any allow is not one of those two LM Studio rules, or
  if `sbx policy check` does not match the decisions above. A failed check on
  a sandbox this command just created removes that sandbox.
- Collect does not merge, check out, cherry-pick, or push. `rm` does not
  delete uncollected commits unless you pass `--preserve` or `--discard`.

Not protected:

- Anything inside the git root is readable, including gitignored files and
  the contents of `.git`. The guard refuses secret-like names, escaping
  symlinks, and credential-shaped text in `.git/config` and `.gitmodules`.
  It does not read file contents for other names, and it does not stop a
  secret that was committed under a harmless name.
- Uncommitted host files are not in the clone, but they are readable at
  `/run/sandbox/source` until you remove them from the checkout.
- A linked worktree is refused. Submodule contents are not a separate
  sandbox; `.gitmodules` is readable.
- Unmatched TCP under deny-all is denied for that attempt and recorded as an
  approval request. `sbx policy approval respond --option allow` opens that
  destination afterwards. This tool refuses to start pi while such an allow
  exists. It cannot also install `deny **`: sbx gives any deny precedence
  over any allow, which would block LM Studio too.
- Policy matches the name the proxy sees (SNI or Host), with the limits in
  the network-rules doc. A host that shares an IP with `localhost` is not
  fully distinguished on connections the proxy does not decrypt.
- `sbx policy check` does not send a packet and does not apply every runtime
  alias. verify also probes from inside the VM. Both must pass.
- Digest pinning fixes the image used for a new sandbox. It does not change
  a sandbox that already exists. `update` deletes the stamp so the next
  `run` waits for a new `verify`.
- In-VM commands are the agent's. Nothing in this template asks the user to
  approve each command. Review the diff before you run fetched files on the
  host.
- An organization policy can allow destinations this tool then refuses to
  start under. It cannot silently widen past a failed `policy check`.

## Tests

Run `go test ./...` for CLI, kit, policy, and lifecycle tests with a simulated
`sbx` and temporary Git repositories. The tests exercise the guest JavaScript
probe when Node.js is available. Run `pi-sbx verify` on the target host to
check real sandbox isolation and LM Studio connectivity.

## Acceptance

<!-- prettier-ignore -->
| Check | Status |
| --- | --- |
| Clone mode, host worktree and `.git` not writable, secret outside the git root unreadable, host Docker socket not mounted | Needs a Mac run of `pi-sbx verify`. Create flags and the secret guard are unit-tested. |
| LM Studio `GET /v1/models` and `POST /v1/chat/completions`, including SSE | Needs a Mac run. |
| GitHub, OpenAI, Anthropic, an arbitrary name, a raw IP, another host port, UDP/53, LM Studio `/api` and `/mcp` | Needs a Mac run. Go tests cover the policy rules those probes depend on. |
| No host API keys, SSH agent, browser, shared skills, or MCP in the VM | Needs a Mac run. The settings this tool requires were read on sbx 0.54.1; their defaults are the unsafe ones (`ssh.agentForwardingEnabled=true`, `browser.enabled=true`, `skills.defaultMode=readonly`). |
| Commit in the VM, fetch on the host, host branch unchanged, commit survives stop, `rm` warns, attach refuses another mode, `run` refuses a failed verify, CPU and memory set | Collect, preserve, mode refusal, and the verify stamp are unit-tested. The VM steps need a Mac run. |
| `sbx kit validate --offline` accepts the rendered kit | PR #1 validated the kit on Linux with sbx 0.54.1. See the evidence file. |
| Image index digest | Read from the registry on 2026-11-30. Not a statement that a VM booted that image. |
| `host.docker.internal` is rewritten to `localhost` before policy | Documented by Docker. Not observed from a VM here. verify treats a disagreement between `policy check` and an in-VM probe as a failure. |

## Review answers

Mount scope and secret isolation. Clone mode mounts the checkout read-only at
`/run/sandbox/source` and gives the agent a separate clone. Read-only is not
absence, so the checkout must not contain secrets. The guard runs before
create and refuses secret-like names, absolute or escaping symlinks, a
docker socket symlink, credential-shaped text in `.git/config` and
`.gitmodules`, and those names in history. Extra mounts are not a config key
and are not passed to `sbx create`. A linked worktree is refused because its
`.git` file points at a git directory the mount would not contain.

Enforcing LM-Studio-only before start. `run` checks the verify stamp, the
host settings, and the absence of default allows before `sbx create`. The kit
entrypoint is `sleep infinity`, not pi. After create, the tool adds the
sandbox-scoped rules, runs `sbx policy check` for the allows and the denies,
and only then `sbx exec -it -- pi`. If the check fails, that new sandbox is
removed and pi is not executed. There is no fallback to a host pi or to a
whole-port allow.

Effective credentials and integration. The kit has no credential block, so
proxy injection has no service to fill. Create passes no `--env`, no
`--publish`, `--skills off`, and `--static-mcp none`. setup forces the host
switches in the table above and verify reads them back. Inside the VM, verify
checks `SSH_AUTH_SOCK`, secret-like environment names, `~/.ssh`, pi's
`auth.json` and `mcp.json`, and that `mount` shows neither a skills store nor
`docker.sock`.

Collect and deletion. `collect` fetches `sandbox-<name>` and prints commits,
a diff stat, and paths that can execute on the host (`package.json`,
`.github/`, `Makefile`, `.gitmodules`, `.envrc`, shell scripts, and the other
names in `sensitivePath`). It does not merge, check out, cherry-pick,
or push. It warns when `git status` inside the VM is dirty, because fetch
cannot see uncommitted or untracked files. Safe `rm` refuses an active pi
session, stops the sandbox to end other guest processes, then restarts it to
fetch. It refuses a dirty worktree, a detached guest HEAD, or a remote tip
that is not contained in a local branch. `--preserve` creates
`preserve/<name>/<branch>` without checking it
out, then removes the sandbox. `--discard` removes it after a warning.
Removing a sandbox also removes its sbx remote, so the preserve branch has to
exist first.

confirm-gate. Removed. The earlier extension only asked before bash and some
writes. That is not a security boundary, and the review asked to drop it when
that was all it did. Isolation and network control stay with sbx. What the
agent does inside the VM is the agent's. What gets merged is a human decision
at collect time.

Per-task VM, explicit setup, fail-closed. `run` always creates a new name, or
refuses `--name` when that name exists. `attach` is the only reuse path, and
it refuses a record whose mode is not clone and an `sbx inspect` that does
not report clone. setup is a separate command. A missing stamp, a drifted
setting, a preset that still has default allows, a bad config key, a secret
in the checkout, or an unknown `policy check` result stops the command. `pi`
is not executed from a script that failed one of those checks.

Shared and per-agent. `shared/` is the network rules, the guard, host
settings, clone lifecycle, collect, and verify's probe. `templates/pi/` is
the kit, the pi JSON, the image digest, and the probe script the kit copies
in. OpenCode, Codex CLI, and Claude Code have stubs that say which of those
pieces they should call and which kit mistakes (provider allows, injected
API keys) they must not repeat. Local config cannot add rules. An allow that
is not the two LM Studio routes is rejected in code even if the rules file is
edited.

## What was dropped

The earlier design's confirm-gate, the runtime registry window
(`60-install-window`), the coarse "open the whole port" fallback, and the
Hugging Face / gguf-radar check are not in this tree. The window and the
coarse fallback would widen the network from local config. Model vetting
stays on the host, outside this template, because the model id is whatever
LM Studio lists. Kit v3 was not adopted: sbx 0.54.1 still validates and
creates a directory kit (`sbx kit validate --offline` passed), the published
pi kit is still schemaVersion 2, and the v3 pi mixin is an OCI artifact that
requests Anthropic credentials. Packing a v3 kit needs a signed-in builder
this VM did not have.

## Docs and the CLI this tree follows

<!-- markdownlint-disable MD013 -->

PR #1 checked the behavior below against sbx 0.54.1 help or the linked
Docker documentation. Help text is not a substitute for `pi-sbx verify`.

- Install and the Linux KVM requirement: <https://docs.docker.com/ai/sandboxes/install/>. `sbx --version` printed `sbx version v0.54.1`.
- Presets, deny-all, and "a kit allow still applies": <https://docs.docker.com/ai/governance/local/>. `sbx policy init --help` lists `deny-all`.
- `--sandbox`, `--method`, `--path`, and deny-overrides-allow: <https://docs.docker.com/ai/governance/local/network-rules/> and `sbx policy allow network --help`.
- Unmatched traffic is denied and recorded for approval; an explicit deny does not ask: <https://docs.docker.com/ai/governance/local/approvals/>.
- `host.docker.internal` is rewritten to `localhost` before policy: <https://docs.docker.com/ai/sandboxes/workflows/development/>.
- Clone mode, `/run/sandbox/source`, and `git fetch sandbox-<name>`: <https://docs.docker.com/ai/sandboxes/workflows/git/>. `sbx create --help` describes `--clone` and the remote.
- Host switches: <https://docs.docker.com/ai/sandboxes/configuration/settings/>. Names and defaults were read with `sbx settings get --json` on 0.54.1. `clone.legacyTcpRemote` is hidden from `sbx settings ls` and was read with `get`.
- Credential injection and SSH agent: <https://docs.docker.com/ai/sandboxes/configuration/credentials/> and <https://docs.docker.com/ai/sandboxes/security/isolation/>.
- Host Docker engine stays out of the VM: the isolation page above. `--static-mcp none` is in `sbx create --help`.
- `sbx policy check http` evaluates method and path and does not send a request: `sbx policy check http --help`.
- `sbx exec` starts a stopped sandbox: `sbx exec --help`. Fetch needs a running sandbox, so collect uses `sbx exec -- true`, which runs `true` rather than pi.
- pi's OpenAI-compatible `models.json`: <https://docs.pi.dev/latest/models>. Settings used here are `defaultProvider`, `defaultModel`, `enableInstallTelemetry`, and `defaultProjectTrust`: <https://docs.pi.dev/latest/settings>.
- Resource flags: `sbx create --help` documents `--cpus` and `--memory` (minimum 512 MiB, default half of host RAM, clamped to 32 GiB). This tool rejects `0` CPUs and memory outside 512m–32g. Disk is the global `sandbox.disk.dockerVolume` (10g on the VM we read) and is not changed.

<!-- markdownlint-enable MD013 -->
