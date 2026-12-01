# Codex CLI

Not built yet. A later template should reuse the Go host integration in
`internal/pisbx/` and add a Codex kit.

Reuse without copying: network rules, the repo secret guard, host-setting
checks, clone-mode lifecycle, collect, and the verify probe. Do not extend
a published Codex kit that allows OpenAI or injects `OPENAI_API_KEY`. The
kit in this repo must declare no network allows and no credentials. The
agent process starts only after the sandbox policy check. Codex may need its
own config file under the kit's `files/home`, rendered outside git the way
`templates/pi` renders `models.json`.
