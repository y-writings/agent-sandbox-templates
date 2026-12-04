package pisbx

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	assets "github.com/y-writings/agent-sandbox-templates"
)

const (
	kitSource          = "templates/pi/kit"
	agentDir           = "files/home/.pi/agent"
	probeInGuest       = "/home/agent/pi-sbx-probe.js"
	credentialsInGuest = "/home/agent/pi-sbx-credentials.js"
	sessionInGuest     = "/usr/local/lib/pi-sbx/session.js"
)

var (
	pinnedImage = regexp.MustCompile(`docker\.io/sbx/pi-image@sha256:[0-9a-f]{64}`)
	kitGrants   = regexp.MustCompile(`(?m)^(permissions|credentials):`)
	placeholder = regexp.MustCompile(`__(MODEL_ID|CONTEXT_WINDOW|MAX_TOKENS)__`)
)

func sessionArgs(port, repo string, command ...string) []string {
	return append([]string{"/usr/bin/node", sessionInGuest, port, repo}, command...)
}

func renderKit(cfg config, digest string) (map[string][]byte, error) {
	spec, err := assets.Pi.ReadFile(kitSource + "/spec.yaml")
	if err != nil {
		return nil, err
	}
	if len(pinnedImage.FindAll(spec, 2)) != 1 || kitGrants.Match(spec) {
		return nil, errors.New("kit spec requires one pinned pi image and no permissions or credentials")
	}
	files := map[string][]byte{
		"spec.yaml": pinnedImage.ReplaceAll(spec, []byte("docker.io/sbx/pi-image@"+digest)),
	}
	err = fs.WalkDir(assets.Pi, kitSource+"/files", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		content, err := assets.Pi.ReadFile(path)
		files[strings.TrimPrefix(path, kitSource+"/")] = content
		return err
	})
	if err != nil {
		return nil, err
	}
	render := strings.NewReplacer(
		"__MODEL_ID__", cfg.model,
		"__CONTEXT_WINDOW__", strconv.Itoa(cfg.contextWindow),
		"__MAX_TOKENS__", strconv.Itoa(cfg.maxTokens),
	)
	for _, name := range []string{"models.json", "settings.json"} {
		template, err := assets.Pi.ReadFile(kitSource + "/templates/" + name + ".tmpl")
		if err != nil {
			return nil, err
		}
		var formatted bytes.Buffer
		// Model IDs and ports are validated before reaching the JSON templates.
		if err := json.Indent(&formatted, []byte(render.Replace(string(template))), "", "  "); err != nil {
			return nil, fmt.Errorf("render %s: %w", name, err)
		}
		files[agentDir+"/"+name] = formatted.Bytes()
	}
	for name, data := range files {
		if placeholder.Match(data) {
			return nil, fmt.Errorf("rendered kit still has a placeholder in %s", name)
		}
	}
	return files, nil
}

func (a *app) build(cfg config, digest string) error {
	files, err := renderKit(cfg, digest)
	if err != nil {
		return err
	}
	// Keep the last usable kit until the replacement passes offline validation.
	work, err := os.MkdirTemp(a.home, ".build-*")
	if err != nil {
		return err
	}
	clean := true
	defer func() {
		if clean {
			os.RemoveAll(work)
		}
	}()
	staged := filepath.Join(work, "kit")
	for name, data := range files {
		path := filepath.Join(staged, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			return err
		}
		if err := os.WriteFile(path, data, 0644); err != nil {
			return err
		}
	}
	if err := a.sbx("kit", "validate", "--offline", staged); err != nil {
		return fmt.Errorf("sbx kit validate --offline failed: %w", err)
	}
	kit := filepath.Join(a.home, "kit")
	backup := filepath.Join(work, "previous")
	backupErr := os.Rename(kit, backup)
	if backupErr != nil && !errors.Is(backupErr, fs.ErrNotExist) {
		return backupErr
	}
	if err := os.Rename(staged, kit); err != nil {
		if backupErr == nil {
			if restoreErr := os.Rename(backup, kit); restoreErr != nil {
				clean = false
				return errors.Join(err, fmt.Errorf("could not restore kit from %s: %w", backup, restoreErr))
			}
		}
		return err
	}
	a.say("rendered kit at %s", kit)
	a.info("sbx kit validate --offline passed")
	return nil
}

func (a *app) checkKit(cfg config, digest string) error {
	files, err := renderKit(cfg, digest)
	if err != nil {
		return err
	}
	path := filepath.Join(a.home, "kit")
	seen := 0
	err = filepath.WalkDir(path, func(entryPath string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		name, err := filepath.Rel(path, entryPath)
		if err != nil {
			return err
		}
		expected, ok := files[filepath.ToSlash(name)]
		if !ok || !entry.Type().IsRegular() {
			return fmt.Errorf("unexpected file %s", name)
		}
		actual, err := os.ReadFile(entryPath)
		if err != nil {
			return err
		}
		if !bytes.Equal(actual, expected) {
			// Bash-generated kits may have different JSON whitespace.
			var gotJSON, wantJSON bytes.Buffer
			if !strings.HasSuffix(name, ".json") ||
				json.Compact(&gotJSON, actual) != nil || json.Compact(&wantJSON, expected) != nil ||
				!bytes.Equal(gotJSON.Bytes(), wantJSON.Bytes()) {
				return fmt.Errorf("rendered file %s has changed", name)
			}
		}
		seen++
		return nil
	})
	if err != nil {
		return fmt.Errorf("cannot use rendered kit. Run: pi-sbx build: %w", err)
	}
	if seen != len(files) {
		return errors.New("rendered kit is incomplete. Run: pi-sbx build")
	}
	return nil
}
