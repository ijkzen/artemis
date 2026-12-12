#!/bin/sh
# test-shard runs one package's top-level tests in shard processes in
# parallel: a shell suite otherwise runs its tests one after another, and
# these are wall-clock bound (each pumps a whole app and, for the managed
# tests, waits on real child processes). The split is stable from run to
# run — declaration order, round-robin — so the Go test cache recognizes
# every shard and skips it when nothing under it changed.
#
# Usage: test-shard.sh PACKAGE SHARDS
set -eu

pkg=$1
shards=$2
go_bin=${GO:-go}
flags=${TEST_FLAGS:--race}
timeout=${TEST_TIMEOUT:-180s}

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

$go_bin test $flags -timeout "$timeout" -list '^Test' "$pkg" | grep '^Test' > "$tmp/tests" || true
count=$(wc -l < "$tmp/tests" | tr -d ' ')
if [ "$count" -eq 0 ]; then
	exit 0
fi
if [ "$shards" -gt "$count" ]; then
	shards=$count
fi

awk -v n="$shards" '
	{ i = (NR - 1) % n; groups[i] = groups[i] "|" $0 }
	END { for (i = 0; i < n; i++) if (i in groups) print substr(groups[i], 2) }
' "$tmp/tests" > "$tmp/regex"

# Build and link the test binary once before the shards start: otherwise
# they all queue on the build cache's lock after an edit, and the wait shows
# up in the wall time.
$go_bin test $flags -timeout "$timeout" -run '^$' "$pkg" > /dev/null 2>&1 || true

pids=""
i=0
while IFS= read -r re; do
	$go_bin test $flags -timeout "$timeout" -run "^($re)$" "$pkg" > "$tmp/shard.$i.log" 2>&1 &
	pids="$pids $!:$i"
	i=$((i + 1))
done < "$tmp/regex"

fail=0
for item in $pids; do
	pid=${item%%:*}
	idx=${item##*:}
	if ! wait "$pid"; then
		echo "FAIL ${pkg} (shard $idx of $shards)" >&2
		cat "$tmp/shard.$idx.log" >&2
		fail=1
	fi
done
exit "$fail"
