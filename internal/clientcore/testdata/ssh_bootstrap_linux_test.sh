#!/bin/sh
# Real-Linux behavior harness for ssh_bootstrap.sh.
# Runs INSIDE a throwaway container with /fixture mounted read-only containing:
#   script.sh   - the embedded ssh_bootstrap.sh
#   artemisd    - a real Linux artemisd binary
#   probe       - static HTTP /health + /meta checker accepting <port>
# Uses its own HOME under the container writable layer only.
set -eu

SCRIPT=/fixture/script.sh
PORT=18241
export HOME="${HOME:-/tmp/artemis-test-home}"
mkdir -p "$HOME"
chmod 700 "$HOME"
STATE="$HOME/.local/share/artemis"
TARGET="$HOME/.local/bin/artemisd"
PIDFILE="$STATE/ssh-server.pid"

hex_decode() {
	printf '%s' "$1" | LC_ALL=C awk '{
		h = tolower($0); hex = "0123456789abcdef"; out = "";
		for (i = 1; i <= length(h); i += 2) {
			c = substr(h, i, 2);
			hi = index(hex, substr(c, 1, 1)) - 1;
			lo = index(hex, substr(c, 2, 1)) - 1;
			if (hi >= 0 && lo >= 0) printf "%c", hi * 16 + lo;
		}
	}'
}

fact_hex() {
	printf '%s\n' "$1" | awk -v k="FACT $2 " 'index($0, k) == 1 { print substr($0, length(k) + 1); exit }'
}

fact_val() {
	h=$(fact_hex "$1" "$2")
	[ -n "$h" ] || return 1
	hex_decode "$h"
}

has_line() {
	printf '%s\n' "$1" | grep -F -- "$2" >/dev/null 2>&1
}

sha_of() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | awk '{print $1}'
	else
		shasum -a 256 "$1" | awk '{print $1}'
	fi
}

stage_binary() {
	sout=$(/bin/sh -s -- stage-dir < "$SCRIPT")
	sdir=$(fact_val "$sout" stage_dir)
	[ -n "$sdir" ] || { echo "FAIL: stage-dir returned empty path" >&2; exit 1; }
	cp /fixture/artemisd "$sdir/artemisd"
	chmod 755 "$sdir/artemisd"
	printf '%s' "$sdir"
}

# 1. Linux/amd64 probe facts over production invocation (/bin/sh -s --).
out=$(/bin/sh -s -- probe - "$PORT" < "$SCRIPT")
has_line "$out" "FACT os 4c696e7578" || { echo "FAIL: os fact not Linux: $out" >&2; exit 1; }
has_line "$out" "FACT arch 616d643634" || { echo "FAIL: arch fact not amd64: $out" >&2; exit 1; }
has_line "$out" "ARTEMIS_READY 1" || { echo "FAIL: probe not ready: $out" >&2; exit 1; }

# 2. Non-Linux and unsupported architecture gates write zero files.
for pair in "Darwin:20:OS_UNSUPPORTED" "FreeBSD:20:OS_UNSUPPORTED"; do
	osname=${pair%%:*}
	rest=${pair#*:}
	want_rc=${rest%%:*}
	want_code=${rest#*:}
	h2=$(mktemp -d "$HOME/nonlinux.XXXXXX")
	set +e
	bad=$(ARTEMIS_BOOTSTRAP_TEST_HOOKS=1 ARTEMIS_TEST_UNAME_S="$osname" HOME="$h2" /bin/sh -s -- probe - "$PORT" < "$SCRIPT" 2>&1)
	rc=$?
	set -e
	[ "$rc" -eq "$want_rc" ] || { echo "FAIL: $osname probe rc=$rc want $want_rc: $bad" >&2; exit 1; }
	has_line "$bad" "ARTEMIS_ERROR $want_code" || { echo "FAIL: $osname missing $want_code: $bad" >&2; exit 1; }
	left=$(ls -A "$h2")
	[ -z "$left" ] || { echo "FAIL: $osname wrote files: $left" >&2; exit 1; }
	rm -rf "$h2"
done
h3=$(mktemp -d "$HOME/arch.XXXXXX")
set +e
badarch=$(ARTEMIS_BOOTSTRAP_TEST_HOOKS=1 ARTEMIS_TEST_UNAME_M=riscv64 HOME="$h3" /bin/sh -s -- probe - "$PORT" < "$SCRIPT" 2>&1)
rc=$?
set -e
[ "$rc" -eq 21 ] && has_line "$badarch" "ARCH_UNSUPPORTED" || { echo "FAIL: arch gate: rc=$rc $badarch" >&2; exit 1; }
[ -z "$(ls -A "$h3")" ] || { echo "FAIL: unsupported arch wrote files" >&2; exit 1; }
rm -rf "$h3"

# 3. Fresh install deploys real binary and starts an HTTPS-serving process.
sdir=$(stage_binary)
size=$(wc -c < "$sdir/artemisd" | tr -d ' ')
sha=$(sha_of "$sdir/artemisd")
inst=$(/bin/sh -s -- apply 1 "$sdir" "$size" "$sha" - "$PORT" 0 "" < "$SCRIPT")
has_line "$inst" "ARTEMIS_READY 1" || { echo "FAIL: fresh apply: $inst" >&2; exit 1; }
[ -x "$TARGET" ] || { echo "FAIL: target binary missing/not executable" >&2; exit 1; }
/fixture/probe "$PORT" >/dev/null
[ -f "$PIDFILE" ] || { echo "FAIL: pidfile missing" >&2; exit 1; }
pid1=$(cat "$PIDFILE")
echo "installed pid=$pid1"

# 4. No-overwrite leaves binary AND running process untouched.
before_sha=$(sha_of "$TARGET")
keep=$(/bin/sh -s -- apply 0 "" 0 "" "$STATE" "$PORT" "$pid1" "" < "$SCRIPT")
has_line "$keep" "ARTEMIS_READY 1" || { echo "FAIL: no-overwrite apply: $keep" >&2; exit 1; }
[ "$(sha_of "$TARGET")" = "$before_sha" ] || { echo "FAIL: no-overwrite changed binary" >&2; exit 1; }
pid_after_keep=$(cat "$PIDFILE")
[ "$pid_after_keep" = "$pid1" ] || { echo "FAIL: no-overwrite restarted process ($pid1 -> $pid_after_keep)" >&2; exit 1; }
/fixture/probe "$PORT" >/dev/null

# 5. Overwrite=Yes restarts and serves from the replaced binary.
sdir2=$(stage_binary)
size2=$(wc -c < "$sdir2/artemisd" | tr -d ' ')
sha2=$(sha_of "$sdir2/artemisd")
ow=$(/bin/sh -s -- apply 1 "$sdir2" "$size2" "$sha2" "$STATE" "$PORT" "$pid1" "" < "$SCRIPT")
has_line "$ow" "ARTEMIS_READY 1" || { echo "FAIL: overwrite apply: $ow" >&2; exit 1; }
pid2=$(cat "$PIDFILE")
[ "$pid2" != "$pid1" ] || { echo "FAIL: overwrite did not restart process (pid $pid2)" >&2; exit 1; }
[ -f "$TARGET.previous" ] || { echo "FAIL: .previous backup missing" >&2; exit 1; }
/fixture/probe "$PORT" >/dev/null

# 6. Bad staged binary fails smoke BEFORE touching the running good server.
sdir_bad_out=$(/bin/sh -s -- stage-dir < "$SCRIPT")
sdir_bad=$(fact_val "$sdir_bad_out" stage_dir)
printf '#!/bin/sh\necho broken\nexit 1\n' > "$sdir_bad/artemisd"
chmod 755 "$sdir_bad/artemisd"
good_size=$(wc -c < "$sdir_bad/artemisd" | tr -d ' ')
set +e
bad_out=$(/bin/sh -s -- apply 1 "$sdir_bad" "$good_size" "$(sha_of "$sdir_bad/artemisd")" "$STATE" "$PORT" "$pid2" "" < "$SCRIPT" 2>&1)
bad_rc=$?
set -e
[ "$bad_rc" -ne 0 ] && has_line "$bad_out" "STAGE_EXEC" || { echo "FAIL: corrupt stage unexpectedly applied: rc=$bad_rc $bad_out" >&2; exit 1; }
[ "$(sha_of "$TARGET")" = "$before_sha" ] || { echo "FAIL: failed smoke replaced good binary" >&2; exit 1; }
/fixture/probe "$PORT" >/dev/null

# 7. Foreign pidfile PID (sleep) is never treated as artemisd or signaled.
sleep 300 &
sp=$!
cp "$PIDFILE" "$HOME/real.pid"
printf '%s\n' "$sp" > "$PIDFILE"
pout=$(/bin/sh -s -- probe "$STATE" "$PORT" < "$SCRIPT")
[ "$(fact_val "$pout" running)" = "0" ] || { echo "FAIL: foreign pidfile reported running: $pout" >&2; exit 1; }
kill -0 "$sp" 2>/dev/null || { echo "FAIL: foreign sleep process was signaled" >&2; exit 1; }
mv "$HOME/real.pid" "$PIDFILE"
kill "$sp" 2>/dev/null || true

# 8. Held install lock rejects a concurrent apply and leaves lock alone.
sdir_lock=$(stage_binary)
lsize=$(wc -c < "$sdir_lock/artemisd" | tr -d ' ')
lsha=$(sha_of "$sdir_lock/artemisd")
lockdir="$HOME/.local/lib/artemis-stage/.deploy.lock"
mkdir -p "$lockdir"
sleep 60 &
lock_holder=$!
printf '%s\n' "$lock_holder" > "$lockdir/pid"
set +e
lock_out=$(/bin/sh -s -- apply 1 "$sdir_lock" "$lsize" "$lsha" "$STATE" "$PORT" "$pid2" "" < "$SCRIPT" 2>&1)
lock_rc=$?
set -e
[ "$lock_rc" -ne 0 ] && has_line "$lock_out" "LOCKED" || { echo "FAIL: concurrent lock not honored: rc=$lock_rc $lock_out" >&2; exit 1; }
[ -d "$lockdir" ] || { echo "FAIL: foreign lock removed by contender" >&2; exit 1; }
[ "$(cat "$lockdir/pid")" = "$lock_holder" ] || { echo "FAIL: lock pid rewritten" >&2; exit 1; }
kill "$lock_holder" 2>/dev/null || true
rm -rf "$lockdir"
rm -rf "$sdir_lock"
/fixture/probe "$PORT" >/dev/null

echo "LINUX_SCRIPT_TESTS_OK"
