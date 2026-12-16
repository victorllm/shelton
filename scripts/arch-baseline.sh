#!/usr/bin/env bash
# Print architecture baseline counters used by the v1.35 migration plan.
set -euo pipefail
cd "$(dirname "$0")/.."

runtime_core=internal/app/runtime_core.go
if [[ -f "$runtime_core" ]]; then
  lines=$(wc -l <"$runtime_core")
  methods=$(grep -cE '^func \(r \*Runtime\)' "$runtime_core" || true)
else
  lines=0
  methods=0
fi

sqlite_imports=$(grep -RIl 'shelton/internal/store/sqlite' internal/app --include='*.go' \
  --exclude='*_test.go' | xargs -r -n1 dirname | sort -u | wc -l || true)
runner_sites=$(grep -RIn 'agent\.NewRunner(' internal cmd --include='*.go' --exclude='*_test.go' | wc -l || true)
broker_calls=$(grep -RIn '\.Request(ctx, approval\.Request' internal/tool internal/mcp --include='*.go' --exclude='*_test.go' | wc -l || true)

printf 'runtime_core_lines=%s\n' "$lines"
printf 'runtime_core_methods=%s\n' "$methods"
printf 'app_subpackages_importing_sqlite=%s\n' "$sqlite_imports"
printf 'agent_new_runner_sites=%s\n' "$runner_sites"
printf 'tool_local_approval_requests=%s\n' "$broker_calls"
