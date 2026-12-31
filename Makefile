GO ?= go
BIN ?= bin
OGEN_VERSION ?= v1.27.0
GOLANGCI_LINT_VERSION ?= v2.15.0
GOVULNCHECK_VERSION ?= v1.10.0

# The spec pins the latest Go 1.27.x patch. Auto lets Go fetch the patched
# toolchain when the system Go is older; the developer environment may set
# GOTOOLCHAIN=local, so make overrides it for every recipe.
export GOTOOLCHAIN := auto

# Go 1.26+ hashes main-module files through an on-disk module index, and on
# go1.27.x that index intermittently serves stale file identities (an
# mtime+size pair recorded before an edit), so `go test` can report a dirty
# package as (cached). goindex=0 hashes file contents directly again; the
# re-read cost is negligible for this tree. Upstream: golang/go#83477.
export GODEBUG := goindex=0

BINARIES := artemisd artemis artemis-relay
PACKAGES := ./cmd/... ./internal/... ./protocol/... ./sdk/... ./examples/...

VERSION_PKG := github.com/ijkzen/artemis/internal/version
# VERSION is linked into every binary as version.Version. version.AtLeast
# strips "-"/"+" suffixes and parses the x.y.z core before them (handshake
# check), so non-tag builds keep a 0.0.0 core (0.0.0-dev+<describe>) and an
# exact x.y.z tag drops its leading v. VERSION_CORE feeds Info.plist.
# define keeps parens out of $(shell ...)'s literal-paren parser.
define artemis_version
v=$$(git describe --tags --exact-match 2>/dev/null | sed -n -E -e 's/^v//' -e 's/^([0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.+-]+)?)$$/\1/p'); if [ -n "$$v" ]; then printf '%s' "$$v"; else printf '0.0.0-dev+%s' "$$(git describe --always --dirty 2>/dev/null || echo unknown)"; fi
endef
VERSION ?= $(shell $(artemis_version))
VERSION_CORE = $(firstword $(subst -, ,$(subst +, ,$(VERSION))))
BUILD_LDFLAGS = -X $(VERSION_PKG).Version=$(VERSION)

# BUILD_NUMBER is the monotonic integer CFBundleVersion derived from VERSION_CORE.
define artemis_build_number
v='$(VERSION_CORE)'; major=$${v%%.*}; rest=$${v#*.}; minor=$${rest%%.*}; patch=$${rest#*.}; case "$$major" in ''|*[!0-9]*) major=0;; esac; case "$$minor" in ''|*[!0-9]*) minor=0;; esac; case "$$patch" in ''|*[!0-9]*) patch=0;; esac; printf '%s' "$$((major*10000+minor*100+patch))"
endef
BUILD_NUMBER ?= $(shell $(artemis_build_number))

# UPDATE_PUBLIC_KEY (base64 Ed25519) turns a make app bundle into a release
# bundle that enables mygo.Updater and verifies artemis-release.json. Plain
# dev `make app` leaves it empty, so dev bundles never auto-update. MyGo's
# packageUpdateFeed only satisfies mygo.Updater.Enabled; the actual feed is
# served by mygoDesktopUpdateSource via SetSource.
UPDATE_PUBLIC_KEY ?=
CODESIGN_IDENTITY ?= -
APP_UPDATE_LDFLAGS = $(if $(UPDATE_PUBLIC_KEY),-X github.com/egoist/mygo.production=1 -X github.com/egoist/mygo.packageVersion=$(VERSION) -X github.com/egoist/mygo.packageUpdateFeed=https://github.com/ijkzen/artemis/releases/latest/download/update-darwin-arm64.json -X github.com/egoist/mygo.packageUpdateKey=$(UPDATE_PUBLIC_KEY) -X github.com/ijkzen/artemis/internal/update.publicKeyB64=$(UPDATE_PUBLIC_KEY),)
# APP_LDFLAGS strips Mach-O symbol tables and DWARF (-s -w) from shipped
# bundle binaries; Go's pclntab remains, so stack traces keep symbols/lines.
APP_LDFLAGS = -s -w $(BUILD_LDFLAGS) $(APP_UPDATE_LDFLAGS)

GO_FILES := $(shell find . -name '*.go' \
	-not -path './prototype/*' \
	-not -path './bin/*' \
	-not -path './dist/*')

# announce names the target at the start of its recipe. `make check` runs its
# targets in parallel, so the last printed name is the job a stalled gate is
# waiting on.
announce = @printf '== %s ==\n' '$@'

.PHONY: all gen gen-check fmt fmt-check vet lint test test-fast bench test-e2e test-i18n mygo-i18n-check designlint snapshot-check check check-deps build app run licenses vulncheck clean

all: check

gen:
	$(GO) run github.com/ogen-go/ogen/cmd/ogen@$(OGEN_VERSION) \
		-target protocol -package protocol -clean api/openapi.yaml

# Generate into a temporary directory and compare only the oas_*.go files, so
# hand-written files in protocol/ (version constants, ID validation, decoder)
# and uncommitted work do not trip the drift check.
gen-check:
	$(announce)
	@tmp=$$(mktemp -d); \
	trap 'rm -rf "$$tmp"' EXIT; \
	$(GO) run github.com/ogen-go/ogen/cmd/ogen@$(OGEN_VERSION) \
		-target "$$tmp" -package protocol api/openapi.yaml >/dev/null; \
	for generated in "$$tmp"/oas_*.go; do \
		name=$$(basename "$$generated"); \
		if ! diff -u "protocol/$$name" "$$generated"; then \
			echo "generated code is stale: protocol/$$name; run make gen" >&2; \
			exit 1; \
		fi; \
	done; \
	for tracked in protocol/oas_*.go; do \
		name=$$(basename "$$tracked"); \
		if [ ! -f "$$tmp/$$name" ]; then \
			echo "stale generated file: $$tracked; run make gen" >&2; \
			exit 1; \
		fi; \
	done

fmt:
	gofmt -w $(GO_FILES)

fmt-check:
	$(announce)
	@files="$$(gofmt -l $(GO_FILES))"; \
	if [ -n "$$files" ]; then \
		echo "gofmt required:"; \
		echo "$$files"; \
		exit 1; \
	fi

# vet runs go vet and MyGo's native UI lifetime analysis through the CLI the
# module pins as a tool (go.mod's tool directive), so every machine checks
# with the same MyGo version.
vet:
	$(announce)
	$(GO) tool mygo vet

lint: vet
	$(announce)
	$(GO) run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION) run $(PACKAGES)

# test-i18n is the UI text guard (DESIGN.md §10.4): every
# user-visible literal in the desktop and mobile shells must go through the
# shared catalog, every msg key must exist, and the locales must stay in
# sync. It also runs MyGo's catalog checker over the flattened catalogs. It
# runs inside test as well; it is its own target so a UI change can run just
# it.
test-i18n:
	$(announce)
	$(GO) test -count=1 ./internal/clienttext
	@$(MAKE) --no-print-directory mygo-i18n-check

# mygo-i18n-check runs MyGo's catalog checker (ICU syntax, placeholder
# parity, plural categories) over a flattened copy of the client catalogs;
# scripts/checki18n explains why the keys are flattened.
mygo-i18n-check:
	$(announce)
	$(GO) run ./scripts/checki18n

# test-e2e builds the desktop and mobile clients with MyGo's Automation
# plugin and drives their running windows over the socket MYGO_AUTOMATION
# names: the real startup, connection, and feature flows of both shells
# (mobile runs in a phone-sized macOS window against standalone artemisd
# daemons it pairs with over real links, phone or tablet window size), with
# the agent loop scripted over a loopback model stub. It needs a macOS
# desktop session (pbpaste, native menu paths and window chrome are macOS
# specific), so it stays out of check and CI. E2E_PARALLEL caps how many
# real windows and daemons run at once.
E2E_PARALLEL ?= 4
test-e2e:
	$(announce)
	@test "$$($(GO) env GOOS)" = darwin || { echo "test-e2e currently requires macOS" >&2; exit 1; }
	CGO_ENABLED=0 $(GO) test -tags e2e -count=1 -parallel $(E2E_PARALLEL) -timeout 30m ./e2e

test: test-i18n
	$(GO) test -race -shuffle=on -count=1 -timeout 30m $(PACKAGES)

# test-fast runs the same packages and tests as test, with the same race
# detector, but splits the suites that are wall-clock bound into shard
# processes and leaves the Go test cache on (no -count, no -shuffle), so an
# unchanged package returns from the cache. It is the gate check uses. CI tag
# pushes and manual full runs use scripts/test-fast.sh with the exact same
# fresh, shuffled, -race flags as `make test-fresh` (and bounded SHARD_JOBS).
# Ordinary branch pushes and PRs use the sharded non-race Ubuntu gate in ci.yml.
# TEST_SHARDED lists every suite whose isolated fresh run exceeds ~15s
# (measured under -race), split into enough shards that each shard's serial
# chain is short on both developer machines and 4-vCPU CI runners.
# SHARD_JOBS caps concurrently running `go test` processes across all shards
# and remaining packages (scripts/test-fast.sh defaults to min(8, CPUs)).
TEST_SHARDED ?= ./internal/ui:8 ./internal/mobileui:6 ./internal/daemon:4 ./internal/state:4 ./sdk/server:2 ./internal/agent:8
# SHARD_JOBS defaults to 8 locally (bounded pool never launches all shards at
# once); CI runners with 4 vCPUs override it to 4.
SHARD_JOBS ?= 8
# TEST_TIMEOUT bounds one shard (or whole-package job): a hung test fails there
# with its goroutine dump instead of holding the gate for Go's 10-minute
# default.
TEST_TIMEOUT ?= 180s
# The shell suite's local gate runs under the race detector; pass
# TEST_FLAGS= to drop it for a still-faster run (make test, test-fresh and
# full CI keep -race -shuffle=on).
TEST_FLAGS ?= -race

test-fast:
	$(announce)
	@GO=$(GO) TEST_FLAGS="$(TEST_FLAGS)" TEST_SHARDED="$(TEST_SHARDED)" \
		SHARD_JOBS="$(SHARD_JOBS)" TEST_TIMEOUT="$(TEST_TIMEOUT)" PACKAGES="$(PACKAGES)" sh scripts/test-fast.sh

# test-fresh runs the full suite fresh with -race -shuffle=on -count=1 (CI's
# full-gate flags) through the same bounded sharded runner CI uses.
test-fresh:
	$(announce)
	@GO=$(GO) TEST_FLAGS="-race -shuffle=on -count=1" TEST_TIMEOUT="600s" \
		SHARD_JOBS="$(SHARD_JOBS)" TEST_SHARDED="$(TEST_SHARDED)" PACKAGES="$(PACKAGES)" sh scripts/test-fast.sh

# bench runs runtime microbenchmarks WITHOUT -race (race instrumentation distorts
# timing) and is opt-in, never part of `make check`. Slice suites with BENCH=...,
# set BENCHTIME=1s and BENCH_COUNT=5 for benchstat comparisons (see
# docs/research/agent-runtime-review.md §4.3/§5 Phase 1).
BENCH ?= Runtime(ContextBuild|Scheduling|Cancellation|CrashMatrix|TelemetryOverhead|StreamRecovery|SessionChurn|DeltaFanout|ToolScheduling|TargetedStop)
BENCH_PKG ?= ./internal/agent/...
BENCHTIME ?= 200ms
BENCH_COUNT ?= 1

bench:
	$(announce)
	$(GO) test -run '^$$' -bench '$(BENCH)' -benchmem -benchtime='$(BENCHTIME)' -count=$(BENCH_COUNT) -timeout 30m $(BENCH_PKG)

# check-cross cross-vets and cross-compiles all test binaries for macOS arm64,
# Linux amd64, and Windows amd64 (scripts/check-cross.sh) in seconds-to-minutes.
check-cross:
	$(announce)
	@GO=$(GO) sh scripts/check-cross.sh

# check-ci is the local pre-push gate for catching CI-only failures before
# pushing: every static gate from check, cross-platform vet and test-binary
# compilation for all three CI targets, then fresh shuffled -race tests.
check-ci:
	$(announce)
	@$(MAKE) --no-print-directory lint test-i18n snapshot-check gen-check fmt-check designlint build
	@$(MAKE) --no-print-directory check-cross
	@$(MAKE) --no-print-directory test-fresh

# designlint is the static design-spec check (internal/designlint): spacing
# literals on the 4/8 scale, no raw colors outside the token files, font
# sizes within the type scale, and the shared containers' edge insets
# intact. Its rule set is fixed — pages grow without growing the checks —
# and reviewed exceptions carry designlint:allow directives in the code,
# which may only shrink. The per-page geometry tests and the screenshot
# review flow it replaced were removed; rendered-frame invariants stay in
# the audit fixtures under go test.
designlint:
	$(announce)
	$(GO) run ./internal/designlint

# mobile-apk builds the phone client's debug APK (plus the .aab) under
# dist/android/android, signed with the debug key so any device installs it.
# The root mygo.json is the app project; Main points at cmd/artemis-mobile.
mobile-apk:
	$(announce)
	MYGO_LDFLAGS="-X $(VERSION_PKG).Version=$(VERSION)" $(GO) tool mygo build -platform android -debug -version "$(VERSION)" .

# mobile-apk-release builds three per-ABI release APKs (arm64-v8a, armeabi-v7a,
# x86_64) signed with the local persistent release keystore (generated once
# under gitignored .secrets/ on first run).
TAG ?=
ALLOW_DIRTY ?= 0
MACOS_ARCHES ?= $(shell $(GO) env GOARCH)

.PHONY: release-files release mobile-apk-release

release-files:
	$(announce)
	@test -n "$(TAG)" || { echo "usage: make release-files TAG=vX.Y.Z" >&2; exit 1; }
	TAG="$(TAG)" ALLOW_DIRTY="$(ALLOW_DIRTY)" MACOS_ARCHES="$(MACOS_ARCHES)" CODESIGN_IDENTITY="$(CODESIGN_IDENTITY)" bash scripts/release.sh --local

# release builds, self-verifies, and publishes a GitHub Release: a draft is
# created first, assets uploaded next, artemis-release.json and .sig last, and
# only then is the draft published so clients never see a partial manifest.
release: release-files
	$(announce)
	TAG="$(TAG)" bash scripts/release.sh --publish

mobile-apk-release:
	$(announce)
	@test -n "$(TAG)" || { echo "usage: make mobile-apk-release TAG=vX.Y.Z" >&2; exit 1; }
	TAG="$(TAG)" ALLOW_DIRTY="$(ALLOW_DIRTY)" bash scripts/release.sh --apk-only

# The embedded models.dev snapshot is a supply-chain trust anchor (SUP-5): its
# SHA-256 digest is committed next to it and every build verifies it, so a
# snapshot edited without regenerating the pin fails. Regenerate the pin with
# `cd internal/catalog && shasum -a 256 models.dev.json.gz > models.dev.json.gz.sha256`
# after deliberately refreshing the snapshot (or run `python3 scripts/repack_models_dev.py <api.json>`,
# which strips unparsed fields and rewrites the pin).
snapshot-check:
	$(announce)
	@cd internal/catalog && { \
		if command -v sha256sum >/dev/null 2>&1; then \
			sha256sum -c models.dev.json.gz.sha256; \
		else \
			shasum -a 256 -c models.dev.json.gz.sha256; \
		fi; }

# check runs its gates concurrently: the static checks and the build take a
# few seconds and overlap the test gate. The tests are the ones `make test`
# runs; test-fast shards them and lets the Go test cache skip an unchanged
# package. `make test` stays the fresh, shuffled, whole-suite run.
JOBS ?= $(shell getconf _NPROCESSORS_ONLN 2>/dev/null || echo 4)

check:
	@$(MAKE) --no-print-directory -j$(JOBS) check-deps

check-deps: test-fast snapshot-check gen-check fmt-check lint test-i18n designlint build

# Host platform key shared by ripgrep_dev.py and searchbin's dev-pins.json.
HOST_PLATFORM := $(shell $(GO) env GOOS)-$(shell $(GO) env GOARCH)

build: snapshot-check
	$(announce)
	@mkdir -p $(BIN)
	@for binary in $(BINARIES); do \
		echo "building $(BIN)/$$binary"; \
		CGO_ENABLED=0 $(GO) build -trimpath -ldflags '$(BUILD_LDFLAGS)' -o "$(BIN)/$$binary" ./cmd/$$binary || exit 1; \
	done
	@python3 scripts/ripgrep_dev.py --cache-only --platform "$(HOST_PLATFORM)" --out-dir "$(BIN)"

# app assembles the macOS bundle from the built binaries: the client in
# Contents/MacOS, the managed server and app icon in Contents/Resources, and
# the Info.plist that names them. Run it with the platform's layout, APP_DIR.
# The bundle is signed with a real ad-hoc signature: the Go linker's own
# `adhoc,linker-signed` mark is one UNUserNotificationCenter refuses, so an
# unsigned bundle's notifications fail as UNErrorDomain 1 without ever
# prompting or reaching System Settings.
APP_DIR ?= dist/$(shell $(GO) env GOOS)-$(shell $(GO) env GOARCH)

app: snapshot-check
	@mkdir -p "$(APP_DIR)"
	@for binary in $(BINARIES); do \
		echo "building $(APP_DIR)/$$binary"; \
		CGO_ENABLED=0 $(GO) build -trimpath -ldflags '$(APP_LDFLAGS)' -o "$(APP_DIR)/$$binary" ./cmd/$$binary || exit 1; \
	done
	@echo "assembling $(APP_DIR)/Artemis.app"
	@rm -rf "$(APP_DIR)/Artemis.app"
	@mkdir -p "$(APP_DIR)/Artemis.app/Contents/MacOS" "$(APP_DIR)/Artemis.app/Contents/Resources"
	@cp "$(APP_DIR)/artemis" "$(APP_DIR)/Artemis.app/Contents/MacOS/artemis"
	@cp "$(APP_DIR)/artemisd" "$(APP_DIR)/Artemis.app/Contents/Resources/artemisd"
	@sed -e 's|<string>0\.0\.0</string>|<string>$(VERSION_CORE)</string>|' -e '/<key>CFBundleVersion<\/key>/{n;s|<string>.*</string>|<string>$(BUILD_NUMBER)</string>|;}' scripts/darwin/Info.plist > "$(APP_DIR)/Artemis.app/Contents/Info.plist"
	@cp resources/darwin/icon.icns "$(APP_DIR)/Artemis.app/Contents/Resources/Artemis.icns"
	@python3 scripts/ripgrep_dev.py --platform "$(HOST_PLATFORM)" --out-dir "$(APP_DIR)"
	@python3 scripts/ripgrep_dev.py --cache-only --platform "$(HOST_PLATFORM)" --out-dir "$(APP_DIR)/Artemis.app/Contents/Resources"
	@if [ "$$(uname)" = "Darwin" ]; then \
		codesign --force --sign "$(CODESIGN_IDENTITY)" "$(APP_DIR)/Artemis.app/Contents/Resources/artemisd" || exit 1; \
		codesign --force --sign "$(CODESIGN_IDENTITY)" "$(APP_DIR)/Artemis.app" || exit 1; \
	fi

# run opens the assembled app, so it launches as a bundled macOS application
# (dock icon, URL scheme, managed child beside it) rather than as a bare
# binary under a shell. Rebuilds the bundle first, and quits a running copy:
# `open` would otherwise focus the old instance and show stale code.
#
# run defaults the managed server's loopback pprof listener on (ADR-0019).
# Use `open --env`: LaunchServices drops shell-prefix env assignments. Override
# with `make run ARTEMIS_PPROF_LISTEN=...` (or the env var); pass an empty value
# (`make run ARTEMIS_PPROF_LISTEN=`) to disable. A busy port fails the managed
# child's startup, so override when another process holds 6060.
APP_PROCESS := [A]rtemis.app/Contents/MacOS/artemis
SERVER_PROCESS := [A]rtemis.app/Contents/Resources/artemisd

ARTEMIS_PPROF_LISTEN ?= 127.0.0.1:6060

run: app
	@osascript -e 'tell application "Artemis" to quit' >/dev/null 2>&1 || true
	@pkill -f "$(APP_PROCESS)" 2>/dev/null || true
	@for i in 1 2 3 4 5 6 7 8 9 10; do \
		pgrep -f "$(APP_PROCESS)" >/dev/null || break; \
		sleep 0.5; \
	done
	@pkill -9 -f "$(APP_PROCESS)" 2>/dev/null || true
	@pkill -f "$(SERVER_PROCESS)" 2>/dev/null || true
	@for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20; do \
		pgrep -f "$(SERVER_PROCESS)" >/dev/null || break; \
		sleep 0.5; \
	done
	@open --env "ARTEMIS_PPROF_LISTEN=$(ARTEMIS_PPROF_LISTEN)" "$(APP_DIR)/Artemis.app"
	@if [ -n "$(ARTEMIS_PPROF_LISTEN)" ]; then echo "pprof (managed server): http://$(ARTEMIS_PPROF_LISTEN)/debug/pprof/"; fi

vulncheck:
	$(GO) run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) $(PACKAGES)

# Every module version linked into the shipped binaries, SDK, and protocol
# packages must be recorded in the reviewed allowlist; a new dependency or a
# version bump fails here until its license is added.
licenses:
	@sh scripts/check-licenses.sh

clean:
	rm -rf $(BIN) dist
