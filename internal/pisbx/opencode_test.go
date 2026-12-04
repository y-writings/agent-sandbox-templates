package pisbx

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestOpenCodeBuildRunAndAttach(t *testing.T) {
	a, fake, _ := newTestApp(t)
	a.template = openCodeTemplate
	a.terminal = true
	putConfig(t, a, "5678")
	configPath := filepath.Join(a.home, "config.env")
	contents, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	putFile(t, configPath, strings.ReplaceAll(string(contents), "test-model", "local/coder:v2+q"))
	repo, err := filepath.EvalSymlinks(makeTestRepo(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(repo)
	if err := a.execute([]string{"build"}); err != nil {
		t.Fatal(err)
	}
	kit := filepath.Join(a.home, "kit")
	spec, err := os.ReadFile(filepath.Join(kit, "spec.yaml"))
	if err != nil || kitGrants.Match(spec) || !bytes.Contains(spec, []byte("docker.io/sbx/opencode-image@sha256:")) {
		t.Fatalf("invalid OpenCode spec: %s (%v)", spec, err)
	}
	raw, err := os.ReadFile(filepath.Join(kit, "files", "home", "opencode.json"))
	if err != nil {
		t.Fatal(err)
	}
	var settings struct {
		Model     string
		Providers map[string]struct {
			Settings struct{ BaseURL string }
			Models   map[string]struct {
				ModelID string
				Limit   struct{ Context, Output int }
			}
		}
	}
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatal(err)
	}
	provider := settings.Providers["sandbox-lmstudio"]
	model := provider.Models["local"]
	if settings.Model != "sandbox-lmstudio/local" || provider.Settings.BaseURL != "http://127.0.0.1:1234/v1" ||
		model.ModelID != "local/coder:v2+q" || model.Limit.Context != 8192 || model.Limit.Output != 256 {
		t.Fatalf("unexpected OpenCode model config: %s", raw)
	}
	run := []string{"run", "--name", "open-test"}
	requireError(t, a.execute(run), "verify has not passed")
	putVerified(t, a, "5678")
	fake.deniedChat = true
	requireError(t, a.execute(run), "wanted allow")
	if fake.called("exec") || !fake.called("rm") {
		t.Fatal("OpenCode policy failure did not abort and clean up")
	}
	fake.deniedChat = false
	if err := a.execute(run); err != nil {
		t.Fatal(err)
	}
	launch := []string{"--no-input", "exec", "-it", "open-test", "--", "/usr/bin/node", sessionInGuest, "5678", repo, openCodeInGuest, "--standalone"}
	if !slices.Equal(fake.calls[len(fake.calls)-1], launch) {
		t.Fatalf("wrong OpenCode launch command: %v", fake.calls[len(fake.calls)-1])
	}
	t.Chdir(t.TempDir())
	attach := []string{"attach", "open-test"}
	if err := a.execute(attach); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(fake.calls[len(fake.calls)-1], launch) {
		t.Fatalf("wrong OpenCode attach command: %v", fake.calls[len(fake.calls)-1])
	}
	putFile(t, configPath, string(contents))
	if err := a.execute([]string{"build"}); err != nil {
		t.Fatal(err)
	}
	requireError(t, a.execute(attach), "verify stamp does not match the current kit")
	putVerified(t, a, "5678")
	requireError(t, a.execute(attach), "different OpenCode kit")
}

func TestOpenCodeVerifyRequiresAgentReply(t *testing.T) {
	for _, badReply := range []bool{false, true} {
		name := "reply"
		if badReply {
			name = "inference error"
		}
		t.Run(name, func(t *testing.T) {
			a, fake, out := newTestApp(t)
			a.template = openCodeTemplate
			fake.simulateVM = true
			fake.openCodeInferenceError = badReply
			putConfig(t, a, lmPort(t))
			err := a.execute([]string{"verify"})
			if badReply {
				requireError(t, err, "verify failed")
			} else if err != nil {
				t.Fatalf("verify: %v\n%s", err, out)
			}
			if missingFile(filepath.Join(a.home, "verified.stamp")) != badReply || len(fake.sandboxes) != 0 {
				t.Fatalf("unexpected verification stamp or sandbox state:\n%s", out)
			}
		})
	}
}
