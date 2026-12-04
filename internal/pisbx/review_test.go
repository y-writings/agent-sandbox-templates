package pisbx

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

func reviewRepo(t *testing.T) (*app, *fakeSBX, *bytes.Buffer, string, string) {
	t.Helper()
	a, fake, out := newTestApp(t)
	host, guest := makeTestRepo(t), t.TempDir()
	testGit(t, host, "clone", "--no-local", "-q", host, guest)
	testGit(t, guest, "switch", "-qc", "work/task")
	testGit(t, host, "remote", "add", "sandbox-task", guest)
	putConfig(t, a, "1234")
	putFile(t, a.statePath("task"), "mode=clone\nrepo="+host+"\nport=1234\nsession=loopback\n")
	fake.sandboxes["task"], fake.inspectRepo = guest, host
	return a, fake, out, host, guest
}

func commitFile(t *testing.T, repo, file, content string) string {
	t.Helper()
	putFile(t, filepath.Join(repo, file), content+"\n")
	testGit(t, repo, "add", "--", file)
	testGit(t, repo, "commit", "-qm", content)
	return testGit(t, repo, "rev-parse", "HEAD")
}

func runReviewCommand(t *testing.T, a *app, args ...string) {
	t.Helper()
	if err := a.execute(args); err != nil {
		t.Fatalf("pi-sbx %v: %v\n%s", args, err, a.out)
	}
}

func TestCollectAndImportReviewedCommits(t *testing.T) {
	a, _, out, host, guest := reviewRepo(t)
	first := commitFile(t, guest, "first.txt", "first version")
	putFile(t, filepath.Join(host, "README"), "host work in progress\n")
	testGit(t, host, "config", "diff.external", "false")
	runReviewCommand(t, a, "collect", "task", "--base", "main", "--patch")
	for _, want := range []string{"collected sandbox-task/work/task at " + first, "+first version"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("collect omitted %q:\n%s", want, out)
		}
	}
	requireError(t, a.execute([]string{"import", "task", "--sha", first[:10], "--into", "pr/task"}), "full commit SHA")
	base := testGit(t, host, "rev-parse", "main")
	unrelated := testGit(t, host, "commit-tree", base+"^{tree}", "-p", base, "-m", "host-only commit")
	requireError(t, a.execute([]string{"import", "task", "--sha", unrelated, "--into", "pr/task"}), "was not collected")
	runReviewCommand(t, a, "import", "task", "--sha", first, "--into", "pr/task")
	if got := testGit(t, host, "rev-parse", "pr/task"); got != first {
		t.Fatalf("created branch at %s, want %s", got, first)
	}

	commitFile(t, guest, "second.txt", "second version")
	last := commitFile(t, guest, "third.txt", "third version")
	out.Reset()
	runReviewCommand(t, a, "collect", "task", "--base", "main", "--since", first, "--patch")
	full, incremental, ok := strings.Cut(out.String(), "changes since previous review "+first+".."+last)
	if !ok || !strings.Contains(full, "+first version") || strings.Contains(incremental, "+first version") ||
		!strings.Contains(incremental, "+second version") || !strings.Contains(incremental, "+third version") {
		t.Fatalf("incorrect full or incremental patch:\n%s", out)
	}
	linked := filepath.Join(t.TempDir(), "checked-out-pr")
	testGit(t, host, "worktree", "add", "-q", linked, "pr/task")
	requireError(t, a.execute([]string{"import", "task", "--sha", last, "--into", "pr/task"}), "could not import")
	if got := testGit(t, linked, "rev-parse", "HEAD"); got != first {
		t.Fatalf("import changed a checked-out branch to %s", got)
	}
	testGit(t, host, "worktree", "remove", linked)
	runReviewCommand(t, a, "import", "task", "--sha", last, "--into", "pr/task")
	for _, sha := range []string{last, first} {
		out.Reset()
		runReviewCommand(t, a, "import", "task", "--sha", sha, "--into", "pr/task")
		if !strings.Contains(out.String(), "already contains "+sha) {
			t.Fatalf("expected a no-op for %s:\n%s", sha, out)
		}
	}
	if got := testGit(t, host, "rev-parse", "pr/task"); got != last {
		t.Fatalf("branch is at %s, want %s", got, last)
	}
	if testGit(t, host, "branch", "--show-current") != "main" || testGit(t, host, "status", "--porcelain") != "M README" {
		t.Fatal("review workflow changed the host checkout")
	}
}

func TestSyncMergeAndDivergedImport(t *testing.T) {
	a, fake, out, host, guest := reviewRepo(t)
	first := commitFile(t, guest, "first.txt", "sandbox first change")
	runReviewCommand(t, a, "collect", "task")
	runReviewCommand(t, a, "import", "task", "--sha", first, "--into", "pr/task")
	testGit(t, host, "switch", "-q", "pr/task")
	hostTip := commitFile(t, host, "host.txt", "host first change")
	putFile(t, filepath.Join(host, "uncommitted.txt"), "host uncommitted file\n")
	sandboxTip := commitFile(t, guest, "sandbox.txt", "sandbox second change")

	fake.allowExtra = true
	requireError(t, a.execute([]string{"sync", "task", "--from", "pr/task"}), "network allows")
	fake.allowExtra = false
	putFile(t, filepath.Join(guest, "dirty.txt"), "guest uncommitted file\n")
	requireError(t, a.execute([]string{"sync", "task", "--from", "pr/task"}), "uncommitted work")
	if got := testGit(t, guest, "rev-parse", "HEAD"); got != sandboxTip {
		t.Fatalf("refused sync changed the guest tip to %s", got)
	}
	testGit(t, guest, "add", "dirty.txt")
	testGit(t, guest, "commit", "-qm", "finish guest work")
	testGit(t, guest, "config", "branch.work/task.mergeOptions", "--squash --no-commit")
	sandboxTip = testGit(t, guest, "rev-parse", "HEAD")
	runReviewCommand(t, a, "sync", "task", "--from", "pr/task")
	if !missingFile(filepath.Join(guest, "uncommitted.txt")) {
		t.Fatal("sync copied an uncommitted host file")
	}
	if parents := testGit(t, guest, "show", "-s", "--format=%P", "HEAD"); parents != sandboxTip+" "+hostTip {
		t.Fatalf("wrong merge parents: %s", parents)
	}
	merged := testGit(t, guest, "rev-parse", "HEAD")
	out.Reset()
	runReviewCommand(t, a, "collect", "task", "--base", "main", "--since", first, "--patch")
	if !strings.Contains(out.String(), "+host first change") || !strings.Contains(out.String(), "+sandbox second change") {
		t.Fatalf("review omitted integrated changes:\n%s", out)
	}

	newHost := commitFile(t, host, "later.txt", "host moved after review")
	testGit(t, host, "switch", "-q", "main")
	requireError(t, a.execute([]string{"import", "task", "--sha", merged, "--into", "pr/task"}), "pi-sbx sync task --from 'pr/task'")
	if got := testGit(t, host, "rev-parse", "pr/task"); got != newHost {
		t.Fatalf("diverged import overwrote host commit %s with %s", newHost, got)
	}
	runReviewCommand(t, a, "sync", "task", "--from", "pr/task")
	runReviewCommand(t, a, "collect", "task", "--base", "main", "--since", merged, "--patch")
	updated := testGit(t, guest, "rev-parse", "HEAD")
	runReviewCommand(t, a, "import", "task", "--sha", updated, "--into", "pr/task")
	if got := testGit(t, host, "rev-parse", "pr/task"); got != updated {
		t.Fatalf("resynced import left %s, want %s", got, updated)
	}
}

func TestSyncConflictCanBeResolvedInSandbox(t *testing.T) {
	a, _, _, host, guest := reviewRepo(t)
	testGit(t, host, "switch", "-qc", "pr/task")
	hostTip := commitFile(t, host, "README", "host edition")
	commitFile(t, guest, "README", "sandbox edition")
	requireError(t, a.execute([]string{"sync", "task", "--from", "pr/task"}), "pi-sbx attach task")
	if got := testGit(t, guest, "rev-parse", "MERGE_HEAD"); got != hostTip {
		t.Fatalf("merge did not leave host commit in MERGE_HEAD: %s", got)
	}
	requireError(t, a.execute([]string{"sync", "task", "--from", "pr/task"}), "merge in progress")
	merged := commitFile(t, guest, "README", "resolved edition")
	testGit(t, host, "switch", "-q", "main")
	runReviewCommand(t, a, "collect", "task", "--base", "main", "--patch")
	runReviewCommand(t, a, "import", "task", "--sha", merged, "--into", "pr/task")
	if got := testGit(t, host, "show", "pr/task:README"); got != "resolved edition" {
		t.Fatalf("imported incorrect resolution: %s", got)
	}
}
