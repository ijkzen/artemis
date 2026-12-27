---
name: release-artemis
description: Publish a new Artemis release end-to-end (gate check, clean commit on main, annotated tag, signed macOS/Linux/Android builds, draft-then-publish GitHub Release, anonymous online verification). Use whenever the user asks to 发布新版本、发布一个新版本、发一个新版本、发版、发一个版本、打 tag 发版、打包发布到 GitHub Releases, or to retry/resume/repair an interrupted release upload (续传、补传、发布失败重试), even if they only say “发个新版” or “release 一下”.
---

# Artemis 发布新版本全流程

把 `v0.1.1`–`v0.1.4` 实战中验证过的发版流程沉淀在这里：**门禁与干净提交 → tag 与推送 → 构建签名 → 草稿先行发布 → 线上匿名全量核验**。脚本和协议细节的唯一事实源是仓库里的 `docs/release.md` 与 `scripts/release.sh`；本 skill 管流程顺序、人机确认点，以及历次实踩过、从代码里一眼看不出的坑。

## 1. 不可违背的红线

- **只在用户要求发版时执行 commit/push/tag/上传**；用户只要本地验证时跑 `make release-files` 或停在本地门禁。直接提交到 `main`（未经用户明确要求绝不建分支）。版本号或范围不明确时用 `AskUserQuestion` 中文提问。
- **绝不 `git add -A` / `git commit -a` / `git reset --hard` / `git checkout -- .` / `git stash`**：这台机器经常有并行会话在同一工作区留未提交或未暂存改动（曾实测同时有 20+ 个别人的改动文件）。只显式暂存/提交**本次发版自己的文件**。若共享工作区不干净或并行会话正在改代码，发版构建一律放到隔离的临时 worktree（见 §3），绝不用 `ALLOW_DIRTY=1` 把别人改了一半的代码打进发布包。
- **密钥与凭据只看路径和公开指纹，绝不打印、写日志或复制值到上下文**：
  - Ed25519 更新密钥：`~/.config/artemis-release/update.key`（0600）与 `update.pub`。若文件已存在，`releasetool keygen` 会复用；**不要删了重新生成**——换公钥会让所有已装客户端验签失败，只能线下手动换包。
  - Android 正式 keystore：`<主仓库>/.secrets/android-release.keystore` 和 `android-keystore.env`（0600）。正式证书 SHA-256 为 `6a06b3087fb703cdad509736f1f6413a432d658d91cfb3ead46e84d89a522421`（前缀 `6a06b308...`）。
  - macOS 自签代码签名证书：`Artemis Code Signing`（在 login keychain，DR 绑证书不绑 cdhash，TCC 权限跨版本保留）。发布必须传 `CODESIGN_IDENTITY="Artemis Code Signing"`，**不要退回 ad-hoc `-`**（会破坏老用户授权）。
- **GitHub 大文件传输必须走本地代理**：`https_proxy=http://127.0.0.1:7897 HTTPS_PROXY=http://127.0.0.1:7897 NO_PROXY=localhost,127.0.0.1 no_proxy=localhost,127.0.0.1`（`git push`、`gh release upload`、线上 `curl` 下载均带）。本机直连 GitHub Release 大文件会卡死。
- **后台执行与退出码纪律**：长命令用 `run_in_background: true` 并落盘日志，显式记录退出码 `rc=$?; echo "exit=$rc" >> log; exit $rc`，绝不用 `... | tail`（管道退出码会变成 `tail` 的 0）。等后台完成通知，不写手写 `while/until` 轮询循环。
- **测试与运行边界**：绝不往连着的真机 Android（如 `25113PN0EC`）跑 `adb install` 或推文件；绝不动用户数据目录 `~/Library/Application Support/artemis`（覆盖安装桌面端只换 `Artemis.app`）。

## 2. 发版前检查清单（在动手构建前逐项确认）

1. **确认版本号与 tag**：正式版 `TAG=vX.Y.Z`，tag 形如 `v` + 语义版本号；带 `-` 的 tag（如 `v0.2.0-beta.1`）会被脚本自动标为 GitHub `prerelease` 且不抢 `releases/latest`。用户没指定版本时用 `AskUserQuestion` 给出推荐版本号并确认是否包含提交、推送和正式发布。确认有没有老客户端需要手动升级（见 §8 兼容性清单），需要的话发布说明或交付总结里写清楚。
2. **工具就位**：`command -v upx`（或设 `UPX_BIN` 指向 upx 二进制；**变量名绝不能叫 `UPX`**，UPX 程序会把环境变量 `UPX` 当参数串解析）、`java/keytool`、Android SDK/NDK 与 `apksigner`、`gh` 已登录、`security find-identity -v -p codesigning` 能看到 `Artemis Code Signing`。
3. **keystore 与 `.secrets` 位置**：确认 `<主仓库>/.secrets/` 下 keystore 和密码文件都在。若在临时 worktree 发版，**必须在跑任何 release 命令之前把主仓库 `.secrets` 软链进 worktree**（见 §3）。原因：`.secrets/` 被 gitignore，新 worktree 里没有它，`scripts/release.sh` 的 `ensure_android_keystore` 会**静默生成一把全新随机 keystore**，把 3 个 APK 签成错误证书，导致安卓原地升级被系统拒绝（`v0.1.4` 实踩过一次，靠发布后核对日志里的 `Signer #1 certificate SHA-256 digest` 才发现）。用完删软链用 `unlink "$WT/.secrets"` 或 `rm "$WT/.secrets"`（不要带尾随 `/` 去删目录内容）。
4. **产品减重配置没丢**（包体积直觉基线，偏离 2 倍以上要停下来查）：
   - macOS `artemis-<v>-darwin-arm64.tar.gz`：~20 MiB（若 ~42 MiB 说明 `-s -w` 或 GUI 去 SQLite/图标隔离丢了）。
   - Linux `artemisd-<v>-linux-amd64` ~7.9 MiB、`-arm64` ~6.5 MiB（UPX `--lzma`；未压缩是 ~25 MiB）。
   - 3 个 APK 各 ~11 MiB，每个只含一个 ABI（`lib/<abi>/libmygoapp.so`），无 universal 包；正式 `TargetKind` 只有 6 个 target：`darwin-arm64`、`linux-amd64`、`linux-arm64`、`android-arm64-v8a`、`android-armeabi-v7a`、`android-x86_64`。
5. **同步代码与文档一致**：若本次发版改了发版规则、target 命名、压缩或代理行为，先更新 `docs/release.md`（以及需要时的 ADR）再提交。

## 3. 干净工作区与并行会话隔离

先看现场：

```bash
git status --short
git diff --cached --name-only   # 检查 index 里有没有别人已暂存的文件
git log --oneline -3
```

- **主工作区干净且没有其他会话在改代码**：直接在当前 `main` 上走 §4。
- **共享工作区有别人的未提交改动（或 index 里有别人的 staged 文件）**：用隔离临时 worktree 发版，绝不污染或回滚别人的文件：

```bash
# 在主仓库根执行
https_proxy=http://127.0.0.1:7897 HTTPS_PROXY=http://127.0.0.1:7897 git fetch origin main
MAIN_REPO="$(pwd -P)"
WT="/tmp/artemis-rel-$TAG-$$"             # 尚不存在的新路径
git worktree add --detach "$WT" origin/main   # detached HEAD，不建新分支
ln -s "$MAIN_REPO/.secrets" "$WT/.secrets"    # 第一件事：链接真实 keystore，防自动生新钥匙
```

在 `$WT` 里工作：
- 若本次改动**已在 `origin/main`**：`$WT` 天然只有提交好的代码，无需复制任何文件。
- 若本次改动**还没提交但已通过审查**（只属于你、明确知道是哪几个文件）：只把那些文件复制进 `$WT`（绝不 `cp -R` 整个主工作树），确认 `$WT` 里 `git status --short` 只有这几个文件，再在 `$WT` 里跑门禁并提交。
- 提交/推送若产生新 commit（例如 `origin/main` 在期间被并行会话推进了）：
  1. 带代理 `git fetch origin main`，若 `origin/main` 已前进则 `git rebase origin/main`。
  2. `https_proxy=... HTTPS_PROXY=... git push origin HEAD:main`（detached HEAD 直接推到 `main` 引用，不动本地主工作区的 `main` 分支 ref）。
  3. 打 annotated tag 并推送（tag 名不存在时）：
     ```bash
     git tag -a "$TAG" -m "$TAG"
     https_proxy=... HTTPS_PROXY=... git push origin "refs/tags/$TAG"
     ```
  4. 确认 `git rev-parse "$TAG^{commit}" == "$(git rev-parse HEAD)"`，`git status --porcelain --untracked-files=no` 为空（`release.sh` 要求 tag commit == HEAD 且 tracked tree 干净）。
- 发版完成后清理 worktree：先 `unlink "$WT/.secrets"` 去掉软链，再 `git -C "$MAIN_REPO" worktree remove --force "$WT"`（确认 `.secrets` 软链已 unlink 或保留软链时 `worktree remove` 也不会追进软链删目标，但显式 unlink 最稳妥）。

## 4. 本地门禁 `make check`

- **跑门禁前查负载**：`top -l 1 -n 0 | grep "CPU usage"` 的 user+sys 忙时 <30% 才启动；超了先观测等负载下来（遵守仓库规则）。不要把 `make check` 和 `make release` 同时跑。
- 后台跑并落盘退出码：

```bash
make check > /tmp/make-check-$TAG.log 2>&1; rc=$?; echo "exit=$rc" >> /tmp/make-check-$TAG.log; exit $rc
```

- **失败先分辨“真失败”还是“多会话 CPU 饥饿/别人的文件报错”**：
  - 若 `make lint` 报的是本次完全没碰过的文件（典型是并行会话改了一半的代码），不要在共享工作区里修别人的文件——转 §3 隔离 worktree。
  - 若多个 `internal/ui` 等分片集体 `panic: test timed out after 3m0s`，且栈里是无关测试卡在 headless 渲染、`t.Parallel` 等 2 分钟、`wireServer` channel 等待（同时 `ps` 能看到别的会话在跑 `-race` 测试），那是 CPU 饥饿超时而非本次代码 bug。用保留全部测试与 `-race` 的低并发配方重跑（已绿分片吃缓存）：
    ```bash
    make check GOFLAGS=-p=2 TEST_FLAGS="-race -parallel=2" TEST_TIMEOUT=600s
    ```
  - 其他真实测试失败：先 `GODEBUG=goindex=0 go test -race -count=1 ./<pkg> -run TestXxx` 单测复现定位，修好再重跑全门禁。裸 `go test` 必须带 `GODEBUG=goindex=0`（go1.27 modindex 缓存失真）。
  - 门禁必须拿到日志里 `exit=0` 才能进入发版。

## 5. 提交与推送 main（若主工作区路径走这一步）

- 提交信息用仓库简洁英文 Conventional 风格，如 `feat(release): ...` / `fix(update): ...`。
- 只暂存本次自己的文件：`git add <file1> <file2> ...`。**若 index 里可能有别人的 staged 文件**，用路径限定提交（只提交列出的路径，不碰 index 里其他项）：
  `git commit -m "<msg>" -- <file1> <file2> ...`（新文件需先 `git add` 一次）。
- 推送（带代理）：`https_proxy=http://127.0.0.1:7897 HTTPS_PROXY=http://127.0.0.1:7897 git push origin main`。
- 打 annotated tag 并推送远端 tag：
  ```bash
  git tag -a "$TAG" -m "$TAG"
  https_proxy=http://127.0.0.1:7897 HTTPS_PROXY=http://127.0.0.1:7897 git push origin "refs/tags/$TAG"
  ```
  若 tag 已在本地或远端存在且指向别的 commit：不要强推覆盖，换版本号。`scripts/release.sh` 在本地缺 tag 时也会自动 `git tag -a "$TAG" -m "$TAG" HEAD`，提前手动打好是为了精确控制推送顺序与 tag 对象一致性。

## 6. 构建、签名与发布到 GitHub Releases

在干净 checkout / worktree 根目录（`HEAD == $TAG^{commit}` 且 tracked tree 干净、`.secrets` 就位）后台执行：

```bash
https_proxy=http://127.0.0.1:7897 HTTPS_PROXY=http://127.0.0.1:7897 NO_PROXY=localhost,127.0.0.1 no_proxy=localhost,127.0.0.1 \
  make release TAG="$TAG" CODESIGN_IDENTITY="Artemis Code Signing" \
  > /tmp/make-release-$TAG.log 2>&1; rc=$?; echo "exit=$rc" >> /tmp/make-release-$TAG.log; exit $rc
```

用 `run_in_background: true` 运行并等待完成通知（约 3–8 分钟：3 个独立 Gradle/ABI 构建、UPX、上传约 130 MB 资产）。也可分两步调试：先 `make release-files TAG="$TAG" CODESIGN_IDENTITY="Artemis Code Signing"`（只本地构建自检到 `dist/release/$TAG/`），检查无误后再 `bash scripts/release.sh --publish`（`TAG` 环境变量也要给：`TAG="$TAG" bash scripts/release.sh --publish`）。

脚本内部机制（排障时对照）：
- `mygo.json` 临时注入 keystore 构建后用备份 `cmp -s` 校验原样还原；每个 APK 过 Python zip 门禁断言只含目标 ABI；APK 签名用 `apksigner` 校验并打印 `Signer #1 certificate SHA-256 digest`。
- Linux 构建用 `-trimpath -ldflags "-s -w ..."` 后跑 `upx -q --lzma` + `upx -q -t`；macOS 打 `.tar.gz` 并用 `CODESIGN_IDENTITY` 签名；Ed25519 更新公钥经 ldflags 嵌入。
- 用 `releasetool manifest` 生成 canonical `artemis-release.json` 与 `.sig`，紧跟 `releasetool verify` 自检通过后才上传。
- 发布顺序是**草稿先行、二进制先传、`artemis-release.json.sig` 和 `.json` 最后传，再 `gh release edit --draft=false` 发布**（正式版额外 `--prerelease=false --latest=true`，预发布 `--prerelease=true --latest=false`）。这样已装客户端永远不会看到一个缺 manifest 或半成品的正式 Release。
- 已正式发布的 Release 拒绝被 `--publish` 覆盖重传；**草稿** Release 可安全重跑 `TAG="$TAG" bash scripts/release.sh --publish` 复用并用 `--clobber` 重传。
- 完成后人工扫一眼日志里的 `Signer #1 certificate SHA-256 digest` 必须是 `6a06b308...`，`verified release ... (6 artifacts)` 存在，且 `exit=0`。

## 7. 线上发布后匿名核验（每次必做）

发版脚本 `exit=0` 只是本地与上传成功，**还要用纯匿名请求（不带 gh token）验证线上真实字节**才能向用户报成功。直接跑本 skill 自带脚本（已对真实 `v0.1.4` 做过正测与篡改负测验证）：

```bash
# 在含该 commit 的仓库根（或任意目录用绝对路径调用）执行；默认对比 ./dist/release/<tag>，也可显式传本地目录
./.agents/skills/release-artemis/scripts/verify-published.sh "$TAG" [dist/release/$TAG]
```

脚本自动完成（全部通过才打印 `ALL VERIFICATIONS PASSED` 并 `exit=0`，否则非零退出且自动清理临时目录）：
1. 纯 `curl` 匿名从 tag-pinned `releases/download/<tag>/` 拉取全部 10 个资产（带代理与 `--retry 3 --retry-all-errors`）。
2. `shasum -a 256 -c SHA256SUMS.txt` 全过；`go run ./scripts/releasetool verify` 验过 Ed25519 manifest 签名和 6 个产物的哈希与 raw-digest 签名。
3. manifest `version`、`tag` 和精确的 6 个 `(target, kind)` 集合断言（无 `android-universal`）。
4. 3 个线上 APK 的 `apksigner` 证书 SHA-256 与正式证书 `6a06b308...` 完全一致（若未来主动轮换 keystore，可通过 `ANDROID_CERT_SHA256` 显式传入新指纹）。
5. `gh release view` 确认 `isDraft=false`、稳定版 `isPrerelease=false`、`targetCommitish` 等于远端 tag 解引用 commit（`git ls-remote` 取 `^{}` peel）；`releases/latest` 对稳定版必须与该 tag manifest 字节一致。
6. 本地 `dist/release/<tag>`（或显式传入目录）存在时，线上 10 个文件与本地 SHA-256 逐个比对相等，证明线上字节就是本地签名自检的字节。

把脚本输出的关键结论（APK 证书前缀、manifest 版本与 6 target、是否 10/10 字节一致）写进给用户的汇报。

## 8. 常见故障处置表

| 现象 | 根因与正确处置 |
| --- | --- |
| `Post "https://api.github.com/graphql": EOF` 或上传中断，`make: *** [release] Error ...` | 典型发生在**草稿已建、全部资产甚至 manifest 已传完、最后转正式那一步断连**（v0.1.3 实踩）。先查草稿：`gh release view "$TAG" --repo ijkzen/artemis --json isDraft,targetCommitish,assets` 和 `gh api repos/ijkzen/artemis/releases/tags/$TAG --jq '.assets[] | "\(.name) \(.state) \(.size)"'`。若 10 个资产未齐或 size 与本地不符：在干净目录直接重跑 `TAG="$TAG" bash scripts/release.sh --publish`（自动 `--clobber` 复用草稿续传再发布）。若 10 个资产全 `state=uploaded` 且字节数与本地 `dist/release/$TAG/` 全等，可单独补发布：稳定版 `gh release edit "$TAG" --repo ijkzen/artemis --draft=false --prerelease=false --latest=true`。**不要把断言和发布写在会被换行分开的脚本里**（上次大小断言 `gh api` 404 断了 `&&` 链，下一行独立 `gh release edit` 照样执行了）——每个判断必须单独 `set -e` 或显式检查通过才执行下一步。发布后**仍然**跑 §7 脚本用线上字节逐一比对兜底。 |
| 线上或本地 APK 证书不是 `6a06b308...`（例如 `ca984d28...`） | 典型发生于临时 worktree 没链 `.secrets` 导致脚本生成了新 keystore。**安卓原地升级会失败，绝不能留在 Release 上**：立刻 `gh release delete "$TAG" --repo ijkzen/artemis --yes`（不加 `--cleanup-tag`，保留 tag 指向原 commit）→ `unlink` 掉 worktree 里误生成的 `.secrets` 并软链真实主仓 `.secrets`（先确认主仓真实 keystore 还在、指纹是 `6a06b308`）→ 确认 `git status --porcelain --untracked-files=no` 干净 → 重跑 `make release TAG="$TAG" ...`。代码 commit 没变时保持原 tag commit 即可。 |
| 已正式发布的 Release 里发现代码本身错了 | 不要删改已发布 commit 或强推 tag；推一个新 patch 版本（如 `v0.1.5`）并在旧 Release 描述/用户汇报里说明替换关系。 |
| `upx: invalid string '...' in environment variable 'UPX'` | 把 upx 路径赋给了名为 `UPX` 的环境变量。改用 `UPX_BIN`（或删掉错误的 `UPX` 环境变量）。 |
| `release.sh: tag ... does not exist locally; create or fetch it first`（单跑 `--publish`） | 本地缺 tag：先 `git tag -a "$TAG" -m "$TAG" <tag commit>` 或 `git fetch origin tag "$TAG"`（带代理）。 |
| `release.sh: HEAD (...) is not the commit tagged ...` | `release.sh` 强制 `HEAD == tag commit`（发布时防错包）。在临时 worktree 里 `git checkout --detach "$TAG^{commit}"` 再 `--publish`（不要在有未提交改动的共享工作区 checkout）。 |
| `release.sh: mygo.json was not restored identically` | 上次构建中途被杀留下临时备份或半写的 `mygo.json`。不要打印 keystore 内容；按仓库正常 `mygo.json` 恢复文件并移除残留临时备份后重跑。 |

## 9. 老客户端升级兼容性提醒（发版说明与用户汇报里按需写）

- **`v0.1.0` 客户端**（所有平台）：把全局 `(target, kind)` 白名单编译死了，且 Android 找的是 `android-universal`；看到含 3 个分包 target 的清单会报 `artifact ... has disallowed kind "android-apk"`。**必须手动装一次 `>=v0.1.2`**（同签名原地覆盖不丢配置/配对）。
- **`<=v0.1.3` 桌面客户端（macOS 只开系统代理）**：旧更新器只读 `*_PROXY` 环境变量、不读 macOS 系统代理，GUI 下报 `fetch release signature: ... headers timed out after 30s`。**必须手动覆盖装一次 `>=v0.1.4`**（或带 `HTTPS_PROXY=http://127.0.0.1:7897` 启动一次），之后自更新就走系统代理了。
- **Android `v0.1.0` universal → 分包**：手动下载手机对应 ABI 的 APK 覆盖装一次即可（同一 release keystore、versionCode 更高）。
- **Android debug 签名包 → release 签名包**：证书不同，首次必须卸载重装再配对（卸载清配对信息）。

## 10. 用户额外要求时的可选后续动作（没要求不要做）

### 覆盖安装本机 macOS 桌面端（保留用户数据、TCC 权限与签名身份）

```bash
DIST=<本地 dist/release/$TAG 绝对路径>
(cd "$DIST" && shasum -a 256 -c SHA256SUMS.txt)   # 先验本地归档完整
UNPACK="$(mktemp -d /tmp/artemis-install-XXXXXX)"
tar -xzf "$DIST/artemis-${TAG#v}-darwin-arm64.tar.gz" -C "$UNPACK"
NEWAPP="$UNPACK/Artemis.app"
codesign --verify --deep --strict "$NEWAPP"
codesign -dvvv "$NEWAPP" 2>&1 | grep "Authority=Artemis Code Signing"
test "$(/usr/libexec/PlistBuddy -c 'Print :CFBundleShortVersionString' "$NEWAPP/Contents/Info.plist")" = "${TAG#v}"
xattr -dr com.apple.quarantine "$NEWAPP" 2>/dev/null || true
```

1. 优雅退出运行中的实例：`osascript -e 'tell application id "io.github.ijkzen.artemis" to quit'`；有界等待（最多 ~15 秒）确认 GUI 和它的子进程 `Artemis.app/Contents/Resources/artemisd` 都退出（未退干净时先查原因，别直接 `kill -9` 带 SQLite 的 Server）。
2. 在 `/Applications` 同卷暂存（同文件系统 `mv` 原子性好）：`STAGE=$(mktemp -d /Applications/.artemis-stage.XXXXXX)`，`cp -R "$NEWAPP" "$STAGE/Artemis.app"`，验 codesign；若 `/Applications/Artemis.app` 已存在，先 `mv` 到 `$STAGE/Previous-Artemis.app` 做回滚备份；`mv "$STAGE/Artemis.app" /Applications/Artemis.app`。
3. 对装好的 `/Applications/Artemis.app` 再跑 `codesign --verify --deep --strict` 和 plist 版本核对；全过后 `rm -rf "$STAGE"` 和 `rm -rf "$UNPACK"`。
4. `open /Applications/Artemis.app`，确认新 GUI 进程与其托管 `artemisd` 都在运行（`ps ax -o pid,args`）。需要向用户展示界面级证据时，用 `cua-driver` 读关于页版本文本（只读无障碍树，不靠肉眼截图判断）。

### 发版收尾记忆同步

- 更新用户记忆文件 `~/.zcode/cli/memories/projects/artemis-2ef3757a9ca32330/memory/artemis-auto-update-release-facts.md`：把 `[Current Memory]` 的 latest 版本、commit、线上核验事实改掉，并同步重写 frontmatter 的 `description`；保留 `[Current Memory]` 和 `[Memory History]` 两段结构，**绝不手改 `MEMORY.md`**（索引会自动生成）。
- 给用户的最终汇报写清：Release tag 与 URL、tag 解引用 commit（`git ls-remote` 实证）与 `main` 状态、门禁结果、`verify-published.sh` 线上核验结果（10 文件字节一致、验签、6 target、APK 证书指纹）、各包大小、本次踩到并已解决的问题（如实说，包括中途重传/删草稿重建）、遗留版本需手动升级或真机需自行覆盖的提醒。
