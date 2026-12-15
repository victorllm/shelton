#!/usr/bin/env bash
# Run the M15 (v1.11) CLI and Paseo interaction gate.
set -euo pipefail
cd "$(dirname "$0")/.."

echo "==> M15 component tests (commands, ACP routing, status, paseo config)"
go test ./internal/command -run 'TestCommand' -count=1 -timeout 5m
go test ./internal/update -count=1 -timeout 5m
go test ./internal/acp -run 'TestPromptRejectsSlashCommandWithImage|TestAvailableCommands|TestLoad' -count=1 -timeout 5m
go test ./internal/gateway -run 'TestCommandServiceHelp' -count=1 -timeout 5m
go test ./cmd/shelton -run 'TestReadPaseo|TestPaseoSetup|TestStatusReportsDatabase' -count=1 -timeout 5m
go test ./internal/app -run 'TestLocalCommandPlaneUsesSharedCommandService' -count=1 -timeout 10m

echo "==> M15 gate demo (real serve + ACP command discovery/session/budget/status)"
go test ./cmd/shelton -run '^TestM15GateDemo$' -count=1 -v -timeout 10m

echo "==> M15 scaled soak"
SOAK_DURATION="${M15_SOAK_DURATION:-15s}" make soak
