GO ?= go
BIN ?= bin
OGEN_VERSION ?= v1.27.0
GOLANGCI_LINT_VERSION ?= v2.15.0
GOVULNCHECK_VERSION ?= v1.10.0

# The spec pins the latest Go 1.27.x patch. Auto lets Go fetch the patched
# toolchain when the system Go is older; the developer environment may set
# GOTOOLCHAIN=local, so make overrides it for every recipe.
export GOTOOLCHAIN := auto

BINARIES := artemisd artemis artemis-relay
PACKAGES := ./cmd/... ./internal/... ./protocol/... ./sdk/... ./examples/...

GO_FILES := $(shell find . -name '*.go' \
	-not -path './prototype/*' \
	-not -path './bin/*' \
	-not -path './dist/*')

.PHONY: all gen gen-check fmt fmt-check vet lint test snapshot-check check build licenses vulncheck clean

all: check

gen:
	$(GO) run github.com/ogen-go/ogen/cmd/ogen@$(OGEN_VERSION) \
		-target protocol -package protocol -clean api/openapi.yaml

# Generate into a temporary directory and compare only the oas_*.go files, so
# hand-written files in protocol/ (version constants, ID validation, decoder)
# and uncommitted work do not trip the drift check.
gen-check:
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
	@files="$$(gofmt -l $(GO_FILES))"; \
	if [ -n "$$files" ]; then \
		echo "gofmt required:"; \
		echo "$$files"; \
		exit 1; \
	fi

vet:
	$(GO) vet $(PACKAGES)

lint: vet
	$(GO) run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION) run $(PACKAGES)

test:
	$(GO) test -race -shuffle=on -count=1 $(PACKAGES)

# The embedded models.dev snapshot is a supply-chain trust anchor (SUP-5): its
# SHA-256 digest is committed next to it and every build verifies it, so a
# snapshot edited without regenerating the pin fails. Regenerate the pin with
# `cd internal/catalog && shasum -a 256 models.dev.json.gz > models.dev.json.gz.sha256`
# after deliberately refreshing the snapshot.
snapshot-check:
	@cd internal/catalog && { \
		if command -v sha256sum >/dev/null 2>&1; then \
			sha256sum -c models.dev.json.gz.sha256; \
		else \
			shasum -a 256 -c models.dev.json.gz.sha256; \
		fi; }

check: snapshot-check gen-check fmt-check lint test build

build: snapshot-check
	@mkdir -p $(BIN)
	@for binary in $(BINARIES); do \
		echo "building $(BIN)/$$binary"; \
		CGO_ENABLED=0 $(GO) build -trimpath -o "$(BIN)/$$binary" ./cmd/$$binary || exit 1; \
	done

licenses:
	./scripts/check-licenses.sh

vulncheck:
	$(GO) run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) $(PACKAGES)

clean:
	rm -rf $(BIN) dist
