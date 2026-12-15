#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
GO=${GO:-go}
echo "==> contract tests"
$GO test ./internal/contract ./internal/app -run 'TestContract|TestLocalAPIContract|TestResumeAndFork|TestModelCatalog' -count=1
echo "==> adapter tests"
$GO test ./internal/localapi ./internal/acp ./internal/config -count=1
echo "==> ACP end-to-end"
$GO test ./cmd/shelton -run 'TestACPStdioBridgeEndToEnd|TestACPMultiEntrySessionLifecycleEndToEnd' -count=1
echo "v117-gate: PASS"
