#!/usr/bin/env bash
# Run the M7 (v1.3) integration gate.
#
# The demo builds the real binary and drives one resident serve process over
# loopback TCP with a scripted provider:
#   - budget warning at 80%, hard stop before tools run, CANCELED history and
#     the deterministic summary;
#   - subagent and cron runs stopping at the same turn budget;
#   - /local/metrics bearer authentication, exposition format and live counters;
#   - offline session list/search/dry-run/delete and FTS cleanup afterwards;
#   - zero migration: schema still v5.
#
# When the v1.2.2 tag is available, the script builds that release from source
# and verifies it can open a v1.3 profile, search its messages, and back it up,
# before the current binary restores the archive.
set -euo pipefail

cd "$(dirname "$0")/.."

echo "==> M7 gate demo (real binary, fake provider, loopback TCP)"
go test ./cmd/shelton -run '^TestM7GateDemo$' -count=1 -v -timeout 20m

if git rev-parse -q --verify refs/tags/v1.2.2 >/dev/null 2>&1; then
  echo "==> v1.2 interop (open a v1.3 profile with the tagged release)"
  tmp="$(mktemp -d "${TMPDIR:-/tmp}/shelton-m7-v12-XXXXXX")"
  trap 'rm -rf "$tmp"' EXIT
  mkdir -p "$tmp/src"
  git archive v1.2.2 | tar -x -C "$tmp/src"
  (cd "$tmp/src" && CGO_ENABLED=0 go build -buildvcs=false -trimpath -o "$tmp/shelton-v1.2" ./cmd/shelton)
  SHELTON_M7_V12_BIN="$tmp/shelton-v1.2" \
    go test ./cmd/shelton -run '^TestM7VersionInterop$' -count=1 -v -timeout 10m
else
  echo "==> v1.2 interop: SKIPPED (tag v1.2.2 not available)"
fi
