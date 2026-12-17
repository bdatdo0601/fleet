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
NPM_CI_FLAGS ?=
GO_TEST_TIMEOUT ?= 300s

.PHONY: fmt lint lint-go test test-go build-release-check build-release-check-go check build install-hooks web-install web-build web-lint web-test web-fmt tla

web-install:
	@want=$$(cksum web/package-lock.json); \
	if [ ! -f web/node_modules/.fleet-install-stamp ] || [ "$$(cat web/node_modules/.fleet-install-stamp 2>/dev/null)" != "$$want" ]; then \
		npm --prefix web ci $(NPM_CI_FLAGS) && printf '%s\n' "$$want" > web/node_modules/.fleet-install-stamp; \
	fi

web-build: web-install
	npm --prefix web run build
	touch internal/server/web/dist/.gitkeep

web-fmt: web-install
	npm --prefix web run format

web-lint: web-install
	@set -u; \
	logdir=$$(mktemp -d); trap 'rm -rf "$$logdir"' EXIT; \
	(cd web && ./node_modules/.bin/biome check . --error-on-warnings) >"$$logdir/biome.log" 2>&1 & p1=$$!; \
	(cd web && ./node_modules/.bin/oxlint . --config .oxlintrc.json --type-aware --deny-warnings --report-unused-disable-directives) >"$$logdir/oxlint.log" 2>&1 & p2=$$!; \
	node web/tools/check-file-lines.mjs >"$$logdir/lines.log" 2>&1 & p3=$$!; \
	(cd web && ./node_modules/.bin/svelte-check --tsconfig ./tsconfig.json) >"$$logdir/svelte.log" 2>&1 & p4=$$!; \
	(cd web && ./node_modules/.bin/tsc --noEmit) >"$$logdir/tsc.log" 2>&1 & p5=$$!; \
	rc=0; \
	wait "$$p1" || rc=1; cat "$$logdir/biome.log"; \
	wait "$$p2" || rc=1; cat "$$logdir/oxlint.log"; \
	wait "$$p3" || rc=1; cat "$$logdir/lines.log"; \
	wait "$$p4" || rc=1; cat "$$logdir/svelte.log"; \
	wait "$$p5" || rc=1; cat "$$logdir/tsc.log"; \
	exit "$$rc"

web-test: web-install
	npm --prefix web run test

fmt: web-fmt
	golangci-lint fmt ./...
	cd mobile/nebulanet && golangci-lint fmt --config ../../.golangci.yml ./...

lint-go:
	@set -u; \
	logdir=$$(mktemp -d); trap 'rm -rf "$$logdir"' EXIT; \
	( \
		diff=$$(go mod tidy -diff) || { [ -n "$$diff" ] && printf '%s\n' "$$diff"; echo "Run 'go mod tidy' to tidy go.mod/go.sum."; exit 1; }; \
		if [ -n "$$diff" ]; then printf '%s\n' "$$diff"; echo "Run 'go mod tidy' to tidy go.mod/go.sum."; exit 1; fi; \
		diff=$$(golangci-lint fmt --diff ./...) || { [ -n "$$diff" ] && printf '%s\n' "$$diff"; echo "Run 'make fmt' to fix formatting."; exit 1; }; \
		if [ -n "$$diff" ]; then printf '%s\n' "$$diff"; echo "Run 'make fmt' to fix formatting."; exit 1; fi; \
		diff=$$(go fix -diff ./...) || { [ -n "$$diff" ] && printf '%s\n' "$$diff"; echo "Run 'go fix ./...' to apply fixes."; exit 1; }; \
		if [ -n "$$diff" ]; then printf '%s\n' "$$diff"; echo "Run 'go fix ./...' to apply fixes."; exit 1; fi; \
		golangci-lint run ./... \
	) >"$$logdir/go.log" 2>&1 & p1=$$!; \
	( \
		cd mobile/nebulanet || exit 1; \
		diff=$$(go mod tidy -diff) || { [ -n "$$diff" ] && printf '%s\n' "$$diff"; echo "Run 'go mod tidy' to tidy go.mod/go.sum."; exit 1; }; \
		if [ -n "$$diff" ]; then printf '%s\n' "$$diff"; echo "Run 'go mod tidy' to tidy go.mod/go.sum."; exit 1; fi; \
		diff=$$(golangci-lint fmt --config ../../.golangci.yml --diff ./...) || { [ -n "$$diff" ] && printf '%s\n' "$$diff"; echo "Run 'make fmt' to fix formatting."; exit 1; }; \
		if [ -n "$$diff" ]; then printf '%s\n' "$$diff"; echo "Run 'make fmt' to fix formatting."; exit 1; fi; \
		diff=$$(go fix -diff ./...) || { [ -n "$$diff" ] && printf '%s\n' "$$diff"; echo "Run 'go fix ./...' in mobile/nebulanet to apply fixes."; exit 1; }; \
		if [ -n "$$diff" ]; then printf '%s\n' "$$diff"; echo "Run 'go fix ./...' in mobile/nebulanet to apply fixes."; exit 1; fi; \
		golangci-lint run --config ../../.golangci.yml ./... \
	) >"$$logdir/mobile.log" 2>&1 & p2=$$!; \
	( \
		dc=$$("$(DEADCODE)" ./cmd/fleet ./cmd/release-sign) || { [ -n "$$dc" ] && printf '%s\n' "$$dc"; exit 1; }; \
		if [ -n "$$dc" ]; then printf '%s\n' "$$dc"; echo "Remove unreachable functions reported by deadcode."; exit 1; fi \
	) >"$$logdir/deadcode.log" 2>&1 & p3=$$!; \
	( \
		if command -v shellcheck >/dev/null 2>&1; then \
			sh_files="install.sh shell/gauth.zsh bin/ssh-harden .githooks/pre-commit .githooks/pre-push .githooks/_common.sh specs/tla/run.sh specs/tla/run-per-property.sh mobile/charm/scripts/build-aar.sh scripts/check-go-file-lines.sh scripts/test-go-file-lines.sh"; \
			shellcheck $$sh_files; \
		fi \
	) >"$$logdir/shellcheck.log" 2>&1 & p4=$$!; \
	(sh scripts/test-go-file-lines.sh && ./scripts/check-go-file-lines.sh) >"$$logdir/lines.log" 2>&1 & p5=$$!; \
	rc=0; \
	wait "$$p1" || rc=1; cat "$$logdir/go.log"; \
	wait "$$p2" || rc=1; cat "$$logdir/mobile.log"; \
	wait "$$p3" || rc=1; cat "$$logdir/deadcode.log"; \
	wait "$$p4" || rc=1; cat "$$logdir/shellcheck.log"; \
	wait "$$p5" || rc=1; cat "$$logdir/lines.log"; \
	exit "$$rc"

lint: web-install
	@set -u; \
	logdir=$$(mktemp -d); trap 'rm -rf "$$logdir"' EXIT; \
	$(MAKE) --no-print-directory lint-go >"$$logdir/lint-go.log" 2>&1 & p1=$$!; \
	$(MAKE) --no-print-directory web-lint >"$$logdir/web-lint.log" 2>&1 & p2=$$!; \
	rc=0; \
	wait "$$p1" || rc=1; cat "$$logdir/lint-go.log"; \
	wait "$$p2" || rc=1; cat "$$logdir/web-lint.log"; \
	exit "$$rc"

test-go:
	@set -u; \
	logdir=$$(mktemp -d); trap 'rm -rf "$$logdir"' EXIT; \
	go test -race -count=1 -timeout "$(GO_TEST_TIMEOUT)" ./... >"$$logdir/go.log" 2>&1 & p1=$$!; \
	(cd mobile/nebulanet && go test -race -count=1 -timeout "$(GO_TEST_TIMEOUT)" ./...) >"$$logdir/mobile.log" 2>&1 & p2=$$!; \
	rc=0; \
	wait "$$p1" || rc=1; cat "$$logdir/go.log"; \
	wait "$$p2" || rc=1; cat "$$logdir/mobile.log"; \
	exit "$$rc"

test: web-build web-test test-go

build-release-check-go:
	@set -u; \
	out=$$(mktemp -d); trap 'rm -rf "$$out"' EXIT; \
	seq=$$(git show -s --format=%ct HEAD 2>/dev/null || echo 0); \
	ldflags="$(LDFLAGS) -X github.com/bdatdo0601/fleet/internal/version.ReleaseSeq=$$seq"; \
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags "$$ldflags" -o "$$out/fleet-darwin-arm64" ./cmd/fleet & p1=$$!; \
	CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build -trimpath -ldflags "$$ldflags" -o "$$out/fleet-darwin-amd64" ./cmd/fleet & p2=$$!; \
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$$ldflags" -o "$$out/fleet-linux-arm64" ./cmd/fleet & p3=$$!; \
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$$ldflags" -o "$$out/fleet-linux-amd64" ./cmd/fleet & p4=$$!; \
	CGO_ENABLED=0 go build -trimpath -o "$$out/release-sign" ./cmd/release-sign & p5=$$!; \
	rc=0; \
	wait "$$p1" || rc=1; \
	wait "$$p2" || rc=1; \
	wait "$$p3" || rc=1; \
	wait "$$p4" || rc=1; \
	wait "$$p5" || rc=1; \
	if [ "$$rc" -ne 0 ]; then exit "$$rc"; fi; \
	host_os=$$(go env GOOS); \
	if [ "$$host_os" = "darwin" ] || [ "$$host_os" = "linux" ]; then \
		"$$out/fleet-$$host_os-$$(go env GOARCH)" version >/dev/null; \
	fi

build-release-check: web-build build-release-check-go

tla:
	@set -u; \
	meta=$$(mktemp -d); trap 'rm -rf "$$meta"' EXIT; \
	TLA_SHA="f2f243b0a8207e164e7291ef14d0c1fae7be9c7ff00f3b613a72fc407ac4e22a"; \
	TLA_DIR="$${HOME}/.cache/fleet-ci-tools/tla"; \
	TLA_JAR="$$TLA_DIR/tla2tools-$$TLA_SHA.jar"; \
	use_everystate=0; \
	JAVA_BIN=""; \
	if command -v everystate >/dev/null 2>&1; then \
		use_everystate=1; \
	else \
		for cand in "$${JAVA_HOME:-}/bin/java" /opt/homebrew/opt/openjdk/bin/java /opt/homebrew/opt/openjdk@*/bin/java /usr/local/opt/openjdk/bin/java /usr/local/opt/openjdk@*/bin/java "$$(command -v java 2>/dev/null || true)"; do \
			if [ -n "$$cand" ] && [ -x "$$cand" ] && "$$cand" -version >/dev/null 2>&1; then \
				JAVA_BIN="$$cand"; \
				break; \
			fi; \
		done; \
		[ -n "$$JAVA_BIN" ] || { echo "java is required to run TLC when everystate is not installed (e.g. brew install openjdk)" >&2; exit 1; }; \
		mkdir -p "$$TLA_DIR"; \
		verify_tla_sha() { \
			if command -v sha256sum >/dev/null 2>&1; then \
				echo "$$TLA_SHA  $$1" | sha256sum -c - >/dev/null; \
			elif command -v shasum >/dev/null 2>&1; then \
				echo "$$TLA_SHA  $$1" | shasum -a 256 -c - >/dev/null; \
			else \
				echo "sha256sum or shasum is required to verify tla2tools.jar" >&2; \
				return 1; \
			fi; \
		}; \
		if [ ! -f "$$TLA_JAR" ]; then \
			curl -sSfL -o "$$TLA_JAR.tmp" "https://github.com/tlaplus/tlaplus/releases/download/v1.8.0/tla2tools.jar" || { rm -f "$$TLA_JAR.tmp"; exit 1; }; \
			verify_tla_sha "$$TLA_JAR.tmp" || { rm -f "$$TLA_JAR.tmp"; echo "tla2tools.jar checksum mismatch" >&2; exit 1; }; \
			mv "$$TLA_JAR.tmp" "$$TLA_JAR"; \
		fi; \
		verify_tla_sha "$$TLA_JAR" || { echo "cached tla2tools.jar checksum mismatch" >&2; exit 1; }; \
	fi; \
	cd specs/tla || exit 1; \
	pids=""; cfgs=""; \
	for cfg in *_current*.cfg; do \
		[ -e "$$cfg" ] || continue; \
		spec=$${cfg%%_*}; \
		mkdir -p "$$meta/$$cfg"; \
		if [ "$$use_everystate" = "1" ]; then \
			everystate -workers 2 -config "$$cfg" "$$spec.tla" >"$$meta/$$cfg.log" 2>&1 & \
		else \
			"$$JAVA_BIN" -XX:+UseParallelGC -cp "$$TLA_JAR" tlc2.TLC -workers 2 -metadir "$$meta/$$cfg" -config "$$cfg" "$$spec.tla" >"$$meta/$$cfg.log" 2>&1 & \
		fi; \
		pids="$$pids $$!"; \
		cfgs="$$cfgs $$cfg"; \
	done; \
	rc=0; \
	for pid in $$pids; do \
		wait "$$pid" || rc=1; \
	done; \
	for cfg in $$cfgs; do \
		echo "=== $$cfg ==="; \
		if [ "$$rc" -ne 0 ]; then \
			cat "$$meta/$$cfg.log"; \
		else \
			grep -E "Finished|states generated|No error has been found|Error:" "$$meta/$$cfg.log" | tail -n 5 || true; \
		fi; \
	done; \
	exit "$$rc"

# Run browser tests before CPU-heavy race builds and cross-compilation.
check: web-build web-test
	@set -u; \
	logdir=$$(mktemp -d); trap 'rm -rf "$$logdir"' EXIT; \
	$(MAKE) --no-print-directory lint-go >"$$logdir/lint-go.log" 2>&1 & p1=$$!; \
	$(MAKE) --no-print-directory web-lint >"$$logdir/web-lint.log" 2>&1 & p2=$$!; \
	$(MAKE) --no-print-directory test-go >"$$logdir/test-go.log" 2>&1 & p3=$$!; \
	$(MAKE) --no-print-directory build-release-check-go >"$$logdir/build.log" 2>&1 & p4=$$!; \
	rc=0; \
	wait "$$p1" || rc=1; cat "$$logdir/lint-go.log"; \
	wait "$$p2" || rc=1; cat "$$logdir/web-lint.log"; \
	wait "$$p3" || rc=1; cat "$$logdir/test-go.log"; \
	wait "$$p4" || rc=1; cat "$$logdir/build.log"; \
	exit "$$rc"

build: web-build
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o fleet ./cmd/fleet

install-hooks:
	git config core.hooksPath .githooks
	chmod +x .githooks/pre-commit .githooks/pre-push
