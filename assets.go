// Package sandboxassets contains the pi-sbx defaults and kit assets.
package sandboxassets

import "embed"

// Pi contains the files used by the standalone pi-sbx binary.
//
//go:embed config.env.example shared/policies/lmstudio.rules templates/pi/image.digest all:templates/pi/kit
var Pi embed.FS
