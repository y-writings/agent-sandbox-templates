package pisbx

import (
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
)

func (a *app) inspectWorkspace(name, repo string) (map[string]any, error) {
	raw, err := a.sbxOutput("inspect", name, "--json")
	if err != nil {
		return nil, errors.New("could not get sandbox JSON from sbx inspect")
	}
	var data map[string]any
	if json.Unmarshal(raw, &data) != nil || data == nil {
		return nil, errors.New("sbx inspect did not return a JSON object")
	}
	return data, checkCloneWorkspace(raw, repo)
}

func checkCloneWorkspace(raw []byte, repo string) error {
	// sbx v0.55.0 emits workspace for both modes and only sets
	// source_repo_dir when a checkout backs a private clone.
	fields := struct {
		Workspace         string `json:"workspace"`
		SourceRepoDir     string `json:"source_repo_dir"`
		MountPolicyDenied bool   `json:"mount_policy_denied"`
		Detached          bool   `json:"detached"`
		HostMounts        []struct {
			HostPath string `json:"host_path"`
			ReadOnly bool   `json:"read_only"`
		} `json:"host_mounts"`
	}{}
	if json.Unmarshal(raw, &fields) != nil || !filepath.IsAbs(fields.Workspace) || !filepath.IsAbs(fields.SourceRepoDir) {
		return errors.New("sbx inspect does not report clone mode for the workspace")
	}
	source, sourceErr := filepath.EvalSymlinks(fields.SourceRepoDir)
	want, repoErr := filepath.EvalSymlinks(repo)
	if sourceErr != nil || repoErr != nil || source != want || fields.MountPolicyDenied || fields.Detached {
		return errors.New("sbx inspect clone source does not match an attached workspace for the expected checkout")
	}
	for _, mount := range fields.HostMounts {
		if mount.ReadOnly {
			continue
		}
		if mounted, err := filepath.EvalSymlinks(mount.HostPath); err == nil && mounted == source {
			return errors.New("sbx inspect reports a writable mount of the clone source")
		}
	}
	// Duplicate workspace fields make the source ambiguous, even when the
	// last value happens to match the expected checkout.
	if _, ok := uniqueInspectFields(raw, false, "workspace", "source_repo_dir", "mount_policy_denied", "detached", "host_mounts"); !ok {
		return errors.New("sbx inspect reports an ambiguous clone workspace")
	}
	return nil
}

func uniqueInspectFields(raw []byte, exactKeys bool, names ...string) (map[string]json.RawMessage, bool) {
	if !json.Valid(raw) {
		return nil, false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if token, _ := decoder.Token(); token != json.Delim('{') {
		return nil, false
	}
	fields := make(map[string]json.RawMessage, len(names))
	for decoder.More() {
		key, _ := decoder.Token()
		field := strings.ToLower(key.(string))
		var value json.RawMessage
		_ = decoder.Decode(&value)
		if !slices.Contains(names, field) {
			continue
		}
		if _, seen := fields[field]; seen || exactKeys && key != field {
			return nil, false
		}
		fields[field] = value
	}
	return fields, true
}
