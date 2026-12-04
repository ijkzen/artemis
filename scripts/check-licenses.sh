#!/usr/bin/env sh
# Verify that every module linked into the shipped binaries, SDK, and protocol
# package has been reviewed and recorded in scripts/license-allowlist.txt.
set -eu

root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$root"

# The module pins the latest patched Go 1.27.x toolchain.
GOTOOLCHAIN=auto
export GOTOOLCHAIN

allowlist="scripts/license-allowlist.txt"
modules=$(go list -deps -f '{{if .Module}}{{.Module.Path}}{{end}}' \
	./cmd/... ./internal/... ./protocol/... ./sdk/... | sed '/^$/d' | sort -u)

failed=0
for module in $modules; do
	if [ "$module" = "github.com/ijkzen/artemis" ]; then
		continue
	fi
	if ! awk '{print $1}' "$allowlist" | grep -qxF "$module"; then
		echo "module not in license allowlist: $module" >&2
		failed=1
	fi
done

if [ "$failed" -ne 0 ]; then
	echo "review the module's license, then add it to $allowlist" >&2
	exit 1
fi

echo "license allowlist ok"
