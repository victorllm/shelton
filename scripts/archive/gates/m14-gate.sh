#!/usr/bin/env bash
# Run the M14 (v1.10) observability and automation gate.
set -euo pipefail
cd "$(dirname "$0")/.."

echo "==> M14 component tests (queue, budget tree, attachment scan, metrics)"
go test ./internal/store/sqlite -run 'TestSessionQueueKeyStats' -count=1 -timeout 5m
go test ./internal/agent -run 'TestBudgetTree' -count=1 -timeout 5m
go test ./internal/approval -run 'TestAlwaysGrantPersistsAcrossBrokers' -count=1 -timeout 5m
go test ./internal/subagent -count=1 -timeout 5m
go test ./internal/attachment -run 'TestStoreRecordsScanFindings' -count=1 -timeout 5m
go test ./internal/app -run 'TestDashboardServesData|TestAuditSinkRecordsAttachment|TestMetricsRendersDurationHistograms|TestBudgetSubagent|TestFileAlways|TestProfileExportAndErase' -count=1 -timeout 10m

echo "==> M14 gate demo (real serve, scheduled turn, histogram exposition)"
go test ./cmd/shelton -run '^TestM14GateDemo$' -count=1 -v -timeout 10m

echo "==> M14 scaled soak"
SOAK_DURATION="${M14_SOAK_DURATION:-15s}" make soak
