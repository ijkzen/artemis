#!/bin/sh
# check-cross vets and compiles every package and test binary for the CI test
# targets (macOS arm64, Linux amd64, Windows amd64) without executing foreign
# binaries. `go test -exec=true` builds and links each test binary in parallel
# through the Go build cache, then runs `true` instead of the binary, so
# Windows-only build tags, test helpers, and platform APIs fail locally on a
# macOS or Linux machine. Runtime behavior on Windows/Linux still requires
# running those suites there (tag CI or `gh workflow run`).
#
# Override CHECK_CROSS_TARGETS (space-separated GOOS/GOARCH list) to narrow.
set -eu

go_bin=${GO:-go}
targets=${CHECK_CROSS_TARGETS:-"darwin/arm64 linux/amd64 windows/amd64"}
patterns="./cmd/... ./internal/... ./protocol/... ./sdk/... ./examples/..."

case "$(uname -s)" in
	MINGW*|MSYS*|CYGWIN*) echo "check-cross expects a Unix host with 'true' on PATH" >&2; exit 1 ;;
esac

for target in $targets; do
	goos=${target%/*}
	goarch=${target#*/}
	echo "== cross vet $target =="
	GOOS=$goos GOARCH=$goarch CGO_ENABLED=0 GODEBUG=goindex=0 "$go_bin" vet $patterns
	echo "== cross compile tests $target =="
	GOOS=$goos GOARCH=$goarch CGO_ENABLED=0 GODEBUG=goindex=0 "$go_bin" test -count=1 -exec=true -p 4 $patterns
done
