package pisbx

import (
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

func (a *app) run(args []string) (string, []string, error) {
	name := a.template.newName()
	switch {
	case len(args) == 0:
	case len(args) == 1 && strings.HasPrefix(args[0], "--name="):
		if value := strings.TrimPrefix(args[0], "--name="); value != "" {
			name = value
		}
	case len(args) == 2 && args[0] == "--name":
		name = args[1]
	default:
		return "", nil, fmt.Errorf("usage: %s run [--name NAME]", a.template.cli())
	}
	if err := checkSandboxName(name); err != nil {
		return "", nil, err
	}
	raw, err := a.output("git", "rev-parse", "--show-toplevel")
	if err != nil {
		return "", nil, fmt.Errorf("run %s from inside a Git repository: %w", a.template.cli(), err)
	}
	repo := strings.TrimSuffix(string(raw), "\n")
	if !filepath.IsAbs(repo) || strings.ContainsAny(repo, "\r\n\x00") {
		return "", nil, fmt.Errorf("unsupported Git repository path: %q", repo)
	}
	cfg, digest, err := a.prepareRun(repo)
	if err != nil {
		return "", nil, err
	}
	mounts, err := loadWorkspaceMounts(repo)
	if err != nil {
		return "", nil, err
	}
	if err := a.createSandbox(name, repo, cfg, digest, mounts); err != nil {
		return "", nil, err
	}
	return name, a.agentSessionArgs(cfg.port, repo, mounts), nil
}

func (a *app) attach(name string) ([]string, error) {
	record, err := a.sandboxRecord(name)
	if err != nil {
		return nil, err
	}
	cfg, digest, err := a.prepareRun(record["repo"])
	if err != nil {
		return nil, err
	}
	if record["port"] != cfg.port {
		return nil, fmt.Errorf("sandbox %s was created for LM Studio port %q and config is now %s. Create a fresh sandbox with: %s run", name, record["port"], cfg.port, a.template.cli())
	}
	if record["session"] != "loopback" {
		return nil, fmt.Errorf("sandbox %s predates isolated %s sessions. Collect its work and create a fresh sandbox with: %s run", name, a.template.displayName, a.template.cli())
	}
	if a.template.name == openCodeTemplate.name {
		kit, err := a.template.kitHash(cfg, digest)
		if err != nil {
			return nil, err
		}
		if record["kit"] != kit {
			return nil, fmt.Errorf("sandbox %s was created with a different OpenCode kit. Create a fresh sandbox with: %s run", name, a.template.cli())
		}
	}
	exists, err := a.sandboxExists(name)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, fmt.Errorf("sandbox %s is not in sbx ls", name)
	}
	mounts, err := recordedMounts(record)
	if err != nil {
		return nil, fmt.Errorf("sandbox %s has invalid recorded mounts: %w", name, err)
	}
	if _, err := a.inspectWorkspace(name, record["repo"], mounts); err != nil {
		return nil, fmt.Errorf("refusing to attach to sandbox %s: %w", name, err)
	}
	if err := a.applyPolicy(name, cfg.port); err != nil {
		return nil, err
	}
	if err := a.checkSandboxPolicy(name, cfg.port); err != nil {
		return nil, err
	}
	return a.agentSessionArgs(cfg.port, record["repo"], mounts), nil
}

func (a *app) prepareRun(repo string) (config, string, error) {
	cfg, digest, err := a.loadKitConfig()
	if err != nil {
		return config{}, "", err
	}
	if err := a.checkKit(cfg, digest); err != nil {
		return config{}, "", err
	}
	version, err := a.version()
	if err != nil {
		return config{}, "", err
	}
	if err := a.requireVerified(version, digest, cfg); err != nil {
		return config{}, "", err
	}
	if err := a.checkHostSettings(); err != nil {
		return config{}, "", err
	}
	if err := a.checkPreset(); err != nil {
		return config{}, "", err
	}
	if err := a.checkAllowList("", cfg.port); err != nil {
		return config{}, "", err
	}
	if err := a.guardRepo(repo); err != nil {
		return config{}, "", err
	}
	return cfg, digest, nil
}

func (a *app) sandboxExists(name string) (bool, error) {
	raw, err := a.sbxOutput("ls", "-q")
	if err != nil {
		return false, fmt.Errorf("cannot list sandboxes: %w", err)
	}
	return slices.Contains(strings.Split(strings.TrimSpace(string(raw)), "\n"), name), nil
}

func (a *app) statePath(name string) string {
	return filepath.Join(a.home, "sandboxes", name)
}

func (a *app) sandboxRecord(name string) (map[string]string, error) {
	record, err := readRecord(a.statePath(name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("no %s record for %s", a.template.cli(), name)
	}
	if err != nil {
		return nil, err
	}
	if record["mode"] != "clone" || !filepath.IsAbs(record["repo"]) || strings.ContainsAny(record["repo"], "\r\x00") {
		return nil, fmt.Errorf("sandbox %s has an invalid clone-mode record", name)
	}
	return record, nil
}

func (a *app) createSandbox(name, repo string, cfg config, digest string, mounts []workspaceMount) error {
	exists, err := a.sandboxExists(name)
	if err != nil {
		return err
	}
	if exists {
		return fmt.Errorf("sandbox %s already exists. Reuse it with: %s attach %s", name, a.template.cli(), name)
	}
	a.say("creating sandbox %s in clone mode", name)
	args := []string{"create", "--clone", "--name", name,
		"--cpus", strconv.Itoa(cfg.cpus), "--memory", cfg.memory, "--skills", "off", "--static-mcp", "none",
		filepath.Join(a.home, "kit"), repo}
	for _, mount := range mounts {
		args = append(args, mount.sbxArg())
	}
	if err := a.sbx(args...); err != nil {
		return fmt.Errorf("sbx create failed: %w", err)
	}
	if err := a.configureSandbox(name, repo, cfg, digest, mounts); err != nil {
		return errors.Join(err, a.cleanupSandbox(name))
	}
	a.info("sandbox %s is ready", name)
	return nil
}

func (a *app) configureSandbox(name, repo string, cfg config, digest string, mounts []workspaceMount) error {
	if _, err := a.inspectWorkspace(name, repo, mounts); err != nil {
		return fmt.Errorf("refusing to start sandbox %s: %w", name, err)
	}
	if err := a.applyPolicy(name, cfg.port); err != nil {
		return err
	}
	if err := a.checkSandboxPolicy(name, cfg.port); err != nil {
		return err
	}
	path := a.statePath(name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	record := fmt.Sprintf("mode=clone\nrepo=%s\nport=%s\nimage=%s\nsession=loopback\n", repo, cfg.port, digest)
	if a.template.name == openCodeTemplate.name {
		kit, err := a.template.kitHash(cfg, digest)
		if err != nil {
			return err
		}
		record += "kit=" + kit + "\n"
	}
	if len(mounts) > 0 {
		encoded, err := json.Marshal(mounts)
		if err != nil {
			return err
		}
		record += "mounts=" + string(encoded) + "\n"
	}
	return writeFile(path, []byte(record))
}

func (a *app) cleanupSandbox(name string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(a.ctx), 30*time.Second)
	defer cancel()
	if _, err := a.withContext(ctx).sbxOutput("rm", "--force", name); err != nil {
		return fmt.Errorf("could not clean up sandbox %s: %w", name, err)
	}
	return removeFile(a.statePath(name))
}

func walkJSON(value any, visit func(string, any)) {
	switch value := value.(type) {
	case map[string]any:
		for key, child := range value {
			visit(key, child)
			walkJSON(child, visit)
		}
	case []any:
		for _, child := range value {
			walkJSON(child, visit)
		}
	}
}

func (a *app) list() error {
	if err := a.sbx("ls"); err != nil {
		return err
	}
	dir := filepath.Join(a.home, "sandboxes")
	records, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	a.info("%s records:", a.template.cli())
	for _, record := range records {
		if record.Type().IsRegular() && validName.MatchString(record.Name()) {
			a.info("%s", filepath.Join(dir, record.Name()))
		}
	}
	return nil
}
