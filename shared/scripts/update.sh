#!/usr/bin/env bash
# shellcheck shell=bash
# Record a new pi-image index digest. Host network only. Does not start a sandbox.
set -euo pipefail

pi_sbx_cmd_update() {
  pi_sbx_require_setup
  pi_sbx_need python3
  pi_sbx_need curl
  local digest
  digest=$(python3 - <<'PY'
import json, urllib.request
repo = "sbx/pi-image"
auth = urllib.request.urlopen(
    "https://auth.docker.io/token?service=registry.docker.io&scope=repository:%s:pull" % repo,
    timeout=30,
)
token = json.load(auth)["token"]
req = urllib.request.Request(
    "https://registry-1.docker.io/v2/%s/manifests/latest" % repo,
    headers={
        "Authorization": "Bearer " + token,
        "Accept": "application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json",
    },
    method="HEAD",
)
with urllib.request.urlopen(req, timeout=30) as res:
    got = res.headers["Docker-Content-Digest"].strip()
if not got.startswith("sha256:") or len(got) != 7 + 64:
    raise SystemExit("registry did not return an index digest")
print(got)
PY
)
  printf '%s\n' "$digest" > "$PI_SBX_HOME/image.digest"
  rm -f "$(pi_sbx_stamp_file)"
  pi_sbx_say "recorded $digest"
  pi_sbx_info "This replaces the digest used for new sandboxes. Sandboxes that already exist keep the image they were created with."
  pi_sbx_info "The verify stamp was removed. pi-sbx run will refuse to start pi until: pi-sbx verify"
  pi_sbx_info "The digest committed in templates/pi/image.digest was not changed."
}
