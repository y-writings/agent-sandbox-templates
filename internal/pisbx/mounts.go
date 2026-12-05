package pisbx

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode"
)

const mountConfig = ".git/sbx-mounts.json"

type sessionMount struct {
	Target string `json:"target"`
	Mode   string `json:"mode"`
}

type workspaceMount struct {
	Source string `json:"source"`
	sessionMount
}

func loadWorkspaceMounts(repo string) ([]workspaceMount, error) {
	configPath := filepath.Join(repo, mountConfig)
	info, err := os.Lstat(configPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s must be a regular file", configPath)
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return nil, err
	}
	mounts, err := parseWorkspaceMounts(string(raw), repo)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", configPath, err)
	}
	return mounts, nil
}

func parseWorkspaceMounts(raw, repo string) ([]workspaceMount, error) {
	decoder := json.NewDecoder(strings.NewReader(raw))
	var entries []json.RawMessage
	if err := decoder.Decode(&entries); err != nil {
		return nil, fmt.Errorf("invalid mounts: %w", err)
	}
	if entries == nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
		return nil, errors.New("expected one JSON array of mounts")
	}
	checkout, err := filepath.EvalSymlinks(repo)
	if err != nil {
		return nil, err
	}
	var mounts []workspaceMount
	for i, entry := range entries {
		mount, err := parseWorkspaceMount(entry, mounts, repo, checkout)
		if err != nil {
			return nil, fmt.Errorf("mount %d: %w", i+1, err)
		}
		mounts = append(mounts, mount)
	}
	return mounts, nil
}

func parseWorkspaceMount(entry json.RawMessage, previous []workspaceMount, repo, checkout string) (workspaceMount, error) {
	var mount workspaceMount
	fields, ok := uniqueJSONFields(entry, true, "source", "target", "mode")
	if !ok || len(fields) != 3 {
		return mount, errors.New("expected one source, target, and mode")
	}
	decoder := json.NewDecoder(bytes.NewReader(entry))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&mount); err != nil {
		return mount, err
	}
	if err := mount.validate(previous, repo, checkout); err != nil {
		return mount, err
	}
	source, err := filepath.EvalSymlinks(mount.Source)
	if err != nil {
		return mount, fmt.Errorf("source %q: %w", mount.Source, err)
	}
	if !validMountPath(source) {
		return mount, fmt.Errorf("source %q resolves to an unsupported path %q", mount.Source, source)
	}
	info, err := os.Stat(source)
	if err != nil {
		return mount, fmt.Errorf("source %q: %w", mount.Source, err)
	}
	if !info.IsDir() {
		return mount, fmt.Errorf("source %q must be a directory", mount.Source)
	}
	// Compare directory identities as well as paths for case-insensitive hosts.
	checkoutInfo, err := os.Stat(checkout)
	if err != nil {
		return mount, err
	}
	for _, pair := range []struct {
		ancestor fs.FileInfo
		child    string
	}{{info, checkout}, {checkoutInfo, source}} {
		contains, err := directoryContains(pair.ancestor, pair.child)
		if err != nil {
			return mount, err
		}
		if contains {
			return mount, fmt.Errorf("source %q overlaps the Git checkout %q", mount.Source, repo)
		}
	}
	mount.Source = source
	return mount, nil
}

func directoryContains(ancestor fs.FileInfo, child string) (bool, error) {
	for {
		info, err := os.Stat(child)
		if err != nil || os.SameFile(ancestor, info) {
			return err == nil, err
		}
		parent := filepath.Dir(child)
		if parent == child {
			return false, nil
		}
		child = parent
	}
}

func (m workspaceMount) validate(previous []workspaceMount, repo, checkout string) error {
	if !validMountPath(m.Source) || filepath.Clean(m.Source) != m.Source {
		return fmt.Errorf("source %q must be a clean absolute directory path without colons or control characters", m.Source)
	}
	if !validMountPath(m.Target) || !strings.HasPrefix(m.Target, "/mnt/") || path.Clean(m.Target) != m.Target {
		return fmt.Errorf("target %q must be a clean absolute path beneath /mnt without colons or control characters", m.Target)
	}
	if pathsOverlap(m.Target, repo) || pathsOverlap(m.Target, checkout) {
		return fmt.Errorf("target %q overlaps the Git checkout %q", m.Target, repo)
	}
	for _, other := range previous {
		if pathsOverlap(m.Target, other.Target) {
			return fmt.Errorf("target %q overlaps target %q", m.Target, other.Target)
		}
	}
	if m.Mode != "ro" && m.Mode != "rw" {
		return fmt.Errorf("target %q: mode %q must be ro or rw", m.Target, m.Mode)
	}
	return nil
}

func validMountPath(value string) bool {
	return strings.HasPrefix(value, "/") && !strings.ContainsRune(value, ':') && strings.IndexFunc(value, unicode.IsControl) < 0
}

func pathsOverlap(left, right string) bool {
	return left == right || strings.HasPrefix(left, strings.TrimSuffix(right, "/")+"/") ||
		strings.HasPrefix(right, strings.TrimSuffix(left, "/")+"/")
}

func (m workspaceMount) sbxArg() string {
	arg := m.Source + ":" + m.Target
	if m.Mode == "ro" {
		arg += ":ro"
	}
	return arg
}

func recordedMounts(record map[string]string) ([]workspaceMount, error) {
	raw, present := record["mounts"]
	if !present {
		return nil, nil
	}
	return parseWorkspaceMounts(raw, record["repo"])
}
