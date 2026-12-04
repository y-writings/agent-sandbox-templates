# Sandbox templates

Run coding agents inside a Docker Sandboxes (`sbx`) microVM isolated to your
host's LM Studio `/v1` API (default port `1234`). Use `pi-sbx` for Pi or
`opencode-sbx` for OpenCode. Secrets and local config stay outside Git.

## Prerequisites

- Go 1.25+
- Docker Sandboxes (`sbx`), already signed in
- `git`
- LM Studio serving on `127.0.0.1:1234` with a model loaded

## OpenCode quickstart

Start LM Studio on `127.0.0.1` with a tool-capable model loaded and API token
authentication disabled. Install and initialize the OpenCode template:

```bash
go install ./cmd/opencode-sbx
opencode-sbx setup
```

In `~/.config/opencode-sbx/config.env`, set `model_id` to the ID returned by
`curl -fsS http://127.0.0.1:1234/v1/models`. Set `context_window` to the
loaded context length and `max_tokens` to the desired output limit. `setup`
fills `model_id` automatically when LM Studio reports exactly one model.

```bash
opencode-sbx build
opencode-sbx verify
# From the Git checkout you want to clone:
opencode-sbx run --name task-a
```

Use `opencode-sbx attach task-a` to re-enter the clone from any directory.
See the [OpenCode guide](templates/opencode/README.md) for the isolation
checks and an interactive test of streaming and tool calls.

## Pi quickstart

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
- See [configuration and data placement](docs/usage.md#configuration) for all
  options and guidance on arranging your checkout and local files.

### 3. Build and verify

```bash
pi-sbx build
pi-sbx verify
```

`verify` uses a temporary Git repository. `run` requires verification for the
current `sbx` version, image digest, port, and policy.

### 4. Run

Start `pi-sbx run` from the Git checkout you want to clone or from one of its
subdirectories. `pi-sbx attach NAME` can run from any directory.

```bash
pi-sbx run --name task-a      # create a fresh clone-mode sandbox and start pi
```

### 5. Check the running sandbox

Enter each command at the Pi prompt with the leading `!` to run it inside the
sandbox. The Pi session uses port `1234` for the LM Studio relay even if you
changed `lmstudio_port` on the host.

The model list should return HTTP `200` and include your configured model ID.

```text
!curl -sSi --max-time 10 http://127.0.0.1:1234/v1/models
```

To test inference, replace `YOUR_MODEL_ID` with the `model_id` from `config.env`.
Expect HTTP `200` and a response with a non-empty `choices` array.

<!-- markdownlint-disable MD013 -->

```text
!curl -sSi --max-time 180 http://127.0.0.1:1234/v1/chat/completions -H 'Content-Type: application/json' -d '{"model":"YOUR_MODEL_ID","messages":[{"role":"user","content":"Reply with OK."}],"stream":false,"max_tokens":32}'
```

<!-- markdownlint-enable MD013 -->

The LM Studio management API should return HTTP `403` and
`Denied by pi-sbx LM Studio relay`.

```text
!curl -sSi --max-time 5 http://127.0.0.1:1234/api/v1/models
```

The request to Google should fail with a DNS or connection error such as
`Could not resolve host` or `Failed to connect`.

```text
!curl -sSi --connect-timeout 3 --max-time 5 https://www.google.com/
```

### 6. Collect and clean up

After exiting Pi, review the work from the host terminal.

```bash
pi-sbx collect task-a --base main --patch
pi-sbx import task-a --sha REVIEWED_SHA --into pr/task-a
pi-sbx rm task-a --preserve
```

Replace `REVIEWED_SHA` with the full SHA printed by `collect` after reviewing
the patch. Use the pull request's base ref in place of `main` as needed.
Keep the sandbox until you finish any revisions. See the
[review workflow](docs/usage.md#review-and-update-a-pull-request-branch) for
details.

#### Open a Bash shell while Pi is running

Run this from a second terminal on the host. Replace `task-a` with the sandbox
name shown by `pi-sbx ls`.

```bash
sbx exec -it task-a bash
```

Bash runs in the same sandbox VM, outside Pi's Bubblewrap namespace. Use
`pi-sbx attach NAME` to open Pi in its isolated session. See
[operator access to the VM](docs/security.md#not-protected).

## Documentation

- Run `pi-sbx help` for command syntax.
- [Usage & Configuration](docs/usage.md) — `config.env` reference, host `sbx`
  settings changed by `setup`, full command details, repo layout, and testing.
- [Security & Architecture](docs/security.md) — threat model, isolation
  boundaries, fail-closed enforcement, and references.
