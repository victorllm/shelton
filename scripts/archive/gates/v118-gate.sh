#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
GO=${GO:-go}
echo "==> tool snapshots"
$GO test ./internal/tool ./internal/app -run 'TestToolSnapshot|TestRuntimePublishes|TestSessionBindsSnapshot' -count=1
echo "==> MCP reload"
$GO test ./internal/mcp -run 'TestManagerReload' -count=1
echo "==> skill importer and hub"
$GO test ./internal/skill/... -count=1
echo "==> contract and ACP"
$GO test ./internal/localapi ./internal/acp -count=1
$GO test ./cmd/shelton -run 'TestACPStdioBridgeEndToEnd|TestACPMultiEntrySessionLifecycleEndToEnd' -count=1
echo "v118-gate: PASS"
