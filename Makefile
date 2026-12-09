SHELL := /bin/sh
# Tests that sign certificates need nebula-cert and skip without it. Fall back to the pinned copy that
# `fleet init` / `fleet join` install, appended so a nebula-cert already on PATH still wins.
ifneq ($(wildcard /usr/local/libexec/fleet/nebula-cert),)
export PATH := $(PATH):/usr/local/libexec/fleet
endif
DEADCODE := $(or $(shell command -v deadcode 2>/dev/null),$(shell go env GOPATH)/bin/deadcode)
COMMIT := $(shell git rev-parse --short=7 HEAD 2>/dev/null || echo dev)
BUILT_AT := $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -s -w -X github.com/bdatdo0601/fleet/internal/version.Commit=$(COMMIT) -X github.com/bdatdo0601/fleet/internal/version.BuiltAt=$(BUILT_AT)

.PHONY: fmt lint test build-release-check check build install-hooks web-install web-build web-lint web-test web-fmt

web-install:
	@if [ ! -f web/node_modules/.fleet-install-stamp ] || [ web/package-lock.json -nt web/node_modules/.fleet-install-stamp ]; then \
		npm --prefix web ci && touch web/node_modules/.fleet-install-stamp; \
	fi

web-build: web-install
	npm --prefix web run build
	touch internal/server/web/dist/.gitkeep

web-fmt: web-install
	npm --prefix web run format

web-lint: web-install
	npm --prefix web run lint
	node web/tools/check-file-lines.mjs
	npm --prefix web run typecheck

web-test: web-install
	npm --prefix web run test

fmt: web-fmt
	golangci-lint fmt ./...
	cd mobile/nebulanet && golangci-lint fmt --config ../../.golangci.yml ./...

lint: web-build
	@diff=$$(golangci-lint fmt --diff ./...); if [ -n "$$diff" ]; then echo "$$diff"; echo "Run 'make fmt' to fix formatting."; exit 1; fi
	go vet ./...
	@diff=$$(go fix -diff ./...); if [ -n "$$diff" ]; then echo "$$diff"; echo "Run 'go fix ./...' to apply fixes."; exit 1; fi
	golangci-lint run ./...
	@cd mobile/nebulanet && diff=$$(golangci-lint fmt --config ../../.golangci.yml --diff ./...); if [ -n "$$diff" ]; then echo "$$diff"; echo "Run 'make fmt' to fix formatting."; exit 1; fi
	cd mobile/nebulanet && go vet ./...
	@cd mobile/nebulanet && diff=$$(go fix -diff ./...); if [ -n "$$diff" ]; then echo "$$diff"; echo "Run 'go fix ./...' in mobile/nebulanet to apply fixes."; exit 1; fi
	cd mobile/nebulanet && golangci-lint run --config ../../.golangci.yml ./...
	@dc=$$("$(DEADCODE)" ./cmd/fleet ./cmd/release-sign); if [ -n "$$dc" ]; then echo "$$dc"; echo "Remove unreachable functions reported by deadcode."; exit 1; fi
	$(MAKE) web-lint
	@if command -v shellcheck >/dev/null 2>&1; then \
		shellcheck shell/gauth.zsh bin/ssh-harden .githooks/pre-commit .githooks/pre-push .githooks/_common.sh specs/tla/run.sh specs/tla/run-per-property.sh; \
	fi

test: web-build
	go test -race -count=1 -timeout 300s ./...
	cd mobile/nebulanet && go test -race -count=1 -timeout 300s ./...
	$(MAKE) web-test

build-release-check: web-build
	@set -eu; \
	out=$$(mktemp -d); trap 'rm -rf "$$out"' EXIT; \
	seq=$$(git show -s --format=%ct HEAD 2>/dev/null || echo 0); \
	ldflags="$(LDFLAGS) -X github.com/bdatdo0601/fleet/internal/version.ReleaseSeq=$$seq"; \
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags "$$ldflags" -o "$$out/fleet-darwin-arm64" ./cmd/fleet & p1=$$!; \
	CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build -trimpath -ldflags "$$ldflags" -o "$$out/fleet-darwin-amd64" ./cmd/fleet & p2=$$!; \
	CGO_ENABLED=0 go build -trimpath -o "$$out/release-sign" ./cmd/release-sign & p3=$$!; \
	wait "$$p1"; wait "$$p2"; wait "$$p3"; \
	if [ "$$(go env GOOS)" = "darwin" ]; then \
		"$$out/fleet-darwin-$$(go env GOARCH)" version >/dev/null; \
	fi

check: lint test build-release-check

build: web-build
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o fleet ./cmd/fleet

install-hooks:
	git config core.hooksPath .githooks
	chmod +x .githooks/pre-commit .githooks/pre-push
