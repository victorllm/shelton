#!/usr/bin/env bash
# Run the opt-in M2 soak: a real `shelton serve` process serving continuous
# conversations from several local API clients while a cron job ticks and the
# harness samples RSS, threads, file descriptors, database/WAL size and
# /healthz. Overrides:
#
#   SOAK_DURATION   total run time (default 72h; use e.g. 10m for a smoke run)
#   SOAK_INTERVAL   pause between a worker's turns (default 5s)
#   SOAK_WORKERS    concurrent local API sessions, 1-16 (default 2)
#   SOAK_TIMEOUT    `go test` timeout (default 100h)
#   SOAK_REPORT     JSON report path (default soak-report-<UTC>.json)
#
# The test writes nothing outside its temporary SHELTON_HOME and the report
# path. It needs no real provider or Telegram token.
set -euo pipefail

cd "$(dirname "$0")/.."

: "${SOAK_DURATION:=72h}"
: "${SOAK_INTERVAL:=5s}"
: "${SOAK_WORKERS:=2}"
: "${SOAK_TIMEOUT:=100h}"
: "${SOAK_REPORT:=soak-report-$(date -u +%Y%m%dT%H%M%SZ).json}"

export SHELTON_SOAK_DURATION="$SOAK_DURATION"
export SHELTON_SOAK_INTERVAL="$SOAK_INTERVAL"
export SHELTON_SOAK_WORKERS="$SOAK_WORKERS"
export SHELTON_SOAK_REPORT="$SOAK_REPORT"

echo "==> soak: duration=$SOAK_DURATION interval=$SOAK_INTERVAL workers=$SOAK_WORKERS"
echo "==> report: $SOAK_REPORT"

exec go test ./cmd/shelton -run '^TestM2ServeSoak$' -count=1 -v -timeout "$SOAK_TIMEOUT"
