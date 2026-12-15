#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
bash scripts/gate.sh
SHELTON_WEB_BROWSER_SMOKE=1 go test ./cmd/shelton -run 'TestWebChatBrowserSmoke|TestDashboardSinglePageBrowserSmoke|TestDashboardMobileBrowserSmoke|TestDashboardSessionLifecycleBrowserSmoke|TestDashboardModelSelectorBrowserSmoke' -count=1
echo "gate-full: PASS"
