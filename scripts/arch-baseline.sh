#!/usr/bin/env bash
# Print architecture baseline counters used by the v1.35 migration plan.
set -euo pipefail
cd "$(dirname "$0")/.."

runtime_core=internal/app/runtime.go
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
new_chat_tools_sites=$(grep -RIn 'NewChatTools(' internal/app --include='*.go' --exclude='*_test.go' | grep -v 'func NewChatTools' | wc -l || true)
policy_fallback_sites=$(grep -RIn 'policy.Evaluated' internal/tool internal/mcp --include='*.go' --exclude='*_test.go' | wc -l || true)
legacy_adapter_lines=$(wc -l < internal/localapi/localapitest/legacy.go 2>/dev/null || echo 0)
printf 'new_chat_tools_sites=%s\n' "$new_chat_tools_sites"
printf 'policy_fallback_sites=%s\n' "$policy_fallback_sites"
printf 'legacy_adapter_lines=%s\n' "$legacy_adapter_lines"
descriptor_tools=$(grep -RIn 'PolicyDescriptor()' internal/tool internal/mcp --include='*.go' --exclude='*_test.go' | wc -l || true)
approval_in_tools=$(grep -RIn 'internal/approval' internal/tool internal/mcp --include='*.go' --exclude='*_test.go' | wc -l || true)
direct_tool_execute=$(grep -RIn '\.tools\.Execute(\|\.Set\.Execute(\|registry\.Execute(' internal/app internal/agent --include='*.go' --exclude='*_test.go' | wc -l || true)
printf 'descriptor_tools=%s\n' "$descriptor_tools"
printf 'approval_in_tools=%s\n' "$approval_in_tools"
printf 'direct_tool_execute_sites=%s\n' "$direct_tool_execute"
