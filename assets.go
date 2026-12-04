// Package sandboxassets contains the built-in sandbox kits and defaults.
package sandboxassets

import "embed"

// Files contains the kit sources and assets shared by the sandbox binaries.
//
//go:embed config.env.example shared/policies/lmstudio.rules shared/guest/*.js
//go:embed templates/pi/image.digest all:templates/pi/kit templates/opencode/image.digest all:templates/opencode/kit
var Files embed.FS
