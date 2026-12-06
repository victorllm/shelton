#!/usr/bin/env bash
# Run the M8 (v1.4) integration gate.
#
# The demo builds the real binary and drives one resident serve process over
# loopback TCP, with a scripted provider and the webhook gateway:
#   - read-only session list/search/show while serve holds the profile lock;
#   - attach --resume and the shared /model, /skills reload, /memory commands;
#   - /model persistence across a serve restart;
#   - external group chats rejecting content-bearing commands, private chats
#     passing;
#   - online delete dry-run, subscriber conflict, cascade and a fresh session;
#   - gateway event SSE authentication, replay, follow, reset and a redacted
#     projection;
#   - deterministic conversation titles in list/show and the Dashboard;
#   - zero migration: schema still v5.
#
# When the v1.3.0 tag is available, the script builds that release from source
# and verifies it can open a v1.4 profile, search its messages and back it up,
# before the current binary restores the archive.
set -euo pipefail

cd "$(dirname "$0")/.."

echo "==> M8 gate demo (real binary, fake provider, webhook gateway, loopback TCP)"
go test ./cmd/shelton -run '^TestM8GateDemo$' -count=1 -v -timeout 20m

if git rev-parse -q --verify refs/tags/v1.3.0 >/dev/null 2>&1; then
  echo "==> v1.3 interop (open a v1.4 profile with the tagged release)"
  tmp="$(mktemp -d "${TMPDIR:-/tmp}/shelton-m8-v13-XXXXXX")"
  trap 'rm -rf "$tmp"' EXIT
  mkdir -p "$tmp/src"
  git archive v1.3.0 | tar -x -C "$tmp/src"
  (cd "$tmp/src" && CGO_ENABLED=0 go build -buildvcs=false -trimpath -o "$tmp/shelton-v1.3" ./cmd/shelton)
  SHELTON_M8_V13_BIN="$tmp/shelton-v1.3" \
    go test ./cmd/shelton -run '^TestM8VersionInterop$' -count=1 -v -timeout 10m
else
  echo "==> v1.3 interop: SKIPPED (tag v1.3.0 not available)"
fi
