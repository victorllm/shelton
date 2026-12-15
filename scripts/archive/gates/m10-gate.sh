#!/usr/bin/env bash
# Run the M10 (v1.6) model/context resilience integration gate.
#
# The demo builds the real binary and drives one standalone chat turn through
# a scripted OpenAI-compatible endpoint:
#   - a 500 before visible output is retried on the same provider;
#   - model.metadata overrides context/output and doctor reports the source;
#   - schema remains v5.
#
# When the v1.5.0 tag is available, the script builds that release from source
# and verifies it can open the same profile once the new v1.6 configuration
# keys are removed, then searches and backs up before v1.6 restores.
set -euo pipefail

cd "$(dirname "$0")/.."

echo "==> M10 gate demo (real binary, fake provider, metadata + retry)"
go test ./cmd/shelton -run '^TestM10GateDemo$' -count=1 -v -timeout 10m

if git rev-parse -q --verify refs/tags/v1.5.0 >/dev/null 2>&1; then
  echo "==> v1.5 interop (open a v1.6 profile with the tagged release)"
  tmp="$(mktemp -d "${TMPDIR:-/tmp}/shelton-m10-v15-XXXXXX")"
  trap 'rm -rf "$tmp"' EXIT
  mkdir -p "$tmp/src"
  git archive v1.5.0 | tar -x -C "$tmp/src"
  (cd "$tmp/src" && CGO_ENABLED=0 go build -buildvcs=false -trimpath -o "$tmp/shelton-v1.5" ./cmd/shelton)
  SHELTON_M10_V15_BIN="$tmp/shelton-v1.5" \
    go test ./cmd/shelton -run '^TestM10VersionInterop$' -count=1 -v -timeout 10m
else
  echo "==> v1.5 interop: SKIPPED (tag v1.5.0 not available)"
fi
