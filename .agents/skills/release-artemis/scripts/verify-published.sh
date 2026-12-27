#!/usr/bin/env bash
# verify-published.sh — anonymous, end-to-end verification of a published Artemis GitHub Release.
#
# Usage: verify-published.sh <TAG> [LOCAL_DIST_DIR]
#   TAG           Release tag, e.g. v0.1.5 (stable) or v0.2.0-beta.1 (prerelease).
#   LOCAL_DIST    Optional path to local dist/release/<tag> directory. When omitted and
#                 <repo>/dist/release/<TAG> exists, online assets are also byte-compared to it.
#
# Checks (all must pass, exit non-zero on first failure):
#   1. Downloads all 10 release assets ANONYMOUSLY (plain curl, no gh token) from tag-pinned URLs.
#   2. SHA256SUMS.txt check passes and `releasetool verify` passes Ed25519 manifest + 6 artifact signatures.
#   3. Manifest version/tag, 6 exact targets and their expected kinds match the release contract.
#   4. All 3 downloaded APKs carry the expected Android release signing cert digest.
#   5. GitHub release is non-draft (and non-prerelease for stable tags); targetCommitish equals tag commit;
#      for stable tags releases/latest/download serves the exact same manifest bytes.
#   6. Online bytes equal local dist bytes (when local dist exists or was passed).

set -euo pipefail

if [ "$#" -lt 1 ] || [ "$#" -gt 2 ]; then
	echo "usage: verify-published.sh <TAG> [LOCAL_DIST_DIR]" >&2
	exit 2
fi
TAG="$1"
case "$TAG" in
	v[0-9A-Za-z.-]*) ;;
	*)
		echo "verify-published: invalid TAG '$TAG' (expected vX.Y.Z...)" >&2
		exit 2
		;;
esac
case "$TAG" in
	*/*|*..*) echo "verify-published: unsafe TAG '$TAG'" >&2; exit 2 ;;
esac

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
REPO="$(cd "$SCRIPT_DIR/../../../.." && pwd -P)"
if [ ! -f "$REPO/scripts/releasetool" ] && [ ! -d "$REPO/scripts/releasetool" ]; then
	REPO="$(git rev-parse --show-toplevel)"
fi

VERSION="${TAG#v}"
EXPECTED_CERT="${ANDROID_CERT_SHA256:-6a06b3087fb703cdad509736f1f6413a432d658d91cfb3ead46e84d89a522421}"

# Local proxy default for GitHub large downloads (direct connections stall on this host);
# respects an already-set caller proxy.
export https_proxy="${https_proxy:-${HTTPS_PROXY:-http://127.0.0.1:7897}}"
export HTTPS_PROXY="${HTTPS_PROXY:-$https_proxy}"
export NO_PROXY="${NO_PROXY:-localhost,127.0.0.1}"
export no_proxy="${no_proxy:-$NO_PROXY}"

TMP="$(mktemp -d "${TMPDIR:-/tmp}/artemis-verify.XXXXXX")"
cleanup() {
	rc=$?
	trap - EXIT
	rm -rf "$TMP" || true
	exit "$rc"
}
trap cleanup EXIT

if [ "$#" -ge 2 ]; then
	LOCAL_DIST="$2"
else
	LOCAL_DIST="$REPO/dist/release/$TAG"
fi
LOCAL_ARG=""
if [ -d "$LOCAL_DIST" ]; then
	LOCAL_ARG="$LOCAL_DIST"
elif [ "$#" -ge 2 ]; then
	echo "verify-published: explicit LOCAL_DIST_DIR does not exist: $LOCAL_DIST" >&2
	exit 1
fi

ASSETS="artemis-$VERSION-darwin-arm64.tar.gz
artemisd-$VERSION-linux-amd64
artemisd-$VERSION-linux-arm64
artemis-$VERSION-android-arm64-v8a.apk
artemis-$VERSION-android-armeabi-v7a.apk
artemis-$VERSION-android-x86_64.apk
artemis-release.json
artemis-release.json.sig
SHA256SUMS.txt
install-macos.sh"

BASE_URL="https://github.com/ijkzen/artemis/releases/download/$TAG"
echo "== anonymous download from $BASE_URL =="
for name in $ASSETS; do
	curl -fsSL --retry 3 --retry-all-errors "$BASE_URL/$name" -o "$TMP/$name"
done

echo "== SHA256SUMS =="
(cd "$TMP" && shasum -a 256 -c SHA256SUMS.txt)

echo "== Ed25519 manifest and artifact signatures =="
PUB_FILE="${ARTEMIS_UPDATE_PUB:-$HOME/.config/artemis-release/update.pub}"
if [ ! -f "$PUB_FILE" ]; then
	echo "verify-published: update public key not found at $PUB_FILE (set ARTEMIS_UPDATE_PUB)" >&2
	exit 1
fi
(cd "$REPO" && go run ./scripts/releasetool verify -dir "$TMP" -pub "$(cat "$PUB_FILE")")

echo "== manifest targets/kinds, online-vs-local bytes =="
python3 -I - "$TMP" "$VERSION" "$TAG" "$LOCAL_ARG" <<'PY'
import hashlib, json, sys
from pathlib import Path

tmp, version, tag, local_arg = Path(sys.argv[1]), sys.argv[2], sys.argv[3], sys.argv[4]
m = json.loads((tmp / "artemis-release.json").read_text())
assert m["version"] == version, f"manifest version {m['version']} != {version}"
assert m["tag"] == tag, f"manifest tag {m['tag']} != {tag}"
want = {
    "darwin-arm64": "macos-app",
    "linux-amd64": "linux-server",
    "linux-arm64": "linux-server",
    "android-arm64-v8a": "android-apk",
    "android-armeabi-v7a": "android-apk",
    "android-x86_64": "android-apk",
}
got = {a["target"]: a["kind"] for a in m["artifacts"]}
assert got == want, f"manifest (target, kind) map mismatch: got {got}, want {want}"
print("manifest version/tag and exact 6 (target, kind) pairs OK")

if local_arg:
    local = Path(local_arg)
    names = [
        f"artemis-{version}-darwin-arm64.tar.gz",
        f"artemisd-{version}-linux-amd64",
        f"artemisd-{version}-linux-arm64",
        f"artemis-{version}-android-arm64-v8a.apk",
        f"artemis-{version}-android-armeabi-v7a.apk",
        f"artemis-{version}-android-x86_64.apk",
        "artemis-release.json", "artemis-release.json.sig", "SHA256SUMS.txt", "install-macos.sh",
    ]
    for name in names:
        online_b = (tmp / name).read_bytes()
        local_b = (local / name).read_bytes()
        assert hashlib.sha256(online_b).digest() == hashlib.sha256(local_b).digest(), f"online != local bytes: {name}"
    print(f"all 10 online assets byte-identical to local build at {local}")
PY

echo "== Android release cert digests =="
apksigner_bin() {
	if command -v apksigner >/dev/null 2>&1; then
		command -v apksigner
		return 0
	fi
	local sdk="${ANDROID_HOME:-${ANDROID_SDK_ROOT:-$HOME/Library/Android/sdk}}"
	ls -d "$sdk"/build-tools/*/apksigner 2>/dev/null | sort | tail -n 1 || true
}
APKSIGNER="$(apksigner_bin)"
if [ -z "$APKSIGNER" ] || [ ! -x "$APKSIGNER" ]; then
	echo "verify-published: apksigner not found; cannot verify Android cert digests" >&2
	exit 1
fi
CERT_LOWER="$(printf '%s' "$EXPECTED_CERT" | tr 'A-F' 'a-f')"
for abi in arm64-v8a armeabi-v7a x86_64; do
	apk="$TMP/artemis-$VERSION-android-$abi.apk"
	digest="$("$APKSIGNER" verify --print-certs "$apk" | awk '/certificate SHA-256 digest:/ {print $NF; exit}' | tr 'A-F' 'a-f')"
	if [ "$digest" != "$CERT_LOWER" ]; then
		echo "verify-published: $abi APK cert $digest != expected $CERT_LOWER" >&2
		exit 1
	fi
	echo "apk $abi cert SHA-256 OK ($digest)"
done

echo "== GitHub release state and tag commit =="
REL_JSON="$(gh release view "$TAG" --repo ijkzen/artemis --json isDraft,isPrerelease,tagName,targetCommitish)"
TAG_SHA_REMOTE="$(git ls-remote https://github.com/ijkzen/artemis.git "refs/tags/$TAG^{}" | awk 'NR==1 {print $1}')"
if [ -z "$TAG_SHA_REMOTE" ]; then
	TAG_SHA_REMOTE="$(git ls-remote https://github.com/ijkzen/artemis.git "refs/tags/$TAG" | awk 'NR==1 {print $1}')"
fi
if [ -z "$TAG_SHA_REMOTE" ]; then
	echo "verify-published: remote tag $TAG not found on origin" >&2
	exit 1
fi
python3 -I - "$REL_JSON" "$TAG" "$TAG_SHA_REMOTE" <<'PY'
import json, sys
rel = json.loads(sys.argv[1])
tag, commit = sys.argv[2], sys.argv[3]
assert rel["tagName"] == tag, rel
assert rel["isDraft"] is False, f"release is still draft: {rel}"
if "-" not in tag:
    assert rel["isPrerelease"] is False, f"stable tag marked prerelease: {rel}"
assert rel["targetCommitish"] == commit, f"targetCommitish {rel['targetCommitish']} != remote tag commit {commit}"
print(f"release published (isDraft=false, isPrerelease={rel['isPrerelease']}), commit {commit} OK")
PY

if [[ "$TAG" != *-* ]]; then
	echo "== releases/latest points to this release =="
	curl -fsSL --retry 3 --retry-all-errors \
		"https://github.com/ijkzen/artemis/releases/latest/download/artemis-release.json" -o "$TMP/latest-manifest.json"
	cmp -s "$TMP/latest-manifest.json" "$TMP/artemis-release.json" || {
		echo "verify-published: releases/latest manifest differs from $TAG manifest" >&2
		exit 1
	}
	echo "releases/latest manifest matches $TAG"
fi

echo "ALL VERIFICATIONS PASSED for $TAG (version $VERSION)"
