#!/usr/bin/env bash
# release.sh builds Artemis release artifacts locally on the tagged commit,
# signs artemis-release.json with the offline Ed25519 key, and optionally
# uploads them to GitHub Releases as a draft published only after every asset
# and (last) the signed manifest are uploaded.
#
# Modes:
#   scripts/release.sh --local     # build + self-verify into dist/release/<tag>/
#   scripts/release.sh --publish   # upload an already built dist/release/<tag>/
#   scripts/release.sh --apk-only  # only build release-signed Android APKs (one per ABI)
#
# Environment:
#   TAG                       required release tag vX.Y.Z (or vX.Y.Z-pre)
#   ALLOW_DIRTY=1             allow local --local build from non-tag / dirty HEAD
#   MACOS_ARCHES="arm64"      macOS architectures to build (default: host GOARCH)
#   CODESIGN_IDENTITY="-"     ad-hoc default, or a persistent codesign cert name
#   UPX_BIN                   path to upx binary (default: upx from PATH; packs Linux servers with --lzma)
#   ARTEMIS_RELEASE_KEY_DIR   Ed25519 key directory (default ~/.config/artemis-release)
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

MODE="${1:---local}"
TAG="${TAG:-}"
REPO="${ARTEMIS_RELEASE_REPO:-ijkzen/artemis}"
KEY_DIR="${ARTEMIS_RELEASE_KEY_DIR:-$HOME/.config/artemis-release}"
MACOS_ARCHES="${MACOS_ARCHES:-$(go env GOARCH)}"
CODESIGN_IDENTITY="${CODESIGN_IDENTITY:--}"
ALLOW_DIRTY="${ALLOW_DIRTY:-0}"

if [[ ! "$TAG" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]]; then
	echo "release.sh: TAG must look like v1.2.3 (or v1.2.3-rc.1), got '$TAG'" >&2
	exit 1
fi
VERSION="${TAG#v}"
OUT_DIR="$ROOT/dist/release/$TAG"
NOTES_FILE="$ROOT/dist/release/$TAG-notes.md"

# Kept clean per worktree state.
mkdir -p "$ROOT/dist"
WORK="$(mktemp -d "$ROOT/dist/.release-work.XXXXXX")"
MYGO_BACKUP=""
cleanup() {
	rc=$?
	trap - EXIT
	if [ -n "$MYGO_BACKUP" ] && [ -f "$MYGO_BACKUP" ]; then
		mv -f "$MYGO_BACKUP" "$ROOT/mygo.json" || true
	fi
	rm -rf "$WORK" || true
	exit "$rc"
}
trap cleanup EXIT

# --- Tag / tree checks -----------------------------------------------------
COMMIT="$(git rev-parse -q --verify "refs/tags/${TAG}^{commit}" 2>/dev/null || true)"
if [ -z "$COMMIT" ]; then
	if [ "$MODE" = "--publish" ]; then
		echo "release.sh: tag $TAG does not exist locally; create or fetch it first" >&2
		exit 1
	fi
	git tag -a "$TAG" -m "$TAG" HEAD
	COMMIT="$(git rev-parse -q --verify "refs/tags/${TAG}^{commit}")"
	echo "Created local annotated tag $TAG on HEAD"
fi

HEAD_SHA="$(git rev-parse HEAD)"
if [ "$ALLOW_DIRTY" != "1" ] && [ -n "$(git status --porcelain --untracked-files=no)" ]; then
	echo "release.sh: tracked working tree is dirty; commit first (or ALLOW_DIRTY=1 for a local test build)" >&2
	exit 1
fi
if [ "$HEAD_SHA" != "$COMMIT" ]; then
	if [ "$MODE" = "--publish" ]; then
		echo "release.sh: HEAD ($HEAD_SHA) is not the commit tagged $TAG ($COMMIT); checkout the tag to publish" >&2
		exit 1
	fi
	echo "release.sh: warning: building current HEAD ($HEAD_SHA) stamped as $TAG whose tag points at $COMMIT (ALLOW_DIRTY=$ALLOW_DIRTY)"
fi

# --- Ed25519 update key ----------------------------------------------------
PUB="$(go run ./scripts/releasetool keygen -dir "$KEY_DIR")"
PRIV_KEY_FILE="$KEY_DIR/update.key"
echo "Update signing key ready: $PRIV_KEY_FILE (public key embedded in builds)"

# --- Android release keystore (only when building APK) ---------------------
KS_DIR="$ROOT/.secrets"
KS_FILE="$KS_DIR/android-release.keystore"
KS_ENV="$KS_DIR/android-keystore.env"

ensure_android_keystore() {
	mkdir -p "$KS_DIR"
	chmod 700 "$KS_DIR"
	if [ -f "$KS_FILE" ]; then
		if [ ! -f "$KS_ENV" ]; then
			echo "release.sh: $KS_FILE exists but $KS_ENV is missing; restore the password file or remove both to generate fresh ones" >&2
			exit 1
		fi
		return
	fi
	if [ -f "$KS_ENV" ]; then
		echo "release.sh: $KS_ENV exists without $KS_FILE; restore the keystore or remove both" >&2
		exit 1
	fi
	local keytool_bin pass
	keytool_bin="$(command -v keytool || true)"
	if [ -z "$keytool_bin" ] && [ -x "/Applications/Android Studio.app/Contents/jbr/Contents/Home/bin/keytool" ]; then
		keytool_bin="/Applications/Android Studio.app/Contents/jbr/Contents/Home/bin/keytool"
	fi
	if [ -z "$keytool_bin" ]; then
		echo "release.sh: keytool not found; install a JDK or add keytool to PATH" >&2
		exit 1
	fi
	pass="$(python3 -c 'import secrets; print(secrets.token_hex(24))')"
	(
		umask 077
		printf 'MYGO_ANDROID_KEYSTORE_PASSWORD=%s\nMYGO_ANDROID_KEY_PASSWORD=%s\n' "$pass" "$pass" > "$KS_ENV"
	)
	chmod 600 "$KS_ENV"
	"$keytool_bin" -genkeypair -keystore "$KS_FILE" -storetype PKCS12 \
		-alias artemis-release -keyalg RSA -keysize 2048 -validity 10950 \
		-dname "CN=Artemis Release, O=Artemis" \
		-storepass "$pass" -keypass "$pass" >/dev/null 2>&1
	chmod 600 "$KS_FILE"
	cat >&2 <<EOF
Generated Android release keystore: $KS_FILE
Passwords saved in: $KS_ENV (0600). BACK UP BOTH FILES outside this machine.
IMPORTANT: Installed Artemis builds signed with the old debug key must be
uninstalled once (and re-paired) before this release-signed build can install.
EOF
}

apksigner_bin() {
	local sdk="${ANDROID_HOME:-${ANDROID_SDK_ROOT:-$HOME/Library/Android/sdk}}"
	if command -v apksigner >/dev/null 2>&1; then
		command -v apksigner
		return 0
	fi
	ls -d "$sdk"/build-tools/*/apksigner 2>/dev/null | sort | tail -n 1 || true
}

build_android_apk() {
	local dest_apk="$1" goarch="$2" abi="$3"
	ensure_android_keystore
	# Source password env file (KEY=value hex lines).
	set -a
	# shellcheck disable=SC1090
	. "$KS_ENV"
	set +a
	export MYGO_ANDROID_KEYSTORE_PASSWORD
	export MYGO_ANDROID_KEY_PASSWORD

	MYGO_BACKUP="$WORK/mygo.json.bak"
	cp -p "$ROOT/mygo.json" "$MYGO_BACKUP"
	python3 - "$ROOT/mygo.json" "$KS_FILE" <<'PY'
import json, sys
path, ks = sys.argv[1], sys.argv[2]
raw = open(path, encoding="utf-8").read()
d = json.loads(raw)
android = dict(d.get("android") or {})
android["keystore"] = ks
android["keyAlias"] = "artemis-release"
d["android"] = android
open(path, "w", encoding="utf-8").write(json.dumps(d, ensure_ascii=False, indent=2) + "\n")
PY

	# APS2 packed relocations (supported since Android API 23; minSdk here is
	# 26) shrink .rela.dyn from ~2.3 MiB to ~0.4 MiB and the installed .so.
	export MYGO_LDFLAGS="-X github.com/ijkzen/artemis/internal/version.Version=$VERSION -X github.com/ijkzen/artemis/internal/update.publicKeyB64=$PUB"
	# A fresh -o dir per ABI matters: MyGo names the APK <slug>-<version>.apk
	# regardless of arch, and a shared output dir would collide.
	local mygo_out="$WORK/android-$abi"
	CGO_LDFLAGS="-Wl,--pack-dyn-relocs=android" go tool mygo build -platform "android/$goarch" -version "$VERSION" -o "$mygo_out" .

	cp -p "$MYGO_BACKUP" "$ROOT/mygo.json"
	cmp -s "$MYGO_BACKUP" "$ROOT/mygo.json" || { echo "release.sh: mygo.json was not restored identically" >&2; exit 1; }
	rm -f "$MYGO_BACKUP"
	MYGO_BACKUP=""

	local apk
	apk="$(find "$mygo_out/android" -maxdepth 1 -type f -name '*.apk' | head -n 1)"
	if [ -z "$apk" ] || [ ! -f "$apk" ]; then
		echo "release.sh: mygo build for android/$goarch did not produce an APK under $mygo_out/android" >&2
		exit 1
	fi
	# Hard gate: never publish an APK labelled for one ABI that carries others.
	python3 - "$apk" "$abi" <<'PY'
import sys, zipfile
apk, want_abi = sys.argv[1], sys.argv[2]
with zipfile.ZipFile(apk) as z:
    names = set(z.namelist())
    abis = sorted({n.split("/")[1] for n in names if n.startswith("lib/") and n.count("/") >= 2 and n.endswith(".so")})
    want_so = f"lib/{want_abi}/libmygoapp.so"
    if abis != [want_abi] or want_so not in names:
        sys.exit(f"release.sh: {apk} has native ABIs {abis}, want only [{want_abi}] with {want_so}")
PY
	mkdir -p "$(dirname "$dest_apk")"
	cp "$apk" "$dest_apk"
	chmod 0644 "$dest_apk"

	local apksigner
	apksigner="$(apksigner_bin)"
	if [ -n "$apksigner" ] && [ -x "$apksigner" ]; then
		"$apksigner" verify --print-certs "$dest_apk" | grep -E 'Signer #1 certificate SHA-256 digest' || true
	fi
}

write_notes() {
	mkdir -p "$(dirname "$NOTES_FILE")"
	local script_url="https://github.com/${REPO}/releases/download/${TAG}/install-macos.sh"
	cat > "$NOTES_FILE" <<EOF
# Artemis $TAG

## macOS Desktop（macOS 桌面端）

**推荐：一行命令安装（无 Gatekeeper 首启拦截）/ Zero-prompt install via curl:**

\`\`\`sh
curl -fsSL ${script_url} | sh
\`\`\`

也可以直接用浏览器下载归档后手动安装，首次打开需要通过系统设置放行（macOS 15 起已取消右键“打开”绕过）：
If you download the tarball with a browser instead, macOS attaches a quarantine flag. On first launch:

1. 双击打开一次（会弹出未识别开发者警告后取消）。Try opening \`Artemis.app\` once.
2. 打开 **系统设置 → 隐私与安全性**，往下找到 **安全性**。Open **System Settings → Privacy & Security**, scroll to **Security**.
3. 点击 **“仍要打开” (Open Anyway)**，再点 **“打开”** 并输入登录密码。Click **Open Anyway**, then **Open**, and enter your login password.

命令行手动放行（仅你自己信任的机器上）：\`xattr -dr com.apple.quarantine /path/to/Artemis.app\`

以后的版本会通过应用内自动更新静默完成替换（后台下载、下载完成后询问是否重启升级），不再弹 Gatekeeper 首启警告。

## 独立 Linux Server

Release 提供 \`artemisd-${VERSION}-linux-amd64\` 和 \`artemisd-${VERSION}-linux-arm64\` 可执行文件（UPX \`--lzma\` 压缩，运行时内存自解压，路径与自更新语义不变）。
独立 Linux Server 默认在后台检查并自动下载新版本，在**没有任何会话运行（且没有手动压缩在跑）**时自动暂停准入、优雅停服、原子替换二进制并原地重启（旧二进制保留为 \`artemisd.previous\`）。设 \`ARTEMIS_DISABLE_AUTO_UPDATE=1\` 可关闭；也可手动执行 \`artemisd update [--check]\` 更新磁盘上的二进制。

## Android（安卓客户端）

Release 按 CPU 架构（ABI）拆分为 3 个独立 APK（不再提供 universal 大包）：
- \`artemis-${VERSION}-android-arm64-v8a.apk\`（target \`android-arm64-v8a\`）：**几乎所有近年的安卓真机选这个**（64 位 ARM）。
- \`artemis-${VERSION}-android-armeabi-v7a.apk\`（target \`android-armeabi-v7a\`）：老旧 32 位 ARM 设备。
- \`artemis-${VERSION}-android-x86_64.apk\`（target \`android-x86_64\`）：x86_64 模拟器 / Intel 设备。

三个包均使用固定的本地 release keystore 签名，启用 \`REQUEST_INSTALL_PACKAGES\`。
应用内自动更新会按当前设备的 ABI 自动选择对应 APK（找不到匹配 ABI 时拒绝下载，绝不跨架构安装），下载完成并校验后提示你安装；安装仍需在 Android 系统弹窗里手动确认。首次使用若设备“安装未知应用”权限未开，会跳转系统设置页引导开启。
从 universal 包的旧版本（如 \`v0.1.0\`）升级到按 ABI 拆分的版本：旧版自动更新只认 \`android-universal\`，不会自动切换到分包；请手动下载 \`android-arm64-v8a\` 包覆盖安装一次（同一 release keystore 签名且新版本号更高时原地升级，无需卸载、不丢配对信息）。
若你之前安装的是 debug 签名的包，首次换用本 release keystore 签名的版本需要**先卸载旧包**（Android 签名一致性限制；卸载会清除本地配对信息，请重新配对）。
EOF
}

# --- Modes -----------------------------------------------------------------
if [ "$MODE" = "--apk-only" ]; then
	OUT_APK_DIR="$ROOT/dist/android-release"
	for pair in arm64:arm64-v8a arm:armeabi-v7a amd64:x86_64; do
		goarch="${pair%%:*}"
		abi="${pair#*:}"
		apk_name="artemis-$VERSION-android-$abi.apk"
		echo "== building Android release APK ($abi, GOARCH=$goarch) =="
		build_android_apk "$OUT_APK_DIR/$apk_name" "$goarch" "$abi"
		echo "Built release APK: $OUT_APK_DIR/$apk_name"
	done
	exit 0
fi

if [ "$MODE" = "--local" ]; then
	rm -rf "$OUT_DIR"
	mkdir -p "$OUT_DIR"
	write_notes

	# 1. Linux server binaries (raw executables, UPX-packed with --lzma).
	# Verified: on Linux UPX keeps /proc/self/exe and os.Executable() on the
	# original file path, so hardlink .previous + rename + syscall.Exec self-update
	# continues to work unchanged. Use indexed arrays only so stock macOS
	# /bin/bash (3.2) can run the script.
	map_args=()
	UPX_BIN="${UPX_BIN:-}"
	if [ -z "$UPX_BIN" ]; then UPX_BIN="$(command -v upx || true)"; fi
	if [ "${SKIP_UPX:-0}" != "1" ]; then
		if [ -z "$UPX_BIN" ] || ! command -v "$UPX_BIN" >/dev/null 2>&1; then
			echo "release.sh: upx not found; install upx (e.g. brew install upx) or set UPX_BIN=/path/to/upx (SKIP_UPX=1 packs uncompressed)" >&2
			exit 1
		fi
	fi
	for arch in amd64 arm64; do
		name="artemisd-$VERSION-linux-$arch"
		echo "== building linux/$arch server =="
		CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath \
			-ldflags "-s -w -X github.com/ijkzen/artemis/internal/version.Version=$VERSION -X github.com/ijkzen/artemis/internal/update.publicKeyB64=$PUB" \
			-o "$OUT_DIR/$name" ./cmd/artemisd
		chmod 0755 "$OUT_DIR/$name"
		if [ "${SKIP_UPX:-0}" != "1" ]; then
			raw_size="$(wc -c < "$OUT_DIR/$name" | tr -d ' ')"
			"$UPX_BIN" -q --lzma "$OUT_DIR/$name"
			"$UPX_BIN" -q -t "$OUT_DIR/$name"
			chmod 0755 "$OUT_DIR/$name"
			packed_size="$(wc -c < "$OUT_DIR/$name" | tr -d ' ')"
			echo "   UPX --lzma: $raw_size -> $packed_size bytes"
		fi
		map_args+=(-map "linux-$arch=$name")
	done

	# 2. macOS desktop .app archives.
	if [ "$(uname -s)" = "Darwin" ]; then
		for arch in $MACOS_ARCHES; do
			echo "== building macOS Artemis.app ($arch) =="
			app_out="$WORK/mac-$arch"
			make app APP_DIR="$app_out" VERSION="$VERSION" \
				UPDATE_PUBLIC_KEY="$PUB" CODESIGN_IDENTITY="$CODESIGN_IDENTITY"
			codesign --verify --deep --strict "$app_out/Artemis.app"
			tar_name="artemis-$VERSION-darwin-$arch.tar.gz"
			go run ./scripts/releasetool pack-app -app "$app_out/Artemis.app" -out "$OUT_DIR/$tar_name"
			map_args+=(-map "darwin-$arch=$tar_name")
		done
	else
		echo "release.sh: macOS .app artifacts skipped on non-Darwin host" >&2
	fi

	# 3. Android release APKs (one per ABI).
	if [ "${SKIP_ANDROID:-0}" != "1" ]; then
		for pair in arm64:arm64-v8a arm:armeabi-v7a amd64:x86_64; do
			goarch="${pair%%:*}"
			abi="${pair#*:}"
			apk_name="artemis-$VERSION-android-$abi.apk"
			echo "== building Android release APK ($abi) =="
			build_android_apk "$OUT_DIR/$apk_name" "$goarch" "$abi"
			map_args+=(-map "android-$abi=$apk_name")
		done
	fi

	# 4. curl install helper asset and signed manifest (manifest last).
	cp scripts/install-macos.sh "$OUT_DIR/install-macos.sh"
	chmod 0755 "$OUT_DIR/install-macos.sh"

	go run ./scripts/releasetool manifest -dir "$OUT_DIR" -version "$VERSION" -tag "$TAG" \
		-key "$PRIV_KEY_FILE" -notes-file "$NOTES_FILE" "${map_args[@]}"
	go run ./scripts/releasetool verify -dir "$OUT_DIR" -pub "$PUB"

	echo ""
	echo "Release files built and self-verified in $OUT_DIR"
	ls -lh "$OUT_DIR"
	echo "To upload to GitHub Releases (as a draft, publishing only after upload): make release TAG=$TAG"
	exit 0
fi

if [ "$MODE" = "--publish" ]; then
	go run ./scripts/releasetool verify -dir "$OUT_DIR" -pub "$PUB"
	if ! gh release view "$TAG" --repo "$REPO" >/dev/null 2>&1; then
		create_args=(--draft --target "$COMMIT" --title "Artemis $TAG" --notes-file "$NOTES_FILE")
		if [[ "$TAG" == *-* ]]; then
			create_args+=(--prerelease)
		fi
		gh release create "$TAG" --repo "$REPO" "${create_args[@]}"
		clobber_flag=()
	else
		is_draft="$(gh release view "$TAG" --repo "$REPO" --json isDraft --jq .isDraft)"
		if [ "$is_draft" != "true" ]; then
			echo "release.sh: release $TAG already exists and is published; refusing to overwrite a published release" >&2
			exit 1
		fi
		echo "Reusing existing draft release $TAG on GitHub (safe to re-upload with --clobber into draft)"
		clobber_flag=(--clobber)
	fi

	# Upload big artifacts + SHA256SUMS + install script first, manifest last.
	assets=()
	for f in "$OUT_DIR"/*; do
		base_f="$(basename "$f")"
		case "$base_f" in
			artemis-release.json|artemis-release.json.sig) continue ;;
		esac
		assets+=("$f")
	done
	# bash 3.2 treats "${arr[@]}" on an empty array as unbound under set -u.
	gh release upload "$TAG" --repo "$REPO" "${assets[@]}" ${clobber_flag[@]+"${clobber_flag[@]}"}
	gh release upload "$TAG" --repo "$REPO" "$OUT_DIR/artemis-release.json.sig" "$OUT_DIR/artemis-release.json" ${clobber_flag[@]+"${clobber_flag[@]}"}

	if [[ "$TAG" == *-* ]]; then
		gh release edit "$TAG" --repo "$REPO" --draft=false --prerelease=true --latest=false
	else
		gh release edit "$TAG" --repo "$REPO" --draft=false --prerelease=false --latest=true
	fi
	echo "Published release $TAG on $REPO"
	exit 0
fi

echo "release.sh: unknown mode $MODE (expected --local, --publish, or --apk-only)" >&2
exit 2
