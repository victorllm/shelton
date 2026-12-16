#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
if grep -nE 'metadata\.hermes|allowed-tools' internal/skill/skill.go internal/skill/manager.go; then
  echo "core skill package contains compatibility fields" >&2
  exit 1
fi
if grep -nE 'metadata\.hermes|allowed-tools' internal/skill/importer/normalize.go >/dev/null; then :; else
  echo "importer normalization missing" >&2
  exit 1
fi
session_sql=$(grep -RInE '(FROM|JOIN|INTO|UPDATE|DELETE FROM)[[:space:]]+(sessions|session_bindings)\b|active_session_id' internal cmd --include='*.go' \
  | grep -v '^internal/store/sqlite/' | grep -v '_test.go' \
  | grep -vE '^[^:]+:[0-9]+:[[:space:]]*//' || true)
if [[ -n "$session_sql" ]]; then
  printf '%s\n' "$session_sql" >&2
  echo "session segment/binding SQL escaped internal/store/sqlite" >&2
  exit 1
fi
if grep -nE '\b(SessionID|ActiveSessionID|ConversationID|ParentSessionID)\b' internal/contract/session.go internal/contract/command.go >/dev/null; then
  grep -nE '\b(SessionID|ActiveSessionID|ConversationID|ParentSessionID)\b' internal/contract/session.go internal/contract/command.go >&2
  echo "contract session/command types expose legacy segment or binding fields" >&2
  exit 1
fi
if grep -RInE '^[[:space:]]*"shelton/internal/app"' internal/app --include='*.go' \
  | grep -vE '^internal/app/[^/]+\.go:' >/dev/null; then
  echo "internal/app subpackages must not import internal/app" >&2
  grep -RInE '^[[:space:]]*"shelton/internal/app"' internal/app --include='*.go' \
    | grep -vE '^internal/app/[^/]+\.go:' >&2
  exit 1
fi
go run ./scripts/check-deps.go
if ! grep -RInE '^[[:space:]]*"shelton/internal/localapi"' internal/app/kernel internal/app/localplane internal/app/chatrt internal/app/gatewaycp internal/app/agentops --include='*.go' >/dev/null 2>&1; then :; else echo "core subpackage imports localapi" >&2; exit 1; fi
echo "check-boundaries: PASS"
