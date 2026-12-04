<!-- markdownlint-configure-file { "MD013": { "tables": false } } -->

# Usage & Configuration

Detailed reference for `pi-sbx` configuration, commands, global host settings,
repository layout, and testing.

## Configuration

`pi-sbx` stores local state under `~/.config/pi-sbx/` (override with
`$PI_SBX_HOME`):

- `config.env` — local settings (created once by `pi-sbx setup`)
- `kit/` — rendered sandbox kit
- `verified.stamp` — verification stamp for the current `sbx` version, image
  digest, port, and policy file
- per-sandbox records and optional updated image digest

None of these files are committed to git.

`config.env` is parsed strictly as `key=value` (not sourced as a shell script).
Unknown keys are rejected so local config cannot add hosts, mounts, published
ports, or run modes. See [`config.env.example`](../config.env.example).

<!-- prettier-ignore -->
| Key | Required | Default | Description |
| --- | --- | --- | --- |
| `lmstudio_port` | No | `1234` | Host LM Studio port. Only this `localhost` port is allowed. |
| `model_id` | Yes | Auto | Auto-filled by `setup` if `/v1/models` returns one model; otherwise set an ID from `curl -s http://127.0.0.1:1234/v1/models`. |
| `context_window` | Yes | — | Context window loaded in LM Studio (no default). |
| `max_tokens` | Yes | — | Max output tokens for pi (no default). |
| `cpus` | No | `4` | VM vCPUs (`1`–`32`; `0` is rejected). |
| `memory` | No | `8g` | VM memory (`512m`–`32g`). |

`pi-sbx` ignores the legacy `repo=` key. You can delete it from an existing
`config.env`. Keep secrets, datasets, inputs, outputs, and model files in a
sibling directory outside the Git checkout, such as `~/work/app-data` for a
checkout at `~/work/app`.

## Commands

Until `pi-sbx setup` succeeds, every other command exits and asks you to run
`setup`. `run` also refuses to start until `verify` has passed for the current
`sbx` version, image digest, port, and policy file.

### Setup & verification

- `pi-sbx setup` — Requires an existing `sbx` sign-in. Applies the host switches
  below, initializes the `deny-all` preset if none exists, copies
  `config.env.example` if needed, and records `model_id` when `/v1/models` lists
  a single model.
- `pi-sbx setup --check` — Reads current host settings and preset without making
  changes.
- `pi-sbx setup --set-preset deny-all` — If the existing preset is not
  `deny-all`, runs `sbx policy reset --force` followed by
  `sbx policy init deny-all`. Warning: reset deletes every local policy rule and
  stops running sandboxes.
- `pi-sbx build` — Renders the kit into `~/.config/pi-sbx/kit` and runs
  `sbx kit validate --offline`. Does not start a VM.
- `pi-sbx verify [--keep]` — Creates a temporary Git repository and probes a
  sandbox cloned from it. Writes `verified.stamp` when every check passes.
  `--keep` preserves verification files and any sandbox left after an early
  failure.

### Sandbox lifecycle

- `pi-sbx` / `pi-sbx run --name NAME` — Uses `git rev-parse --show-toplevel`
  from the current directory to find the checkout root. Runs the repository
  guard, then clones the root into a fresh sandbox and starts `pi`. Outside a
  Git checkout, exits before creating a sandbox. Refuses a name that already
  exists.
- `pi-sbx attach NAME` — Reuses an existing clone-mode sandbox created by
  `pi-sbx` after re-checking the saved checkout and policy. Run it from any
  directory. Refuses sandboxes created for a different `lmstudio_port`.
  For a sandbox created before isolated sessions were introduced, collect its
  commits and create a fresh sandbox.
- `pi-sbx collect NAME [--base REF] [--since SHA] [--patch]` — Fetches sandbox
  branches and prints the guest's current branch and full fetched SHA. Shows
  changes from the merge base with `REF` (default `HEAD`). Use `--since` with
  the full SHA from the previous review for a second diff between the two
  reviewed trees. `--patch` adds the diff contents. Collection flags paths
  such as `.github/`, `Makefile`, and shell scripts and reports uncommitted
  guest work.
- `pi-sbx sync NAME --from HOST_BRANCH` — Fetches the named local branch's
  commit through the sandbox's read-only source mount and merges it into the
  sandbox's current branch. Exit the active `pi` session and commit guest work
  before syncing. A conflicted merge stays in the sandbox for `attach`.
- `pi-sbx import NAME --sha SHA --into HOST_BRANCH` — Creates or fast-forwards
  a local branch to the full, reviewed SHA collected from this sandbox. If the
  branch already contains that SHA, the command succeeds without changing it.
  Diverged branches and branches checked out in any host worktree are protected
  from updates. The command leaves the host worktree and index alone.
- `pi-sbx stop NAME` — Stops the VM while keeping commits intact.
- `pi-sbx rm NAME` — Safe removal: refuses if a `pi` session is active, the
  guest worktree is dirty, HEAD is detached, or uncollected commits exist.
- `pi-sbx rm NAME --preserve` — Creates `preserve/<name>/<branch>` on the host
  without checking it out, then removes the sandbox.
- `pi-sbx rm NAME --discard` — Removes the sandbox even with uncollected work.
- `pi-sbx ls` — Lists `sbx ls` output alongside `pi-sbx` records.
- `pi-sbx update` — Records the latest `docker.io/sbx/pi-image:latest` index
  digest locally and deletes `verified.stamp` (re-run `pi-sbx verify` before
  `run`). Does not edit git or start a VM.

### Review and update a pull request branch

Use the pull request's base ref explicitly when reviewing, for example
`origin/main`. In the examples, replace each `SHA_*` with the full SHA printed
by `collect` for the sandbox's work branch. Keep the sandbox until review and
any revisions are complete.

1. After committing the initial changes in the sandbox, review the patch and
   import the approved SHA into a new PR branch. Publish that branch using your
   usual GitHub flow.

   ```bash
   pi-sbx collect task-a --base origin/main --patch
   pi-sbx import task-a --sha SHA_A --into pr/task-a
   ```

2. For revisions, return to the same sandbox with `attach` and commit the
   fixes on the same sandbox branch. Review the full PR patch and the changes
   since `SHA_A` before importing `SHA_B` and pushing the updated PR branch.

   ```bash
   pi-sbx attach task-a
   pi-sbx collect task-a --base origin/main --since SHA_A --patch
   pi-sbx import task-a --sha SHA_B --into pr/task-a
   ```

3. If the host has its own commits on `pr/task-a`, sync them into the sandbox.
   If the merge conflicts, use `pi-sbx attach task-a` to resolve the conflicts,
   run tests, and commit the resolution. Switch any host worktree currently
   on `pr/task-a` to another branch before importing the reviewed result.

   ```bash
   pi-sbx sync task-a --from pr/task-a
   pi-sbx collect task-a --base origin/main --since SHA_B --patch
   pi-sbx import task-a --sha SHA_MERGED --into pr/task-a
   ```

If the host branch advances again and diverges before import, sync the new host
tip, collect and review the result, then import the newly approved SHA.

## Host settings changed by `setup`

These `sbx settings` apply to **all** local sandboxes on the machine, not only
`pi`. `setup` prints each effect before applying it and restarts the `sbx`
daemon, which drops active proxy connections in other sandboxes.

<!-- prettier-ignore -->
| Setting | Value | Effect on other sandboxes |
| --- | --- | --- |
| `ssh.agentForwardingEnabled` | `false` | Cannot request signatures from the host SSH agent (including 1Password). |
| `browser.enabled` | `false` | Cannot open a host browser (including localhost OAuth). |
| `skills.defaultMode` | `off` | New sandboxes do not mount the shared skills store (`create` also passes `--skills off`). |
| `model.server.enabled` | `false` | Bundled `llmman` does not start or download a runtime (`sbx run --model` stops working except `--provider ollama`). |
| `telemetry.disabled` | `true` | CLI and daemon telemetry stay off. |
| `diagnostics.autoUpload` | `no` | Disables automatic diagnostic uploads and consent prompts. |
| `clipboard.imagePaste` | `false` | Cannot read host clipboard images. |
| `clipboard.textCopy` | `false` | Cannot write to the host clipboard. |
| `clone.legacyTcpRemote` | `false` | Keeps clone-mode fetch on the user-only daemon socket instead of exposing it to other local accounts. |
| `feature.udp-egress` | stays off | Outbound UDP remains blocked. |

`sandbox.fuse` and `kit.allowedSources` are left unchanged.

Pi and its subprocesses run in a Linux network namespace with loopback access
to the LM Studio relay. The pinned guest image provides Bubblewrap. Direct
network connections and privilege elevation with `sudo` are unavailable
inside the session. The host port continues to come from `lmstudio_port`.

The `deny-all` preset is also global: it removes the balanced baseline (GitHub,
package registries, model APIs) for every sandbox on the machine. The LM Studio
allow rules are scoped with `--sandbox` and removed when the sandbox is deleted,
so other sandboxes do not gain access to LM Studio.

If a non-`deny-all` preset already exists, `pi-sbx setup` stops. Re-run with
`--set-preset deny-all` only if deleting all existing local rules is acceptable.

## Repository layout

```text
cmd/pi-sbx/                CLI entry point
internal/pisbx/            setup, policy, guard, lifecycle, verify, update
shared/policies/           LM Studio network rules
templates/pi/              schemaVersion 2 kit, digest pin, guest probe
templates/opencode/        stub
templates/codex/           stub
templates/claude-code/     stub
config.env.example         allowed keys for ~/.config/pi-sbx/config.env
docs/                      usage and security documentation
```

## Testing

Run unit and integration tests (uses a simulated `sbx`, temporary git repos, and
Node.js for the guest probe when available):

```bash
go test ./...
```

Run `pi-sbx verify` on the target host to validate real microVM isolation and LM
Studio connectivity.
