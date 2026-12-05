package pisbx

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

func (a *app) inspectWorkspace(name, repo string, mounts []workspaceMount) (map[string]any, error) {
	raw, err := a.sbxOutput("inspect", name, "--json")
	if err != nil {
		return nil, errors.New("could not get sandbox JSON from sbx inspect")
	}
	var data map[string]any
	if json.Unmarshal(raw, &data) != nil || data == nil {
		return nil, errors.New("sbx inspect did not return a JSON object")
	}
	return data, checkCloneWorkspace(raw, repo, mounts)
}

func checkCloneWorkspace(raw []byte, repo string, mounts []workspaceMount) error {
	// sbx v0.55.0 emits workspace for both modes and only sets
	// source_repo_dir when a checkout backs a private clone.
	fields := struct {
		Workspace         string `json:"workspace"`
		SourceRepoDir     string `json:"source_repo_dir"`
		MountPolicyDenied bool   `json:"mount_policy_denied"`
		Detached          bool   `json:"detached"`
		HostMounts        []struct {
			HostPath string `json:"host_path"`
			Target   string `json:"container_target"`
			ReadOnly bool   `json:"read_only"`
		} `json:"host_mounts"`
		AdditionalWorkspaces []struct {
			Dir      string `json:"dir"`
			Target   string `json:"target"`
			ReadOnly bool   `json:"read_only"`
		} `json:"additional_workspaces"`
	}{}
	if json.Unmarshal(raw, &fields) != nil || !filepath.IsAbs(fields.Workspace) || !filepath.IsAbs(fields.SourceRepoDir) {
		return errors.New("sbx inspect does not report clone mode for the workspace")
	}
	source, sourceErr := filepath.EvalSymlinks(fields.SourceRepoDir)
	want, repoErr := filepath.EvalSymlinks(repo)
	if sourceErr != nil || repoErr != nil || source != want || fields.MountPolicyDenied || fields.Detached {
		return errors.New("sbx inspect clone source does not match an attached workspace for the expected checkout")
	}
	// Duplicate workspace fields make the source ambiguous, even when the
	// last value happens to match the expected checkout.
	if _, ok := uniqueJSONFields(raw, false, "workspace", "source_repo_dir", "mount_policy_denied", "detached", "host_mounts", "additional_workspaces"); !ok {
		return errors.New("sbx inspect reports an ambiguous clone workspace")
	}
	for _, mount := range fields.HostMounts {
		mounted, err := filepath.EvalSymlinks(mount.HostPath)
		if !mount.ReadOnly && err == nil && pathsOverlap(mounted, source) {
			return fmt.Errorf("sbx inspect reports a writable mount of the clone source at %q", mount.Target)
		}
	}
	remaining := make(map[string]workspaceMount, len(mounts))
	for _, expected := range mounts {
		remaining[expected.Target] = expected
	}
	for _, mounted := range fields.AdditionalWorkspaces {
		expected, ok := remaining[mounted.Target]
		source, err := filepath.EvalSymlinks(mounted.Dir)
		if !ok || err != nil || source != expected.Source || mounted.ReadOnly != (expected.Mode == "ro") {
			return fmt.Errorf("sbx inspect reports an unexpected mount at %q", mounted.Target)
		}
		delete(remaining, mounted.Target)
	}
	for _, expected := range mounts {
		if _, missing := remaining[expected.Target]; missing {
			return fmt.Errorf("sbx inspect does not report the requested mount at %q", expected.Target)
		}
	}
	return nil
}

func uniqueJSONFields(raw []byte, exactKeys bool, names ...string) (map[string]json.RawMessage, bool) {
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
