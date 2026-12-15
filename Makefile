SHELL := /bin/bash

GO    ?= go
GOFMT ?= gofmt
BIN   := bin/shelton
PKG   := ./cmd/shelton

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
DATE    ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)

# Soak knobs. `make soak` defaults to a short local run; the MVP gate uses
# `make soak SOAK_DURATION=72h`.
SOAK_DURATION ?= 10m
SOAK_INTERVAL ?= 5s
SOAK_WORKERS  ?= 2
SOAK_TIMEOUT  ?= 100h
SOAK_REPORT   ?= soak-report.json

LDFLAGS := -s -w \
	-X main.version=$(VERSION) \
	-X main.commit=$(COMMIT) \
	-X main.date=$(DATE)

.PHONY: all fmt fmt-check vet test test-race lint build check run clean mvp-demo m3-gate m4-gate m6-gate m7-gate m8-gate m9-gate m10-gate m11-gate m12-gate m13-gate m14-gate m15-gate soak release release-sign release-smoke deploy-smoke upgrade-smoke docker

all: check

fmt:
	$(GO) fmt ./...

fmt-check:
	@files="$$($(GOFMT) -l .)"; \
	if [ -n "$$files" ]; then \
		echo "gofmt required for:"; \
		echo "$$files"; \
		exit 1; \
	fi

vet:
	$(GO) vet ./...

test:
	$(GO) test ./...

test-race:
	$(GO) test -race ./...

lint:
	@if command -v staticcheck >/dev/null 2>&1; then \
		staticcheck ./...; \
	else \
		echo "staticcheck not installed; skipping"; \
	fi

build:
	@mkdir -p bin
	CGO_ENABLED=0 $(GO) build -buildvcs=false -trimpath -ldflags "$(LDFLAGS)" -o $(BIN) $(PKG)

check: fmt-check vet test test-race build

mvp-demo:
	bash scripts/mvp-demo.sh

m3-gate:
	bash scripts/m3-gate.sh

m4-gate:
	bash scripts/m4-gate.sh

m6-gate:
	bash scripts/m6-gate.sh

m7-gate:
	bash scripts/m7-gate.sh

m8-gate:
	bash scripts/m8-gate.sh

m9-gate:
	bash scripts/m9-gate.sh

m10-gate:
	bash scripts/m10-gate.sh

m11-gate:
	bash scripts/m11-gate.sh

m12-gate:
	bash scripts/m12-gate.sh

m13-gate:
	bash scripts/m13-gate.sh

m14-gate:
	bash scripts/m14-gate.sh

m15-gate:
	bash scripts/m15-gate.sh

m17-gate:
	bash scripts/m17-gate.sh

v117-gate:
	bash scripts/v117-gate.sh

v118-gate:
	bash scripts/v118-gate.sh

gate:
	bash scripts/gate.sh

gate-full:
	bash scripts/gate-full.sh

release:
	bash scripts/release.sh --version "$(VERSION)" --commit "$(COMMIT)" --date "$(DATE)"

release-sign:
	bash scripts/release.sh --version "$(VERSION)" --commit "$(COMMIT)" --date "$(DATE)" --sign

release-smoke:
	$(GO) test ./cmd/shelton -run '^TestReleaseSmoke$$' -count=1 -v

deploy-smoke:
	bash scripts/deploy-smoke.sh

upgrade-smoke:
	bash scripts/upgrade-smoke.sh

RELEASE_IMAGE ?= shelton

docker:
	docker build --build-arg "VERSION=$(VERSION)" --build-arg "COMMIT=$(COMMIT)" \
		--build-arg "DATE=$(DATE)" -t "$(RELEASE_IMAGE):$(VERSION)" -f Dockerfile .

soak:
	SOAK_DURATION="$(SOAK_DURATION)" SOAK_INTERVAL="$(SOAK_INTERVAL)" \
	SOAK_WORKERS="$(SOAK_WORKERS)" SOAK_TIMEOUT="$(SOAK_TIMEOUT)" \
	SOAK_REPORT="$(SOAK_REPORT)" bash scripts/soak.sh

run:
	$(GO) run $(PKG)

clean:
	rm -rf bin
