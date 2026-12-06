package pisbx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const fakeVersion = "sbx version v0.54.1 test"

type fakeSBX struct {
	calls                       [][]string
	sandboxes                   map[string]string
	workspaces                  map[string][]string
	deniedChat, driftedBrowser  bool
	allowExtra, malformedPolicy bool
	badStatus, dirty, badKit    bool
	balanced, uninitialized     bool
	directInspect, simulateVM   bool
	gatewayConfigured           bool
	gatewayServers              []string
	sessionReachable            bool
	openCodeInferenceError      bool
	inspectRepo                 string
	blocked                     []policyLogEntry
}

func newTestApp(t *testing.T) (*app, *fakeSBX, *bytes.Buffer) {
	t.Helper()
	home := filepath.Join(t.TempDir(), "config with spaces and 'quotes'")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_AUTHOR_NAME", "test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@localhost")
	t.Setenv("GIT_COMMITTER_NAME", "test")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@localhost")
	fake := &fakeSBX{sandboxes: make(map[string]string), workspaces: make(map[string][]string)}
	var output bytes.Buffer
	a := &app{ctx: context.Background(), template: piTemplate, home: home, out: &output, err: &output, runCommand: fake.run}
	return a, fake, &output
}

func (s *fakeSBX) run(ctx context.Context, stdin io.Reader, out, stderr io.Writer, name string, args ...string) error {
	if name == "git" {
		return runCommand(ctx, stdin, out, stderr, name, args...)
	}
	if name != "sbx" {
		return fmt.Errorf("unexpected executable %s", name)
	}
	s.calls = append(s.calls, slices.Clone(args))
	if args[0] != "--version" {
		if args[0] != "--no-input" {
			return errors.New("missing sbx --no-input")
		}
		args = args[1:]
	}
	switch args[0] {
	case "--version":
		fmt.Fprintln(out, fakeVersion)
	case "settings":
		if args[1] == "get" {
			for _, setting := range hostSettings {
				if setting.key != args[2] {
					continue
				}
				var value any = setting.value
				switch setting.value {
				case "true", "false":
					value = setting.value == "true"
				}
				if setting.key == "browser.enabled" && s.driftedBrowser {
					value = true
				}
				if setting.key == "feature.udp-egress" {
					value = map[string]any{"enabled": false}
				}
				return json.NewEncoder(out).Encode(map[string]any{"key": setting.key, "value": value})
			}
			return fmt.Errorf("unknown setting %s", args[2])
		}
	case "daemon", "stop":
	case "kit":
		if s.badKit {
			return errors.New("offline validation failed")
		}
	case "policy":
		return s.policy(out, stderr, args[1:])
	case "create":
		index := slices.Index(args, "--name")
		if index < 0 {
			return errors.New("create missing name")
		}
		workspaces := args[slices.Index(args, "--static-mcp")+3:]
		sandbox, host := args[index+1], workspaces[0]
		s.workspaces[sandbox] = slices.Clone(workspaces)
		s.inspectRepo = host
		s.sandboxes[sandbox] = ""
		if s.simulateVM {
			guest := filepath.Join(filepath.Dir(host), "clone")
			if err := runCommand(ctx, nil, out, stderr, "git", "clone", "-q", host, guest); err != nil {
				return err
			}
			s.sandboxes[sandbox] = guest
			return runCommand(ctx, nil, out, stderr, "git", "-C", host, "remote", "add", "sandbox-"+sandbox, guest)
		}
	case "rm":
		delete(s.sandboxes, args[len(args)-1])
		delete(s.workspaces, args[len(args)-1])
	case "ls":
		for sandbox := range s.sandboxes {
			fmt.Fprintln(out, sandbox)
		}
	case "inspect":
		repo := s.inspectRepo
		view := map[string]any{"cpus": 2, "memory": "2g", "auth_mode": "none"}
		if paths := s.workspaces[args[1]]; len(paths) > 0 {
			repo = paths[0]
			var mounts []map[string]any
			for _, value := range paths[1:] {
				parts := strings.Split(value, ":")
				mounts = append(mounts, map[string]any{
					"dir": parts[0], "target": parts[1], "read_only": len(parts) == 3 && parts[2] == "ro",
				})
			}
			view["additional_workspaces"] = mounts
		}
		view["workspace"] = repo
		view["mcp_gateway"] = s.gatewayConfigured
		if s.gatewayConfigured {
			view["mcp_mode"] = "static"
			view["mcp_servers"] = []string{}
			if s.gatewayServers != nil {
				view["mcp_servers"] = s.gatewayServers
			}
		}
		if !s.directInspect {
			view["source_repo_dir"] = repo
		}
		return json.NewEncoder(out).Encode(view)
	case "exec":
		if args[1] == "-it" {
			return nil
		}
		return s.guest(ctx, out, stderr, s.sandboxes[args[1]], args[3:])
	default:
		return fmt.Errorf("unexpected sbx arguments %v", args)
	}
	return nil
}

func (s *fakeSBX) policy(out, stderr io.Writer, args []string) error {
	switch args[0] {
	case "log":
		return json.NewEncoder(out).Encode(map[string]any{"blocked": s.blocked, "allowed": nil})
	case "ls":
		kindAt := slices.Index(args, "--type")
		if kindAt < 0 || kindAt+1 >= len(args) || args[kindAt+1] != "network" && args[kindAt+1] != "http" {
			return errors.New("policy ls must filter network or http rules")
		}
		if s.malformedPolicy {
			fmt.Fprintln(out, "permission denied")
			return nil
		}
		defaults := slices.Contains(args, "default")
		if defaults && s.uninitialized {
			fmt.Fprintln(stderr, "global network policy has not been initialized")
			return errors.New("policy not initialized")
		}
		if defaults && s.balanced || s.allowExtra && slices.Contains(args, "--wide") {
			fmt.Fprintln(out, `[{"decision":"allow","resource":"pypi.org"}]`)
			return nil
		}
		if slices.Contains(args, "--wide") && !strings.HasPrefix(args[1], "--") && args[kindAt+1] == "http" {
			port := "1234"
			for _, call := range s.calls {
				if index := slices.Index(call, "--sandbox"); index >= 0 && slices.Contains(call, "--path") {
					port = strings.TrimPrefix(call[index+2], "localhost:")
				}
			}
			fmt.Fprintln(out, strings.ReplaceAll(sbxHTTPAllows, "localhost:1234", "localhost:"+port))
			return nil
		}
		fmt.Fprintln(out, "[]")
	case "init":
		s.balanced, s.uninitialized = false, false
	case "check":
		target := args[len(args)-2]
		method := args[slices.Index(args, "--method")+1]
		allow := !strings.Contains(target, "/api/") && strings.HasSuffix(target, "/v1/models") ||
			strings.HasSuffix(target, "/v1/chat/completions") && !s.deniedChat
		return json.NewEncoder(out).Encode(map[string]any{
			"action":  "http:request:" + strings.ToLower(method),
			"allowed": allow,
			"method":  method,
			"target":  target,
		})
	}
	return nil
}

func (s *fakeSBX) guest(ctx context.Context, out, stderr io.Writer, guest string, args []string) error {
	if args[0] == "/usr/bin/node" && args[1] == sessionInGuest {
		if args[3] != s.inspectRepo {
			return errors.New("session launcher did not receive verification workspace")
		}
		if args[4] == "/usr/bin/node" && args[5] == probeInGuest {
			switch args[7] {
			case "http://1.1.1.1:443/":
				fmt.Fprintln(out, "error=no-route")
				return nil
			case "http://mcp-gateway.docker.internal/mcp":
				if s.sessionReachable {
					fmt.Fprintln(out, "status=200")
				} else {
					fmt.Fprintln(out, "error=dns")
				}
				return nil
			case "http://127.0.0.1:1234/mcp", "http://127.0.0.1:1234/api/v1/models":
				fmt.Fprintln(out, "status=403\nDenied by pi-sbx LM Studio relay")
				return nil
			}
		}
		args = args[4:]
	}
	switch args[0] {
	case openCodeInGuest:
		if !slices.Contains(args, "--standalone") || !slices.Contains(args, "--format") {
			return errors.New("OpenCode verification must use standalone JSON mode")
		}
		if s.openCodeInferenceError {
			fmt.Fprintln(out, `{"type":"error"}`)
		} else {
			fmt.Fprintln(out, `{"type":"text","part":{"text":"OK"}}`)
		}
		return nil
	case "git":
		if args[3] == "status" {
			if s.badStatus {
				return errors.New("guest status is unavailable")
			}
			if s.dirty {
				fmt.Fprintln(out, "?? untracked")
				return nil
			}
		}
		gitArgs := append([]string{"-C", guest}, args[3:]...)
		for i, arg := range gitArgs {
			if arg == sandboxSource+"/.git" {
				gitArgs[i] = filepath.Join(s.inspectRepo, ".git")
			}
		}
		return runCommand(ctx, nil, out, stderr, "git", gitArgs...)
	case "node", "/usr/bin/node":
		if args[1] == credentialsInGuest {
			if args[2] != s.inspectRepo {
				return errors.New("credential probe did not receive verification workspace")
			}
			mcp := "reference-absent"
			if s.gatewayConfigured {
				mcp = "guest-env-set-route-unverified"
			}
			fmt.Fprintf(out, `{"offline":true,"ssh":"absent","github":"placeholder","mcp":%q,"git":"ignore-only","other":"absent","files":"absent"}`, mcp)
			return nil
		}
		method, target, body := args[2], args[3], args[4]
		switch {
		case method == "DNS":
			fmt.Fprintln(out, "dns=fail")
		case method == "UDP":
			fmt.Fprintln(out, "udp=none")
		case strings.HasSuffix(target, "/v1/models") && !strings.Contains(target, "/api/"):
			fmt.Fprintln(out, "status=200\n"+modelResponse)
		case strings.HasSuffix(target, "/v1/chat/completions"):
			if strings.Contains(body, `"stream":true`) {
				fmt.Fprintln(out, "status=200\ndata: [DONE]")
			} else {
				fmt.Fprintln(out, `status=200
{"choices":[{"message":{"content":"ok"}}]}`)
			}
		default:
			u, err := url.Parse(target)
			if err != nil {
				return err
			}
			port := u.Port()
			if port == "" {
				port = "443"
			}
			if u.Query().Has("pi_sbx_probe") {
				host := u.Hostname()
				if host == "host.docker.internal" {
					host = "localhost"
				}
				s.blocked = append(s.blocked, policyLogEntry{
					Host: net.JoinHostPort(host, port), ProxyType: "forward", Reason: "no matching allow rule (default deny)", Count: 1,
				})
				fmt.Fprintln(out, "status=403\nsynthetic refusal")
			} else {
				s.blocked = append(s.blocked, policyLogEntry{Host: net.JoinHostPort(u.Hostname(), port) + u.RequestURI(), Count: 1})
				fmt.Fprintln(out, "status=403\nDenied by HTTP policy")
			}
		}
	case "sh":
		if strings.Contains(args[2], "git checkout") {
			for _, gitArgs := range [][]string{{"checkout", "-qb", "verify/inside"}, {"commit", "--allow-empty", "-qm", "inside"}} {
				if err := runCommand(ctx, nil, out, stderr, "git", append([]string{"-C", guest}, gitArgs...)...); err != nil {
					return err
				}
			}
		}
	case "true", "mount":
	default:
		return fmt.Errorf("unexpected guest command %v", args)
	}
	return nil
}

func (s *fakeSBX) called(action string) bool {
	for _, call := range s.calls {
		if len(call) > 1 && call[1] == action {
			return true
		}
	}
	return false
}

func testGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "commit.gpgSign=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
	raw, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, raw)
	}
	return strings.TrimSpace(string(raw))
}

func makeTestRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	testGit(t, repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "README"), []byte("test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	testGit(t, repo, "add", "README")
	testGit(t, repo, "commit", "-qm", "initial")
	return repo
}

func putFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func putConfig(t *testing.T, a *app, port string) {
	t.Helper()
	putFile(t, filepath.Join(a.home, "config.env"),
		"lmstudio_port="+port+"\nmodel_id=test-model\ncontext_window=8192\nmax_tokens=256\ncpus=2\nmemory=2g\n")
	putFile(t, filepath.Join(a.home, "setup.stamp"), "2026-11-30T13:45:00Z\n")
}

func putVerified(t *testing.T, a *app, port string) {
	t.Helper()
	digest, err := a.readDigest()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := a.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.port = port
	stamp, err := a.verificationStamp(fakeVersion, digest, cfg)
	if err != nil {
		t.Fatal(err)
	}
	putFile(t, filepath.Join(a.home, "verified.stamp"), stamp)
}

func requireError(t *testing.T, err error, substring string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), substring) {
		t.Fatalf("wanted error containing %q, got %v", substring, err)
	}
}

func TestSetupCheckDoesNotWriteOrApplySettings(t *testing.T) {
	a, fake, _ := newTestApp(t)
	a.home = filepath.Join(a.home, "absent")
	if err := a.execute([]string{"setup", "--check"}); err != nil {
		t.Fatal(err)
	}
	if !missingFile(a.home) {
		t.Fatal("setup --check created the state directory")
	}
	for _, call := range fake.calls {
		if slices.Contains(call, "set") || slices.Contains(call, "init") || slices.Contains(call, "restart") {
			t.Fatalf("setup --check mutated host state: %v", call)
		}
	}
	requireError(t, a.execute([]string{"ls"}), "pi-sbx setup")
}

const modelResponse = `{"data":[{"id":"test-model"}]}`

func lmPort(t *testing.T) string {
	t.Helper()
	return lmPortWithResponse(t, modelResponse)
}

func lmPortWithResponse(t *testing.T, response string) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/v1/models" {
			t.Errorf("unexpected LM Studio request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		fmt.Fprintln(w, response)
	}))
	t.Cleanup(server.Close)
	return server.URL[strings.LastIndex(server.URL, ":")+1:]
}

func TestSetupIsExplicitAndDiscoversOneModel(t *testing.T) {
	a, fake, _ := newTestApp(t)
	port := lmPort(t)
	path := filepath.Join(a.home, "config.env")
	putFile(t, path, "# keep this comment\nlmstudio_port="+port+"\nmodel_id=\n")
	fake.balanced = true
	requireError(t, a.execute([]string{"setup"}), "not deny-all")
	if !missingFile(filepath.Join(a.home, "setup.stamp")) {
		t.Fatal("setup stamp created before preset was accepted")
	}
	if err := a.execute([]string{"setup", "--set-preset", "deny-all"}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if expected := "# keep this comment\nlmstudio_port=" + port + "\nmodel_id=test-model\n"; string(raw) != expected {
		t.Fatalf("unexpected config after setup: %s", raw)
	}
	if !fake.called("daemon") || fake.called("create") {
		t.Fatalf("setup calls: %v", fake.calls)
	}
	if err := a.requireSetup(); err != nil {
		t.Fatal(err)
	}
}

func TestBuildAndRunFailClosed(t *testing.T) {
	a, fake, out := newTestApp(t)
	repo, err := filepath.EvalSymlinks(makeTestRepo(t))
	if err != nil {
		t.Fatal(err)
	}
	subdir := filepath.Join(repo, "nested", "path")
	if err := os.MkdirAll(subdir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(subdir)
	putConfig(t, a, "1234")
	if err := a.execute([]string{"build"}); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	kit := filepath.Join(a.home, "kit")
	path := filepath.Join(kit, agentDir, "models.json")
	raw, err := os.ReadFile(path)
	if err != nil || !json.Valid(raw) || !bytes.Contains(raw, []byte("http://127.0.0.1:1234/v1")) ||
		!bytes.Contains(raw, []byte(`"id": "test-model"`)) || !bytes.Contains(raw, []byte(`"contextWindow": 8192`)) {
		t.Fatalf("rendered models.json: %s (%v)", raw, err)
	}
	settings, err := os.ReadFile(filepath.Join(kit, agentDir, "settings.json"))
	if err != nil || !bytes.Contains(settings, []byte(`"defaultProjectTrust": "never"`)) ||
		!bytes.Contains(settings, []byte(`"enableInstallTelemetry": false`)) {
		t.Fatalf("rendered settings.json: %s (%v)", settings, err)
	}
	spec, err := os.ReadFile(filepath.Join(kit, "spec.yaml"))
	if err != nil || kitGrants.Match(spec) {
		t.Fatalf("rendered spec: %s (%v)", spec, err)
	}
	fake.badKit = true
	requireError(t, a.execute([]string{"build"}), "offline")
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(raw, after) {
		t.Fatalf("failed build changed the previous kit: %s (%v)", after, err)
	}
	fake.badKit = false

	requireError(t, a.execute([]string{"run", "--name", "test-run"}), "verify has not passed")
	putVerified(t, a, "1234")
	fake.driftedBrowser = true
	requireError(t, a.execute([]string{"run", "--name", "test-run"}), "browser.enabled")
	fake.driftedBrowser = false
	fake.allowExtra = true
	requireError(t, a.execute([]string{"run", "--name", "test-run"}), "whole-destination network allows")
	fake.allowExtra = false
	fake.malformedPolicy = true
	requireError(t, a.execute([]string{"run", "--name", "test-run"}), "cannot prove")
	fake.malformedPolicy = false
	putFile(t, filepath.Join(repo, ".env"), "example")
	requireError(t, a.execute([]string{"run", "--name", "test-run"}), "secret-looking path")
	if err := os.Remove(filepath.Join(repo, ".env")); err != nil {
		t.Fatal(err)
	}
	putFile(t, filepath.Join(kit, "spec.yaml"), "permissions:\n")
	requireError(t, a.execute([]string{"run", "--name", "test-run"}), "rendered file spec.yaml has changed")
	putFile(t, filepath.Join(kit, "spec.yaml"), string(spec))
	if fake.called("create") || fake.called("exec") {
		t.Fatalf("unsafe preflight invoked create or exec: %v", fake.calls)
	}

	fake.calls = nil
	fake.deniedChat = true
	requireError(t, a.execute([]string{"run", "--name", "test-run"}), "wanted allow")
	if !fake.called("create") || !fake.called("rm") || fake.called("exec") || len(fake.sandboxes) != 0 {
		t.Fatalf("policy failure did not remove the sandbox safely: %v", fake.calls)
	}

	fake.calls = nil
	fake.deniedChat = false
	requireError(t, a.execute([]string{"run", "--name", "test-run"}), "without a terminal")
	if fake.called("exec") {
		t.Fatalf("pi started without a tty: %v", fake.calls)
	}
	for _, call := range fake.calls {
		if len(call) > 1 && call[1] == "create" {
			expected := []string{"--no-input", "create", "--clone", "--name", "test-run", "--cpus", "2", "--memory", "2g",
				"--skills", "off", "--static-mcp", "none", kit, repo}
			if !slices.Equal(call, expected) {
				t.Fatalf("create flags drifted: %v", call)
			}
		}
	}
	if !fake.called("create") {
		t.Fatal("run did not create a clone")
	}

	a.terminal = true
	fake.calls = nil
	t.Chdir(t.TempDir())
	putFile(t, filepath.Join(repo, ".env"), "example")
	requireError(t, a.execute([]string{"attach", "test-run"}), "secret-looking path")
	if fake.called("exec") {
		t.Fatalf("attach started pi before checking the saved repo: %v", fake.calls)
	}
	if err := os.Remove(filepath.Join(repo, ".env")); err != nil {
		t.Fatal(err)
	}
	if err := a.execute([]string{"attach", "test-run"}); err != nil {
		t.Fatalf("attach: %v\n%s", err, out)
	}
	if !slices.Equal(fake.calls[len(fake.calls)-1], []string{"--no-input", "exec", "-it", "test-run", "--", "/usr/bin/node", sessionInGuest, "1234", repo, "pi"}) {
		t.Fatalf("failed to start pi through sbx: %v", fake.calls)
	}
}

func TestRunUsesCheckoutWithLegacyConfig(t *testing.T) {
	a, fake, _ := newTestApp(t)
	repo, err := filepath.EvalSymlinks(makeTestRepo(t))
	if err != nil {
		t.Fatal(err)
	}
	putConfig(t, a, "1234")
	path := filepath.Join(a.home, "config.env")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	putFile(t, path, string(raw)+"repo=/previous/checkout\n")
	if err := a.execute([]string{"build"}); err != nil {
		t.Fatal(err)
	}
	putVerified(t, a, "1234")
	a.terminal = true
	t.Chdir(t.TempDir())
	requireError(t, a.execute([]string{"run", "--name", "outside"}), "run pi-sbx from inside a Git repository")
	if fake.called("create") || fake.called("exec") {
		t.Fatalf("run outside a checkout invoked create or exec: %v", fake.calls)
	}
	t.Chdir(repo)
	if err := a.execute(nil); err != nil {
		t.Fatal(err)
	}
	for _, call := range fake.calls {
		if len(call) > 1 && call[1] == "create" {
			if got := call[len(call)-1]; got != repo {
				t.Fatalf("clone source = %q, want %q", got, repo)
			}
			return
		}
	}
	t.Fatal("default command did not create a sandbox")
}

func TestAttachChecksSavedAndLiveCloneModeAndPort(t *testing.T) {
	a, fake, _ := newTestApp(t)
	repo := makeTestRepo(t)
	putConfig(t, a, "5678")
	if err := a.execute([]string{"build"}); err != nil {
		t.Fatal(err)
	}
	putVerified(t, a, "5678")
	fake.sandboxes["old-port"] = ""
	path := a.statePath("old-port")
	putFile(t, path, "mode=clone\nrepo="+repo+"\nport=1234\n")
	requireError(t, a.execute([]string{"attach", "old-port"}), "LM Studio port")
	putFile(t, path, "mode=direct\nrepo="+repo+"\nport=5678\n")
	requireError(t, a.execute([]string{"attach", "old-port"}), "invalid clone-mode record")
	putFile(t, path, "mode=clone\nrepo="+repo+"\nport=5678\n")
	requireError(t, a.execute([]string{"attach", "old-port"}), "predates isolated pi sessions")
	putFile(t, path, "mode=clone\nrepo="+repo+"\nport=5678\nsession=loopback\n")
	fake.inspectRepo = repo
	fake.directInspect = true
	requireError(t, a.execute([]string{"attach", "old-port"}), "does not report clone mode")
	if fake.called("exec") || fake.called("create") {
		t.Fatalf("attach entered or created a sandbox after a failed check: %v", fake.calls)
	}
}

func TestCollectAndPreserveKeepHostBranch(t *testing.T) {
	a, fake, out := newTestApp(t)
	host := makeTestRepo(t)
	guest := t.TempDir()
	testGit(t, host, "clone", "-q", host, guest)
	testGit(t, guest, "checkout", "-qb", "feature/nested")
	putFile(t, filepath.Join(guest, ".github", "workflows", "change.yaml"), "name: example\n")
	testGit(t, guest, "add", ".github")
	testGit(t, guest, "commit", "-qm", "guest change")
	tip := testGit(t, guest, "rev-parse", "HEAD")
	testGit(t, host, "remote", "add", "sandbox-kept", guest)
	putConfig(t, a, "1234")
	putFile(t, a.statePath("kept"), "mode=clone\nrepo="+host+"\nport=1234\n")
	fake.sandboxes["kept"] = guest
	fake.dirty = true

	if err := a.execute([]string{"collect", "kept"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"feature/nested", "review before running on the host", "sandbox has uncommitted"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("collect omitted %q:\n%s", want, out)
		}
	}
	requireError(t, a.execute([]string{"rm", "kept", "--preserve"}), "uncommitted work")
	fake.dirty = false
	fake.badStatus = true
	requireError(t, a.execute([]string{"rm", "kept"}), "worktree could not be inspected")
	fake.badStatus = false
	requireError(t, a.execute([]string{"rm", "kept"}), "fetched commits are not on a local branch")
	if fake.called("rm") {
		t.Fatalf("refused removal reached sbx rm: %v", fake.calls)
	}
	if err := a.execute([]string{"rm", "--preserve", "kept"}); err != nil {
		t.Fatal(err)
	}
	if got := testGit(t, host, "rev-parse", "refs/heads/preserve/kept/feature/nested"); got != tip {
		t.Fatalf("preserved tip %s, want %s", got, tip)
	}
	if !missingFile(a.statePath("kept")) || !fake.called("rm") || testGit(t, host, "branch", "--show-current") != "main" {
		t.Fatalf("unexpected state after preservation: %v", fake.calls)
	}
}

func TestRemoveFetchFailureRequiresExplicitDiscard(t *testing.T) {
	a, fake, _ := newTestApp(t)
	host := makeTestRepo(t)
	testGit(t, host, "remote", "add", "sandbox-broken", filepath.Join(t.TempDir(), "missing"))
	putConfig(t, a, "1234")
	putFile(t, a.statePath("broken"), "mode=clone\nrepo="+host+"\nport=1234\n")
	for _, args := range [][]string{{"rm", "broken"}, {"rm", "broken", "--preserve"}} {
		requireError(t, a.execute(args), "commits could not be fetched")
	}
	if fake.called("rm") {
		t.Fatal("rm reached sbx despite failed fetch")
	}
	if err := a.execute([]string{"rm", "broken", "--discard"}); err != nil {
		t.Fatal(err)
	}
	if !fake.called("rm") || !missingFile(a.statePath("broken")) {
		t.Fatal("explicit discard did not remove sandbox and record")
	}
}

func TestSafeRemovalRejectsDetachedGuestHead(t *testing.T) {
	a, fake, _ := newTestApp(t)
	host := makeTestRepo(t)
	guest := t.TempDir()
	testGit(t, host, "clone", "-q", host, guest)
	testGit(t, guest, "checkout", "--detach", "-q")
	testGit(t, guest, "commit", "--allow-empty", "-qm", "detached work")
	testGit(t, host, "remote", "add", "sandbox-detached", guest)
	putConfig(t, a, "1234")
	putFile(t, a.statePath("detached"), "mode=clone\nrepo="+host+"\nport=1234\n")
	fake.sandboxes["detached"] = guest

	for _, args := range [][]string{{"collect", "detached"}, {"rm", "detached"}, {"rm", "detached", "--preserve"}} {
		requireError(t, a.execute(args), "detached or unreadable HEAD")
	}
	if fake.called("rm") {
		t.Fatal("safe removal deleted a detached guest commit")
	}
	if err := a.execute([]string{"rm", "detached", "--discard"}); err != nil {
		t.Fatal(err)
	}
}

func TestSafeRemovalWaitsForPiAndStopsGuestWriters(t *testing.T) {
	a, fake, _ := newTestApp(t)
	host := makeTestRepo(t)
	guest := t.TempDir()
	testGit(t, host, "clone", "-q", host, guest)
	testGit(t, host, "remote", "add", "sandbox-active", guest)
	putConfig(t, a, "1234")
	putFile(t, a.statePath("active"), "mode=clone\nrepo="+host+"\nport=1234\n")
	fake.sandboxes["active"] = guest

	session, err := a.lockSession("active")
	if err != nil {
		t.Fatal(err)
	}
	requireError(t, a.execute([]string{"rm", "active"}), "active pi session")
	if fake.called("rm") || fake.called("stop") {
		t.Fatal("safe removal touched an active guest")
	}
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
	if err := a.execute([]string{"rm", "active"}); err != nil {
		t.Fatal(err)
	}
	if !fake.called("stop") || !fake.called("rm") {
		t.Fatal("safe removal did not quiesce and remove the guest")
	}
}

func TestVerifyStampAndSandboxCleanup(t *testing.T) {
	a, fake, out := newTestApp(t)
	port := lmPort(t)
	t.Chdir(t.TempDir())
	putConfig(t, a, port)
	putVerified(t, a, port)
	fake.driftedBrowser = true
	requireError(t, a.execute([]string{"verify"}), "browser.enabled")
	stamp := filepath.Join(a.home, "verified.stamp")
	if !missingFile(stamp) || fake.called("create") {
		t.Fatal("failed verify kept a stamp or created a sandbox")
	}
	fake.driftedBrowser = false
	fake.simulateVM = true
	fake.calls = nil
	if err := a.execute([]string{"verify"}); err != nil {
		t.Fatalf("verify: %v\n%s", err, out)
	}
	if !strings.Contains(out.String(), "[PASS] sandbox created and policy accepted") ||
		!strings.Contains(out.String(), "== filesystem") || !strings.Contains(out.String(), "== network") {
		t.Fatalf("verify stopped before sandbox checks: %s", out)
	}
	for _, label := range []string{"GitHub", "GitHub API", "OpenAI", "Anthropic", "example.com", "raw IP 1.1.1.1", "other host port", "host port 22"} {
		if !strings.Contains(out.String(), "[PASS] "+label+" is blocked (confirmed by sbx policy log)") {
			t.Errorf("verify missed the forward denial for %s", label)
		}
	}
	if missingFile(stamp) || len(fake.sandboxes) != 0 {
		t.Fatalf("verify failed to record success or clean up the sandbox: %s", out)
	}
	work, err := filepath.Glob(filepath.Join(a.home, "verify.*"))
	if err != nil || len(work) != 0 {
		t.Fatalf("verify left work directories: %v %v", work, err)
	}
	for _, call := range fake.calls {
		if slices.Contains(call, "-it") || slices.Contains(call, "pi") {
			t.Fatalf("verify executed pi: %v", call)
		}
	}
}

func TestStateRecordRejectsAmbiguousLines(t *testing.T) {
	a, _, _ := newTestApp(t)
	putConfig(t, a, "1234")
	putVerified(t, a, "1234")
	digest, err := a.readDigest()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := a.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if err := a.requireVerified(fakeVersion, digest, cfg); err != nil {
		t.Fatal(err)
	}
	stamp := filepath.Join(a.home, "verified.stamp")
	raw, err := os.ReadFile(stamp)
	if err != nil {
		t.Fatal(err)
	}
	putFile(t, stamp, string(raw)+"verification=2\n")
	requireError(t, a.requireVerified(fakeVersion, digest, cfg), `duplicate key "verification"`)

	repo := makeTestRepo(t)
	putFile(t, a.statePath("same"), "mode=clone\nmode=clone\nrepo="+repo+"\nport=1234\nsession=loopback\n")
	_, err = a.sandboxRecord("same")
	requireError(t, err, `duplicate key "mode"`)

	putFile(t, a.statePath("bad"), "mode=clone\nrepo\n")
	_, err = a.sandboxRecord("bad")
	requireError(t, err, "expected key=value")
}

func TestVerifyConfiguredGateway(t *testing.T) {
	for _, tc := range []struct {
		name, diagnostic string
		servers          []string
		reachable        bool
		passes           bool
	}{
		{name: "empty and unreachable", diagnostic: "[PASS] MCP sentinel and gateway configuration (gateway-static-empty)", passes: true},
		{name: "reachable", reachable: true, diagnostic: "[FAIL] Docker MCP gateway is unreachable"},
		{name: "attached server", servers: []string{"fixture"}, diagnostic: "[FAIL] MCP sentinel and gateway configuration (gateway-servers-present)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, fake, out := newTestApp(t)
			t.Chdir(t.TempDir())
			port := lmPort(t)
			putConfig(t, a, port)
			putVerified(t, a, port)
			fake.simulateVM = true
			fake.gatewayConfigured = true
			fake.gatewayServers = tc.servers
			fake.sessionReachable = tc.reachable
			err := a.execute([]string{"verify"})
			if tc.passes && err != nil {
				t.Fatal(err)
			}
			if !tc.passes {
				requireError(t, err, "verify failed")
			}
			if !strings.Contains(out.String(), tc.diagnostic) {
				t.Fatal("missing gateway diagnostic")
			}
			if missingFile(filepath.Join(a.home, "verified.stamp")) == tc.passes || len(fake.sandboxes) != 0 {
				t.Fatal("unexpected verification stamp or sandbox state")
			}
		})
	}
}
