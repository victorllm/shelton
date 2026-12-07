#!/usr/bin/env bash
# Run the M13 (v1.9) security governance integration gate.
set -euo pipefail
cd "$(dirname "$0")/.."

echo "==> M13 component tests (approval policy, audit query, encrypted backup)"
go test ./internal/approval -run 'TestPolicy|TestSessionGrantPersistsAcrossBrokers' -count=1 -timeout 5m
go test ./internal/store/sqlite -run 'TestQueryAudit|TestRecoverInterruptsPendingApprovals' -count=1 -timeout 5m
go test ./internal/app -run 'TestEncryptedBackupAndRestore|TestSessionExportWritesConversation|TestFileSessionGrantStorePersistsHashes' -count=1 -timeout 10m

echo "==> M13 gate demo (audit CLI, age backup/restore, doctor security)"
go test ./cmd/shelton -run '^TestM13GateDemo$' -count=1 -v -timeout 10m
