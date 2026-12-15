#!/usr/bin/env bash
# Run the M3 integration gate.
#
# The automated demo builds the real shelton binary and covers:
#   - a Docker-backed runtime (a fake docker CLI reproduces the hardening
#     flags and exec path on hosts without a daemon),
#   - provider fallback after a 429, with cache-aware usage/cost,
#   - the dashboard shell/data API and secret redaction,
#   - an audited official skill import plus a blocked loopback import,
#   - checkpoint rollback of a terminal-written file,
#   - compaction before/after token estimates.
#
# When a real Docker CLI and daemon are available, the opt-in container
# integration test also runs. Otherwise the release gate is reported as
# skipped; the demo still exercises the shipped Docker backend wiring.
set -euo pipefail

cd "$(dirname "$0")/.."

echo "==> M3 integration demo (real binary, loopback providers, fake docker)"
go test ./cmd/shelton -run '^TestM3(GateDemo|CompactionTokenEstimate)$' -count=1 -v -timeout 15m

if command -v docker >/dev/null 2>&1 && docker info >/dev/null 2>&1; then
  echo "==> M3 real Docker backend integration"
  go test ./internal/env/docker -run '^TestDockerEnvironmentIntegration$' -count=1 -v -timeout 10m
else
  echo "==> M3 real Docker backend integration: SKIPPED (docker CLI/daemon unavailable)"
  echo "    Release gate: run this script on a host with Docker to execute the container test."
fi
