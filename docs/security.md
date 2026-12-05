# Security & Architecture

The Pi examples below also describe the checks, clone lifecycle, and loopback
relay used by `opencode-sbx`. Its managed OpenCode configuration selects the
LM Studio-compatible provider, disables native LM Studio model discovery,
and denies OpenCode MCP servers, plugins, and web search.

## Threat model

### Protected

When `pi-sbx verify` has passed and you have not approved an `sbx policy
approval` prompt:

- **Host filesystem & git isolation**: The agent works in a clone. The host
  checkout is mounted read-only at `/run/sandbox/source`. Writes cannot land in
  the host worktree or host `.git` through that mount. External directories are
  available only through [explicit checkout mounts](usage.md#external-workspaces).
- **No host Docker or MCP access from Pi**: The host Docker socket is not
  mounted. `sbx create` passes `--static-mcp none` to keep the registered
  server set empty. Pi and its child processes run in a loopback-only network
  namespace that cannot reach the Docker MCP gateway.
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
- **Reviewed Git transfers**: `collect` fetches sandbox refs and displays
  diffs with external diff drivers and text conversion disabled. `sync`
  fetches from the existing read-only source mount, with local file transport,
  and merges inside the isolated Pi session namespace. `import` updates a
  local branch to the approved SHA while leaving the host checkout alone. `rm`
  protects uncollected commits unless you pass `--preserve` or `--discard`.

### Not protected

- **Files inside the git root**: Everything inside the checkout is readable in
  the VM, including gitignored files, `.git`, and uncommitted files at
  `/run/sandbox/source`. The pre-create guard blocks secret-like filenames,
  escaping or Docker-socket symlinks, credential-shaped text in `.git/config`
  and `.gitmodules`, and secret-like names in git history—but it does not scan
  arbitrary file contents under harmless names.
- **Explicitly shared directories**: The agent can read configured external
  directories and modify the original host files in `rw` mounts. The repository
  secret guard scans the checkout. Choose external sources whose contents you
  intend to share.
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
- **Operator access to the VM**: Direct `sbx exec` commands run outside Pi's
  namespace. Docker can expose its built-in MCP tools there even with
  `--static-mcp none`.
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
   `sbx policy check` for both allows and denies. `run` and `attach` launch
   Pi through the same Bubblewrap session launcher provided by the pinned
   image and kit. The launcher checks that the namespace has only loopback
   access and disables privilege elevation before starting Pi.
   Its loopback HTTP relay sends only `GET` or `HEAD /v1/models` and
   `POST /v1/chat/completions` to the configured LM Studio port. It
   constructs each upstream request without client authority or credentials.
3. **In-VM verification**: Because `sbx policy check` does not send real packets
   or apply every runtime alias, `pi-sbx verify` also runs a guest probe inside
   a throwaway VM to confirm isolation. It checks SSH agent socket
   reachability, credential and MCP configuration, and mounts. Through the
   session launcher it checks LM Studio responses including SSE, relay access
   to disallowed routes, and the absence of TCP routes to Docker MCP and an
   external IP. Denied TCP probes against the outer VM require new, sandbox-scoped
   `sbx policy log` evidence. For unfamiliar 403 responses, the verifier
   looks for a refusal with the one-use URI. When the forward proxy reports
   only a host and port, the verifier requires exactly one new default denial
   and a clean audit history for that destination before the probe. An allow
   at any path, or another refusal at the same destination, makes authority-only
   evidence inconclusive. The throwaway sandbox never starts pi and runs probes
   serially. The GitHub API probe sends no authentication header.
4. **Shared core and agent kits**: `internal/pisbx/` owns the secret guard,
   host settings, clone lifecycle, collect, and verification. Both templates
   use the network rules from `shared/policies/` and launcher and probes from
   `shared/guest/`. Each agent has a schemaVersion 2 spec, model configuration
   templates, and image digest pin.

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

### Host MCP and indexed Git verification

The verifier compares per-sandbox `sbx inspect --json` with the guest
environment. It requires either an explicitly disabled gateway without a
guest gateway URL or an enabled static gateway with an explicitly empty
server list. Docker documents
[`--static-mcp none`](https://docs.docker.com/ai/sandboxes/mcp-gateway/#start-without-mcp-servers)
as an empty static server set with dynamic discovery disabled. On macOS
with sbx v0.55.0, the outer VM still exposes `code-mode` and `mcp-exec`.
The verifier also tests that the same launcher used for Pi blocks access
to the Docker gateway and provides only the LM Studio relay. Missing or
conflicting gateway inventory fails verification. The diagnostic omits
endpoints, server names, and token values.

For Git, the verifier inspects files with Git's include traversal disabled. The
workspace ignore configuration can be a direct `core.excludesfile` entry or a
single explicit include of `$HOME/.gitconfig_workdir` whose only entry points to
`$HOME/.gitignore_workdir`. The root may also set `$HOME/.gitignore_global` as
its ignore file. An exact `includeIf.gitdir` for the current clone's `.git`
can instead reference `$HOME/.gitconfig_workspace_ignore`,
`$HOME/.gitconfig_global` or `$HOME/.gitconfig_workdir` with only
`core.excludesfile` set to `$HOME/.gitignore_global`. Other
conditions, deeper chains and unexpected files or keys fail verification.
For additional investigation, record the failing
category, indexed pair count and classified key sources. Omit raw keys,
values, paths, endpoints, tokens and environment dumps.
