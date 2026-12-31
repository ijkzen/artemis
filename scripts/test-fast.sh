#!/bin/sh
# test-fast runs the exact same packages and tests as `go test $TEST_FLAGS
# $PACKAGES`, but splits the suites listed in TEST_SHARDED into top-level test
# shards and runs ALL shard and remaining-package jobs through one bounded
# worker pool (SHARD_JOBS concurrent `go test` processes).
#
# Coverage guarantees:
# - Every package matched by PACKAGES is either in TEST_SHARDED or run whole
#   (no -run filter), so Examples and Fuzz seed corpora of unsharded packages run.
# - Sharded packages partition every listed Test/Example/Fuzz name into exactly
#   one shard; the partition is verified with sorted byte comparison against the
#   full list before any test runs, and a package with zero listed tests falls
#   back to running the whole package unfiltered.
# - Build (-c) and -list failures are fatal immediately, never swallowed by || true.
# - A worker job's non-zero exit marks the whole script failed after all workers
#   finish, with every failing job's log printed.
#
# Concurrency:
# - SHARD_JOBS caps concurrently running `go test` processes (default: online CPU
#   count, capped at 8). CI 4-vCPU runners pass SHARD_JOBS=4. Unlike starting all
#   shards of every package at once, the bounded pool never oversubscribes a
#   4-core runner and never leaves a long serial package tail.
#
# Flags and cache are controlled purely by TEST_FLAGS: Makefile `test-fast` uses
# `TEST_FLAGS=-race` (Go test cache enabled), while `test-fresh` and CI pass
# `TEST_FLAGS="-race -shuffle=on -count=1"`.
set -u

go_bin=${GO:-go}
flags=${TEST_FLAGS:--race}
timeout=${TEST_TIMEOUT:-180s}
sharded=${TEST_SHARDED:-}
patterns=${PACKAGES:-}

max_jobs=${SHARD_JOBS:-}
if [ -z "$max_jobs" ]; then
	max_jobs=$(getconf _NPROCESSORS_ONLN 2>/dev/null || sysctl -n hw.ncpu 2>/dev/null || echo 4)
	case "$max_jobs" in
		''|*[!0-9]*) max_jobs=4 ;;
	esac
	if [ "$max_jobs" -gt 8 ]; then
		max_jobs=8
	fi
fi
case "$max_jobs" in
	''|*[!0-9]*) echo "SHARD_JOBS must be a positive integer, got '$max_jobs'" >&2; exit 2 ;;
esac
if [ "$max_jobs" -lt 1 ]; then
	max_jobs=1
fi

# JOB_SHARD="PART/NUM" (default 0/1): this runner executes only candidates whose
# 0-based global sequence index satisfies seq % NUM == PART. Every matrix part
# runner builds the identical candidate sequence, so the NUM slices are
# mathematically disjoint and their union is the whole candidate list.
part=0
num=1
if [ -n "${JOB_SHARD:-}" ]; then
	part=${JOB_SHARD%%/*}
	num=${JOB_SHARD##*/}
	case "$part:$num" in
		*[!0-9:]*|*:)
			echo "JOB_SHARD must be PART/NUM integers, got '$JOB_SHARD'" >&2
			exit 2
			;;
	esac
	if [ "$num" -lt 1 ] || [ "$part" -ge "$num" ]; then
		echo "JOB_SHARD out of range (need 0 <= PART < NUM), got '$JOB_SHARD'" >&2
		exit 2
	fi
fi

tmp=$(mktemp -d)
cleanup() { rm -rf "$tmp"; }
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

mkdir -p "$tmp/jobs"
total=0
queue_file="$tmp/queue"
: > "$queue_file"

job_seq=0
add_job() {
	job_label=$1
	job_pkg=$2
	job_re=$3
	seq_idx=$job_seq
	job_seq=$((job_seq + 1))
	if [ "$num" -gt 1 ] && [ "$((seq_idx % num))" -ne "$part" ]; then
		return 0
	fi
	total=$((total + 1))
	printf '%s\n' "$total" >> "$queue_file"
	printf '%s' "$job_label" > "$tmp/jobs/$total.label"
	printf '%s' "$job_pkg" > "$tmp/jobs/$total.pkg"
	printf '%s' "$job_re" > "$tmp/jobs/$total.re"
}

wall_start=$(date +%s)
exclude_file="$tmp/exclude"
: > "$exclude_file"

# 1. Expand sharded packages into shard jobs (start this list work without
# delaying behind heavy shard execution; jobs start once built).
sharded_pkg_num=0
for spec in $sharded; do
	pkg=${spec%%:*}
	n=${spec##*:}
	case "$n" in
		''|*[!0-9]*|0)
			echo "invalid shard spec '$spec' (want PACKAGE:POSITIVE_INT)" >&2
			exit 2
			;;
	esac
	if [ "$n" -lt 1 ]; then
		echo "invalid shard count in spec '$spec'" >&2
		exit 2
	fi

	imp=$($go_bin list "$pkg") || { echo "go list failed for $pkg" >&2; exit 1; }
	printf '%s\n' "$imp" >> "$exclude_file"

	# -list compiles+links the test binary once into the Go build cache (and
	# fails hard on build errors), so per-shard `go test` runs reuse that link.
	sharded_pkg_num=$((sharded_pkg_num + 1))

	if ! $go_bin test $flags -timeout "$timeout" -list '^(Test|Example|Fuzz)' "$imp" > "$tmp/list.$sharded_pkg_num.raw" 2> "$tmp/list.$sharded_pkg_num.err"; then
		echo "FAIL list tests for $imp" >&2
		cat "$tmp/list.$sharded_pkg_num.raw" "$tmp/list.$sharded_pkg_num.err" >&2
		exit 1
	fi
	grep -E '^(Test|Example|Fuzz)' "$tmp/list.$sharded_pkg_num.raw" > "$tmp/list.$sharded_pkg_num" || true
	count=$(wc -l < "$tmp/list.$sharded_pkg_num" | tr -d ' ')
	if [ "$count" -eq 0 ]; then
		# Never skip a package silently if no top-level tests were listed.
		add_job "$imp" "$imp" ""
		continue
	fi
	if [ "$n" -gt "$count" ]; then
		n=$count
	fi

	mkdir -p "$tmp/parts.$sharded_pkg_num"
	for i in $(awk -v n="$n" 'BEGIN { for (i = 1; i <= n; i++) printf "%d ", i }'); do
		: > "$tmp/parts.$sharded_pkg_num/part.$i"
	done
	awk -v n="$n" -v dir="$tmp/parts.$sharded_pkg_num" '
		{ target = sprintf("%s/part.%d", dir, (NR - 1) % n + 1); print $0 >> target }
	' "$tmp/list.$sharded_pkg_num"

	# Prove the round-robin parts are an exact, non-overlapping partition of
	# the listed top-level tests (sorted multiset comparison).
	: > "$tmp/assigned.$sharded_pkg_num"
	for i in $(awk -v n="$n" 'BEGIN { for (i = 1; i <= n; i++) printf "%d ", i }'); do
		cat "$tmp/parts.$sharded_pkg_num/part.$i" >> "$tmp/assigned.$sharded_pkg_num"
	done
	sort "$tmp/assigned.$sharded_pkg_num" > "$tmp/assigned.$sharded_pkg_num.sorted"
	sort "$tmp/list.$sharded_pkg_num" > "$tmp/expected.$sharded_pkg_num.sorted"
	if ! cmp -s "$tmp/expected.$sharded_pkg_num.sorted" "$tmp/assigned.$sharded_pkg_num.sorted"; then
		echo "shard partition for $imp does not match listed tests exactly" >&2
		exit 1
	fi

	for i in $(awk -v n="$n" 'BEGIN { for (i = 1; i <= n; i++) printf "%d ", i }'); do
		re=$(awk 'NR > 1 { printf "|" } { printf "%s", $0 } END { printf "" }' "$tmp/parts.$sharded_pkg_num/part.$i")
		add_job "$imp (shard $i/$n)" "$imp" "^($re)$"
	done
done

# 2. Every remaining package is its own whole-package job (all Test, Example,
# and Fuzz seed functions run, no -run filter).
if [ -n "$patterns" ]; then
	if [ -s "$exclude_file" ]; then
		$go_bin list $patterns > "$tmp/all_pkgs" || { echo "go list $patterns failed" >&2; exit 1; }
		grep -v -x -F -f "$exclude_file" "$tmp/all_pkgs" > "$tmp/rest_pkgs" || true
	else
		$go_bin list $patterns > "$tmp/rest_pkgs" || { echo "go list $patterns failed" >&2; exit 1; }
	fi
	while IFS= read -r rest_pkg; do
		if [ -n "$rest_pkg" ]; then
			add_job "$rest_pkg" "$rest_pkg" ""
		fi
	done < "$tmp/rest_pkgs"
fi

# 3. Run jobs through a bounded pool of SHARD_JOBS workers. A shared counter
# behind an atomic mkdir lock hands each job to one free worker, so a slow
# shard never blocks jobs that fit into idle slots (works on bash 3.2 and dash,
# which lack `wait -n`).
printf '1\n' > "$tmp/next"
worker() {
	while :; do
		while ! mkdir "$tmp/lock" 2>/dev/null; do
			sleep 0.05
		done
		idx=$(cat "$tmp/next")
		printf '%s\n' "$((idx + 1))" > "$tmp/next"
		rmdir "$tmp/lock"
		if [ "$idx" -gt "$total" ]; then
			return 0
		fi
		label=$(cat "$tmp/jobs/$idx.label")
		pkg=$(cat "$tmp/jobs/$idx.pkg")
		re=$(cat "$tmp/jobs/$idx.re")
		start=$(date +%s)
		rc=0
		if [ -n "$re" ]; then
			$go_bin test $flags -timeout "$timeout" -run "$re" "$pkg" > "$tmp/jobs/$idx.log" 2>&1 || rc=$?
		else
			$go_bin test $flags -timeout "$timeout" "$pkg" > "$tmp/jobs/$idx.log" 2>&1 || rc=$?
		fi
		end=$(date +%s)
		printf '%s %s\n' "$rc" "$((end - start))" > "$tmp/jobs/$idx.res"
	done
}

wpids=""
i=1
while [ "$i" -le "$max_jobs" ]; do
	worker &
	wpids="$wpids $!"
	i=$((i + 1))
done
for p in $wpids; do
	wait "$p"
done

fail=0
idx=1
while [ "$idx" -le "$total" ]; do
	label=$(cat "$tmp/jobs/$idx.label")
	res=$(cat "$tmp/jobs/$idx.res")
	rc=${res%% *}
	secs=${res##* }
	if [ "$rc" = "0" ]; then
		printf 'ok   %s (%ss)\n' "$label" "$secs"
	else
		printf 'FAIL %s (%ss)\n' "$label" "$secs" >&2
		cat "$tmp/jobs/$idx.log" >&2
		fail=1
	fi
	idx=$((idx + 1))
done

wall_end=$(date +%s)
printf 'test-fast: %s jobs (JOB_SHARD=%s/%s), SHARD_JOBS=%s, wall=%ss\n' "$total" "$part" "$num" "$max_jobs" "$((wall_end - wall_start))"
exit "$fail"
