#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname -- "${BASH_SOURCE[0]}")/.."

echo "==> M17 session lifecycle store tests"
go test ./internal/store/sqlite -run 'Test(Archive|Resume|Fork)' -count=1 -timeout 10m

echo "==> M17 runtime lifecycle tests"
go test ./internal/app -run 'TestRuntime(SessionLifecycle|ForkAndArchive)' -count=1 -timeout 10m

echo "==> M17 local API/dashboard tests"
go test ./internal/localapi ./internal/dashboard -count=1 -timeout 10m

echo "==> M17 migration/schema"
go test ./internal/store/sqlite -run 'TestMigrate|TestSchema|TestOpen' -count=1 -timeout 10m

echo "==> M17 build"
CGO_ENABLED=0 go build -o bin/shelton ./cmd/shelton
./bin/shelton version

echo "m17-gate: PASS"
