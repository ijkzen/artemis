#!/bin/sh
# test-fast is the local fast test gate: it runs the same packages and tests
# as `go test -race ./...`, but splits the suites that are wall-clock bound
# into shard processes, and it leaves the Go test cache on (no -count, no
# -shuffle) so an unchanged package returns from the cache. CI and
# `make test` run the fresh, shuffled, whole-suite command.
#
# TEST_SHARDED lists PACKAGE:SHARDS pairs; PACKAGES is the pattern list the
# rest of the suite comes from (a pattern may cover a sharded package, so
# the list is resolved with go list and filtered).
set -u

go_bin=${GO:-go}
flags=${TEST_FLAGS:--race}
timeout=${TEST_TIMEOUT:-180s}
sharded=${TEST_SHARDED:-}
patterns=${PACKAGES:-}
here=$(dirname "$0")

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
jobs="$tmp/jobs"
: > "$jobs"

# Start the shards first: they carry the package whose suite is the long
# pole, so the go list work below must not delay them.
for spec in $sharded; do
	pkg=${spec%%:*}
	shards=${spec##*:}
	name=$(printf '%s' "$pkg" | tr '/.' '__')
	sh "$here/test-shard.sh" "$pkg" "$shards" > "$tmp/$name.log" 2>&1 &
	echo "$! $name $(date +%s)" >> "$jobs"
done

rest=""
if [ -n "$patterns" ]; then
	exclude=""
	for spec in $sharded; do
		pkg=${spec%%:*}
		# A pattern package path resolves to its import path, so the
		# filter matches even when the patterns use "...".
		exclude="$exclude -e $($go_bin list "$pkg")"
	done
	if [ -n "$exclude" ]; then
		rest=$($go_bin list $patterns | grep -v -x -F $exclude)
	else
		rest=$($go_bin list $patterns)
	fi
fi

if [ -n "$rest" ]; then
	$go_bin test $flags -timeout "$timeout" $rest > "$tmp/rest.log" 2>&1 &
	echo "$! rest $(date +%s)" >> "$jobs"
fi

fail=0
while read -r pid name at; do
	if wait "$pid"; then
		echo "ok   $name ($(( $(date +%s) - at ))s)"
	else
		echo "FAIL $name" >&2
		cat "$tmp/$name.log" >&2
		fail=1
	fi
done < "$jobs"
exit "$fail"
