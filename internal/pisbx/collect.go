package pisbx

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

type remoteBranch struct {
	name, tip string
}

var commitID = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

func (a *app) uncollected(repo, remote string) ([]remoteBranch, error) {
	prefix := "refs/remotes/" + remote + "/"
	raw, err := a.gitOutput(repo, "for-each-ref", "--format=%(refname)%00%(objectname)", prefix)
	if err != nil {
		return nil, err
	}
	var branches []remoteBranch
	for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		if line == "" {
			continue
		}
		ref, tip, ok := strings.Cut(line, "\x00")
		if !ok || !strings.HasPrefix(ref, prefix) || !commitID.MatchString(tip) {
			return nil, errors.New("git returned an invalid sandbox remote ref")
		}
		name := strings.TrimPrefix(ref, prefix)
		if name == "HEAD" {
			continue
		}
		local, err := a.gitOutput(repo, "for-each-ref", "--count=1", "--format=%(refname)", "--contains", tip, "refs/heads/")
		if err != nil {
			return nil, err
		}
		if len(local) == 0 {
			branches = append(branches, remoteBranch{name, tip})
		}
	}
	return branches, nil
}

func (a *app) sandboxStatus(name, repo string) ([]byte, error) {
	return a.sbxOutput("exec", name, "--", "git", "-C", repo, "status", "--porcelain")
}

func (a *app) sandboxBranch(name, repo string) error {
	raw, err := a.sbxOutput("exec", name, "--", "git", "-C", repo, "symbolic-ref", "-q", "HEAD")
	if err != nil || !strings.HasPrefix(strings.TrimSpace(string(raw)), "refs/heads/") {
		return fmt.Errorf("sandbox %s has a detached or unreadable HEAD; create a branch inside the sandbox before collect or safe removal", name)
	}
	return nil
}

func (a *app) fetchSandbox(name, repo, remote string) error {
	// sbx exec starts a stopped sandbox. The kit entrypoint is sleep.
	if err := a.sbx("exec", name, "--", "true"); err != nil {
		return err
	}
	return a.git(repo, "fetch", remote)
}

func (a *app) collect(name string) error {
	record, err := a.sandboxRecord(name)
	if err != nil {
		return err
	}
	repo, remote := record["repo"], "sandbox-"+name
	if _, err := a.gitOutput(repo, "remote", "get-url", remote); err != nil {
		return fmt.Errorf("host repo has no usable remote %s: %w", remote, err)
	}
	a.say("fetch %s", remote)
	if err := a.fetchSandbox(name, repo, remote); err != nil {
		return err
	}
	if err := a.sandboxBranch(name, repo); err != nil {
		return err
	}
	raw, err := a.gitOutput(repo, "branch", "-r", "--list", remote+"/*")
	if err != nil {
		return err
	}
	a.info("remote branches:")
	a.show(raw)
	branches, err := a.uncollected(repo, remote)
	if err != nil {
		return err
	}
	a.say("uncollected branches (not contained in any local branch)")
	for _, branch := range branches {
		a.info("%s/%s", remote, branch.name)
		if err := a.showChanges(repo, branch.tip); err != nil {
			return err
		}
		a.info("to keep this tip: git -C %s branch %s %s", shellQuote(repo), shellQuote("preserve/"+name+"/"+branch.name), branch.tip)
	}
	if len(branches) == 0 {
		a.info("every fetched tip is on a local branch")
	}
	status, err := a.sandboxStatus(name, repo)
	switch {
	case err != nil:
		a.warn("could not read git status inside %s: %v", name, err)
	case len(status) != 0:
		a.warn("the sandbox has uncommitted or untracked files. Git fetch cannot collect them.")
		a.show(status)
	default:
		a.info("sandbox worktree is clean")
	}
	return nil
}

func (a *app) showChanges(repo, tip string) error {
	raw, err := a.gitOutput(repo, "merge-base", "HEAD", tip)
	if err != nil {
		a.warn("no merge-base with HEAD; showing the branch tip")
		raw, err := a.gitOutput(repo, "log", "--oneline", "-n", "20", tip)
		if err == nil {
			a.show(raw)
		}
		return err
	}
	base := strings.TrimSpace(string(raw))
	for _, args := range [][]string{{"log", "--oneline", base + ".." + tip}, {"diff", "--stat", base, tip}} {
		raw, err := a.gitOutput(repo, args...)
		if err != nil {
			return err
		}
		a.show(raw)
	}
	paths, err := a.gitOutput(repo, "diff", "--name-only", "-z", base, tip)
	if err != nil {
		return err
	}
	flagged := false
	for _, path := range strings.Split(string(paths), "\x00") {
		if sensitivePath(path) {
			flagged = true
			a.info("! review before running on the host: %q", path)
		}
	}
	if !flagged {
		a.info("no executable-config paths in the diff")
	}
	return nil
}

func sensitivePath(path string) bool {
	for _, segment := range strings.Split(path, "/") {
		if segment == ".github" || segment == ".husky" || segment == ".pi" {
			return true
		}
	}
	switch filepath.Base(path) {
	case "Makefile", "makefile", "GNUmakefile", "justfile", "package.json", "package-lock.json", "pnpm-lock.yaml",
		"yarn.lock", ".gitmodules", ".envrc", "Dockerfile", "docker-compose.yml", "docker-compose.yaml",
		"pyproject.toml", "setup.py", "Cargo.toml", "build.rs", "AGENTS.md", "CLAUDE.md", ".pre-commit-config.yaml", ".gitlab-ci.yml":
		return true
	}
	return strings.HasSuffix(path, ".sh") || strings.HasSuffix(path, ".bash")
}

func shellQuote(raw string) string {
	return "'" + strings.ReplaceAll(raw, "'", "'\"'\"'") + "'"
}

type removeMode int

const (
	safeRemove removeMode = iota
	preserve
	discard
)

var errUncollected = errors.New("fetched commits are not on a local branch")

func removeOptions(args []string) (string, removeMode, error) {
	var names []string
	mode := safeRemove
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--preserve", "--discard":
			if mode != safeRemove {
				return "", mode, errors.New("usage: pi-sbx rm NAME [--preserve | --discard]")
			}
			mode = preserve
			if args[i] == "--discard" {
				mode = discard
			}
		case "--":
			names = append(names, args[i+1:]...)
			i = len(args)
		default:
			names = append(names, args[i])
		}
	}
	name, err := oneName("rm", names)
	return name, mode, err
}

func (a *app) remove(name string, mode removeMode) error {
	record, err := a.sandboxRecord(name)
	if err != nil {
		return err
	}
	if mode != discard {
		session, err := a.lockSession(name)
		if err != nil {
			return err
		}
		defer session.Close()
	}
	repo, remote := record["repo"], "sandbox-"+name
	if mode == discard {
		if _, err := a.inspectWork(name, repo, remote); err != nil {
			a.warn("%v", err)
		}
		a.warn("discarding sandbox %s, including anything not on a local branch", name)
	} else {
		branches, err := a.inspectWork(name, repo, remote)
		if err != nil {
			return err
		}
		if len(branches) != 0 {
			for _, branch := range branches {
				a.info("uncollected: %s/%s", remote, branch.name)
			}
			if mode == safeRemove {
				return fmt.Errorf("refusing to remove %s: %w. Re-run with --preserve or --discard", name, errUncollected)
			}
			if err := a.preserveBranches(repo, name, branches); err != nil {
				return err
			}
		}
	}
	if err := a.sbx("rm", "--force", name); err != nil {
		return err
	}
	if err := removeFile(a.statePath(name)); err != nil {
		return err
	}
	a.info("removed %s", name)
	return nil
}

func (a *app) inspectWork(name, repo, remote string) ([]remoteBranch, error) {
	if _, err := a.gitOutput(repo, "remote", "get-url", remote); err != nil {
		return nil, fmt.Errorf("refusing to remove %s because its commits could not be fetched: %w", name, err)
	}
	// Stop all existing guest processes before fetching. A stopped sandbox's
	// Git remote is unavailable, so restart its sleep-only kit entrypoint.
	if err := a.sbx("exec", name, "--", "true"); err != nil {
		return nil, fmt.Errorf("refusing to remove %s because it could not be started: %w", name, err)
	}
	if err := a.sbx("stop", name); err != nil {
		return nil, fmt.Errorf("refusing to remove %s because it could not be stopped: %w", name, err)
	}
	if err := a.fetchSandbox(name, repo, remote); err != nil {
		return nil, fmt.Errorf("refusing to remove %s because its commits could not be fetched: %w", name, err)
	}
	status, err := a.sandboxStatus(name, repo)
	if err != nil {
		return nil, fmt.Errorf("refusing to remove %s because its worktree could not be inspected: %w", name, err)
	}
	if len(status) != 0 {
		a.show(status)
		return nil, fmt.Errorf("refusing to remove %s while it has uncommitted work. Commit inside the sandbox and collect, or use --discard", name)
	}
	if err := a.sandboxBranch(name, repo); err != nil {
		return nil, err
	}
	return a.uncollected(repo, remote)
}

func (a *app) preserveBranches(repo, name string, branches []remoteBranch) error {
	var updates strings.Builder
	for _, branch := range branches {
		fmt.Fprintf(&updates, "create refs/heads/preserve/%s/%s %s\n", name, branch.name, branch.tip)
	}
	if err := a.runCommand(a.ctx, strings.NewReader(updates.String()), a.out, a.err, "git", "-C", repo, "update-ref", "--stdin"); err != nil {
		return fmt.Errorf("could not create preserve branches for %s: %w", name, err)
	}
	for _, branch := range branches {
		a.info("created branch preserve/%s/%s", name, branch.name)
	}
	return nil
}
