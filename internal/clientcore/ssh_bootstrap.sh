#!/bin/sh
# Artemis SSH bootstrap helper. Runs on the remote host through:
#   /bin/sh -s -- <mode> <args...>
# Pure POSIX shell: no bashisms, no arrays, no [[, no pipefail. The script
# never prints credentials, tokens, private keys or environment dumps.
#
# Machine-readable stdout:
#   STAGE <stage_name>
#   FACT <key> <hex>         lowercase hex of UTF-8 bytes (b_hex helper)
#   ARTEMIS_READY 1
# Failure:
#   ARTEMIS_ERROR <CODE> <hex_detail>   (detail is printable ASCII, <= 200 chars)
#
# Test hooks (only active when ARTEMIS_BOOTSTRAP_TEST_HOOKS=1; production never
# sets that variable):
#   ARTEMIS_TEST_UNAME_S            override `uname -s`
#   ARTEMIS_TEST_UNAME_M            override `uname -m`
#   ARTEMIS_BOOTSTRAP_TEST_SYSTEMCTL override the systemctl command path
#   B_PROC_ROOT                     override the proc root (default /proc)
#
# Modes:
#   stage-dir
#   cleanup-stage <stage_dir>
#   probe <state_dir_arg> <port>
#   apply <do_install 0|1> <stage_dir_or_empty> <expected_size>
#         <expected_sha256> <state_dir_arg> <port>
#         <existing_running_pid_or_0> [existing_bin_path]

set -eu
umask 077

B_ERR_EMITTED=0
B_RC=0

B_NL='
'
B_CR=$(printf '\r')
B_TAB=$(printf '\t')

B_TEST_HOOKS=0
if [ "${ARTEMIS_BOOTSTRAP_TEST_HOOKS:-0}" = "1" ]; then
	B_TEST_HOOKS=1
fi

B_PROC_DIR=/proc
if [ "$B_TEST_HOOKS" = 1 ] && [ -n "${B_PROC_ROOT:-}" ]; then
	B_PROC_DIR=$B_PROC_ROOT
fi

B_HOME=
B_HOME_LOGICAL=
B_TARGET_BIN=
B_BIN_DIR=
B_STAGE_BASE=
B_STATE_DIR=
B_XDG_CONFIG=
B_UNIT_DIR=
B_UNIT_DEFAULT=artemis-ssh-server.service
B_UNIT_ALT=artemis-ssh-server-deploy.service
B_MANAGED_UNIT=
B_UNIT_PATH=
B_WRITE_UNIT=
B_WRITE_UNIT_PATH=
B_UID_NUM=
B_OWNER=

B_OWN_LOCK=0
B_LOCK_DIR=
B_LOCK_PID=

B_STAGE_CLEANUP_DIR=
B_STAGED_FILE=
B_STAGE_DIR_ARG=
B_NEW_STAGE=

B_TMP_DIR=
B_TMP_CREATED=0
B_CACHE_BASE=
B_CACHE_CREATED=0
B_SLEEP_INIT=0
B_SLEEP_TICKS=1
B_SLEEP_ARG=1

B_RB_STATUS=0
B_RB_TIMEDOUT=0
B_RB_LINE=
B_RB_PID=
B_RB_OUT=
B_RB_ERR=

B_SYSTEMD_CHECKED=0
B_HAS_SYSTEMD=0
B_SYSTEMCTL=
B_UNIT_ACTIVE=0
B_UNIT_MAIN_PID=0

B_PIDFILE_PID=
B_PIDFILE_VALUE=
B_PIDFILE_MATCHED=0
B_EXISTING_PID_MATCHED=0
B_EXISTING_PID=0
B_EXISTING_BIN=
B_LAUNCH_BIN=
B_SPAWN_PID=0
B_PIDFILE_TMP=
B_UNIT_TMP=
B_BACKUP_TMP=
B_ACTION=started
B_SUPERVISOR=nohup

B_DO_INSTALL=0
B_PORT=
B_PORT_ARG=
B_STATE_ARG=
B_EXPECT_SIZE=
B_EXPECT_SHA=
B_EXISTING_PID_ARG=0
B_EXISTING_BIN_ARG=

B_UNAME_S_VALUE=
B_UNAME_M_VALUE=

# b_hex STRING: lowercase hex of the exact bytes of STRING.
b_hex() {
	printf '%s' "$1" | LC_ALL=C od -An -tx1 | tr -d ' \n' | tr 'A-F' 'a-f'
}

# b_sanitize_detail STRING: printable ASCII only, at most 200 bytes.
b_sanitize_detail() {
	B_SAN_VAL=$(printf '%s' "$1" | LC_ALL=C tr -cd ' -~' 2>/dev/null | LC_ALL=C cut -c 1-200 2>/dev/null || true)
	if [ -z "$B_SAN_VAL" ]; then
		B_SAN_VAL=error
	fi
	B_SANITIZED=$B_SAN_VAL
}

# b_fail CODE EXITNUM DETAIL: emit one error line and stop.
b_fail() {
	B_FAIL_CODE=$1
	B_FAIL_RC=$2
	B_FAIL_DETAIL=${3:-error}
	b_sanitize_detail "$B_FAIL_DETAIL"
	B_ERR_EMITTED=1
	printf 'ARTEMIS_ERROR %s %s\n' "$B_FAIL_CODE" "$(b_hex "$B_SANITIZED")"
	exit "$B_FAIL_RC"
}

# b_valid_safe STRING: non-empty and free of newline, CR and tab.
b_valid_safe() {
	[ -n "${1:-}" ] || return 1
	case "$1" in
		*"$B_NL"*|*"$B_CR"*|*"$B_TAB"*) return 1 ;;
	esac
	return 0
}

# b_digits_only STRING: non-empty ASCII digits only.
b_digits_only() {
	case "${1:-}" in
		''|*[!0-9]*) return 1 ;;
	esac
	return 0
}

# b_canon_digits STRING: canonical decimal digits into B_CANON.
b_canon_digits() {
	B_CD_VAL=${1:-}
	while [ "${#B_CD_VAL}" -gt 1 ]; do
		case "$B_CD_VAL" in
			0*) B_CD_VAL=${B_CD_VAL#0} ;;
			*) break ;;
		esac
	done
	if [ -z "$B_CD_VAL" ]; then
		B_CD_VAL=0
	fi
	B_CANON=$B_CD_VAL
}

# b_normalize_digits STRING: canonical decimal digits into B_NORM.
b_normalize_digits() {
	b_canon_digits "${1:-}"
	B_NORM=$B_CANON
}

# b_valid_positive_digits STRING: digits only and numerically > 0.
b_valid_positive_digits() {
	b_digits_only "${1:-}" || return 1
	b_canon_digits "$1"
	[ "$B_CANON" != "0" ] || return 1
	return 0
}

# b_valid_port STRING: digits only, 1..65535, at most 5 input characters.
b_valid_port() {
	B_VP=$1
	b_digits_only "$B_VP" || return 1
	[ "${#B_VP}" -le 5 ] || return 1
	b_normalize_digits "$B_VP"
	B_VP=$B_NORM
	[ "$B_VP" -ge 1 ] || return 1
	[ "$B_VP" -le 65535 ] || return 1
	return 0
}

# b_valid_hash64 STRING: exactly 64 lowercase hex characters.
b_valid_hash64() {
	B_VH=$1
	[ "${#B_VH}" -eq 64 ] || return 1
	case "$B_VH" in
		*[!0-9a-f]*) return 1 ;;
	esac
	return 0
}

# b_valid_abs_path STRING: absolute, safe, and not the filesystem root.
b_valid_abs_path() {
	b_valid_safe "$1" || return 1
	case "$1" in
		/*) ;;
		*) return 1 ;;
	esac
	[ "$1" != "/" ] || return 1
	return 0
}

# b_path_owner PATH: file owner uid into B_OWNER (Linux stat -c, BSD stat -f).
b_path_owner() {
	B_PO_PATH=$1
	B_PO_VAL=
	if B_PO_VAL=$(stat -c '%u' "$B_PO_PATH" 2>/dev/null); then
		:
	elif B_PO_VAL=$(stat -f '%u' "$B_PO_PATH" 2>/dev/null); then
		:
	else
		B_OWNER=
		return 1
	fi
	b_digits_only "$B_PO_VAL" || {
		B_OWNER=
		return 1
	}
	B_OWNER=$B_PO_VAL
	return 0
}

# b_resolve_home: physical HOME and the fixed bin/stage paths.
b_resolve_home() {
	if [ -z "${HOME:-}" ]; then
		b_fail HOME_MISSING 22 home_unset
	fi
	b_valid_safe "$HOME" || b_fail HOME_MISSING 22 home_invalid
	case "$HOME" in
		/*) ;;
		*) b_fail HOME_MISSING 22 home_not_absolute ;;
	esac
	B_HOME_LOGICAL=$HOME
	while :; do
		case "$B_HOME_LOGICAL" in
			*/)
				if [ "$B_HOME_LOGICAL" = "/" ]; then
					break
				fi
				B_HOME_LOGICAL=${B_HOME_LOGICAL%/}
				;;
			*) break ;;
		esac
	done

	if B_HOME=$(CDPATH= cd -- "$HOME" 2>/dev/null && pwd -P); then
		:
	elif B_HOME=$(cd "$HOME" 2>/dev/null && pwd -P); then
		:
	else
		b_fail HOME_MISSING 22 home_unavailable
	fi
	[ -n "$B_HOME" ] || b_fail HOME_MISSING 22 home_unavailable
	b_valid_safe "$B_HOME" || b_fail HOME_MISSING 22 home_invalid
	case "$B_HOME" in
		/*) ;;
		*) b_fail HOME_MISSING 22 home_invalid ;;
	esac
	[ "$B_HOME" != "/" ] || b_fail HOME_MISSING 22 home_root

	B_TARGET_BIN="$B_HOME/.local/bin/artemisd"
	B_BIN_DIR="$B_HOME/.local/bin"
	B_STAGE_BASE="$B_HOME/.local/lib/artemis-stage"
	B_UNIT_DIR="$B_HOME/.config/systemd/user"
}

# b_resolve_state_dir STATE_ARG: resolve '-' and validate the absolute path.
b_resolve_state_dir() {
	B_RS_ARG=${1:-}
	if [ "$B_RS_ARG" = "-" ]; then
		if [ -n "${ARTEMIS_DATA_DIR:-}" ]; then
			B_STATE_DIR=$ARTEMIS_DATA_DIR
		else
			if [ -n "${XDG_DATA_HOME:-}" ]; then
				B_STATE_DIR="$XDG_DATA_HOME/artemis"
			else
				B_STATE_DIR="$B_HOME/.local/share/artemis"
			fi
		fi
	else
		B_STATE_DIR=$B_RS_ARG
	fi

	b_valid_safe "$B_STATE_DIR" || b_fail PATH_INVALID 24 invalid_state_dir
	case "$B_STATE_DIR" in
		/*) ;;
		*) b_fail PATH_INVALID 24 state_dir_not_absolute ;;
	esac
	while :; do
		case "$B_STATE_DIR" in
			*/)
				if [ "$B_STATE_DIR" = "/" ]; then
					break
				fi
				B_STATE_DIR=${B_STATE_DIR%/}
				;;
			*) break ;;
		esac
	done
	[ "$B_STATE_DIR" != "/" ] || b_fail PATH_INVALID 24 state_dir_root
	b_valid_safe "$B_STATE_DIR" || b_fail PATH_INVALID 24 invalid_state_dir
	B_XDG_CONFIG="$B_STATE_DIR/config-home"
}

# b_init_uid: cache numeric uid.
b_init_uid() {
	if [ -n "${B_UID_NUM:-}" ]; then
		return 0
	fi
	B_IU=$(id -u 2>/dev/null || true)
	b_digits_only "$B_IU" || b_fail UNEXPECTED 1 uid_unavailable
	b_normalize_digits "$B_IU"
	B_UID_NUM=$B_NORM
	return 0
}

# b_uname_s / b_uname_m: real uname, or test hook when enabled.
b_uname_s() {
	if [ "$B_TEST_HOOKS" = 1 ] && [ -n "${ARTEMIS_TEST_UNAME_S:-}" ]; then
		printf '%s' "$ARTEMIS_TEST_UNAME_S"
	else
		uname -s 2>/dev/null || true
	fi
}

b_uname_m() {
	if [ "$B_TEST_HOOKS" = 1 ] && [ -n "${ARTEMIS_TEST_UNAME_M:-}" ]; then
		printf '%s' "$ARTEMIS_TEST_UNAME_M"
	else
		uname -m 2>/dev/null || true
	fi
}

# b_stage_base_sane: B_STAGE_BASE is our exact path under HOME.
b_stage_base_sane() {
	[ -n "${B_STAGE_BASE:-}" ] || return 1
	[ -n "${B_HOME:-}" ] || return 1
	[ "$B_HOME" != "/" ] || return 1
	[ "$B_STAGE_BASE" != "/" ] || return 1
	[ "$B_STAGE_BASE" != "$B_HOME" ] || return 1
	case "$B_STAGE_BASE" in
		"$B_HOME"/.local/lib/artemis-stage) ;;
		*) return 1 ;;
	esac
	return 0
}

# b_valid_stage_dir PATH: exact "$B_STAGE_BASE"/run.<alnum>+ path, no slash after.
b_valid_stage_dir() {
	B_VSD_PATH=${1:-}
	b_valid_safe "$B_VSD_PATH" || return 1
	b_stage_base_sane || return 1
	case "$B_VSD_PATH" in
		"$B_STAGE_BASE"/run.*) ;;
		*) return 1 ;;
	esac
	[ "${B_VSD_PATH%/*}" = "$B_STAGE_BASE" ] || return 1
	B_VSD_BASE=${B_VSD_PATH##*/}
	case "$B_VSD_BASE" in
		run.[A-Za-z0-9]*) ;;
		*) return 1 ;;
	esac
	B_VSD_TAIL=${B_VSD_BASE#run.}
	case "$B_VSD_TAIL" in
		*/*) return 1 ;;
	esac
	return 0
}

# b_map_stage_path PATH: accept the physical stage path, or map an exact
# logical-HOME alias (e.g. /tmp -> /private/tmp on macOS) onto it.
b_map_stage_path() {
	B_MSP_PATH=${1:-}
	B_MSP_OUT=
	if b_valid_stage_dir "$B_MSP_PATH"; then
		B_MSP_OUT=$B_MSP_PATH
		return 0
	fi
	[ -n "${B_HOME_LOGICAL:-}" ] || return 1
	[ "$B_HOME_LOGICAL" != "/" ] || return 1
	b_valid_safe "$B_HOME_LOGICAL" || return 1
	B_MSP_BASE="$B_HOME_LOGICAL/.local/lib/artemis-stage"
	case "$B_MSP_PATH" in
		"$B_MSP_BASE"/run.*) ;;
		*) return 1 ;;
	esac
	[ "${B_MSP_PATH%/*}" = "$B_MSP_BASE" ] || return 1
	B_MSP_BASE_NAME=${B_MSP_PATH##*/}
	case "$B_MSP_BASE_NAME" in
		run.[A-Za-z0-9]*) ;;
		*) return 1 ;;
	esac
	B_MSP_REST=${B_MSP_BASE_NAME#run.}
	case "$B_MSP_REST" in
		*/*) return 1 ;;
	esac
	B_MSP_PHYS="$B_STAGE_BASE/$B_MSP_BASE_NAME"
	b_valid_stage_dir "$B_MSP_PHYS" || return 1
	B_MSP_OUT=$B_MSP_PHYS
	return 0
}

# b_ensure_stage_base: create our 0700 stage base.
b_ensure_stage_base() {
	b_stage_base_sane || b_fail PATH_INVALID 24 invalid_stage_base
	mkdir -p "$B_STAGE_BASE" 2>/dev/null || b_fail PERM_DENIED 23 stage_base_failed
	if [ ! -d "$B_STAGE_BASE" ] || [ -L "$B_STAGE_BASE" ]; then
		b_fail PATH_INVALID 24 invalid_stage_base
	fi
	chmod 700 "$B_STAGE_BASE" 2>/dev/null || b_fail PERM_DENIED 23 stage_base_failed
}

# b_safe_rm_stage_dir PATH: only ever remove one of our run.* directories.
b_safe_rm_stage_dir() {
	B_SR_PATH=${1:-}
	b_valid_stage_dir "$B_SR_PATH" || return 1
	[ -n "${B_STAGE_BASE:-}" ] || return 1
	[ "$B_STAGE_BASE" != "/" ] || return 1
	[ "$B_STAGE_BASE" != "${B_HOME:-}" ] || return 1
	if [ -L "$B_SR_PATH" ]; then
		return 1
	fi
	if [ ! -e "$B_SR_PATH" ]; then
		return 0
	fi
	[ -d "$B_SR_PATH" ] || return 1
	if [ ! -d "$B_STAGE_BASE" ] || [ -L "$B_STAGE_BASE" ]; then
		return 1
	fi
	case "$B_SR_PATH" in
		"$B_STAGE_BASE"/run.[A-Za-z0-9]*) ;;
		*) return 1 ;;
	esac
	rm -rf "$B_SR_PATH" || return 1
	return 0
}

# b_acquire_lock: atomic mkdir lock with owner PID and stale recovery.
b_acquire_lock() {
	b_stage_base_sane || b_fail PATH_INVALID 24 invalid_stage_base
	B_LOCK_DIR="$B_STAGE_BASE/.deploy.lock"
	if mkdir "$B_LOCK_DIR" 2>/dev/null; then
		:
	else
		if [ -L "$B_LOCK_DIR" ]; then
			b_fail LOCKED 25 lock_conflict
		fi
		if [ -e "$B_LOCK_DIR" ] && [ ! -d "$B_LOCK_DIR" ]; then
			b_fail LOCKED 25 lock_conflict
		fi
		B_LOCK_PID=
		if [ -f "$B_LOCK_DIR/pid" ] && [ ! -L "$B_LOCK_DIR/pid" ]; then
			B_LOCK_PID=$(LC_ALL=C head -c 32 "$B_LOCK_DIR/pid" 2>/dev/null | tr -d '\r\n' || true)
		fi
		B_LOCK_ALIVE=0
		if b_digits_only "$B_LOCK_PID" && [ "${#B_LOCK_PID}" -le 10 ]; then
			b_normalize_digits "$B_LOCK_PID"
			B_LOCK_PID=$B_NORM
			if [ "$B_LOCK_PID" -gt 1 ] && kill -0 "$B_LOCK_PID" 2>/dev/null; then
				B_LOCK_ALIVE=1
			fi
		fi
		if [ "$B_LOCK_ALIVE" = 1 ]; then
			b_fail LOCKED 25 lock_held
		fi

		# Stale lock: remove only the exact lock directory and retry once.
		case "$B_LOCK_DIR" in
			"$B_STAGE_BASE"/.deploy.lock) ;;
			*) b_fail LOCKED 25 lock_conflict ;;
		esac
		if [ -f "$B_LOCK_DIR/pid" ] && [ ! -L "$B_LOCK_DIR/pid" ]; then
			rm -f "$B_LOCK_DIR/pid" 2>/dev/null || b_fail LOCKED 25 lock_stale_cleanup
		elif [ -e "$B_LOCK_DIR/pid" ] || [ -L "$B_LOCK_DIR/pid" ]; then
			b_fail LOCKED 25 lock_stale_cleanup
		fi
		rmdir "$B_LOCK_DIR" 2>/dev/null || b_fail LOCKED 25 lock_stale_cleanup
		if ! mkdir "$B_LOCK_DIR" 2>/dev/null; then
			b_fail LOCKED 25 lock_held
		fi
	fi

	if ! printf '%s\n' "$$" > "$B_LOCK_DIR/pid" 2>/dev/null; then
		rm -f "$B_LOCK_DIR/pid" 2>/dev/null || true
		rmdir "$B_LOCK_DIR" 2>/dev/null || true
		b_fail PERM_DENIED 23 lock_write_failed
	fi
	if ! chmod 600 "$B_LOCK_DIR/pid" 2>/dev/null; then
		rm -f "$B_LOCK_DIR/pid" 2>/dev/null || true
		rmdir "$B_LOCK_DIR" 2>/dev/null || true
		b_fail PERM_DENIED 23 lock_write_failed
	fi
	B_OWN_LOCK=1
}

# b_release_lock: remove lock only if its pid file still contains our PID.
b_release_lock() {
	[ "${B_OWN_LOCK:-0}" = 1 ] || return 0
	B_RL_DIR=$B_LOCK_DIR
	if b_stage_base_sane && [ "$B_RL_DIR" = "$B_STAGE_BASE/.deploy.lock" ] && [ -d "$B_RL_DIR" ] && [ ! -L "$B_RL_DIR" ]; then
		if [ -f "$B_RL_DIR/pid" ] && [ ! -L "$B_RL_DIR/pid" ]; then
			B_RL_PID=$(LC_ALL=C head -c 32 "$B_RL_DIR/pid" 2>/dev/null | tr -d '\r\n' || true)
			if [ "$B_RL_PID" = "$$" ]; then
				rm -f "$B_RL_DIR/pid" 2>/dev/null || true
				rmdir "$B_RL_DIR" 2>/dev/null || true
			fi
		fi
	fi
	B_OWN_LOCK=0
	return 0
}

# b_ensure_tmpdir: private cache temp dir for bounded command captures.
b_ensure_tmpdir() {
	if [ -n "${B_TMP_DIR:-}" ] && [ -d "$B_TMP_DIR" ]; then
		return 0
	fi
	B_CACHE_BASE="$B_HOME/.cache"
	if [ ! -d "$B_CACHE_BASE" ]; then
		mkdir -p "$B_CACHE_BASE" 2>/dev/null || b_fail PERM_DENIED 23 temp_dir_failed
		chmod 700 "$B_CACHE_BASE" 2>/dev/null || true
		B_CACHE_CREATED=1
	fi
	B_TMP_DIR=$(mktemp -d "$B_CACHE_BASE/artemis-bootstrap.XXXXXX" 2>/dev/null) || b_fail PERM_DENIED 23 temp_dir_failed
	if [ -z "$B_TMP_DIR" ]; then
		b_fail PERM_DENIED 23 temp_dir_failed
	fi
	chmod 700 "$B_TMP_DIR" 2>/dev/null || true
	B_TMP_CREATED=1
	return 0
}

b_cleanup_tmpdir() {
	if [ "${B_TMP_CREATED:-0}" = 1 ]; then
		B_CT_DIR=${B_TMP_DIR:-}
		if [ -n "$B_CT_DIR" ] && [ -n "${B_HOME:-}" ] && [ "$B_HOME" != "/" ]; then
			case "$B_CT_DIR" in
				"$B_HOME"/.cache/artemis-bootstrap.*)
					if [ "${B_CT_DIR%/*}" = "$B_HOME/.cache" ]; then
						rm -f "$B_CT_DIR/b-out" "$B_CT_DIR/b-err" "$B_CT_DIR/b-pid" 2>/dev/null || true
						rmdir "$B_CT_DIR" 2>/dev/null || true
					fi
					;;
			esac
		fi
		B_TMP_CREATED=0
		B_TMP_DIR=
	fi
	if [ "${B_CACHE_CREATED:-0}" = 1 ] && [ -n "${B_CACHE_BASE:-}" ] && [ -n "${B_HOME:-}" ] && [ "$B_HOME" != "/" ]; then
		if [ "$B_CACHE_BASE" = "$B_HOME/.cache" ] && [ -d "$B_CACHE_BASE" ]; then
			rmdir "$B_CACHE_BASE" 2>/dev/null || true
		fi
		B_CACHE_CREATED=0
	fi
	return 0
}

# b_sleep_init: use 0.2s ticks when sleep supports fractions, else 1s ticks.
b_sleep_init() {
	if [ "${B_SLEEP_INIT:-0}" = 1 ]; then
		return 0
	fi
	B_SLEEP_INIT=1
	if sleep 0.2 >/dev/null 2>&1; then
		B_SLEEP_TICKS=5
		B_SLEEP_ARG=0.2
	else
		B_SLEEP_TICKS=1
		B_SLEEP_ARG=1
	fi
	return 0
}

# b_run_bounded TIMEOUT CMD [ARGS...]
# Runs CMD in the background with captured output, waits at most TIMEOUT
# seconds, and kills only the direct child PID on timeout. Results in:
#   B_RB_STATUS (exit status, 124 on timeout), B_RB_TIMEDOUT, B_RB_LINE
#   (first output line, max 128 bytes, CR removed).
b_run_bounded() {
	B_RB_LIMIT=$1
	shift
	B_RB_STATUS=0
	B_RB_TIMEDOUT=0
	B_RB_LINE=
	b_ensure_tmpdir
	B_RB_OUT="$B_TMP_DIR/b-out"
	B_RB_ERR="$B_TMP_DIR/b-err"
	: > "$B_RB_OUT" 2>/dev/null || b_fail PERM_DENIED 23 temp_file_failed
	: > "$B_RB_ERR" 2>/dev/null || b_fail PERM_DENIED 23 temp_file_failed

	"$@" >"$B_RB_OUT" 2>"$B_RB_ERR" &
	B_RB_PID=$!

	b_sleep_init
	B_RB_MAX=$((B_RB_LIMIT * B_SLEEP_TICKS))
	B_RB_I=0
	while [ "$B_RB_I" -lt "$B_RB_MAX" ]; do
		if ! kill -0 "$B_RB_PID" 2>/dev/null; then
			break
		fi
		sleep "$B_SLEEP_ARG" 2>/dev/null || sleep 1
		B_RB_I=$((B_RB_I + 1))
	done

	if kill -0 "$B_RB_PID" 2>/dev/null; then
		B_RB_TIMEDOUT=1
		kill -TERM "$B_RB_PID" 2>/dev/null || true
		B_RB_J=0
		B_RB_GRACE=$((2 * B_SLEEP_TICKS))
		while [ "$B_RB_J" -lt "$B_RB_GRACE" ]; do
			if ! kill -0 "$B_RB_PID" 2>/dev/null; then
				break
			fi
			sleep "$B_SLEEP_ARG" 2>/dev/null || sleep 1
			B_RB_J=$((B_RB_J + 1))
		done
		if kill -0 "$B_RB_PID" 2>/dev/null; then
			kill -KILL "$B_RB_PID" 2>/dev/null || true
		fi
		wait "$B_RB_PID" 2>/dev/null || true
		B_RB_STATUS=124
	else
		if wait "$B_RB_PID" 2>/dev/null; then
			B_RB_STATUS=0
		else
			B_RB_STATUS=$?
		fi
	fi
	B_RB_PID=

	B_RB_LINE=$(LC_ALL=C head -n 1 "$B_RB_OUT" 2>/dev/null | LC_ALL=C cut -c 1-128 2>/dev/null | tr -d '\r' 2>/dev/null || true)
	return 0
}

# b_find_systemctl: PATH lookup, or test hook when enabled.
b_find_systemctl() {
	if [ "$B_TEST_HOOKS" = 1 ] && [ -n "${ARTEMIS_BOOTSTRAP_TEST_SYSTEMCTL:-}" ]; then
		B_SYSTEMCTL=$ARTEMIS_BOOTSTRAP_TEST_SYSTEMCTL
	else
		B_SYSTEMCTL=$(command -v systemctl 2>/dev/null || true)
	fi
}

# b_has_systemd: usable systemd user session (bounded show-environment probe).
b_has_systemd() {
	if [ "${B_SYSTEMD_CHECKED:-0}" = 1 ]; then
		return 0
	fi
	B_SYSTEMD_CHECKED=1
	B_HAS_SYSTEMD=0
	b_find_systemctl
	if [ -z "$B_SYSTEMCTL" ] || [ ! -x "$B_SYSTEMCTL" ]; then
		return 0
	fi
	if [ -z "${XDG_RUNTIME_DIR:-}" ]; then
		B_HS_UID=$(id -u 2>/dev/null || true)
		if b_digits_only "$B_HS_UID" && [ -d "/run/user/$B_HS_UID" ]; then
			XDG_RUNTIME_DIR="/run/user/$B_HS_UID"
			export XDG_RUNTIME_DIR
		fi
	fi
	b_run_bounded 20 "$B_SYSTEMCTL" --user show-environment
	if [ "$B_RB_STATUS" = 0 ]; then
		B_HAS_SYSTEMD=1
	fi
	return 0
}

# b_unit_marked PATH: unit was written by this bootstrapper.
b_unit_marked() {
	[ -f "$1" ] || return 1
	grep -q '^# Managed by Artemis SSH bootstrap$' "$1" 2>/dev/null
}

# b_detect_managed_unit: find our marked unit (default, or deploy fallback).
b_detect_managed_unit() {
	B_MANAGED_UNIT=
	B_UNIT_PATH=
	B_DMU_DEFAULT="$B_UNIT_DIR/$B_UNIT_DEFAULT"
	B_DMU_ALT="$B_UNIT_DIR/$B_UNIT_ALT"
	if [ -f "$B_DMU_DEFAULT" ] && b_unit_marked "$B_DMU_DEFAULT"; then
		B_MANAGED_UNIT=$B_UNIT_DEFAULT
		B_UNIT_PATH=$B_DMU_DEFAULT
		return 0
	fi
	if [ -f "$B_DMU_ALT" ] && b_unit_marked "$B_DMU_ALT"; then
		B_MANAGED_UNIT=$B_UNIT_ALT
		B_UNIT_PATH=$B_DMU_ALT
	fi
	return 0
}

# b_select_unit_for_write: choose default or -deploy, fail UNIT_CONFLICT.
b_select_unit_for_write() {
	B_SUW_DEFAULT="$B_UNIT_DIR/$B_UNIT_DEFAULT"
	B_SUW_ALT="$B_UNIT_DIR/$B_UNIT_ALT"
	B_WRITE_UNIT=
	B_WRITE_UNIT_PATH=
	if [ -e "$B_SUW_DEFAULT" ] || [ -L "$B_SUW_DEFAULT" ]; then
		if [ -f "$B_SUW_DEFAULT" ] && b_unit_marked "$B_SUW_DEFAULT"; then
			B_WRITE_UNIT=$B_UNIT_DEFAULT
		elif [ -e "$B_SUW_ALT" ] || [ -L "$B_SUW_ALT" ]; then
			if [ -f "$B_SUW_ALT" ] && b_unit_marked "$B_SUW_ALT"; then
				B_WRITE_UNIT=$B_UNIT_ALT
			else
				b_fail UNIT_CONFLICT 32 unit_conflict
			fi
		else
			B_WRITE_UNIT=$B_UNIT_ALT
		fi
	else
		if [ -f "$B_SUW_ALT" ] && b_unit_marked "$B_SUW_ALT"; then
			B_WRITE_UNIT=$B_UNIT_ALT
		else
			B_WRITE_UNIT=$B_UNIT_DEFAULT
		fi
	fi
	B_WRITE_UNIT_PATH="$B_UNIT_DIR/$B_WRITE_UNIT"
}

# b_unit_is_active UNIT: B_UNIT_ACTIVE=1 when systemd says active.
b_unit_is_active() {
	B_UIA_UNIT=$1
	B_UNIT_ACTIVE=0
	if [ "$B_HAS_SYSTEMD" != 1 ] || [ -z "$B_SYSTEMCTL" ]; then
		return 0
	fi
	b_run_bounded 20 "$B_SYSTEMCTL" --user is-active --quiet "$B_UIA_UNIT"
	if [ "$B_RB_STATUS" = 0 ]; then
		B_UNIT_ACTIVE=1
	fi
	return 0
}

# b_unit_main_pid UNIT: MainPID into B_UNIT_MAIN_PID (0 when unavailable).
b_unit_main_pid() {
	B_UMP_UNIT=$1
	B_UNIT_MAIN_PID=0
	if [ "$B_HAS_SYSTEMD" != 1 ] || [ -z "$B_SYSTEMCTL" ]; then
		return 0
	fi
	b_run_bounded 20 "$B_SYSTEMCTL" --user show -p MainPID --value "$B_UMP_UNIT"
	if [ "$B_RB_STATUS" = 0 ] && b_digits_only "$B_RB_LINE" && [ "${#B_RB_LINE}" -le 10 ]; then
		b_normalize_digits "$B_RB_LINE"
		if [ "$B_NORM" -gt 0 ]; then
			B_UNIT_MAIN_PID=$B_NORM
		fi
	fi
	return 0
}

# b_read_pidfile FILE: strict numeric pidfile into B_PIDFILE_VALUE.
b_read_pidfile() {
	B_RP_FILE=$1
	B_PIDFILE_VALUE=
	if [ -L "$B_RP_FILE" ] || [ ! -f "$B_RP_FILE" ]; then
		return 1
	fi
	B_RP_RAW=$(LC_ALL=C head -c 32 "$B_RP_FILE" 2>/dev/null || true)
	if [ -z "$B_RP_RAW" ]; then
		return 1
	fi
	case "$B_RP_RAW" in
		*"$B_NL"*|*"$B_CR"*|*"$B_TAB"*|*" "*) return 1 ;;
	esac
	b_digits_only "$B_RP_RAW" || return 1
	[ "${#B_RP_RAW}" -le 10 ] || return 1
	b_normalize_digits "$B_RP_RAW"
	B_PIDFILE_VALUE=$B_NORM
	return 0
}

# b_pid_matches PID STATE_DIR
# Fail closed unless PID is alive, owned by us (or root), has an artemisd
# argv[0], and (when STATE_DIR is non-empty) carries that state dir.
b_pid_matches() {
	B_PM_PID=${1:-}
	B_PM_STATE=${2:-}
	b_digits_only "$B_PM_PID" || return 1
	[ "${#B_PM_PID}" -le 10 ] || return 1
	b_normalize_digits "$B_PM_PID"
	B_PM_PID=$B_NORM
	[ "$B_PM_PID" -gt 1 ] || return 1
	if [ "$B_PM_PID" = "$$" ]; then
		return 1
	fi
	kill -0 "$B_PM_PID" 2>/dev/null || return 1

	B_PM_PROC="$B_PROC_DIR/$B_PM_PID"
	[ -d "$B_PM_PROC" ] || return 1
	if [ -z "${B_UID_NUM:-}" ]; then
		return 1
	fi
	b_path_owner "$B_PM_PROC" || return 1
	B_PM_OWNER=$B_OWNER
	if [ "$B_PM_OWNER" != "$B_UID_NUM" ] && [ "$B_PM_OWNER" != "0" ]; then
		return 1
	fi

	B_PM_CMDLINE="$B_PM_PROC/cmdline"
	if [ ! -f "$B_PM_CMDLINE" ]; then
		return 1
	fi
	B_PM_TARGET=$B_PM_STATE
	if LC_ALL=C tr '\000' '\n' < "$B_PM_CMDLINE" 2>/dev/null | B_PM_TARGET="$B_PM_TARGET" LC_ALL=C awk '
		BEGIN {
			target = ENVIRON["B_PM_TARGET"]
			want = (target != "")
			found = 0
			state_ok = 0
			prev = 0
		}
		{
			line = $0
			if (line == "artemisd" || (length(line) >= 9 && substr(line, length(line) - 8) == "/artemisd")) {
				found = 1
			}
			if (want) {
				if (prev == 1) {
					if (line == target) {
						state_ok = 1
					}
					prev = 0
				}
				if (line == "--state-dir") {
					prev = 1
				} else if (index(line, "--state-dir=") == 1) {
					if (substr(line, 13) == target) {
						state_ok = 1
					}
				}
			}
		}
		END {
			if (found && (!want || state_ok)) {
				exit 0
			}
			exit 1
		}
	' 2>/dev/null; then
		return 0
	fi
	return 1
}

# b_stop_pid PID STATE_DIR: SIGTERM, wait up to 15s, re-verify, SIGKILL.
# Returns 1 only when the process is still alive after the kill escalation.
b_stop_pid() {
	B_SP_PID=$1
	B_SP_STATE=$2
	if ! b_pid_matches "$B_SP_PID" "$B_SP_STATE"; then
		# Already gone or identity changed: never signal an unverified PID.
		return 0
	fi
	kill -TERM "$B_SP_PID" 2>/dev/null || true
	B_SP_I=0
	while [ "$B_SP_I" -lt 15 ]; do
		if ! kill -0 "$B_SP_PID" 2>/dev/null; then
			return 0
		fi
		sleep 1 2>/dev/null || true
		B_SP_I=$((B_SP_I + 1))
	done
	if ! kill -0 "$B_SP_PID" 2>/dev/null; then
		return 0
	fi
	# Re-check identity immediately before the unavoidable SIGKILL.
	if b_pid_matches "$B_SP_PID" "$B_SP_STATE"; then
		kill -KILL "$B_SP_PID" 2>/dev/null || true
	else
		return 0
	fi
	B_SP_J=0
	while [ "$B_SP_J" -lt 20 ]; do
		if ! kill -0 "$B_SP_PID" 2>/dev/null; then
			return 0
		fi
		sleep 0.1 2>/dev/null || sleep 1
		B_SP_J=$((B_SP_J + 1))
	done
	return 1
}

# b_detect_running_state: unit activity + pidfile match for this state dir.
b_detect_running_state() {
	B_UNIT_ACTIVE=0
	B_UNIT_MAIN_PID=0
	B_PIDFILE_PID=
	B_PIDFILE_MATCHED=0
	if [ "${B_HAS_SYSTEMD:-0}" = 1 ] && [ -n "${B_MANAGED_UNIT:-}" ]; then
		b_unit_is_active "$B_MANAGED_UNIT"
		if [ "$B_UNIT_ACTIVE" = 1 ]; then
			b_unit_main_pid "$B_MANAGED_UNIT"
		fi
	fi
	B_DRS_PIDFILE="$B_STATE_DIR/ssh-server.pid"
	if b_read_pidfile "$B_DRS_PIDFILE"; then
		B_DRS_PID=$B_PIDFILE_VALUE
		if b_pid_matches "$B_DRS_PID" "$B_STATE_DIR"; then
			B_PIDFILE_PID=$B_DRS_PID
			B_PIDFILE_MATCHED=1
		fi
	fi
	return 0
}

# b_stop_old_unmanaged SKIP_PID: stop verified pidfile/existing PIDs.
b_stop_old_unmanaged() {
	B_SOU_SKIP=${1:-0}
	if [ "${B_PIDFILE_MATCHED:-0}" = 1 ] && [ -n "${B_PIDFILE_PID:-}" ]; then
		if [ "$B_PIDFILE_PID" != "$B_SOU_SKIP" ]; then
			if b_pid_matches "$B_PIDFILE_PID" "$B_STATE_DIR"; then
				if ! b_stop_pid "$B_PIDFILE_PID" "$B_STATE_DIR"; then
					b_fail STOP_TIMEOUT 29 stop_timeout
				fi
			fi
		fi
	fi
	if [ "${B_EXISTING_PID_MATCHED:-0}" = 1 ] && [ -n "${B_EXISTING_PID:-}" ] && [ "$B_EXISTING_PID" != 0 ]; then
		if [ "$B_EXISTING_PID" != "$B_SOU_SKIP" ] && [ "$B_EXISTING_PID" != "${B_PIDFILE_PID:-}" ]; then
			if b_pid_matches "$B_EXISTING_PID" "$B_STATE_DIR"; then
				if ! b_stop_pid "$B_EXISTING_PID" "$B_STATE_DIR"; then
					b_fail STOP_TIMEOUT 29 stop_timeout
				fi
			fi
		fi
	fi
	return 0
}

# b_sd_escape STRING: escape for systemd double-quoted values.
# Backslash, double-quote, dollar (literal $$) and percent (specifier %%).
b_sd_escape() {
	B_SDE_RAW=${1:-}
	B_SDE_ESC=$(printf '%s' "$B_SDE_RAW" | LC_ALL=C sed -e 's/\\/\\\\/g' -e 's/"/\\"/g' -e 's/\$/$$/g' -e 's/%/%%/g' 2>/dev/null || true)
	B_SD_ESC=$B_SDE_ESC
}

b_dump_start_log() {
	B_DSL_LOG="$B_STATE_DIR/logs/artemisd.log"
	[ -f "$B_DSL_LOG" ] || return 0
	if command -v tail >/dev/null 2>&1; then
		if tail -c 4096 "$B_DSL_LOG" >&2 2>/dev/null; then
			printf '\n' >&2 2>/dev/null || true
		else
			tail -n 20 "$B_DSL_LOG" >&2 2>/dev/null || true
		fi
	fi
	return 0
}

b_cleanup_remove_pidfile_if_matches() {
	B_CRP_PID=$1
	[ -n "${B_STATE_DIR:-}" ] || return 0
	b_digits_only "$B_CRP_PID" || return 0
	B_CRP_FILE="$B_STATE_DIR/ssh-server.pid"
	[ -f "$B_CRP_FILE" ] && [ ! -L "$B_CRP_FILE" ] || return 0
	B_CRP_VAL=$(LC_ALL=C head -c 32 "$B_CRP_FILE" 2>/dev/null | tr -d '\r\n' || true)
	if [ "$B_CRP_VAL" = "$B_CRP_PID" ]; then
		rm -f "$B_CRP_FILE" 2>/dev/null || true
	fi
	return 0
}

# b_cleanup: EXIT/signal trap. Never alters the exit status.
b_cleanup() {
	B_RC=$?
	trap - EXIT HUP INT TERM

	# Stop a bounded-runner child if we were interrupted while it was active.
	if [ -n "${B_RB_PID:-}" ]; then
		kill -TERM "$B_RB_PID" 2>/dev/null || true
		B_RB_PID=
	fi

	if [ -n "${B_UNIT_TMP:-}" ] && [ -n "${B_UNIT_DIR:-}" ] && [ -n "${B_HOME:-}" ] && [ -n "${B_WRITE_UNIT:-}" ]; then
		if [ "$B_UNIT_TMP" = "$B_UNIT_DIR/$B_WRITE_UNIT.tmp.$$" ]; then
			rm -f "$B_UNIT_TMP" 2>/dev/null || true
		fi
		B_UNIT_TMP=
	fi

	if [ -n "${B_BACKUP_TMP:-}" ] && [ -n "${B_TARGET_BIN:-}" ] && [ -n "${B_HOME:-}" ]; then
		if [ "$B_BACKUP_TMP" = "$B_TARGET_BIN.previous.tmp.$$" ]; then
			rm -f "$B_BACKUP_TMP" 2>/dev/null || true
		fi
		B_BACKUP_TMP=
	fi

	if [ -n "${B_PIDFILE_TMP:-}" ] && [ -n "${B_STATE_DIR:-}" ]; then
		if [ "$B_PIDFILE_TMP" = "$B_STATE_DIR/.ssh-server.pid.tmp.$$" ]; then
			rm -f "$B_PIDFILE_TMP" 2>/dev/null || true
		fi
		B_PIDFILE_TMP=
	fi

	if [ -n "${B_SPAWN_PID:-}" ] && [ "$B_SPAWN_PID" != 0 ] && b_digits_only "$B_SPAWN_PID"; then
		if ! kill -0 "$B_SPAWN_PID" 2>/dev/null; then
			b_cleanup_remove_pidfile_if_matches "$B_SPAWN_PID" || true
			B_SPAWN_PID=0
		fi
	fi

	b_cleanup_tmpdir || true

	if [ -n "${B_STAGE_CLEANUP_DIR:-}" ]; then
		b_safe_rm_stage_dir "$B_STAGE_CLEANUP_DIR" || true
		B_STAGE_CLEANUP_DIR=
	fi

	b_release_lock || true

	if [ "$B_RC" -ne 0 ] && [ "${B_ERR_EMITTED:-0}" = 0 ]; then
		B_CLEAN_RC_HEX=$(b_hex "$B_RC" 2>/dev/null || true)
		if [ -z "$B_CLEAN_RC_HEX" ]; then
			B_CLEAN_RC_HEX=31
		fi
		printf 'ARTEMIS_ERROR UNEXPECTED %s\n' "$B_CLEAN_RC_HEX" || true
	fi

	trap - EXIT HUP INT TERM
	exit "$B_RC"
}

# ---- modes ---------------------------------------------------------------

cmd_stage_dir() {
	if [ "$#" -ne 0 ]; then
		b_fail UNEXPECTED 1 usage_stage_dir
	fi
	b_resolve_home
	b_ensure_stage_base
	B_NEW_STAGE=$(mktemp -d "$B_STAGE_BASE/run.XXXXXX" 2>/dev/null) || b_fail PERM_DENIED 23 stage_mkdir_failed
	if ! b_valid_stage_dir "$B_NEW_STAGE"; then
		b_safe_rm_stage_dir "$B_NEW_STAGE" || true
		b_fail PERM_DENIED 23 stage_mkdir_failed
	fi
	if ! chmod 700 "$B_NEW_STAGE" 2>/dev/null; then
		b_safe_rm_stage_dir "$B_NEW_STAGE" || true
		b_fail PERM_DENIED 23 stage_chmod_failed
	fi
	printf 'FACT stage_dir %s\n' "$(b_hex "$B_NEW_STAGE")"
	printf 'ARTEMIS_READY 1\n'
}

cmd_cleanup_stage() {
	if [ "$#" -ne 1 ]; then
		b_fail UNEXPECTED 1 usage_cleanup_stage
	fi
	b_resolve_home
	B_CS_PATH=$1
	b_map_stage_path "$B_CS_PATH" || b_fail PATH_INVALID 24 invalid_stage_dir
	B_CS_PATH=$B_MSP_OUT
	if [ -L "$B_CS_PATH" ]; then
		b_fail PATH_INVALID 24 invalid_stage_dir
	fi
	if [ ! -e "$B_CS_PATH" ]; then
		printf 'ARTEMIS_READY 1\n'
		return 0
	fi
	if [ ! -d "$B_CS_PATH" ]; then
		b_fail PATH_INVALID 24 invalid_stage_dir
	fi
	if ! b_safe_rm_stage_dir "$B_CS_PATH"; then
		b_fail PERM_DENIED 23 stage_remove_failed
	fi
	printf 'ARTEMIS_READY 1\n'
}

cmd_probe() {
	# OS check is deliberately first: a non-Linux host must get no writes.
	B_OS=$(b_uname_s)
	printf 'FACT os %s\n' "$(b_hex "$B_OS")"
	if [ "$B_OS" != "Linux" ]; then
		b_fail OS_UNSUPPORTED 20 unsupported_os
	fi

	B_UNAME_M_VALUE=$(b_uname_m)
	case "$B_UNAME_M_VALUE" in
		x86_64|amd64) B_ARCH=amd64 ;;
		aarch64|arm64) B_ARCH=arm64 ;;
		*) b_fail ARCH_UNSUPPORTED 21 "$B_UNAME_M_VALUE" ;;
	esac
	printf 'FACT arch %s\n' "$(b_hex "$B_ARCH")"

	if [ "$#" -ne 2 ]; then
		b_fail UNEXPECTED 1 usage_probe
	fi
	B_STATE_ARG=$1
	B_PORT_ARG=$2
	b_valid_safe "$B_PORT_ARG" || b_fail PORT_INVALID 28 invalid_port
	b_valid_port "$B_PORT_ARG" || b_fail PORT_INVALID 28 invalid_port
	b_normalize_digits "$B_PORT_ARG"
	B_PORT=$B_NORM
	b_valid_safe "$B_STATE_ARG" || b_fail PATH_INVALID 24 invalid_state_dir

	b_resolve_home
	b_resolve_state_dir "$B_STATE_ARG"
	b_init_uid

	printf 'FACT home %s\n' "$(b_hex "$B_HOME")"
	printf 'FACT state_dir %s\n' "$(b_hex "$B_STATE_DIR")"
	printf 'FACT bin_path %s\n' "$(b_hex "$B_TARGET_BIN")"
	printf 'FACT xdg_config %s\n' "$(b_hex "$B_XDG_CONFIG")"
	printf 'FACT uid %s\n' "$(b_hex "$B_UID_NUM")"
	if [ "$B_UID_NUM" = "0" ]; then
		printf 'FACT root %s\n' "$(b_hex 1)"
	else
		printf 'FACT root %s\n' "$(b_hex 0)"
	fi

	if [ -e "$B_STATE_DIR" ] || [ -L "$B_STATE_DIR" ]; then
		if [ -L "$B_STATE_DIR" ] || [ ! -d "$B_STATE_DIR" ]; then
			b_fail PATH_INVALID 24 state_not_dir
		fi
	fi

	B_NEAREST=$B_STATE_DIR
	while [ ! -d "$B_NEAREST" ]; do
		B_PARENT=$(dirname "$B_NEAREST" 2>/dev/null || true)
		if [ -z "$B_PARENT" ] || [ "$B_PARENT" = "$B_NEAREST" ]; then
			b_fail PATH_INVALID 24 state_parent_invalid
		fi
		B_NEAREST=$B_PARENT
	done

	if [ -d "$B_STATE_DIR" ]; then
		if ! b_path_owner "$B_STATE_DIR"; then
			b_fail PERM_DENIED 23 stat_failed
		fi
		if [ "$B_OWNER" != "$B_UID_NUM" ] && [ "$B_UID_NUM" != "0" ]; then
			b_fail PERM_DENIED 23 state_owner_mismatch
		fi
	fi

	if [ ! -w "$B_NEAREST" ]; then
		b_fail PERM_DENIED 23 state_not_writable
	fi

	if command -v df >/dev/null 2>&1; then
		B_FREE_KB=$(df -Pk "$B_NEAREST" 2>/dev/null | LC_ALL=C awk 'NR == 2 { print $4; exit }' 2>/dev/null || true)
		if b_digits_only "$B_FREE_KB"; then
			B_FREE_BYTES=$(LC_ALL=C awk -v kb="$B_FREE_KB" 'BEGIN { printf "%.0f", kb * 1024 }' 2>/dev/null || true)
			if b_digits_only "$B_FREE_BYTES"; then
				printf 'FACT free_bytes %s\n' "$(b_hex "$B_FREE_BYTES")"
			fi
		fi
	fi

	B_BIN_EXISTS=0
	if [ -f "$B_TARGET_BIN" ] && [ ! -L "$B_TARGET_BIN" ] && [ -x "$B_TARGET_BIN" ]; then
		B_BIN_EXISTS=1
	fi
	printf 'FACT bin_exists %s\n' "$(b_hex "$B_BIN_EXISTS")"

	B_BIN_VERSION=
	if [ "$B_BIN_EXISTS" = 1 ]; then
		b_run_bounded 10 "$B_TARGET_BIN" --version
		if [ "$B_RB_STATUS" = 0 ]; then
			B_BIN_VERSION=$(printf '%s' "$B_RB_LINE" | LC_ALL=C tr -cd '0-9A-Za-z.+-' 2>/dev/null || true)
			if [ "${#B_BIN_VERSION}" -gt 128 ]; then
				B_BIN_VERSION=$(printf '%s' "$B_BIN_VERSION" | LC_ALL=C cut -c 1-128 2>/dev/null || true)
			fi
		fi
	fi
	printf 'FACT bin_version %s\n' "$(b_hex "$B_BIN_VERSION")"

	B_PATH_BIN=$(command -v artemisd 2>/dev/null || true)
	if [ -z "$B_PATH_BIN" ] || [ ! -x "$B_PATH_BIN" ]; then
		B_PATH_BIN=
	fi
	printf 'FACT path_bin %s\n' "$(b_hex "$B_PATH_BIN")"

	b_has_systemd
	b_detect_managed_unit
	b_detect_running_state

	B_RUNNING=0
	B_RUN_PID=0
	if [ "$B_UNIT_ACTIVE" = 1 ]; then
		B_RUNNING=1
		if [ "$B_UNIT_MAIN_PID" -gt 0 ] 2>/dev/null; then
			B_RUN_PID=$B_UNIT_MAIN_PID
		elif [ "$B_PIDFILE_MATCHED" = 1 ]; then
			B_RUN_PID=$B_PIDFILE_PID
		fi
	elif [ "$B_PIDFILE_MATCHED" = 1 ]; then
		B_RUNNING=1
		B_RUN_PID=$B_PIDFILE_PID
	fi

	if [ "$B_HAS_SYSTEMD" = 1 ]; then
		B_SUPERVISOR=systemd
	else
		B_SUPERVISOR=nohup
	fi
	if [ "$B_UNIT_ACTIVE" = 1 ]; then
		B_SUPERVISOR=systemd
	elif [ "$B_PIDFILE_MATCHED" = 1 ]; then
		B_SUPERVISOR=nohup
	fi

	printf 'FACT running %s\n' "$(b_hex "$B_RUNNING")"
	printf 'FACT pid %s\n' "$(b_hex "$B_RUN_PID")"
	printf 'FACT unit %s\n' "$(b_hex "$B_MANAGED_UNIT")"
	printf 'FACT supervisor %s\n' "$(b_hex "$B_SUPERVISOR")"
	printf 'ARTEMIS_READY 1\n'
	return 0
}

cmd_apply() {
	if [ "$#" -lt 7 ] || [ "$#" -gt 8 ]; then
		b_fail UNEXPECTED 1 usage_apply
	fi

	B_DO_INSTALL=$1
	B_STAGE_DIR_ARG=$2
	B_EXPECT_SIZE=$3
	B_EXPECT_SHA=$4
	B_STATE_ARG=$5
	B_PORT_ARG=$6
	B_EXISTING_PID_ARG=$7
	if [ "$#" -eq 8 ]; then
		B_EXISTING_BIN_ARG=$8
	else
		B_EXISTING_BIN_ARG=
	fi

	case "$B_DO_INSTALL" in
		0|1) ;;
		*) b_fail PATH_INVALID 24 invalid_do_install ;;
	esac

	b_valid_safe "$B_PORT_ARG" || b_fail PORT_INVALID 28 invalid_port
	b_valid_port "$B_PORT_ARG" || b_fail PORT_INVALID 28 invalid_port
	b_normalize_digits "$B_PORT_ARG"
	B_PORT=$B_NORM

	b_valid_safe "$B_STATE_ARG" || b_fail PATH_INVALID 24 invalid_state_dir
	b_resolve_home
	b_resolve_state_dir "$B_STATE_ARG"
	b_init_uid

	b_digits_only "$B_EXISTING_PID_ARG" || b_fail PATH_INVALID 24 invalid_existing_pid
	[ "${#B_EXISTING_PID_ARG}" -le 10 ] || b_fail PATH_INVALID 24 invalid_existing_pid
	b_normalize_digits "$B_EXISTING_PID_ARG"
	B_EXISTING_PID=$B_NORM

	if [ -n "$B_EXISTING_BIN_ARG" ]; then
		b_valid_safe "$B_EXISTING_BIN_ARG" || b_fail PATH_INVALID 24 invalid_existing_bin
		case "$B_EXISTING_BIN_ARG" in
			/*) ;;
			*) b_fail PATH_INVALID 24 invalid_existing_bin ;;
		esac
		[ "$B_EXISTING_BIN_ARG" != "/" ] || b_fail PATH_INVALID 24 invalid_existing_bin
		B_EXISTING_BIN=$B_EXISTING_BIN_ARG
	fi

	if [ "$B_DO_INSTALL" = 1 ]; then
		b_map_stage_path "$B_STAGE_DIR_ARG" || b_fail PATH_INVALID 24 invalid_stage_dir
		B_STAGE_DIR_ARG=$B_MSP_OUT
		B_STAGE_CLEANUP_DIR=$B_STAGE_DIR_ARG
		b_valid_safe "$B_EXPECT_SIZE" || b_fail SIZE_MISMATCH 31 invalid_size
		b_valid_safe "$B_EXPECT_SHA" || b_fail HASH_MISMATCH 26 invalid_hash
	else
		if [ -n "$B_STAGE_DIR_ARG" ]; then
			b_valid_safe "$B_STAGE_DIR_ARG" || b_fail PATH_INVALID 24 invalid_stage_dir
		fi
	fi

	b_ensure_stage_base
	b_acquire_lock
	printf 'STAGE verify\n'

	if [ "$B_DO_INSTALL" = 1 ]; then
		if [ ! -d "$B_STAGE_DIR_ARG" ] || [ -L "$B_STAGE_DIR_ARG" ]; then
			b_fail PATH_INVALID 24 invalid_stage_dir
		fi
		# From here on, cleanup removes the staged directory on success/failure.
		B_STAGED_FILE="$B_STAGE_DIR_ARG/artemisd"
		if [ ! -f "$B_STAGED_FILE" ] || [ -L "$B_STAGED_FILE" ]; then
			b_fail PATH_INVALID 24 staged_file_invalid
		fi

		b_valid_positive_digits "$B_EXPECT_SIZE" || b_fail SIZE_MISMATCH 31 invalid_size
		b_normalize_digits "$B_EXPECT_SIZE"
		B_EXPECT_SIZE_CANON=$B_NORM

		B_ACTUAL_SIZE=$(wc -c < "$B_STAGED_FILE" 2>/dev/null | tr -d ' \t\r\n' || true)
		b_digits_only "$B_ACTUAL_SIZE" || b_fail SIZE_MISMATCH 31 size_read_failed
		b_normalize_digits "$B_ACTUAL_SIZE"
		if [ "$B_NORM" != "$B_EXPECT_SIZE_CANON" ]; then
			b_fail SIZE_MISMATCH 31 size_mismatch
		fi

		B_HASH_CHECKED=0
		B_HASH_TOOL_AVAILABLE=0
		B_HASH_RAW=
		if command -v sha256sum >/dev/null 2>&1; then
			B_HASH_TOOL_AVAILABLE=1
			if B_HASH_RAW=$(LC_ALL=C sha256sum "$B_STAGED_FILE" 2>/dev/null) && [ -n "$B_HASH_RAW" ]; then
				B_HASH_CHECKED=1
			else
				B_HASH_RAW=
			fi
		fi
		if [ "$B_HASH_CHECKED" = 0 ] && command -v shasum >/dev/null 2>&1; then
			B_HASH_TOOL_AVAILABLE=1
			if B_HASH_RAW=$(LC_ALL=C shasum -a 256 "$B_STAGED_FILE" 2>/dev/null) && [ -n "$B_HASH_RAW" ]; then
				B_HASH_CHECKED=1
			else
				B_HASH_RAW=
			fi
		fi
		if [ "$B_HASH_CHECKED" = 0 ] && command -v openssl >/dev/null 2>&1; then
			B_HASH_TOOL_AVAILABLE=1
			if B_HASH_RAW=$(LC_ALL=C openssl dgst -sha256 -r "$B_STAGED_FILE" 2>/dev/null) && [ -n "$B_HASH_RAW" ]; then
				B_HASH_CHECKED=1
			else
				B_HASH_RAW=
			fi
		fi

		if [ "$B_HASH_CHECKED" = 1 ]; then
			B_HASH_VALUE=$(printf '%s\n' "$B_HASH_RAW" | LC_ALL=C awk 'NR == 1 { print $1; exit }' 2>/dev/null | LC_ALL=C tr 'A-F' 'a-f' 2>/dev/null || true)
			b_valid_hash64 "$B_EXPECT_SHA" || b_fail HASH_MISMATCH 26 expected_hash_invalid
			[ -n "$B_HASH_VALUE" ] || b_fail HASH_MISMATCH 26 hash_failed
			if [ "$B_HASH_VALUE" != "$B_EXPECT_SHA" ]; then
				b_fail HASH_MISMATCH 26 hash_mismatch
			fi
		elif [ "$B_HASH_TOOL_AVAILABLE" = 1 ]; then
			b_fail HASH_MISMATCH 26 hash_failed
		fi
		printf 'FACT hash_checked %s\n' "$(b_hex "$B_HASH_CHECKED")"

		chmod 755 "$B_STAGED_FILE" 2>/dev/null || b_fail PERM_DENIED 23 stage_chmod_failed
		b_run_bounded 10 "$B_STAGED_FILE" --version
		[ "$B_RB_STATUS" = 0 ] || b_fail STAGE_EXEC 27 staged_version_failed
		[ -n "$B_RB_LINE" ] || b_fail STAGE_EXEC 27 staged_version_empty
		B_SMOKE_BAD=$(printf '%s' "$B_RB_LINE" | LC_ALL=C tr -cd ' -~' 2>/dev/null || true)
		if [ "$B_SMOKE_BAD" != "$B_RB_LINE" ]; then
			b_fail STAGE_EXEC 27 staged_version_unsafe
		fi

		printf 'STAGE install\n'
		mkdir -p "$B_BIN_DIR" 2>/dev/null || b_fail PERM_DENIED 23 bin_dir_failed
		if [ ! -d "$B_BIN_DIR" ]; then
			b_fail PERM_DENIED 23 bin_dir_failed
		fi
		chmod 755 "$B_BIN_DIR" 2>/dev/null || b_fail PERM_DENIED 23 bin_dir_failed

		if [ -e "$B_TARGET_BIN" ] || [ -L "$B_TARGET_BIN" ]; then
			if [ -L "$B_TARGET_BIN" ] || [ ! -f "$B_TARGET_BIN" ]; then
				b_fail PATH_INVALID 24 target_invalid
			fi
			B_PREV="$B_TARGET_BIN.previous"
			B_BACKUP_TMP="$B_TARGET_BIN.previous.tmp.$$"
			rm -f "$B_BACKUP_TMP" 2>/dev/null || b_fail PERM_DENIED 23 backup_failed
			if ln "$B_TARGET_BIN" "$B_BACKUP_TMP" 2>/dev/null; then
				:
			elif cp -p "$B_TARGET_BIN" "$B_BACKUP_TMP" 2>/dev/null; then
				:
			else
				rm -f "$B_BACKUP_TMP" 2>/dev/null || true
				B_BACKUP_TMP=
				b_fail PERM_DENIED 23 backup_failed
			fi
			if ! mv -f "$B_BACKUP_TMP" "$B_PREV" 2>/dev/null; then
				rm -f "$B_BACKUP_TMP" 2>/dev/null || true
				B_BACKUP_TMP=
				b_fail PERM_DENIED 23 backup_failed
			fi
			B_BACKUP_TMP=
		fi

		if ! mv -f "$B_STAGED_FILE" "$B_TARGET_BIN" 2>/dev/null; then
			b_fail PERM_DENIED 23 install_failed
		fi
		B_LAUNCH_BIN=$B_TARGET_BIN
		printf 'FACT installed %s\n' "$(b_hex 1)"
	else
		B_LAUNCH_BIN=
		printf 'FACT installed %s\n' "$(b_hex 0)"
	fi

	b_has_systemd
	b_detect_managed_unit
	b_detect_running_state

	if [ "$B_EXISTING_PID" != 0 ]; then
		if b_pid_matches "$B_EXISTING_PID" "$B_STATE_DIR"; then
			B_EXISTING_PID_MATCHED=1
		else
			B_EXISTING_PID=0
		fi
	fi

	if [ "$B_DO_INSTALL" = 0 ]; then
		B_TARGET_BIN_OK=0
		if [ -f "$B_TARGET_BIN" ] && [ ! -L "$B_TARGET_BIN" ] && [ -x "$B_TARGET_BIN" ]; then
			B_TARGET_BIN_OK=1
		fi
		B_EXISTING_BIN_OK=0
		if [ -n "$B_EXISTING_BIN" ]; then
			if b_valid_abs_path "$B_EXISTING_BIN" && [ -f "$B_EXISTING_BIN" ] && [ ! -L "$B_EXISTING_BIN" ] && [ -x "$B_EXISTING_BIN" ]; then
				if b_path_owner "$B_EXISTING_BIN"; then
					if [ "$B_OWNER" = "$B_UID_NUM" ]; then
						B_EXISTING_BIN_OK=1
					fi
				fi
			fi
			if [ "$B_EXISTING_BIN_OK" != 1 ] && [ "$B_TARGET_BIN_OK" != 1 ]; then
				b_fail PATH_INVALID 24 invalid_existing_bin
			fi
		fi
		if [ "$B_TARGET_BIN_OK" = 1 ]; then
			B_LAUNCH_BIN=$B_TARGET_BIN
		elif [ "$B_EXISTING_BIN_OK" = 1 ]; then
			B_LAUNCH_BIN=$B_EXISTING_BIN
		elif [ "$B_EXISTING_PID_MATCHED" = 1 ] || [ "$B_UNIT_ACTIVE" = 1 ] || [ "$B_PIDFILE_MATCHED" = 1 ]; then
			B_LAUNCH_BIN=
		else
			b_fail PATH_INVALID 24 binary_missing
		fi
	fi

	if [ "$B_UNIT_ACTIVE" = 1 ] || [ "$B_PIDFILE_MATCHED" = 1 ] || [ "$B_EXISTING_PID_MATCHED" = 1 ]; then
		B_ACTION=restarted
	else
		B_ACTION=started
	fi

	printf 'STAGE start\n'
	if [ -e "$B_STATE_DIR" ] || [ -L "$B_STATE_DIR" ]; then
		if [ -L "$B_STATE_DIR" ] || [ ! -d "$B_STATE_DIR" ]; then
			b_fail PATH_INVALID 24 state_not_dir
		fi
	else
		mkdir -p "$B_STATE_DIR" 2>/dev/null || b_fail PERM_DENIED 23 state_mkdir_failed
		chmod 700 "$B_STATE_DIR" 2>/dev/null || b_fail PERM_DENIED 23 state_chmod_failed
	fi
	if ! b_path_owner "$B_STATE_DIR"; then
		b_fail PERM_DENIED 23 stat_failed
	fi
	if [ "$B_OWNER" != "$B_UID_NUM" ] && [ "$B_UID_NUM" != "0" ]; then
		b_fail PERM_DENIED 23 state_owner_mismatch
	fi
	if [ ! -w "$B_STATE_DIR" ]; then
		b_fail PERM_DENIED 23 state_not_writable
	fi

	if [ -e "$B_XDG_CONFIG" ] || [ -L "$B_XDG_CONFIG" ]; then
		if [ -L "$B_XDG_CONFIG" ] || [ ! -d "$B_XDG_CONFIG" ]; then
			b_fail PATH_INVALID 24 xdg_config_not_dir
		fi
	else
		mkdir -p "$B_XDG_CONFIG" 2>/dev/null || b_fail PERM_DENIED 23 xdg_mkdir_failed
		chmod 700 "$B_XDG_CONFIG" 2>/dev/null || b_fail PERM_DENIED 23 xdg_chmod_failed
	fi

	if [ "$B_DO_INSTALL" = 0 ]; then
		if [ "$B_UNIT_ACTIVE" = 1 ] || [ "$B_PIDFILE_MATCHED" = 1 ] || [ "$B_EXISTING_PID_MATCHED" = 1 ]; then
			printf 'FACT action %s\n' "$(b_hex reused)"
			printf 'FACT running %s\n' "$(b_hex 1)"
			printf 'ARTEMIS_READY 1\n'
			return 0
		fi
	fi

	if [ "$B_HAS_SYSTEMD" = 1 ]; then
		B_SUPERVISOR=systemd
	else
		B_SUPERVISOR=nohup
	fi

	if [ "$B_SUPERVISOR" = systemd ]; then
		b_select_unit_for_write

		B_OLD_UNIT_PID=0
		if [ "$B_UNIT_ACTIVE" = 1 ]; then
			B_OLD_UNIT_PID=$B_UNIT_MAIN_PID
			b_run_bounded 20 "$B_SYSTEMCTL" --user stop "$B_MANAGED_UNIT"
			if [ "$B_RB_STATUS" = 124 ]; then
				b_fail STOP_TIMEOUT 29 systemctl_stop_timeout
			fi
			if [ "$B_RB_STATUS" != 0 ]; then
				b_fail START_FAILED 30 systemctl_stop_failed
			fi
		fi
		b_stop_old_unmanaged "$B_OLD_UNIT_PID"

		mkdir -p "$B_UNIT_DIR" 2>/dev/null || b_fail PERM_DENIED 23 unit_dir_failed
		b_sd_escape "$B_XDG_CONFIG"
		B_ESC_XDG=$B_SD_ESC
		b_sd_escape "$B_TARGET_BIN"
		B_ESC_BIN=$B_SD_ESC
		b_sd_escape "$B_STATE_DIR"
		B_ESC_STATE=$B_SD_ESC
		if [ -z "$B_ESC_XDG" ] || [ -z "$B_ESC_BIN" ] || [ -z "$B_ESC_STATE" ]; then
			b_fail START_FAILED 30 unit_escape_failed
		fi

		B_UNIT_TMP="$B_WRITE_UNIT_PATH.tmp.$$"
		if ! {
			printf '%s\n' '# Managed by Artemis SSH bootstrap'
			printf '%s\n' '[Unit]'
			printf '%s\n' 'Description=Artemis Server'
			printf '%s\n' 'After=network-online.target'
			printf '%s\n' 'Wants=network-online.target'
			printf '%s\n' ''
			printf '%s\n' '[Service]'
			printf 'Environment="XDG_CONFIG_HOME=%s"\n' "$B_ESC_XDG"
			printf 'ExecStart="%s" --state-dir "%s" --listen "0.0.0.0:%s"\n' "$B_ESC_BIN" "$B_ESC_STATE" "$B_PORT"
			printf '%s\n' 'Restart=on-failure'
			printf '%s\n' 'RestartSec=3s'
			printf '%s\n' ''
			printf '%s\n' '[Install]'
			printf '%s\n' 'WantedBy=default.target'
		} > "$B_UNIT_TMP" 2>/dev/null; then
			rm -f "$B_UNIT_TMP" 2>/dev/null || true
			B_UNIT_TMP=
			b_fail START_FAILED 30 unit_write_failed
		fi
		if ! chmod 644 "$B_UNIT_TMP" 2>/dev/null; then
			rm -f "$B_UNIT_TMP" 2>/dev/null || true
			B_UNIT_TMP=
			b_fail PERM_DENIED 23 unit_write_failed
		fi
		if ! mv -f "$B_UNIT_TMP" "$B_WRITE_UNIT_PATH" 2>/dev/null; then
			rm -f "$B_UNIT_TMP" 2>/dev/null || true
			B_UNIT_TMP=
			b_fail START_FAILED 30 unit_write_failed
		fi
		B_UNIT_TMP=

		b_run_bounded 20 "$B_SYSTEMCTL" --user daemon-reload
		if [ "$B_RB_STATUS" = 124 ]; then
			b_fail START_FAILED 30 systemctl_daemon_reload_timeout
		fi
		if [ "$B_RB_STATUS" != 0 ]; then
			b_fail START_FAILED 30 systemctl_daemon_reload_failed
		fi

		b_run_bounded 20 "$B_SYSTEMCTL" --user enable "$B_WRITE_UNIT"
		if [ "$B_RB_STATUS" = 124 ]; then
			b_fail START_FAILED 30 systemctl_enable_timeout
		fi
		if [ "$B_RB_STATUS" != 0 ]; then
			b_fail START_FAILED 30 systemctl_enable_failed
		fi

		B_LOGINCTL=$(command -v loginctl 2>/dev/null || true)
		if [ -n "$B_LOGINCTL" ] && [ -x "$B_LOGINCTL" ]; then
			b_run_bounded 10 "$B_LOGINCTL" enable-linger "$B_UID_NUM"
		fi

		b_run_bounded 20 "$B_SYSTEMCTL" --user restart "$B_WRITE_UNIT"
		if [ "$B_RB_STATUS" = 124 ]; then
			b_fail START_FAILED 30 systemctl_restart_timeout
		fi
		if [ "$B_RB_STATUS" != 0 ]; then
			b_fail START_FAILED 30 systemctl_restart_failed
		fi

		printf 'FACT supervisor %s\n' "$(b_hex systemd)"
		printf 'FACT action %s\n' "$(b_hex "$B_ACTION")"
		printf 'FACT unit %s\n' "$(b_hex "$B_WRITE_UNIT")"
	else
		b_stop_old_unmanaged 0

		B_PIDFILE="$B_STATE_DIR/ssh-server.pid"
		if [ -L "$B_PIDFILE" ] || { [ -e "$B_PIDFILE" ] && [ ! -f "$B_PIDFILE" ]; }; then
			b_fail PATH_INVALID 24 pidfile_invalid
		fi
		if [ -z "${B_LAUNCH_BIN:-}" ] || [ ! -f "$B_LAUNCH_BIN" ] || [ -L "$B_LAUNCH_BIN" ] || [ ! -x "$B_LAUNCH_BIN" ]; then
			b_fail PATH_INVALID 24 binary_missing
		fi

		B_PIDFILE_TMP="$B_STATE_DIR/.ssh-server.pid.tmp.$$"
		rm -f "$B_PIDFILE_TMP" 2>/dev/null || b_fail PERM_DENIED 23 pidfile_write_failed
		if ! (
			cd "$B_HOME" || exit 1
			XDG_CONFIG_HOME="$B_XDG_CONFIG"
			export XDG_CONFIG_HOME
			nohup "$B_LAUNCH_BIN" --state-dir "$B_STATE_DIR" --listen "0.0.0.0:$B_PORT" </dev/null >/dev/null 2>&1 &
			B_CHILD_PID=$!
			printf '%s\n' "$B_CHILD_PID" > "$B_PIDFILE_TMP" || exit 1
			exit 0
		) 2>/dev/null; then
			rm -f "$B_PIDFILE_TMP" 2>/dev/null || true
			B_PIDFILE_TMP=
			b_fail START_FAILED 30 spawn_failed
		fi

		B_SPAWN_RAW=$(LC_ALL=C head -c 32 "$B_PIDFILE_TMP" 2>/dev/null | tr -d '\r\n' || true)
		if ! b_digits_only "$B_SPAWN_RAW" || [ "${#B_SPAWN_RAW}" -gt 10 ]; then
			rm -f "$B_PIDFILE_TMP" 2>/dev/null || true
			B_PIDFILE_TMP=
			b_fail START_FAILED 30 spawn_pid_invalid
		fi
		b_normalize_digits "$B_SPAWN_RAW"
		B_SPAWN_PID=$B_NORM
		chmod 600 "$B_PIDFILE_TMP" 2>/dev/null || {
			rm -f "$B_PIDFILE_TMP" 2>/dev/null || true
			B_PIDFILE_TMP=
			b_fail PERM_DENIED 23 pidfile_write_failed
		}
		if ! mv -f "$B_PIDFILE_TMP" "$B_PIDFILE" 2>/dev/null; then
			rm -f "$B_PIDFILE_TMP" 2>/dev/null || true
			B_PIDFILE_TMP=
			b_fail START_FAILED 30 pidfile_write_failed
		fi
		B_PIDFILE_TMP=

		printf 'FACT supervisor %s\n' "$(b_hex nohup)"
		printf 'FACT action %s\n' "$(b_hex "$B_ACTION")"
		printf 'FACT pid %s\n' "$(b_hex "$B_SPAWN_PID")"
	fi

	# Launch sanity: up to 5 seconds; succeeds when alive and server.json exists.
	B_SANITY_OK=0
	b_sleep_init
	B_SANITY_TICKS=$((5 * B_SLEEP_TICKS))
	B_SANITY_I=0
	while [ "$B_SANITY_I" -lt "$B_SANITY_TICKS" ]; do
		B_ALIVE=0
		B_PROC_DEAD=0
		if [ "$B_SUPERVISOR" = systemd ]; then
			b_unit_is_active "$B_WRITE_UNIT"
			if [ "$B_UNIT_ACTIVE" = 1 ]; then
				B_ALIVE=1
			fi
		else
			if kill -0 "$B_SPAWN_PID" 2>/dev/null; then
				if b_pid_matches "$B_SPAWN_PID" "$B_STATE_DIR"; then
					B_ALIVE=1
				fi
			else
				B_PROC_DEAD=1
			fi
		fi

		if [ "$B_ALIVE" = 1 ] && [ -f "$B_STATE_DIR/server.json" ] && [ -s "$B_STATE_DIR/server.json" ]; then
			B_SANITY_OK=1
			break
		fi
		if [ "$B_SUPERVISOR" != systemd ] && [ "$B_PROC_DEAD" = 1 ]; then
			break
		fi
		sleep "$B_SLEEP_ARG" 2>/dev/null || sleep 1
		B_SANITY_I=$((B_SANITY_I + 1))
	done

	if [ "$B_SANITY_OK" != 1 ]; then
		b_dump_start_log || true
		b_fail START_FAILED 30 start_failed
	fi

	printf 'FACT state_dir %s\n' "$(b_hex "$B_STATE_DIR")"
	printf 'FACT port %s\n' "$(b_hex "$B_PORT")"
	printf 'FACT running %s\n' "$(b_hex 1)"
	printf 'ARTEMIS_READY 1\n'
	return 0
}

# ---- dispatch ------------------------------------------------------------

B_ERR_EMITTED=0
trap 'b_cleanup' EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

B_MODE=${1:-}
case "$B_MODE" in
	stage-dir)
		shift
		cmd_stage_dir "$@"
		;;
	cleanup-stage)
		shift
		cmd_cleanup_stage "$@"
		;;
	probe)
		shift
		cmd_probe "$@"
		;;
	apply)
		shift
		cmd_apply "$@"
		;;
	*)
		b_fail UNEXPECTED 1 unknown_mode
		;;
esac
