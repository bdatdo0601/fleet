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

.PHONY: fmt lint test build-release-check check build install-hooks

fmt:
	golangci-lint fmt ./...

lint:
	@diff=$$(golangci-lint fmt --diff ./...); if [ -n "$$diff" ]; then echo "$$diff"; echo "Run 'make fmt' to fix formatting."; exit 1; fi
	go vet ./...
	@diff=$$(go fix -diff ./...); if [ -n "$$diff" ]; then echo "$$diff"; echo "Run 'go fix ./...' to apply fixes."; exit 1; fi
	golangci-lint run ./...
	"$(DEADCODE)" ./cmd/fleet
	@if command -v node >/dev/null 2>&1; then \
		for f in internal/server/web/*.js; do \
			[ -f "$$f" ] || continue; \
			node --check "$$f" || exit 1; \
		done; \
	fi
	@if command -v shellcheck >/dev/null 2>&1; then \
		shellcheck shell/gauth.zsh bin/ssh-harden .githooks/pre-commit .githooks/pre-push .githooks/_common.sh; \
	fi

test:
	go test -race -count=1 -timeout 300s ./...
	@if command -v node >/dev/null 2>&1 && [ -f internal/server/web_test.mjs ]; then \
		node --test internal/server/web_test.mjs; \
	fi

build-release-check:
	@set -eu; \
	out=$$(mktemp -d); trap 'rm -rf "$$out"' EXIT; \
	seq=$$(git show -s --format=%ct HEAD 2>/dev/null || echo 0); \
	ldflags="$(LDFLAGS) -X github.com/bdatdo0601/fleet/internal/version.ReleaseSeq=$$seq"; \
	for arch in arm64 amd64; do \
		CGO_ENABLED=0 GOOS=darwin GOARCH="$$arch" go build -trimpath -ldflags "$$ldflags" -o "$$out/fleet-darwin-$$arch" ./cmd/fleet; \
	done; \
	if [ "$$(go env GOOS)" = "darwin" ]; then \
		"$$out/fleet-darwin-$$(go env GOARCH)" version >/dev/null; \
	fi

check: lint test build-release-check

build:
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o fleet ./cmd/fleet

install-hooks:
	git config core.hooksPath .githooks
	chmod +x .githooks/pre-commit .githooks/pre-push
