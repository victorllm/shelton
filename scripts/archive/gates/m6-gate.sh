#!/usr/bin/env bash
# Run the M6 (v1.2) integration gate.
#
# The demo builds the real binary and drives one resident serve process with a
# scripted provider:
#   - ACP initialize/session-new guard rails, multi-turn history, a terminal
#     tool with editor approval, cancel and security rejects;
#   - the web chat Local API surface (/health, /commands and SSE);
#   - the gateway event cursor projection;
#   - session LRU capacity eviction and history reopen from SQLite;
#   - zero migration: doctor, backup/restore, schema still v5.
#
# When the v1.1.0 tag is available, the script builds that release from source
# and verifies it can open and search a profile created by the current binary.
# Otherwise the interop check is reported as skipped.
set -euo pipefail

cd "$(dirname "$0")/.."

echo "==> M6 gate demo (real binary, fake provider, Unix socket)"
go test ./cmd/shelton -run '^TestM6GateDemo$' -count=1 -v -timeout 20m

if git rev-parse -q --verify refs/tags/v1.1.0 >/dev/null 2>&1; then
  echo "==> v1.1 interop (open a v1.2 profile with the tagged release)"
  tmp="$(mktemp -d "${TMPDIR:-/tmp}/shelton-m6-v11-XXXXXX")"
  trap 'rm -rf "$tmp"' EXIT
  mkdir -p "$tmp/src"
  git archive v1.1.0 | tar -x -C "$tmp/src"
  (cd "$tmp/src" && CGO_ENABLED=0 go build -buildvcs=false -trimpath -o "$tmp/shelton-v1.1" ./cmd/shelton)
  SHELTON_M6_V11_BIN="$tmp/shelton-v1.1" \
    go test ./cmd/shelton -run '^TestM6VersionInterop$' -count=1 -v -timeout 10m
else
  echo "==> v1.1 interop: SKIPPED (tag v1.1.0 not available)"
fi
