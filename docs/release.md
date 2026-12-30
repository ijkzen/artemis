# Releasing and Auto-Updates

Artemis updates three distribution targets from one GitHub Release on `ijkzen/artemis` (public repository, anonymous downloads):

| Target | Asset in `artemis-release.json` | Background behavior | How an update lands |
| --- | --- | --- | --- |
| Standalone Linux server (`artemisd`) | `artemisd-<ver>-linux-amd64` / `artemisd-<ver>-linux-arm64` (`kind: linux-server`) — raw executables compressed with **UPX `--lzma`** (~7–8 MiB download instead of ~25–27 MiB; self-extracting in memory, no runtime temp files, `/proc/self/exe` unchanged) | Checks after startup (60s) then every 6h; downloads and verifies the raw binary into the executable's directory and keeps it staged | When **zero session executions and zero in-process manual compactions** are open, pauses admission atomically, runs graceful `Shutdown`, links `<exe>.previous`, atomically `rename`s, and `syscall.Exec`s the new binary in the same PID (same `argv`/env). No user confirmation. |
| macOS desktop (`Artemis.app`) | `artemis-<ver>-darwin-<arch>.tar.gz` (`kind: macos-app`, single top-level `Artemis.app/` root; built with `-s -w` and no SQLite linked into the GUI binary) | Checks after startup (~15s) then every 6h when enabled; uses MyGo `Updater.Install` (gzip tar) to download, verify signature, unpack and stage beside `.app` | After staging completes, prompts once per version with a modal ("Upgrade and Restart" / "Later") and shows status/actions on Settings → About & Updates. Confirm calls `mygo.App.Relaunch()` (normal quit checks incl. busy-session confirm, managed `artemisd` stopped, bundle swapped on exit with restore-on-failure, app reopened via Launch Services). "Later" also installs on the next normal quit. |
| Android client (APK, per ABI) | `artemis-<ver>-android-arm64-v8a.apk` / `-armeabi-v7a.apk` / `-x86_64.apk` (`target: android-arm64-v8a` / `android-armeabi-v7a` / `android-x86_64`, `kind: android-apk`) | Checks after startup (~20s) then every 24h when enabled; picks `update.AndroidTargetForGOARCH(runtime.GOARCH)`, fails closed if the manifest lacks that ABI (never cross-downloads another ABI), downloads to app-private `updates/` dir and verifies manifest signature + size + SHA-256 + Ed25519 digest signature | Prompts once per version with a bottom sheet and About page action. On user tap, checks Android `REQUEST_INSTALL_PACKAGES` (opens system settings if missing), checks APK package name + signing certificate equality with installed app, and opens the **system package installer** where the user confirms Install. Android restarts the app into the new version. |

Common rules:

- **Trust root**: Ed25519-signed `artemis-release.json` verified against the public key linked into each release binary before JSON parsing (detached `artemis-release.json.sig` = base64 signature over `"artemis-release-v1\x00" || canonicalJSON`), plus per-artifact size, `sha256`, and `signature` (Ed25519 over the raw 32-byte digest, MyGo-compatible). See ADR-0003 / ADR-0005 (2026-12-26 amendments).
- **Per-client artifact selection (since v0.1.2)**: after signature verification, `Validate()` checks structure only (unique non-empty target, safe filename, size/hash/signature formats). Each client then selects only its own `(target, kind)` pair via `ArtifactFor` — other platforms' entries, foreign kinds on other targets, and future target keys never block this platform's update. `BuildManifest` still restricts published target keys to `TargetKind`. Note: `v0.1.0` binaries have the old strict global allowlist compiled in, so `v0.1.0` desktop/Linux/Android clients reject manifests containing the split Android ABI targets and must be updated manually once to `>=v0.1.2`; `v0.1.1` and `>=v0.1.2` clients can auto-update normally across full manifests.
- **Updater proxy settings (since v0.1.4)**: update check and artifact download share `update.NewHTTPClient()`, which tries explicit `*_PROXY` environment variables first and then, on macOS, the system proxy from `scutil --proxy` (HTTP/HTTPS plain-HTTP CONNECT proxy entries or `socks5://` SOCKS entries, honoring `ExceptionsList` bypass rules including CIDRs, `*.local` and `<local>`, cached for 30s; `NO_PROXY` and loopback always bypass; PAC-only auto-config URLs are not evaluated). Linux and Android use `*_PROXY` env vars only. `v0.1.2` and earlier clients only called `http.ProxyFromEnvironment`, so a macOS GUI app launched from Finder with only a system proxy configured dialed GitHub directly and failed with `headers timed out after 30s`; such clients must be installed manually once to `>=v0.1.4` (or launched once with `HTTPS_PROXY` set).
- **No GitHub REST API quota use**: stable checks fetch `https://github.com/ijkzen/artemis/releases/latest/download/artemis-release.json[.sig]`. GitHub `latest` excludes drafts and prereleases; tag-pinned artifact URLs come from the signed `tag` field. Requests never pass through the relay and carry no tokens or device IDs.
- **No downgrades or dev self-upgrades**: strict SemVer comparison (`1.10.0 > 1.9.0`, prerelease < release, build metadata ignored, leading `v` normalized). Builds stamped `0.0.0-dev*` or lacking an embedded public key never auto-update.
- **Relay** is not a self-update target (operator-updated; `scripts/relay/deploy.sh`).

## 1. One-time local key & keystore setup

Run any local build once (`make release-files`); it generates missing keys automatically and never overwrites them:

### Ed25519 release signing key

- Location: `~/.config/artemis-release/update.key` (base64 64-byte private key, mode `0600`) and `update.pub` (mode `0644`). Override directory with `ARTEMIS_RELEASE_KEY_DIR=/path`.
- `EnsureKeyPair` refuses a private key file with group/other permission bits set and refuses if `update.pub` disagrees with `update.key`. Public key is derived from `update.key` (`releasetool pubkey -key ...`) for build ldflags so signing key and embedded public key cannot drift apart.
- **Back up `update.key` offline** (password manager / encrypted USB, at least two copies). Never commit it, never send it to chat/CI logs. Losing all copies strands already-installed clients (they reject manifests signed by a new key): key rotation in this version requires users to manually install one build linked with the new public key (out-of-band trust root update; dual-signing rotation is future work).

### Android release keystore

- Location: `.secrets/android-release.keystore` and `.secrets/android-keystore.env` (both mode `0600`, `.secrets/` is gitignored) inside the repo working directory.
- First build runs `keytool -genkeypair -storetype PKCS12 -alias artemis-release -keyalg RSA -keysize 2048 -validity 10950` with a random 48-hex-char password stored in `android-keystore.env`. `release.sh` temporarily merges `android.keystore` and `android.keyAlias` into `mygo.json`, builds, and restores `mygo.json` byte-identically via `trap` cleanup — so daily `make mobile-apk` (debug key) is unaffected.
- **Back up both files offline** and keep them identical across releases. Android refuses in-place updates signed by a different key. Losing the keystore forces every user to uninstall and reinstall (losing local pairing data until re-paired).
- **One-time migration from debug-signed builds**: existing installs of `make mobile-apk` are signed with the public debug key. They cannot be updated in place by a release-keystore APK. Uninstall once (re-pair the server afterwards), or continue using debug-signed APKs if distributing only to a throwaway test emulator.

### Optional: persistent macOS code-signing certificate (`CODESIGN_IDENTITY`)

Default release builds use ad-hoc signing (`CODESIGN_IDENTITY=-`), which is valid on Apple Silicon and preserves Gatekeeper behavior described in §3. Optional improvement for a machine you control long-term: create one self-signed **Code Signing** certificate in Keychain Access (`Keychain Access → Certificate Assistant → Create a Certificate…`, e.g. Name `Artemis Code Signing`, Identity Type *Self Signed Root*, Certificate Type *Code Signing*, validity ~10 years) and run releases with:

```sh
CODESIGN_IDENTITY="Artemis Code Signing" make release TAG=v1.2.3
```

Why: ad-hoc designated requirements bind `cdhash`, which changes on every rebuild and can make macOS TCC privacy grants (Accessibility, Screen Recording, Microphone, Notifications) fail or require re-approval across auto-updates. Signing with the **same persistent certificate** keeps the `anchor` requirement constant across versions. It is still **not** an Apple Developer ID, so it does **not** bypass Gatekeeper notarization for other people's browser downloads.

## 2. Building and publishing a release

Prerequisites on the release machine (macOS host for the macOS app):

- Clean checkout on the commit to release (for publishing, `HEAD` must equal the tag's commit and tracked files must be clean; `ALLOW_DIRTY=1` allows local non-uploaded test builds).
- `gh` CLI authenticated with permission to create releases on `ijkzen/artemis`, and repository visibility **Public** (already set on 2026-12-26).
- Go toolchain (`GOTOOLCHAIN=auto` is exported by Makefile), `python3`, `upx` (UPX 5.x for Linux `--lzma` packing; override binary path with `UPX_BIN=/path/to/upx` or set `SKIP_UPX=1` to leave Linux servers uncompressed), JDK/`keytool`, Android SDK/NDK (used by `go tool mygo build -platform android`), and network access (or proxy via `HTTPS_PROXY` / system proxy) to fetch the pinned ripgrep sidecar and Gradle/Go modules.

Commands:

```sh
# Tag the commit locally (or omit: scripts/release.sh creates an annotated tag on HEAD if missing)
git tag -a v0.1.0 -m "v0.1.0"

# Build only — writes dist/release/v0.1.0/ and self-verifies everything locally (no GitHub upload)
make release-files TAG=v0.1.0

# Build, self-verify, and upload to GitHub Releases
make release TAG=v0.1.0
```

What `make release` uploads and in what order:

1. Creates (or reuses, if still an unpublished draft) a **draft** GitHub Release for `$TAG` with `--target <commitSHA>` (pins the GitHub tag to the exact built commit even if the tag was never pushed) and release notes generated from `dist/release/<tag>-notes.md`.
2. Uploads all binaries/tarballs/APK, `install-macos.sh`, and `SHA256SUMS.txt` first.
3. Uploads `artemis-release.json.sig` and `artemis-release.json` **last**, so a running client can never fetch a manifest naming files not yet uploaded.
4. Publishes the draft and marks it `latest=true` for normal tags (`v1.2.3`), or marks `--prerelease=true --latest=false` for prerelease tags (`v1.2.3-rc.1`) so a beta never hijacks stable clients.
5. Never modifies a **published** release (`gh release upload` is never run without `--clobber` on a non-draft; `--clobber` is used only when re-uploading into an existing unpublished draft after a failed attempt).

Other convenience / environment knobs:

- `MACOS_ARCHES`: defaults to host `GOARCH` (`arm64` on Apple Silicon). Keep it equal to the build host's architecture unless you also provide a matching native ripgrep sidecar (Makefile stages `scripts/ripgrep_dev.py` for the host platform). Only targets present in the manifest are offered to clients.
- `mobile-apk-release TAG=v0.1.0` (`scripts/release.sh --apk-only`): builds the three per-ABI release-signed APKs (`arm64-v8a`, `armeabi-v7a`, `x86_64`) into `dist/android-release/` for local device testing. Each build runs `mygo build -platform android/<goarch>` with its own `-o` dir and fails unless `lib/` contains only that ABI's `libmygoapp.so`.

## 3. macOS without Developer ID: Gatekeeper and installation

Full background (verified against Apple Support 102445 and Mac Help `mh40617`):

- **Can an unsigned/unnotarized `.app` be installed?** Yes, but a **browser-downloaded** `.app` carries the `com.apple.quarantine` xattr, and Gatekeeper blocks first launch. On **macOS 15 Sequoia and later, Control-click / right-click "Open" no longer bypasses Gatekeeper** for unnotarized apps.
- **First-launch manual path (browser download):**
  1. Double-click `Artemis.app` once and dismiss the warning.
  2. Open **System Settings → Privacy & Security**, scroll to **Security**.
  3. Click **Open Anyway** (button stays available for about an hour after the attempt), click **Open** in the next dialog, and enter your login password.
  4. macOS saves the exception; future launches open normally. Terminal alternative: `xattr -dr com.apple.quarantine /Applications/Artemis.app`.
- **Zero-prompt recommended first install (curl script):** `curl` does not write `com.apple.quarantine`. `scripts/install-macos.sh` (uploaded as `install-macos.sh` on every release) resolves `latest` via the web redirect (no API rate limit), downloads the `.tar.gz` and `SHA256SUMS.txt` from tag-pinned URLs, verifies `shasum -a 256 -c`, stages on the destination volume, swaps atomically into `/Applications` (or `~/Applications` when `/Applications` isn't writable), strips any stray quarantine attribute, verifies `codesign --verify --deep --strict`, and opens the app:

  ```sh
  curl -fsSL https://github.com/ijkzen/artemis/releases/latest/download/install-macos.sh | sh
  # Pin a tag or install without launching:
  curl -fsSL .../install-macos.sh | TAG=v0.1.0 NO_OPEN=1 sh
  ```

- **Why auto-updates do not keep prompting Gatekeeper:** the client downloads over Go `net/http` and unpacks with Go `archive/tar`, which create fresh files **without** `com.apple.quarantine` (`Info.plist` does not set `LSFileQuarantineEnabled`, and we never `ditto` from a quarantined source). MyGo swaps the **whole pre-signed `.app`** on exit rather than editing files inside a signed bundle (which would break its signature). Never run `spctl --master-disable` or `spctl --add` (`spctl` rule database changes are unsupported on current macOS).
- For strangers to get a zero-click browser download without Open Anyway, the only Apple-supported route is a paid Apple Developer Program membership ($99/year) + Developer ID Application signing + `notarytool` notarization + stapling (`mygo build` supports that config if added later). For yourself and small trusted teams, the curl script or one-time Open Anyway is sufficient.

## 4. Per-target operations & rollback

### Standalone Linux `artemisd`

- **UPX `--lzma` caveats:** UPX unpacks the ~27 MB image into private anonymous memory at process start (~0.5–0.7s one-time startup cost, slightly less evictable under memory pressure than file-backed mmap pages, and some AV/EDR tools flag packed binaries more readily). Pass `SKIP_UPX=1` when building to ship uncompressed binaries instead. UPX's Linux stub keeps one page of the original executable mapped so `/proc/self/exe` and `os.Executable()` resolve to the on-disk binary on modern kernels (verified end-to-end on Linux with hardlink `.previous` + `rename` + `syscall.Exec`); on very old kernels where `/proc/self/exe` is unreadable (`upx/upx#249`), server auto-update fails closed and disables itself rather than crashing. Do not pass the binary path via env var `UPX` — UPX reads env `UPX` as extra command-line flags; use `UPX_BIN`.

- Requirements for unattended self-update: Linux build with embedded public key and release version (non-dev), writable directory containing the real (symlink-resolved) `artemisd` binary, not spawned as a desktop managed child.
- Disable auto-update: `Environment=ARTEMIS_DISABLE_AUTO_UPDATE=1` in the systemd unit (or shell env).
- What "no sessions running" means: `len(r.active) == 0 && len(r.compactInflight) == 0` under the runtime lock, which also sets `paused` so new actors cannot start between check and shutdown. Already-connected idle SSE clients stay connected until `Shutdown` closes streams; their client reconnect logic reconnects to the restarted server automatically (and after `syscall.Exec` the PID does not even change). If the swap step fails, the old binary at `artemisd` is untouched and `syscall.Exec` restarts it so the service does not stay down.
- Rollback on Linux: `install -m 0755 /path/to/artemisd.previous /path/to/artemisd` (or `cp -p` + restart). Under systemd (`Restart=always` or `Restart=on-failure`) a kill or `systemctl restart` starts the restored binary.
- Manual CLI update (updates binary **on disk only**, never kills a running server):

  ```sh
  artemisd update --check   # report current vs latest, exit without changes
  artemisd update           # verify and replace on-disk binary, keep .previous
  # If the server is currently running, then restart it (e.g. systemctl restart artemisd).
  ```

- `ARTEMIS_UPDATE_BASE_URL` overrides the manifest directory URL (useful for private mirrors or loopback integration tests serving `artemis-release.json` and `.sig` from a directory; applies to Linux server, desktop, and Android). Mirror layout serves artifact files from `<base>/<filename>` as well.
- **Public GitHub mirrors fallback (`ARTEMIS_UPDATE_MIRRORS`, ADR-0041):** when no custom `ARTEMIS_UPDATE_BASE_URL` (or SSH `MirrorURL`) is set, all `internal/update` download paths (Linux `artemisd` background updater and `artemisd update` CLI, macOS desktop stream, Android APK, and client-side SSH server bootstrap download) fetch official `github.com` URLs first and, if they fail (network/timeout/non-200/stall or failed signature/hash check), fall back in order to public URL-prefix mirrors built as `<mirror>/<full GitHub URL>`. Default built-ins: `https://ghproxy.imciel.com`, `https://github.ednovas.xyz`, `https://fastgit.cc`, `https://gh-proxy.com`, `https://ghproxy.icu` (curated by 2026-12-30 live tests on both mainland Aliyun and non-proxy networks). Set `ARTEMIS_UPDATE_MIRRORS` to a comma-separated list of mirror prefixes to override the list, or to an empty string (`ARTEMIS_UPDATE_MIRRORS=""`) to disable public mirrors. Mirrors are untrusted transport: every candidate manifest passes embedded Ed25519 signature verification and every downloaded artifact passes size + SHA-256 + Ed25519 signature verification before use, so a broken or malicious mirror is skipped rather than trusted.
- `install-macos.sh` optional environment knobs for mirrors and staging: `DOWNLOAD_BASE_URL` (override the GitHub release asset base URL) and `INSTALL_DIR` (override the destination directory instead of `/Applications` or `~/Applications`).

### macOS desktop

- Managed child `artemisd` inside `Contents/Resources/artemisd` is updated together with `Artemis.app` — never independently on macOS (`ARTEMIS_MANAGED_CHILD=1` plus Linux-only gate).
- If `/Applications/Artemis.app` is not writable by the user (e.g., installed by an admin for a standard user), `mygo.Updater.Enabled()` returns false and About & Updates shows "Automatic updates are unavailable…" with an **Open Releases Page** button instead of failing silently.
- macOS rollback: download the previous version's `.tar.gz` and swap `Artemis.app`, or run the release's `install-macos.sh` pinned to the older tag (`TAG=v0.0.9 ...`).

### Android

- `REQUEST_INSTALL_PACKAGES` is declared by `internal/apkinstall/mygo-plugin.json`; no extra `<provider>` is declared because MyGo's existing `${applicationId}.mygo.files` FileProvider covers `cache-path`.
- Uninstall unknown sources permission denial is non-fatal: status becomes "needs permission" with instructions; after returning from system settings the user taps **Install** again (or runs `onAppActive` which leaves ready state intact unless version already changed).
- Rollback on Android: Android's package manager blocks downgrades in place (`versionCode` lower than installed is rejected). Uninstall + install older APK (loses local app pairing data until re-paired).
- **Per-ABI split (2026-12-27):** releases ship only the three ABI APKs and never `android-universal`. Clients from `v0.1.0` (universal era) look up `android-universal` in the manifest and therefore cannot auto-update onto a split release; install the matching ABI APK manually once (same release keystore signature, so a higher `versionCode` upgrades in place without uninstalling or losing pairing).
- **Download size optimizations (2026-12-27):** `mygo.json` sets `android.extractNativeLibs: true`, so AGP compresses `libmygoapp.so` inside the APK (~8 MiB instead of ~22 MiB STORED) and extracts it to `nativeLibraryDir` at install time; APK download drops from ~25–27 MiB per ABI to ~10.6–11.4 MiB, while ELF `PT_LOAD` 16 KB page alignment is preserved. `release.sh` also links Android `.so` with APS2 packed relocations (`-Wl,--pack-dyn-relocs=android`, API 23+). Desktop-only icons live under `resources/darwin/` and `resources/windows/` so Android/iOS packages do not ship them. Tradeoff: `extractNativeLibs: true` keeps an extracted `.so` alongside the smaller APK on device (slightly more internal storage than STORED, much smaller download).
- **Ruled-out compression avenues (researched & measured 2026-12-27):** UPX on macOS arm64 is rejected upstream and even forced `--force-macos` binaries get SIGKILLed by xnu after codesign (`upx/upx#612`); MyGo's updater `ExtractArchive` only reads `gzip.NewReader` tar so `.tar.xz`/`.tar.zst` (~13–14 MiB stripped) cannot be fed to `mygo.Updater` without replacing it; UPX `--android-shlib` on `.so` is larger than plain deflate (~16.7 MiB vs ~8.2 MiB) and has linker crashes; `RELR` relocations need API 30 while `minSdk` is 26 (hence APS2); `zip` deflate level 9 over level 6 saves only ~37 KB; `-tags=nethttpomithttp2` saves ~0.59 MB per binary but disables HTTP/2 client+server entirely. References: Android `extractNativeLibs` (<https://developer.android.com/guide/topics/manifest/application-element#extractNativeLibs>), AGP `useLegacyPackaging` (<https://developer.android.com/build/releases/agp-4-2-0-release-notes>).

## 5. Pre-release checklist

- [ ] `make check` green (includes tests for manifest signatures, domain separation, download hash/signature checks, idle gate, restart helper ordering, release pack/verify, and UI controller/modal/sheet states).
- [ ] Committed clean tree; tag `vX.Y.Z` points to the intended commit; `HEAD == tag^{commit}`.
- [ ] `~/.config/artemis-release/update.key` and `.secrets/` backed up offline; `update.key` mode `0600`.
- [ ] For Android first migration from debug key, release notes and users warned about one-time uninstall/re-pair.
- [ ] `make release-files TAG=vX.Y.Z` prints `verified release ...` and APK signer digest, and `git diff mygo.json` is empty afterwards.
- [ ] Repo visibility public; `make release TAG=vX.Y.Z` publishes and `https://github.com/ijkzen/artemis/releases/latest/download/artemis-release.json` resolves anonymously.
