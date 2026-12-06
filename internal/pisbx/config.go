package pisbx

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	assets "github.com/y-writings/agent-sandbox-templates"
)

type config struct {
	port, model, memory            string
	cpus, contextWindow, maxTokens int
}

var (
	configKey = regexp.MustCompile(`^[a-z0-9_]+$`)
	digits    = regexp.MustCompile(`^[0-9]+$`)
	modelID   = regexp.MustCompile(`^[A-Za-z0-9._/:@+\-]+$`)
	imageHash = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	validName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.\-]{1,62}$`)
)

const (
	policyFile    = "shared/policies/lmstudio.rules"
	configExample = "config.env.example"
)

func (a *app) loadConfig() (config, error) {
	path := filepath.Join(a.home, "config.env")
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return config{}, fmt.Errorf("no config at %s. Run: %s setup", path, a.template.cli())
	}
	if err != nil {
		return config{}, err
	}
	cfg, err := parseConfig(string(raw))
	if err != nil {
		return config{}, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

func parseConfig(raw string) (config, error) {
	values := map[string]string{
		"lmstudio_port": "1234", "model_id": "",
		"context_window": "", "max_tokens": "", "cpus": "4", "memory": "8g",
	}
	for i, line := range strings.Split(raw, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		switch {
		case !ok:
			return config{}, fmt.Errorf("line %d: expected key=value", i+1)
		case !configKey.MatchString(key):
			return config{}, fmt.Errorf("line %d: bad key %q", i+1, key)
		case strings.Contains(value, "`") || strings.Contains(value, "$("):
			return config{}, fmt.Errorf("line %d: command substitution is not allowed", i+1)
		case strings.ContainsAny(value, "\r\x00"):
			return config{}, fmt.Errorf("line %d: value contains a carriage return or NUL", i+1)
		}
		if key == "repo" {
			// Accept legacy configs while run discovers its checkout from Git.
			continue
		}
		if _, known := values[key]; !known {
			return config{}, fmt.Errorf("line %d: unknown key %q (config cannot add hosts, mounts, or a run mode)", i+1, key)
		}
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[0] == value[len(value)-1] {
			value = value[1 : len(value)-1]
		}
		values[key] = value
	}
	port := values["lmstudio_port"]
	if _, err := configNumber("lmstudio_port", port, 65535, false); err != nil {
		return config{}, err
	}
	cpus, err := configNumber("cpus", values["cpus"], 32, false)
	if err != nil {
		return config{}, err
	}
	contextWindow, err := configNumber("context_window", values["context_window"], 2000000, true)
	if err != nil {
		return config{}, err
	}
	maxTokens, err := configNumber("max_tokens", values["max_tokens"], 200000, true)
	if err != nil {
		return config{}, err
	}
	if contextWindow != 0 && maxTokens > contextWindow {
		return config{}, errors.New("max_tokens is larger than context_window")
	}
	memory := values["memory"]
	if !validMemory(memory) {
		return config{}, errors.New("memory must look like 512m or 8g and be from 512m to 32g")
	}
	model := values["model_id"]
	if model != "" && !modelID.MatchString(model) {
		return config{}, errors.New("model_id has characters this template does not accept")
	}
	return config{port: port, model: model, memory: memory, cpus: cpus, contextWindow: contextWindow, maxTokens: maxTokens}, nil
}

func configNumber(key, raw string, maximum int, optional bool) (int, error) {
	if raw == "" && optional {
		return 0, nil
	}
	if !digits.MatchString(raw) {
		return 0, fmt.Errorf("%s must be an integer", key)
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > maximum {
		return 0, fmt.Errorf("%s must be from 1 to %d", key, maximum)
	}
	return n, nil
}

func validMemory(raw string) bool {
	if len(raw) < 2 || !digits.MatchString(raw[:len(raw)-1]) {
		return false
	}
	n, err := strconv.Atoi(raw[:len(raw)-1])
	if err != nil {
		return false
	}
	switch raw[len(raw)-1] {
	case 'm', 'M':
		return n >= 512 && n <= 32768
	case 'g', 'G':
		return n >= 1 && n <= 32
	default:
		return false
	}
}

func (a *app) loadKitConfig() (config, string, error) {
	cfg, err := a.loadConfig()
	if err != nil {
		return config{}, "", err
	}
	var missing string
	switch {
	case cfg.model == "":
		missing = "model_id"
	case cfg.contextWindow == 0:
		missing = "context_window"
	case cfg.maxTokens == 0:
		missing = "max_tokens"
	}
	if missing != "" {
		return config{}, "", fmt.Errorf("set %s= in %s", missing, filepath.Join(a.home, "config.env"))
	}
	digest, err := a.readDigest()
	return cfg, digest, err
}

func (a *app) readDigest() (string, error) {
	path := filepath.Join(a.home, "image.digest")
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		path = a.template.source() + "/image.digest"
		raw, err = assets.Files.ReadFile(path)
	}
	if err != nil {
		return "", err
	}
	digest := strings.TrimSpace(string(raw))
	if !imageHash.MatchString(digest) {
		return "", fmt.Errorf("bad image digest in %s", path)
	}
	return digest, nil
}

func (a *app) requireSetup() error {
	path := filepath.Join(a.home, "setup.stamp")
	stat, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) || err == nil && !stat.Mode().IsRegular() {
		return fmt.Errorf("%s is not set up. Run: %s setup", a.template.cli(), a.template.cli())
	}
	return err
}

func (a *app) version() (string, error) {
	raw, err := a.output("sbx", "--version")
	if err != nil {
		return "", err
	}
	line, _, _ := strings.Cut(string(raw), "\n")
	if line == "" {
		return "", errors.New("sbx --version returned no version")
	}
	return strings.TrimSuffix(line, "\r"), nil
}

type verificationField struct {
	key, value string
}

func (a *app) verifyValues(version, digest string, cfg config) ([]verificationField, error) {
	rules, err := assets.Files.ReadFile(policyFile)
	if err != nil {
		return nil, err
	}
	checks, err := verificationID()
	if err != nil {
		return nil, err
	}
	fields := []verificationField{
		{"verification", checks},
		{"sbx_version", version},
		{"image", digest},
		{"port", cfg.port},
		{"rules", fmt.Sprintf("%x", sha256.Sum256(rules))},
	}
	if a.template.name == openCodeTemplate.name {
		kit, err := a.template.kitHash(cfg, digest)
		if err != nil {
			return nil, err
		}
		fields = append(fields, verificationField{"kit", kit})
	}
	return fields, nil
}

func (a *app) verificationStamp(version, digest string, cfg config) (string, error) {
	fields, err := a.verifyValues(version, digest, cfg)
	if err != nil {
		return "", err
	}
	var stamp strings.Builder
	for _, field := range fields {
		fmt.Fprintf(&stamp, "%s=%s\n", field.key, field.value)
	}
	return stamp.String(), nil
}

func (a *app) requireVerified(version, digest string, cfg config) error {
	got, err := readRecord(filepath.Join(a.home, "verified.stamp"))
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("verify has not passed. Run: %s verify", a.template.cli())
	}
	if err != nil {
		return err
	}
	want, err := a.verifyValues(version, digest, cfg)
	if err != nil {
		return err
	}
	for _, field := range want {
		if got[field.key] != field.value {
			return fmt.Errorf("verify stamp does not match the current %s. Run: %s verify", field.key, a.template.cli())
		}
	}
	return nil
}

func readRecord(path string) (map[string]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	record := make(map[string]string)
	for i, line := range strings.Split(string(raw), "\n") {
		if line == "" {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || key == "" {
			return nil, fmt.Errorf("%s:%d: expected key=value", path, i+1)
		}
		if _, exists := record[key]; exists {
			return nil, fmt.Errorf("%s:%d: duplicate key %q; keep one value", path, i+1, key)
		}
		record[key] = value
	}
	return record, nil
}

func writeFile(path string, data []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".pi-sbx-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func removeFile(path string) error {
	err := os.Remove(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func (t agentTemplate) newName() string {
	var suffix [2]byte
	rand.Read(suffix[:])
	return fmt.Sprintf("%s-%s-%x", t.name, time.Now().UTC().Format("20060102150405"), suffix)
}

func (a *app) oneName(command string, args []string) (string, error) {
	if len(args) != 1 {
		return "", fmt.Errorf("usage: %s %s NAME", a.template.cli(), command)
	}
	if err := checkSandboxName(args[0]); err != nil {
		return "", err
	}
	return args[0], nil
}

func checkSandboxName(name string) error {
	if !validName.MatchString(name) {
		return fmt.Errorf("sandbox name is not accepted: %s", name)
	}
	return nil
}
