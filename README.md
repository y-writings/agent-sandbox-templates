<!-- markdownlint-configure-file { "MD013": { "tables": false } } -->

# Sandbox templates

Run coding agents inside a Docker Sandboxes (`sbx`) microVM isolated to your
host's LM Studio `/v1` API (default port `1234`). Currently ships the `pi`
template via the `pi-sbx` CLI. Secrets and local config stay outside git.

## Prerequisites

- Go 1.25+
- Docker Sandboxes (`sbx`), already signed in
- `git`
- LM Studio serving on `127.0.0.1:1234` with a model loaded

## Quickstart

### 1. Install

```bash
go install ./cmd/pi-sbx
```

Ensure `$GOBIN` (or `$(go env GOPATH)/bin`) is on `PATH`.

### 2. Initialize and configure

```bash
pi-sbx setup
```

`setup` hardens global `sbx` host settings, initializes the `deny-all` network
preset, and creates `~/.config/pi-sbx/config.env`. Edit `config.env` to set
your model limits:

```ini
context_window=32768
max_tokens=8192
```

- `model_id` is auto-filled if LM Studio serves a single model; otherwise set it
  from `curl -s http://127.0.0.1:1234/v1/models`.
- Keep secrets, datasets, and outputs in a sibling directory outside the Git
  checkout. You can delete `repo=` from an existing `config.env`.

### 3. Build and verify

```bash
pi-sbx build
pi-sbx verify
```

`verify` uses a temporary Git repository. `run` requires verification for the
current `sbx` version, image digest, port, and policy.

### 4. Run, collect, and clean up

Start `pi-sbx run` from the Git checkout you want to clone or from one of its
subdirectories. `pi-sbx attach NAME` can run from any directory.

```bash
pi-sbx run --name task-a      # create a fresh clone-mode sandbox and start pi
pi-sbx collect task-a         # fetch commits and review diff (never merges)
pi-sbx rm task-a --preserve   # save preserve/task-a/<branch> and remove sandbox
```

#### Open a Bash shell while Pi is running

Run this from a second terminal on the host. Replace `task-a` with the sandbox
name shown by `pi-sbx ls`.

```bash
sbx exec -it task-a bash
```

Bash runs in the same sandbox VM, outside Pi's Bubblewrap namespace. Use
`pi-sbx attach NAME` to open Pi in its isolated session. See
[operator access to the VM](docs/security.md#not-protected).

## Commands

<!-- prettier-ignore -->
| Command | Purpose |
| --- | --- |
| `pi-sbx setup [--check]` | Configure host `sbx` settings and `deny-all` preset (`--check` only inspects). |
| `pi-sbx build` | Render the kit to `~/.config/pi-sbx/kit` and validate offline. |
| `pi-sbx verify [--keep]` | Probe a throwaway VM and write `verified.stamp`. |
| `pi-sbx [run --name NAME]` | Start a fresh sandbox and enter `pi` (default command). |
| `pi-sbx attach NAME` | Re-enter an existing sandbox after re-checking policy. |
| `pi-sbx collect NAME` | Fetch commits from the sandbox and show diff + executable paths. |
| `pi-sbx stop NAME` | Stop the VM while keeping commits. |
| `pi-sbx rm NAME [--preserve \| --discard]` | Remove a sandbox (`--preserve` saves a host branch first). |
| `pi-sbx ls` | List sandboxes and `pi-sbx` records. |
| `pi-sbx update` | Record the latest `pi-image` digest locally and invalidate the stamp. |

## Documentation

- [Usage & Configuration](docs/usage.md) — `config.env` reference, host `sbx`
  settings changed by `setup`, full command details, repo layout, and testing.
- [Security & Architecture](docs/security.md) — threat model, isolation
  boundaries, fail-closed enforcement, and references.
