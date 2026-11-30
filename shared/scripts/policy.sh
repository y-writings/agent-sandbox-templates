#!/usr/bin/env bash
# shellcheck shell=bash
# LM Studio policy. Allows are fixed in code; the rules file cannot widen them.
set -euo pipefail

pi_sbx_policy_allows_ok() {
  # The only allows this template will ever install.
  local decision host method path
  decision=$1 host=$2 method=$3 path=$4
  [ "$decision" = "allow" ] || return 1
  [ "$method" = "GET,HEAD" ] && [ "$path" = "/v1/models" ] && return 0
  [ "$method" = "POST" ] && [ "$path" = "/v1/chat/completions" ] && return 0
  return 1
}

pi_sbx_policy_line_ok() {
  local port=$1 decision=$2 host=$3 method=$4 path=$5
  case "$decision" in
    allow|deny) ;;
    *) return 1 ;;
  esac
  [ "$host" = "localhost:${port}" ] || return 1
  case "$method" in
    GET|HEAD|POST|PUT|PATCH|DELETE|OPTIONS|CONNECT|TRACE|ANY|GET,HEAD) ;;
    *) return 1 ;;
  esac
  case "$path" in
    /*) ;;
    *) return 1 ;;
  esac
  case "$path" in
    "/"|"/**"|"*") return 1 ;;
  esac
  if [ "$decision" = "allow" ]; then
    pi_sbx_policy_allows_ok "$decision" "$host" "$method" "$path"
  else
    return 0
  fi
}

pi_sbx_policy_read() {
  local port=$1 line decision host method path extra
  [ -n "$port" ] || return 1
  while IFS= read -r line || [ -n "$line" ]; do
    case "$line" in
      ""|"#"*) continue ;;
    esac
    read -r decision host method path extra <<<"$line"
    if [ -z "$decision" ] || [ -z "$host" ] || [ -z "$method" ] || [ -z "$path" ] || [ -n "${extra:-}" ]; then
      pi_sbx_die "bad policy line: $line"
    fi
    host=${host//__PORT__/$port}
    pi_sbx_policy_line_ok "$port" "$decision" "$host" "$method" "$path" || pi_sbx_die "policy line is not allowed: $line"
    printf '%s %s %s %s\n' "$decision" "$host" "$method" "$path"
  done < "$PI_SBX_ROOT/shared/policies/lmstudio.rules"
}

pi_sbx_policy_expect() {
  local want=$1 raw got
  shift
  raw=$(pi_sbx_sbx policy check "$@" --json 2>&1 || true)
  got=$(printf '%s' "$raw" | python3 -c 'import json,sys
raw = sys.stdin.read()
decision = None
try:
    data = json.loads(raw)
except Exception:
    data = None
if isinstance(data, dict):
    if "decision" in data:
        decision = str(data["decision"]).lower()
    elif "action" in data:
        decision = str(data["action"]).lower()
    elif "allowed" in data:
        decision = "allow" if data["allowed"] else "deny"
if decision in ("allow", "allowed", "accept", "accepted"):
    print("allow")
elif decision in ("deny", "denied", "block", "blocked", "reject", "rejected"):
    print("deny")
else:
    low = raw.lower()
    allow = ("\"allow\"" in low) or ("decision: allow" in low) or ("action: allow" in low)
    deny = ("\"deny\"" in low) or ("decision: deny" in low) or ("action: deny" in low) or ("denied" in low) or ("blocked" in low)
    if allow and not deny:
        print("allow")
    elif deny and not allow:
        print("deny")
    else:
        print("unknown")
')
  if [ "$got" = "$want" ]; then
    return 0
  fi
  printf 'policy check wanted %s, got %s\n%s\n' "$want" "$got" "$raw" >&2
  return 1
}

pi_sbx_policy_list_state() {
  # Prints empty, allows, uninitialized, or unknown.
  local raw=$1
  printf '%s' "$raw" | python3 -c 'import json,sys
raw = sys.stdin.read().strip()
if "has not been initialized" in raw:
    print("uninitialized")
    raise SystemExit
try:
    data = json.loads(raw)
except Exception:
    print("unknown")
    raise SystemExit
blob = json.dumps(data).lower()
if data in ([], {}, None) or blob in ("[]", "{}", "null"):
    print("empty")
elif "\"allow\"" in blob:
    print("allows")
else:
    def empty(node):
        if isinstance(node, list):
            return len(node) == 0 or all(empty(x) for x in node)
        if isinstance(node, dict):
            return all(empty(v) for v in node.values())
        return node in (None, "", False)
    print("empty" if empty(data) else "unknown")
'
}

pi_sbx_policy_capture_list() {
  pi_sbx_sbx policy ls "$@" 2>&1 || true
}

# Read a policy JSON document on stdin. Print ok, empty, extra, incomplete, or unknown.
# ok means every allow is one of the two localhost rules for this port, and both are present.
pi_sbx_allow_list_verdict() {
  local port=$1
  python3 -c 'import json, sys
port = sys.argv[1]
raw = sys.stdin.read().strip()
try:
    data = json.loads(raw)
except Exception:
    print("unknown")
    raise SystemExit
host_keys = {"resource", "resources", "host", "hosts", "destination", "destinations", "pattern", "patterns"}
method_keys = {"method", "methods"}
path_keys = {"path", "paths"}
need = {
    (frozenset({"GET", "HEAD"}), "/v1/models"),
    (frozenset({"POST"}), "/v1/chat/completions"),
}

def as_strings(value):
    if isinstance(value, str):
        return [value]
    if isinstance(value, list):
        out = []
        for item in value:
            out.extend(as_strings(item))
        return out
    if isinstance(value, dict):
        for key in ("resource", "host", "pattern", "value", "name"):
            if key in value:
                return as_strings(value[key])
    return []

def find_rules(node):
    found = []
    if isinstance(node, dict):
        hosts = []
        for key, value in node.items():
            if key.lower() in host_keys:
                hosts.extend(as_strings(value))
        if hosts:
            methods, paths = [], []
            for key, value in node.items():
                if key.lower() in method_keys:
                    methods.extend(as_strings(value))
                elif key.lower() in path_keys:
                    paths.extend(as_strings(value))
            found.append((hosts, methods, paths))
        else:
            for value in node.values():
                found.extend(find_rules(value))
    elif isinstance(node, list):
        for item in node:
            found.extend(find_rules(item))
    return found

def methods_of(values):
    found = set()
    for value in values:
        for part in value.replace(" ", "").split(","):
            if part:
                found.add(part.upper())
    return frozenset(found)

def rule_ok(hosts, methods, paths):
    if not hosts or not methods or not paths:
        return False
    if not all(host.lower() == "localhost:" + port for host in hosts):
        return False
    method_set = methods_of(methods)
    return all((method_set, path) in need for path in paths)

def is_empty(node):
    if isinstance(node, list):
        return len(node) == 0 or all(is_empty(item) for item in node)
    if isinstance(node, dict):
        return len(node) == 0 or all(is_empty(value) for value in node.values())
    return node in (None, "", False)

rules = find_rules(data)
if not rules:
    print("empty" if is_empty(data) else "unknown")
    raise SystemExit
if not all(rule_ok(*rule) for rule in rules):
    print("extra")
    raise SystemExit
seen = set()
for hosts, methods, paths in rules:
    method_set = methods_of(methods)
    for path in paths:
        seen.add((method_set, path))
print("ok" if need <= seen else "incomplete")
' "$port"
}

pi_sbx_assert_no_global_allows() {
  local raw verdict
  raw=$(pi_sbx_policy_capture_list --json --wide --decision allow)
  verdict=$(printf '%s' "$raw" | pi_sbx_allow_list_verdict "$PI_SBX_PORT")
  case "$verdict" in
    empty|ok) return 0 ;;
    *)
      printf 'ERROR: a network allow is not one of the two LM Studio rules. Rules added by hand apply to every sandbox. Remove them with sbx policy ls --wide --decision allow. Output: %s\n' "$raw" >&2
      return 1
      ;;
  esac
}

pi_sbx_assert_only_lmstudio_allows() {
  local name=$1 port=$2 raw verdict
  raw=$(pi_sbx_policy_capture_list "$name" --json --wide --decision allow)
  verdict=$(printf '%s' "$raw" | pi_sbx_allow_list_verdict "$port")
  case "$verdict" in
    ok) return 0 ;;
    *)
      printf 'ERROR: sandbox %s has a network allow other than LM Studio on port %s. Output: %s\n' "$name" "$port" "$raw" >&2
      return 1
      ;;
  esac
}

pi_sbx_assert_preset() {
  local raw state
  raw=$(pi_sbx_policy_capture_list --json --created-via default --decision allow)
  state=$(pi_sbx_policy_list_state "$raw")
  case "$state" in
    empty) return 0 ;;
    uninitialized)
      printf 'ERROR: global network policy is not initialized. Run: pi-sbx setup\n' >&2
      return 1
      ;;
    allows)
      printf 'ERROR: global policy has default allow rules, so this is not deny-all. Run: pi-sbx setup --set-preset deny-all\n' >&2
      return 1
      ;;
    *)
      printf 'ERROR: cannot prove the preset is deny-all. Refusing to start. Output: %s\n' "$raw" >&2
      return 1
      ;;
  esac
}

pi_sbx_assert_no_extra_allows() {
  local name=$1 raw state
  raw=$(pi_sbx_policy_capture_list "$name" --json --created-via approval --decision allow)
  state=$(pi_sbx_policy_list_state "$raw")
  if [ "$state" != "empty" ]; then
    printf 'ERROR: an approval-created allow exists. Approving a prompt opens a destination. Remove it, then re-run verify. Output: %s\n' "$raw" >&2
    return 1
  fi
  raw=$(pi_sbx_policy_capture_list "$name" --json --source kit --decision allow)
  state=$(pi_sbx_policy_list_state "$raw")
  if [ "$state" != "empty" ]; then
    printf 'ERROR: the kit added network allows. This template'\''s kit must add none. Output: %s\n' "$raw" >&2
    return 1
  fi
}

pi_sbx_apply_policy() {
  local name=$1 port=$2 line decision host method path
  pi_sbx_say "applying LM Studio policy to sandbox $name"
  while IFS= read -r line; do
    [ -n "$line" ] || continue
    read -r decision host method path <<<"$line"
    if pi_sbx_sbx policy "$decision" network --sandbox "$name" "$host" --method "$method" --path "$path"; then
      pi_sbx_info "$decision $method $host$path"
    else
      printf 'ERROR: could not add policy rule: %s %s %s%s\n' "$decision" "$method" "$host" "$path" >&2
      return 1
    fi
  done <<EOF
$(pi_sbx_policy_read "$port")
EOF
}

pi_sbx_assert_sandbox_policy() {
  local name=$1 port=$2 other
  other=$((port + 1))
  pi_sbx_policy_expect allow http --sandbox "$name" --method GET "http://localhost:${port}/v1/models" || { printf 'ERROR: GET /v1/models is not allowed; pi will not start\n' >&2; return 1; }
  pi_sbx_policy_expect allow http --sandbox "$name" --method POST "http://localhost:${port}/v1/chat/completions" || { printf 'ERROR: POST /v1/chat/completions is not allowed; pi will not start\n' >&2; return 1; }
  pi_sbx_policy_expect deny http --sandbox "$name" --method POST "http://localhost:${port}/api/v1/models/download" || { printf 'ERROR: LM Studio model download is not denied; pi will not start\n' >&2; return 1; }
  pi_sbx_policy_expect deny http --sandbox "$name" --method GET "http://localhost:${port}/api/v1/models" || { printf 'ERROR: LM Studio management API is not denied; pi will not start\n' >&2; return 1; }
  pi_sbx_policy_expect deny http --sandbox "$name" --method POST "http://localhost:${port}/v1/completions" || { printf 'ERROR: POST /v1/completions is not denied; pi will not start\n' >&2; return 1; }
  pi_sbx_policy_expect deny network --sandbox "$name" github.com:443 || { printf 'ERROR: github.com is not denied; pi will not start\n' >&2; return 1; }
  pi_sbx_policy_expect deny network --sandbox "$name" api.openai.com:443 || { printf 'ERROR: api.openai.com is not denied; pi will not start\n' >&2; return 1; }
  pi_sbx_policy_expect deny network --sandbox "$name" api.anthropic.com:443 || { printf 'ERROR: api.anthropic.com is not denied; pi will not start\n' >&2; return 1; }
  pi_sbx_policy_expect deny network --sandbox "$name" example.com:443 || { printf 'ERROR: example.com is not denied; pi will not start\n' >&2; return 1; }
  pi_sbx_policy_expect deny network --sandbox "$name" 1.1.1.1:443 || { printf 'ERROR: 1.1.1.1 is not denied; pi will not start\n' >&2; return 1; }
  pi_sbx_policy_expect deny network --sandbox "$name" "localhost:22" || { printf 'ERROR: host port 22 is not denied; pi will not start\n' >&2; return 1; }
  pi_sbx_policy_expect deny network --sandbox "$name" "localhost:${other}" || { printf 'ERROR: a host port other than LM Studio is not denied; pi will not start\n' >&2; return 1; }
  pi_sbx_policy_expect deny network --protocol udp --sandbox "$name" 8.8.8.8:53 || { printf 'ERROR: UDP/53 is not denied; pi will not start\n' >&2; return 1; }
  pi_sbx_assert_no_extra_allows "$name" || return 1
  pi_sbx_assert_only_lmstudio_allows "$name" "$port"
}
