#!/usr/bin/env bash
# Run the automated M2 MVP demo. It builds the real shelton binary, starts
# `shelton serve` against a scripted OpenAI-compatible endpoint, exercises the
# local API, a real tool call, a one-shot cron job and the webhook gateway, then
# verifies usage, cron history, audit logs and `shelton doctor` offline.
#
# The demo needs no network access, API key or Telegram token: every external
# HTTP endpoint is a loopback httptest server owned by the test.
set -euo pipefail

cd "$(dirname "$0")/.."

echo "==> M2 MVP demo (real binary, loopback provider/webhook)"
exec go test ./cmd/shelton -run '^TestM2MVPDemo$' -count=1 -v -timeout 10m
