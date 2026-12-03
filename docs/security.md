# Security & Architecture

This document describes the isolation boundaries, fail-closed enforcement, and
known limitations of `pi-sbx`.

## Threat model

### Protected

When `pi-sbx verify` has passed and you have not approved an `sbx policy
approval` prompt:

- **Host filesystem & git isolation**: The agent works in a clone. The host
  checkout is mounted read-only at `/run/sandbox/source`. Writes cannot land in
  the host worktree or host `.git`, and files outside the git root are not
  mounted.
- **No host Docker or MCP**: The host Docker socket is not mounted. `sbx create`
  passes `--static-mcp none` so no host stdio MCP servers are loaded.
- **LM Studio only (outbound TCP)**: All outbound TCP is denied by default. The
  only accepted allow rules are `GET,HEAD localhost:<port>/v1/models` and
  `POST localhost:<port>/v1/chat/completions` (guest traffic to
  `host.docker.internal` is rewritten to `localhost` by the proxy before policy
  evaluation). Any other allow rule—whether added manually, by a kit, or via an
  approval prompt—prevents `pi` from starting.
- **Explicit LM Studio denies**: `/api/**`, `/mcp`, and extra `/v1` write routes
  in [`shared/policies/lmstudio.rules`](../shared/policies/lmstudio.rules) are
  explicitly denied.
- **No UDP / ICMP**: UDP stays off unless `feature.udp-egress` is enabled; ICMP
  is blocked by `sbx`.
- **No injected credentials or host integrations**: The kit declares no
  credentials, and `create` passes no `--env` or `--publish`. SSH agent
  forwarding, host browser, clipboard read/write, and shared skills mounts are
  disabled before sandbox creation.
- **Fail-closed startup**: `pi` does not start if any policy check fails or any
  unexpected allow rule exists. A newly created sandbox that fails checks is
  immediately removed.
- **Safe collection & removal**: `collect` never merges, checks out,
  cherry-picks, or pushes. `rm` refuses to delete uncollected commits unless you
  pass `--preserve` or `--discard`.

### Not protected

- **Files inside the git root**: Everything inside the checkout is readable in
  the VM, including gitignored files, `.git`, and uncommitted files at
  `/run/sandbox/source`. The pre-create guard blocks secret-like filenames,
  escaping or Docker-socket symlinks, credential-shaped text in `.git/config`
  and `.gitmodules`, and secret-like names in git history—but it does not scan
  arbitrary file contents under harmless names.
- **Worktrees and submodules**: Linked worktrees are refused because their
  `.git` file points outside the mount. Submodule contents are not isolated into
  separate sandboxes, and `.gitmodules` is readable.
- **Manual approval prompts**: Unmatched TCP under `deny-all` is denied and
  recorded as an approval request. Running `sbx policy approval respond --option
allow` opens that destination afterwards (`pi-sbx` will refuse to start new
  `pi` sessions while such an allow exists). `pi-sbx` cannot install a blanket
  `deny **`, because `sbx` gives any deny precedence over any allow.
- **Proxy name matching**: Policy matches the name the proxy sees (SNI or Host).
  A host sharing an IP with `localhost` is not fully distinguished on
  connections the proxy does not decrypt.
- **In-VM execution**: Commands inside the VM are not gated per action. Always
  review the diff from `pi-sbx collect` before running fetched files on the
  host.
- **Existing sandboxes on image update**: Digest pinning applies to new
  sandboxes only. `pi-sbx update` invalidates `verified.stamp` so the next `run`
  requires a fresh `verify`.
- **Organization policies**: An organization policy may allow destinations that
  cause `pi-sbx` to refuse startup; it cannot silently widen past a failed
  `policy check`.

## How enforcement works

1. **Pre-create checks**: `run` verifies `verified.stamp`, host `sbx settings`,
   the absence of default allows, and runs the repository secret guard before
   calling `sbx create`.
2. **Entrypoint separation**: The kit entrypoint is `sleep infinity`, not `pi`.
   After `sbx create`, `pi-sbx` attaches sandbox-scoped rules and runs
   `sbx policy check` for both allows and denies. Only after all checks pass
   does it execute `sbx exec -it -- pi`.
3. **In-VM verification**: Because `sbx policy check` does not send real packets
   or apply every runtime alias, `pi-sbx verify` also runs a guest probe inside
   a throwaway VM to confirm isolation. It checks SSH agent socket
   reachability, credential and MCP configuration, mounts, and LM Studio
   responses including SSE. Denied TCP probes require new, sandbox-scoped
   `sbx policy log` evidence. For unfamiliar 403 responses, the verifier
   looks for a refusal with the one-use URI. When the forward proxy reports
   only a host and port, the verifier requires exactly one new default denial
   and a clean audit history for that destination before the probe. An allow
   at any path, or another refusal at the same destination, makes authority-only
   evidence inconclusive. The throwaway sandbox never starts pi and runs probes
   serially. The GitHub API probe sends no authentication header.
4. **Shared core vs. per-agent kits**: `internal/pisbx/` and `shared/policies/`
   own network rules, the secret guard, host settings, clone lifecycle, collect,
   and verification. `templates/pi/` contains only the schemaVersion 2 kit,
   `models.json` template, image digest pin, and guest probe. Future templates
   (`opencode`, `codex`, `claude-code`) are expected to reuse the Go core
   without adding provider allows or credentials.

## References

- Linux VM build & validation evidence:
  [`templates/pi/evidence/linux-vm.txt`](../templates/pi/evidence/linux-vm.txt)
- Docker Sandboxes:
  [Install](https://docs.docker.com/ai/sandboxes/install/),
  [Git workflows](https://docs.docker.com/ai/sandboxes/workflows/git/),
  [Settings](https://docs.docker.com/ai/sandboxes/configuration/settings/),
  [Isolation](https://docs.docker.com/ai/sandboxes/security/isolation/),
  [Network rules](https://docs.docker.com/ai/governance/local/network-rules/),
  [Approvals](https://docs.docker.com/ai/governance/local/approvals/)
- pi documentation:
  [Models](https://docs.pi.dev/latest/models),
  [Settings](https://docs.pi.dev/latest/settings)

### Evidence needed for host MCP and indexed Git verification

A nonempty guest gateway setting fails verification. When local `sbx inspect`
reports the gateway mode or connected servers, the verifier reports a fixed
category such as `gateway-dynamic`, `gateway-servers-present`, or
`gateway-static-empty-tools-unverified`. Missing or ambiguous inventory produces
`guest-env-set-route-unverified`. A populated gateway token produces
`reference-set`. The diagnostics omit endpoints, server names and token values.

The [Docker MCP gateway docs](https://docs.docker.com/ai/sandboxes/mcp-gateway/#choose-an-mcp-mode)
describe `--static-mcp none` as selecting an empty static server set with dynamic
discovery disabled. Even when `sbx inspect` reports a static, empty inventory,
the verifier still needs evidence about the gateway's built-in tools before it
can confirm isolation.

For a fresh local macOS v0.55.0 sandbox created with this kit and
`--static-mcp none`, the missing evidence is the injector of the guest gateway
setting and a daemon-supported, sandbox-scoped effective state that accounts
for both static and dynamically available routes, including gateway management
tools. Record only the command or schema version, field names, types, counts
and redacted state categories. Distinguish a valid empty state from missing,
partial or unavailable output. If a host route exists, identify the supported
disable control and verify the resulting effective state on a fresh guest.

For Git, the verifier inspects files with Git's include traversal disabled. The
workspace ignore configuration can be a direct `core.excludesfile` entry or a
single explicit include of `$HOME/.gitconfig_workdir` whose only entry points to
`$HOME/.gitignore_workdir`. The root may also set `$HOME/.gitignore_global` as
its ignore file. Conditional includes, deeper chains and unexpected files or
keys fail verification. For additional investigation, record the failing
category, indexed pair count and classified key sources. Omit raw keys,
values, paths, endpoints, tokens and environment dumps.
