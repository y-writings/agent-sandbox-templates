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
	v := verification{a: a, cfg: cfg, name: a.template.newName()}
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

	if err := a.createSandbox(v.name, v.repo, cfg, digest, nil); err != nil {
		v.check(false, "sandbox created and policy accepted")
		return err
	}
	v.created = true
	v.check(true, "sandbox created and policy accepted")
	v.checkFilesystem()
	v.checkNetwork()
	v.checkCredentials()
	if a.template.name == openCodeTemplate.name && v.failed == 0 {
		v.checkOpenCode()
	}
	if err := v.checkGit(); err != nil {
		v.check(false, "git collect and removal completed")
		return err
	}
	if v.failed > 0 {
		return fmt.Errorf("verify failed. Run %s verify again after correcting the failures", a.template.cli())
	}
	stamp, err := a.verificationStamp(version, digest, cfg)
	if err != nil {
		return err
	}
	if err := writeFile(stampPath, []byte(stamp)); err != nil {
		return err
	}
	a.info("wrote %s", stampPath)
	return nil
}

func (v *verification) checkOpenCode() {
	ctx, cancel := context.WithTimeout(v.a.ctx, 180*time.Second)
	defer cancel()
	args := append(v.a.template.launchArgs(), "run", "--format", "json", "--archived", "Reply with OK. Do not use tools.")
	raw, err := v.a.withContext(ctx).sbxOutput(guestCommand(v.name, sessionArgs(v.cfg.port, v.repo, args...)...)...)
	receivedText := false
	for line := range bytes.SplitSeq(raw, []byte("\n")) {
		var event struct {
			Type string
			Part struct{ Text string }
		}
		if json.Unmarshal(line, &event) != nil {
			continue
		}
		if event.Type == "error" {
			v.check(false, "OpenCode reported an inference error")
			return
		}
		receivedText = receivedText || event.Type == "text" && strings.TrimSpace(event.Part.Text) != ""
	}
	v.check(err == nil && receivedText, "OpenCode returned text using the configured LM Studio model")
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
	branch, err := v.hostBranch()
	if err != nil {
		return err
	}
	v.branch = branch
	return v.a.guardRepo(v.repo)
}

func (v *verification) guest(args ...string) ([]byte, error) {
	return v.a.sbxOutput(guestCommand(v.name, args...)...)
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

func (v *verification) hostBranch() (string, error) {
	raw, err := v.a.gitOutput(v.repo, "rev-parse", "--abbrev-ref", "HEAD")
	return strings.TrimSpace(string(raw)), err
}

func (v *verification) onHostBranch() bool {
	branch, err := v.hostBranch()
	return err == nil && branch == v.branch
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

	data, inspectErr := a.inspectWorkspace(v.name, v.repo, nil)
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
	raw, err := a.withContext(ctx).sbxOutput(guestCommand(v.name, "node", credentialsInGuest, v.repo)...)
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
		if a.template.name == piTemplate.name {
			v.check(report.Offline, "PI_OFFLINE=1 inside the sandbox")
		}
		for _, check := range []struct {
			label, status string
			safe, unsafe  []string
		}{
			{"SSH agent socket", report.SSH, []string{"absent", "empty", "invalid"}, []string{"reachable"}},
			{"GH_TOKEN", report.GitHub, []string{"absent-or-empty", "placeholder"}, []string{"unexpected"}},
			{"MCP sentinel and gateway configuration", report.MCP, []string{"gateway-disabled", "gateway-static-empty"}, []string{
				"guest-env-set-route-unverified", "reference-set", "gateway-environment-mismatch", "gateway-dynamic", "gateway-servers-present",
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
	raw, err := v.a.withContext(ctx).sbxOutput("inspect", v.name, "--json")
	if err != nil {
		return "guest-env-set-route-unverified"
	}
	return mcpInventoryStatus(raw, configured)
}

func mcpInventoryStatus(raw []byte, configured bool) string {
	const unknown = "guest-env-set-route-unverified"
	fields, ok := uniqueJSONFields(raw, true, "mcp_gateway", "mcp_mode", "mcp_servers")
	if !ok {
		return unknown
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
		// The agent runs in a separate network namespace. Its reachability
		// check covers the built-ins that the registered server list omits.
		return "gateway-static-empty"
	}
	return unknown
}

func (v *verification) checkGit() error {
	a := v.a
	a.say("git collect and removal")
	if _, err := v.guest(sessionArgs(v.cfg.port, v.repo, "sh", "-c", `git checkout -q -b verify/inside &&
printf 'inside\n' > inside.txt &&
git add inside.txt &&
git -c user.name=pi-sbx -c user.email=pi-sbx@localhost commit -qm inside`)...); err != nil {
		return err
	}
	tip, err := v.guestTip()
	if err != nil {
		return err
	}
	v.check(missingFile(filepath.Join(v.repo, "inside.txt")) && v.onHostBranch(),
		"commit inside the isolated session left the host worktree and branch unchanged")
	remote := sandboxRemote(v.name)
	if err := a.git(v.repo, "fetch", remote); err != nil {
		return err
	}
	fetched, err := a.gitOutput(v.repo, "rev-parse", "--verify", remoteRefs(remote)+"verify/inside")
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
