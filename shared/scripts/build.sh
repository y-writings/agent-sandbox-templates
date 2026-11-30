#!/usr/bin/env bash
# shellcheck shell=bash
# Render the pi kit into $PI_SBX_HOME/kit. Does not start a sandbox and does
# not use the network. The rendered kit is outside the template git root.
set -euo pipefail

pi_sbx_cmd_build() {
  pi_sbx_require_setup
  pi_sbx_load_config
  pi_sbx_require_model_config
  pi_sbx_need python3
  local digest kit src
  digest=$(pi_sbx_read_digest)
  kit=$(pi_sbx_rendered_kit)
  src="$PI_SBX_ROOT/templates/pi/kit"
  rm -rf "$kit"
  mkdir -p "$kit/files/home/.pi/agent"
  cp -R "$src/files/home/." "$kit/files/home/"
  PI_SBX_DIGEST="$digest" PI_SBX_SPEC_IN="$src/spec.yaml" PI_SBX_SPEC_OUT="$kit/spec.yaml" python3 - <<'PY'
import os, pathlib, re
text = pathlib.Path(os.environ["PI_SBX_SPEC_IN"]).read_text()
digest = os.environ["PI_SBX_DIGEST"]
new, n = re.subn(
    r"docker\.io/sbx/pi-image@sha256:[0-9a-f]{64}",
    "docker.io/sbx/pi-image@" + digest,
    text,
    count=1,
)
if n != 1:
    raise SystemExit("spec.yaml has no pinned pi-image digest")
if re.search(r"(?m)^(permissions|credentials):", new):
    raise SystemExit("spec.yaml must not declare permissions or credentials")
pathlib.Path(os.environ["PI_SBX_SPEC_OUT"]).write_text(new)
PY
  PI_SBX_MODEL="$PI_SBX_MODEL" PI_SBX_PORT="$PI_SBX_PORT" \
    PI_SBX_CONTEXT="$PI_SBX_CONTEXT" PI_SBX_MAX_TOKENS="$PI_SBX_MAX_TOKENS" \
    PI_SBX_KIT="$kit" PI_SBX_SRC="$src" python3 - <<'PY'
import json, os, pathlib
src = pathlib.Path(os.environ["PI_SBX_SRC"])
kit = pathlib.Path(os.environ["PI_SBX_KIT"])
model = os.environ["PI_SBX_MODEL"]
port = os.environ["PI_SBX_PORT"]
context = int(os.environ["PI_SBX_CONTEXT"])
max_tokens = int(os.environ["PI_SBX_MAX_TOKENS"])
models = json.loads((src / "templates" / "models.json.tmpl").read_text().replace("__MODEL_ID__", "placeholder").replace("__PORT__", port).replace("__CONTEXT_WINDOW__", str(context)).replace("__MAX_TOKENS__", str(max_tokens)))
entry = models["providers"]["lmstudio"]["models"][0]
entry["id"] = model
entry["name"] = model
models["providers"]["lmstudio"]["baseUrl"] = "http://host.docker.internal:%s/v1" % port
settings = json.loads((src / "templates" / "settings.json.tmpl").read_text().replace("__MODEL_ID__", "placeholder"))
settings["defaultModel"] = model
out = kit / "files" / "home" / ".pi" / "agent"
(out / "models.json").write_text(json.dumps(models, indent=2) + "\n")
(out / "settings.json").write_text(json.dumps(settings, indent=2) + "\n")
PY
  if grep -R -n -E '__MODEL_ID__|__PORT__|__CONTEXT_WINDOW__|__MAX_TOKENS__' "$kit/files" >/dev/null 2>&1; then
    pi_sbx_die "rendered kit still has a placeholder"
  fi
  pi_sbx_say "rendered kit at $kit"
  if pi_sbx_sbx kit validate --offline "$kit"; then
    pi_sbx_info "sbx kit validate --offline passed"
  else
    pi_sbx_die "sbx kit validate --offline failed; the kit was not accepted"
  fi
}
