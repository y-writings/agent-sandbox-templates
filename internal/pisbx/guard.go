package pisbx

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var credentialMaterial = regexp.MustCompile(
	`://[^/\s:]+:[^@\s/]+@|ghp_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|sk-ant-[A-Za-z0-9_-]{10,}|sk-[A-Za-z0-9]{20,}|AKIA[0-9A-Z]{16}|hf_[A-Za-z0-9]{20,}`,
)

func secretName(name string) bool {
	switch name {
	case ".env", "id_rsa", "id_dsa", "id_ecdsa", "id_ed25519", "credentials.json",
		".netrc", ".npmrc", ".pypirc", ".git-credentials", "credentials", "secret", "secrets":
		return true
	}
	switch filepath.Ext(name) {
	case ".pem", ".key", ".p12", ".pfx":
		return true
	}
	return strings.HasPrefix(name, ".env.")
}

func (a *app) guardRepo(repo string) error {
	root, err := os.OpenRoot(repo)
	if err != nil {
		return fmt.Errorf("cannot open repo %s: %w", repo, err)
	}
	defer root.Close()
	gitDir, err := root.Lstat(".git")
	if err != nil {
		return fmt.Errorf("repo is not a git checkout: %s: %w", repo, err)
	}
	if gitDir.Mode().IsRegular() {
		return fmt.Errorf("repo is a linked git worktree (%s/.git is a file). Point repo at the main checkout", repo)
	}
	if !gitDir.IsDir() {
		return fmt.Errorf("repo has no .git directory: %s", repo)
	}
	if err := guardFiles(root); err != nil {
		return err
	}

	if _, err := a.gitOutput(repo, "rev-parse", "--verify", "HEAD"); err != nil {
		return fmt.Errorf("cannot verify HEAD in %s", repo)
	}
	history, err := a.gitOutput(repo, "log", "--all", "HEAD", "--format=", "--name-only", "-z")
	if err != nil {
		return fmt.Errorf("cannot inspect git history in %s", repo)
	}
	for _, name := range strings.Split(string(history), "\x00") {
		if secretName(filepath.Base(name)) {
			return fmt.Errorf("git history contains a secret-looking path (%q). Remove it from history before using this repo, or use a fresh repo", name)
		}
	}
	if _, err := root.Stat(".gitmodules"); err == nil {
		a.warn("repo has submodules. Clone mode exposes .gitmodules on the read-only source mount.")
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func guardFiles(root *os.Root) error {
	err := fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Name() == ".git" && entry.IsDir() {
			return fs.SkipDir
		}
		if secretName(entry.Name()) {
			return fmt.Errorf("secret-looking path inside the git root (readable at /run/sandbox/source): %q. Move secrets, input, output, and models outside the git root", path)
		}
		if entry.Type()&os.ModeSymlink == 0 {
			return nil
		}
		target, err := root.Readlink(path)
		if err != nil {
			return err
		}
		switch {
		case strings.Contains(target, "docker.sock"):
			return fmt.Errorf("symlink points at a docker socket: %q -> %q", path, target)
		case filepath.IsAbs(target):
			return fmt.Errorf("absolute symlink inside the git root: %q -> %q", path, target)
		case !filepath.IsLocal(filepath.Join(filepath.Dir(path), target)):
			return fmt.Errorf("symlink escapes the git root: %q -> %q", path, target)
		}
		if _, err := root.Stat(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("cannot resolve symlink %q within the git root: %w", path, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, name := range []string{".git/config", ".gitmodules"} {
		info, err := root.Stat(name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s must be a regular file", name)
		}
		raw, err := root.ReadFile(name)
		if err != nil {
			return err
		}
		if credentialMaterial.Match(raw) {
			return fmt.Errorf("%s contains credential material. Move it out of the git root. The matching text is not printed", name)
		}
	}
	return nil
}
