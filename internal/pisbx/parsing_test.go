package pisbx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	assets "github.com/y-writings/agent-sandbox-templates"
)

func TestConfig(t *testing.T) {
	cfg, err := parseConfig("# settings\nrepo='~/work with spaces'\nmodel_id=local/model:v1+quant\ncontext_window=8192\nmax_tokens=256\nmemory=512m")
	if err != nil {
		t.Fatal(err)
	}
	if want := (config{port: "1234", model: "local/model:v1+quant", memory: "512m", cpus: 4, contextWindow: 8192, maxTokens: 256}); cfg != want {
		t.Fatalf("parsed config %#v, want %#v", cfg, want)
	}
	for _, invalid := range []string{
		"allow_hosts=github.com", "rep o=/checkout", "repo=/x\x00z", "cpus=0", "cpus=33",
		"model_id=$(id)", "model_id=bad model", "model_id=foo`id`", "lmstudio_port=65536", "lmstudio_port=-1",
		"lmstudio_port=0", "memory=64g", "memory=511m", "context_window=2000001", "max_tokens=200001",
		"context_window=8\nmax_tokens=9", "repo=/x\r\n",
	} {
		t.Run(invalid, func(t *testing.T) {
			if _, err := parseConfig(invalid); err == nil {
				t.Fatalf("accepted invalid config %q", invalid)
			}
		})
	}
}

func TestStateHomePrecedence(t *testing.T) {
	t.Setenv("HOME", "/home/example")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("PI_SBX_HOME", "")
	for _, tt := range []struct {
		env, value, want string
	}{
		{"HOME", "/home/example", "/home/example/.config/pi-sbx"},
		{"XDG_CONFIG_HOME", "/config", "/config/pi-sbx"},
		{"PI_SBX_HOME", "/local/state", "/local/state"},
	} {
		t.Setenv(tt.env, tt.value)
		got, err := piTemplate.stateHome()
		if err != nil || got != tt.want {
			t.Fatalf("stateHome() = %s, %v; want %s", got, err, tt.want)
		}
	}
}

func TestPolicyRulesAndAllowList(t *testing.T) {
	raw, err := assets.Files.ReadFile(policyFile)
	if err != nil {
		t.Fatal(err)
	}
	rules, err := readRules(string(raw), "1234")
	if err != nil {
		t.Fatal(err)
	}
	var allows []policyRule
	for _, rule := range rules {
		if rule.decision == "allow" {
			allows = append(allows, rule)
		}
	}
	if !slices.Equal(allows, []policyRule{{"allow", "localhost:1234", modelsRoute}, {"allow", "localhost:1234", chatRoute}}) {
		t.Fatalf("unexpected allows: %v", allows)
	}
	for _, extra := range []string{
		"allow github.com:443 GET,HEAD /v1/models",
		"allow localhost:1234 GET /v1/admin",
		"allow localhost:1234 ANY /**",
	} {
		if _, err := readRules(string(raw)+extra, "1234"); err == nil {
			t.Errorf("accepted extra rule %q", extra)
		}
	}

	const model = `{"decision":"allow","hosts":["localhost:1234"],"methods":["HEAD","GET"],"paths":["/v1/models"]}`
	const chat = `{"decision":"allow","resource":{"pattern":"localhost:1234"},"method":"POST","path":"/v1/chat/completions"}`
	both := model + "," + chat
	for _, tt := range []struct {
		raw         string
		requireBoth bool
		valid       bool
	}{
		{`{"rules":[` + both + `],"count":2}`, true, true},
		{"[]", false, true},
		{"[]", true, false},
		{"[" + model + "]", true, false},
		{"[" + model + "]", false, false},
		{"[" + both + `,{"resource":"pypi.org"}]`, true, false},
		{"[" + both + `,{"decision":"allow"}]`, true, false},
		{"[" + both + `,{"resource":["localhost:1234","pypi.org"],"method":"POST","path":"/v1/chat/completions"}]`, true, false},
		{"[" + both + `,{"resource":"localhost:5678","method":"POST","path":"/v1/chat/completions"}]`, true, false},
		{"[" + both + `,{"rule":{"host":"pypi.org"}}]`, true, false},
		{`{"rules":[` + both + `],"count":2,"extra":"pypi.org"}`, true, false},
		{`{"rules":[` + both + `],"count":3}`, true, false},
		{`{"data":[` + both + `]}`, true, false},
		{`{"rules":[],"unknown":false}`, false, false},
		{"[" + both + `,{"resource":"localhost:1234","method":"POST","path":"/v1/chat/completions","extra":"pypi.org"}]`, true, false},
		{"[" + both + `,{"resource":{"pattern":"localhost:1234","other":"pypi.org"},"method":"POST","path":"/v1/chat/completions"}]`, true, false},
		{"access denied", false, false},
	} {
		if got := matchesAllowList([]byte(tt.raw), "1234", tt.requireBoth); got != tt.valid {
			t.Errorf("matchesAllowList(%q, %t) = %t; want %t", tt.raw, tt.requireBoth, got, tt.valid)
		}
	}
}

const sbxModelsAllow = `{
  "id": "models-rule",
  "policy_id": "local-policy",
  "policy_name": "local-policy",
  "scope": "sandbox:verify",
  "applies_to": "sandbox:verify",
  "sandbox_id": "verify",
  "editable": true,
  "status": "active",
  "origin": "scoped",
  "provenance": {"source": "local"},
  "resource_type": "http",
  "decision": "allow",
  "resources": ["localhost:1234"],
  "actions": ["http:request:get", "http:request:head"],
  "methods": ["GET", "HEAD"],
  "http_targets": [{"host": "localhost:1234", "path": "/v1/models"}]
}`

const sbxChatAllow = `{
  "id": "chat-rule",
  "scope": "sandbox:verify",
  "editable": true,
  "status": "active",
  "provenance": {"source": "local"},
  "resource_type": "http",
  "decision": "allow",
  "resources": ["localhost:1234"],
  "actions": ["http:request:post"],
  "methods": ["POST"],
  "http_targets": [{"host": "localhost:1234", "path": "/v1/chat/completions"}]
}`

const sbxHTTPAllows = `{"rules":[` + sbxModelsAllow + "," + sbxChatAllow + `]}`

func TestSBXWideHTTPAllowList(t *testing.T) {
	if !matchesAllowList([]byte(sbxHTTPAllows), "1234", true) {
		t.Fatal("rejected the two sbx HTTP allows")
	}
	if !matchesAllowList([]byte(strings.ReplaceAll(sbxHTTPAllows, "1234", "5678")), "5678", true) {
		t.Fatal("rejected sbx HTTP allows at the configured port")
	}
	if matchesAllowList([]byte(`{"rules":[`+sbxModelsAllow+`]}`), "1234", true) {
		t.Fatal("accepted the models allow without the chat allow")
	}
	extra := strings.Replace(sbxChatAllow, "/v1/chat/completions", "/v1/admin", 1)
	if matchesAllowList([]byte(`{"rules":[`+sbxModelsAllow+","+sbxChatAllow+","+extra+`]}`), "1234", true) {
		t.Fatal("accepted an extra sbx HTTP allow")
	}
	for _, tt := range []struct{ name, old, replacement string }{
		{"wrong resource type", `"resource_type": "http"`, `"resource_type": "network"`},
		{"wrong decision", `"decision": "allow"`, `"decision": "deny"`},
		{"inactive rule", `"status": "active"`, `"status": "inactive"`},
		{"different resource host", `["localhost:1234"]`, `["example.com:1234"]`},
		{"extra resource", `["localhost:1234"]`, `["localhost:1234", "example.com:443"]`},
		{"different target port", `"host": "localhost:1234"`, `"host": "localhost:5678"`},
		{"whole-host target", `"path": "/v1/models"`, `"path": "/**"`},
		{"missing target path", `, "path": "/v1/models"`, ""},
		{"unknown target field", `"path": "/v1/models"`, `"path": "/v1/models", "pattern": "/**"`},
		{"query-restricted target", `"path": "/v1/models"`, `"path": "/v1/models", "query": [{"name": "limit", "value_pattern": "1"}], "query_match": "subset"`},
		{"extra target", `"path": "/v1/models"}`, `"path": "/v1/models"}, {"host": "localhost:1234", "path": "/**"}`},
		{"null targets", `[{"host": "localhost:1234", "path": "/v1/models"}]`, "null"},
		{"wildcard method", `["GET", "HEAD"]`, `["ANY"]`},
		{"missing HEAD", `["GET", "HEAD"]`, `["GET"]`},
		{"mismatched actions", `"http:request:head"`, `"http:request:post"`},
		{"missing actions", `"actions": ["http:request:get", "http:request:head"],`, ""},
		{"conflicting legacy path", `"methods":`, `"path": "/**", "methods":`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			raw := strings.Replace(sbxHTTPAllows, tt.old, tt.replacement, 1)
			if matchesAllowList([]byte(raw), "1234", true) {
				t.Fatalf("accepted invalid sbx HTTP allows: %s", raw)
			}
		})
	}
}

func TestPolicyDecisionsMustBeExplicitAndConsistent(t *testing.T) {
	for raw, want := range map[string]string{
		`{"decision":"allow"}`: "allow",
		`{"action":"blocked"}`: "deny",
		`{"allowed":true}`:     "allow",
		`{"action":"http:request:get","allowed":true,"method":"GET","target":"http://localhost:1234/v1/models"}`: "allow",
		`{"action":"http:request:get","allowed":false}`:                                                          "deny",
		`{"action":"blocked","allowed":false}`:                                                                   "deny",
		`{"action":"allow","allowed":false}`:                                                                     "",
		`{"decision":"allow","action":"http:request:get","allowed":false}`:                                       "",
		`{"decision":"allow","action":"deny"}`:                                                                   "",
		`{"action":"http:request:get"}`:                                                                          "",
		`{"action":true,"allowed":true}`:                                                                         "",
		`{"decision":"allow","allowed":false}`:                                                                   "",
		`{"allowed":"false"}`:                                                                                    "",
		`{"error":"access was denied"}`:                                                                          "",
		"permission denied":                                                                                      "",
	} {
		if got := parseDecision([]byte(raw)); got != want {
			t.Errorf("parseDecision(%q) = %q; want %q", raw, got, want)
		}
	}
}

func TestRepoGuard(t *testing.T) {
	a, _, _ := newTestApp(t)
	repo := makeTestRepo(t)
	if err := a.guardRepo(repo); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(repo, "link")
	for _, target := range []string{"/tmp/something", "../outside", "var/run/docker.sock"} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		requireError(t, a.guardRepo(repo), "symlink")
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("missing/but-inside", link); err != nil {
		t.Fatal(err)
	}
	if err := a.guardRepo(repo); err != nil {
		t.Fatalf("guard rejected an internal dangling link: %v", err)
	}
	configPath := filepath.Join(repo, ".git", "config")
	origin, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	secret := "ghp_" + strings.Repeat("a", 36)
	putFile(t, configPath, string(origin)+"\n[remote \"origin\"]\nurl = https://example:"+secret+"@github.com/origin/repo.git\n")
	err = a.guardRepo(repo)
	requireError(t, err, "credential material")
	if strings.Contains(err.Error(), secret) {
		t.Fatal("guard disclosed a token")
	}
	putFile(t, configPath, string(origin))
	// Git's human-readable path output quotes this filename. The guard uses NUL-delimited paths.
	path := filepath.Join(repo, "日本語", ".env")
	putFile(t, path, "example")
	testGit(t, repo, "add", ".")
	testGit(t, repo, "commit", "-qm", "add example")
	testGit(t, repo, "rm", "-q", path)
	testGit(t, repo, "commit", "-qm", "remove example")
	requireError(t, a.guardRepo(repo), "git history contains a secret-looking path")
}

func TestGuestProbeKeepsCompleteModelResponse(t *testing.T) {
	node, script := copyGuestScript(t, filepath.Base(probeInGuest))
	response := `{"data":[` + strings.Repeat(`{"id":"padding-model"},`, 80) + modelResponse[len(`{"data":[`):]
	port := lmPortWithResponse(t, response)
	output, err := exec.Command(node, script, "GET", "http://127.0.0.1:"+port+"/v1/models", "", "5000").CombinedOutput()
	if err != nil {
		t.Fatalf("probe: %v\n%s", err, output)
	}
	status, body := probeResponse(string(output))
	ids, err := parseModelIDs([]byte(body))
	if status != 200 || err != nil || !slices.Contains(ids, "test-model") {
		t.Fatalf("probe result did not include the model: %d %v %v", status, ids, err)
	}
	if !json.Valid([]byte(chatBody("test-model", true))) || !strings.Contains(chatBody("test-model", true), `"stream":true`) {
		t.Fatal("streaming request is not valid JSON with stream=true")
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (roundTrip transportFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return roundTrip(req)
}

func TestRegistryDigestRequiresValidIndex(t *testing.T) {
	want := "sha256:" + strings.Repeat("a", 64)
	for _, tt := range []struct {
		name, digest, mediaType string
		valid                   bool
	}{
		{"oci index", want, ociIndex, true},
		{"docker manifest list", want, dockerList, true},
		{"single manifest", want, "application/vnd.oci.image.manifest.v1+json", false},
		{"non-hex digest", "sha256:" + strings.Repeat("z", 64), ociIndex, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := &http.Client{Transport: transportFunc(func(req *http.Request) (*http.Response, error) {
				response := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: http.NoBody}
				switch req.URL.Host {
				case "auth.docker.io":
					if req.URL.Scheme != "https" || req.URL.Path != "/token" || req.URL.Query().Get("scope") != "repository:sbx/pi-image:pull" {
						t.Fatalf("unexpected token request: %s", req.URL)
					}
					response.Body = io.NopCloser(bytes.NewBufferString(`{"token":"mock"}`))
				case "registry-1.docker.io":
					if req.Method != "HEAD" || req.URL.Scheme != "https" || req.URL.Path != "/v2/sbx/pi-image/manifests/latest" ||
						req.Header.Get("Authorization") != "Bearer mock" || !strings.Contains(req.Header.Get("Accept"), ociIndex) {
						t.Fatalf("unexpected manifest request: %s %s", req.Method, req.URL)
					}
					response.Header.Set("Content-Type", tt.mediaType)
					response.Header.Set("Docker-Content-Digest", tt.digest)
				default:
					return nil, errors.New("unexpected registry host")
				}
				return response, nil
			})}
			digest, err := registryDigest(context.Background(), client, piTemplate.imageRepo())
			if tt.valid && (digest != want || err != nil) || !tt.valid && err == nil {
				t.Fatalf("registryDigest() = %q, %v", digest, err)
			}
		})
	}
}

func TestEnvProxyProbeStatusIsStdout(t *testing.T) {
	raw, err := os.ReadFile("verify_test.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, fn := range strings.Split(string(raw), "\nfunc ") {
		if strings.Contains(fn, "NODE_USE_ENV_PROXY") && strings.Contains(fn, "CombinedOutput") {
			t.Fatal("guest probe status is stdout only; use guestStdout. Node writes EnvHttpProxyAgent warnings to stderr, and CombinedOutput folds them into the status line.")
		}
	}
}

func TestLaunchFromClosedTTYRequiresTerminal(t *testing.T) {
	file, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if isTerminal(file) {
		t.Fatal("accepted a non-terminal character device")
	}
}

func readVerificationSourceFromDisk(name string) ([]byte, error) {
	if strings.HasPrefix(name, sharedGuest) {
		return os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(name)))
	}
	return os.ReadFile(name)
}

func TestVerificationStampMatchesCheckSources(t *testing.T) {
	required := []string{
		"probe.go",
		"verify.go",
		sharedGuest + "pi-sbx-credentials.js",
		sharedGuest + "pi-sbx-probe.js",
		sharedGuest + "pi-sbx-session.js",
	}
	gotNames := slices.Clone(verificationSourceNames())
	wantNames := slices.Clone(required)
	slices.Sort(gotNames)
	slices.Sort(wantNames)
	if !slices.Equal(gotNames, wantNames) {
		t.Fatalf("verification sources = %q, want %q. Hash these files instead of hand-bumping the verification counter.", verificationSourceNames(), required)
	}
	disk, err := hashVerificationSources(readVerificationSourceFromDisk)
	if err != nil {
		t.Fatal(err)
	}
	changed, err := hashVerificationSources(func(name string) ([]byte, error) {
		data, err := readVerificationSourceFromDisk(name)
		if err != nil || name != "probe.go" {
			return data, err
		}
		data = append([]byte(nil), data...)
		data[0] ^= 0xff
		return data, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if changed == disk {
		t.Fatal("verification hash did not change when probe.go changed")
	}
	a, _, _ := newTestApp(t)
	fields, err := a.verifyValues(fakeVersion, "sha256:"+strings.Repeat("a", 64), config{})
	if err != nil {
		t.Fatal(err)
	}
	var stamp string
	for _, field := range fields {
		if field.key == "verification" {
			stamp = field.value
		}
	}
	if stamp != disk {
		t.Fatalf("verification stamp is %q, want %s, the hash of probe.go, verify.go, and shared/guest scripts. Do not hand-bump a counter: 180929a through 57c588d kept verification=2 while those files changed.", stamp, disk)
	}
}
