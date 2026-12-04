package pisbx

import (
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

	assets "github.com/y-writings/agent-sandbox-templates"
)

func TestInspectWorkspaceClone(t *testing.T) {
	a, _, _ := newTestApp(t)
	repo := t.TempDir()
	dir, _ := json.Marshal(repo)
	other, _ := json.Marshal(t.TempDir())
	// Redacted v0.55.0 inspect fields from Docker's release CLI. The daemon
	// reports source_repo_dir for clone mode, while both modes report workspace.
	clone := fmt.Sprintf(`{"name":"redacted","workspace":%s,"source_repo_dir":%s,"auth_mode":"none","network_policy":{"mode":"deny-all"}}`, dir, dir)
	for _, tt := range []struct{ name, raw, want string }{
		{"clone", clone, ""},
		{"direct mount", fmt.Sprintf(`{"workspace":%s}`, dir), "does not report clone mode"},
		{"unrelated clone field", `{"network_policy":{"mode":"clone"},"clone_path":"/unrelated"}`, "does not report clone mode"},
		{"missing workspace", fmt.Sprintf(`{"source_repo_dir":%s}`, dir), "does not report clone mode"},
		{"wrong checkout", fmt.Sprintf(`{"workspace":%s,"source_repo_dir":%s}`, dir, other), "does not match"},
		{"duplicate source", strings.TrimSuffix(clone, "}") + fmt.Sprintf(`,"SOURCE_REPO_DIR":%s}`, dir), "ambiguous clone workspace"},
		{"writable source mount", strings.TrimSuffix(clone, "}") + fmt.Sprintf(`,"host_mounts":[{"host_path":%s,"container_target":"/workspace","read_only":false}]}`, dir), "writable mount"},
		{"detached", strings.TrimSuffix(clone, "}") + `,"detached":true}`, "does not match"},
		{"bad JSON", `{"workspace":`, "did not return a JSON object"},
		{"command failed", "", "could not get sandbox JSON"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a.runCommand = func(_ context.Context, _ io.Reader, stdout, _ io.Writer, _ string, _ ...string) error {
				if tt.raw == "" {
					return errors.New("inspect unavailable")
				}
				fmt.Fprintln(stdout, tt.raw)
				return nil
			}
			_, err := a.inspectWorkspace("redacted", repo)
			if tt.want != "" {
				requireError(t, err, tt.want)
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDeniedProbeRequiresNewMatchingPolicyEvidence(t *testing.T) {
	const denied = "status=403\nBlocked by network policy: domain api.github.com:443\n  detail: no matching allow rule — blocked by default deny policy\n"
	const blocked = `{"blocked":[{"host":"api.github.com:443","count":1}],"allowed":[]}`
	const dns = `{"blocked":[{"host":"api.github.com","reason":"DNS lookup blocked by proxy policy","count":1}],"allowed":[]}`
	const empty = `{"blocked":[],"allowed":[]}`
	const unfamiliar = "status=403\nforbidden"
	const forwardEntry = `{"host":"api.github.com:443","proxy_type":"forward","reason":"no matching allow rule (default deny)","count":1}`
	const forward = `{"blocked":[` + forwardEntry + `],"allowed":[]}`
	for _, tt := range []struct {
		name, response, before, after string
		execErr, pass                 bool
	}{
		{"explicit refusal", denied, `{"blocked":null}`, blocked, false, true},
		{"DNS policy refusal", "error=dns", `{"blocked":[]}`, dns, false, true},
		{"bare DNS error", "error=dns", `{"blocked":[]}`, blocked, false, false},
		{"connection failure with matching refusal", "error=connection", `{"blocked":[]}`, blocked, false, true},
		{"proxy tunnel with matching refusal", "error=proxy-tunnel", `{"blocked":[]}`, blocked, false, true},
		{"proxy tunnel without policy refusal", "error=proxy-tunnel", `{"blocked":[]}`, `{"blocked":[]}`, false, false},
		{"wrong host", denied, `{"blocked":[]}`, `{"blocked":[{"host":"github.com:443","count":1}]}`, false, false},
		{"wrong URL path", denied, `{"blocked":[]}`, `{"blocked":[{"host":"api.github.com:443/repos","count":1}]}`, false, false},
		{"stale entry", denied, blocked, blocked, false, false},
		{"missing log", denied, `{}`, blocked, false, false},
		{"upstream forbidden", "status=403\npermission denied by server policy", `{"blocked":[]}`, blocked, false, false},
		{"single forward default denial", unfamiliar, empty, forward, false, true},
		{"upstream forbidden with no refusal", unfamiliar, empty, empty, false, false},
		{"authority without a proxy kind or reason", unfamiliar, empty, blocked, false, false},
		{"forward log without allowed snapshot", unfamiliar, `{"blocked":[]}`, forward, false, false},
		{"unrelated forward denial", unfamiliar, empty, strings.Replace(forward, "api.github.com:443", "github.com:443", 1), false, false},
		{"different forward port", unfamiliar, empty, strings.Replace(forward, ":443", ":444", 1), false, false},
		{"different proxy kind", unfamiliar, empty, strings.Replace(forward, "forward", "reverse", 1), false, false},
		{"different policy reason", unfamiliar, empty, strings.Replace(forward, "no matching allow rule (default deny)", "unavailable", 1), false, false},
		{"stale forward denial", unfamiliar, forward, forward, false, false},
		{"multiple forward requests", unfamiliar, empty, strings.Replace(forward, `"count":1`, `"count":2`, 1), false, false},
		{"multiple forward events", unfamiliar, empty, `{"blocked":[` + forwardEntry + `,` + forwardEntry + `],"allowed":[]}`, false, false},
		{"conflicting allow at a different path", unfamiliar, empty, `{"blocked":[` + forwardEntry + `],"allowed":[{"host":"api.github.com:443/other","count":1}]}`, false, false},
		{"previous allow", unfamiliar, `{"blocked":[],"allowed":[{"host":"api.github.com:443","count":1}]}`, forward, false, false},
		{"bad gateway", "status=502\nupstream error", `{"blocked":[]}`, blocked, false, false},
		{"service unavailable", "status=503\nblocked by policy", `{"blocked":[]}`, blocked, false, false},
		{"timeout", "error=timeout", `{"blocked":[]}`, blocked, false, false},
		{"execution failed", denied, `{"blocked":[]}`, blocked, true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a, _, out := newTestApp(t)
			log := tt.before
			a.runCommand = func(_ context.Context, _ io.Reader, stdout, _ io.Writer, _ string, args ...string) error {
				if args[1] == "policy" && slices.Contains(args, "log") && slices.Contains(args, "sandbox") {
					fmt.Fprintln(stdout, log)
					return nil
				}
				if args[1] != "exec" || !slices.ContainsFunc(args, func(arg string) bool { return strings.HasPrefix(arg, "https://api.github.com/user?pi_sbx_probe=") }) {
					return fmt.Errorf("unexpected command: %v", args)
				}
				log = tt.after
				fmt.Fprintln(stdout, tt.response)
				if tt.execErr {
					return errors.New("failed to exec")
				}
				return nil
			}
			v := verification{a: a, name: "sandbox"}
			v.checkDenied("GitHub API", "GET", "https://api.github.com/user", "")
			if (v.passed == 1) != tt.pass || !tt.pass && !strings.Contains(out.String(), "policy denial could not be confirmed") {
				t.Fatalf("unexpected probe verdict: %s", out)
			}
		})
	}
}

// Synthetic snapshots exercise correlation independently of the real v0.55.0
// log format. An authority-only record cannot identify an unfamiliar 403.
func TestMarkedRefusal(t *testing.T) {
	target, err := url.Parse("http://host.docker.internal:22/?pi_sbx_probe=test")
	if err != nil {
		t.Fatal(err)
	}
	exact := policyLogEntry{Host: "localhost:22/?pi_sbx_probe=test", Count: 1}
	for _, tc := range []struct {
		name          string
		before, after policySnapshot
		want          bool
	}{
		{"one new exact refusal", policySnapshot{}, policySnapshot{Blocked: []policyLogEntry{exact}}, true},
		{"stale", policySnapshot{Blocked: []policyLogEntry{exact}}, policySnapshot{Blocked: []policyLogEntry{exact}}, false},
		{"conflicting allowed", policySnapshot{}, policySnapshot{Blocked: []policyLogEntry{exact}, Allowed: []policyLogEntry{exact}}, false},
		{"duplicate refusal", policySnapshot{}, policySnapshot{Blocked: []policyLogEntry{exact, exact}}, false},
		{"multiple requests", policySnapshot{}, policySnapshot{Blocked: []policyLogEntry{{Host: exact.Host, Count: 2}}}, false},
		{"other port", policySnapshot{}, policySnapshot{Blocked: []policyLogEntry{{Host: "localhost:23/?pi_sbx_probe=test", Count: 1}}}, false},
		{"other probe", policySnapshot{}, policySnapshot{Blocked: []policyLogEntry{{Host: "localhost:22/?pi_sbx_probe=other", Count: 1}}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := markedRefusal(tc.before, tc.after, target); got != tc.want {
				t.Errorf("markedRefusal = %v, want %v", got, tc.want)
			}
		})
	}
}

func copyGuestScript(t *testing.T, file string) (node, script string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node is needed to exercise the guest probe")
	}
	raw, err := assets.Pi.ReadFile(kitSource + "/files/home/" + file)
	if err != nil {
		t.Fatal(err)
	}
	script = filepath.Join(t.TempDir(), file)
	putFile(t, script, string(raw))
	return node, script
}

func TestGuestProbeDoesNotAuthenticateAndReportsTimeout(t *testing.T) {
	node, script := copyGuestScript(t, filepath.Base(probeInGuest))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Proxy-Authorization") != "" {
			t.Error("guest probe sent an authentication header")
		}
		if r.URL.Path == "/slow" {
			<-r.Context().Done()
			return
		}
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	for _, tt := range []struct{ path, timeout, want string }{
		{"/user", "5000", "status=503"}, {"/slow", "120", "error=timeout"},
	} {
		cmd := exec.Command(node, script, "GET", srv.URL+tt.path, "", tt.timeout)
		cmd.Env = append(os.Environ(), "GH_TOKEN=synthetic-test-value")
		output, err := cmd.CombinedOutput()
		if err != nil || !strings.HasPrefix(string(output), tt.want+"\n") {
			t.Fatalf("%s probe: %q, %v", tt.path, output, err)
		}
	}
}

func TestGuestProbeReportsFailedProxyTunnel(t *testing.T) {
	node, script := copyGuestScript(t, filepath.Base(probeInGuest))
	if err := exec.Command(node, "--use-env-proxy", "-e", "").Run(); err != nil {
		t.Skip("Node does not support the environment proxy used by sbx")
	}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != "api.github.invalid:443" ||
			r.Header.Get("Authorization") != "" || r.Header.Get("Proxy-Authorization") != "" {
			t.Error("unexpected proxy tunnel request")
		}
		http.Error(w, "Blocked by network policy: domain api.github.invalid:443", http.StatusForbidden)
	}))
	t.Cleanup(proxy.Close)
	cmd := exec.Command(node, script, "GET", "https://api.github.invalid/user", "", "5000")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "NODE_USE_ENV_PROXY=1", "HTTPS_PROXY=" + proxy.URL, "GH_TOKEN=synthetic-test-value"}
	output, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(output)) != "error=proxy-tunnel" {
		t.Fatalf("guest proxy probe: %q, %v", output, err)
	}
}

func TestGuestProbeSendsRequestToPort22(t *testing.T) {
	node, script := copyGuestScript(t, filepath.Base(probeInGuest))
	if err := exec.Command(node, "--use-env-proxy", "-e", "").Run(); err != nil {
		t.Skip("Node does not support the environment proxy used by sbx")
	}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Host != "sandbox-probe.invalid:22" {
			t.Error("proxy did not receive a request targeting port 22")
		}
		http.Error(w, "Blocked by local rule for sandbox-probe.invalid:22", http.StatusForbidden)
	}))
	t.Cleanup(proxy.Close)
	cmd := exec.Command(node, script, "TCP", "http://sandbox-probe.invalid:22/", "", "5000")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "NODE_USE_ENV_PROXY=1", "HTTP_PROXY=" + proxy.URL}
	output, err := cmd.CombinedOutput()
	if err != nil || !strings.HasPrefix(string(output), "status=403\nBlocked by local rule") {
		t.Fatalf("guest port 22 probe: %q, %v", output, err)
	}
}

func TestGuestCredentialProbe(t *testing.T) {
	node, script := copyGuestScript(t, filepath.Base(credentialsInGuest))
	guestHome := t.TempDir()
	scope := filepath.Join(guestHome, ".gitconfig_ignore_scope")
	ignoreOnly := "[core]\n\texcludesFile = " + filepath.Join(guestHome, ".gitignore_workdir") + "\n"
	gitInclude := []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=include.path", "GIT_CONFIG_VALUE_0=" + scope}
	putFile(t, scope, ignoreOnly)
	socketDir, err := os.MkdirTemp("", "sbx-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	listen := func(name string) *net.UnixListener {
		t.Helper()
		listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(socketDir, name), Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		return listener
	}
	active := listen("agent.sock")
	t.Cleanup(func() { _ = active.Close() })
	stale := listen("stale.sock")
	stale.SetUnlinkOnClose(false)
	if err := stale.Close(); err != nil {
		t.Fatal(err)
	}
	loop := filepath.Join(socketDir, "loop")
	if err := os.Symlink(loop, loop); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, field, want string
		env               []string
	}{
		{"SSH absent", "ssh", "absent", nil},
		{"SSH empty", "ssh", "empty", []string{"SSH_AUTH_SOCK="}},
		{"SSH missing path", "ssh", "invalid", []string{"SSH_AUTH_SOCK=" + filepath.Join(socketDir, "missing")}},
		{"SSH regular file", "ssh", "invalid", []string{"SSH_AUTH_SOCK=" + scope}},
		{"SSH stale socket", "ssh", "invalid", []string{"SSH_AUTH_SOCK=" + filepath.Join(socketDir, "stale.sock")}},
		{"SSH live socket", "ssh", "reachable", []string{"SSH_AUTH_SOCK=" + filepath.Join(socketDir, "agent.sock")}},
		{"SSH indeterminate path", "ssh", "unknown", []string{"SSH_AUTH_SOCK=" + loop}},
		{"GitHub dummy", "github", "placeholder", []string{"GH_TOKEN=gho_sbxproxymanaged000000000000000000000"}},
		{"GitHub unknown", "github", "unexpected", []string{"GH_TOKEN=synthetic-test-value"}},
		{"proxy-backed credential", "other", "unexpected", []string{"SBX_CRED_GITHUB_MODE=apikey"}},
		{"MCP dummy", "mcp", "placeholder", []string{"MCP_SENTINEL_TOKEN_NAME=proxy-managed"}},
		{"MCP missing reference", "mcp", "reference-absent", []string{"MCP_SENTINEL_TOKEN_NAME=MCP_GATEWAY_TOKEN"}},
		{"MCP empty reference", "mcp", "reference-empty", []string{"MCP_SENTINEL_TOKEN_NAME=MCP_GATEWAY_TOKEN", "MCP_GATEWAY_TOKEN="}},
		{"MCP populated reference", "mcp", "reference-set", []string{"MCP_SENTINEL_TOKEN_NAME=MCP_GATEWAY_TOKEN", "MCP_GATEWAY_TOKEN=synthetic-test-value"}},
		{"MCP gateway configured", "mcp", "guest-env-set-route-unverified", []string{"MCP_SENTINEL_TOKEN_NAME=proxy-managed", "MCP_GATEWAY_URL=http://host.invalid/"}},
		{"MCP gateway with token", "mcp", "reference-set", []string{"MCP_SENTINEL_TOKEN_NAME=proxy-managed", "MCP_GATEWAY_URL=http://host.invalid/", "MCP_GATEWAY_TOKEN=synthetic-test-value"}},
		{"MCP gateway absent", "mcp", "absent", nil},
		{"MCP unknown sentinel", "mcp", "unknown", []string{"MCP_SENTINEL_TOKEN_NAME=UNKNOWN_SENTINEL"}},
		{"Git workspace ignore", "git", "ignore-only", gitInclude},
		{"Git missing pair", "git", "indexed-malformed", gitInclude[:2]},
		{"Git exclusion value with credential", "git", "indexed-include", []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=include.path", "GIT_CONFIG_VALUE_0=synthetic-test-value"}},
		{"Git credential helper", "git", "indexed-credential", []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=credential.helper", "GIT_CONFIG_VALUE_0=synthetic-test-value"}},
		{"Git parameters", "git", "parameters-present", []string{"GIT_CONFIG_PARAMETERS=synthetic-test-value"}},
		{"Git scoped header", "git", "indexed-auth-header", []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.synthetic-test-value.extraHeader", "GIT_CONFIG_VALUE_0=synthetic-test-value"}},
		{"other credentials", "other", "unexpected", []string{"CUSTOM_API_TOKEN=synthetic-test-value"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cmd := exec.Command(node, script)
			cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + guestHome, "PI_OFFLINE=1"}, tt.env...)
			output, err := cmd.CombinedOutput()
			var report map[string]any
			if err != nil || json.Unmarshal(output, &report) != nil || report[tt.field] != tt.want || report["offline"] != true {
				t.Fatalf("credential probe: wanted %s=%s, got %+v (%v)", tt.field, tt.want, report, err)
			}
			for _, private := range []string{socketDir, scope, "synthetic-test-value", "UNKNOWN_SENTINEL", "host.invalid"} {
				if strings.Contains(string(output), private) {
					t.Fatal("guest probe published private input")
				}
			}
		})
	}
	putFile(t, scope, ignoreOnly+"[include]\n\tpath = /fixture/credential-config\n")
	cmd := exec.Command(node, script)
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + guestHome}, gitInclude...)
	output, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(output), `"git":"include-include"`) || strings.Contains(string(output), "/fixture/credential-config") {
		t.Fatal("the guest probe did not reject an unexpected Git include without printing its value")
	}
}

func TestGuestGitIgnoreIncludes(t *testing.T) {
	node, script := copyGuestScript(t, filepath.Base(credentialsInGuest))
	home := t.TempDir()
	scope := filepath.Join(home, ".gitconfig_ignore_scope")
	workdir := filepath.Join(home, ".gitconfig_workdir")
	include := "[include]\n\tpath = " + workdir + "\n"
	ignore := "[core]\n\texcludesFile = " + filepath.Join(home, ".gitignore_workdir") + "\n"
	for _, tc := range []struct{ name, root, nested, want string }{
		{"known bounded include", include, ignore, "ignore-only"},
		{"missing include", include, "", "nested-include-unreadable"},
		{"conditional include", "[includeIf \"gitdir:/fixture/\"]\n\tpath = " + workdir + "\n", ignore, "include-conditional"},
		{"nested credential", include, ignore + "[credential]\n\thelper = private-fixture\n", "nested-include-credential"},
		{"nested auth header", include, ignore + "[http]\n\textraHeader = private-fixture\n", "nested-include-auth-header"},
		{"nested include", include, include, "nested-include-include"},
		{"wrong ignore target", include, "[core]\n\texcludesFile = /private-fixture\n", "nested-include-ignore-mismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_ = os.Remove(workdir)
			putFile(t, scope, tc.root)
			if tc.nested != "" {
				putFile(t, workdir, tc.nested)
			}
			cmd := exec.Command(node, script)
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=include.path", "GIT_CONFIG_VALUE_0=" + scope}
			output, err := cmd.CombinedOutput()
			var report struct{ Git string }
			if err != nil || json.Unmarshal(output, &report) != nil || report.Git != tc.want ||
				strings.Contains(string(output), "private-fixture") || strings.Contains(string(output), home) {
				t.Fatalf("guest Git classification = %q, want %q (%v)", report.Git, tc.want, err)
			}
		})
	}
}

func TestGuestCloneScopedGitIgnore(t *testing.T) {
	node, script := copyGuestScript(t, filepath.Base(credentialsInGuest))
	home := t.TempDir()
	repo, otherRepo := t.TempDir(), t.TempDir()
	scope := filepath.Join(home, ".gitconfig_ignore_scope")
	target := filepath.Join(home, ".gitconfig_workspace_ignore")
	legacyTarget := filepath.Join(home, ".gitconfig_global")
	ignore := filepath.Join(home, ".gitignore_global")
	ignoreOnly := fmt.Sprintf("[core]\n\texcludesFile = %q\n", ignore)
	conditional := func(condition, file string) string {
		return fmt.Sprintf("[includeIf %q]\n\tpath = %q\n", condition, file)
	}
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=include.path", "GIT_CONFIG_VALUE_0=" + scope}
	for _, dir := range []string{repo, otherRepo} {
		cmd := exec.Command("git", "init", "-q", dir)
		cmd.Env = env[:3]
		if raw, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git init: %v (%s)", err, raw)
		}
	}
	gitDir, err := filepath.EvalSymlinks(filepath.Join(repo, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	repoAlias := filepath.Join(home, "clone_alias")
	if err := os.Symlink(repo, repoAlias); err != nil {
		t.Fatal(err)
	}
	exact := conditional("gitdir:"+gitDir, target)
	putFile(t, ignore, "ignored.txt\n")
	putFile(t, legacyTarget, ignoreOnly)
	for _, tc := range []struct{ name, root, nested, want string }{
		{"sbx v0.55 workspace ignore", exact, ignoreOnly, "ignore-only"},
		{"legacy global ignore", conditional("gitdir:"+gitDir, legacyTarget), "", "ignore-only"},
		{"other clone", conditional("gitdir:"+filepath.Join(otherRepo, ".git"), target), ignoreOnly, "include-conditional"},
		{"alias condition", conditional("gitdir:"+filepath.Join(repoAlias, ".git"), target), ignoreOnly, "include-conditional"},
		{"wildcard", conditional("gitdir:"+repo+"/*", target), ignoreOnly, "include-conditional"},
		{"trailing slash", conditional("gitdir:"+gitDir+"/", target), ignoreOnly, "include-conditional"},
		{"case insensitive", conditional("gitdir/i:"+gitDir, target), ignoreOnly, "include-conditional"},
		{"unexpected target", conditional("gitdir:"+gitDir, filepath.Join(home, ".gitconfig")), ignoreOnly, "include-conditional"},
		{"second include", exact + exact, ignoreOnly, "include-conditional"},
		{"missing target", exact, "", "nested-include-unreadable"},
		{"nested include", exact, exact, "nested-include-include"},
		{"nested credential", exact, ignoreOnly + "[credential]\n\thelper = private-fixture\n", "nested-include-credential"},
		{"nested auth header", exact, ignoreOnly + "[http]\n\textraHeader = private-fixture\n", "nested-include-auth-header"},
		{"wrong ignore", exact, "[core]\n\texcludesFile = /private-fixture\n", "nested-include-ignore-mismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_ = os.Remove(target)
			putFile(t, scope, tc.root)
			if tc.nested != "" {
				putFile(t, target, tc.nested)
			}
			cmd := exec.Command(node, script, repoAlias)
			cmd.Env = env
			output, err := cmd.CombinedOutput()
			var report struct{ Git string }
			if err != nil || json.Unmarshal(output, &report) != nil || report.Git != tc.want ||
				strings.Contains(string(output), "private-fixture") || strings.Contains(string(output), home) || strings.Contains(string(output), repo) {
				t.Fatalf("guest Git classification = %q, want %q (%v)", report.Git, tc.want, err)
			}
			if tc.want == "ignore-only" {
				for _, check := range []struct{ dir, file, want string }{
					{repo, "ignored.txt", "ignored.txt\n"},
					{repo, "control.txt", ""},
					{otherRepo, "ignored.txt", ""},
				} {
					cmd := exec.Command("git", "-C", check.dir, "check-ignore", "--", check.file)
					cmd.Env = env
					got, err := cmd.Output()
					var exit *exec.ExitError
					if string(got) != check.want || check.want != "" && err != nil ||
						check.want == "" && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
						t.Fatalf("unexpected effective ignore for %s: %q (%v)", check.file, got, err)
					}
				}
			}
		})
	}
}

func TestMCPInventoryStatus(t *testing.T) {
	for _, tc := range []struct {
		name, output, want string
		configured         bool
	}{
		{"disabled", `{"mcp_gateway":false}`, "gateway-disabled", false},
		{"disabled but configured", `{"mcp_gateway":false}`, "gateway-environment-mismatch", true},
		{"enabled but unconfigured", `{"mcp_gateway":true,"mcp_mode":"static","mcp_servers":[]}`, "gateway-environment-mismatch", false},
		{"empty static", `{"mcp_gateway":true,"mcp_mode":"static","mcp_servers":[]}`, "gateway-static-empty-tools-unverified", true},
		{"dynamic", `{"mcp_gateway":true,"mcp_mode":"dynamic","mcp_servers":[]}`, "gateway-dynamic", true},
		{"attached", `{"mcp_gateway":true,"mcp_mode":"static","mcp_servers":["private-fixture"]}`, "gateway-servers-present", true},
		{"missing gateway field", `{"mcp_mode":"static","mcp_servers":[]}`, "guest-env-set-route-unverified", true},
		{"missing mode", `{"mcp_gateway":true,"mcp_servers":[]}`, "guest-env-set-route-unverified", true},
		{"missing servers", `{"mcp_gateway":true,"mcp_mode":"static"}`, "guest-env-set-route-unverified", true},
		{"unavailable servers", `{"mcp_gateway":true,"mcp_mode":"static","mcp_servers":null}`, "guest-env-set-route-unverified", true},
		{"ambiguous servers", `{"mcp_gateway":true,"mcp_mode":"static","MCP_SERVERS":["private-fixture"],"mcp_servers":[]}`, "guest-env-set-route-unverified", true},
		{"invalid document", `{"mcp_gateway":false}{}`, "guest-env-set-route-unverified", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := mcpInventoryStatus([]byte(tc.output), tc.configured); got != tc.want {
				t.Errorf("mcpInventoryStatus = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestGuestMCPToolInventory(t *testing.T) {
	node, script := copyGuestScript(t, filepath.Base(credentialsInGuest))
	const unverified = "gateway-static-empty-tools-unverified"
	for _, tc := range []struct {
		name, list, want string
		sse, resources   bool
	}{
		{name: "empty JSON", list: `{"tools":[]}`, want: "gateway-static-no-exposed-capabilities"},
		{name: "empty SSE", list: `{"tools":[]}`, want: "gateway-static-no-exposed-capabilities", sse: true},
		{name: "built-in tool", list: `{"tools":[{"name":"private-fixture"}]}`, want: "gateway-tools-present"},
		{name: "built-in tool and resource capability", list: `{"tools":[{"name":"private-fixture"}]}`, want: "gateway-tools-present", resources: true},
		{name: "resource capability", list: `{"tools":[]}`, want: "gateway-capabilities-present", resources: true},
		{name: "partial list", list: `{"tools":[],"nextCursor":"private-fixture"}`, want: unverified},
		{name: "missing list", list: `{}`, want: unverified},
		{name: "non-list", list: `{"tools":null}`, want: unverified},
		{name: "ambiguous list", list: `{"tools":[{"name":"private-fixture"}],"to\u006fls":[]}`, want: unverified},
		{name: "denied request", want: unverified},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Method string
					ID     int
				}
				if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer proxy-managed" ||
					json.NewDecoder(r.Body).Decode(&req) != nil {
					t.Error("unexpected MCP request")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				result := tc.list
				if req.Method == "initialize" {
					w.Header().Set("Mcp-Session-Id", "private-fixture")
					capabilities := `{"tools":{}}`
					if tc.resources {
						capabilities = `{"tools":{},"resources":{}}`
					}
					result = fmt.Sprintf(`{"protocolVersion":"2025-06-18","capabilities":%s,"serverInfo":{"name":"test","version":"1"}}`, capabilities)
				} else {
					if r.Header.Get("Mcp-Session-Id") != "private-fixture" ||
						r.Header.Get("Mcp-Protocol-Version") != "2025-06-18" {
						t.Error("unexpected post-initialize request")
					}
					switch req.Method {
					case "notifications/initialized":
						w.WriteHeader(http.StatusAccepted)
						return
					case "tools/list":
						if tc.list == "" {
							w.WriteHeader(http.StatusForbidden)
							return
						}
					default:
						t.Errorf("unexpected MCP method %q", req.Method)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
				}
				reply := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":%s}`, req.ID, result)
				if tc.sse {
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprintf(w, ": keepalive\r\n\r\nevent: message\r\ndata: %s\r\n\r\n", reply)
				} else {
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprintln(w, reply)
				}
			}))
			t.Cleanup(server.Close)
			cmd := exec.Command(node, script, "--mcp-tools")
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "MCP_GATEWAY_URL=" + server.URL, "MCP_SENTINEL_TOKEN_NAME=proxy-managed"}
			output, err := cmd.CombinedOutput()
			if err != nil || strings.TrimSpace(string(output)) != tc.want {
				t.Fatalf("guest MCP classification did not match %q (%v)", tc.want, err)
			}
		})
	}
}
