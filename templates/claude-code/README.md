# Claude Code

Not built yet. A later template should reuse the Go host integration in
`internal/pisbx/` and add a Claude Code kit.

Reuse without copying: network rules, the repo secret guard, host-setting
checks, clone-mode lifecycle, collect, and the verify probe. Do not extend
the built-in `claude` agent or a kit that allows `api.anthropic.com` or
injects an Anthropic credential. If the agent cannot speak to LM Studio's
OpenAI-compatible API, this template is the wrong shape and should say so
instead of opening Anthropic. No runtime install window.
