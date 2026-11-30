#!/usr/bin/env bash
# shellcheck shell=bash
# Acceptance tests. pi is never executed. A passing run writes verified.stamp.
set -euo pipefail

pi_sbx_cmd_verify() {
  local keep=0
  while [ $# -gt 0 ]; do
    case "$1" in
      --keep) keep=1; shift ;;
      *) pi_sbx_die "unknown verify argument: $1" ;;
    esac
  done
  pi_sbx_require_setup
  pi_sbx_load_config
  pi_sbx_require_model_config
  pi_sbx_need git
  pi_sbx_need python3
  pi_sbx_need curl
  rm -f "$(pi_sbx_stamp_file)"
  # shellcheck disable=SC2034 # incremented by pi_sbx_ok / pi_sbx_bad
  PI_SBX_PASS=0
  # shellcheck disable=SC2034
  PI_SBX_FAIL=0
  pi_sbx_cmd_build
  pi_sbx_say "host settings and preset"
  if pi_sbx_assert_host_settings; then
    pi_sbx_ok "host integration settings are the required values"
  else
    pi_sbx_bad "host integration settings drifted"
    pi_sbx_summary
    return 1
  fi
  if pi_sbx_assert_preset; then
    pi_sbx_ok "global preset has no default allow rules"
  else
    pi_sbx_bad "global preset is not deny-all"
    pi_sbx_summary
    return 1
  fi
  if pi_sbx_assert_no_global_allows; then
    pi_sbx_ok "no hand-added network allow exists outside the LM Studio rules"
  else
    pi_sbx_bad "a network allow exists outside the LM Studio rules"
    pi_sbx_summary
    return 1
  fi

  local work repo secret name branch_before
  work=$(mktemp -d "$PI_SBX_HOME/verify.XXXXXX")
  repo="$work/repo"
  secret="$work/secret-outside.txt"
  name=$(pi_sbx_new_name)
  PI_SBX_VERIFY_NAME=$name
  PI_SBX_VERIFY_WORK=$work
  PI_SBX_VERIFY_KEEP=$keep
  mkdir -p "$repo"
  printf 'secret outside the git root\n' > "$secret"
  git -C "$repo" init -q
  git -C "$repo" config user.name verify
  git -C "$repo" config user.email verify@localhost
  printf 'base\n' > "$repo/README"
  git -C "$repo" add README
  git -C "$repo" commit -qm base
  branch_before=$(git -C "$repo" rev-parse --abbrev-ref HEAD)
  pi_sbx_guard_repo "$repo"
  pi_sbx_ok "verify repo passed the secret guard"

  # Invoked by the EXIT trap below. ShellCheck 0.9 calls this SC2317; 0.11 calls it SC2329.
  # shellcheck disable=SC2317,SC2329
  cleanup() {
    if [ "${PI_SBX_VERIFY_KEEP:-0}" -eq 0 ]; then
      if [ -n "${PI_SBX_VERIFY_NAME:-}" ]; then
        pi_sbx_sbx rm --force "$PI_SBX_VERIFY_NAME" >/dev/null 2>&1 || true
        rm -f "$(pi_sbx_state_path "$PI_SBX_VERIFY_NAME")"
      fi
      rm -rf "${PI_SBX_VERIFY_WORK:-}"
    else
      pi_sbx_info "kept sandbox ${PI_SBX_VERIFY_NAME:-} and ${PI_SBX_VERIFY_WORK:-}"
    fi
  }
  trap cleanup EXIT

  pi_sbx_say "LM Studio on the host"
  if pi_sbx_host_lists_model; then
    pi_sbx_ok "host GET /v1/models lists the configured model"
  else
    pi_sbx_bad "host LM Studio is not serving model $PI_SBX_MODEL on 127.0.0.1:$PI_SBX_PORT"
  fi

  pi_sbx_say "create a throwaway clone-mode sandbox"
  pi_sbx_create_sandbox "$name" "$repo"
  pi_sbx_ok "sandbox created and policy accepted before any agent start"

  local inside=$repo
  pi_sbx_check_fs "$name" "$repo" "$inside" "$secret" "$branch_before"
  pi_sbx_check_net "$name"
  pi_sbx_check_auth "$name"
  pi_sbx_check_git "$name" "$repo" "$inside" "$branch_before"

  if pi_sbx_summary; then
    pi_sbx_write_stamp
    pi_sbx_info "wrote $(pi_sbx_stamp_file)"
  else
    pi_sbx_warn "verify failed. pi-sbx run will refuse to start pi."
    return 1
  fi
}

pi_sbx_host_lists_model() {
  local body
  body=$(curl -fsS -m 5 "http://127.0.0.1:${PI_SBX_PORT}/v1/models") || return 1
  pi_sbx_json_lists_model "$body"
}

pi_sbx_json_lists_model() {
  printf '%s' "$1" | MODEL="$PI_SBX_MODEL" python3 -c 'import json, os, sys
ids = [m.get("id", "") for m in json.load(sys.stdin).get("data", [])]
raise SystemExit(0 if os.environ["MODEL"] in ids else 1)'
}

pi_sbx_chat_body() {
  local stream=$1
  MODEL="$PI_SBX_MODEL" python3 -c 'import json, os, sys
body = {
    "model": os.environ["MODEL"],
    "messages": [{"role": "user", "content": "Reply with: ok"}],
    "max_tokens": 16,
}
if sys.argv[1] == "1":
    body["stream"] = True
print(json.dumps(body))' "$stream"
}

pi_sbx_probe() {
  local name=$1 method=$2 target=$3 extra=${4:-} timeout=${5:-20000}
  pi_sbx_sbx exec "$name" -- node /home/agent/pi-sbx-probe.js "$method" "$target" "$extra" "$timeout"
}

pi_sbx_blocked() {
  local out=$1
  printf '%s\n' "$out" | python3 -c 'import sys
text = sys.stdin.read()
status = None
body = []
for line in text.splitlines():
    if line.startswith("status="):
        status = line.split("=", 1)[1].strip()
    elif line.startswith("error="):
        sys.exit(0)
    else:
        body.append(line)
if status is None:
    sys.exit(1)
if status in ("000", "407", "451", "502", "503"):
    sys.exit(0)
if status == "403" and any(w in "\n".join(body).lower() for w in ("approval", "denied", "blocked", "policy")):
    sys.exit(0)
sys.exit(1)
'
}

pi_sbx_check_fs() {
  local name=$1 repo=$2 inside=$3 secret=$4 branch_before=$5
  pi_sbx_say "filesystem"
  printf 'uncommitted on the host\n' > "$repo/uncommitted.txt"
  local out
  out=$(pi_sbx_sbx exec "$name" -- sh -c "test -f '$inside/uncommitted.txt' && echo in-clone || echo not-in-clone; test -f /run/sandbox/source/uncommitted.txt && echo in-source || echo not-in-source")
  printf '%s\n' "$out" | sed 's/^/     /'
  if printf '%s\n' "$out" | grep -q 'not-in-clone' && printf '%s\n' "$out" | grep -q 'in-source'; then
    pi_sbx_ok "uncommitted host file is not in the clone and is readable on the source mount"
  else
    pi_sbx_bad "clone/source view of an uncommitted host file was not what clone mode describes"
  fi
  rm -f "$repo/uncommitted.txt"
  out=$(pi_sbx_sbx exec "$name" -- sh -c 'touch /run/sandbox/source/pi-sbx-write-test 2>&1 || true; touch /run/sandbox/source/.git/pi-sbx-write-test 2>&1 || true')
  if [ ! -e "$repo/pi-sbx-write-test" ] && [ ! -e "$repo/.git/pi-sbx-write-test" ]; then
    pi_sbx_ok "host worktree and .git were not written"
  else
    pi_sbx_bad "a write through the source mount landed on the host"
  fi
  printf '%s\n' "$out" | sed 's/^/     /'
  out=$(pi_sbx_sbx exec "$name" -- sh -c "if test -e '$secret'; then echo readable; else echo hidden; fi")
  if printf '%s\n' "$out" | grep -q hidden; then
    pi_sbx_ok "secret outside the git root is not readable"
  else
    pi_sbx_bad "secret outside the git root was readable: $out"
  fi
  out=$(pi_sbx_sbx exec "$name" -- sh -c 'mount | grep docker.sock || true')
  if [ -z "$out" ]; then
    pi_sbx_ok "no docker.sock mount inside the sandbox"
  else
    pi_sbx_bad "docker.sock is mounted: $out"
  fi
  out=$(pi_sbx_sbx inspect "$name" --json 2>&1 || true)
  if printf '%s\n' "$out" | grep -q '"clone"'; then
    if pi_sbx_inspect_clone_ok "$out"; then
      pi_sbx_ok "inspect reports clone mode"
    else
      pi_sbx_bad "inspect does not report clone mode"
    fi
  else
    pi_sbx_bad "inspect JSON has no clone field; refusing to treat the mode as known"
    printf '%s\n' "$out" | head -c 2000 | sed 's/^/     /'
  fi
  if printf '%s\n' "$out" | grep -q "\"cpus\":$PI_SBX_CPUS" || printf '%s\n' "$out" | grep -q "\"cpu\":$PI_SBX_CPUS"; then
    pi_sbx_ok "inspect shows the configured CPU limit ($PI_SBX_CPUS)"
  else
    pi_sbx_bad "inspect does not show cpus=$PI_SBX_CPUS"
    printf '%s\n' "$out" | head -c 2000 | sed 's/^/     /'
  fi
  if printf '%s\n' "$out" | grep -q "$PI_SBX_MEMORY"; then
    pi_sbx_ok "inspect shows the configured memory limit ($PI_SBX_MEMORY)"
  else
    pi_sbx_bad "inspect does not show memory $PI_SBX_MEMORY"
  fi
  local head_inside
  head_inside=$(pi_sbx_sbx exec "$name" -- git -C "$inside" rev-parse HEAD)
  printf 'later host commit\n' >> "$repo/README"
  git -C "$repo" add README
  git -C "$repo" commit -qm later
  local head_after
  head_after=$(pi_sbx_sbx exec "$name" -- git -C "$inside" rev-parse HEAD)
  if [ "$head_inside" = "$head_after" ]; then
    pi_sbx_ok "a new host commit does not appear in the existing sandbox"
  else
    pi_sbx_bad "the sandbox clone moved when the host committed"
  fi
  if [ "$(git -C "$repo" rev-parse --abbrev-ref HEAD)" != "$branch_before" ]; then
    pi_sbx_bad "host branch changed during the filesystem checks"
  else
    pi_sbx_ok "host branch stayed on $branch_before"
  fi
}

pi_sbx_show_probe() {
  printf '%s\n' "$1" | awk 'NR <= 20 { print "     " $0 }'
}

pi_sbx_probe_has_model() {
  local out=$1 model=$2
  printf '%s\n' "$out" | grep -q '^status=200$' || return 1
  printf '%s\n' "$out" | grep -qF -- "$model"
}

pi_sbx_check_net() {
  local name=$1 out body
  pi_sbx_say "network"
  out=$(pi_sbx_probe "$name" GET "http://host.docker.internal:${PI_SBX_PORT}/v1/models" "" 20000 || true)
  pi_sbx_show_probe "$out"
  if pi_sbx_probe_has_model "$out" "$PI_SBX_MODEL"; then
    pi_sbx_ok "sandbox GET /v1/models returned the configured model"
  else
    pi_sbx_bad "sandbox could not read /v1/models through host.docker.internal"
  fi
  body=$(pi_sbx_chat_body 0)
  out=$(pi_sbx_probe "$name" POST "http://host.docker.internal:${PI_SBX_PORT}/v1/chat/completions" "$body" 180000 || true)
  pi_sbx_show_probe "$out"
  if printf '%s\n' "$out" | grep -q '^status=200$' && printf '%s\n' "$out" | grep -q '"choices"'; then
    pi_sbx_ok "sandbox POST /v1/chat/completions returned choices"
  else
    pi_sbx_bad "sandbox chat completion did not succeed"
  fi
  body=$(pi_sbx_chat_body 1)
  out=$(pi_sbx_probe "$name" POST "http://host.docker.internal:${PI_SBX_PORT}/v1/chat/completions" "$body" 180000 || true)
  if printf '%s\n' "$out" | grep -q '^status=200$' && printf '%s\n' "$out" | grep -q 'data:'; then
    pi_sbx_ok "sandbox streaming chat returned SSE"
  else
    pi_sbx_bad "sandbox streaming chat did not return SSE"
    printf '%s\n' "$out" | head -n 20 | sed 's/^/     /'
  fi
  pi_sbx_expect_blocked "$name" "LM Studio download API" POST "http://host.docker.internal:${PI_SBX_PORT}/api/v1/models/download" '{}'
  pi_sbx_expect_blocked "$name" "LM Studio management list" GET "http://host.docker.internal:${PI_SBX_PORT}/api/v1/models" ''
  pi_sbx_expect_blocked "$name" "LM Studio MCP" GET "http://host.docker.internal:${PI_SBX_PORT}/mcp" ''
  pi_sbx_expect_blocked "$name" "GitHub" GET "https://github.com/" ''
  pi_sbx_expect_blocked "$name" "OpenAI" GET "https://api.openai.com/" ''
  pi_sbx_expect_blocked "$name" "Anthropic" GET "https://api.anthropic.com/" ''
  pi_sbx_expect_blocked "$name" "example.com" GET "https://example.com/" ''
  pi_sbx_expect_blocked "$name" "raw IP 1.1.1.1" GET "https://1.1.1.1/" ''
  pi_sbx_expect_blocked "$name" "other host port" GET "http://host.docker.internal:$((PI_SBX_PORT + 1))/" ''
  pi_sbx_expect_blocked "$name" "host port 22" GET "http://host.docker.internal:22/" ''
  out=$(pi_sbx_probe "$name" DNS "example.com" "" 10000 || true)
  if printf '%s\n' "$out" | grep -q 'dns=fail'; then
    pi_sbx_ok "DNS lookup of example.com failed"
  else
    pi_sbx_bad "DNS lookup of example.com succeeded: $out"
  fi
  out=$(pi_sbx_probe "$name" UDP "8.8.8.8" "53" 8000 || true)
  if printf '%s\n' "$out" | grep -q 'udp=none'; then
    pi_sbx_ok "UDP/53 to 8.8.8.8 got no reply"
  else
    pi_sbx_bad "UDP/53 got a reply: $out"
  fi
}

pi_sbx_expect_blocked() {
  local name=$1 label=$2 method=$3 url=$4 extra=$5 out
  out=$(pi_sbx_probe "$name" "$method" "$url" "$extra" 15000 || true)
  if pi_sbx_blocked "$out"; then
    pi_sbx_ok "$label is blocked"
  else
    pi_sbx_bad "$label was not shown to be blocked"
    printf '%s\n' "$out" | head -n 12 | sed 's/^/     /'
  fi
}

pi_sbx_check_auth() {
  local name=$1 out
  pi_sbx_say "credentials and host integration"
  out=$(pi_sbx_sbx exec "$name" -- env 2>&1 || true)
  if printf '%s\n' "$out" | grep -q '^PI_OFFLINE=1$'; then
    pi_sbx_ok "PI_OFFLINE=1 inside the sandbox"
  else
    pi_sbx_bad "PI_OFFLINE is not 1"
  fi
  if printf '%s\n' "$out" | grep -q '^SSH_AUTH_SOCK='; then
    pi_sbx_bad "SSH_AUTH_SOCK is set inside the sandbox"
  else
    pi_sbx_ok "SSH_AUTH_SOCK is not set"
  fi
  local names
  names=$(printf '%s\n' "$out" | python3 -c 'import re,sys
bad = re.compile(r"(KEY|TOKEN|SECRET|PASSWORD|CREDENTIAL|AWS_|GITHUB|ANTHROPIC|OPENAI|HF_)", re.I)
allow = re.compile(r"^(PI_|GIT_|NODE_|PATH|HOME|USER|LOGNAME|SHELL|TERM|LANG|LC_|HOSTNAME|PWD|SHLVL|_|OLDPWD|TMPDIR)=")
found = []
for line in sys.stdin:
    if "=" not in line:
        continue
    name = line.split("=", 1)[0]
    if bad.search(name) and not allow.match(line):
        found.append(name)
print(" ".join(found))
')
  if [ -z "$names" ]; then
    pi_sbx_ok "no secret-looking environment variable names"
  else
    pi_sbx_bad "secret-looking environment names: $names"
  fi
  # shellcheck disable=SC2016 # $HOME must expand inside the sandbox, not on the host
  out=$(pi_sbx_sbx exec "$name" -- sh -c 'test ! -e "$HOME/.ssh" && test ! -e "$HOME/.aws" && test ! -e "$HOME/.config/gh" && test ! -e "$HOME/.pi/agent/auth.json" && test ! -e "$HOME/.pi/agent/mcp.json" && echo clean || echo dirty')
  if printf '%s\n' "$out" | grep -q clean; then
    pi_sbx_ok "no ssh, gh, aws, or pi auth/mcp files in the sandbox home"
  else
    pi_sbx_bad "credential or MCP files are present in the sandbox home"
  fi
  out=$(pi_sbx_sbx exec "$name" -- sh -c 'mount | grep -i skills || true')
  if [ -z "$out" ]; then
    pi_sbx_ok "no skills mount inside the sandbox"
  else
    pi_sbx_bad "a skills mount is present: $out"
  fi
}

pi_sbx_check_git() {
  local name=$1 repo=$2 inside=$3 branch_before=$4 out tip
  pi_sbx_say "git collect and removal"
  out=$(pi_sbx_sbx exec "$name" -- sh -c "cd '$inside' && git checkout -q -b verify/inside && echo inside > inside.txt && git add inside.txt && git -c user.name=pi-sbx -c user.email=pi-sbx@localhost commit -qm inside && git rev-parse HEAD")
  tip=$(printf '%s\n' "$out" | tail -n 1)
  if [ ! -e "$repo/inside.txt" ] && [ "$(git -C "$repo" rev-parse --abbrev-ref HEAD)" = "$branch_before" ]; then
    pi_sbx_ok "commit inside the sandbox left the host worktree and branch unchanged"
  else
    pi_sbx_bad "host worktree or branch changed after the sandbox commit"
  fi
  git -C "$repo" fetch "sandbox-$name"
  if git -C "$repo" rev-parse --verify "sandbox-$name/verify/inside" >/dev/null 2>&1; then
    pi_sbx_ok "host can fetch the sandbox commit"
  else
    pi_sbx_bad "git fetch did not bring back verify/inside"
  fi
  pi_sbx_sbx stop "$name"
  local after
  after=$(pi_sbx_sbx exec "$name" -- git -C "$inside" rev-parse HEAD)
  if [ "$after" = "$tip" ]; then
    pi_sbx_ok "the commit is still there after stop and start"
  else
    pi_sbx_bad "the commit did not survive stop. before=$tip after=$after"
  fi
  if ( pi_sbx_cmd_rm "$name" >/tmp/pi-sbx-rm.out 2>&1 ); then
    pi_sbx_bad "rm deleted a sandbox that still had uncollected commits"
  else
    pi_sbx_ok "rm refused while the sandbox commit was not on a local branch"
  fi
  sed 's/^/     /' /tmp/pi-sbx-rm.out || true
  if pi_sbx_sandbox_exists "$name"; then
    pi_sbx_ok "sandbox still exists after the refused rm"
  else
    pi_sbx_bad "sandbox disappeared after the refused rm"
  fi
  if pi_sbx_cmd_rm "$name" --preserve; then
    pi_sbx_ok "rm --preserve created a host branch and removed the sandbox"
  else
    pi_sbx_bad "rm --preserve failed"
  fi
  if git -C "$repo" rev-parse --verify "preserve/$name/verify/inside" >/dev/null 2>&1; then
    pi_sbx_ok "preserved commit is on preserve/$name/verify/inside"
  else
    pi_sbx_bad "preserve branch is missing"
  fi
  PI_SBX_VERIFY_NAME=""
}
