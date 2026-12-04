# OpenCode

`opencode-sbx` runs OpenCode in a clone-mode Docker Sandbox with the
[shared LM Studio policy](../../docs/security.md#how-enforcement-works).
The directory kit pins the `sbx/opencode-image` image by digest and starts
OpenCode in a loopback-only namespace after checking the sandbox policy.

## Configure LM Studio

Start the server on `127.0.0.1:1234` with API token authentication disabled.
Load a model that supports tool calling. Get its exact ID from the `data`
array returned by:

```bash
curl -fsS http://127.0.0.1:1234/v1/models
```

Install the CLI and initialize its local state:

```bash
go install ./cmd/opencode-sbx
opencode-sbx setup
```

`setup` applies the shared Docker Sandboxes host settings and the `deny-all`
network preset. It creates `config.env` in `$OPENCODE_SBX_HOME`,
`$XDG_CONFIG_HOME/opencode-sbx`, or `~/.config/opencode-sbx`, in that order.
Edit these keys using the loaded model's ID and limits:

```ini
model_id=your-loaded-model-id
context_window=32768
max_tokens=8192
```

## Build, verify, and run

```bash
opencode-sbx build
opencode-sbx verify
opencode-sbx run --name task-a
```

Run the last command from the Git checkout you want to clone. From any
directory, use `opencode-sbx attach task-a` to reopen OpenCode in the clone
and select your previous session. Config or image changes require fresh
verification and a new sandbox before starting with the new configuration.

`verify` creates a temporary Git checkout and an actual microVM. It checks
the model list, Chat Completions JSON and SSE, and an OpenCode inference
reply. It checks that the guest has no access to LM Studio management
endpoints, external TCP, the host Docker socket, or Docker MCP. It also
checks that the source mount is read-only and writes stay in the clone.
`run` and `attach` check policy before launching OpenCode.

## Check the interactive session

1. In OpenCode, check the selected model display and send a short prompt.
   Confirm response text arrives as it is generated.
2. Ask OpenCode to use its write tool to create `opencode-smoke.txt` in the
   clone with the text `OpenCode smoke test`. Approve the write if prompted.
3. Have OpenCode read the file back. On the host, run
   `test ! -e opencode-smoke.txt` from the checkout root to confirm the
   change stayed in the clone.
4. Exit, run `opencode-sbx attach task-a`, and confirm the session and file
   are still available. Commit any changes you want to bring back, then use
   `opencode-sbx collect task-a --patch` on the host.
