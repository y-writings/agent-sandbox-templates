#!/usr/bin/env bash
# shellcheck shell=bash
# Explicit first-time host setup. Does not create a sandbox.
set -euo pipefail

pi_sbx_cmd_setup() {
  local check=0 set_preset=0
  while [ $# -gt 0 ]; do
    case "$1" in
      --check) check=1; shift ;;
      --set-preset)
        [ "${2:-}" = "deny-all" ] || pi_sbx_die "only --set-preset deny-all is accepted"
        set_preset=1
        shift 2
        ;;
      *) pi_sbx_die "unknown setup argument: $1" ;;
    esac
  done
  pi_sbx_need python3
  pi_sbx_need curl
  pi_sbx_need git
  pi_sbx_need sbx
  mkdir -p "$PI_SBX_HOME"
  if [ ! -f "$PI_SBX_HOME/config.env" ]; then
    cp "$PI_SBX_ROOT/config.env.example" "$PI_SBX_HOME/config.env"
    pi_sbx_info "wrote $PI_SBX_HOME/config.env from the example. Edit repo, context_window, and max_tokens."
  fi
  pi_sbx_load_config
  pi_sbx_say "sbx $(pi_sbx_sbx_version)"
  if ! pi_sbx_setting_value clipboard.imagePaste >/dev/null; then
    pi_sbx_die "sbx is not ready to read settings. If you are not signed in, run: sbx login"
  fi
  if [ "$check" -eq 1 ]; then
    pi_sbx_assert_host_settings
    pi_sbx_setup_preset "$set_preset" 1
    pi_sbx_info "setup check passed; nothing was changed"
    return 0
  fi
  pi_sbx_apply_host_settings
  pi_sbx_setup_preset "$set_preset" 0
  pi_sbx_setup_model
  date -u +%Y-%m-%dT%H:%M:%SZ > "$PI_SBX_HOME/setup.stamp"
  pi_sbx_say "setup finished"
  pi_sbx_info "Next: edit $PI_SBX_HOME/config.env, then run: pi-sbx build && pi-sbx verify"
  pi_sbx_info "verify must pass before pi-sbx run will start pi."
}

pi_sbx_setup_preset() {
  local set_preset=$1 check=$2 raw state
  raw=$(pi_sbx_policy_capture_list --json --created-via default --decision allow)
  state=$(pi_sbx_policy_list_state "$raw")
  case "$state" in
    empty)
      pi_sbx_info "global preset has no default allow rules"
      ;;
    uninitialized)
      if [ "$check" -eq 1 ]; then
        pi_sbx_die "global network policy is not initialized. Run pi-sbx setup to set deny-all."
      fi
      pi_sbx_say "initializing global network policy to deny-all"
      pi_sbx_info "deny-all removes the balanced baseline for every sandbox on this machine. Kit rules still apply; this kit adds none. Unmatched TCP is denied and recorded as an approval request. Approving one later opens that destination, and pi-sbx will then refuse to start pi."
      pi_sbx_sbx policy init deny-all || pi_sbx_die "sbx policy init deny-all failed"
      ;;
    allows)
      if [ "$set_preset" -eq 1 ] && [ "$check" -eq 0 ]; then
        pi_sbx_warn "resetting local policy. This deletes every local rule, stops running sandboxes, and then sets deny-all."
        pi_sbx_sbx policy reset --force || pi_sbx_die "sbx policy reset failed"
        pi_sbx_sbx policy init deny-all || pi_sbx_die "sbx policy init deny-all failed"
      else
        pi_sbx_die "global policy is not deny-all. Switching deletes every local rule and stops every sandbox. Re-run: pi-sbx setup --set-preset deny-all"
      fi
      ;;
    *)
      pi_sbx_die "cannot tell whether the preset is deny-all. Refusing to continue. Output: $raw"
      ;;
  esac
}

pi_sbx_setup_model() {
  local ids n
  if [ -n "$PI_SBX_MODEL" ]; then
    pi_sbx_info "model_id is already set"
    return 0
  fi
  if ! ids=$(pi_sbx_lm_model_ids "$PI_SBX_PORT"); then
    pi_sbx_warn "LM Studio is not answering on 127.0.0.1:$PI_SBX_PORT. Start it, then re-run setup or set model_id in config.env."
    return 0
  fi
  n=$(printf '%s\n' "$ids" | python3 -c 'import sys; print(sum(1 for line in sys.stdin if line.strip()))')
  if [ "$n" -eq 1 ]; then
    pi_sbx_model_ok "$ids" || pi_sbx_die "LM Studio returned a model id this template will not write: $ids"
    pi_sbx_config_set model_id "$ids"
    PI_SBX_MODEL=$ids
    pi_sbx_info "model_id=$ids"
  else
    pi_sbx_warn "LM Studio lists $n models. Set model_id in config.env to one of:"
    printf '%s\n' "$ids" | sed 's/^/   /'
  fi
}

pi_sbx_config_set() {
  local key=$1 val=$2 file line found=0 tmp
  file="$PI_SBX_HOME/config.env"
  tmp="$file.tmp"
  : > "$tmp"
  while IFS= read -r line || [ -n "$line" ]; do
    case "$line" in
      "$key"=*)
        printf '%s=%s\n' "$key" "$val" >> "$tmp"
        found=1
        ;;
      *) printf '%s\n' "$line" >> "$tmp" ;;
    esac
  done < "$file"
  if [ "$found" -eq 0 ]; then
    printf '%s=%s\n' "$key" "$val" >> "$tmp"
  fi
  mv "$tmp" "$file"
}
