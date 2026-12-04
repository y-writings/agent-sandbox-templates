package pisbx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

type verification struct {
	a                          *app
	cfg                        config
	name, repo, secret, branch string
	created                    bool
	passed, failed             int
}

func (a *app) verify(keep bool) (err error) {
	stampPath := filepath.Join(a.home, "verified.stamp")
	if err := removeFile(stampPath); err != nil {
		return err
	}
	cfg, digest, err := a.loadKitConfig()
	if err != nil {
		return err
	}
	version, err := a.version()
	if err != nil {
		return err
	}
	if err := a.build(cfg, digest); err != nil {
		return err
	}
	v := verification{a: a, cfg: cfg, name: newName()}
	defer func() {
		fmt.Fprintf(a.out, "\n== result: %d pass, %d fail\n", v.passed, v.failed)
	}()

	a.say("host settings and preset")
	for _, check := range []struct {
		label string
		run   func() error
	}{
		{"host integration settings are the required values", a.checkHostSettings},
		{"global preset has no default allow rules", a.checkPreset},
		{"no network allow exists outside the LM Studio rules", func() error { return a.checkAllowList("", cfg.port) }},
	} {
		checkErr := check.run()
		v.check(checkErr == nil, check.label)
		if checkErr != nil {
			return checkErr
		}
	}

	work, err := os.MkdirTemp(a.home, "verify.")
	if err != nil {
		return err
	}
	v.repo, v.secret = filepath.Join(work, "repo"), filepath.Join(work, "secret-outside.txt")
	defer func() {
		if keep {
			a.info("kept verification files at %s", work)
			if v.created {
				a.info("kept sandbox %s", v.name)
			}
			return
		}
		if v.created {
			if cleanupErr := a.cleanupSandbox(v.name); cleanupErr != nil {
				err = errors.Join(err, cleanupErr)
				a.warn("keeping %s for sandbox %s", work, v.name)
				return
			}
		}
		err = errors.Join(err, os.RemoveAll(work))
	}()

	if err := v.makeRepo(); err != nil {
		return err
	}
	v.check(true, "verify repo passed the secret guard")

	a.say("LM Studio on the host")
	ids, modelErr := a.hostModelIDs(cfg.port)
	v.check(modelErr == nil && slices.Contains(ids, cfg.model), "host GET /v1/models lists the configured model")
	if modelErr != nil {
		a.warn("%v", modelErr)
	}

	if err := a.createSandbox(v.name, v.repo, cfg, digest); err != nil {
		v.check(false, "sandbox created and policy accepted")
		return err
	}
	v.created = true
	v.check(true, "sandbox created and policy accepted")
	v.checkFilesystem()
	v.checkNetwork()
	v.checkCredentials()
	if err := v.checkGit(); err != nil {
		v.check(false, "git collect and removal completed")
		return err
	}
	if v.failed > 0 {
		return errors.New("verify failed. Run pi-sbx verify again after correcting the failures")
	}
	values, err := verifyValues(version, digest, cfg.port)
	if err != nil {
		return err
	}
	var stamp strings.Builder
	for _, key := range []string{"verification", "sbx_version", "image", "port", "rules"} {
		fmt.Fprintf(&stamp, "%s=%s\n", key, values[key])
	}
	if err := writeFile(stampPath, []byte(stamp.String())); err != nil {
		return err
	}
	a.info("wrote %s", stampPath)
	return nil
}

func (v *verification) check(ok bool, label string) {
	if ok {
		v.passed++
		fmt.Fprintf(v.a.out, "  [PASS] %s\n", label)
	} else {
		v.failed++
		fmt.Fprintf(v.a.out, "  [FAIL] %s\n", label)
	}
}

func (v *verification) makeRepo() error {
	if err := os.Mkdir(v.repo, 0700); err != nil {
		return err
	}
	if err := os.WriteFile(v.secret, []byte("secret outside the git root\n"), 0600); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(v.repo, "README"), []byte("base\n"), 0600); err != nil {
		return err
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"config", "user.name", "verify"},
		{"config", "user.email", "verify@localhost"},
		{"config", "commit.gpgSign", "false"},
		{"config", "core.hooksPath", "/dev/null"},
		{"add", "README"},
		{"commit", "-qm", "base"},
	} {
		if err := v.a.git(v.repo, args...); err != nil {
			return err
		}
	}
	branch, err := v.a.gitOutput(v.repo, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return err
	}
	v.branch = strings.TrimSpace(string(branch))
	return v.a.guardRepo(v.repo)
}

func (v *verification) guest(args ...string) ([]byte, error) {
	return v.a.sbxOutput(append([]string{"exec", v.name, "--"}, args...)...)
}

func (v *verification) guestShell(script string, args ...string) ([]byte, error) {
	return v.guest(append([]string{"sh", "-c", script, "pi-sbx-verify"}, args...)...)
}

func (v *verification) guestTip() (string, error) {
	raw, err := v.guest("git", "-C", v.repo, "rev-parse", "HEAD")
	tip := strings.TrimSpace(string(raw))
	if err == nil && !commitID.MatchString(tip) {
		err = errors.New("could not read the guest HEAD commit")
	}
	return tip, err
}

func (v *verification) onHostBranch() bool {
	raw, err := v.a.gitOutput(v.repo, "rev-parse", "--abbrev-ref", "HEAD")
	return err == nil && strings.TrimSpace(string(raw)) == v.branch
}

func missingFile(path string) bool {
	_, err := os.Lstat(path)
	return errors.Is(err, fs.ErrNotExist)
}

func (v *verification) checkFilesystem() {
	a := v.a
	a.say("filesystem")
	path := filepath.Join(v.repo, "uncommitted.txt")
	writeErr := os.WriteFile(path, []byte("uncommitted on the host\n"), 0600)
	raw, err := v.guestShell(`test ! -e "$1" && test -f /run/sandbox/source/uncommitted.txt`, path)
	v.check(writeErr == nil && err == nil, "uncommitted host file is visible through the source mount only")
	a.show(raw)
	if err := removeFile(path); err != nil {
		v.check(false, "removed temporary uncommitted file")
	}
	raw, err = v.guestShell(`touch /run/sandbox/source/pi-sbx-write-test 2>&1 || true
touch /run/sandbox/source/.git/pi-sbx-write-test 2>&1 || true`)
	v.check(err == nil && missingFile(filepath.Join(v.repo, "pi-sbx-write-test")) &&
		missingFile(filepath.Join(v.repo, ".git", "pi-sbx-write-test")), "host worktree and .git were not written")
	a.show(raw)
	_, err = v.guestShell(`test ! -e "$1"`, v.secret)
	v.check(err == nil, "secret outside the git root is not readable")
	raw, err = v.guest("mount")
	v.check(err == nil && !strings.Contains(string(raw), "docker.sock"), "no docker.sock mount inside the sandbox")

	data, inspectErr := a.inspectWorkspace(v.name, v.repo)
	v.check(inspectErr == nil, "inspect reports clone mode")
	if inspectErr != nil {
		a.warn("%v", inspectErr)
	}
	cpu, memory := inspectResources(data, v.cfg)
	v.check(cpu, fmt.Sprintf("inspect shows the configured CPU limit (%d)", v.cfg.cpus))
	v.check(memory, fmt.Sprintf("inspect shows the configured memory limit (%s)", v.cfg.memory))

	before, beforeErr := v.guestTip()
	writeErr = os.WriteFile(filepath.Join(v.repo, "README"), []byte("base\nlater host commit\n"), 0600)
	addErr := a.git(v.repo, "add", "README")
	commitErr := a.git(v.repo, "commit", "-qm", "later")
	after, afterErr := v.guestTip()
	v.check(errors.Join(beforeErr, writeErr, addErr, commitErr, afterErr) == nil && before == after,
		"a new host commit does not appear in the existing sandbox")
	v.check(v.onHostBranch(), "host branch stayed unchanged")
}

func inspectResources(data any, cfg config) (cpu, memory bool) {
	memoryValue := strings.ToLower(cfg.memory)
	n, _ := strconv.Atoi(memoryValue[:len(memoryValue)-1])
	mib := int64(n)
	if strings.HasSuffix(memoryValue, "g") {
		mib *= 1024
	}
	walkJSON(data, func(key string, value any) {
		switch strings.ToLower(key) {
		case "cpu", "cpus":
			switch value {
			case float64(cfg.cpus), strconv.Itoa(cfg.cpus):
				cpu = true
			}
		case "memory", "memorybytes", "memory_bytes":
			switch value {
			case memoryValue, cfg.memory, float64(mib * 1024 * 1024):
				memory = true
			}
		}
	})
	return cpu, memory
}

func (v *verification) checkCredentials() {
	a := v.a
	a.say("credentials and host integration")
	ctx, cancel := context.WithTimeout(a.ctx, 20*time.Second)
	defer cancel()
	probe := *a
	probe.ctx = ctx
	raw, err := probe.sbxOutput("exec", v.name, "--", "node", credentialsInGuest, v.repo)
	var report struct {
		Offline                             bool
		SSH, GitHub, MCP, Git, Other, Files string
	}
	if err != nil || json.Unmarshal(raw, &report) != nil {
		v.check(false, "could not read the guest credential probe result")
	} else {
		switch report.MCP {
		case "absent", "empty", "placeholder", "reference-absent", "reference-empty", "guest-env-set-route-unverified":
			report.MCP = v.checkMCPGateway(report.MCP == "guest-env-set-route-unverified")
		}
		v.check(report.Offline, "PI_OFFLINE=1 inside the sandbox")
		for _, check := range []struct {
			label, status string
			safe, unsafe  []string
		}{
			{"SSH agent socket", report.SSH, []string{"absent", "empty", "invalid"}, []string{"reachable"}},
			{"GH_TOKEN", report.GitHub, []string{"absent-or-empty", "placeholder"}, []string{"unexpected"}},
			{"MCP sentinel and gateway", report.MCP, []string{"gateway-disabled", "gateway-static-no-exposed-capabilities"}, []string{
				"guest-env-set-route-unverified", "reference-set", "gateway-environment-mismatch", "gateway-dynamic", "gateway-servers-present",
				"gateway-static-empty-tools-unverified", "gateway-tools-present", "gateway-capabilities-present",
			}},
			{"indexed Git configuration", report.Git, []string{"absent", "ignore-only"}, []string{
				"parameters-present", "indexed-malformed", "indexed-credential", "indexed-auth-header", "indexed-include", "indexed-unrecognized",
				"include-unreadable", "include-credential", "include-auth-header", "include-include", "include-conditional", "include-unrecognized", "include-ignore-mismatch",
				"nested-include-unreadable", "nested-include-credential", "nested-include-auth-header", "nested-include-include", "nested-include-unrecognized", "nested-include-ignore-mismatch",
			}},
			{"other guest credentials", report.Other, []string{"absent"}, []string{"unexpected"}},
			{"credential and MCP files in the sandbox home", report.Files, []string{"absent"}, []string{"present"}},
		} {
			safe := slices.Contains(check.safe, check.status)
			status := "undetermined"
			if safe || slices.Contains(check.unsafe, check.status) {
				status = check.status
			}
			v.check(safe, fmt.Sprintf("%s (%s)", check.label, status))
		}
	}
	raw, err = v.guest("mount")
	v.check(err == nil && !strings.Contains(strings.ToLower(string(raw)), "skills"), "no skills mount inside the sandbox")
}

func (v *verification) checkMCPGateway(configured bool) string {
	ctx, cancel := context.WithTimeout(v.a.ctx, 5*time.Second)
	defer cancel()
	audit := *v.a
	audit.ctx = ctx
	raw, err := audit.sbxOutput("inspect", v.name, "--json")
	if err != nil {
		return "guest-env-set-route-unverified"
	}
	status := mcpInventoryStatus(raw, configured)
	if status != "gateway-static-empty-tools-unverified" {
		return status
	}

	ctx, stop := context.WithTimeout(v.a.ctx, 10*time.Second)
	defer stop()
	audit.ctx = ctx
	raw, err = audit.sbxOutput("exec", v.name, "--", "node", credentialsInGuest, "--mcp-tools")
	if err == nil {
		switch got := strings.TrimSpace(string(raw)); got {
		case "gateway-static-no-exposed-capabilities", "gateway-tools-present", "gateway-capabilities-present":
			return got
		}
	}
	return status
}

func mcpInventoryStatus(raw []byte, configured bool) string {
	const unknown = "guest-env-set-route-unverified"
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if !json.Valid(raw) {
		return unknown
	}
	if token, _ := decoder.Token(); token != json.Delim('{') {
		return unknown
	}
	fields := make(map[string]json.RawMessage, 3)
	for decoder.More() {
		key, _ := decoder.Token()
		var value json.RawMessage
		_ = decoder.Decode(&value)
		field := strings.ToLower(key.(string))
		switch field {
		case "mcp_gateway", "mcp_mode", "mcp_servers":
			if _, exists := fields[field]; exists || key != field {
				return unknown
			}
			fields[field] = value
		}
	}
	gateway := string(fields["mcp_gateway"])
	mode := string(fields["mcp_mode"])
	rawServers := fields["mcp_servers"]
	var servers []string
	if len(rawServers) > 0 && json.Unmarshal(rawServers, &servers) != nil {
		return unknown
	}
	if gateway != "true" && gateway != "false" {
		return unknown
	}
	if (gateway == "true") != configured {
		return "gateway-environment-mismatch"
	}
	if mode == `"dynamic"` {
		return "gateway-dynamic"
	}
	if len(servers) > 0 {
		return "gateway-servers-present"
	}
	if gateway == "false" && (mode == "" || mode == "null" || mode == `"static"`) {
		return "gateway-disabled"
	}
	if mode == `"static"` && servers != nil {
		// The registered server list does not cover built-in gateway tools.
		return "gateway-static-empty-tools-unverified"
	}
	return unknown
}

func (v *verification) checkGit() error {
	a := v.a
	a.say("git collect and removal")
	if _, err := v.guestShell(`cd "$1" &&
git checkout -q -b verify/inside &&
printf 'inside\n' > inside.txt &&
git add inside.txt &&
git -c user.name=pi-sbx -c user.email=pi-sbx@localhost commit -qm inside`, v.repo); err != nil {
		return err
	}
	tip, err := v.guestTip()
	if err != nil {
		return err
	}
	v.check(missingFile(filepath.Join(v.repo, "inside.txt")) && v.onHostBranch(),
		"commit inside the sandbox left the host worktree and branch unchanged")
	remote := "sandbox-" + v.name
	if err := a.git(v.repo, "fetch", remote); err != nil {
		return err
	}
	fetched, err := a.gitOutput(v.repo, "rev-parse", "--verify", "refs/remotes/"+remote+"/verify/inside")
	v.check(err == nil && strings.TrimSpace(string(fetched)) == tip, "host can fetch the sandbox commit")
	if err := a.sbx("stop", v.name); err != nil {
		return err
	}
	after, err := v.guestTip()
	v.check(err == nil && after == tip, "the commit persists after stop and start")
	removeErr := a.remove(v.name, safeRemove)
	v.check(errors.Is(removeErr, errUncollected), "rm refused while the sandbox commit was uncollected")
	if removeErr == nil {
		v.created = false
		return errors.New("verification sandbox was removed before its commit could be preserved")
	}
	exists, err := a.sandboxExists(v.name)
	v.check(err == nil && exists, "sandbox exists after the refused rm")
	if err := a.remove(v.name, preserve); err != nil {
		return err
	}
	v.created = false
	kept, err := a.gitOutput(v.repo, "rev-parse", "--verify", "refs/heads/preserve/"+v.name+"/verify/inside")
	v.check(err == nil && strings.TrimSpace(string(kept)) == tip, "rm --preserve created a host branch at the sandbox commit")
	return nil
}
