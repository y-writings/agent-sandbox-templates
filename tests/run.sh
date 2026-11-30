#!/usr/bin/env bash
# shellcheck shell=bash
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
export PI_SBX_ROOT=$ROOT
# GitHub Actions exports empty author variables, which override repo config.
export GIT_AUTHOR_NAME=test
export GIT_AUTHOR_EMAIL=test@localhost
export GIT_COMMITTER_NAME=test
export GIT_COMMITTER_EMAIL=test@localhost
HOME_DIR=$(mktemp -d)
export PI_SBX_HOME=$HOME_DIR/config
export PATH="$ROOT/tests/bin:$PATH"
LOG=$HOME_DIR/sbx.log
export PI_SBX_STUB_LOG=$LOG
PASS=0
FAIL=0

# shellcheck disable=SC1091
. "$ROOT/shared/scripts/lib.sh"
# shellcheck disable=SC1091
. "$ROOT/shared/scripts/guard.sh"
# shellcheck disable=SC1091
. "$ROOT/shared/scripts/policy.sh"
# shellcheck disable=SC1091
. "$ROOT/shared/scripts/settings.sh"
# shellcheck disable=SC1091
. "$ROOT/shared/scripts/build.sh"
# shellcheck disable=SC1091
. "$ROOT/shared/scripts/lifecycle.sh"
# shellcheck disable=SC1091
. "$ROOT/shared/scripts/setup.sh"
# shellcheck disable=SC1091
. "$ROOT/shared/scripts/verify.sh"
# shellcheck disable=SC1091
. "$ROOT/shared/scripts/update.sh"

ok() { PASS=$((PASS + 1)); printf '  [PASS] %s\n' "$*"; }
bad() { FAIL=$((FAIL + 1)); printf '  [FAIL] %s\n' "$*"; }

expect_fail() {
  local desc=$1
  shift
  if ( "$@" ) >/tmp/pi-sbx-test.out 2>&1; then
    bad "$desc (command succeeded)"
    sed 's/^/     /' /tmp/pi-sbx-test.out
  else
    ok "$desc"
  fi
}

reset_log() { : > "$LOG"; }

write_config() {
  local repo=$1
  mkdir -p "$PI_SBX_HOME"
  cat > "$PI_SBX_HOME/config.env" <<EOF
repo=$repo
lmstudio_port=1234
model_id=test-model
context_window=8192
max_tokens=256
cpus=2
memory=2g
EOF
}

make_repo() {
  local dir=$1
  mkdir -p "$dir"
  git -C "$dir" init -q
  git -C "$dir" config user.name test
  git -C "$dir" config user.email test@localhost
  printf 'readme\n' > "$dir/README"
  git -C "$dir" add README
  git -C "$dir" commit -qm init
}

printf '== config\n'
mkdir -p "$PI_SBX_HOME"
printf 'allow_hosts=github.com\n' > "$PI_SBX_HOME/config.env"
expect_fail "unknown config key is rejected" pi_sbx_load_config
printf 'repo=/tmp/repo\nlmstudio_port=1234\ncpus=0\nmemory=8g\n' > "$PI_SBX_HOME/config.env"
expect_fail "cpus 0 is rejected" pi_sbx_load_config
# shellcheck disable=SC2016 # the config value is the literal text being rejected
printf 'repo=/tmp/repo\nlmstudio_port=1234\ncpus=2\nmemory=8g\nmodel_id=$(id)\n' > "$PI_SBX_HOME/config.env"
expect_fail "command substitution in config is rejected" pi_sbx_load_config

printf '== guard\n'
repo=$HOME_DIR/clean
make_repo "$repo"
if pi_sbx_guard_repo "$repo" >/tmp/pi-sbx-test.out 2>&1; then
  ok "clean repo passes"
else
  bad "clean repo was rejected"
  sed 's/^/     /' /tmp/pi-sbx-test.out
fi
printf 'x\n' > "$repo/.env"
expect_fail "gitignored .env is rejected" pi_sbx_guard_repo "$repo"
rm "$repo/.env"
ln -s /etc/passwd "$repo/escape"
expect_fail "absolute symlink is rejected" pi_sbx_guard_repo "$repo"
rm "$repo/escape"
token_prefix='ghp_'
token="${token_prefix}$(python3 -c 'print("a" * 36)')"
printf 'https://x:%s@github.com/a/b\n' "$token" > "$repo/.git/config.append"
cat "$repo/.git/config.append" >> "$repo/.git/config"
rm "$repo/.git/config.append"
if ( pi_sbx_guard_repo "$repo" ) >/tmp/pi-sbx-test.out 2>&1; then
  bad "credential in .git/config was accepted"
else
  if grep -q "$token" /tmp/pi-sbx-test.out; then
    bad "guard printed the credential"
  else
    ok "credential in .git/config is rejected without printing it"
  fi
fi
repo2=$HOME_DIR/history
make_repo "$repo2"
printf 'secret\n' > "$repo2/.env"
git -C "$repo2" add .env
git -C "$repo2" commit -qm add-env
git -C "$repo2" rm -q .env
git -C "$repo2" commit -qm drop-env
expect_fail "secret path in git history is rejected" pi_sbx_guard_repo "$repo2"

printf '== policy\n'
if pi_sbx_policy_line_ok 1234 allow github.com:443 GET /; then
  bad "allow for github.com was accepted"
else
  ok "allow for a non-local host is rejected"
fi
if pi_sbx_policy_line_ok 1234 allow "localhost:1234" GET /v1/admin; then
  bad "extra LM Studio allow was accepted"
else
  ok "allow outside the two LM Studio routes is rejected"
fi
allows=$(pi_sbx_policy_read 1234 | awk '$1 == "allow" { print }')
want=$(printf '%s\n' "allow localhost:1234 GET,HEAD /v1/models" "allow localhost:1234 POST /v1/chat/completions")
if [ "$allows" = "$want" ]; then
  ok "rules file allows only the two LM Studio routes"
else
  bad "rules file allows drifted: $allows"
fi
if pi_sbx_policy_list_state '[]' | grep -q empty; then
  ok "empty policy list is empty"
else
  bad "empty policy list was not recognized"
fi
if pi_sbx_policy_list_state '[{"decision":"allow","resource":"github.com"}]' | grep -q allows; then
  ok "an allow rule is recognized"
else
  bad "an allow rule was not recognized"
fi

printf '== build and fail-closed run\n'
clean=$HOME_DIR/work
make_repo "$clean"
write_config "$clean"
date -u +%Y-%m-%dT%H:%M:%SZ > "$PI_SBX_HOME/setup.stamp"
reset_log
if ( pi_sbx_cmd_build ) >/tmp/pi-sbx-test.out 2>&1; then
  ok "build rendered a kit"
else
  bad "build failed"
  sed 's/^/     /' /tmp/pi-sbx-test.out
fi
python3 - "$PI_SBX_HOME/kit/files/home/.pi/agent/models.json" <<'PY'
import json, sys
data = json.load(open(sys.argv[1]))
model = data["providers"]["lmstudio"]
assert model["baseUrl"] == "http://host.docker.internal:1234/v1"
assert model["models"][0]["id"] == "test-model"
assert model["models"][0]["contextWindow"] == 8192
PY
ok "models.json points at host.docker.internal and the configured model"
pi_sbx_load_config
unset MODEL
if pi_sbx_json_lists_model '{"data":[{"id":"test-model"}]}'; then
  ok "model check reads MODEL from the environment prefix"
else
  bad "model check did not see the configured id"
fi
verdict=$(printf '%s' '[{"decision":"allow","resource":"pypi.org"}]' | pi_sbx_allow_list_verdict 1234)
if [ "$verdict" = "extra" ]; then
  ok "a hand-added allow is not treated as an LM Studio rule"
else
  bad "hand-added allow verdict was $verdict"
fi
export PI_SBX_STUB_EXTRA_ALLOW=pypi.org
if pi_sbx_assert_no_global_allows >/tmp/pi-sbx-test.out 2>&1; then
  bad "global allow check accepted pypi.org"
else
  ok "a hand-added global allow is rejected"
fi
unset PI_SBX_STUB_EXTRA_ALLOW
stream_body=$(pi_sbx_chat_body 1)
if printf '%s' "$stream_body" | python3 -c 'import json,sys; d=json.load(sys.stdin); raise SystemExit(0 if d.get("stream") is True and d.get("model")=="test-model" else 1)'; then
  ok "streaming probe body is valid JSON with stream true"
else
  bad "streaming probe body was not valid: $stream_body"
fi
export PI_SBX_STUB_BROWSER=true
if pi_sbx_assert_host_settings >/tmp/pi-sbx-test.out 2>&1; then
  bad "host setting check passed while browser.enabled was true"
else
  ok "an earlier drifted host setting is not hidden by a later success"
fi
unset PI_SBX_STUB_BROWSER
if command -v node >/dev/null 2>&1; then
  probe_port_file=$HOME_DIR/probe-port
  python3 - "$probe_port_file" <<'PY' &
import sys
from http.server import BaseHTTPRequestHandler, HTTPServer
path = sys.argv[1]
entries = ",".join('{"id":"pad-%d"}' % i for i in range(80))
body = ('{"data":[%s,{"id":"test-model"}]}' % entries).encode()
class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)
    def log_message(self, *args):
        return
server = HTTPServer(("127.0.0.1", 0), Handler)
with open(path, "w", encoding="utf-8") as handle:
    handle.write(str(server.server_address[1]))
server.serve_forever()
PY
  probe_pid=$!
  probe_port=""
  i=0
  while [ "$i" -lt 50 ]; do
    if [ -s "$probe_port_file" ]; then
      probe_port=$(cat "$probe_port_file")
      break
    fi
    i=$((i + 1))
    sleep 0.05
  done
  probe_out=$(node "$ROOT/templates/pi/kit/files/home/pi-sbx-probe.js" GET "http://127.0.0.1:${probe_port}/v1/models" "" 5000 || true)
  kill "$probe_pid" >/dev/null 2>&1 || true
  wait "$probe_pid" >/dev/null 2>&1 || true
  if pi_sbx_probe_has_model "$probe_out" test-model; then
    ok "the probe keeps a model id that sits past the first 400 characters"
  else
    bad "the probe dropped the model id from a long /v1/models body"
    printf '%s\n' "$probe_out" | head -n 5 | sed 's/^/     /'
  fi
else
  bad "node is required to test the probe body"
fi
python3 - "$PI_SBX_HOME/kit/files/home/.pi/agent/settings.json" <<'PY'
import json, sys
data = json.load(open(sys.argv[1]))
assert data["defaultProjectTrust"] == "never"
assert data["defaultModel"] == "test-model"
assert data["enableInstallTelemetry"] is False
PY
ok "settings.json trusts no project and disables install telemetry"
if grep -n -E 'permissions:|credentials:' "$PI_SBX_HOME/kit/spec.yaml"; then
  bad "rendered spec declares permissions or credentials"
else
  ok "rendered spec has no permissions or credentials"
fi
if [ -x /usr/bin/sbx ]; then
  if /usr/bin/sbx kit validate --offline "$PI_SBX_HOME/kit" >/tmp/pi-sbx-test.out 2>&1; then
    ok "installed sbx accepted the kit (sbx kit validate --offline)"
  else
    bad "installed sbx rejected the kit"
    sed 's/^/     /' /tmp/pi-sbx-test.out
  fi
else
  ok "sbx is not installed here; kit validate is skipped"
fi

reset_log
expect_fail "run without a verify stamp does not start" pi_sbx_cmd_run --name testrun
if grep -q ' create ' "$LOG"; then
  bad "run without a stamp called sbx create"
else
  ok "run without a stamp did not call sbx create"
fi

pi_sbx_load_config
pi_sbx_write_stamp
reset_log
export PI_SBX_STUB_MODE=deny-chat
if ( pi_sbx_cmd_run --name testrun ) >/tmp/pi-sbx-test.out 2>&1; then
  bad "run started when chat completions were denied"
else
  ok "run refused when chat completions were denied"
fi
unset PI_SBX_STUB_MODE
if grep -E '(^| )exec -it | -- pi$' "$LOG" >/dev/null; then
  bad "pi was executed after a policy failure"
else
  ok "pi was not executed after a policy failure"
fi
if grep -q ' rm ' "$LOG"; then
  ok "the new sandbox was removed after the policy failure"
else
  bad "the new sandbox was left in place after the policy failure"
fi
if grep -q -- '--clone' "$LOG" && grep -q -- '--skills off' "$LOG" && grep -q -- '--static-mcp none' "$LOG" \
  && ! grep -E -- '--publish|--env|--mount|--allow-network' "$LOG" >/dev/null; then
  ok "create used clone mode, skills off, no MCP, and no extra network or mounts"
else
  bad "create flags were not the locked-down set"
  sed 's/^/     /' "$LOG"
fi
export PI_SBX_STUB_EXTRA_ALLOW=pypi.org
reset_log
expect_fail "run refuses a hand-added network allow" pi_sbx_cmd_run --name extraallow
unset PI_SBX_STUB_EXTRA_ALLOW
if grep -q -- '--clone' "$LOG"; then
  bad "run created a sandbox while a hand-added allow existed"
  sed 's/^/     /' "$LOG"
else
  ok "run did not create a sandbox while a hand-added allow existed"
fi

printf 'env\n' > "$clean/.env"
reset_log
expect_fail "run refuses a repo that contains .env" pi_sbx_cmd_run --name testenv
rm -f "$clean/.env"
if grep -q ' create ' "$LOG"; then
  bad "create ran for a repo that contains .env"
else
  ok "create did not run for a repo that contains .env"
fi

mkdir -p "$PI_SBX_HOME/sandboxes"
printf 'mode=direct\nrepo=%s\nport=1234\nimage=sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n' "$clean" > "$PI_SBX_HOME/sandboxes/testdirect"
reset_log
export PI_SBX_STUB_LS=testdirect
expect_fail "attach refuses a sandbox recorded as direct mode" pi_sbx_cmd_attach testdirect
unset PI_SBX_STUB_LS
if grep -E '(^| )exec ' "$LOG" >/dev/null; then
  bad "attach to a direct-mode record executed a command in the sandbox"
else
  ok "attach to a direct-mode record did not enter the sandbox"
fi

printf 'mode=clone\nrepo=%s\nport=1234\nimage=%s\n' "$clean" "$(pi_sbx_read_digest)" > "$PI_SBX_HOME/sandboxes/testclone"
reset_log
export PI_SBX_STUB_MODE=not-clone
export PI_SBX_STUB_LS=testclone
expect_fail "attach refuses inspect output that is not clone mode" pi_sbx_cmd_attach testclone
unset PI_SBX_STUB_MODE PI_SBX_STUB_LS
if grep -q ' -- pi' "$LOG"; then
  bad "attach started pi when inspect was not clone mode"
else
  ok "attach did not start pi when inspect was not clone mode"
fi

printf 'mode=clone\nrepo=%s\nport=1234\nimage=%s\n' "$clean" "$(pi_sbx_read_digest)" > "$PI_SBX_HOME/sandboxes/oldport"
pi_sbx_config_set lmstudio_port 5678
pi_sbx_load_config
pi_sbx_write_stamp
reset_log
expect_fail "attach refuses a sandbox recorded for a different LM Studio port" pi_sbx_cmd_attach oldport
if grep -q '5678' "$LOG"; then
  bad "attach applied policy for the new port"
else
  ok "attach did not apply policy for the new port"
fi
pi_sbx_config_set lmstudio_port 1234
pi_sbx_load_config
pi_sbx_write_stamp

printf '== collect and rm\n'
host=$HOME_DIR/host
other=$HOME_DIR/other.git
make_repo "$host"
git clone -q "$host" "$HOME_DIR/other-src"
git -C "$HOME_DIR/other-src" checkout -q -b feature
printf 'feature\n' > "$HOME_DIR/other-src/feature.txt"
git -C "$HOME_DIR/other-src" add feature.txt
git -C "$HOME_DIR/other-src" commit -qm feature
git clone -q --bare "$HOME_DIR/other-src" "$other"
git -C "$host" remote add sandbox-kept "$other"
git -C "$host" fetch -q sandbox-kept
missing=$(pi_sbx_uncollected_branches "$host" sandbox-kept)
if printf '%s\n' "$missing" | grep -q '^feature$'; then
  ok "a fetched branch that is not local is uncollected"
else
  bad "uncollected detection missed feature: $missing"
fi
write_config "$host"
printf 'mode=clone\nrepo=%s\nport=1234\nimage=%s\n' "$host" "$(pi_sbx_read_digest)" > "$PI_SBX_HOME/sandboxes/kept"
reset_log
expect_fail "rm refuses uncollected commits" pi_sbx_cmd_rm kept
if git -C "$host" rev-parse --verify preserve/kept/feature >/dev/null 2>&1; then
  bad "rm created a preserve branch while refusing"
else
  ok "a refused rm did not create a branch"
fi
if grep -q ' rm ' "$LOG"; then
  bad "a refused rm called sbx rm"
else
  ok "a refused rm did not call sbx rm"
fi
reset_log
if ( pi_sbx_cmd_rm kept --preserve ) >/tmp/pi-sbx-test.out 2>&1; then
  ok "rm --preserve completed"
else
  bad "rm --preserve failed"
  sed 's/^/     /' /tmp/pi-sbx-test.out
fi
if git -C "$host" rev-parse --verify preserve/kept/feature >/dev/null 2>&1; then
  ok "preserve branch points at the fetched commit"
else
  bad "preserve branch was not created"
fi
if [ "$(git -C "$host" rev-parse --abbrev-ref HEAD)" = "master" ] || [ "$(git -C "$host" rev-parse --abbrev-ref HEAD)" = "main" ]; then
  ok "preserve did not move the host branch"
else
  bad "preserve moved the host branch"
fi

broken=$HOME_DIR/broken
make_repo "$broken"
git -C "$broken" remote add sandbox-broken "$HOME_DIR/missing.git"
printf 'mode=clone\nrepo=%s\nport=1234\nimage=%s\n' "$broken" "$(pi_sbx_read_digest)" > "$PI_SBX_HOME/sandboxes/broken"
reset_log
expect_fail "rm refuses when fetch fails" pi_sbx_cmd_rm broken
expect_fail "rm --preserve refuses when fetch fails" pi_sbx_cmd_rm broken --preserve
if grep -q ' rm ' "$LOG"; then
  bad "a failed fetch still called sbx rm"
else
  ok "a failed fetch did not call sbx rm"
fi
reset_log
if ( pi_sbx_cmd_rm broken --discard ) >/tmp/pi-sbx-test.out 2>&1; then
  ok "rm --discard proceeds when fetch fails"
else
  bad "rm --discard did not proceed when fetch fails"
  sed 's/^/     /' /tmp/pi-sbx-test.out
fi

plain=$HOME_DIR/plain
make_repo "$plain"
git clone -q --bare "$plain" "$HOME_DIR/plain.git"
git -C "$plain" remote add sandbox-plain "$HOME_DIR/plain.git"
printf 'mode=clone\nrepo=%s\nport=1234\nimage=%s\n' "$plain" "$(pi_sbx_read_digest)" > "$PI_SBX_HOME/sandboxes/plain"
export PI_SBX_STUB_LS=plain
export PI_SBX_STUB_MODE=status-fail
reset_log
expect_fail "rm refuses when the sandbox worktree cannot be inspected" pi_sbx_cmd_rm plain
unset PI_SBX_STUB_LS PI_SBX_STUB_MODE
if grep -q ' rm ' "$LOG"; then
  bad "an unread worktree still called sbx rm"
else
  ok "an unread worktree did not call sbx rm"
fi

if grep -n -E 'git( -C "[^"]*")? (merge|push|checkout|cherry-pick|switch|reset)( |$)' "$ROOT/shared/scripts/lifecycle.sh" "$ROOT/shared/scripts/setup.sh" "$ROOT/shared/scripts/build.sh"; then
  bad "a host script contains a forbidden git mutation"
else
  ok "host scripts do not merge, push, check out, cherry-pick, switch, or reset"
fi
if grep -n 'sbx cp' "$ROOT"/shared/scripts/*.sh "$ROOT"/bin/pi-sbx; then
  bad "sbx cp is used"
else
  ok "sbx cp is not used"
fi

printf '== entrypoint\n'
if "$ROOT/bin/pi-sbx" help 2>/tmp/pi-sbx-test.out | grep -q 'pi-sbx setup'; then
  ok "help lists setup"
else
  bad "help did not list setup"
fi
rm -f "$PI_SBX_HOME/setup.stamp"
expect_fail "an uninitialized command points at setup" "$ROOT/bin/pi-sbx" ls
if grep -q 'pi-sbx setup' /tmp/pi-sbx-test.out; then
  ok "the uninitialized error names pi-sbx setup"
else
  bad "the uninitialized error did not name setup"
fi

printf '\n== tests: %s pass, %s fail\n' "$PASS" "$FAIL"
[ "$FAIL" -eq 0 ]
rm -rf "$HOME_DIR"
