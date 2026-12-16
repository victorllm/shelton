#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
GO=${GO:-go}
bash scripts/check-boundaries.sh
$GO run ./scripts/check-migration.go
$GO run ./scripts/check-ast.go
bash scripts/check-docs.sh
$GO test ./internal/contract ./internal/tool ./internal/app ./internal/localapi ./internal/acp ./internal/config ./internal/mcp ./internal/skill/... ./internal/observability -count=1
$GO test ./cmd/shelton -run 'TestACPStdioBridgeEndToEnd|TestACPMultiEntrySessionLifecycleEndToEnd' -count=1
echo "gate: PASS"
