#!/usr/bin/env bash
# Run the M4 performance, stability and crash-recovery gate.
#
# Covers:
#   - cold start, idle RSS and 100 resident sessions (design target < 80 MB),
#   - eight parallel tool calls in one turn,
#   - provider-wide outage and recovery,
#   - gateway callback network outage and recovery,
#   - database corruption, doctor/serve fail-closed behaviour and restore,
#   - SQLITE_FULL writes, corrupt-database preservation and append latency,
#   - SIGKILL recovery (existing crash test),
#   - a short soak with memory/thread/FD/goroutine bounds.
#
# The real-binary tests are opt-in via SHELTON_M4_GATE; make check stays fast.
set -euo pipefail

cd "$(dirname "$0")/.."

export SHELTON_M4_GATE=1
if [[ -z "${GOCACHE:-}" && -d /tmp ]]; then
  export GOCACHE=/tmp/shelton-go-cache
fi

echo "==> M4 performance and fault drills (real binary, loopback provider)"
go test ./cmd/shelton -run '^TestM4' -count=1 -v -timeout 15m

echo "==> M4 SIGKILL recovery drill"
go test ./cmd/shelton -run '^TestServeCrashRecoveryAfterKill9$' -count=1 -v -timeout 5m

echo "==> M4 storage fault tests"
go test ./internal/store/sqlite -run '^TestM4' -count=1 -v -timeout 5m

echo "==> M4 benchmarks"
go test ./internal/store/sqlite -run '^$' -bench '^BenchmarkM4' -benchmem -benchtime=1s -count=1
go test ./internal/ctxmgr -run '^$' -bench '^BenchmarkM4' -benchmem -benchtime=1s -count=1

echo "==> M4 short soak (${M4_SOAK_DURATION:-60s})"
SHELTON_SOAK_DURATION="${M4_SOAK_DURATION:-60s}" \
  SHELTON_SOAK_WORKERS="${M4_SOAK_WORKERS:-2}" \
  go test ./cmd/shelton -run '^TestM2ServeSoak$' -count=1 -v -timeout 30m

echo "m4-gate: PASS"
