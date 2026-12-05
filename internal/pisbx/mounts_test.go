package pisbx

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func TestRunAndAttachUseRepositoryMounts(t *testing.T) {
	for _, template := range []agentTemplate{piTemplate, openCodeTemplate} {
		t.Run(template.name, func(t *testing.T) {
			a, fake, output := newTestApp(t)
			a.template, a.terminal = template, true
			putConfig(t, a, "1234")
			if err := a.execute([]string{"build"}); err != nil {
				t.Fatal(err)
			}
			putVerified(t, a, "1234")

			reference := filepath.Join(t.TempDir(), "project reference")
			if err := os.Mkdir(reference, 0700); err != nil {
				t.Fatal(err)
			}
			first := []workspaceMount{
				{reference, sessionMount{"/mnt/reference", "ro"}},
				{t.TempDir(), sessionMount{"/mnt/output", "rw"}},
			}
			second := []workspaceMount{{t.TempDir(), sessionMount{"/mnt/other", "rw"}}}
			var firstLaunch, firstCreate []string
			var firstRepo string
			for i, mounts := range [][]workspaceMount{first, second, nil} {
				repo, err := filepath.EvalSymlinks(makeTestRepo(t))
				if err != nil {
					t.Fatal(err)
				}
				if len(mounts) > 0 {
					raw, err := json.Marshal(mounts)
					if err != nil {
						t.Fatal(err)
					}
					putFile(t, filepath.Join(repo, mountConfig), string(raw))
				}
				t.Chdir(repo)
				name := fmt.Sprintf("mount-test-%d", i)
				if err := a.execute([]string{"run", "--name", name}); err != nil {
					t.Fatalf("run %s: %v\n%s", name, err, output)
				}
				workspaceArgs := []string{repo}
				for _, mount := range mounts {
					source, err := filepath.EvalSymlinks(mount.Source)
					if err != nil {
						t.Fatal(err)
					}
					workspace := source + ":" + mount.Target
					if mount.Mode == "ro" {
						workspace += ":ro"
					}
					workspaceArgs = append(workspaceArgs, workspace)
				}
				if got := fake.workspaces[name]; !slices.Equal(got, workspaceArgs) {
					t.Fatalf("workspaces = %q, want %q", got, workspaceArgs)
				}
				launch := fake.calls[len(fake.calls)-1]
				expected := []string{"--no-input", "exec", "-it", name, "--", "/usr/bin/node", sessionInGuest, "1234", repo}
				switch i {
				case 0:
					expected = append(expected, "--mounts", `[{"target":"/mnt/reference","mode":"ro"},{"target":"/mnt/output","mode":"rw"}]`)
					firstRepo, firstLaunch, firstCreate = repo, launch, workspaceArgs
				case 1:
					expected = append(expected, "--mounts", `[{"target":"/mnt/other","mode":"rw"}]`)
				}
				expected = append(expected, template.launchArgs()...)
				if !slices.Equal(launch, expected) {
					t.Fatalf("launch = %q, want %q", launch, expected)
				}
			}

			putFile(t, filepath.Join(firstRepo, mountConfig), "invalid after creation")
			t.Chdir(t.TempDir())
			if err := a.execute([]string{"attach", "mount-test-0"}); err != nil {
				t.Fatal(err)
			}
			if got := fake.calls[len(fake.calls)-1]; !slices.Equal(got, firstLaunch) {
				t.Fatalf("attach = %q, want original launch %q", got, firstLaunch)
			}
			fake.workspaces["mount-test-0"] = slices.Clone(firstCreate)
			fake.workspaces["mount-test-0"][1] = firstCreate[1][:len(firstCreate[1])-len(":ro")]
			fake.calls = nil
			requireError(t, a.execute([]string{"attach", "mount-test-0"}), `unexpected mount at "/mnt/reference"`)
			if fake.called("exec") {
				t.Fatal("attach started the agent with mismatched mount permissions")
			}
		})
	}
}

func TestRunRefusesInvalidMountsBeforeCreate(t *testing.T) {
	a, fake, _ := newTestApp(t)
	repo := makeTestRepo(t)
	putConfig(t, a, "1234")
	if err := a.execute([]string{"build"}); err != nil {
		t.Fatal(err)
	}
	putVerified(t, a, "1234")
	t.Chdir(repo)
	outside := t.TempDir()
	for _, tc := range []struct{ name, config, want string }{
		{"relative source", `[{"source":"docs","target":"/mnt/docs","mode":"ro"}]`, `source "docs"`},
		{"missing source", fmt.Sprintf(`[{"source":%q,"target":"/mnt/docs","mode":"ro"}]`, filepath.Join(outside, "missing")), "missing"},
		{"checkout parent", fmt.Sprintf(`[{"source":%q,"target":"/mnt/docs","mode":"rw"}]`, filepath.Dir(repo)), "overlaps the Git checkout"},
		{"protected target", fmt.Sprintf(`[{"source":%q,"target":"/run/sandbox/source","mode":"rw"}]`, outside), "/run/sandbox/source"},
		{"nested targets", fmt.Sprintf(`[{"source":%q,"target":"/mnt/docs","mode":"ro"},{"source":%q,"target":"/mnt/docs/nested","mode":"rw"}]`, outside, outside), `target "/mnt/docs/nested" overlaps target "/mnt/docs"`},
		{"duplicate mode", fmt.Sprintf(`[{"source":%q,"target":"/mnt/docs","mode":"ro","mode":"rw"}]`, outside), "one source, target, and mode"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			putFile(t, filepath.Join(repo, mountConfig), tc.config)
			requireError(t, a.execute([]string{"run", "--name", "invalid"}), tc.want)
			if fake.called("create") || fake.called("exec") {
				t.Fatal("invalid mounts reached sandbox creation or execution")
			}
		})
	}
}

func TestSessionWorkspaceBinds(t *testing.T) {
	node, script := copyGuestScript(t, "pi-sbx-session.js")
	const test = `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const { workspaceBinds } = require(process.argv[1]);
fs.lstatSync = () => ({ isDirectory: () => true });
fs.realpathSync = (path) => path;
const reference = { target: "/mnt/reference", mode: "ro" };
const output = { target: "/mnt/output", mode: "rw" };
assert.deepEqual(workspaceBinds("/project", []), []);
assert.deepEqual(workspaceBinds("/project", [reference, output]), [
  "--ro-bind", reference.target, reference.target,
  "--bind", output.target, output.target,
]);
assert.throws(() => workspaceBinds("/mnt/reference/project", [reference]), /invalid external mount/);
assert.throws(() => workspaceBinds("/project", [reference, reference]), /invalid external mount/);
assert.throws(() => workspaceBinds("/project", [{ target: "/mnt/../run", mode: "rw" }]), /invalid external mount/);
fs.realpathSync = () => "/run/sandbox/source";
assert.throws(() => workspaceBinds("/project", [reference]), /not a directory/);
`
	if output, err := exec.Command(node, "-e", test, script).CombinedOutput(); err != nil {
		t.Fatalf("guest mount arguments: %v\n%s", err, output)
	}
}
