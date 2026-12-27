#!/usr/bin/env bash
# Deploy the Artemis relay (cmd/artemis-relay) as a Docker container behind Caddy
# on a remote Linux host, then point a local Artemis server's relay stanza at it.
#
# What it does, in order:
#   1. Mints (or reuses) the local server's relay identity in <state-dir>/relay.json
#      via `artemisd relay init` and renders both sides' config from it.
#   2. Cross-compiles a static CGO_ENABLED=0 linux binary and uploads it with
#      Dockerfile, compose.yaml, and artemis-relay.jsonc (0600).
#   3. Removes legacy artemis-hub / old relay containers, images, /opt dirs, and
#      Caddy hub rules, ensures Caddy routes <domain> to 127.0.0.1:<port>,
#      validates and reloads Caddy, then builds and starts the container.
#   4. Verifies public HTTPS /healthz, /readyz, and a fingerprinted /v1/connect
#      refusal through the real domain and certificate.
#   5. Applies the relay stanza to the local running server via PATCH /api/v1/relay
#      (hot leg swap + persisted global artemis.jsonc), and verifies on the relay
#      host's loopback metrics that the server control leg and data tunnel are up.
#
# Secrets: never pass tokens on command lines (argv is visible in ps) and never
# echo them. Local tokens and PATCH bodies travel in 0600 files inside a 0700
# mktemp directory removed by an EXIT trap.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"

SSH_HOST="${RELAY_SSH_HOST:-frp-ali}"
PUBLIC_URL="${RELAY_PUBLIC_URL:-wss://relay.ijkzen.cn}"
LISTEN_PORT="${RELAY_PORT:-8789}"
METRICS_PORT="${RELAY_METRICS_PORT:-9090}"
REMOTE_DIR="${RELAY_REMOTE_DIR:-/opt/artemis-relay}"
STATE_DIR="${ARTEMIS_STATE_DIR:-}"
CONFIG_HOME="${ARTEMIS_CONFIG_HOME:-}"
PAIR_LINK="${RELAY_PAIR_LINK:-auto}"
SERVER_NAME=""
SKIP_LOCAL=0
KEEP_LEGACY=0
LOCAL_ONLY=0

usage() {
	cat <<'EOF'
Usage: scripts/relay/deploy.sh [options]

Options:
  --ssh-host HOST       SSH destination for the relay server (default: frp-ali, env RELAY_SSH_HOST)
  --public-url URL      Public ws:// or wss:// URL of the relay (default: wss://relay.ijkzen.cn)
  --listen-port PORT    Host loopback port Caddy proxies to (default: 8789)
  --metrics-port PORT   Host loopback Prometheus metrics port (default: 9090)
  --remote-dir DIR      Remote compose project directory (default: /opt/artemis-relay)
  --state-dir DIR       Local server state directory holding server.json/local-token.
                        Default: $ARTEMIS_STATE_DIR, else the desktop app's managed
                        server state dir when present, else the platform data dir.
  --config-home DIR     Global artemis.jsonc directory used when writing offline.
  --name NAME           Server display name registered at the relay (default: hostname)
  --pair-link MODE      auto, relay, or direct (default: auto)
  --skip-local          Deploy and verify the relay only; do not touch the local server
  --local-only          Only (re)apply the local server stanza and verify leg metrics
                        against an already-deployed relay that already enrolled this identity
  --keep-legacy         Do not delete legacy artemis-hub directories, images, or Caddy rules
  -h, --help            Show this help

Requires on the remote host (Linux): Docker with the compose plugin (`docker compose`),
systemd-managed Caddy with /etc/caddy/Caddyfile, python3, and curl.
EOF
}

while [ $# -gt 0 ]; do
	case "$1" in
		--ssh-host) SSH_HOST="$2"; shift 2 ;;
		--public-url) PUBLIC_URL="$2"; shift 2 ;;
		--listen-port) LISTEN_PORT="$2"; shift 2 ;;
		--metrics-port) METRICS_PORT="$2"; shift 2 ;;
		--remote-dir) REMOTE_DIR="$2"; shift 2 ;;
		--state-dir) STATE_DIR="$2"; shift 2 ;;
		--config-home) CONFIG_HOME="$2"; shift 2 ;;
		--name) SERVER_NAME="$2"; shift 2 ;;
		--pair-link) PAIR_LINK="$2"; shift 2 ;;
		--skip-local) SKIP_LOCAL=1; shift ;;
		--local-only) LOCAL_ONLY=1; shift ;;
		--keep-legacy) KEEP_LEGACY=1; shift ;;
		-h|--help) usage; exit 0 ;;
		*) echo "deploy.sh: unknown option $1" >&2; usage >&2; exit 2 ;;
	esac
done

for tool in go python3 ssh tar curl; do
	if ! command -v "$tool" >/dev/null 2>&1; then
		echo "deploy.sh: missing required local tool: $tool" >&2
		exit 1
	fi
done

case "$PAIR_LINK" in
	auto|relay|direct) ;;
	*) echo "deploy.sh: --pair-link must be auto, relay, or direct" >&2; exit 2 ;;
esac

# Validate URL and derive the HTTPS base + hostname.
URL_INFO="$(python3 - "$PUBLIC_URL" <<'PY'
import sys
from urllib.parse import urlsplit

raw = sys.argv[1].rstrip("/")
parts = urlsplit(raw)
if parts.scheme not in ("ws", "wss") or not parts.hostname:
    raise SystemExit(f"deploy.sh: --public-url must be ws:// or wss:// with a host, got {raw!r}")
if parts.path not in ("", "/"):
    raise SystemExit(f"deploy.sh: --public-url must be a base URL without a path, got {raw!r}")
http_scheme = "https" if parts.scheme == "wss" else "http"
print(f"{http_scheme}://{parts.netloc}", parts.hostname)
PY
)" || exit 2
read -r PUBLIC_HTTP_URL PUBLIC_DOMAIN <<< "$URL_INFO"

for port in "$LISTEN_PORT" "$METRICS_PORT"; do
	case "$port" in
		*[!0-9]*|"") echo "deploy.sh: port must be numeric: $port" >&2; exit 2 ;;
	esac
	if [ "$port" -lt 1 ] || [ "$port" -gt 65535 ]; then
		echo "deploy.sh: port out of range: $port" >&2
		exit 2
	fi
done
if [ "$LISTEN_PORT" = "$METRICS_PORT" ]; then
	echo "deploy.sh: --listen-port and --metrics-port must differ" >&2
	exit 2
fi

if [ -z "$STATE_DIR" ]; then
	DESKTOP_STATE="$HOME/Library/Application Support/artemis/desktop/server"
	if [ -f "$DESKTOP_STATE/server.json" ]; then
		STATE_DIR="$DESKTOP_STATE"
	elif [ -n "${ARTEMIS_DATA_DIR:-}" ]; then
		STATE_DIR="$ARTEMIS_DATA_DIR"
	elif [ "$(uname -s)" = "Darwin" ]; then
		STATE_DIR="$HOME/Library/Application Support/artemis"
	else
		STATE_DIR="${XDG_DATA_HOME:-$HOME/.local/share}/artemis"
	fi
fi
STATE_DIR="${STATE_DIR%/}"

if [ -z "$CONFIG_HOME" ]; then
	if [ -n "${ARTEMIS_CONFIG_HOME:-}" ]; then
		CONFIG_HOME="$ARTEMIS_CONFIG_HOME"
	elif [ "$(uname -s)" = "Darwin" ]; then
		CONFIG_HOME="$HOME/Library/Application Support/artemis"
	else
		CONFIG_HOME="${XDG_CONFIG_HOME:-$HOME/.config}/artemis"
	fi
fi
CONFIG_HOME="${CONFIG_HOME%/}"

if [ -z "$SERVER_NAME" ]; then
	if command -v scutil >/dev/null 2>&1; then
		SERVER_NAME="$(scutil --get LocalHostName 2>/dev/null || hostname -s)"
	else
		SERVER_NAME="$(hostname -s 2>/dev/null || hostname)"
	fi
fi

WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/artemis-relay-deploy.XXXXXX")"
chmod 700 "$WORK_DIR"
cleanup() {
	rm -rf "$WORK_DIR"
}
trap cleanup EXIT

log() {
	printf '==> %s\n' "$*"
}

# --- Step 1: identity + relay config stanzas ---------------------------------
log "Building local artemisd helper and resolving relay identity in $STATE_DIR"
mkdir -p "$WORK_DIR/bin" "$WORK_DIR/stage"
(
	cd "$REPO_ROOT"
	GODEBUG=goindex=0 CGO_ENABLED=0 go build -trimpath -o "$WORK_DIR/bin/artemisd" ./cmd/artemisd
)
"$WORK_DIR/bin/artemisd" relay init \
	--state-dir "$STATE_DIR" \
	--url "$PUBLIC_URL" \
	--name "$SERVER_NAME" \
	--json > "$WORK_DIR/init.json"
chmod 600 "$WORK_DIR/init.json"

python3 - "$WORK_DIR/init.json" "$WORK_DIR" "$PAIR_LINK" <<'PY'
import json
import os
import sys

init_path, work, pair_link = sys.argv[1], sys.argv[2], sys.argv[3]
with open(init_path) as fh:
    doc = json.load(fh)
server = doc["server"]
enrollment = doc["enrollment"]

def write_private(name, data):
    path = os.path.join(work, name)
    with open(path, "w") as fh:
        if isinstance(data, str):
            fh.write(data)
        else:
            json.dump(data, fh, indent=2)
            fh.write("\n")
    os.chmod(path, 0o600)

write_private("relay_id", server["relay_id"] + "\n")
write_private("relay_servers.json", [enrollment])
write_private("patch_body.json", {
    "url": server["url"],
    "relayId": server["relay_id"],
    "token": server["token"],
    "name": server["name"],
    "pairLink": pair_link,
})
print(f"relay_id: {server['relay_id']}, name: {server['name']}, token_hash: {enrollment['token_hash'][:20]}…")
PY

RELAY_ID="$(cat "$WORK_DIR/relay_id")"

# --- Step 2 & 3: build, upload, clean legacy, Caddy, container ---------------
if [ "$LOCAL_ONLY" -eq 0 ]; then
	REMOTE_UNAME="$(ssh -o BatchMode=yes "$SSH_HOST" 'uname -s; uname -m')"
	REMOTE_OS="$(printf '%s\n' "$REMOTE_UNAME" | sed -n '1p')"
	REMOTE_MACHINE="$(printf '%s\n' "$REMOTE_UNAME" | sed -n '2p')"
	if [ "$REMOTE_OS" != "Linux" ]; then
		echo "deploy.sh: remote host must run Linux (compose uses network_mode: host), got $REMOTE_OS" >&2
		exit 1
	fi
	case "$REMOTE_MACHINE" in
		x86_64|amd64) GOARCH="amd64" ;;
		aarch64|arm64) GOARCH="arm64" ;;
		*) echo "deploy.sh: unsupported remote architecture: $REMOTE_MACHINE" >&2; exit 1 ;;
	esac

	log "Cross-compiling static artemis-relay for linux/$GOARCH"
	RELAY_VERSION="$(cd "$REPO_ROOT" && git describe --always --dirty 2>/dev/null || echo dev)"
	(
		cd "$REPO_ROOT"
		CGO_ENABLED=0 GOOS=linux GOARCH="$GOARCH" go build -trimpath \
			-ldflags "-s -w -X github.com/ijkzen/artemis/internal/version.Version=${RELAY_VERSION}" \
			-o "$WORK_DIR/stage/artemis-relay" ./cmd/artemis-relay
	)

	cp "$SCRIPT_DIR/Dockerfile" "$SCRIPT_DIR/compose.yaml" "$SCRIPT_DIR/caddy_configure.py" "$WORK_DIR/stage/"

	# Fetch the current remote config before anything replaces it, so static
	# servers enrolled on the relay survive redeploys. Stdout goes straight to
	# a 0600 file inside WORK_DIR; contents are never printed. Missing file or
	# SSH failure is tolerated as a fresh server list.
	REMOTE_CONFIG="$REMOTE_DIR/artemis-relay.jsonc"
	REMOTE_CURRENT="$WORK_DIR/remote_current.jsonc"
	rm -f "$REMOTE_CURRENT"
	if ssh -o BatchMode=yes "$SSH_HOST" "test -f '$REMOTE_CONFIG' && cat -- '$REMOTE_CONFIG'" >"$REMOTE_CURRENT" 2>/dev/null; then
		chmod 600 "$REMOTE_CURRENT"
		log "Fetched existing remote relay config for static server merge"
	else
		rm -f "$REMOTE_CURRENT"
		log "No readable existing remote relay config at $SSH_HOST:$REMOTE_CONFIG; staging fresh server list"
	fi
	python3 "$SCRIPT_DIR/merge_servers.py" \
		--local "$WORK_DIR/relay_servers.json" \
		--remote "$REMOTE_CURRENT" \
		--out "$WORK_DIR/relay_servers.json"

	python3 - "$WORK_DIR" "$WORK_DIR/stage/artemis-relay.jsonc" "$PUBLIC_URL" "$LISTEN_PORT" "$METRICS_PORT" <<'PY'
import json
import sys

work, out_path, public_url, listen_port, metrics_port = sys.argv[1:]
with open(work + "/relay_servers.json") as fh:
    servers = json.load(fh)
doc = {
    "listen": f"127.0.0.1:{listen_port}",
    "public_url": public_url,
    "servers": servers,
    "enrollment": {
        "token_file": "/var/lib/artemis-relay/enrollment.key",
        "store_file": "/var/lib/artemis-relay/enrollments.json",
        "max_servers": 256,
    },
    "trusted_proxies": ["127.0.0.1/32", "::1/128"],
    "limits": {"connects_per_minute": 600, "connect_burst": 60},
    "metrics": {"listen": f"127.0.0.1:{metrics_port}"},
    "log": {"level": "info", "format": "json"},
}
with open(out_path, "w") as fh:
    json.dump(doc, fh, indent=2)
    fh.write("\n")
PY
	chmod 600 "$WORK_DIR/stage/artemis-relay.jsonc"

	log "Uploading staged build to $SSH_HOST"
	REMOTE_UPLOAD="/tmp/artemis-relay-upload.$$"
	REMOTE_SCRIPT="/tmp/artemis-relay-deploy.$$.sh"
	cat > "$WORK_DIR/remote_deploy.sh" <<'REMOTE_EOF'
set -euo pipefail
REMOTE_DIR="$1"
UPLOAD_DIR="$2"
DOMAIN="$3"
LISTEN_PORT="$4"
METRICS_PORT="$5"
KEEP_LEGACY="$6"

for tool in docker python3 curl caddy; do
	command -v "$tool" >/dev/null 2>&1 || { echo "remote missing tool: $tool" >&2; exit 1; }
done
docker compose version >/dev/null 2>&1 || { echo "remote docker compose plugin missing" >&2; exit 1; }
CADDYFILE="/etc/caddy/Caddyfile"
[ -f "$CADDYFILE" ] || { echo "missing $CADDYFILE" >&2; exit 1; }

# Persistent enrollment state lives outside REMOTE_DIR so redeploys never wipe
# it: mint the bearer key only when absent and initialize the dynamic store
# only when absent, preserving existing contents while re-owning both files to
# the container's UID 10001 with 0600 permissions.
ENROLL_DIR="/var/lib/artemis-relay"
mkdir -p "$ENROLL_DIR"
chmod 0700 "$ENROLL_DIR"
python3 - "$ENROLL_DIR" <<'PY'
import json
import os
import secrets
import sys

base = sys.argv[1]
key_path = os.path.join(base, "enrollment.key")
store_path = os.path.join(base, "enrollments.json")

def create_exclusive(path, payload):
	try:
		fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
	except FileExistsError:
		return
	with os.fdopen(fd, "w", encoding="utf-8") as fh:
		fh.write(payload)

create_exclusive(key_path, secrets.token_urlsafe(32))
create_exclusive(store_path, json.dumps({"version": 1, "servers": []}, indent=2) + "\n")
for path in (key_path, store_path):
	os.chown(path, 10001, 10001)
	os.chmod(path, 0o600)
PY
chown 10001:10001 "$ENROLL_DIR"
chmod 0700 "$ENROLL_DIR"

# Stage the new release beside REMOTE_DIR so the running container's config
# bind mount is untouched until the new build and --check both succeed.
NEXT_DIR="${REMOTE_DIR}.next"
PREV_DIR="${REMOTE_DIR}.prev"
rm -rf "$NEXT_DIR"
mkdir -p "$NEXT_DIR"
chmod 0755 "$NEXT_DIR"
for f in Dockerfile compose.yaml caddy_configure.py artemis-relay artemis-relay.jsonc; do
	cp "$UPLOAD_DIR/$f" "$NEXT_DIR/$f"
done
chown root:root "$NEXT_DIR/Dockerfile" "$NEXT_DIR/compose.yaml" "$NEXT_DIR/caddy_configure.py" "$NEXT_DIR/artemis-relay"
chmod 0644 "$NEXT_DIR/Dockerfile" "$NEXT_DIR/compose.yaml" "$NEXT_DIR/caddy_configure.py"
chmod 0755 "$NEXT_DIR/artemis-relay"
# Container runs as UID 10001 (non-root); 0600 owned by 10001 keeps hashes off
# group/other while letting the relay read its own config.
chown 10001:10001 "$NEXT_DIR/artemis-relay.jsonc"
chmod 0600 "$NEXT_DIR/artemis-relay.jsonc"

OLD_RELAY_IMAGE_ID="$(docker image inspect -f '{{.Id}}' artemis-relay:local 2>/dev/null || true)"

rm -rf "$PREV_DIR"
if [ -d "$REMOTE_DIR" ]; then
	mv "$REMOTE_DIR" "$PREV_DIR"
fi
mv "$NEXT_DIR" "$REMOTE_DIR"

cd "$REMOTE_DIR"
# Build and validate the new image/config before touching the running relay
# container. The one-off --check sees the real UID and bind mounts
# (/etc/artemis-relay/artemis-relay.jsonc ro, /var/lib/artemis-relay rw).
docker compose build </dev/null
# -T plus </dev/null: never let one-off containers touch stdin.
docker compose run -T --rm --no-deps artemis-relay \
	--config /etc/artemis-relay/artemis-relay.jsonc --check </dev/null

# Only after build + --check succeed, remove legacy hub artifacts. Never prune
# unrelated containers or images globally.
if [ "$KEEP_LEGACY" -eq 0 ]; then
	docker rm -f artemis-hub >/dev/null 2>&1 || true
	hub_ids="$(docker ps -aq --filter 'label=com.docker.compose.project=artemis-hub' || true)"
	if [ -n "$hub_ids" ]; then
		# shellcheck disable=SC2086
		docker rm -f $hub_ids >/dev/null 2>&1 || true
	fi
	old_hub_imgs="$(docker images --format '{{.Repository}}:{{.Tag}}' | grep -E '^artemis-hub:' || true)"
	if [ -n "$old_hub_imgs" ]; then
		# shellcheck disable=SC2086
		docker image rm -f $old_hub_imgs >/dev/null 2>&1 || true
	fi
	rm -rf /opt/artemis-hub
fi

backup="${CADDYFILE}.bak-artemis-deploy-$(date -u +%Y%m%dT%H%M%SZ)"
cp -p "$CADDYFILE" "$backup"
echo "Caddyfile backup: $backup"

caddy_args=(--path "$CADDYFILE" --domain "$DOMAIN" --upstream "127.0.0.1:$LISTEN_PORT")
if [ "$KEEP_LEGACY" -eq 0 ]; then
	caddy_args+=(--remove-matcher @artemis_hub --remove-domain hub.ijkzen.cn)
fi
python3 "$REMOTE_DIR/caddy_configure.py" "${caddy_args[@]}"

(
	set -a
	if [ -f /etc/caddy/.env ]; then . /etc/caddy/.env; fi
	set +a
	caddy validate --config "$CADDYFILE"
)
if command -v systemctl >/dev/null 2>&1 && systemctl is-active --quiet caddy; then
	systemctl reload caddy
else
	caddy reload --config "$CADDYFILE"
fi

# Recreate the relay container only after the new build/config validated.
docker compose up -d --force-recreate </dev/null

ready=0
for _ in $(seq 1 30); do
	if [ "$(curl -fsS -m 2 "http://127.0.0.1:$LISTEN_PORT/healthz" 2>/dev/null || true)" = "ok" ] && \
	   curl -fsS -m 2 "http://127.0.0.1:$LISTEN_PORT/readyz" >/dev/null 2>&1; then
		ready=1
		break
	fi
	sleep 0.5
done
if [ "$ready" -ne 1 ]; then
	echo "relay did not become healthy on 127.0.0.1:$LISTEN_PORT; recent logs:" >&2
	docker compose logs --tail=40 artemis-relay >&2
	exit 1
fi
echo "container healthy on loopback 127.0.0.1:$LISTEN_PORT (metrics 127.0.0.1:$METRICS_PORT)"
docker compose ps </dev/null
if [ -n "$OLD_RELAY_IMAGE_ID" ]; then
	NEW_RELAY_IMAGE_ID="$(docker image inspect -f '{{.Id}}' artemis-relay:local 2>/dev/null || true)"
	if [ -n "$NEW_RELAY_IMAGE_ID" ] && [ "$OLD_RELAY_IMAGE_ID" != "$NEW_RELAY_IMAGE_ID" ]; then
		docker image rm "$OLD_RELAY_IMAGE_ID" >/dev/null 2>&1 || true
	fi
fi
rm -rf "$PREV_DIR"
REMOTE_EOF
	chmod 0700 "$WORK_DIR/remote_deploy.sh"
	ssh -o BatchMode=yes "$SSH_HOST" "rm -rf '$REMOTE_UPLOAD' '$REMOTE_SCRIPT' && mkdir -p -m 700 '$REMOTE_UPLOAD'"
	if [ "$(uname -s)" = "Darwin" ]; then
		COPYFILE_DISABLE=1 tar --no-xattrs -C "$WORK_DIR/stage" -cf - . | ssh -o BatchMode=yes "$SSH_HOST" "tar -xf - -C '$REMOTE_UPLOAD'"
	else
		tar -C "$WORK_DIR/stage" -cf - . | ssh -o BatchMode=yes "$SSH_HOST" "tar -xf - -C '$REMOTE_UPLOAD'"
	fi
	scp -q "$WORK_DIR/remote_deploy.sh" "$SSH_HOST:$REMOTE_SCRIPT"
	log "Cleaning legacy deployments, configuring Caddy, and starting container on $SSH_HOST"
	ssh -o BatchMode=yes "$SSH_HOST" \
		"bash '$REMOTE_SCRIPT' '$REMOTE_DIR' '$REMOTE_UPLOAD' '$PUBLIC_DOMAIN' '$LISTEN_PORT' '$METRICS_PORT' '$KEEP_LEGACY'; rc=\$?; rm -f '$REMOTE_SCRIPT'; rm -rf '$REMOTE_UPLOAD'; exit \$rc"
fi

# --- Step 4: public HTTPS + Caddy + protocol fingerprint checks --------------
if [ "$LOCAL_ONLY" -eq 0 ]; then
	log "Verifying public HTTPS endpoints at $PUBLIC_HTTP_URL (real DNS and CA chain)"
	if [ "$(curl -fsS -m 10 "$PUBLIC_HTTP_URL/healthz")" != "ok" ]; then
		echo "deploy.sh: $PUBLIC_HTTP_URL/healthz did not return ok" >&2
		exit 1
	fi
	curl -fsS -m 10 "$PUBLIC_HTTP_URL/readyz" >/dev/null

	# Fingerprint probe: only artemis-relay answers 401 + code relay_ticket_invalid
	# with a valid version header and subprotocol but no ticket. A Caddy fallback
	# page or wrong upstream cannot produce this JSON error envelope.
	PROBE_STATUS="$(curl -sS -m 10 -o "$WORK_DIR/probe.json" -w '%{http_code}' \
		-H 'X-Artemis-Relay-Version: 1' \
		-H 'Sec-WebSocket-Protocol: artemis-relay.v1' \
		"$PUBLIC_HTTP_URL/v1/connect")"
	python3 - "$PROBE_STATUS" "$WORK_DIR/probe.json" <<'PY'
import json
import sys

status, path = sys.argv[1], sys.argv[2]
with open(path) as fh:
    body = json.load(fh)
if status != "401" or body.get("code") != "relay_ticket_invalid":
    raise SystemExit(f"deploy.sh: /v1/connect fingerprint check failed: status={status} body={body}")
print("public HTTPS /v1/connect fingerprint OK: 401 relay_ticket_invalid")
PY

	# Enrollment probe: unauthenticated POST /v1/enroll (no Origin, no bearer)
	# must reach artemis-relay and return its 401 JSON error code, proving the
	# enrollment handler is live behind Caddy rather than disabled or proxied
	# to a fallback.
	ENROLL_STATUS="$(curl -sS -m 10 -o "$WORK_DIR/enroll_probe.json" -w '%{http_code}' \
		-X POST \
		-H 'X-Artemis-Relay-Version: 1' \
		-H 'Content-Type: application/json' \
		--data-binary '{}' \
		"$PUBLIC_HTTP_URL/v1/enroll")"
	python3 - "$ENROLL_STATUS" "$WORK_DIR/enroll_probe.json" <<'PY'
import json
import sys

status, path = sys.argv[1], sys.argv[2]
with open(path) as fh:
    body = json.load(fh)
if status != "401" or body.get("code") != "relay_enrollment_unauthorized":
    raise SystemExit(f"deploy.sh: /v1/enroll unauthorized check failed: status={status} body={body}")
print("public HTTPS /v1/enroll unauthorized check OK: 401 relay_enrollment_unauthorized")
PY
fi

# --- Step 5: point the local server at the relay -----------------------------
LOCAL_LIVE=0
SERVER_PID=0
SERVER_ENDPOINT=""
SERVER_FINGERPRINT=""
CURL_TLS_ARGS=()
if [ "$SKIP_LOCAL" -eq 0 ]; then
	if [ -f "$STATE_DIR/server.json" ] && [ -f "$STATE_DIR/local-token" ]; then
		read -r SERVER_PID SERVER_ENDPOINT SERVER_FINGERPRINT < <(python3 - "$STATE_DIR/server.json" <<'PY'
import json
import sys
with open(sys.argv[1]) as fh:
    doc = json.load(fh)
print(int(doc.get("pid", 0)), doc["endpoint"].rstrip("/"), doc.get("fingerprint", ""))
PY
		)
		if [ "$SERVER_PID" -gt 0 ] && kill -0 "$SERVER_PID" 2>/dev/null; then
			log "Applying relay stanza live to local server ($SERVER_ENDPOINT) via PATCH /api/v1/relay"
			CURL_CFG="$WORK_DIR/curl.cnf"
			python3 - "$STATE_DIR/local-token" "$CURL_CFG" <<'PY'
import os
import sys

token_path, cfg_path = sys.argv[1], sys.argv[2]
with open(token_path) as fh:
    token = fh.read().strip()
with open(cfg_path, "w") as fh:
    fh.write(f'header = "Authorization: Bearer {token}"\n')
    fh.write('header = "Content-Type: application/json"\n')
os.chmod(cfg_path, 0o600)
PY
			CURL_TLS_ARGS=(--cacert "$STATE_DIR/tls/cert.pem")
			if [ ! -f "$STATE_DIR/tls/cert.pem" ]; then
				CURL_TLS_ARGS=(-k)
			fi
			if ! curl -fsS -m 30 "${CURL_TLS_ARGS[@]}" -K "$CURL_CFG" \
				-X PATCH --data-binary "@$WORK_DIR/patch_body.json" \
				-o "$WORK_DIR/patch_resp.json" \
				"$SERVER_ENDPOINT/api/v1/relay"; then
				echo "deploy.sh: PATCH /api/v1/relay failed against $SERVER_ENDPOINT" >&2
				exit 1
			fi
			python3 - "$WORK_DIR/patch_resp.json" "$PUBLIC_URL" <<'PY'
import json
import sys

path, expected_url = sys.argv[1], sys.argv[2]
with open(path) as fh:
    doc = json.load(fh)
caps = doc.get("capabilities", [])
if doc.get("configured") is not True or doc.get("url") != expected_url or "relay" not in caps:
    raise SystemExit(f"deploy.sh: unexpected relay status response: {doc}")
print(f"local server relay stanza live: pairLink={doc.get('pairLink')}, capabilities={caps}")
PY
			LOCAL_LIVE=1
		else
			log "Local server pid $SERVER_PID is not running; writing relay stanza to $CONFIG_HOME/artemis.jsonc for next start"
			python3 - "$STATE_DIR" "$WORK_DIR/patch_body.json" "$CONFIG_HOME/artemis.jsonc" <<'PY'
import json
import os
import sys

state_dir, body_path, target = sys.argv[1:]
with open(os.path.join(state_dir, "relay.json")) as fh:
    ident = json.load(fh)["stanza"]
with open(body_path) as fh:
    body = json.load(fh)
stanza = {
    "url": body["url"],
    "relay_id": ident["relay_id"],
    "token": ident["token"],
    "name": body.get("name", ""),
    "pair_link": body.get("pairLink", "auto"),
}
os.makedirs(os.path.dirname(target), mode=0o700, exist_ok=True)
tree = {}
if os.path.exists(target):
    # Strip // line and /* */ block comments outside double-quoted strings.
    raw = open(target, encoding="utf-8").read()
    out, in_q, esc, i = [], False, False, 0
    while i < len(raw):
        ch = raw[i]
        if in_q:
            out.append(ch)
            if esc:
                esc = False
            elif ch == "\\":
                esc = True
            elif ch == '"':
                in_q = False
            i += 1
            continue
        if ch == '"':
            in_q = True
            out.append(ch)
            i += 1
            continue
        if ch == "/" and i + 1 < len(raw) and raw[i + 1] == "/":
            while i < len(raw) and raw[i] != "\n":
                i += 1
            continue
        if ch == "/" and i + 1 < len(raw) and raw[i + 1] == "*":
            end = raw.find("*/", i + 2)
            i = len(raw) if end < 0 else end + 2
            continue
        out.append(ch)
        i += 1
    clean = "".join(out).strip()
    tree = json.loads(clean) if clean else {}
tree["relay"] = stanza
tmp = target + f".tmp.{os.getpid()}"
with open(tmp, "w", encoding="utf-8") as fh:
    json.dump(tree, fh, indent=2, ensure_ascii=False)
    fh.write("\n")
os.chmod(tmp, 0o600)
os.replace(tmp, target)
print(f"wrote relay stanza to {target} (0600)")
PY
		fi

		# --- Step 6: live leg metrics + real end-to-end stream through relay ----
		if [ "$LOCAL_LIVE" -eq 1 ]; then
			log "Verifying server control connection and data tunnel on relay loopback metrics"
			ssh -o BatchMode=yes "$SSH_HOST" bash -s -- "$METRICS_PORT" <<'REMOTE_VERIFY'
set -euo pipefail
METRICS_PORT="$1"
ok=0
for _ in $(seq 1 30); do
	metrics="$(curl -fsS -m 3 "http://127.0.0.1:$METRICS_PORT/metrics" 2>/dev/null || true)"
	servers="$(printf '%s\n' "$metrics" | awk '$1=="relay_connected_servers" {print $2}')"
	tunnels="$(printf '%s\n' "$metrics" | awk '$1=="relay_data_tunnels_up" {print $2}')"
	if [ "${servers:-0}" -ge 1 ] && [ "${tunnels:-0}" -ge 1 ] 2>/dev/null; then
		ok=1
		break
	fi
	sleep 0.5
done
if [ "$ok" -ne 1 ]; then
	echo "relay leg not up after 15s: relay_connected_servers=${servers:-?} relay_data_tunnels_up=${tunnels:-?}" >&2
	exit 1
fi
echo "relay_connected_servers=${servers}, relay_data_tunnels_up=${tunnels}"
REMOTE_VERIFY

			log "Running real end-to-end relay stream probe (WSS -> Caddy -> relay -> smux -> pinned TLS -> API)"
			# Mint an unclaimed pair code; the code itself is the 5-minute relay
			# ticket. Never claiming it creates no device row, and it expires.
			if ! curl -fsS -m 15 "${CURL_TLS_ARGS[@]}" -K "$CURL_CFG" \
				-X POST --data-binary '{"link":"relay"}' \
				-o "$WORK_DIR/pair_grant.json" \
				"$SERVER_ENDPOINT/api/v1/pair"; then
				echo "deploy.sh: failed to mint a relay pair code for the end-to-end probe" >&2
				exit 1
			fi
			PROBE_TICKET="$(python3 - "$WORK_DIR/pair_grant.json" "$PUBLIC_URL" "$RELAY_ID" <<'PY'
import json
import sys

path, expected_url, expected_id = sys.argv[1:]
with open(path) as fh:
    doc = json.load(fh)
link = doc.get("link", {})
if link.get("kind") != "relay" or link.get("endpoint", "").rstrip("/") != expected_url or link.get("relayId") != expected_id:
    raise SystemExit(f"deploy.sh: pairing offer does not carry the expected relay link: {link}")
sys.stdout.write(doc["code"])
PY
			)"
			(
				cd "$REPO_ROOT"
				ARTEMIS_RELAY_TICKET="$PROBE_TICKET" GODEBUG=goindex=0 go run "$SCRIPT_DIR/probe.go" \
					-relay-url "$PUBLIC_URL" -relay-id "$RELAY_ID" \
					-pin "$SERVER_FINGERPRINT" -token-file "$STATE_DIR/local-token"
			)
			unset PROBE_TICKET

			# The probe closed its connections: active streams must drain to 0.
			idle_ok=0
			for _ in $(seq 1 20); do
				streams="$(ssh -o BatchMode=yes "$SSH_HOST" "curl -fsS -m 3 http://127.0.0.1:$METRICS_PORT/metrics" 2>/dev/null | awk '$1=="relay_active_streams" {print $2}')"
				if [ "${streams:-1}" = "0" ]; then
					idle_ok=1
					break
				fi
				sleep 0.25
			done
			if [ "$idle_ok" -ne 1 ]; then
				echo "deploy.sh: relay_active_streams did not return to 0 after probe (got ${streams:-?})" >&2
				exit 1
			fi
		fi
	else
		echo "deploy.sh: no server.json/local-token in $STATE_DIR; cannot apply local stanza" >&2
		exit 1
	fi
fi

log "Done: $PUBLIC_URL (relay_id=$RELAY_ID)"
