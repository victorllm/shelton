#!/usr/bin/env bash
# Run the M11 (v1.7) multimodal attachment integration gate.
#
# The demo builds the real binary and sends a PNG through the CLI to a fake
# vision provider, verifies a non-vision profile rejects the image before any
# provider call, and checks the profile attachment store.
set -euo pipefail

cd "$(dirname "$0")/.."

echo "==> M11 component tests (attachment, gateway, local API, ACP)"
go test ./internal/attachment ./internal/agent -run 'TestStore|TestRunnerVision|TestRunnerNonVision' -count=1 -timeout 5m
go test ./internal/gateway -run 'TestPrepareInboundContent' -count=1 -timeout 5m
go test ./internal/localapi -run 'TestAttachmentUploadAndContentSubmit' -count=1 -timeout 5m
go test ./internal/acp -run 'TestParsePromptParamsAcceptImages|TestInitializeContract' -count=1 -timeout 5m

echo "==> M11 gate demo (real binary, fake vision provider, CLI image)"
go test ./cmd/shelton -run '^TestM11GateDemo$' -count=1 -v -timeout 10m

if git rev-parse -q --verify refs/tags/v1.6.0 >/dev/null 2>&1; then
  echo "==> v1.6 interop (open a v1.7 profile with the tagged release)"
  tmp="$(mktemp -d "${TMPDIR:-/tmp}/shelton-m11-v16-XXXXXX")"
  trap 'rm -rf "$tmp"' EXIT
  mkdir -p "$tmp/src"
  git archive v1.6.0 | tar -x -C "$tmp/src"
  (cd "$tmp/src" && CGO_ENABLED=0 go build -buildvcs=false -trimpath -o "$tmp/shelton-v1.6" ./cmd/shelton)
  SHELTON_M11_V16_BIN="$tmp/shelton-v1.6" \
    go test ./cmd/shelton -run '^TestM11VersionInterop$' -count=1 -v -timeout 10m
else
  echo "==> v1.6 interop: SKIPPED (tag v1.6.0 not available)"
fi
