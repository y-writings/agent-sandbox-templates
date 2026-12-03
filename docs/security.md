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
   responses including SSE. Denied TCP probes require a new `sbx policy log`
   block entry for the destination. The GitHub API probe sends no
   authentication header.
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

The guest probe reports whether its process environment contains a nonempty
gateway setting. The setting alone cannot establish its injector or the set of
usable host MCP routes. Until there is authoritative evidence of disabled host
routes, verify fails this check and withholds the verification stamp. This also
applies to a guest created with `--static-mcp none`.

For sbx v0.55.0 on macOS, collect the creation option, the runtime source of
the gateway setting, and a sanitized effective host route inventory from the
runtime responsible for forwarding. If a route exists, disable it there and
recheck the effective inventory on a fresh guest. A single request outcome
cannot establish isolation. For Git, record the fixed diagnostic categories
for the indexed environment and the parsed ignore-scope file. To support any
additional safe entry, establish its injector, scope, effective key class and
a verifiable constraint on its value. Omit raw keys, values, paths, endpoints,
tokens and command output containing them.
