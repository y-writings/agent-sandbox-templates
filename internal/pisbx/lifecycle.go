package pisbx

import (
	"context"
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

func (a *app) run(args []string) (string, error) {
	name := newName()
	switch {
	case len(args) == 0:
	case len(args) == 1 && strings.HasPrefix(args[0], "--name="):
		if value := strings.TrimPrefix(args[0], "--name="); value != "" {
			name = value
		}
	case len(args) == 2 && args[0] == "--name":
		name = args[1]
	default:
		return "", errors.New("usage: pi-sbx run [--name NAME]")
	}
	if err := checkSandboxName(name); err != nil {
		return "", err
	}
	raw, err := a.output("git", "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("run pi-sbx from inside a Git repository: %w", err)
	}
	repo := strings.TrimSuffix(string(raw), "\n")
	if !filepath.IsAbs(repo) || strings.ContainsAny(repo, "\r\n\x00") {
		return "", fmt.Errorf("unsupported Git repository path: %q", repo)
	}
	cfg, digest, err := a.prepareRun(repo)
	if err != nil {
		return "", err
	}
	return name, a.createSandbox(name, repo, cfg, digest)
}

func (a *app) attach(name string) (map[string]string, error) {
	record, err := a.sandboxRecord(name)
	if err != nil {
		return nil, err
	}
	cfg, _, err := a.prepareRun(record["repo"])
	if err != nil {
		return nil, err
	}
	if record["port"] != cfg.port {
		return nil, fmt.Errorf("sandbox %s was created for LM Studio port %q and config is now %s. Create a fresh sandbox with: pi-sbx run", name, record["port"], cfg.port)
	}
	if record["session"] != "loopback" {
		return nil, fmt.Errorf("sandbox %s predates isolated pi sessions. Collect its work and create a fresh sandbox with: pi-sbx run", name)
	}
	exists, err := a.sandboxExists(name)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, fmt.Errorf("sandbox %s is not in sbx ls", name)
	}
	if _, err := a.inspectWorkspace(name, record["repo"]); err != nil {
		return nil, fmt.Errorf("refusing to attach to sandbox %s: %w", name, err)
	}
	if err := a.applyPolicy(name, cfg.port); err != nil {
		return nil, err
	}
	return record, a.checkSandboxPolicy(name, cfg.port)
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
	if err := a.requireVerified(version, digest, cfg.port); err != nil {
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
		return nil, fmt.Errorf("no pi-sbx record for %s", name)
	}
	if err != nil {
		return nil, err
	}
	if record["mode"] != "clone" || !filepath.IsAbs(record["repo"]) || strings.ContainsAny(record["repo"], "\r\x00") {
		return nil, fmt.Errorf("sandbox %s has an invalid clone-mode record", name)
	}
	return record, nil
}

func (a *app) createSandbox(name, repo string, cfg config, digest string) error {
	exists, err := a.sandboxExists(name)
	if err != nil {
		return err
	}
	if exists {
		return fmt.Errorf("sandbox %s already exists. Reuse it with: pi-sbx attach %s", name, name)
	}
	a.say("creating sandbox %s in clone mode", name)
	if err := a.sbx("create", "--clone", "--name", name,
		"--cpus", strconv.Itoa(cfg.cpus), "--memory", cfg.memory, "--skills", "off", "--static-mcp", "none",
		filepath.Join(a.home, "kit"), repo); err != nil {
		return fmt.Errorf("sbx create failed: %w", err)
	}
	if err := a.configureSandbox(name, repo, cfg.port, digest); err != nil {
		return errors.Join(err, a.cleanupSandbox(name))
	}
	a.info("sandbox %s is ready", name)
	return nil
}

func (a *app) configureSandbox(name, repo, port, digest string) error {
	if err := a.applyPolicy(name, port); err != nil {
		return err
	}
	if err := a.checkSandboxPolicy(name, port); err != nil {
		return err
	}
	path := a.statePath(name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	record := fmt.Sprintf("mode=clone\nrepo=%s\nport=%s\nimage=%s\nsession=loopback\n", repo, port, digest)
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
	a.info("pi-sbx records:")
	for _, record := range records {
		if record.Type().IsRegular() && validName.MatchString(record.Name()) {
			a.info("%s", filepath.Join(dir, record.Name()))
		}
	}
	return nil
}
