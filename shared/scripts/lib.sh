#!/usr/bin/env bash
# shellcheck shell=bash
# Shared helpers. No network policy and no sbx calls live here.
set -euo pipefail

PI_SBX_ROOT=${PI_SBX_ROOT:-$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)}
PI_SBX_HOME=${PI_SBX_HOME:-${XDG_CONFIG_HOME:-$HOME/.config}/pi-sbx}

pi_sbx_say() { printf '\n== %s\n' "$*"; }
pi_sbx_info() { printf '   %s\n' "$*"; }
pi_sbx_warn() { printf 'WARN: %s\n' "$*" >&2; }
pi_sbx_die() { printf 'ERROR: %s\n' "$*" >&2; exit 1; }

pi_sbx_need() {
  command -v "$1" >/dev/null 2>&1 || pi_sbx_die "'$1' is not on PATH"
}

pi_sbx_sbx() {
  pi_sbx_need sbx
  sbx --no-input "$@"
}

# Result counters used by verify.
PI_SBX_PASS=0
PI_SBX_FAIL=0

pi_sbx_ok() { PI_SBX_PASS=$((PI_SBX_PASS + 1)); printf '  [PASS] %s\n' "$*"; }
pi_sbx_bad() { PI_SBX_FAIL=$((PI_SBX_FAIL + 1)); printf '  [FAIL] %s\n' "$*"; }

pi_sbx_summary() {
  printf '\n== result: %s pass, %s fail\n' "$PI_SBX_PASS" "$PI_SBX_FAIL"
  [ "$PI_SBX_FAIL" -eq 0 ]
}

pi_sbx_help() {
  cat <<'EOF'
pi-sbx — run pi inside Docker Sandboxes, talking only to host LM Studio.

  pi-sbx setup [--check] [--set-preset deny-all]
  pi-sbx build
  pi-sbx verify [--keep]
  pi-sbx                      fresh sandbox, then pi
  pi-sbx run [--name NAME]    fresh sandbox, then pi
  pi-sbx attach NAME
  pi-sbx ls
  pi-sbx collect NAME
  pi-sbx stop NAME
  pi-sbx rm NAME [--preserve | --discard]
  pi-sbx update

Setup is never implied by another command. Until setup has finished,
every other command exits with an error and points here. Config is
$PI_SBX_HOME/config.env (default ~/.config/pi-sbx/config.env).
EOF
}

# Reject anything config.env could use to widen network, mounts, or mode.
pi_sbx_load_config() {
  local file="$PI_SBX_HOME/config.env"
  PI_SBX_REPO=""
  PI_SBX_PORT="1234"
  PI_SBX_MODEL=""
  PI_SBX_CONTEXT=""
  PI_SBX_MAX_TOKENS=""
  PI_SBX_CPUS="4"
  PI_SBX_MEMORY="8g"
  [ -f "$file" ] || pi_sbx_die "no config at $file. Run: pi-sbx setup"
  local line key val n=0
  while IFS= read -r line || [ -n "$line" ]; do
    n=$((n + 1))
    case "$line" in
      ""|"#"*) continue ;;
    esac
    case "$line" in
      *"="*) ;;
      *) pi_sbx_die "$file:$n: expected key=value" ;;
    esac
    key=${line%%=*}
    val=${line#*=}
    case "$key" in
      ""|*[!a-z0-9_]*) pi_sbx_die "$file:$n: bad key '$key'" ;;
    esac
    case "$val" in
      *'`'*) pi_sbx_die "$file:$n: command substitution is not allowed" ;;
    esac
    # shellcheck disable=SC2016 # the characters dollar-paren are the thing being rejected
    if printf '%s' "$val" | grep -F -e '$(' >/dev/null; then
      pi_sbx_die "$file:$n: command substitution is not allowed"
    fi
    case "$val" in
      \"*\") val=${val#\"}; val=${val%\"} ;;
      \'*\') val=${val#\'}; val=${val%\'} ;;
    esac
    case "$val" in
      *$'\n'*|*$'\r'*) pi_sbx_die "$file:$n: value contains a newline" ;;
    esac
    case "$key" in
      repo) PI_SBX_REPO=$val ;;
      lmstudio_port) PI_SBX_PORT=$val ;;
      model_id) PI_SBX_MODEL=$val ;;
      context_window) PI_SBX_CONTEXT=$val ;;
      max_tokens) PI_SBX_MAX_TOKENS=$val ;;
      cpus) PI_SBX_CPUS=$val ;;
      memory) PI_SBX_MEMORY=$val ;;
      *) pi_sbx_die "$file:$n: unknown key '$key' (config cannot add hosts, mounts, or a run mode)" ;;
    esac
  done < "$file"
  case "$PI_SBX_PORT" in
    ""|*[!0-9]*) pi_sbx_die "lmstudio_port must be an integer" ;;
  esac
  if [ "$PI_SBX_PORT" -lt 1 ] || [ "$PI_SBX_PORT" -gt 65535 ]; then
    pi_sbx_die "lmstudio_port is out of range"
  fi
  case "$PI_SBX_CPUS" in
    ""|*[!0-9]*) pi_sbx_die "cpus must be an integer from 1 to 32" ;;
  esac
  if [ "$PI_SBX_CPUS" -lt 1 ] || [ "$PI_SBX_CPUS" -gt 32 ]; then
    pi_sbx_die "cpus must be from 1 to 32 (0 means all host CPUs and is rejected)"
  fi
  pi_sbx_memory_ok "$PI_SBX_MEMORY" || pi_sbx_die "memory must look like 512m or 8g and be from 512m to 32g"
  if [ -n "$PI_SBX_REPO" ]; then
    home_tilde='~'
    case "$PI_SBX_REPO" in
      "$home_tilde"/*) PI_SBX_REPO="$HOME/${PI_SBX_REPO#"$home_tilde"/}" ;;
      "$home_tilde") PI_SBX_REPO=$HOME ;;
    esac
    case "$PI_SBX_REPO" in
      /*) ;;
      *) pi_sbx_die "repo must be an absolute path" ;;
    esac
  fi
  if [ -n "$PI_SBX_MODEL" ]; then
    pi_sbx_model_ok "$PI_SBX_MODEL" || pi_sbx_die "model_id has characters this template does not accept"
  fi
  if [ -n "$PI_SBX_CONTEXT" ]; then
    case "$PI_SBX_CONTEXT" in
      ""|*[!0-9]*) pi_sbx_die "context_window must be an integer" ;;
    esac
    if [ "$PI_SBX_CONTEXT" -lt 1 ] || [ "$PI_SBX_CONTEXT" -gt 2000000 ]; then
      pi_sbx_die "context_window is out of range"
    fi
  fi
  if [ -n "$PI_SBX_MAX_TOKENS" ]; then
    case "$PI_SBX_MAX_TOKENS" in
      ""|*[!0-9]*) pi_sbx_die "max_tokens must be an integer" ;;
    esac
    if [ "$PI_SBX_MAX_TOKENS" -lt 1 ] || [ "$PI_SBX_MAX_TOKENS" -gt 200000 ]; then
      pi_sbx_die "max_tokens is out of range"
    fi
  fi
  if [ -n "$PI_SBX_CONTEXT" ] && [ -n "$PI_SBX_MAX_TOKENS" ]; then
    if [ "$PI_SBX_MAX_TOKENS" -gt "$PI_SBX_CONTEXT" ]; then
      pi_sbx_die "max_tokens is larger than context_window"
    fi
  fi
}

pi_sbx_memory_ok() {
  python3 - "$1" <<'PY'
import sys
raw = sys.argv[1].lower()
try:
    n = int(raw[:-1])
    unit = raw[-1]
except Exception:
    sys.exit(1)
if unit not in ("m", "g") or n < 1:
    sys.exit(1)
mib = n * 1024 if unit == "g" else n
sys.exit(0 if 512 <= mib <= 32 * 1024 else 1)
PY
}

pi_sbx_model_ok() {
  case "$1" in
    ""|*[!A-Za-z0-9._/:@+-]*) return 1 ;;
  esac
  return 0
}

pi_sbx_require_setup() {
  [ -f "$PI_SBX_HOME/setup.stamp" ] || pi_sbx_die "pi-sbx is not set up. Run: pi-sbx setup"
}

pi_sbx_require_model_config() {
  [ -n "$PI_SBX_REPO" ] || pi_sbx_die "set repo= in $PI_SBX_HOME/config.env"
  [ -n "$PI_SBX_MODEL" ] || pi_sbx_die "set model_id= in $PI_SBX_HOME/config.env (pi-sbx setup can fill it when LM Studio lists one model)"
  [ -n "$PI_SBX_CONTEXT" ] || pi_sbx_die "set context_window= in $PI_SBX_HOME/config.env to the context length loaded in LM Studio"
  [ -n "$PI_SBX_MAX_TOKENS" ] || pi_sbx_die "set max_tokens= in $PI_SBX_HOME/config.env"
}

pi_sbx_digest_file() {
  if [ -f "$PI_SBX_HOME/image.digest" ]; then
    printf '%s\n' "$PI_SBX_HOME/image.digest"
  else
    printf '%s\n' "$PI_SBX_ROOT/templates/pi/image.digest"
  fi
}

pi_sbx_read_digest() {
  local file raw
  file=$(pi_sbx_digest_file)
  raw=$(tr -d '[:space:]' < "$file")
  case "$raw" in
    sha256:[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]*) ;;
    *) pi_sbx_die "bad image digest in $file" ;;
  esac
  # Exactly sha256: and 64 hex digits.
  python3 - "$raw" <<'PY' || pi_sbx_die "bad image digest in $file"
import re, sys
sys.exit(0 if re.fullmatch(r"sha256:[0-9a-f]{64}", sys.argv[1]) else 1)
PY
  printf '%s\n' "$raw"
}

pi_sbx_rules_sha() {
  python3 - "$PI_SBX_ROOT/shared/policies/lmstudio.rules" <<'PY'
import hashlib, sys
print(hashlib.sha256(open(sys.argv[1], "rb").read()).hexdigest())
PY
}

pi_sbx_sbx_version() {
  sbx --version 2>&1 | head -n 1
}

pi_sbx_stamp_file() { printf '%s\n' "$PI_SBX_HOME/verified.stamp"; }

pi_sbx_write_stamp() {
  local digest version rules
  digest=$(pi_sbx_read_digest)
  version=$(pi_sbx_sbx_version)
  rules=$(pi_sbx_rules_sha)
  mkdir -p "$PI_SBX_HOME"
  {
    printf 'sbx_version=%s\n' "$version"
    printf 'image=%s\n' "$digest"
    printf 'port=%s\n' "$PI_SBX_PORT"
    printf 'rules=%s\n' "$rules"
  } > "$(pi_sbx_stamp_file)"
}

pi_sbx_require_stamp() {
  local stamp digest version rules got_version got_image got_port got_rules
  stamp=$(pi_sbx_stamp_file)
  [ -f "$stamp" ] || pi_sbx_die "verify has not passed. Run: pi-sbx verify"
  digest=$(pi_sbx_read_digest)
  version=$(pi_sbx_sbx_version)
  rules=$(pi_sbx_rules_sha)
  got_version=$(pi_sbx_stamp_value sbx_version)
  got_image=$(pi_sbx_stamp_value image)
  got_port=$(pi_sbx_stamp_value port)
  got_rules=$(pi_sbx_stamp_value rules)
  if [ "$got_version" != "$version" ] || [ "$got_image" != "$digest" ] || [ "$got_port" != "$PI_SBX_PORT" ] || [ "$got_rules" != "$rules" ]; then
    pi_sbx_die "verify stamp does not match this sbx version, image digest, port, or policy file. Run: pi-sbx verify"
  fi
}

pi_sbx_stamp_value() {
  local key=$1 line
  while IFS= read -r line; do
    case "$line" in
      "$key"=*) printf '%s\n' "${line#"$key"=}"; return 0 ;;
    esac
  done < "$(pi_sbx_stamp_file)"
  return 1
}

pi_sbx_name_ok() {
  case "$1" in
    [A-Za-z0-9]*[A-Za-z0-9.-]*) ;;
    *) return 1 ;;
  esac
  case "$1" in
    *[!A-Za-z0-9.-]*) return 1 ;;
  esac
  python3 - "$1" <<'PY'
import sys
n = sys.argv[1]
sys.exit(0 if 2 <= len(n) <= 63 else 1)
PY
}

pi_sbx_new_name() {
  local hex
  hex=$(python3 -c 'import secrets; print(secrets.token_hex(2))')
  printf 'pi-%s-%s\n' "$(date -u +%Y%m%d%H%M%S)" "$hex"
}

pi_sbx_state_path() { printf '%s\n' "$PI_SBX_HOME/sandboxes/$1"; }

pi_sbx_state_write() {
  local name=$1 repo=$2
  pi_sbx_name_ok "$name" || pi_sbx_die "sandbox name is not accepted by sbx: $name"
  mkdir -p "$PI_SBX_HOME/sandboxes"
  {
    printf 'mode=clone\n'
    printf 'repo=%s\n' "$repo"
    printf 'port=%s\n' "$PI_SBX_PORT"
    printf 'image=%s\n' "$(pi_sbx_read_digest)"
  } > "$(pi_sbx_state_path "$name")"
}

pi_sbx_state_value() {
  local name=$1 key=$2 line file
  file=$(pi_sbx_state_path "$name")
  [ -f "$file" ] || return 1
  while IFS= read -r line; do
    case "$line" in
      "$key"=*) printf '%s\n' "${line#"$key"=}"; return 0 ;;
    esac
  done < "$file"
  return 1
}

pi_sbx_lm_model_ids() {
  local port=$1 body
  body=$(curl -fsS -m 5 "http://127.0.0.1:${port}/v1/models") || return 1
  printf '%s' "$body" | python3 -c 'import json,sys
for m in json.load(sys.stdin).get("data", []):
    i = m.get("id", "")
    if i:
        print(i)'
}

pi_sbx_rendered_kit() { printf '%s\n' "$PI_SBX_HOME/kit"; }
