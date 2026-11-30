#!/usr/bin/env bash
# shellcheck shell=bash
# Refuse to point a sandbox at a git root that contains readable secrets.
set -euo pipefail

pi_sbx_secret_basename() {
  case "$1" in
    .env|.env.*|*.pem|*.key|*.p12|*.pfx|id_rsa|id_dsa|id_ecdsa|id_ed25519|credentials.json|.netrc|.npmrc|.pypirc|.git-credentials|credentials|secret|secrets)
      return 0
      ;;
  esac
  return 1
}

pi_sbx_guard_repo() {
  local repo=$1
  [ -d "$repo" ] || pi_sbx_die "repo does not exist: $repo"
  if [ -f "$repo/.git" ]; then
    pi_sbx_die "repo is a linked git worktree ($repo/.git is a file). Point repo at the main checkout. A worktree does not contain the git directory sbx clone mode expects, and the main .git would stay outside the mount."
  fi
  [ -d "$repo/.git" ] || pi_sbx_die "repo is not a git checkout: $repo"
  git -C "$repo" rev-parse --verify HEAD >/dev/null 2>&1 || pi_sbx_die "repo has no commits: $repo"

  local path base
  while IFS= read -r path; do
    [ -n "$path" ] || continue
    base=$(basename "$path")
    if pi_sbx_secret_basename "$base"; then
      pi_sbx_die "secret-looking path inside the git root (readable at /run/sandbox/source): $path. Move secrets, input, output, and models outside the git root."
    fi
  done <<EOF
$(find -P "$repo" \( -name .git -prune \) -o \( -type f -o -type d -o -type l \) -print)
EOF

  while IFS= read -r path; do
    [ -n "$path" ] || continue
    pi_sbx_guard_link "$repo" "$path"
  done <<EOF
$(find -P "$repo" \( -name .git -prune \) -o -type l -print)
EOF

  pi_sbx_guard_text "$repo/.git/config" ".git/config" || return 1
  if [ -f "$repo/.gitmodules" ]; then
    pi_sbx_warn "repo has submodules. Clone mode does not check out submodule contents as a separate sandbox, and the URLs in .gitmodules are readable."
    pi_sbx_guard_text "$repo/.gitmodules" ".gitmodules" || return 1
  fi

  local hist
  hist=$(git -C "$repo" log --all --pretty=format: --name-only)
  while IFS= read -r path; do
    [ -n "$path" ] || continue
    base=$(basename "$path")
    if pi_sbx_secret_basename "$base"; then
      pi_sbx_die "git history contains a secret-looking path ($path). A clone contains that history. Remove it from history before using this repo, or use a fresh repo."
    fi
  done <<EOF
$hist
EOF
}

pi_sbx_guard_link() {
  local repo=$1 link=$2 target resolved
  target=$(readlink "$link")
  case "$target" in
    *docker.sock*) pi_sbx_die "symlink points at a docker socket: $link -> $target" ;;
  esac
  case "$target" in
    /*) pi_sbx_die "absolute symlink inside the git root: $link -> $target" ;;
  esac
  resolved=$(python3 - "$repo" "$link" "$target" <<'PY'
import os, sys
repo, link, target = sys.argv[1:]
base = os.path.dirname(link)
resolved = os.path.realpath(os.path.join(base, target))
repo = os.path.realpath(repo)
if resolved != repo and not resolved.startswith(repo + os.sep):
    print(resolved)
PY
)
  if [ -n "$resolved" ]; then
    pi_sbx_die "symlink escapes the git root: $link -> $target ($resolved)"
  fi
}

pi_sbx_guard_text() {
  local file=$1 label=$2
  [ -f "$file" ] || return 0
  if ! python3 - "$file" "$label" <<'PY'
import re, sys
path, label = sys.argv[1:]
text = open(path, "r", errors="replace").read()
patterns = [
    r"://[^/\s:]+:[^@\s/]+@",
    r"ghp_[A-Za-z0-9]{20,}",
    r"github_pat_[A-Za-z0-9_]{20,}",
    r"sk-ant-[A-Za-z0-9_-]{10,}",
    r"sk-[A-Za-z0-9]{20,}",
    r"AKIA[0-9A-Z]{16}",
    r"hf_[A-Za-z0-9]{20,}",
]
found = False
for pat in patterns:
    if re.search(pat, text):
        found = True
        break
if found:
    sys.stderr.write("ERROR: " + label + " contains credential material. Move it out of the git root. The matching text is not printed.\n")
    sys.exit(1)
PY
  then
    return 1
  fi
}
