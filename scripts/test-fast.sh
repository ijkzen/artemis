#!/bin/sh
# test-fast runs the exact same packages and tests as `go test $TEST_FLAGS
# $PACKAGES`, splitting the suites listed in TEST_SHARDED into top-level test
# shards and running ALL shard and remaining-package jobs with a bounded
# SHARD_JOBS concurrent `go test` workers per runner.
#
# Coverage guarantees:
# - Every package matched by PACKAGES is either in TEST_SHARDED or run whole
#   (no -run filter), so Examples and Fuzz seed corpora of unsharded packages run.
# - Sharded packages partition every listed Test/Example/Fuzz name into exactly
#   one shard; the partition is verified with sorted byte comparison against the
#   full list before any test runs, and a package with zero listed tests falls
#   back to running the whole package unfiltered.
# - List (-list) failures are fatal immediately, never swallowed by || true.
# - Any job failure is reported with its log and exits non-zero after all
#   workers finish.
#
# Concurrency and cross-runner slicing:
# - SHARD_JOBS caps concurrently running `go test` processes on this runner.
# - Workers claim unstarted jobs dynamically with atomic create-only
#   mkdir(claim.$idx) (never rmdir'd, no shared counter file). Every worker
#   inspects every index 1..total once, so every index is claimed and every
#   claimed job finishes before its claiming worker's pass ends; fast workers
#   naturally take more work than workers stuck on slow shards.
# - JOB_SHARD="PART/NUM" (default 0/1) assigns a job to this runner by a pure
#   hash of its unique job label (mixed cksum into NUM buckets), NOT list
#   position: labels are unique per shard/package and deterministic across
#   runners, so the NUM slices are disjoint, complete, and balanced without
#   depending on scan order.
# - Flags and cache come purely from TEST_FLAGS: Makefile `test-fast` uses
#   `TEST_FLAGS=-race` (Go test cache enabled), while `test-fresh` and CI pass
#   `TEST_FLAGS="-race -shuffle=on -count=1"` (or non-race `-count=1` in fast CI).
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

part=0
num=1
if [ -n "${JOB_SHARD:-}" ]; then
	part=${JOB_SHARD%%/*}
	num=${JOB_SHARD##*/}
	case "$part:$num" in
		*[!0-9:]*|:)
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
shard_seq=0

add_job() {
	job_label=$1
	job_pkg=$2
	job_re=$3
	job_kind=$4
	if [ "$num" -gt 1 ]; then
		if [ "$job_kind" = "shard" ]; then
			# Every sharded job is a comparable heavy serial chain: split heavy
			# shards exactly evenly across parts by global shard sequence.
			bucket=$(( shard_seq % num ))
			shard_seq=$((shard_seq + 1))
		else
			# Remaining whole packages are lighter; hash labels into buckets so
			# heavy unsharded packages do not all land on one fixed part.
			sum=$(printf '%s' "$job_label" | cksum | awk '{print $1}')
			bucket=$(( ((sum % 65521) * 2654435761) % num ))
		fi
		if [ "$bucket" -ne "$part" ]; then
			return 0
		fi
	fi
	total=$((total + 1))
	printf '%s' "$job_label" > "$tmp/jobs/$total.label"
	printf '%s' "$job_pkg" > "$tmp/jobs/$total.pkg"
	printf '%s' "$job_re" > "$tmp/jobs/$total.re"
}

wall_start=$(date +%s)
exclude_file="$tmp/exclude"
: > "$exclude_file"

# 1. Scan, partition and cmp-verify sharded packages in parallel (one subshell
# per package -> local private dirs, zero shared mutable files).
pnum=0
ppids=""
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
	pnum=$((pnum + 1))
	(
		wdir="$tmp/pwork.$pnum"
		mkdir -p "$wdir/parts"
		imp=$($go_bin list "$pkg") || exit 1
		printf '%s' "$imp" > "$wdir/imp"
		if ! $go_bin test $flags -timeout "$timeout" -list '^(Test|Example|Fuzz)' "$imp" > "$wdir/list.raw" 2> "$wdir/list.err"; then
			exit 1
		fi
		grep -E '^(Test|Example|Fuzz)' "$wdir/list.raw" > "$wdir/list" || true
		count=$(wc -l < "$wdir/list" | tr -d ' ')
		if [ "$count" -eq 0 ]; then
			printf 'unfiltered\n' > "$wdir/mode"
			touch "$wdir/ok"
			exit 0
		fi
		printf 'sharded\n' > "$wdir/mode"
		if [ "$n" -gt "$count" ]; then
			n=$count
		fi
		printf '%s\n' "$n" > "$wdir/shards"
		for i in $(awk -v n="$n" 'BEGIN { for (i = 1; i <= n; i++) printf "%d ", i }'); do
			: > "$wdir/parts/part.$i"
		done
		awk -v n="$n" -v dir="$wdir/parts" '
			{ target = sprintf("%s/part.%d", dir, (NR - 1) % n + 1); print $0 >> target }
		' "$wdir/list"
		: > "$wdir/assigned"
		for i in $(awk -v n="$n" 'BEGIN { for (i = 1; i <= n; i++) printf "%d ", i }'); do
			cat "$wdir/parts/part.$i" >> "$wdir/assigned"
		done
		sort "$wdir/assigned" > "$wdir/assigned.sorted"
		sort "$wdir/list" > "$wdir/expected.sorted"
		if ! cmp -s "$wdir/expected.sorted" "$wdir/assigned.sorted"; then
			echo "shard partition for $imp does not match listed tests exactly" >&2
			exit 1
		fi
		touch "$wdir/ok"
		exit 0
	) > "$tmp/pwork.$pnum.log" 2>&1 &
	ppids="$ppids $!"
done

scan_fail=0
for p in $ppids; do
	if ! wait "$p"; then
		scan_fail=1
	fi
done
if [ "$scan_fail" -ne 0 ]; then
	for i in $(awk -v n="$pnum" 'BEGIN { for (j = 1; j <= n; j++) printf "%d ", j }'); do
		if [ ! -f "$tmp/pwork.$i/ok" ]; then
			echo "FAIL shard scan package index $i" >&2
			cat "$tmp/pwork.$i.log" >&2
		fi
	done
	exit 1
fi

# Emit jobs in deterministic package and shard order (label-hash slicing makes
# cross-runner assignment independent of order anyway).
i=1
while [ "$i" -le "$pnum" ]; do
	imp=$(cat "$tmp/pwork.$i/imp")
	printf '%s\n' "$imp" >> "$exclude_file"
	mode=$(cat "$tmp/pwork.$i/mode")
	if [ "$mode" = "unfiltered" ]; then
		add_job "$imp" "$imp" "" "shard"
	else
		n=$(cat "$tmp/pwork.$i/shards")
		s=1
		while [ "$s" -le "$n" ]; do
			re=$(awk 'NR > 1 { printf "|" } { printf "%s", $0 } END { printf "" }' "$tmp/pwork.$i/parts/part.$s")
			add_job "$imp (shard $s/$n)" "$imp" "^($re)$" "shard"
			s=$((s + 1))
		done
	fi
	i=$((i + 1))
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
			add_job "$rest_pkg" "$rest_pkg" "" "pkg"
		fi
	done < "$tmp/rest_pkgs"
fi

# 3. Dynamic lock-free work claiming via create-only mkdir(claim.$idx).
worker() {
	wid=$1
	start=$wid
	k=0
	while [ "$k" -lt "$total" ]; do
		idx=$(( (start - 1 + k) % total + 1 ))
		k=$((k + 1))
		if mkdir "$tmp/claim.$idx" 2>/dev/null; then
			pkg=$(cat "$tmp/jobs/$idx.pkg")
			re=$(cat "$tmp/jobs/$idx.re")
			start_s=$(date +%s)
			rc=0
			if [ -n "$re" ]; then
				$go_bin test $flags -timeout "$timeout" -run "$re" "$pkg" > "$tmp/jobs/$idx.log" 2>&1 || rc=$?
			else
				$go_bin test $flags -timeout "$timeout" "$pkg" > "$tmp/jobs/$idx.log" 2>&1 || rc=$?
			fi
			end_s=$(date +%s)
			printf '%s %s\n' "$rc" "$((end_s - start_s))" > "$tmp/jobs/$idx.res"
		fi
	done
}

wpids=""
i=1
while [ "$i" -le "$max_jobs" ] && [ "$i" -le "$total" ]; do
	worker "$i" &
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
	if [ ! -f "$tmp/jobs/$idx.res" ]; then
		printf 'FAIL %s (never claimed)\n' "$label" >&2
		fail=1
		idx=$((idx + 1))
		continue
	fi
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
