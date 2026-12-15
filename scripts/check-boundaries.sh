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
if ! grep -q 'runtimeSessionAdapter' internal/localapi/contract_adapters.go; then
  echo "localapi contract adapter missing" >&2
  exit 1
fi
echo "check-boundaries: PASS"
