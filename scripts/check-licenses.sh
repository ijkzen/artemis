#!/usr/bin/env sh
# Verify that every module and version linked into the shipped binaries, SDK,
# and protocol packages has been reviewed and recorded in
# scripts/license-allowlist.txt.
set -eu

root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$root"

# The module pins the latest patched Go 1.27.x toolchain.
GOTOOLCHAIN=auto
export GOTOOLCHAIN

allowlist="scripts/license-allowlist.txt"
modules=$(go list -deps -f '{{with .Module}}{{.Path}} {{.Version}}{{end}}' \
	./cmd/... ./internal/... ./protocol/... ./sdk/... ./examples/... | sed '/^$/d' | sort -u)

failed=0
while read -r module version; do
	if [ -z "$module" ] || [ "$module" = "github.com/ijkzen/artemis" ]; then
		continue
	fi
	if ! awk -v p="$module" -v v="$version" \
		'$1 == p && $2 == v { found = 1 } END { exit !found }' "$allowlist"; then
		echo "module not in license allowlist: $module $version" >&2
		failed=1
	fi
done <<EOF
$modules
EOF

if [ "$failed" -ne 0 ]; then
	echo "review the module's license, then add the exact version to $allowlist" >&2
	exit 1
fi

echo "license allowlist ok"
