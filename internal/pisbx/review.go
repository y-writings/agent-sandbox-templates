package pisbx

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

const sandboxSource = "/run/sandbox/source"

func (a *app) resolveCommit(repo, revision string) (string, error) {
	raw, err := a.gitOutput(repo, "rev-parse", "--verify", "--end-of-options", revision+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("could not resolve commit %q: %w", revision, err)
	}
	return strings.TrimSpace(string(raw)), nil
}

func (a *app) exactCommit(repo, sha string) (string, error) {
	if !commitID.MatchString(sha) {
		return "", fmt.Errorf("expected a full commit SHA, got %q", sha)
	}
	resolved, err := a.resolveCommit(repo, sha)
	if err != nil {
		return "", err
	}
	if resolved != sha {
		return "", fmt.Errorf("%s is not a commit SHA", sha)
	}
	return sha, nil
}

func (a *app) hostBranchRef(repo, branch string) (string, error) {
	ref := "refs/heads/" + branch
	if branch == "HEAD" || strings.HasPrefix(branch, "-") {
		return "", fmt.Errorf("invalid host branch name %q", branch)
	}
	if _, err := a.gitOutput(repo, "check-ref-format", ref); err != nil {
		return "", fmt.Errorf("invalid host branch name %q: %w", branch, err)
	}
	return ref, nil
}

func (a *app) sync(name, from string) error {
	record, err := a.sandboxRecord(name)
	if err != nil {
		return err
	}
	repo, port := record["repo"], record["port"]
	if record["session"] != "loopback" {
		return fmt.Errorf("sandbox %s predates isolated %s sessions. Collect its changes and create a fresh sandbox to use sync", name, a.template.displayName)
	}
	ref, err := a.hostBranchRef(repo, from)
	if err != nil {
		return err
	}
	tip, err := a.resolveCommit(repo, ref)
	if err != nil {
		return err
	}
	session, err := a.lockSession(name)
	if err != nil {
		return err
	}
	defer session.Close()

	mounts, err := recordedMounts(record)
	if err != nil {
		return fmt.Errorf("sandbox %s has invalid recorded mounts: %w", name, err)
	}
	if _, err := a.inspectWorkspace(name, repo, mounts); err != nil {
		return fmt.Errorf("refusing to sync sandbox %s: %w", name, err)
	}
	for _, check := range []func() error{a.checkHostSettings, a.checkPreset, func() error { return a.checkSandboxPolicy(name, port) }} {
		if err := check(); err != nil {
			return fmt.Errorf("refusing to sync sandbox %s: %w", name, err)
		}
	}
	// Git can invoke repository-configured hooks, filters, or merge drivers.
	// Run it inside the same isolation boundary as the agent.
	guestGit := guestCommand(name, sessionArgs(port, repo, "git", "-C", repo)...)
	branch, err := a.sandboxBranch(name, guestGit)
	if err != nil {
		return err
	}
	status, err := a.sandboxStatus(guestGit)
	if err != nil {
		return err
	}
	if a.mergeInProgress(guestGit) {
		return fmt.Errorf("sandbox %s has a merge in progress. Resume with: %s attach %s", name, a.template.cli(), name)
	}
	if len(status) != 0 {
		a.show(status)
		return fmt.Errorf("sandbox %s has uncommitted work. Commit it before syncing", name)
	}

	a.say("sync %s at %s into %s/%s", from, tip, name, branch)
	source := sandboxSource + "/.git"
	// Fetch the selected commit through the existing read-only clone source.
	// Limit the transport to local files, and leave guest remotes alone.
	if err := a.sbx(append(guestGit, "-c", "protocol.allow=never", "-c", "protocol.file.allow=always",
		"-c", "safe.directory="+source, "fetch", "--no-tags", "--no-recurse-submodules",
		"--no-write-fetch-head", "--no-auto-maintenance", "--refmap=", source, tip)...); err != nil {
		return fmt.Errorf("could not fetch host commit %s from the sandbox source mount: %w", tip, err)
	}
	err = a.sbx(append(guestGit, "-c", "submodule.recurse=false", "merge", "--ff", "--no-edit",
		"--no-squash", "--commit", "--no-autostash", "--no-overwrite-ignore", tip)...)
	if err != nil {
		if a.mergeInProgress(guestGit) {
			return fmt.Errorf("merge left in sandbox %s. Resolve and commit it with: %s attach %s: %w", name, a.template.cli(), name, err)
		}
		return fmt.Errorf("could not merge host commit %s in sandbox %s: %w", tip, name, err)
	}
	a.info("collect the synchronized branch for review: %s collect %s --patch", a.template.cli(), name)
	return nil
}

func (a *app) mergeInProgress(guestGit []string) bool {
	_, err := a.sbxOutput(append(guestGit, "rev-parse", "--verify", "-q", "MERGE_HEAD")...)
	return err == nil
}

func (a *app) importCommit(name, approved, into string) error {
	record, err := a.sandboxRecord(name)
	if err != nil {
		return err
	}
	repo := record["repo"]
	ref, err := a.hostBranchRef(repo, into)
	if err != nil {
		return err
	}
	sha, err := a.exactCommit(repo, approved)
	if err != nil {
		return err
	}
	fetched, err := a.refsContain(repo, remoteRefs(sandboxRemote(name)), sha)
	if err != nil {
		return err
	}
	if !fetched {
		return fmt.Errorf("%s was not collected from sandbox %s. Run: %s collect %s --patch", sha, name, a.template.cli(), name)
	}
	if _, err := a.gitOutput(repo, "symbolic-ref", "-q", ref); err == nil {
		return fmt.Errorf("host branch %q is a symbolic ref", into)
	}

	current, err := a.gitOutput(repo, "rev-parse", "--verify", "--quiet", "--end-of-options", ref)
	if err == nil {
		tip := strings.TrimSpace(string(current))
		if contained, err := a.isAncestor(repo, sha, tip); err != nil {
			return err
		} else if contained {
			a.info("%s already contains %s", into, sha)
			return nil
		}
		if fastForward, err := a.isAncestor(repo, tip, sha); err != nil {
			return err
		} else if !fastForward {
			return fmt.Errorf("host branch %q and %s have diverged. Run %s sync %s --from %s, then collect and review again before importing", into, sha, a.template.cli(), name, shellQuote(into))
		}
	} else if !exitOne(err) {
		return err
	}
	// A local fetch enforces fast-forward updates and refuses to update a
	// checked-out branch. The ref lock also catches concurrent branch updates.
	if err := a.git(repo, "fetch", "--atomic", "--no-tags", "--no-recurse-submodules", "--no-write-fetch-head",
		"--no-auto-maintenance", "--refmap=", ".", sha+":"+ref); err != nil {
		return fmt.Errorf("could not import %s into %q: %w", sha, into, err)
	}
	a.info("imported %s into %s", sha, into)
	return nil
}

func (a *app) isAncestor(repo, ancestor, tip string) (bool, error) {
	_, err := a.gitOutput(repo, "merge-base", "--is-ancestor", ancestor, tip)
	if exitOne(err) {
		return false, nil
	}
	return err == nil, err
}

func exitOne(err error) bool {
	var status *exec.ExitError
	return errors.As(err, &status) && status.ExitCode() == 1
}
