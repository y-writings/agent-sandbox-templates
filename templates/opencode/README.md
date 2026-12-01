# OpenCode

Not built yet. A later template should reuse the Go host integration in
`internal/pisbx/` and add an OpenCode kit.

Reuse without copying: network rules, the repo secret guard, host-setting
checks, clone-mode lifecycle, collect, and `pi-sbx verify`'s probe shape.
Do not extend the published OpenCode kit if it adds provider hosts or
credentials. Ship a directory kit with no network allow list and no
credential block, pin its image by digest, and start the agent only after
the policy checks in `internal/pisbx/policy.go` pass. Put the model id and the
checkout path in `~/.config/`, not in this repository.
