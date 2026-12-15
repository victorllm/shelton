#!/usr/bin/env bash
# Run the M12 (v1.8) durable automation integration gate.
#
# Covers schema 0006, queue lifecycle/recovery, session delete cascade, the
# read-only queue CLI and doctor schema 6. Actor-level enqueue/claim/finish and
# restart semantics are covered by the session/store component tests.
set -euo pipefail

cd "$(dirname "$0")/.."

echo "==> M12 component tests (queue store, actor lifecycle, migration)"
go test ./internal/store/sqlite -run 'TestSessionQueue|TestRecoverInterruptsPendingApprovals|TestPreviewAndDeleteSessionCascade|TestDeleteSession' -count=1 -timeout 10m
go test ./internal/session -run 'TestActorPersistsQueueLifecycle|TestActorRestoreQueuedDoesNotReenqueue' -count=1 -timeout 5m
go test ./internal/app -run 'TestSessionDeleteDryRunAndAudit|TestRuntimeBackgroundCompact|TestRuntimeRestoresDurableQueue' -count=1 -timeout 10m

echo "==> M12 gate demo (real binary queue CLI + schema 6)"
go test ./cmd/shelton -run '^TestM12GateDemo$' -count=1 -v -timeout 10m
