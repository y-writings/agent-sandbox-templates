#!/usr/bin/env bash
# shellcheck shell=bash
# Host settings that apply to every local sandbox. setup changes them.
# run and verify refuse to continue when the live values drift.
set -euo pipefail

pi_sbx_setting_value() {
  local key=$1 raw
  if ! raw=$(pi_sbx_sbx settings get "$key" --json 2>&1); then
    printf '%s\n' "$raw" >&2
    return 1
  fi
  printf '%s' "$raw" | python3 -c 'import json,sys
data = json.load(sys.stdin)
value = data.get("value")
if isinstance(value, bool):
    print("true" if value else "false")
elif isinstance(value, dict) and "enabled" in value:
    print("true" if value.get("enabled") else "false")
elif value is None:
    print("")
else:
    print(value)
'
}

pi_sbx_setting_require() {
  local key=$1 want=$2 got
  if ! got=$(pi_sbx_setting_value "$key"); then
    pi_sbx_die "cannot read sbx setting $key. If the error says you are not signed in, run: sbx login"
  fi
  if [ "$got" != "$want" ]; then
    printf 'ERROR: sbx setting %s is %s, want %s. These settings affect every local sandbox. Run: pi-sbx setup\n' "$key" "$got" "$want" >&2
    return 1
  fi
}

pi_sbx_assert_host_settings() {
  # Each check must be explicit. verify calls this from `if`, which turns
  # errexit off for the whole function, so a bare `return 1` would otherwise
  # be overwritten by a later success.
  pi_sbx_setting_require ssh.agentForwardingEnabled false || return 1
  pi_sbx_setting_require browser.enabled false || return 1
  pi_sbx_setting_require skills.defaultMode off || return 1
  pi_sbx_setting_require model.server.enabled false || return 1
  pi_sbx_setting_require telemetry.disabled true || return 1
  pi_sbx_setting_require diagnostics.autoUpload no || return 1
  pi_sbx_setting_require clipboard.imagePaste false || return 1
  pi_sbx_setting_require clipboard.textCopy false || return 1
  pi_sbx_setting_require clone.legacyTcpRemote false || return 1
  pi_sbx_setting_require feature.udp-egress false || return 1
}

pi_sbx_apply_host_settings() {
  pi_sbx_say "host settings (each one applies to every local sandbox)"
  pi_sbx_info "ssh.agentForwardingEnabled=false: sandboxes cannot ask the host SSH agent, including 1Password, to sign."
  pi_sbx_info "browser.enabled=false: sandboxes cannot open a URL in the host browser, including localhost OAuth."
  pi_sbx_info "skills.defaultMode=off: new sandboxes do not mount the shared skills store. Existing sandboxes keep the mount they were created with."
  pi_sbx_info "model.server.enabled=false: the bundled llmman server does not start and does not download a runtime. sbx run --model stops working, except --provider ollama."
  pi_sbx_info "telemetry.disabled=true: CLI and daemon telemetry stay off. SBX_NO_TELEMETRY=1 is a separate opt-out."
  pi_sbx_info "diagnostics.autoUpload=no: no automatic diagnostic upload and no consent prompt."
  pi_sbx_info "clipboard.imagePaste=false and clipboard.textCopy=false: sandboxes cannot read clipboard images or write clipboard text."
  pi_sbx_info "clone.legacyTcpRemote=false: clone-mode git fetch uses the user-only daemon socket. true would expose the repo to other local accounts."
  pi_sbx_info "feature.udp-egress stays disabled: outbound UDP stays blocked."
  pi_sbx_info "sandbox.fuse is left as it is. Turning it off would drop /dev/fuse for every new sandbox."
  pi_sbx_sbx settings set ssh.agentForwardingEnabled false
  pi_sbx_sbx settings set browser.enabled false
  pi_sbx_sbx settings set skills.defaultMode off
  pi_sbx_sbx settings set model.server.enabled false
  pi_sbx_sbx settings set telemetry.disabled true
  pi_sbx_sbx settings set diagnostics.autoUpload no
  pi_sbx_sbx settings set clipboard.imagePaste false
  pi_sbx_sbx settings set clipboard.textCopy false
  pi_sbx_sbx settings set clone.legacyTcpRemote false
  local udp
  udp=$(pi_sbx_setting_value feature.udp-egress) || pi_sbx_die "cannot read feature.udp-egress"
  if [ "$udp" != "false" ]; then
    pi_sbx_sbx settings set feature.udp-egress '{"enabled":false,"variant":"","variantPayload":""}' || pi_sbx_die "could not disable feature.udp-egress"
  fi
  pi_sbx_say "restarting the sbx daemon so the settings above take effect"
  pi_sbx_info "A daemon restart drops existing sandbox proxy connections."
  pi_sbx_sbx daemon restart
  pi_sbx_assert_host_settings
}
