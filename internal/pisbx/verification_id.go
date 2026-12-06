package pisbx

import (
	"crypto/sha256"
	"embed"
	"fmt"
	"slices"
	"strings"

	assets "github.com/y-writings/agent-sandbox-templates"
)

//go:embed probe.go verify.go
var verificationGo embed.FS

func verificationSourceNames() []string {
	return []string{
		"probe.go",
		"verify.go",
		sharedGuest + "pi-sbx-credentials.js",
		sharedGuest + "pi-sbx-probe.js",
		sharedGuest + "pi-sbx-session.js",
	}
}

func verificationID() (string, error) {
	return hashVerificationSources(readVerificationSource)
}

func hashVerificationSources(read func(string) ([]byte, error)) (string, error) {
	names := verificationSourceNames()
	slices.Sort(names)
	sum := sha256.New()
	for _, name := range names {
		data, err := read(name)
		if err != nil {
			return "", fmt.Errorf("read verification source %s: %w", name, err)
		}
		fmt.Fprintf(sum, "%s\x00%x\n", name, sha256.Sum256(data))
	}
	return fmt.Sprintf("%x", sum.Sum(nil)), nil
}

func readVerificationSource(name string) ([]byte, error) {
	if strings.HasPrefix(name, sharedGuest) {
		return assets.Files.ReadFile(name)
	}
	return verificationGo.ReadFile(name)
}
