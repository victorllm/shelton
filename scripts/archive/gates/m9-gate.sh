#!/usr/bin/env bash
# Run the M9 (v1.5) connectivity/interop integration gate.
#
# The demo builds the real binary and drives one standalone chat turn with a
# scripted provider, a loopback SearXNG-compatible search endpoint and a
# Streamable HTTP MCP server:
#   - web_search calls the configured provider and returns normalized results;
#   - mcp__remote__ping is discovered and called over Streamable HTTP with a
#     configured bearer header;
#   - web_extract rejects a loopback/metadata URL before dialing (SSRF);
#   - JSONL audit omits web query strings and fetched content;
#   - schema remains v5.
#
# When the v1.4.0 tag is available, the script builds that release from source
# and verifies it can open the same profile once the new v1.5 configuration
# keys are removed, then searches, backs up and lets v1.5 restore.
set -euo pipefail

cd "$(dirname "$0")/.."

echo "==> M9 gate demo (real binary, fake provider, search + MCP HTTP, loopback)"
go test ./cmd/shelton -run '^TestM9GateDemo$' -count=1 -v -timeout 20m

if git rev-parse -q --verify refs/tags/v1.4.0 >/dev/null 2>&1; then
  echo "==> v1.4 interop (open a v1.5 profile with the tagged release)"
  tmp="$(mktemp -d "${TMPDIR:-/tmp}/shelton-m9-v14-XXXXXX")"
  trap 'rm -rf "$tmp"' EXIT
  mkdir -p "$tmp/src"
  git archive v1.4.0 | tar -x -C "$tmp/src"
  (cd "$tmp/src" && CGO_ENABLED=0 go build -buildvcs=false -trimpath -o "$tmp/shelton-v1.4" ./cmd/shelton)
  SHELTON_M9_V14_BIN="$tmp/shelton-v1.4" \
    go test ./cmd/shelton -run '^TestM9VersionInterop$' -count=1 -v -timeout 10m
else
  echo "==> v1.4 interop: SKIPPED (tag v1.4.0 not available)"
fi
