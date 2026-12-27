#!/usr/bin/env bash
# install-macos.sh downloads a signed-manifest-verified Artemis.app release,
# checks its SHA-256 against SHA256SUMS.txt, and installs it atomically into
# /Applications (or ~/Applications). Downloading with curl never sets
# com.apple.quarantine, so Artemis can be opened without Gatekeeper's first-
# launch block and later in-app updates do not re-prompt for Gatekeeper.
#
# Usage:
#   curl -fsSL https://github.com/ijkzen/artemis/releases/latest/download/install-macos.sh | sh
#   TAG=v1.2.3 sh install-macos.sh          # pin a specific release tag
#   NO_OPEN=1 sh install-macos.sh           # install without launching
set -euo pipefail

REPO="${ARTEMIS_REPO:-ijkzen/artemis}"
TAG="${TAG:-${1:-}}"
ARCH="${ARCH:-}"
NO_OPEN="${NO_OPEN:-0}"

if [ "$(uname -s)" != "Darwin" ]; then
	echo "install-macos.sh: macOS is required" >&2
	exit 1
fi

if [ -z "$ARCH" ]; then
	case "$(uname -m)" in
		arm64) ARCH=arm64 ;;
		x86_64) ARCH=amd64 ;;
		*) echo "install-macos.sh: unsupported architecture $(uname -m)" >&2; exit 1 ;;
	esac
fi

if [ -z "$TAG" ]; then
	# Resolve the latest tag through the web redirect, not the REST API (no
	# unauthenticated 60/hour rate limit applies).
	LATEST_URL="$(curl -fsSL -o /dev/null -w '%{url_effective}' "https://github.com/${REPO}/releases/latest")"
	TAG="${LATEST_URL##*/}"
fi

case "$TAG" in
	v[0-9]*.[0-9]*.[0-9]*) ;;
	*) echo "install-macos.sh: invalid release tag '$TAG'" >&2; exit 1 ;;
esac

VER="${TAG#v}"
ARCHIVE="artemis-${VER}-darwin-${ARCH}.tar.gz"
BASE_URL="${DOWNLOAD_BASE_URL:-https://github.com/${REPO}/releases/download/${TAG}}"

TMP="$(mktemp -d "${TMPDIR:-/tmp}/artemis-install.XXXXXX")"
STAGE=""
cleanup() {
	rc=$?
	trap - EXIT
	rm -rf "$TMP" || true
	if [ -n "$STAGE" ] && [ -d "$STAGE" ]; then
		rm -rf "$STAGE" || true
	fi
	exit "$rc"
}
trap cleanup EXIT

echo "Downloading Artemis $TAG ($ARCH) from ${REPO}…"
curl -fL --retry 3 -o "$TMP/$ARCHIVE" "$BASE_URL/$ARCHIVE"
curl -fL --retry 3 -o "$TMP/SHA256SUMS.txt" "$BASE_URL/SHA256SUMS.txt"

(
	cd "$TMP"
	if command -v shasum >/dev/null 2>&1; then
		grep "  ${ARCHIVE}\$" SHA256SUMS.txt | shasum -a 256 -c -
	else
		grep "  ${ARCHIVE}\$" SHA256SUMS.txt | sha256sum -c -
	fi
)

tar -xzf "$TMP/$ARCHIVE" -C "$TMP"
if [ ! -d "$TMP/Artemis.app" ]; then
	echo "install-macos.sh: archive did not unpack Artemis.app" >&2
	exit 1
fi

if [ -n "${INSTALL_DIR:-}" ]; then
	DEST_DIR="$INSTALL_DIR"
	mkdir -p "$DEST_DIR"
elif [ -w /Applications ]; then
	DEST_DIR="/Applications"
else
	DEST_DIR="$HOME/Applications"
	mkdir -p "$DEST_DIR"
fi

# Stage on the destination volume so mv is an atomic rename, not a copy.
STAGE="$(mktemp -d "$DEST_DIR/.artemis-stage.XXXXXX")"
mv "$TMP/Artemis.app" "$STAGE/Artemis.app"
xattr -dr com.apple.quarantine "$STAGE/Artemis.app" 2>/dev/null || true

DEST="$DEST_DIR/Artemis.app"
if [ -d "$DEST" ]; then
	mv "$DEST" "$STAGE/Previous-Artemis.app"
fi
if ! mv "$STAGE/Artemis.app" "$DEST"; then
	if [ -d "$STAGE/Previous-Artemis.app" ]; then
		mv "$STAGE/Previous-Artemis.app" "$DEST"
	fi
	echo "install-macos.sh: failed to move Artemis.app into $DEST_DIR" >&2
	exit 1
fi

codesign --verify --deep --strict "$DEST" 2>/dev/null || \
	echo "install-macos.sh: warning: codesign verification reported an issue" >&2

echo "Installed $DEST ($TAG)."
if [ "$NO_OPEN" != "1" ]; then
	open "$DEST"
fi
