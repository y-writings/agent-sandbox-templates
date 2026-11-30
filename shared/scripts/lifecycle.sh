#!/usr/bin/env bash
# shellcheck shell=bash
# Create, attach, collect, stop, and remove. pi starts only in pi_sbx_start_pi,
# and only after pi_sbx_assert_sandbox_policy has returned.
set -euo pipefail

pi_sbx_cmd_run() {
  local name=""
  while [ $# -gt 0 ]; do
    case "$1" in
      --name)
        name=${2:-}
        [ -n "$name" ] || pi_sbx_die "run --name needs a value"
        shift 2
        ;;
      --name=*) name=${1#--name=}; shift ;;
      *) pi_sbx_die "unknown run argument: $1" ;;
    esac
  done
  pi_sbx_prepare_run || return 1
  if [ -z "$name" ]; then
    name=$(pi_sbx_new_name)
  fi
  pi_sbx_name_ok "$name" || pi_sbx_die "sandbox name is not accepted: $name"
  if pi_sbx_sandbox_exists "$name"; then
    pi_sbx_die "sandbox $name already exists. pi-sbx run always creates a fresh sandbox. Reuse it with: pi-sbx attach $name"
  fi
  pi_sbx_create_sandbox "$name" "$PI_SBX_REPO" || return 1
  pi_sbx_start_pi "$name"
}

pi_sbx_cmd_attach() {
  local name=${1:-}
  [ -n "$name" ] || pi_sbx_die "usage: pi-sbx attach NAME"
  pi_sbx_prepare_run || return 1
  pi_sbx_attach_checks "$name" || return 1
  pi_sbx_apply_policy "$name" "$PI_SBX_PORT" || return 1
  pi_sbx_assert_sandbox_policy "$name" "$PI_SBX_PORT" || return 1
  pi_sbx_start_pi "$name"
}

pi_sbx_prepare_run() {
  pi_sbx_require_setup
  pi_sbx_load_config
  pi_sbx_require_model_config
  pi_sbx_need git
  [ -f "$(pi_sbx_rendered_kit)/spec.yaml" ] || pi_sbx_die "no rendered kit. Run: pi-sbx build"
  [ -f "$(pi_sbx_rendered_kit)/files/home/.pi/agent/models.json" ] || pi_sbx_die "rendered kit has no models.json. Run: pi-sbx build"
  pi_sbx_require_stamp
  pi_sbx_assert_host_settings || return 1
  pi_sbx_assert_preset || return 1
  pi_sbx_assert_no_global_allows || return 1
  pi_sbx_guard_repo "$PI_SBX_REPO"
}

pi_sbx_sandbox_exists() {
  local name=$1 line
  while IFS= read -r line; do
    [ "$line" = "$name" ] && return 0
  done <<EOF
$(pi_sbx_sbx ls -q 2>/dev/null || true)
EOF
  return 1
}

pi_sbx_create_sandbox() {
  local name=$1 repo=$2 kit
  kit=$(pi_sbx_rendered_kit)
  pi_sbx_say "creating sandbox $name (clone mode, pi is not started)"
  # Flags that must not appear: --publish --env --env-file --mount --allow-network --kit
  pi_sbx_sbx create \
    --clone \
    --name "$name" \
    --cpus "$PI_SBX_CPUS" \
    --memory "$PI_SBX_MEMORY" \
    --skills off \
    --static-mcp none \
    "$kit" \
    "$repo" || {
      pi_sbx_die "sbx create failed. pi was not started."
    }
  if ! pi_sbx_apply_policy "$name" "$PI_SBX_PORT"; then
    pi_sbx_sbx rm --force "$name" >/dev/null 2>&1 || true
    pi_sbx_die "policy apply failed. The sandbox was removed. pi was not started."
  fi
  if ! pi_sbx_assert_sandbox_policy "$name" "$PI_SBX_PORT"; then
    pi_sbx_sbx rm --force "$name" >/dev/null 2>&1 || true
    pi_sbx_die "effective policy is not LM-Studio-only. The sandbox was removed. pi was not started."
  fi
  pi_sbx_state_write "$name" "$repo"
  pi_sbx_info "sandbox $name is ready. pi has not been started."
}

pi_sbx_attach_checks() {
  local name=$1 mode repo inspect recorded
  mode=$(pi_sbx_state_value "$name" mode) || pi_sbx_die "no pi-sbx record for $name. Refusing to attach. If a sandbox of that name exists, it was not created by this tool."
  if [ "$mode" != "clone" ]; then
    pi_sbx_die "sandbox $name is recorded as mode=$mode. Refusing to attach. This tool only attaches to clone-mode sandboxes it created."
  fi
  repo=$(pi_sbx_state_value "$name" repo) || pi_sbx_die "state for $name has no repo"
  if [ "$repo" != "$PI_SBX_REPO" ]; then
    pi_sbx_die "sandbox $name was created for $repo, not $PI_SBX_REPO"
  fi
  recorded=$(pi_sbx_state_value "$name" port) || pi_sbx_die "sandbox $name has no recorded LM Studio port. Refusing to attach. Create a fresh sandbox with: pi-sbx run"
  if [ "$recorded" != "$PI_SBX_PORT" ]; then
    pi_sbx_die "sandbox $name was created for LM Studio port $recorded, and config is now $PI_SBX_PORT. Attaching would add rules for the new port without removing the old ones, and the sandbox still calls port $recorded. Create a fresh sandbox with: pi-sbx run"
  fi
  pi_sbx_sandbox_exists "$name" || pi_sbx_die "sandbox $name is not in sbx ls"
  inspect=$(pi_sbx_sbx inspect "$name" --json 2>&1) || pi_sbx_die "sbx inspect failed for $name; refusing to attach. Output: $inspect"
  pi_sbx_inspect_clone_ok "$inspect" || pi_sbx_die "sandbox $name is not clone mode. Refusing to attach. Output: $inspect"
}

pi_sbx_inspect_clone_ok() {
  printf '%s' "$1" | python3 -c 'import json,sys
raw = sys.stdin.read()
try:
    data = json.loads(raw)
except Exception:
    sys.exit(1)
def walk(node):
    hits = []
    if isinstance(node, dict):
        for k, v in node.items():
            lk = k.lower()
            if "clone" in lk and not isinstance(v, (dict, list)):
                hits.append(v is True or str(v).lower() in ("true", "clone"))
            if lk in ("mode", "workspacemode", "workspace_mode") and isinstance(v, str):
                hits.append(v.lower() == "clone")
            hits.extend(walk(v))
    elif isinstance(node, list):
        for item in node:
            hits.extend(walk(item))
    return hits
hits = walk(data)
sys.exit(0 if hits and all(hits) else 1)
'
}

pi_sbx_start_pi() {
  local name=$1
  pi_sbx_assert_sandbox_policy "$name" "$PI_SBX_PORT"
  if [ ! -t 0 ] || [ ! -t 1 ]; then
    pi_sbx_die "refusing to start pi without a terminal. There is no fallback to a host pi."
  fi
  pi_sbx_say "starting pi in $name"
  pi_sbx_sbx exec -it "$name" -- pi
}

pi_sbx_cmd_ls() {
  pi_sbx_require_setup
  pi_sbx_sbx ls
  if [ -d "$PI_SBX_HOME/sandboxes" ]; then
    pi_sbx_info "pi-sbx records:"
    find "$PI_SBX_HOME/sandboxes" -type f -print | sed 's/^/   /'
  fi
}

pi_sbx_cmd_stop() {
  local name=${1:-}
  [ -n "$name" ] || pi_sbx_die "usage: pi-sbx stop NAME"
  pi_sbx_require_setup
  pi_sbx_sbx stop "$name"
  pi_sbx_info "stopped $name. Commits stay in the sandbox until you remove it. Fetch fails until it is started again."
}

pi_sbx_sensitive_path() {
  case "$1" in
    *.sh|*.bash|*/.github/*|.github/*|*/Makefile|Makefile|*/makefile|makefile|*/GNUmakefile|GNUmakefile|*/justfile|justfile|*/package.json|package.json|*/package-lock.json|package-lock.json|*/pnpm-lock.yaml|pnpm-lock.yaml|*/yarn.lock|yarn.lock|*/.gitmodules|.gitmodules|*/.envrc|.envrc|*/Dockerfile|Dockerfile|*/docker-compose.yml|docker-compose.yml|*/docker-compose.yaml|docker-compose.yaml|*/pyproject.toml|pyproject.toml|*/setup.py|setup.py|*/Cargo.toml|Cargo.toml|*/build.rs|build.rs|*/AGENTS.md|AGENTS.md|*/CLAUDE.md|CLAUDE.md|*/.husky/*|.husky/*|*/.pre-commit-config.yaml|.pre-commit-config.yaml|*/.pi/*|.pi/*|*/.gitlab-ci.yml|.gitlab-ci.yml)
      return 0
      ;;
  esac
  return 1
}

pi_sbx_cmd_collect() {
  local name=${1:-} repo remote branch base
  [ -n "$name" ] || pi_sbx_die "usage: pi-sbx collect NAME"
  pi_sbx_require_setup
  pi_sbx_load_config
  repo=$(pi_sbx_state_value "$name" repo) || pi_sbx_die "no pi-sbx record for $name"
  remote="sandbox-$name"
  pi_sbx_need git
  git -C "$repo" remote get-url "$remote" >/dev/null 2>&1 || pi_sbx_die "host repo has no remote $remote. The sandbox may have been removed, or it was not created with --clone."
  pi_sbx_ensure_running "$name"
  pi_sbx_say "fetch $remote"
  git -C "$repo" fetch "$remote"
  pi_sbx_info "remote branches:"
  git -C "$repo" branch -r --list "$remote/*" | sed 's/^/   /'
  pi_sbx_say "uncollected branches (not contained in any local branch)"
  local any=0
  while IFS= read -r branch; do
    [ -n "$branch" ] || continue
    any=1
    pi_sbx_info "$remote/$branch"
    if base=$(git -C "$repo" merge-base HEAD "$remote/$branch" 2>/dev/null); then
      git -C "$repo" log --oneline "$base..$remote/$branch" | sed 's/^/   /'
      git -C "$repo" diff --stat "$base" "$remote/$branch" | sed 's/^/   /'
      pi_sbx_collect_flags "$repo" "$base" "$remote/$branch"
    else
      pi_sbx_warn "no merge-base with HEAD; showing the branch tip only"
      git -C "$repo" log --oneline -n 20 "$remote/$branch" | sed 's/^/   /'
    fi
    pi_sbx_info "to keep this tip without checking it out: git -C $repo branch preserve/$name/$branch $remote/$branch"
  done <<EOF
$(pi_sbx_uncollected_branches "$repo" "$remote")
EOF
  [ "$any" -eq 1 ] || pi_sbx_info "(every fetched tip is already on a local branch)"
  pi_sbx_collect_dirty "$name" "$repo"
  pi_sbx_info "collect only fetched and printed. It did not merge, check out, cherry-pick, or push."
}

pi_sbx_uncollected_branches() {
  local repo=$1 remote=$2 ref rev name
  git -C "$repo" for-each-ref --format='%(refname)' "refs/remotes/$remote" |
    while IFS= read -r ref; do
      name=${ref#"refs/remotes/$remote/"}
      [ "$name" = "HEAD" ] && continue
      rev=$(git -C "$repo" rev-parse "$ref")
      if ! git -C "$repo" branch --contains "$rev" 2>/dev/null | grep -q .; then
        printf '%s\n' "$name"
      fi
    done
}

pi_sbx_collect_flags() {
  local repo=$1 base=$2 tip=$3 path flagged=0
  while IFS= read -r path; do
    [ -n "$path" ] || continue
    if pi_sbx_sensitive_path "$path"; then
      flagged=1
      printf '   ! review before running on the host: %s\n' "$path"
    fi
  done <<EOF
$(git -C "$repo" diff --name-only "$base" "$tip")
EOF
  [ "$flagged" -eq 1 ] || pi_sbx_info "no executable-config paths in the diff"
}

pi_sbx_collect_dirty() {
  local name=$1 repo=$2 out
  out=$(pi_sbx_sbx exec "$name" -- git -C "$repo" status --porcelain 2>&1) || {
    pi_sbx_warn "could not read git status inside the sandbox. Uncommitted work cannot be collected by fetch, and this command could not prove the tree is clean."
    printf '%s\n' "$out" | sed 's/^/   /'
    return 0
  }
  if [ -n "$out" ]; then
    pi_sbx_warn "the sandbox has uncommitted or untracked files. git fetch cannot collect them:"
    printf '%s\n' "$out" | sed 's/^/   /'
  else
    pi_sbx_info "sandbox worktree is clean"
  fi
}

pi_sbx_ensure_running() {
  local name=$1
  # exec starts a stopped sandbox. The kit entrypoint is sleep, not pi.
  pi_sbx_sbx exec "$name" -- true
}

pi_sbx_cmd_rm() {
  local name="" mode="ask"
  while [ $# -gt 0 ]; do
    case "$1" in
      --preserve) mode=preserve; shift ;;
      --discard) mode=discard; shift ;;
      --) shift; break ;;
      -*) pi_sbx_die "unknown rm argument: $1" ;;
      *)
        [ -z "$name" ] || pi_sbx_die "usage: pi-sbx rm NAME [--preserve|--discard]"
        name=$1
        shift
        ;;
    esac
  done
  [ -n "$name" ] || pi_sbx_die "usage: pi-sbx rm NAME [--preserve|--discard]"
  pi_sbx_require_setup
  pi_sbx_load_config
  pi_sbx_need git
  local repo remote branch dirty=0 uncollected=0 fetch_ok=1 status_ok=1
  repo=$(pi_sbx_state_value "$name" repo) || pi_sbx_die "no pi-sbx record for $name. Refusing to remove a sandbox this tool did not create. Use sbx rm yourself if that is what you want."
  remote="sandbox-$name"
  if git -C "$repo" remote get-url "$remote" >/dev/null 2>&1; then
    if ! pi_sbx_ensure_running "$name"; then
      fetch_ok=0
      status_ok=0
      pi_sbx_warn "could not start $name, so its commits and worktree were not inspected"
    elif ! git -C "$repo" fetch "$remote"; then
      fetch_ok=0
      pi_sbx_warn "fetch of $remote failed, so newer commits may be invisible"
    fi
  elif pi_sbx_sandbox_exists "$name"; then
    fetch_ok=0
    pi_sbx_warn "sandbox $name has no $remote remote, so its commits cannot be fetched"
  fi
  if pi_sbx_sandbox_exists "$name"; then
    local status
    if ! status=$(pi_sbx_sbx exec "$name" -- git -C "$repo" status --porcelain 2>&1); then
      status_ok=0
      pi_sbx_warn "could not read git status inside $name"
      printf '%s\n' "$status" | sed 's/^/   /'
    elif [ -n "$status" ]; then
      dirty=1
      pi_sbx_warn "uncommitted or untracked work cannot be kept by fetch:"
      printf '%s\n' "$status" | sed 's/^/   /'
    fi
  fi
  if [ "$mode" != "discard" ]; then
    if [ "$fetch_ok" -eq 0 ]; then
      pi_sbx_die "refusing to remove $name because its commits could not be fetched. Re-run with --discard only if those commits should be dropped."
    fi
    if [ "$status_ok" -eq 0 ]; then
      pi_sbx_die "refusing to remove $name because its worktree could not be inspected. Re-run with --discard only if uncommitted work should be dropped."
    fi
  fi
  if git -C "$repo" remote get-url "$remote" >/dev/null 2>&1; then
    while IFS= read -r branch; do
      [ -n "$branch" ] || continue
      uncollected=1
      pi_sbx_info "uncollected: $remote/$branch"
      pi_sbx_info "keep it with: git -C $repo branch preserve/$name/$branch $remote/$branch"
    done <<EOF
$(pi_sbx_uncollected_branches "$repo" "$remote" 2>/dev/null || true)
EOF
  fi
  if [ "$dirty" -eq 1 ] && [ "$mode" != "discard" ]; then
    pi_sbx_die "refusing to remove $name while it has uncommitted work. Commit inside the sandbox and collect, or re-run with --discard."
  fi
  if [ "$uncollected" -eq 1 ] && [ "$mode" = "ask" ]; then
    pi_sbx_die "refusing to remove $name while fetched commits are not on a local branch. Re-run with --preserve to create preserve/$name/<branch>, or --discard to delete them."
  fi
  if [ "$uncollected" -eq 1 ] && [ "$mode" = "preserve" ]; then
    while IFS= read -r branch; do
      [ -n "$branch" ] || continue
      git -C "$repo" branch "preserve/$name/$branch" "$remote/$branch" || pi_sbx_die "could not create preserve/$name/$branch. The sandbox was not removed."
      pi_sbx_info "created branch preserve/$name/$branch"
    done <<EOF
$(pi_sbx_uncollected_branches "$repo" "$remote")
EOF
  fi
  if [ "$mode" = "discard" ]; then
    pi_sbx_warn "discarding sandbox $name, including anything not on a local branch."
  fi
  pi_sbx_sbx rm --force "$name"
  rm -f "$(pi_sbx_state_path "$name")"
  pi_sbx_info "removed $name"
}
