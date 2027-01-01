# ZCode Worktree 机制调研与 Artemis 落地方案（定稿）

日期：2027-01-01。性质：一手源码 + 安装版 `app.asar` / `zcode.cjs` 交叉核对 + 本机真实数据只读核验 + 官方在线文档核对。

> **最终实施规格指引（2027-01-01）**：用户已通过多轮 `AskUserQuestion` 拍板 Artemis 的产品范围，**实现与验收一律以 §14 最终定稿规格为准**。
> 用户最终边界：① 只做 ZCode 的**新建 worktree**（草稿勾选 worktree + 起点分支 + 创建进度与失败恢复 + 持久“已创建 worktree”标记），**既有 Fork 功能代码一并从根上删除**（删除 HTTP `POST /sessions/{id}/fork` 与 OpenAPI operation、daemon handler、`internal/state/fork.go` 与 `Store.ForkSession`、SDK/clientkit 的 `ForkSession`、`sessionFork` capability 与相关创建测试；仅参照仓库移除 revert 的先例保留历史 `session.forked` 事件的只读解码/回放/导入兼容，确保已有持久日志和导出包仍能读取，绝无任何新建 fork 的代码路径）；② **Artemis 不提供任何面向用户的 worktree 列表查看器、管理页面、管理弹窗或设置项管理分区**（不进设置项，别处也不加列表管理 UI）——worktree 的后续清理/管理由用户让 Agent 通过普通 `git` 命令行完成；③ 手机端同样开放 worktree 新建；④ 新 worktree 严格对齐 ZCode 初始 **`detached HEAD`（游离 HEAD，不预建分支）**；⑤ 任何原因导致 worktree 目录被删除后，关联会话历史保留并变为只读，绝不以 `internal_error` 裸崩；⑥ **不为旧 SDK 做兼容**：worktree 相关 SDK 按新模型直接重写（`CreateWorktree` 统一为 detached，不保留私有分支/MoveSession 迁移双轨接口）。
> 因此，前文 **§7–§10 属于早期映射草稿**，其中涉及的“设置 › Worktrees 管理页 / fork 分叉与改动携带 / 私有分支 `artemis/<slug>` / Inventory 列表页 / 占用空间测算 / 旧 SDK 兼容保留”均已被 §14 取代（§1–§6 是对 ZCode 参考设计与 Artemis 现状的事实记录，保留备查）。前文 §13 为三轮拍板记录。

> **后续 UI 拍板覆盖说明（2027-01-01，优先级高于 §14 草稿细节）**：① 草稿 `worktree` 开关放在 composer 仓库胶囊那一行右侧，勾选后起点分支胶囊跟在仓库胶囊旁边同一行；② **彻底移除仓库行下方的常驻说明文字**（原 `worktree.ref.note` 与 `.worktreeinclude` 清单提示段落全部删除，已同步改写威胁模型 WS-6 的 UI 展示要求、`DESIGN.md` CPY-04/CPY-07 与 `AGENTS.md`），错误文案只写一行短语。

路径前缀约定：

- `$ZC` = `/Users/ijkzen/Projects/FRONT-Project/ZCode`，checkout HEAD `82a618d4`（`chore: sync ZCode source v4.2.0`，2026-12-07）。
- `$LIVE` = `/Applications/ZCode.app/Contents/Resources`；安装版 `CFBundleShortVersionString = 4.2.4`、`CFBundleVersion = 4.2.4.14551`，`app.asar` 内 `build-meta.json` 记录 `buildCommitId = 2a504669`、`buildTime = 2026-12-29T13:10:25.546Z`。
- `$ART` = `/Users/ijkzen/Projects/GO-Project/artemis`，调研时本地 `main` HEAD `3e1d8ba`（工作区干净）。

---

## 0. 一页结论

1. **ZCode 原生 Worktree 已正式发布且本机跑过**，核心抽象是 **“worktree 只是会话的 cwd，不是一个新 workspace”**（`$ZC/docs/git/worktree.md:18-31`）：
   - 归属 workspace 仍是项目主目录（`workspace_key`），会话真实执行目录是 `cwd`（`root_path`），`root_path` 初始等于 worktree 根或其中的 monorepo 子目录，**创建后固定，不做主目录 ↔ worktree 迁移**。
   - 新 worktree 默认 **`detached HEAD`、不创建分支**（`git worktree add --detach <path> <sha>`，`gitWorktreeRepo.ts:594-599`），放在受管根 `~/.zcode/worktrees/<4位hex bucket>/<仓库名>`；要提交时用户在会话内用现有的分支切换器新建分支（作用在 cwd 上，不动主 checkout）。
   - 产品只做三件事（`docs/git/worktree.md:10-15`）：① 新建任务草稿勾选 worktree + 选起点分支；② 从 assistant 消息选择“在新 worktree 中分叉”（带入父 cwd 当前未提交改动，或在当前目录/当前 worktree 分叉）；③ 桌面设置 › `Worktrees` 按设备查看、打开任务、删除/移除缺失记录。
   - **创建与管理只在桌面**：手机远控和 Web 远控不提供创建入口和设置分区（服务端 `/ws` 对非桌面客户端直接把两个 worktree RPC 频道换成抛 `worktree.desktop-only` 的拒绝桩，`$ZC/packages/zcode-server-cli/src/server-core/http.ts:191-210`），但可以正常查看、继续对话已有 worktree 任务并看到“已创建 worktree”历史项。
2. **版本一致性**：安装版 4.2.4 的 Host bundle、renderer bundle、CLI `zcode.cjs` 中 worktree 的函数名、常量、错误码、分支顺序、73 个 `git.managedWorktree.*` 文案键、testid 与 v4.2.0 checkout 完全一致，**无新增用户开关或行为差异**（详见 §11）。官方文档 `https://zcode.z.ai/cn/docs/agents` 的“会话分叉”一节也已公开写明“在当前目录分叉 / 在新 worktree 中分叉（带上未提交的改动）”。
3. **Artemis 已经有大半底层，但产品层完全没接，且现有底层与 ZCode 模型有几处关键错位**：
   - 已有：`worktrees` 表（`0014_worktrees.sql`）、`internal/worktree` 管理器（创建/删除/hardened git/`.worktreeinclude`/启动 Reconcile）、HTTP `GET/POST/DELETE /api/v1/worktrees` 与 `POST /sessions/{id}/move`（含运行中 durable move control）、`sdk/worktree.go` 完整 SDK、`clientkit` 的 `ListWorktrees`/`MoveSession`、`clientcore/bridge.go` 的两个未使用请求构造函数、`CapabilityWorktrees = "worktrees"`、设置页项目计数里的 `Worktrees N` 数字。
   - 完全没有：客户端 `CreateWorktree`/`DeleteWorktree` 方法、worktree 事件与 stamp/客户端投影、按 worktree 创建会话（当前 `CreateSessionRequest` 只有 `workspaceID/title`）、worktree 勾选与起点分支选择、创建进度与失败恢复视图、fork UI（连普通 fork 按钮都没有，API 也只支持整会话复制到末尾）、设置 › Worktrees 管理页、删除后目录失效只读、按任务 cwd 的文件树/Git/终端隔离。
4. **Artemis 落地不应照抄 ZCode 的进程模型，应取其产品模型、用 Artemis 原生机制实现**：
   - ZCode 的 Host 跟随窗口生死，所以把创建记录放在窗口 Host 内存、关窗丢首条消息并在退出时弹确认、跨进程用 `commands/query` 猜测 CLI 是否已建会话。Artemis 的 `artemisd` 是**常驻服务器、拥有 state DB 与 runtime**，完全可以在服务端一条编排里完成“建 worktree → 以 `Directory=worktree` 直接建 session（`session.created` 原生带 `Directory`）→ 提交首条 prompt”，关客户端不丢首条消息，也不需要跨进程命令查询猜测。
   - Artemis 已有 WorkspaceID 维度的共享权限与持久记忆（`GLOSSARY.md:87`、ADR-0042 明确写了 worktree 共享 project memory），天然等价于 ZCode 的“权限/记忆映射回源仓库”。
   - **安全红线不照搬 ZCode**：ZCode `git worktree add` 按 git 默认执行仓库 hooks（`docs/git/worktree.md` 见 §5.2 引用的 §6.5）；Artemis 威胁模型 WS-6/WS-7 强制内部 git hardened、绝不执行仓库 hooks/filters/fsmonitor，且 WS-6 明确要求 `.worktreeinclude` 条目在 UI 展示（现状未展示，是历史欠账，这次补齐）。
   - **现有底层有两个必须先堵的安全/一致性洞**：① `pathjail.New` 无条件把 `Workspace.Root` 加为免询问信任根（`internal/pathjail/pathjail.go:107-108`），外部 worktree 会话可以直接无审批写主 checkout；② 删除 Workspace 时 `worktrees.workspace_id ON DELETE CASCADE` 把 DB 行删掉但磁盘目录保留，之后这些 worktree 既不在列表里也无法通过 API 删除，永久泄漏（`internal/state/worktree.go:9`、`internal/state/workspace.go:397`）。

---

## 1. 证据来源与基准

| 材料 | 位置与版本 | 用途与可信度 |
| --- | --- | --- |
| ZCode 官方设计文档 | `$ZC/docs/git/worktree.md`（1049 行，更新至 2026-11-13，状态为已在 `feat/managed-worktree` 实现） | 产品意图、状态机、时序、验收场景 WT-01～WT-52；**部分接口细节落后于源码**，本报告已逐项用代码修正 |
| ZCode checkout 源码 | `$ZC`，HEAD `82a618d4`（v4.2.0，2026-12-07） | 主事实来源：`packages/services/src/managed-worktree-tasks/`、`packages/services/src/git/managed-worktree/`、`packages/shared/src/managed-worktree/`、`packages/ui/src/managed-worktrees/`、CLI core/bootstrap |
| 安装版 4.2.4 bundle | `$LIVE/app.asar`（含 `/out/host/index.js`、`/out/renderer/assets/*.js`）、`$LIVE/glm/zcode.cjs` | 验证生产环境真实行为；4.2.4 Host/renderer 与 checkout 一致 |
| 本机真实数据（只读） | `~/.zcode/worktrees/`、`~/.zcode/v2/tasks-index.sqlite`（`mode=ro` 只读打开） | 验证布局、bucket 目录、`worktree_root` 落库与目录被外部清理后的表现 |
| 官方在线文档 | `https://zcode.z.ai/cn/docs/agents`（会话分叉）、`.../task-management`、`.../ADE-tools` | 验证公开产品文案与入口定位 |

---

## 2. ZCode 的核心领域模型

### 2.1 “worktree 只是会话的 cwd”

`$ZC/docs/git/worktree.md:20-31` 给的结构在源码中完全成立：

```text
项目 workspace（workspace_key = 项目主目录或远程 identity）
 └─ 同一个项目 Agent/CLI 运行实体
     ├─ 会话 A  cwd = /repo（项目主目录）
     ├─ 会话 B  cwd = ~/.zcode/worktrees/3f2a/repo          ← 新建任务勾选了 worktree
     └─ 会话 C  cwd = ~/.zcode/worktrees/<bucket>/repo/...  ← 从另一个任务 fork 到新 worktree
侧栏、标签页、草稿、tasks-index、项目归属：都仍在原项目下
```

四个容易混淆的字段严格分离（出处 `$ZC/docs/git/worktree.md:63-84` 与 `$ZC/packages/services/src/project-storage/project-repository.ts:92-149`）：

| 概念 | 例子 | 存储/来源 | 用途 |
| --- | --- | --- | --- |
| 归属 workspace | `/repo`（key） | `tasks.workspace_key` / `workspace_path` | 选设备/进程、草稿、标签页、项目归属、CLI workspace key |
| 会话 cwd | `~/.zcode/worktrees/3f2a/repo` | `tasks.root_path`（创建后不变） | Agent 工作目录、shell 默认 cwd、文件树、Git、diff、终端、编辑器、文件监听 |
| worktree 根 | `~/.zcode/worktrees/3f2a` | `tasks.worktree_root TEXT NULL`（普通列，**不是外键**） | 任务行 worktree 图标判定、反查占用它的全部任务、删除门控、判断是否只读 |
| 附加目录 | 项目其它 root 映射后的路径 | `tasks.execution_directories` | Agent 额外可访问目录；**绝不把源仓库主 checkout 放进 worktree 会话的附加目录**（`service.ts:191-213`） |

关键推论：

- `worktree_root` 用普通字符串列而不用指向 worktree 表的外键，因此**worktree 目录被删掉后，`tasks.worktree_root` 仍然保留**，UI 与删除逻辑照样知道“这个任务原本运行在某个受管 worktree 中”（反查直接 `WHERE worktree_root = ?` 精确匹配，`project-repository.ts:778-785`；cwd 可以等于它也可以是其子目录，二者都写入 `worktree_root` 根路径）。
- worktree 任务**禁止移动到其他项目**（`project.worktree-task-immovable`，`project-repository.ts:501-503`），也不做任务在主目录与 worktree 之间的迁移（`docs/git/worktree.md:37` 列为“不做”）。不做迁移就没有旧目录 snapshot tree ID 跨对象库失效的问题。
- 新 worktree 检出的是**整个 Git 仓库根**；如果 `workspace` 主目录是仓库的子目录（monorepo），会话 cwd 自动映射为 `<worktree根>/<主目录相对git toplevel的相对路径>`，创建前用 `git cat-file -t <commit>:<relpath>` 校验该子目录在起点 commit 中存在，否则报 `start-ref-missing-subdir`（`gitWorktreeRepo.ts:567-574,650`）。

### 2.2 目录布局与“受管”判定

```text
<数据根目录>/.zcode/worktrees/          # 数据根目录：ZCODE_DATA_BASE_DIR 优先，否则 homedir
  .metadata_never_index                # 仅 macOS 写入，阻止 Spotlight 索引（layout.ts:14,473-476）
  <bucket>/                            # 4 位小写 hex：randomBytes(2).toString("hex")，非递归 mkdir 原子占位
    <源仓库 toplevel basename>/         # 真正的 git linked worktree（.git 是文件）
```

源码常量（`gitWorktreeRepo.ts:59-83`）：

- `MAX_BUCKET_ATTEMPTS = 64`（`allocateBucket` 非递归 `mkdir` 冲突重试 64 次，耗尽报 `bucket-exhausted`，`480-492`）。
- 初始检出：`git worktree add --detach <worktreeRoot> <commitSHA>`（`594-599`），超时 **10 分钟**；`git worktree remove` 超时 **5 分钟**；普通 git 命令默认 15s、清单/diff 读取放宽到 **2 分钟 / 32 MiB 输出**。
- 受管判定（`docs/git/worktree.md:540` + `gitWorktreeRepo.ts:358-377`）：路径符合 `<受管根>/<4位hex>/<name>` 两级布局、不是 symlink、出现在源仓库 `git worktree list --porcelain` 中，或 `.git` 文件的 `gitdir:` 指针与 common dir 反向校验通过。
- 删除后会顺手 `rmdir(bucket)` 删空 bucket（`737-738`）；**不调用 `git worktree lock`**（代码中无 lock 逻辑），磁盘扫描与 Git 登记才是事实源。`git worktree prune` 只由“移除记录”手动触发（`inventory.ts:225-228`）。

### 2.3 数据落点：什么持久化、什么只在内存

| 数据 | 位置 | 写者与生命周期 |
| --- | --- | --- |
| `tasks.worktree_root` 列与部分索引 `idx_tasks_host_worktree(host_id, worktree_root)` | Host `tasks-index.sqlite`（migration 在 `project-storage/schema.ts:103-109`） | Host 预留任务行时写入，之后不改；同目录 fork 在同一事务继承父行 `root_path/worktree_root/execution_directories`（`project-repository.ts:593-630,687-732`） |
| 会话执行目录 `session.directory` | CLI `db.sqlite` | 创建会话时写入；`session.workspace_id` 语义不变（本地为 NULL、远程为 identity），不新增列 |
| 创建记录 `ManagedWorktreeCreation` | **所在设备 Host 内存 Map** | 字段 `id, kind("new-task"|"fork"), projectId, workspacePath, workspaceIdentity?, phase("creating"|"starting-session"|"failed"), ref, worktreePath, output, error, promptText, parentSessionId, createdAt`（`shared/src/git.ts:308-329`）；输出只留末尾 **32 KiB**（`MANAGED_WORKTREE_OUTPUT_LIMIT = 32*1024`）。会话启动成功、放弃或“不使用 worktree”后删除；**重启不恢复** |
| 删除记录 `removing \| failed` | **所在设备 Host 内存 Map** | 删除开始时写 `removing`，成功随条目消失，失败写 `failed + error`（`inventory.ts:52-72,95-125`） |
| 删除租约 `worktreeRemovalGate` | **内存 Map**（`removal-gate.ts:41-100`） | 按 worktree 根加租约；持租期间拦截目标位于该目录的新会话操作、冷恢复/订阅和新建终端 |
| “已创建 worktree”历史项 | **CLI 会话历史 timeline part** | `timelineType: "worktree_creation"`，`worktreeCreation: {path, sha, ref, output}`（output 截尾 32 KiB），存于第一轮消息 part（`core/src/runtime/methods/timeline-persistence.ts:100-121`）；协议投影为 V4 `timelineMarker { type: "worktreeCreated" }`；**不进入模型上下文**（`docs/git/worktree.md:631-641`） |
| 草稿勾选与所选分支 | renderer session store（仅内存） | `draftWorktree?: { ref: string \| null }`（`null` 表示跟随当前 HEAD）；`startDraft` 每次重置为 `null`（默认关，不记忆上次勾选）（`zcodeSessionStoreWorkspaceSlice.ts:475-541,619-621`） |
| 磁盘上有哪些 worktree | 不建缓存表 | **受管根目录扫描 + 各源仓库 `git worktree list --porcelain -z` 实时合并**；HEAD/branch 来自 `git worktree list`，`dirty` 来自 `git status --porcelain -z --untracked-files=normal` |

---

## 3. 三大产品入口与完整交互规格

### 3.1 入口一：新建任务草稿（composer 头部）

源码：`$ZC/packages/ui/src/managed-worktrees/WorktreeComposerControls.tsx`、`packages/ui/src/app-shell/WorkspaceShellLayout.tsx:1647-1791`、`packages/ui/src/v4/SessionPane.tsx:4192-4237`。

**可用条件**（同时满足才显示，`WorkspaceShellLayout.tsx:1647-1655` + `useWorktreeSupport.ts:16-53`）：

1. 桌面窗口（非手机远控、非 Web 远控 shell；非 Office 模式）；
2. 草稿已归属某个项目（loose/无项目对话不显示）；
3. 项目主目录是 Git 仓库（非 Git 项目直接隐藏，不是置灰）；
4. 当前 Agent/CLI 声明 `worktreeCwd` 能力（不支持时复选框显示但禁用；远端项目还要求远端握手声明 `capabilities.managedWorktrees`）。

**头部排布与实测样式**：

```text
[📁 项目 ▾]  [⎇ staging ▾]                                  [☐ worktree]
[📁 项目 ▾]  [⎇ staging ▾]                                  [☑ worktree]
```

- 勾选 worktree 后，普通 `GitBranchSwitcher` 换成 `WorktreeBranchPicker`（位置/高度不变），右侧固定 `WorktreeToggle`。
- `WorktreeToggle`（`WorktreeComposerControls.tsx:40-55`）：`<label>` 胶囊 `flex h-7 shrink-0 items-center gap-2 rounded-full px-3 text-ui-base/relaxed text-foreground-subtle hover:bg-hover`，左侧 Checkbox + 文字 `worktree`，外层定位 `ml-auto` 贴右端；tooltip 为“在新的 worktree 中运行：创建独立副本，与本地并行工作”。testid `composer-worktree-toggle`。
- `WorktreeBranchPicker`（`:63-168`）：
  - 触发器：`variant=ghost, size=default, rounded-full pl-3 pr-2`，`GitBranch` 图标 `size-4`，文字 `max-w-25`（100px）截断显示所选分支名（未选时显示当前分支名），ChevronDown `size-3.5`。
  - 下拉（向上弹 `side="top" align="start"`，`max-h-80 w-72` 可滚动）：
    1. 标题 `新 worktree 从哪个分支创建`；
    2. `当前 HEAD（<分支名或 detached · 短sha7位>）`，对应 `selectedRef = null`；
    3. 分组 `本地分支`（`refs/heads/*`，剥前缀）、分组 `远端分支`（`refs/remotes/*`，剥前缀且**剔除 `<remote>/HEAD`**）——候选来自 `git for-each-ref --format=%(refname) refs/heads refs/remotes`（`gitWorktreeRepo.ts:752-787`），两组各最多渲染 **前 30 条**（`MAX_LISTED_REFS = 30`）；
    4. 分隔线 + 底部固定说明：`新 worktree 将从所选分支创建，不切换本地分支。未提交的改动不会带入。`
- 行为规则：
  - **不执行 `git fetch`**：远端分支只是本地已有的 remote-tracking ref。
  - **不切换主目录分支**：勾选 worktree 后点分支只写草稿 `draftWorktree.ref`；取消勾选回到普通分支切换器。
  - 勾选 worktree 的草稿**不预热会话**（`SessionPane.tsx:3526`）：发送后才建 worktree、再建 session，因此发送前看到的 slash 命令/skills 是项目主目录的配置。
  - 首条消息是 slash 命令时**拦截发送并 toast**：`worktree 任务的第一条消息不支持命令`（`SessionPane.tsx:4205-4208`，结构化错误码 `slash-unsupported`）。注意：Artemis 的 slash 展开机制与 ZCode 不同，见 §12 的技术决策。

### 3.2 发送后的创建编排、进度视图与失败恢复

时序（`docs/git/worktree.md:727-742` 与 `service.ts:408-573`）：

```text
用户点发送（草稿 draftWorktree 非空）
 1. startNewTask 同步按 envelope.commandId 幂等登记创建记录（同 commandId 并发复用同一结果）
 2. 立即显示：用户消息气泡 + “正在创建 worktree”进度卡片；侧栏项目下出现“正在创建 worktree…”临时行
 3. git 阶段（phase = creating）：
    解析起点 ref -> commit SHA（rev-parse --verify --quiet --end-of-options <ref>^{commit}）
    -> 校验 monorepo relativeCwd 在 commit 中存在
    -> allocateBucket -> git worktree add --detach（stdout/stderr 实时流入 output）
    -> 拷贝 .worktreeinclude 匹配的被忽略文件（成功输出 Copied N file(s) from .worktreeinclude）
 4. 会话阶段（phase = starting-session）：
    预留 tasks-index 行（workspace_key=项目、root_path=cwd、worktree_root=wt根、显式映射附加目录）
    -> 在 cwd 创建 CLI 会话并写入 timeline part "worktree_creation" -> 发送首条消息
 5. 成功：删除内存创建记录；UI 用 worktreeHandoff 把真实会话盖在创建视图下方，
    直到会话首个快照到达且时间线出现第一轮才撤下创建视图（不按超时切换，防闪空白）
```

- **创建视图**（`ManagedWorktreeCreationView.tsx:22-140`）：标题随状态变化（`正在创建 worktree` / `正在启动任务` / `worktree 创建失败`；fork 时显示 `在新 worktree 中分叉`），可展开/收起 git 输出（`查看输出` / `收起输出`），等宽字体展示。
- **失败卡片**（`phase = failed`）按结构化错误码本地化显示原因 + git `detail` + 可展开原始输出。三个动作按钮（`WorkspaceShellLayout.tsx` / `ManagedWorktreeCreationView.tsx:95-132`）：
  - `重试`：见下方重试语义；
  - `不使用 worktree`（**仅 `kind == "new-task"` 显示**）：删除本次残留 worktree，在项目主目录建会话并发送同一条首条消息（切到主目录模式后，后续重试也都在主目录）；
  - `放弃`：删除本次残留 worktree 和记录，把草稿正文 `promptText`（附件/设置在草稿态）还原到项目 composer 草稿。
- **`重试` 的两种起点**（`service.ts:364-377` 与 `docs/git/worktree.md:916`）：
  - 失败发生在 **worktree 已建好、会话/首发启动失败**（`session-failed`）：保留现有 worktree，**只重做会话创建与首条消息**，不重建目录。
  - 失败发生在 **worktree 阶段**（`git-failed` / `copy-failed` / `carry-failed` / `invalid-start-ref` 等）：清理残留后重新创建 worktree。
- **为什么 ZCode 重试这么复杂、Artemis 为什么能简化**：
  - ZCode 的 Host 与 CLI 是两个进程，`createSession` RPC 超时后 Host 不知道 CLI 到底建没建会话，所以要先用 `commands/query` 查 `commandId` 的 CLI 命令回执、预留行撤销（`reserveCreatedTask`/`releaseReservedTask`）、`session/releaseUnderDirectory` 卸载残留驻留会话、换新 `sessionId` 与新 `commandId` 再发（`service.ts:243-335`）。任何一步“无法确认”都拒绝删除并报 `command-unconfirmed`（`暂时无法确认任务是否已启动，未做任何删除，请稍后再试`）。
  - **Artemis 的 `artemisd` 本身就是会话 DB 与 runtime 的所有者**，创建编排直接在进程内执行：会话行是否存在、prompt 是否已入 inbox 都是本地 state store 的确定事实，不存在跨进程 `commands/query` 猜测。Artemis 只需要用幂等键防客户端重复点击。
- **零提交仓库（unborn HEAD）**：当 `startRef` 省略（HEAD）、`workspace` 就在仓库根（非子目录）、仓库还没有任何 commit/ref 时，返回 `unborn-head` 与未出生分支名；失败卡片额外显示主按钮 **`创建空提交并继续`**。点击后执行（`gitWorktreeRepo.ts:516-565`）：
  - `git mktree` 造空 tree；
  - `git -c user.useConfigOnly=true var GIT_AUTHOR_IDENT / GIT_COMMITTER_IDENT` 分别探测作者/提交者身份，缺哪个角色才在那个子进程环境里补 `ZCode <zcode@users.invalid>`（不写任何 git config）；
  - `commit-tree <tree> -m "Initial commit"` → `update-ref -m "Initial commit" <branch> <sha> ""`（CAS 空期望值，绝不覆盖并发真实首次提交；**暂存内容不会被提交**）。
- **创建中关窗/退出**：ZCode 只在本地 Host 有非 failed 的创建记录或 `removing` 删除记录时上报 `worktree-creating` / `worktree-removing` 退出阻止事项（`main/index.ts:1859-1904`）。Artemis 编排在常驻 `artemisd` 内，桌面关窗不会中断创建，因此**不需要**为本地关窗做退出阻止（Server 自身重启中断留下的半成品见 §5 恢复策略）。

### 3.3 `.worktreeinclude`：只拷被忽略的文件

源码：`gitWorktreeRepo.ts:149-219`。与 Artemis 现有实现有显著差异（见 §9 对照表）。

- **来源**：永远是源仓库主 checkout 根目录的 `.worktreeinclude`（fork 时即使父任务在另一个 worktree，也从主 checkout 读，不拷父 worktree 里改过的 `.env`）。
- **语法与筛选**：按 **gitignore 语法**匹配，并且只拷同时满足“未跟踪 + 被仓库标准忽略规则忽略”的文件：
  1. `git ls-files --others --ignored --exclude-from=.worktreeinclude -z` 取候选（超 32 MiB 截断视为失败）；
  2. 每批 **100** 个路径跑 `git check-ignore -z -- <batch>` 二次确认确实被 ignore（避免先用 `--exclude-standard` 过滤掉 `.worktreeinclude` 候选，也不枚举全仓 `node_modules` 再求交集；注释 `gitWorktreeRepo.ts:149-152` 明确写了这个优化）。
- **拷贝规则**：
  - 只拷普通文件；**符号链接本身跳过**（`lstat` 非 file 直接返回，不跟随）；目标路径任一父目录是 symlink → 判定失败防逃逸（`assertNoSymlinkParent`）；
  - 目标已存在不覆盖（`COPYFILE_EXCL`）；优先写时复制（`COPYFILE_FICLONE`，APFS/btrfs/xfs 省空间），不支持由 Node 自动退回普通拷贝；
  - 并发上限 **16**；任一文件失败（权限/磁盘满/经过 symlink 父目录）整个 worktree 创建失败（`copy-failed`）并**回滚删掉刚建的 worktree 与 bucket**，让用户修复后重试。
- **明确不做**：无 setup/cleanup 脚本、不特殊处理 `node_modules`（除非用户自己在 `.worktreeinclude` 里列出，大目录会逐文件拷贝较慢）、**不初始化 git submodule**（`docs/git/worktree.md:98,366-371`）。

### 3.4 入口二：assistant 消息分叉到 worktree

源码：`$ZC/packages/ui/src/managed-worktrees/ForkDestinationMenu.tsx:20-99`、`ConversationRowView.tsx:1478-1481,1531-1537,1794-1798`、`SessionPane.tsx:4562-4605`、`service.ts:575-615`、`gitWorktreeRepo.ts:221-271`。

- **入口位置**：已完成的 assistant 消息动作栏“分叉”。官方在线文档明确：被中断或失败的回复、用户消息、工具结果没有分叉入口；上下文压缩中不能分叉；排队输入不带入子任务。
- **菜单形态**（满足可用条件时弹两项；不满足时保持一键普通 fork）：

| 父任务当前 cwd | 第一项 | 第二项 |
| --- | --- | --- |
| 项目主目录 | 在当前目录分叉 | 在新 worktree 中分叉（副标题：带上未提交的改动） |
| 某个 worktree 内 | 在当前 worktree 中分叉（**子任务与父任务共用同一个 worktree cwd**） | 在新 worktree 中分叉（带上未提交的改动） |

- **按消息边界复制历史**：fork 以所选 assistant 消息为分界（协议 `forkAssistant` 带行目标），子任务只复制该边界之前的对话；模型与推理强度、目标进度复制过去，待发送队列/后台任务不带入。子任务和父任务同属一个项目 workspace，只是 cwd 不同，打开子任务不需要切换项目/窗口。
- **“在新 worktree 中分叉”带入改动的精确算法**（`readCarriedChanges` / `applyCarriedChanges`，`gitWorktreeRepo.ts:225-271`）：
  1. `sourcePath` = 父会话 cwd（父在 worktree 时也可以再从父 worktree 分叉）。解析父 cwd 当前 `HEAD` 为 `commit`；若用户同时传了 `startRef` 与 `carryChanges` 直接报 `invalid-start-ref`（起点永远是父 cwd 当前 HEAD 快照）。
  2. 在**父 cwd 只读**执行（不修改父目录的 index 或文件）：
     - `git diff --cached --binary <commit>` → `staged` 补丁
     - `git diff --binary` → `unstaged` 补丁
     - `git diff --cached --name-only -z <commit>` 与 `git diff --name-only -z` 的文件名并集 + `git ls-files --others --exclude-standard -z` 的非忽略未跟踪文件 → 统计 `count`（去重后的变更文件数）
  3. 在 `<worktree根>` 以该 `commit` 执行 `git worktree add --detach`（**fork 的 worktree 也在父 cwd 所在仓库的 common dir 下检出，仓库根仍是 worktree 根，任务 cwd 同样映射 `relativeCwd`**——`source.checkoutRoot` 用于执行 git、`worktreeRoot` 为 `<bucket>/<source.sourceRoot basename>`）。
  4. 在 bucket 内（**worktree 目录之外**，避免补丁文件污染 git status）写临时文件 `.zcode-carry-staged.patch` / `.zcode-carry-unstaged.patch`：
     - staged 非空：`git apply --index --binary <staged.patch>`（保留暂存区划分）
     - unstaged 非空：`git apply --binary <unstaged.patch>`
     - 未跟踪文件：逐个 `copyOne`（普通文件、CoW/EXCL、跳过 symlink、检查父目录非 symlink）复制到 worktree 内对应相对路径
     - `defer/finally` 删除临时 patch 文件
  5. 再执行 §3.3 的 `.worktreeinclude` 拷贝（仍从主 checkout 拷被忽略文件）。
  6. 日志输出 `Carried N changed file(s) from <父cwd>`；任何补丁或拷贝失败 → `carry-failed`，回滚整个 worktree（`git worktree remove --force` + 删 bucket + `git worktree prune`），失败卡片提供 `重试` 与 `放弃`（fork 不显示“不使用 worktree”）。
- **快照时点**：带入的是点击创建那一刻父 cwd 的磁盘状态，即使从较早的 assistant 消息分叉，文件也不回滚到历史 checkpoint；父任务之后新产生的改动不带入。

### 3.5 入口三：桌面设置 › `Worktrees` 与项目菜单

源码：`settings/settingsPageConfig.ts:204-211`、`SettingsPage.tsx:2222-2229`、`project-sidebar/ProjectSidebarNode.tsx:118-142`、`WorktreesSettingsSection.tsx`、`WorktreeInventoryRow.tsx`、`inventory.ts`、`gitWorktreeRepo.ts:332-468`。

- **入口**：
  - 设置左侧导航新增独立分区 `Worktrees`（id `worktrees`，icon `FolderGit2`），仅桌面显示。
  - 项目右键/更多菜单项 `Worktrees`（仅桌面且能定位设备）：打开设置页 `worktrees` 分区，并预选该项目所在的设备与项目过滤条件（`setPendingSettingsSectionIntent("worktrees", {worktreesTarget})`）。
- **页头**：`[本机 ▾]`（本机或在线远端设备选择）+ `[全部项目 ▾]`（项目过滤只筛显示，不改变设备读取范围）+ `[↻ 刷新]`。下方合计文案：`{count} 个 · 约 {size}`（单数为 `1 个` 规则在英文为 `worktree`/`worktrees`；ZCode 中文 `"{count} 个 · 约 {size}"`，未算完时只显示 `"{count} 个"`）。
- **列表数据源与分组**：`listWorktrees()` 一次返回所选设备上全部受管条目，按使用任务所属项目分组；无任务时归入源仓库所在项目；再找不到源仓库归最后的 `未关联项目`。空状态文案 `还没有 worktree`；项目过滤后为空显示 `这个项目没有 worktree`；读取失败显示 `无法读取 worktree 列表` + `重试`。
- **每条目的信息（DTO `ManagedWorktreeInventoryEntry`，`shared/src/git.ts:190-200` 与 `WorktreeInventoryRow.tsx`）**：

| 显示项 | 来源 / 规则 |
| --- | --- |
| 主标题 | 关联任务中创建最早的任务标题；无任务时显示 `<仓库名> · <bucket>` 并加状态标签 `无任务` |
| 状态标签 | `有改动`（dirty）、`目录缺失`（`state=missing`，git 登记存在但目录不在）、`源仓库不存在`（`source-missing`，`.git` 指针的 admin 目录没了）、`删除未完成`（`removal-leftover`，`.git` 文件都没了，git 已删掉登记但目录残留）、`无任务`、`创建中`、`删除中`、`删除失败` |
| 第二行 | `⎇ <branchName>` 或 `游离 @ <短SHA>` + ` · <HEAD commit subject>`（`git log -1 --format=%s`） |
| 时间 | `创建于 <相对时间>`（取 `<worktree根>/.git` 文件 mtime）+ 有占用测算后 `· 最近修改 <相对时间>` |
| 占用空间 | **逐个串行请求测算**（前端每次只请求一行，结果逐行到达，未算到的行显示 `计算中…`；未全算完时页头只显示个数，全部算完才显示 `约 <总size>`）。服务端每次遍历 `lstat` 累加大小与最大 mtime、不跟随 symlink、**不缓存**，附说明 `按文件大小估算；硬链接与写时复制的文件可能重复计算` |
| 路径 | 不作为主文字展示，只在 tooltip 和 `复制路径` 里出现 |
| 按钮/菜单 | `打开任务`（无任务时隐藏；1 个任务直接打开，多个任务弹子菜单，含 `未命名任务`/`已归档` 标注）、`更多操作` 菜单（`在编辑器中打开`、`在文件管理器中显示`、`复制路径`）、`删除`（或目录缺失时的 `移除记录`） |

- **扫描与异常状态判定**（`gitWorktreeRepo.ts:332-468`）：
  - 扫描 `<受管根>/<4位hex>/<name>` 两级目录（非 4 位 hex 目录忽略；symlink 不跟随）：
    - `.git` 不存在 → `removal-leftover`（删除未完成）；
    - `.git` 不是普通文件 → 不列出（不冒险整删）；
    - `.git` 的 `gitdir:` 指向的 admin 目录已不存在 → `source-missing`（源仓库不存在/已删）；
    - 校验 checkout 与 git 登记一致 → `ok`，并用 `.git` mtime 作 `createdAt`。
  - 再对各源仓库跑 `git worktree list --porcelain -z`：若登记里有 `prunable` 条目、路径符合受管布局但目录已不存在 → 补一行 `state = missing`（目录缺失，可“移除记录”执行 `git worktree prune`）。
  - 非受管布局目录、指针校验失败、权限不可读的不当普通条目乱删。
  - **列表刷新事件驱动不轮询**：创建开始/结束、删除开始/结束、prune 后发出变更事件，UI 收到事件重读列表，已算出的占用空间按 path 保留；页面卸载后停止发起后续体积测算。

---

## 4. ZCode 的删除规则、租约与删除后行为

### 4.1 删除资格矩阵（`docs/git/worktree.md:305-317` + `removal.ts:42-85`）

| 场景 | 结果 |
| --- | --- |
| 干净、空闲（或无改动确认） | 允许删除，`git worktree remove <path>` |
| **无关联任务**且有未提交/未跟踪改动 | 允许确认强制删除：确认框写明丢弃未提交改动，执行 `--force` |
| **有空闲关联任务**且有改动 | 允许手动确认删除：确认框写明未提交/未跟踪文件永久丢失、任务保留但变只读；请求携带 `force: true` 与 `confirmedTaskIds`（确认框里这批任务快照 ID） |
| 有任务正在运行 turn / 有排队输入 / 有待处理交互 | **拒绝**（`有任务正在运行`），由 CLI 驻留会话真实状态判定，不信 Host 镜像 |
| 有初始 cwd 位于该 worktree 内的终端 | **拒绝**（`请先关闭在该目录中运行的终端`） |
| 源仓库不存在（`source-missing`） | **有任务使用就拒绝**（无法检查改动）；无任务使用时允许直接删目录（确认框说明无法检查改动、不可恢复） |
| 删除未完成（`removal-leftover`） | 有没有任务都允许删除（只删剩余目录，不跑 git，不再查任务，确认框写明清理上次残留目录） |
| 正在创建中 / 正在删除中 | 不显示删除按钮；创建中由创建卡片的“放弃”处理 |

- 关键安全细节：**`force` 不等于把并发新出现的任务一起删掉**。删除确认后新增的关联任务不在旧确认范围内：检查阶段或 `releaseSessionsUnder` 发现未包含在 `confirmedTaskIds` 里的新会话 → 返回 `worktree-in-use / tasks` 拒绝删除（`removal.ts:57-58,83-84`）。
- `force` 只清改动的确认，从不自动清理、不做删除前快照、不删用户后建的分支（git 本身 `worktree remove` 不删分支）。

### 4.2 删除确认弹窗与异步执行

- 弹窗标题：`删除 worktree {name}？`。正文逐条列出（`WorktreesSettingsSection.tsx:387-433`）：
  - `将删除这个 worktree 目录。`
  - `被忽略的文件（依赖、构建产物）也会一并删除。`
  - 按状态追加：`未提交的改动和未跟踪的文件将被永久删除，无法从 ZCode 恢复。` 或 `源仓库已不存在…` 或 `上次删除没有完成，将删除剩下的目录。`
  - 有关联任务时：`使用它的任务会保留，但会变为只读。`
  - 固定末尾：`删除在后台进行，你可以继续其他操作。`
- **异步后台删除**（`inventory.ts:183-223`）：
  1. 点确认弹窗立即关闭，该行显示 `删除中`，其他行可以继续操作；同时可删多个 worktree，**同一源仓库的删除排队串行执行，不同源仓库并行**。
  2. 检查全部同步/异步跑完、拿到租约并转为后台后，`removeWorktree` RPC 就返回“已开始删除”；检查结果不通过时不写删除记录，由发起页面临时显示该行 `删除失败` 原因（worktree 原样保留）。
  3. 后台执行 `git worktree remove [--force]`（或孤儿残留 `rm -rf` + 校验 realpath 与两级布局），删掉空 bucket。失败写内存 `removals` 记录 `failed + error`，行保留可再次删除（再次删除或条目消失时清掉失败记录）。
- **为什么删到一半不会卡死**（`docs/git/worktree.md:328`）：Windows 上 `git worktree remove` 可能已删文件、`.git` 和 git 登记，但外层目录因句柄占用没删掉。此时下次扫描它是 `删除未完成` 而不是 `源仓库不存在`，再次删除**不受“有任务使用”限制**，直接清理剩余目录（`resolveOrphanWorktree` 重新 `lstat`+`realpath` 校验仍是 `<受管根>/<bucket>/<name>` 防路径替换攻击）。

### 4.3 删除租约 9 步（`docs/git/worktree.md:776-807` + `removal-gate.ts` + `removal.ts`）

1. 判定条目类型（受管 / source-missing / removal-leftover），不同状态切换时不换删除策略（参数与当前 realpath 校验不符报 `not-managed`）。
2. **同步取得删除租约**（中间无 `await`，防止 TOCTOU）：已有创建记录或已有租约 → 拒绝；清除旧失败记录。
3. `gate.settle()`：等待租约生效前已进入闸门的会话操作（发命令、冷恢复订阅）全部完成。
4. 读取 `listTasksByWorktree(worktreeRoot)`；force 时有未在确认集合里的任务 → 拒绝。
5. 查终端 `hasTerminalsUnder(worktreeRoot)` → 有则拒绝。
6. `git status` 读 dirty（读失败报 `git-failed`；dirty 且无 force 报 `worktree-dirty`）。
7. 向**本机全部存活 CLI 进程**广播 `session/releaseUnderDirectory`（不按 workspace 寻址，防远程 identity 寻址漏掉进程；也不用 tasks-index 镜像判忙）：任一进程内目标目录下有会话忙 → 全部不卸载并返回 busy → 拒绝；否则把 cwd 在该目录内的驻留会话全部去激活（**不删持久会话**，下次打开冷恢复）。若卸载结果里出现未在 `confirmedTaskIds` 范围内的会话 → 拒绝。
8. 检查通过后租约从 `checking` 转为 `relax`（后台删除阶段只拒绝已知在目录内的会话操作和刚被卸载的 sessionID 集合，不再一刀切拒绝 cwd 未知的子智能体操作），写 `removing`、广播事件、立即返回。
9. 排队执行删除 → 释放租约 → 成功删删除记录 / 失败写 `failed` → 发布项目变更事件让受影响会话重查可用性。

租约检查阶段（`removal-gate.ts:69-95`）一个值得注意的细节：**cwd 未知（tasks-index 尚无行）的会话操作在检查阶段一律拒绝**，专门防“刚 fork 出来还没同步进 tasks-index 的子会话”绕过检查往半删除目录里跑。终端新建也在同步段查 `isCwdBlocked`（`terminalService.ts:375-435`）。

### 4.4 删除后关联任务为什么能“保留且只读”

ZCode 本身就有“工作区目录失效只读”机制，worktree 只是接入了它：

- UI 用 `useTaskWorktreePlacement`（`useTaskWorktreePlacement.ts:20-79`）按 `tasks.worktree_root` 调 `isWorktreeAvailable(worktreeRoot)`（服务端 `git.resolveManagedWorktree(...) !== null`，`service.ts:725-727` 校验目录和受管链接仍在）；
- `SessionPane.tsx:752-766` 计算 `readOnly = workspaceReadOnly || !worktreeAvailable`：只读会话显示目录失效提示、composer 禁用；
- 历史仍可查看、会话仍可删除和重命名（CLI 归属判定以持久化的项目归属为准）；
- 可用性在 `worktree` 列表变更/项目变更事件到达时重查，**不轮询**；
- 移除项目或彻底删除项目数据都**不连带删除 worktree 目录**；移除项目后 worktree 进入设置页 `未关联项目` 分组。

---

## 5. 状态归属矩阵、隔离边界与已知的“坑”

### 5.1 ZCode 中哪些跟随 cwd，哪些跟随项目 workspace（`docs/git/worktree.md:685-699` + `create-app.ts:197-205,388-403,469-472`）

| 跟随会话 cwd（worktree 内文件版本） | 跟随源仓库 / 项目 workspace key |
| --- | --- |
| Agent `workingDirectory`、shell cwd、相对文件路径 | CLI 进程（本地与 worktree 任务共用项目进程） |
| 会话根的 `AGENTS.md`、`.zcode` settings、hooks 声明、skills、commands | Hook Trust 记录、已记住的权限规则（通过 `projectDirectory` 映射回源仓库路径、`projectIdFromDirectory` 派生） |
| stdio MCP 进程 cwd 与 MCP 连接池（**按会话 cwd 分组**：同一 worktree 内会话共用连接，不同 worktree 和主目录各自启动连接，防止 stdio MCP 跑到主目录改文件） | 持久记忆目录（映射回源仓库 `projectDirectory`） |
| 文件树、Git 面板/分支切换器/diff/changes、commit/push、终端初始目录、在编辑器中打开、文件监听 | 模型选择、运行时偏好、sessions-index、标签页、草稿、settings 的 workspace 行、反向请求路由的 `workspaceKey` |

- `trust-identity.ts:28-105` 的映射 resolver 是严格文件系统校验（`.git` 文件 → `gitdir:` 指向 `<common>/worktrees/<id>` → admin `gitdir` 反向指回 `.git` → `commondir` 一致 → common 等于 `<源仓库toplevel>/.git`，全部 `realpath` 比较），任何一步失败 **fail-closed 退回按 worktree 自身路径派生权限/记忆**。
- 模型侧感知：没有模型可调用的 worktree 创建/删除工具；也没有 workflow `isolation: "worktree"`（调用直接抛未实现，`script-workflow-runtime.ts:347-348`）。fork 到新 cwd 时 CLI 在子会话历史里追加一条环境更新（`buildChildEnvironmentUpdate(childCwd)`），告诉模型新的工作目录，防止模型继续沿用父任务目录（`context-refresh.ts:315-339`）。
- 权限迁移：fork 到新 cwd 时 `migrateForkPermissionToWorkspace` 去掉旧的按路径绑定的 `allow` 规则，保留 `deny`/`ask`（`builders.ts:159-173`）。

### 5.2 ZCode 文档与源码不一致 / 未做完的地方（实施时别照抄错）

1. **`ManagedWorktreeCreation` 字段**：文档 §6.2 写 `firstInput: unknown`，源码实际是 `promptText: string | null, parentSessionId: string | null, createdAt: number`（`shared/src/git.ts:308-329`）。
2. **错误码比文档多**：源码另有 `git-unavailable`、`unborn-head`、`remove-failed`（`shared/src/git.ts:218-235`）；`resolveSourceMissingWorktree` 实际叫 `resolveOrphanWorktree`。
3. **删除签名**：文档 §9.2 表漏了 `removeWorktree({..., confirmedTaskIds?})` 与 `entry.supportsConfirmedTaskRemoval`（源码已有）。
4. **Git 安全姿态差异**：ZCode 内部 `git worktree add` 执行仓库默认 hooks（`docs/git/worktree.md:571`），且用用户全局 git 身份；**Artemis 威胁模型 WS-6/WS-7 严禁内部 git 执行仓库 hooks/filters**，这里绝不能对齐 ZCode 而放松安全。
5. **终端初始 cwd 疑似漏网（ZCode 自身疑似 bug）**：文档 §3.7 / WT-23 要求终端初始目录用任务 cwd，但 `useAppPanels.ts:1298-1312` 新建终端 tab 把 `tab.cwd` 固定写成 `workspaceAbsPath`，导致 `AnimatedSidePanePanel.tsx:1524` 的 `tab.cwd ?? taskCwd ?? workspaceAbsPath` 不回落到 `taskCwd`（只读代码推导，未跑 E2E 复现）。Artemis 自己的 PTY API 已经是按 `session.Directory`（带 `sessionID` 时）作为默认 `workdir`（`api/openapi.yaml` `createPTY` 描述、`internal/daemon/pty.go:26-38`），天然没有这个问题。
6. **不自动清理空 bucket**：本机 `~/.zcode/worktrees/` 实测有 33 个 4-hex 空 bucket（2026-12-15～12-31 留下）和 1 个非 hex 空目录 `update-mirror-fix`，全部为空、在设置页不可见（扫描要求 `<bucket>/<name>` 两级存在）。本机 `tasks-index.sqlite` 中共有 **374 条任务、35 条 `worktree_root` 非空、涉及 35 个不同 `worktree_root`，这 35 个目录现在全部已不存在**，`git worktree list` 也已无残留——与本机通过外部 `git worktree remove` 清理、留下空 bucket 和只读任务的推测吻合（未改写任何文件）。这说明：**残留清理必须兼顾“磁盘目录没了/空 bucket 残留”的现实**，不能假设只有正常 UI 删除一条路径。

---

## 6. Artemis 现状盘点：哪些能直接用，哪些必须补或改

### 6.1 已经存在且测试覆盖的资产

| 资产 | 位置 | 现状 |
| --- | --- | --- |
| DB 表 `worktrees` | `internal/state/migrations/0014_worktrees.sql` | 字段 `id(wt_), workspace_id(FK CASCADE), session_id(FK SET NULL), name, path(UNIQUE), branch, base_ref, state(creating/ready/removing), created_ms, removed_ms`；`UNIQUE(workspace_id, branch)`、`UNIQUE(session_id)` 部分索引（一个 worktree 只能绑 1 个 session） |
| 管理器 `internal/worktree` | `internal/worktree/worktree.go`, `git.go`, `includes.go`, `reconcile.go` | `Create/Delete/List/Reconcile`；真实 git 集成测试充分（hook/filter/fsmonitor 恶意配置不执行、symlink 逃逸拒绝、dirty force、in-use 拒绝、命名冲突 `-2`） |
| Git 安全硬化 | `internal/worktree/git.go:105-209` | `core.hooksPath` 指向 0700 空目录、禁 fsmonitor、禁 filter smudge/clean/process、禁 textconv/external diff/credential helper/GPG 签名、`GIT_CONFIG_GLOBAL=/dev/null`、`GIT_TERMINAL_PROMPT=0`、`protocol.allow=never`，并清洗继承的 `GIT_DIR` 等环境变量 |
| 创建回滚与锁 | `internal/worktree/worktree.go:159-277` | 路径在 `<state>/worktrees/<ws前8位>/<slug>`，0700；先 `git worktree add --no-checkout --no-track -b artemis/<slug>` → `read-tree` → `checkout-index -a`；然后 `git worktree lock --reason artemis:<id>`；任何一步失败回滚目录与 DB 行 |
| HTTP 与错误码 | `internal/daemon/worktree.go`；`api/openapi.yaml:504-630,4000-4055,4437` | `GET/POST /api/v1/worktrees`、`DELETE /api/v1/worktrees/{id}?force=`、`POST /api/v1/sessions/{id}/move`（支持 `worktreeID` 或 `directory`，运行中走 durable `session_move_controls` 在 Step 边界安全移动） |
| Capability 与启动对账 | `internal/daemon/daemon.go:307-316,939-944` | 有 git 且 manager 初始化成功时 `/meta` 声明 `"worktrees"` capability；启动时 `Reconcile` 比对 DB、git 与文件系统，**只记日志、不删数据** |
| SDK | `sdk/worktree.go` | `CreateWorktree / ListWorktrees / DeleteWorktree / MoveSession / MoveSessionTo` 全套，且有 `sdk/server/worktree_test.go` 通过 |
| clientkit / bridge 残片 | `internal/clientkit/session.go:40-74`；`internal/clientcore/bridge.go:83-98,174-183` | `clientkit` 只有 `ListWorktrees` 和 `MoveSession`；`bridge.go` 有 `MoveSessionIn/MoveSessionToRoot` 但 UI 完全没调用 |
| 投影跟随目录 | `internal/state/session.go:237`、`protocol/event.go:237-249`、`internal/clientcore/events.go:51-52` | `session.created` / `session.forked` 本身带 `Directory` 字段；`session.moved` 已在 `clientcore` 更新 `Session.Directory` |
| PTY 默认目录 | `internal/daemon/pty.go:26-38,63-70`、`internal/pty/pty.go:88-116` | 带 `sessionID` 新建 PTY 时 `workdir = session.Directory`；`Snapshot.Workdir` 已记录初始 cwd，可直接用于删除前终端占用检查 |
| 共享权限与记忆 | `GLOSSARY.md:75,87`、ADR-0042:24 | saved permission rules 按 workspace 存储；project memory 按 `WorkspaceID` 哈希分目录，**ADR-0042 明确写了 worktree 会话自动共享项目记忆** |
| 会话 cwd 跟随工具 | `internal/agent/tools.go:814-855`、`internal/tool/shell.go:361-389` | 每个 step 按 `session.Directory` 重建 `pathjail` 的 `SessionDir`、shell 默认 workdir、读写锁 canonical path、snapshot 目录 |

### 6.2 Artemis 与 ZCode 的关键差异与缺口

| 维度 | ZCode 设计 | Artemis 现状 | 落地影响 |
| --- | --- | --- | --- |
| 分支 | 初始 **detached HEAD**，不建分支；会话内有现成分支切换器建新分支 | 强制建私有分支 **`artemis/<slug>`**（撞名加 `-2`） | 若照抄 detached 且不加分叉后建分支入口，用户提交会落在游离 HEAD；Artemis 也**没有任何 Git 分支列表/切换 API 或 UI** |
| 会话初始目录 | 创建会话时直接带 `cwd=wt`，无 root 会话过渡 | `CreateSessionRequest` 只有 `workspaceID,title`，只能在 root 建再 `MoveSession`（`internal/daemon/session.go:21-37`） | 若在 UI 先 CreateSession 再 Move，中途失败会在主目录留下脏会话，且首条消息前多了 `session.moved` + `location` notice |
| 会话与 worktree 关系 | `tasks.worktree_root` 普通列，1 个 worktree 可被多个任务（同目录 fork）共享，创建后 cwd 不变 | `worktrees.session_id` 一对一绑定（唯一索引），fork 只继承 `directory` 不继承绑定；另有运行中 `MoveSession` | fork 共用目录时 `worktrees.session_id` 放不下两个会话；`validateWorktreeTarget` 只看 `SessionID` 不看 `sessions.directory`（`internal/state/move_control.go:259-270`），第三个会话还能再绑同一个 worktree |
| `.worktreeinclude` | gitignore 语义 ∩ 被 git 忽略；symlink 跳过；CoW+EXCL 不覆盖；并发 16；失败整体回滚 | 自定义逐行 `filepath.Glob` 展开（`internal/worktree/includes.go:100-126`），**不检查是否 git-ignored**，可能匹配拷贝未忽略文件；目录递归；symlink 不逃逸时会跟随并复制内容；**UI 未展示清单**（违反威胁模型 WS-6 `.worktreeinclude entries are shown in the UI`） | 必须改成 gitignore+check-ignore 过滤语义并跳过 symlink，同时在创建 UI 展示清单补齐 WS-6 |
| 内部 git hooks | 允许执行仓库 hooks | 全面硬化、禁所有 hooks/filters | **保持 Artemis 硬化，不向 ZCode 放松**（威胁模型 ST-07 有测试锁定） |
| 主 checkout 隔离 | worktree 会话不拿源仓库 root 作为可写附加目录 | `pathjail.New` 无条件把 `Workspace.Root` 加为 `RootWorkspace` 信任根（`internal/pathjail/pathjail.go:107-108`） | **安全洞**：外部 worktree 会话里，模型用相对/绝对路径写主 checkout 不会触发 `external_directory` 询问 |
| Config / skills / MCP / AGENTS | 配置、skills、hooks、AGENTS 跟会话 cwd；权限/记忆/Hook Trust 跟源仓库；stdio MCP 按 cwd 分池 | 项目配置、agents、commands、项目 skills、MCP 配置与 stdio cwd **永远按 `Workspace.Root`**（`internal/contextsnapshot/contextsnapshot.go:212,296-318`、`internal/mcp/manager.go:1065-1075`）；AGENTS.md 在 session 位于 root 外时只加载 session dir 自己的（`internal/instruction/instruction.go:372-396`） | 受 AGENTS.md “Config resolution ... no worktree config” 与 ADR-0002 约束，**保持配置按 Workspace.Root**；MCP 仍作用在主 checkout（列为已知限制写清） |
| Fork 能力与入口 | 按指定 assistant 消息边界 fork；UI 有分叉菜单；fork 到 worktree 可带 staged/unstaged/untracked | `POST /sessions/{id}/fork` 无 body，只能整会话复制到末尾（`internal/state/fork.go:70-151`）；UI **完全没有 fork 按钮** | 要支持 ZCode 的 fork 到新 worktree，必须给 fork 增加边界参数与携带改动逻辑，并新增消息动作菜单 |
| 删除保护 | 允许删有会话使用的 worktree，会话保留变只读；删除租约拦截并发 | `BeginWorktreeRemoval` 只看 `worktrees.session_id` 和 `sessions.directory = path`（精确相等）就 409 `worktree_in_use`，force 也拒绝（`internal/state/worktree.go:226-261`）；不检查 `session_move_controls`、PTY、后台 job | 必须补 move control / PTY / job / 子目录会话检查；删除后关联会话的行为需产品拍板（§13） |
| 删除后目录失效 | 有完整“目录失效只读”模型 | **没有**。目录被删后打开历史正常，发 prompt 准入不查目录，模型一旦调工具 `pathjail.New` 失败 → turn 以 `internal_error: cannot prepare the session tools` 失败（`internal/agent/tools.go:814-855`），`changes` 报 409 `snapshots_disabled` | 如果允许“删除后保留会话”，必须新增显式的目录缺失只读/拒绝执行模型，不能让它以 `internal_error` 裸炸 |
| 实时刷新 | Host 内存创建/删除记录 + RPC 事件推送；worktree 列表事件刷新不轮询 | 无 worktree 事件、无 `WorktreesStamp`、无 `clientcore` 投影；`WorkspaceStamp` 不因 worktree 操作推进；启动 `Reconcile` 只写日志，`creating`/`removing` 卡住行永远不会自动恢复状态 | 必须新增生命周期事件/stamp（或并入 workspace feed）与 `FetchGate` 刷新；处理卡住的 `creating/removing` 行 |
| 孤儿与 Workspace 删除 | 扫磁盘 + git list，能显示“未关联项目 / 源仓库不存在 / 目录缺失 / 删除未完成”并可清 | `worktrees.workspace_id ON DELETE CASCADE` 在删 Workspace 时删光 DB 行但留下磁盘目录；`List` 只读 DB 行；`Delete` 又要求 `GetWorkspace` 存在；非 DB 目录永不显示 | **必须改成 Inventory = DB 行 ∪ 受管根磁盘扫描 ∪ 源仓库 git list**，否则历史孤儿永远清不掉 |
| Monorepo 子目录 | worktree 检整个仓库，session cwd = `<wt根>/<relCwd>` | `Manager.Create` 返回根 `path`，`MoveSession` 直接把 session 放到仓库根 `path`（即使 Workspace.Root 是子目录） | 需记录 `worktree` 检出的仓库根与相对子目录映射，会话 cwd 落在正确子目录 |
| 体积测算 | 单独接口逐行异步测算，不缓存 | 没有该接口 | 新增 `measure` 只读接口 |

另外一条需要验证的底层风险（如果保留会话跨目录 move）：`SessionChanges` 取会话最早 snapshot 作基线，却用当前目录对应的 shadow object DB 做 diff（`internal/agent/changes.go:44-59`），跨仓库根/外部 worktree move 后旧 TreeID 可能不在新 shadow repo 的对象库里。**若按 ZCode 采用“worktree 会话 cwd 创建后固定、不提供迁移 UI”，新 worktree 会话从第一条 step 起就在新目录 capture snapshot，天然绕开这个风险**（既有 `MoveSession` API 保留兼容 SDK，但新 worktree UI 不把“迁移已有会话”当主流程；若允许迁移需在实现时顺带修 snapshot 基线）。

---

## 7. Artemis 早期映射方案（草稿，仅作过程记录；执行一律以 §14 为准）

以下为实现层方案建议；带 **【待你拍板】** 标记的产品选择见 §13 与对话中的选择器。

### 7.1 总体模型映射（沿用 ZCode 的核心模型，贴合 Artemis 术语）

- **Workspace = 项目归属**（`WorkspaceID`、`Workspace.Root` 不变，会话列表/草稿/模型默认对/权限规则/project memory 都继续挂在原 Workspace 下，远程/relay 客户端自然支持——所有 git 与文件操作都在 Server 上发生，遵循 ADR-0011）。
- **Session = 归属 Workspace + 执行目录 `session.Directory`**：
  - worktree 会话创建时 `session.created` 事件直接携带 `Directory = <worktree仓库根>/<relCwd>`（新增 `store.createSessionAt(..., directory)` 内部函数写一次 `session.created`，**不走 Create-then-Move**，因此不产生多余的 `session.moved` 与 `location` notice）。
  - `sessions` 表新增 `worktree_root TEXT NULL` 普通列（存 worktree checkout 根路径，**不设外键**，与 ZCode `tasks.worktree_root` 同语义）+ 部分索引 `WHERE worktree_root IS NOT NULL`。作用：① 反查哪些会话用某个 worktree（含 fork 同目录子会话、尚未绑 1:1 的会话）；② 目录被删后仍能识别“这是被删 worktree 的会话”以进入只读态；③ 任务行图标判定。
  - 放开 `worktrees_one_session` 唯一索引，允许同一 worktree 被多个会话使用（fork “在当前 worktree 中分叉”）；`worktrees.session_id` 保留为兼容列（记首个创建会话或留空），**占用关系一律以 `sessions.worktree_root` + `sessions.directory` 为准**。

### 7.2 能力探测与可用条件

- Server `/meta` 继续声明已有 `"worktrees"` capability；只有声明该 capability 且工作区满足条件时桌面显示入口。
- 新增只读探测/起点接口 `GET /api/v1/workspaces/{id}/worktree-refs`（可复用 `worktrees` capability，非 Git 工作区返回 `200` 带 `isGit: false` 或 `409 unsupported` 由客户端缓存为不可用）：
  - 返回 `head: {sha, branch?} | null`、`localBranches: string[]`、`remoteBranches: string[]`（剔除 `<remote>/HEAD`）、`includeEntries: string[]`（解析后的 `.worktreeinclude` 清单行，用于 UI 展示，满足威胁模型 WS-6）；
  - git 命令全部走 hardened `gitRunner`（只读 `rev-parse`、`symbolic-ref`、`for-each-ref`），**不 fetch、不切换主目录分支**。

### 7.3 服务端创建编排（优于 ZCode 窗口 Host 模型的关键改造）

新建两个维度的服务端接口，并保留已有基础 CRUD 兼容：

1. **Worktree 管理列表（Inventory，面向设置页）**：
   - `GET /api/v1/worktrees/inventory`（或扩展 `GET /api/v1/worktrees` 返回完整 inventory 字段）：聚合 **DB `worktrees` 行 ∪ 受管根 `<state>/worktrees/<wsComp>/<name>` 磁盘扫描 ∪ 各已知源仓库 `git worktree list --porcelain -z`**，按路径合并去重。
   - 每条返回：`id`（DB 行有则填，纯孤儿可空或 mint 临时标识）、`workspaceID`（可空，归入“未关联项目”）、`name`、`path`、`branch`（空字符串或 null 表示游离）、`head`、`commitSubject`、`baseRef`、`state`（`ok / missing / source-missing / removal-leftover`）、管理状态（`creating / ready / removing`）、`dirty *bool`、`created`、`lastModified`（或只在 measure 接口返回）、`removal`（`removing` 或 `{status:"failed", code, message}`，来自 Server 内存删除记录）、`sessions`（关联会话摘要数组：`id, title, status, directory, worktreeRoot`）。
   - 对孤儿目录的删除安全校验：路径必须在 `<state>/worktrees` canonical 根下且符合 `<wsComp>/<name>` 两级、不是 symlink、`lstat` 与 `EvalSymlinks` 复核；`source-missing` / `removal-leftover` 直接安全删目录，不跑 git。
2. **生命周期与操作端点**：
   - `GET /api/v1/worktrees/{id}/usage`：返回 `{bytes, lastModifiedAt}`（受限速/单飞保护的低并发遍历，`lstat` 不跟随 symlink、跳过权限错误文件、目录没了返回空或 404），供前端逐行测算。
   - `DELETE /api/v1/worktrees/{id}?force=`：扩展为支持孤儿/残留删除（或加 `POST /api/v1/worktrees/prune` 处理 `missing` 条目 `git worktree prune`）；删除走 §7.5 的异步流程，确认检查通过就返回 `202/200` 表示已开始删除。
3. **创建编排（New task / Fork 共用）**：`POST /api/v1/worktree-creations`：
   - 请求体：
     - `clientRequestID`（幂等键，客户端每次点发送生成一次 UUID；同键重复提交返回同一个创建记录，绝不建两个 worktree）；
     - `kind`: `"new-task"` 或 `"fork"`；
     - `workspaceID`；
     - `name`（可选，缺省自动生成简短 slug，如 `wt-<随机4hex>` 或来自分支名清洗；非法字符校验沿用 Artemis 规则）；
     - `baseRef`（可选，空 = 当前 HEAD；fork 到 worktree 忽略并取父 cwd HEAD）；
     - `initializeBranch`（可选，用户点“创建空提交并继续”时传 unborn 分支名）；
     - fork 专用：`sourceSessionID`、`targetMessageID`（或边界 `seq`）；
     - new-task 专用：`prompt`（内嵌现有 `PromptRequest` 的文本/附件引用/模型等字段；附件处理沿用 draft 首发上传/引用逻辑，技术细节实现时对接 `internal/ui/draft.go:285-360` 的上传顺序——注意附件上传需要先有 session 或走现有 blob 上传接口，实现时先确认 `draft.go` 的上传依赖，若必须先有 sessionID 则由 server 端在 worktree 建好后建 session 再携带已上传附件引用发送）。
   - 响应 `WorktreeCreation`：`id`、`kind`、`phase`（`creating / starting-session / failed`）、`ref`、`worktreeID`、`worktreePath`、`sessionID?`、`output`（末尾 32 KiB）、`error?: {code, detail}`、`promptExcerpt?`。
   - 配套端点：
     - `GET /api/v1/worktree-creations`（客户端重连/刷新后恢复侧栏“创建中”行与主区进度卡）；
     - `POST /api/v1/worktree-creations/{id}/action`，body `{action: "retry" | "without-worktree" | "dismiss", initializeBranch?}`：
       - `retry`：若 worktree 已 ready 只是 session/prompt 失败 → 只补做 session/prompt（幂等：session 已存在则不再新建）；若 worktree 阶段失败 → 清残留重建。全程在 Server 内查 DB 确定状态，无需 `commands/query`。
       - `without-worktree`（仅 new-task）：Server 确认没有已启动 session（或已启动则直接打开既有 session）→ 删除本次 worktree → 在 Workspace.Root 以 `createSessionAt` 建 session 并发送首条 prompt。
       - `dismiss`：Server 确认未产生运行中 session（有则先按规则处理或拒绝）→ 删除残留 worktree 与内存记录 → 返回 `prompt` 摘要供客户端恢复草稿文本。
4. **进度推送**：
   - 新增服务端 feed 事件（全局/工作区范围）`worktree.created`/`worktree.updated`/`worktree.deleted` 以及创建记录变更事件 `worktree.creation.updated`（带最新 creation 快照），或由 clientcore 统一合并为 `WorktreesStamp` 推进 + creation 快照事件。
   - 严格遵循 ADR-0026：设置页列表与创建行不依赖 `Tried` fetch-once，使用 `clientcore.FetchGate` + stamp 单飞静默刷新，事件驱动、不轮询；写操作后 `ResetFetchGate`。
5. **会话历史中的持久“已创建 worktree”标记（不进模型上下文）**：
   - 不用 `message.created` 伪造用户消息（符合仓库对持久记忆等教训的约束，也符合 ZCode “timeline marker 不进模型上下文”的语义）。
   - 新增 session 级持久事件 **`worktree.session.created`**（挂在新 session 的 event log 上，顺序在 `session.created`/`session.forked` 之后、首条用户 prompt 之前），payload `{worktreeID, name, path, branch, sha, ref, output(尾32KB), copiedFiles, carriedFiles}`。
   - 在 `clientcore` 的会话事件归约里把它投影成 timeline 上的一个独立 marker 条目（按 seq 排在时间线开头/复制历史之后），UI 渲染可展开卡片“已创建 worktree”（显示分支/短 SHA、目录、可折叠 git 输出）；**不进入 `messages` 表、不进模型请求**。事件随 event log 持久化、导出/导入/重启回放/手机同步都自然可见。
   - fork 历史复制时事件 remap 一并支持该事件类型（`remapForkEvent`），旧事件不认识的降级安全处理。

### 7.4 创建与分叉的 Git 细节（按 Artemis 安全规则改造）

- **创建 worktree**（扩展 `internal/worktree.Manager`）：
  - 起点 `baseRef` 用 hardened git `rev-parse --verify --quiet --end-of-options <base>^{commit}` 解析 SHA（防空 ref 与 `-` 选项注入，沿用现有 `resolveBase` 风格）；
  - monorepo：算 `relCwd = filepath.Rel(gitTopLevel, workspace.Root)`（若 `workspace.Root == gitTopLevel` 则 `relCwd = ""`），创建前 `git cat-file -t <sha>:<relCwd>` 必须是 `tree`，否则报 `start-ref-missing-subdir`；会话实际 cwd 为 `<wt根>/<relCwd>`；非仓库子目录 cwd 不映射；
  - 保留 `<state>/worktrees` 受管根（0700，位于 workspace 外检查）、`<wsComp>/<slug>` 命名与 `-2/-3` 冲突后缀、`git worktree lock --reason artemis:<id>` 防外部 prune、以及**全套 hardened git env**（不执行 post-checkout hook、不执行 smudge/clean filter）；
  - 分支策略见 §13 问题 3（推荐保留私有分支 `artemis/<slug>`）；
  - 失败回滚：先 unlock，再 `worktree remove --force`（超时 5 分钟；`add` 超时 10 分钟），清理目录与 DB `creating` 行并 `prune`（只清过期 admin 元数据）。
- **`.worktreeinclude` 对齐 ZCode 语义 + Artemis 硬化**：
  - 用 `git ls-files --others --ignored --exclude-from=.worktreeinclude -z` 取候选 + `git check-ignore -z` 分批 100 过滤（hardened env，只读命令不执行 filter——注意 `ls-files` 默认可能刷新 index stat 缓存，保留 `GIT_OPTIONAL_LOCKS=0` 不写用户 index）；
  - 只拷普通文件，`lstat` 遇 symlink 直接跳过（不跟随，保持 Artemis WS-2 严格性），目标父目录逐级 `lstat` 拒 symlink，写入走 `os.Root` 不覆盖（`O_CREATE|O_EXCL`），支持克隆拷贝时尝试 CoW（可选增强），限制并发 16；任一真实读取/写入失败即 `copy-failed` 回滚整个创建；
  - UI 在 worktree 开关开启时展示 `.worktreeinclude` 匹配条目清单（补齐威胁模型 WS-6 欠账），并提示“只拷贝被 Git 忽略的匹配文件；不会运行仓库 hooks”。
- **Fork 到 worktree 的改动携带**：完全按 ZCode §3.4 算法实现（`diff --cached --binary <sha>` + `diff --binary` → bucket 外临时文件 → `git apply --index --binary` / `git apply --binary`，临时 patch 文件名用 `.artemis-carry-*.patch`，用完删除；untracked 普通文件复制；失败回滚并输出 `carry-failed`）。内部 `git diff` 保持 `--no-ext-diff --no-textconv` 与 hardened env（`gitRunner` 已禁 external diff/textconv）。
- **Fork 按消息边界**：`Store.ForkSession` 扩展可选参数 `upToSeq` / `upToMessageID`（校验目标 message 属于源 session、role 为 assistant、非流式未完成、源 session 当前无运行中 execution 与进行中的 compaction；只复制 `seq <= boundary` 的事件并重新映射 ID，源 `session.forked` 事件记录边界信息；同目录 fork 时新 session 的 `session.forked` 直接写父的 `Directory` 与 `worktree_root`，不需要 move）。

### 7.5 删除、租约与目录失效只读（按 §13 问题 4 拍板收敛）

推荐对齐 ZCode 语义并在 Artemis 落地：

- **删除资格检查**（Server 侧权威事实）：
  1. 拒绝 `creating` / 已 `removing` 的条目（创建中的由创建编排 `dismiss` 清理）；
  2. 原子写入/加内存删除租约（key = canonical worktree 根）：持有租约后，Server 的 prompt 准入、`MoveSession` 目标校验、`ForkSession` 入口都先查“目标 cwd 或 session.directory 是否落在正在删除的 worktree 内”，命中则 409 `worktree_removing`；
  3. 检查无 pending `session_move_controls` 指向该 worktree（现有底层漏检项，顺手修复）；关联会话查询用 `sessions.worktree_root = root` **或** `sessions.directory` 位于 worktree 内（覆盖旧数据与 fork 继承目录的会话）；
  4. 拒绝有任何关联会话当前处于 running/busy execution、未处理 permission/question ask（Server 内存/runtime 与 DB 权威状态直接查，比 ZCode 跨进程询问更准）；
  5. 检查 PTY：扫描 `pty.Manager` 非 exited 的 `Snapshot.Workdir` 是否等于或位于 worktree 根内 → 命中拒绝（`请先关闭在该目录中运行的终端`）；同时建议检查 running background job 的 `Workdir` 是否在该目录内 → 命中拒绝删除（保护后台进程 cwd）；
  6. dirty 检查用 `git status --porcelain -z --untracked-files=normal`（hardened）；dirty 且无 `force` → 409 `worktree_dirty`；`force` 时还要带 `confirmedSessionIDs`，若关联会话集合超出确认列表（确认后新 fork 出的会话）→ 409 拒绝，不静默丢弃新会话数据；
  7. `source-missing` 有任务使用仍拒绝（无法查 dirty），无任务可删残留目录；`removal-leftover` 允许直接清理剩余目录；`missing` 提供 `prune`（`git worktree prune`）清登记并删行。
- **后台异步删除**：检查通过后写 DB `state='removing'` 与内存 removal 记录 → 释放检查态进入后台态 → 立即向客户端返回已开始删除 → 按源仓库（或孤儿按自身路径）串行队列执行 `git worktree unlock` + `git worktree remove [--force]` + 删除空父目录 + 删 DB 行 → 发布 worktree 变更事件。失败恢复 `state='ready'` 并在内存记录 `removal: {status:"failed", ...}`（重启后内存失败原因清空但 worktree 仍列出可重删，与 ZCode 一致）。删除过程中不主动删用户分支（避免丢 commit）。
- **目录失效只读（若选择 ZCode 式保留会话）**：
  - 新增会话目录可用性派生：当 `session.worktree_root != ""` 且 worktree 目录已不存在（或不在受管/git 登记中），`Session` 响应（`toSession`）增加只读布尔字段如 `directoryAvailable: false`（非 worktree 会话默认 true，可顺带覆盖 root 目录失效，但为控制影响面先只对 `worktree_root` 会话强制）。
  - **服务端硬拒绝**：`CreatePrompt` 准入检查该会话目录是否可用，不可用返回 `409 directory_unavailable`（不让模型空转或以 `internal_error` 崩工具）；`ForkSession` 同样拒绝坏目录 fork（提示先处理目录或建普通新会话）。历史 `GetSession`、重命名、删除、查看 messages/changes 历史快照照常可用。
  - **客户端表现**：composer 替换/置灰为只读提示（`工作目录已被删除，会话为只读`），仍可查看历史、重命名、删除会话；侧栏行保留并显示 worktree 图标；可用性随 worktree 事件/会话刷新重查，不轮询。

### 7.6 路径隔离与配置边界（遵守 Artemis 安全 ADR）

- **修 `Workspace.Root` 默认信任根问题**：在 `internal/agent/tools.go` 构造 `pathjail.Options` 时，若会话在 Workspace.Root 之外（`worktree_root != ""` 或 `!within(workspace.Root, session.Directory)`），不再把 `Workspace.Root` 作为免询问信任根加入 `jail.roots`（`pathjail.Options` 增加显式开关或仅传 `SessionDir` 作为可信根），让主 checkout 成为 `External=true` 走 `external_directory` 权限规则。`Workspace.Root` 仍是 `contextsnapshot` 读取项目配置的合法根（服务端配置加载不走工具 pathjail，且 tighten-only）。同步更新 `GLOSSARY.md` 的 `Trusted root` 定义并补测试（worktree 会话改主 checkout 文件触发 `external_directory` 审批、改 worktree 内文件不触发）。
- **配置/MCP/指令边界**（遵守 AGENTS.md “no worktree config” 与 ADR-0002）：
  - 项目配置、agents、commands、项目 skills、MCP 声明仍从 `Workspace.Root` 解析（与现状一致）；fork/move 后 `session.Directory` 影响 pathjail SessionDir、shell 默认 cwd、相对路径、读写路径、snapshot/changes、新 PTY（带 `sessionID`）、新后台 job cwd、会话级 `AGENTS.md` 预加载与懒加载（已在 `instruction.go` 实现：root 外会话只预载 session dir 的 `AGENTS.md`）。
  - **已知限制写明**：stdio MCP 进程的工作目录与连接池仍是 `Workspace.Root` 级别，worktree 会话调用 MCP 工具时 MCP 服务看到的目录是主 checkout（不像 ZCode 按 cwd 分池）。在会话工具说明或文档中注明，后续若用户要求 MCP 也隔离再单独立项（改动 `contextsnapshot`/`mcp.Manager` 池键较大）。
  - 项目持久记忆与 saved permission rules 按 `WorkspaceID` 自动共享（已实现，无需映射 resolver）；worktree 内的 `AGENTS.md` 来自所选分支 checkout（符合分支差异预期）。
- **远端/relay/移动**：一切 git 与路径操作都在目标 `artemisd` 所在机器执行，客户端绝不把本地路径当 server 路径传（遵守 ADR-0011）；跨 workspace 移动 worktree 归属禁止（`workspace_mismatch`）。

### 7.7 客户端 UI 与工程落点（遵循 DESIGN.md 与 designlint）

遵循仓库规则：动手前先从选定参考/现有组件提取 measured spec 表、复用 `internal/clientui` 共享控件（设置页用 `SettingsSplit` / `SettingsField` / `SettingsSection` 与 `layout.go` 常量）、所有用户可见文案走 `msg()` 并同步 `internal/clienttext/locales/en.json` 与 `zh-Hans.json`（以及移动端 catalog 校验 `make test-i18n`）、通过 `make designlint` 和渲染帧 audit fixtures。

**桌面端 `internal/ui`（按 ZCode 三入口）**：

1. **Draft composer 头部 worktree 控件**（接在 `internal/ui/draft.go` / composer 构建处）：
   - worktree 开关胶囊（右侧对齐，高度对齐相邻胶囊，每草稿默认关，存于 `draft` 内存结构不持久化）；开启时显示起点分支胶囊（显示分支名，下拉：当前 HEAD、本地分支、远端分支各最多 30 条 + 底部说明文案 + `.worktreeinclude` 清单提示）。
   - 非 Git workspace、loose task 草稿、server 无 `worktrees` capability 时隐藏。勾选 worktree 的草稿在发送前不预建 session（Artemis 现状 `sendDraft` 本就是发送时才 `CreateSession`，天然契合，无需改动预热逻辑）。
2. **发送与创建视图**：
   - 点发送（worktree 勾选态）→ 调 `POST /api/v1/worktree-creations` → 主区显示创建视图：用户消息气泡（本地取自草稿文本/附件预览）+ 进度卡（标题、可展开等宽 git 输出卡），侧栏在项目下显示 `正在创建 worktree…` 临时行（图标 spinner，失败变错误图标）。
   - 会话创建成功后：客户端导航/聚焦到新 `sessionID`（仍在原 Workspace 下），保留创建视图覆盖直至该 session 首次 sync 拉到时间线第一轮（防闪空），随后撤下覆盖层；第一条历史项即持久的“已创建 worktree”可展开标记卡片。
   - 失败卡片：按结构化 `code` 显示本地化错误 + detail + 可展开输出；按钮 `重试`、`不使用 worktree`（仅 new-task；unborn HEAD 时额外显示主按钮 `创建空提交并继续`）、`放弃`（恢复草稿文本）。
3. **消息动作栏分叉菜单**：
   - 给符合条件的已完成 assistant 消息加 `分叉` 入口（当前 Artemis UI 没有 fork 菜单，这次一并建立）：默认两项 `在当前目录分叉`（父在 worktree 时文案 `在当前 worktree 中分叉`）与 `在新 worktree 中分叉`（副标题 `带上未提交的改动`）；server 不支持/非 Git/目录失效时仅保留普通分叉或禁用 worktree 项并注明原因。
4. **会话行与头部标识、按 cwd 的面板**：
   - 侧栏会话行：`worktree_root != ""` 时在右侧元信息区显示小号分支/git 图标（无障碍 label 标明 worktree），tooltip/详情显示 `<项目名> · <worktree名>`；hover 卡片（若现有）显示目录/分支。
   - 会话头部显示 worktree 分支/目录胶囊或图标（按现有头部结构复用胶囊组件）。
   - **工作区文件面板**（`internal/ui/sidepane.go` 的 `openPaneFiles` 与移动端 `panel_file.go`）：现状固定读 `Workspace.Root`（`internal/daemon/files.go` 的 `filesJail(workspace.Root)`）。对 worktree 会话，文件面板必须浏览**会话执行目录**：给 workspace files API 增加可选 `sessionID` 参数（server 端取 `session.Directory` 构造 `filesJail`，保持 jail 不逃逸）或在会话上下文打开文件面板时传 `sessionID`；文件预览同理按该 session 的 cwd jail 解析。既有 changes/diff 已经走 `session` snapshot，确认其基线在会话生命周期内一致。

**设置 › `Worktrees` 页**：

- 在 `internal/clientui/settings_nav.go` 的 `dataAndStats` 分组中（紧跟 `workspaces`）加入 `"worktrees"` 分类，图标选 `FolderGit2` 对应 SVG（若无现成则按现有 `internal/clientui/icons` 风格补一个一致的 24×24 stroke SVG），桌面设置左侧导航与设置路由支持；移动端的分类列表若共享 `SettingsCategories()`，需按 §13 问题 2 决定是否过滤移动端显示。
- 项目右键菜单加 `Worktrees` 项，打开该设置页并预选该项目过滤。
- 页面组件（桌面）：顶部 `[全部项目 ▾]` 过滤 + `刷新` 按钮；合计行 `N 个 · 约 X MB`；按项目分组的 `SettingsSection` 卡片行；每行显示标题/状态 badge/分支与 commit subject/创建与修改时间/测算中的占用大小，操作 `打开任务`（多会话弹菜单）/ `复制路径` / `更多` / `删除` 或 `移除记录`。
- 删除确认弹窗文案与状态分支严格参照 §4.2（适配 Artemis “会话”术语）；确认后行进入 `删除中` 异步删除，失败行内显示 `删除失败` 和原因可重试。
- 刷新机制：`clientcore` 新增 `Worktrees` 轻量缓存或 stamp（`WorktreesStamp`）+ 每页 `FetchGate` 单飞；收到 worktree 生命周期/创建记录事件时 bump stamp 并重读列表（保留已算出的 `usage` map）；占用空间用单 goroutine 串行逐个请求 `usage`（页面关闭即取消 context），不缓存到服务端。

**移动端 `internal/mobileui`**：

- 默认方案（对齐 ZCode，§13 问题 2 选项 A）：不显示 draft worktree 勾选、不显示设置 › Worktrees 分区与项目菜单 Worktrees 项；但已有 worktree 会话正常在会话列表显示 worktree 图标、正常打开/对话/看“已创建 worktree”历史标记（若关联会话已被删目录变只读，composer 同样显示只读提示并禁发送）。
- 若拍板选项 B（手机也开放创建/管理），复用同一 `clientcore`/`clientkit` API，移动端在 draft 头部加开关/分支选择、workspace 长按或设置页提供 Worktrees 管理入口（遵守移动端 sheet/路由模式与 `FetchGate`）。

### 7.8 SDK、`clientkit` 与协议生成

- 所有 wire 变更先改 `api/openapi.yaml` 再跑 `make gen`（禁手改 `protocol/oas_*.go`），并同步手写 `protocol/event.go`（新事件类型、版本常量、decoder switch）。
- `sdk/` 补齐新增端点与可选 fork body（保持旧 `ForkSession(ctx, id)` 签名兼容——可用变参 option 或新增 `ForkSessionAt` 方法，遵循 ADR-0008 `sdk` 稳定性承诺）；`clientkit` 补 `Create/List/Delete Worktree`、creation 编排与 inventory/usage 方法。
- `sdk/server` 增加端到端生命周期测试；更新 `docs/sdk/README.md` 的 Worktrees 一节以反映新能力（不破坏已有 `CreateWorktree/MoveSession/DeleteWorktree` 示例）。

---

## 8. 数据迁移与兼容设计

新增一个 SQLite migration（编号取实现时 `migrations/` 下一个序号，迁移前自动 `VACUUM INTO` 备份遵循 GLOSSARY 既有机制）：

1. `sessions` 新增 `worktree_root TEXT`（默认 NULL，旧行全 NULL 表示非 worktree 会话）；建部分索引 `sessions_by_worktree_root ON sessions(worktree_root) WHERE worktree_root IS NOT NULL`。
2. 放开 `worktrees_one_session` 唯一索引（若保留“在当前 worktree 分叉共用目录”则 DROP 该唯一索引，改为普通索引）；`worktrees.session_id` 保留兼容读写或逐步只读，不作为占用判定的唯一依据。
3. `worktrees` 可补 `rel_cwd TEXT NOT NULL DEFAULT ''`（Workspace.Root 相对仓库 toplevel 的映射子目录，供 cwd 计算与审计；也可由 `Worktree` 和 workspace root 实时计算，存列更稳）与 `head`/`base_ref` 已有列复用。若用户选择 detached HEAD（`branch = ''`），需重建 `worktrees` 表把 `UNIQUE(workspace_id, branch)` 改掉（否则同 workspace 第二个 detached worktree 撞 `branch=''` 唯一约束）；选私有分支方案则无需动该约束。
4. 事件溯源兼容：
   - `session.created` / `session.forked` 已含 `Directory`，新事件 `worktree.session.created` 注册 `EventVersion1` 并加入合法事件列表；旧历史回放/Projection check 遇到新事件能正确解码（注意 `projection rebuild` 与 `export/import` 的事件白名单、`fork` 的 `remapForkEvent` 都要登记新事件）。
   - `protocol/event.go` 的事件校验与 OpenAPI event schema（如有枚举）同步更新，`make gen` 检查无漂移。
5. 启动 Reconcile 改造（`internal/worktree/reconcile.go`）：
   - 不再只 log：对 `state='creating'` 或 `'removing'` 的中断行，结合磁盘与 `git worktree list` 判定为可恢复残留（确保对应目录能出现在 Inventory 里、状态标为可删除/未完成，并解除 Artemis 的 `git worktree lock` 锁以便删除），**绝不自动强删有改动的目录**；
   - 对不在 DB 但在 `<state>/worktrees` 下的遗留目录/失去 workspace 的孤儿也能通过 Inventory 磁盘扫描列出（解决 `DeleteWorkspace` cascade 后不可见问题）；
   - 对纯空目录残留（`~/.zcode/worktrees` 那类只有外层空文件夹的情况）可在 Inventory 显示或安全忽略，推荐能扫描列出并提供一键删除空目录（空目录无文件，无数据丢失风险）。

---

## 9. ZCode vs Artemis 底层逐项速查表

| 项 | ZCode | Artemis 现有底层 | 本次建议 |
| --- | --- | --- | --- |
| 受管根 | `~/.zcode/worktrees`（或 `ZCODE_DATA_BASE_DIR`） | `<state.Dir>/worktrees`（0700） | 保留 `<state.Dir>/worktrees` |
| 二级目录 | `<4hex bucket>/<repoBasename>` | `<wsID前8位>/<slug>` | 保留 Artemis 两级目录（有 DB 主事实源，且复用路径根校验）；UI 显示 `<项目名> · <name>` |
| 初始 ref | detached HEAD，用户后建分支 | 私有分支 `artemis/<slug>` | **§13 问题 3 拍板**（推荐私有分支） |
| `worktree add` | `git worktree add --detach <path> <sha>`（执行仓库 hooks，10min 超时） | `--no-checkout` + `read-tree` + `checkout-index`（不执行 hooks/filters，lock） | **保留 Artemis 硬化与 lock**，补 10min 超时与流式输出回调 |
| 起点候选 | HEAD + 本地分支 + 远端分支（去 `/HEAD`），各显示前 30，不 fetch | 只有 `base` 字符串 API，无分支列表 API | 新增 `worktree-refs` 只读接口 + 下拉选择器 |
| unborn HEAD | 用户确认后 CAS `commit-tree` 空提交（回退身份 `ZCode <...>`） | `resolveBase("HEAD")` 直接 `invalid_base` 失败 | 对齐 ZCode 增加 `unborn-head` + 用户点击 `initializeBranch` 空提交（身份回退名用 `Artemis <artemis@users.invalid>`） |
| `.worktreeinclude` | gitignore 语法 ∩ check-ignore；跳 symlink；CoW+EXCL；并发 16 | 自定义 glob；跟随内部 symlink；非 ignore 检查 | **对齐 ZCode 过滤语义与跳 symlink**，写盘用 `os.Root` + `O_EXCL` 保安全，UI 展示清单 |
| 关联模型 | `tasks.worktree_root` 1:N，同目录 fork 共享 | `worktrees.session_id` 1:1 + `sessions.directory` | 新增 `sessions.worktree_root`（无 FK）支持 1:N |
| cwd 固定性 | 创建后固定，不迁移 | `MoveSession` 可迁移并支持 move control | worktree UI 不提供跨目录迁移（保留 SDK 旧 API），规避 snapshot 跨 repo 基线风险 |
| 删除占用 | 允许删空闲关联任务目录，任务只读 | 有绑定/同目录 session 一律 409 | **§13 问题 4 拍板**（推荐对齐 ZCode + 显式只读模型） |
| 删除并发 | 内存租约 + `releaseUnderDirectory` + 按源仓库排队 | 事务内 `BeginWorktreeRemoval` 改 removing | 事务 + 内存租约双保险，补 move control/PTY/job 检查与确认会话集校验 |
| 孤儿/残留 | 扫描 + git list 合并，状态齐全 | Reconcile 只 log，cascade 后孤儿不可见 | Inventory 聚合 DB ∪ 磁盘 ∪ git list，支持 prune/清残留 |
| 持久历史标记 | CLI timeline part `worktree_creation` | 无 | session 持久事件 `worktree.session.created` → timeline marker（不进模型上下文） |

---

## 10. 实施阶段划分与测试/验收计划（认可后执行）

建议分四个可独立验证的 PR 级阶段串行落地（同一 main 工作流，不开分支，除非用户要求）：

- **阶段 1：底层修正与协议/事件基础**
  - 修 `pathjail` 外部 worktree 会话的主 checkout 默认信任根；补 `sessions.worktree_root` migration、放开 1:1 唯一索引；修 `validateWorktreeTarget`/`BeginWorktreeRemoval` 的目录/绑定/pending move control 一致性；`Reconcile` 与 Inventory 聚合磁盘/git/DB；`internal/worktree` 支持 monorepo `relCwd`、超时、10min add/5min remove、流式 output 回调、对齐 gitignore 语义的 `.worktreeinclude`（跳 symlink、`os.Root` 不覆盖、并发上限）与 unborn HEAD 空提交。
  - OpenAPI + `make gen`、新 session 事件与全局 worktree 事件、`protocol` 解码、`clientkit` 写方法与列表方法、`clientcore` stamp/事件归约、`sdk` 补齐与文档。
- **阶段 2：创建编排、fork 边界与生命周期服务端闭环**
  - Server `worktree-creations` 编排（new-task / fork-to-worktree）、创建记录内存表 + 32 KiB output、失败 `retry / without-worktree / dismiss`（含 unborn HEAD `initializeBranch`）、幂等 `clientRequestID`；`createSessionAt` 与 `ForkSessionAt`（按消息边界、目录直接落库）；`worktree.session.created` 持久事件（不进模型上下文）；fork 改动携带（staged/unstaged/untracked）。
  - 异步删除 + 租约 + 拒绝 prompt/move/fork 并发 + PTY/job 检查 + `confirmedSessionIDs` + 后台按源仓库队列；目录失效只读（若选定）与 `CreatePrompt` 409 `directory_unavailable`。
  - 测试：`internal/worktree`、`internal/state`、`internal/daemon`、`sdk/server` 真实 git 集成测试（全部带 `ConfigHome`/`Home` 隔离 TempDir、`t.Parallel()`、不变量注释）。
- **阶段 3：桌面三入口 UI 与持久标记**
  - draft composer worktree 开关 + 起点分支下拉 + `.worktreeinclude` 清单展示；发送创建视图 + 侧栏创建中行 + 失败三按钮 + handoff 防闪空；assistant 消息分叉菜单；持久“已创建 worktree”可展开卡片（不进气泡、不进模型上下文）；侧栏/头部 worktree 标识；文件面板按 session cwd；设置 › `Worktrees` 页（分组/筛选/状态/逐个体积测算/打开任务/删除确认/异步删除/prune）；项目菜单 `Worktrees` 跳转预选。
  - `clientcore`/`clientui`/`ui` 按 `FetchGate` + stamp 刷新、事件驱动不轮询；en/zh-Hans catalog 同步；`DESIGN.md` 与 measured spec 表先行，`make designlint`、渲染帧 audit fixtures、行为 `ui.Tester` 聚焦测试。
- **阶段 4：移动端对齐、回归与门禁**
  - 按 §13 问题 2 的选择落地移动端隐藏/显示与只读会话支持（mobileui 行为测试）；如选了 fork 普通分叉也补全 `ForkSessionAt` 兼容。
  - 快照跨边界回归（若新 worktree 会话无跨目录 move，验证其首轮 snapshot 与 changes 正常）；多客户端并发（两个 client 同时看 inventory/删除/创建，事件同步一致）；重启恢复（creating/removing 中断可清理，创建记录不残留卡死）。
  - 门禁前检查系统负载（低于 30% 再跑）；跑 `make test-i18n`、`make designlint`、`make gen-check`、`make lint`、`make test` 或 `make check`（全部门禁测试保留，不删测试提速）。

测试必须覆盖的关键区分性场景（不只测 happy path）：
1. 勾选 worktree 选非当前分支 B 发送 → 新 session.Directory 在新 worktree、HEAD 起点为 B 的 commit，而主 checkout 当前分支和工作区未提交文件**完全未变**。
2. fork 父 cwd 有 staged + unstaged + untracked + ignored 混合文件 → 新 worktree 中 staged 仍在 index（`git diff --cached` 非空）、unstaged 在工作区、untracked 存在、`.worktreeinclude` 内 ignored 文件从主 checkout 拷来（父在另一 worktree 时也从主 checkout 拷）；父目录 git status 前后字节一致；symlink 不被复制。
3. `.worktreeinclude` 同时列了非 ignored 文件（如已 tracked 文件或普通未忽略文件）→ 不被拷入；`.env` 列了且在 `.gitignore` 中 → 拷入且 UI 在创建前展示了清单条目。
4. 恶意 `.git/config` 配 post-checkout hook / filter smudge / fsmonitor 写 marker 文件 → 创建 worktree 后 marker 不存在。
5. worktree 会话 `write`/`edit` 主 checkout `Workspace.Root` 下的文件 → 触发 `external_directory` 权限门而非默认可写；写 worktree 内文件不触发。
6. 删除确认期间另一个客户端 fork 出一个同目录新会话（未在 `confirmedSessionIDs` 中）→ 删除被拒绝且目录不删；删除进行中向该 worktree 发 prompt 或 move 入该 worktree → 409 `worktree_removing`。
7. 删除后（若选只读方案）关联会话：历史能读、改名/删除正常、`CreatePrompt` 返回 409 `directory_unavailable`、工具不会以 `internal_error` 崩；非 worktree 会话完全不受影响。
8. 删除 Workspace 后遗留 worktree 目录 → 仍在 Inventory 中（归“未关联项目”或可按项目归属）且能删除干净；`creating` 行中途杀进程模拟崩溃 → 重启 Reconcile 后能在设置页清理，不永久卡 `creating`。

---

## 11. 版本一致性核对记录（v4.2.0 checkout vs 安装版 4.2.4）

- `$LIVE/app.asar` 内 `/out/metadata/build-meta.json`：`appVersion=4.2.4`、`buildCommitId=2a504669`、`buildTime=2026-12-29T13:10:25.546Z`；`$LIVE/glm/zcode.cjs` 是 CLI bundle（不含 Host/renderer 主逻辑，所以只在其中查 `draftWorktree` 会误判功能不存在——**Host 在 `app.asar` 的 `/out/host/index.js`，renderer 在 `/out/renderer/assets/`**）。
- 对 `app.asar` 做全字节 marker 扫描 + 定点切片比对：
  - Host bundle 含 `createManagedWorktreeServices`、`createGitWorktreeRepo`、`createWorktreeInventory`、`createWorktreeRemovalGate`、`createManagedWorktreeRouter` 等全部函数名；常量 `10*6e4`、`5*6e4`、`64`、`32*1024*1024`、`COPYFILE_EXCL|COPYFILE_FICLONE`、`.worktreeinclude`、`.zcode-carry-staged.patch`、`[".zcode","worktrees"]` 与 checkout 一致；抽取 `checkWorktreeRemoval`、创建/删除/扫描/router 代码段逐行比对，调用顺序与分支一致。
  - Renderer bundle 含 `draftWorktree`、`worktreeHandoff`、`composer-worktree-toggle`、`worktree-creation-card`、`managed-worktree-row` 等 testid；`git.managedWorktree.*` 键集 **73 个**与 checkout `en-US.ts`/`zh-CN.ts` 完全相同，文案逐字一致；实测 `WorktreeToggle` 类名字符串与 `WorktreeBranchPicker` 结构一致；`startDraft` 重置 `draftWorktree`、首发 slash 拒绝逻辑均一致。
  - 握手 `server-info` schema 含 `capabilities.managedWorktrees: literal(true).optional()`；未发现任何 `ZCODE_WORKTREE*` 环境变量开关或新功能 flag。
- 结论：本文 §1–§5 描述的 ZCode 行为就是用户本机 ZCode 4.2.4 当前的行为。

---

## 12. 调研中替 Artemis 主动做掉的技术决策及理由（不需要用户操心技术细节）

1. **编排放常驻 `artemisd` 而非窗口进程**：消除 ZCode 的“关窗丢首条消息”“跨进程 `commands/query` 确认会话是否已建”问题；Server 重启中断由既有 DB `creating/removing` 行 + 改进 Reconcile 落到设置页可清理状态。
2. **历史标记用持久 session 事件而非伪造 user message**：`worktree.session.created` 进 event log 与 client timeline marker，不进 `messages`、不进模型上下文，天然支持重启、导出、fork 事件重放与移动端同步。
3. **worktree 会话 cwd 创建后固定，新 UI 不做 root↔worktree 迁移**：对齐 ZCode，避免 `SessionChanges` 旧 snapshot tree ID 在新目录 shadow object DB 缺失的已识别风险；SDK 既有 `MoveSession` 不破坏兼容，但补 pending move 与删除竞态防护。
4. **保留 hardened git、`<state>/worktrees` 根、`git worktree lock` 与不执行 hooks**：遵守 WS-6/WS-7、ADR-0014 与威胁模型测试；不以“对齐 ZCode”为由执行仓库 hook。
5. **`.worktreeinclude` 改成 gitignore/check-ignore 语义、跳过 symlink、UI 展示清单**：既对齐 ZCode 防拷错文件，又还清 Artemis WS-6 “清单须在 UI 展示”的欠账并提升 symlink 安全性。
6. **项目配置/MCP/项目 skills 仍按 `Workspace.Root`**：遵守 AGENTS.md `no worktree config` 与 ADR-0002 tighten-only 规则；代价是 stdio MCP cwd 仍在主 checkout（明确写为已知限制）。权限规则与 project memory 因按 WorkspaceID 存储天然跨 worktree 共享，与 ZCode 目标一致。
7. **worktree 会话的主 checkout 不再默认免询问可写**：修 `pathjail` `RootWorkspace` 默认加入逻辑，外部 worktree 会话对主 checkout 的文件操作走 `external_directory` 权限规则；同时更新 GLOSSARY。
8. **不照搬 ZCode 首条 slash 一刀切拒绝（技术实现细节）**：ZCode 拒绝是因为 CLI `createSession.firstInput` 协议在 worktree 建好前就要封装首输入；Artemis 在 server 端建好 worktree 与 cwd 正确的 session 后再走既有命令展开/`SendPrompt`，slash 展开 shell cwd 自然在 worktree 内，因此 Artemis 可以支持带 worktree 的首条 slash（命令/skill 定义来源仍是 Workspace.Root，与 ZCode 发送前可见范围一致）。如实现中发现 Artemis draft slash 展开依赖预建 session 的边界，再退回拒绝并给出明确提示。
9. **孤儿治理不依赖外键**：`sessions.worktree_root` 用无 FK 普通列（目录删后保留归属事实供只读与反查）；Inventory 不依赖 `worktrees` 表单独存活，聚合磁盘扫描解决 Workspace 删除 cascade 后孤儿目录永久泄漏的问题。
10. **保留分支不随 worktree 删除**：`git worktree remove` 不删分支，Artemis 也从不主动 `branch -D`，避免删目录丢提交。

---

## 13. 三轮用户拍板记录（2027-01-01）

- **第一轮**：① 首期范围自定义：“做Worktree的功能，不要在设置项里面添加相关管理页面。” ② 手机边界：“手机也开放创建和管理”（后续收敛为手机开放新建 worktree，不做任何列表管理页）。③ 初始分支：“严格对齐 ZCode detached HEAD”（游离 HEAD、不预建分支；提交分支由会话内/模型执行 `git switch -c` 等 git 命令创建，本期不另做会话内 Git 分支切换器 UI）。④ 删除后会话：“确认后删除，任务留作只读”（后续收敛为任何原因导致目录消失后关联会话保留并只读）。
- **第二轮**：① 管理位置自定义：“哎，不让用户查看。用户想要管理的话，让Agent自己去管理。Agent可以通过Git命令行工具去管理。” —— 桌面与手机均不做 worktree 列表查看器/管理页/管理弹窗/侧栏管理分组。② fork 当时选了完整分叉菜单（**已被第三轮推翻，作废**）。
- **第三轮**（原话）：
  1. **“你不要考虑兼容旧SDK了，旧SDK都没用到的地方，你就按照当前思路重新写SDK，好吗？”**
  2. **“还有，Fork功能也不做，也不要做Fork功能。”**
  —— 最终结论：不做任何 fork 扩展或 fork UI；worktree 相关 SDK 按新模型彻底重写、统一 detached，不背旧私有分支 / MoveSession 兼容包袱。

---

## 14. 最终定稿规格（2027-01-01 三轮拍板后收口，实现与验收唯一依据）

### 14.1 一句话范围

Artemis 只为会话增加**“在新 Git worktree 中隔离新建会话”**的能力（桌面 `internal/ui` 与手机 `internal/mobileui` 都有）：新建草稿勾选 `worktree` 并选起点分支，服务端在常驻 `artemisd` 内以 **detached HEAD** 创建干净 worktree（按 `.worktreeinclude` 拷贝忽略的本地文件）并以该目录直接建会话、发送首条消息；会话历史首项带一个持久的“已创建 worktree”可展开标记。建成后**不对用户提供任何 worktree 列表查看器或管理界面**；后续清理由用户让 Agent 用普通 `git` 命令完成。worktree 目录一旦被删，关联会话保留历史并进入明确只读。**既有 Fork 功能代码也从根上删除**（仅保留历史 `session.forked` 事件的只读解码与投影回放，保证升级前已存在的数据库事件流和导出包仍能读取/导入）。

### 14.2 做什么（范围白名单）

1. **新建会话草稿的 worktree 开关与起点分支（桌面 + 手机）**
   - 草稿头部/工具区显示 `worktree` 开关胶囊（右侧对齐、高度对齐相邻胶囊、tooltip 说明；**每个新草稿默认关、不记忆上次选择**，存在该草稿的客户端内存状态中，不落盘）。
   - 勾选后出现起点分支胶囊 + 下拉：选项依次为 `当前 HEAD（<分支名，或 detached · <短sha7位>>）`、本地分支、远端分支（剔除 `<remote>/HEAD`），本地与远端各最多展示前 **30** 条；底部固定说明“新 worktree 将从所选分支创建，不切换本地分支。未提交的改动不会带入”。**绝不执行 `git fetch`，绝不切换主 checkout 分支**；取消勾选即回到普通草稿。
   - 可用条件：Server `/meta` 声明 `"worktrees"` capability、草稿属于非 loose 的项目 Workspace、`Workspace.Root` 是 Git 仓库。非 Git、loose 任务或未声明 capability 时入口**隐藏**（服务端不支持提示仅用于竞态兜底）。
   - 选中起点分支只写入草稿内存状态（`selectedRef`：`""` 表示当前 HEAD，非空为分支/ref 名），不建 session、不预热会话。
   - `.worktreeinclude` 提示（补齐威胁模型 WS-6“清单在 UI 展示”，**只显示仓库 pattern，不显示任何 worktree 列表**）：当存在 `.worktreeinclude` 且有匹配项时，在分支下拉底部展示“将按 `.worktreeinclude` 拷贝被忽略文件：`<pattern…>`”。
2. **发送后的服务端编排与创建进度（桌面 + 手机）**
   - 勾选 worktree 的草稿点发送：不走旧的“先 `CreateSession`（root）再 `MoveSession`”，而是调用服务端创建编排接口；客户端立即展示创建视图（本地草稿首条用户气泡预览 + “正在创建 worktree”进度卡，git/阶段输出可展开，等宽字体），侧栏在该项目下显示临时“正在创建 worktree…”行（来自服务端创建记录，断线/刷新后仍可见）。
   - 服务端 `artemisd` 在进程内编排：
     1. 解析 `baseRef`（空则 `HEAD`）为 commit SHA（hardened `rev-parse --verify --quiet --end-of-options <ref>^{commit}`）；若非 HEAD 且解析失败返回 `invalid_base`；若 `baseRef` 为 HEAD 且仓库无 commit → `unborn-head`。
     2. 计算 `Workspace.Root` 相对 git toplevel 的 `relCwd`；非空时用 `git cat-file -t <sha>:<relCwd>` 验证该子目录在起点 commit 存在，否则报 `start-ref-missing-subdir`。
     3. 在受管根 `<stateDir>/worktrees/<wsComponent>/`（0700，且不在 Workspace.Root 内）下分配随机 **4 位小写 hex** slug 目录（非递归 mkdir/查 `os.Lstat` 冲突重试最多 **64** 次）；调 hardened detached 创建填充（见 14.4）。
     4. 按新语义拷贝 `.worktreeinclude` 的匹配忽略文件（从**主 checkout** 根拷，只读忽略语义、跳 symlink、`O_EXCL` 不覆盖）。
     5. 写一行 `worktrees` 元数据行（state `creating` → 全部成功后 `ready`；`branch` 存 `""` 表示游离，`base_ref` 存解析后的 SHA），通过内部 `createSessionAt(ctx, workspaceID, cwdInWorktree, worktreeRoot, title)` 直接追加一条 `session.created`（`Directory` 一次写对为目标 worktree 内目录，另带 `worktreeRoot` 投影到 `sessions.worktree_root`），**不经过主目录过渡，不写 `session.moved` / location notice**。若会话模型/Agent 默认选择逻辑依赖 `Workspace` 的默认模型对，沿用现有 `CreateSession` 的种子逻辑（实现时把 `CreateSession` 与 `createSessionAt` 收敛到同一个私有 helper，保证 model/agent 字段与现有新建会话一致）。
     6. 在 session 事件流中追加持久事件 `worktree.session.created`（记录 worktree 路径、短 SHA、起点 ref、输出尾部、拷贝文件数等）。
     7. 提交首条用户 prompt（复用与 HTTP `CreatePrompt` 相同的内部准入函数，确保命令展开、附件、模型覆盖、权限与正常首发完全一致——**session 已建好后才展开 slash，因此支持首条 slash，展开 shell cwd 就在 worktree 内**）。若命令预展开在草稿阶段无法脱离 session 完成，则在服务端 `createSessionAt` 之后按 session 走既有 `CreatePrompt` 逻辑即可（无需限制 slash）。
   - 创建记录与进度同步：
     - Server 内存维护 `WorktreeCreation` 记录（字段：`id, workspaceID, phase("creating"|"starting-session"|"failed"), ref, worktreeID, worktreePath, sessionID?, output, error?: {code, detail}, promptSummary, createdAt`；`output` 只保留末尾 **32 KiB**），按 `clientRequestID` 做幂等登记（同一 `clientRequestID` 并发/重复请求复用同一条记录，绝不建第二个 worktree/session）。
     - 通过 server feed 事件实时广播创建记录变更（所有连到该 server 的桌面与手机客户端都能收到）；创建会话成功并提交首条 prompt 后记录从活跃列表移除（客户端收到含 `sessionID` 的完成信号后切到新 session）。**编排在常驻 `artemisd` 内，客户端关窗/杀 App 不会中断创建或丢失首条消息**，因此不需要 ZCode 的窗口退出确认。
     - 客户端切换时保留进度视图直到新 session 首次 sync 拉到时间线第一轮再撤下（不用超时硬切，防闪空白）。
   - 失败视图（结构化错误码本地化文案 + detail + 可展开输出）提供三个操作（本期只有 new-task，全部适用）：
     - **`重试`**：
       - 若 worktree 已建好（`sessionID` 为空、失败发生在建 session 阶段）→ 复用已 ready 的 worktree 只补建 session 并发送首条 prompt；
       - 若 `sessionID` 已存在（说明 session 已落库，只是首条 prompt 提交失败）→ **不新建 session**，直接对既有 session 补发首条 prompt（Server 本地查 inbox 是否已有对应项防重复）；
       - 若 worktree 阶段失败 → 清理本次半成品残留后重新创建。
     - **`不使用 worktree`**：Server 先查本地 DB——若本次 session 已经存在且有效，直接返回该 session 让客户端打开（不删它正在用的目录）；否则清理本次 worktree，在 `Workspace.Root` 正常建 session 并发送同一条首条 prompt，创建记录切到主目录模式后结束。
     - **`放弃`**：Server 确认本次未产生已启动的有效 session（已产生则不删目录、直接返回既有 session 或提示）→ 清理本次残留 worktree 与元数据行 → 删除创建记录 → 客户端把草稿正文（及草稿附件引用/模型等草稿态）恢复到该项目的 draft 中。
   - **零提交仓库（unborn HEAD）**：失败码 `unborn-head` 时卡片额外显示主按钮 **`创建空提交并继续`**：仅用户点击后执行 `git mktree` 造空 tree → `git -c user.useConfigOnly=true var GIT_AUTHOR_IDENT` / `GIT_COMMITTER_IDENT` 探测各自身份，缺失的角色仅在该子进程 env 补 `Artemis` / `artemis@users.invalid`（不写仓库或全局 git config）→ `git commit-tree -m "Initial commit"` → `git update-ref -m "Initial commit" <未出生分支ref> <sha> ""`（CAS 空旧值，绝不覆盖并发真实首次提交；**暂存区内容不会进这个空 commit**），随后继续本次 worktree 与首发流程。
3. **会话位置标识（轻量，非管理列表）**
   - 侧栏/会话列表仍在原 Workspace 下展示该会话（WorkspaceID 不变）；`session.worktree_root != ""` 时在会话行右侧元信息区显示一个小号 git/branch 图标（含无障碍 label，**不带文字、不带删除按钮**）。
   - 持久“已创建 worktree”历史卡片（服务端持久 session 事件 `worktree.session.created` → `clientcore` 归约为按 seq 排序的 timeline marker → 渲染成可展开卡片，与普通用户气泡样式区分）：显示游离短 SHA、起点 ref、worktree 路径（或名称）、拷贝文件统计、可折叠输出；**不写 `messages` 表、不进模型上下文**，桌面、手机、重启回放、导出导入一致可见。
   - **设置页完全不动**：`internal/clientui/settings_nav.go` 的 `SettingsGroups` 不新增分类，桌面与手机设置页都不出现任何 worktree 页面/分区/入口；项目菜单也不加 Worktrees 管理项（`settings.workspaces.summary` 里原有的 `Worktrees {n}` 计数文本维持原样，不删不改）。

### 14.3 明确不做（硬边界）

- **Fork 从根删除（用户第三轮补充：“把现有Fork代码相关的实现也删掉。从根源就不要去实现Fork。”）**：删除现有 fork 的创建与调用链，具体清单见 §14.8 第 4 条；不写任何 `git diff`/`git apply` 携带改动的逻辑；不留隐藏 fork 入口。唯一保留的是历史 `session.forked` 持久事件的解码/投影回放与导入识别（否则老用户 state DB 或导出包里已有的 `session.forked` 起源事件会在回放/rebuild/import 时报 unknown event）。
- **不做任何用户可见的 worktree 列表查看/管理功能**：不做设置页分区、不做管理弹窗、不做侧栏 worktree 分组树、不做“选择已有 worktree”下拉（起点下拉只列 Git 分支 ref，不列 worktree）、不做删除 worktree 的按钮或确认弹窗、不做占用空间测算。原早期草稿里的 inventory 聚合接口与 `usage` 接口全部取消。既有底层 `GET /api/v1/worktrees` 作为内部/SDK 接口可保留或并入重写后的 SDK，但 UI 不调用它渲染列表。
- **不做模型专用 worktree 工具**：Agent 要新建分支、提交、清理 worktree 时直接使用现有 `bash` 工具执行 `git switch -c`、`git commit`、`git worktree list/remove/prune` 等普通 Git 命令，走现有 shell 权限门。
- **不做会话跨目录迁移入口**：新 UI 不提供把主目录会话移进 worktree 或反向移出的操作（cwd 创建后固定）。底层既有 `POST /sessions/{id}/move` 的旧 worktree 迁移路径可在重写中简化或只保留内部最小实现，但新 worktree 生命周期不依赖它。
- **不做**：setup/cleanup 脚本、`git submodule update --init`、磁盘残留 worktree 目录的自动清理、删除目录时连带删分支、为内部 git 开启仓库 hooks/filters。
- **不为旧 SDK 保留兼容层**（见 14.8）：不在 `sdk` 里同时维护“私有分支 CreateWorktree”与“detached CreateWorktree”两套语义，也不保留仅为旧私有分支迁移模型服务的包装。

### 14.4 Git 创建、`.worktreeinclude` 与硬化规则（精确值）

1. **detached worktree 创建**（重写 `internal/worktree` 的 `Create` 路径，不再新建 `artemis/<slug>` 分支）：
   - 命令序列（全部走 hardened `gitRunner`，不执行仓库 hooks/filters/fsmonitor/textconv）：
     1. 在源 checkout 执行 `git worktree add --no-checkout --detach -- <absPath> <commitSHA>`（超时 **10 分钟**，stderr/stdout 实时追加到 `output` 尾部缓冲）；
     2. 在新 worktree 目录执行 `git read-tree <commitSHA>`；
     3. 在新 worktree 目录执行 `git checkout-index -a`（不跑 smudge filter 由 hardened `filter.*.process/smudge` 配置保证）；
     4. `git worktree lock --reason "artemis:<rowID>" -- <path>`（保留 Artemis 的 lock 防外部 prune；删除前由管理/清理逻辑 unlock）；
     5. `.worktreeinclude` 拷贝；成功后 DB 行置 `ready`。
   - 失败回滚：任何一步失败，在 `context.WithoutCancel`（带 5 分钟超时）里 unlock + `git worktree remove --force`（若目录仍存在）+ 删残留目录兜底 + 删本次 DB 行；绝不动源 checkout 的工作区、index 和 refs（unborn 用户显式确认的空 commit 除外）。
   - `branch` 字段对新 worktree 统一写 `""`（表示游离），`base_ref` 写 commit SHA；`state` 仍为 `creating → ready`（失败时清行，或保留 `failed` 元数据不依赖 `state` 新枚举——**保持 `state` CHECK 三值不变**，失败信息存 Server 内存创建记录）。`Remove/Delete` 内部函数仍供“放弃 / 不使用 worktree / 重试清理 / DB 死行回收”调用：跳过目录不存在的情况直接清理元数据行。
2. **`.worktreeinclude` 语义重写**（替换 `internal/worktree/includes.go` 的 `filepath.Glob` 逻辑）：
   - 仅当**主 checkout 根**存在 `.worktreeinclude` 时执行（fork 已不做，来源永远是主 checkout）。
   - 候选用 `git ls-files --others --ignored --exclude-from=.worktreeinclude -z`（hardened env，`GIT_OPTIONAL_LOCKS=0` 不写用户 index，超时 2 分钟、输出上限 32 MiB，截断视为失败）；然后每 **100** 个路径跑 `git check-ignore -z -- <batch>` 过滤确认确实被忽略（exit 1 跳过该批，其它非 0 报错）。
   - 拒绝任何非相对路径/`..` 逃逸/含 `.git` 组件的解析结果（即使 git 返回了异常路径也防御性过滤）。
   - 只拷 `lstat` 为普通文件的项：**symlink 一律跳过不跟随**；目标相对路径任一已存在父目录是 symlink → 整个创建失败（`copy-failed`）；目标写入经 `os.Root.OpenFile`（`O_WRONLY|O_CREATE|O_EXCL`，防覆盖）并保持源文件 mode；并发上限 **16**（Go `errgroup`/信号量 worker pool）。任一非跳过类错误即整个创建失败并回滚刚建的 worktree。
3. **起点 refs 只读接口**：新增 `GET /api/v1/workspaces/{id}/worktree-refs`（受 `worktrees` capability 与正常鉴权保护）：
   - 返回 `{isGit: bool, head?: {sha: string, branch?: string}, localBranches: string[], remoteBranches: string[], includeEntries: string[]}`。
   - 实现：hardened `git rev-parse --is-inside-work-tree`（非 Git 返回 `isGit:false`，不报错弹窗）；`git rev-parse --verify --quiet HEAD`、`git symbolic-ref --quiet --short HEAD`、`git for-each-ref --format=%(refname) refs/heads refs/remotes`（剥前缀，跳过 `refs/remotes/*` 下以 `/HEAD` 结尾的符号引用）；`.worktreeinclude` 存在时返回清理后的 pattern 行数组供 UI 展示。不 fetch、不 checkout。

### 14.5 目录被删后的只读保护（无用户删除 UI，面向外部/Agent git 删除）

- `sessions` 新增普通列 `worktree_root TEXT NULL`（**不设外键**，存 worktree checkout 根路径）及部分索引 `WHERE worktree_root IS NOT NULL`。它只描述“这个会话的工作目录位于哪个 worktree 根下”，删除或回收 `worktrees` 元数据行时**绝不清空或置空 `sessions.worktree_root`**（删会话本身自然随 session 行消失）。
- **可用性判定**：当 `session.worktree_root` 非空且其对应 cwd 目录（`session.Directory`）在磁盘上已不存在（`os.Stat` 失败）时，该会话视为目录不可用。为避免列表热路径大量 stat，可对 `worktree_root` 非空的会话在 list 序列化时 `stat(worktree_root)` 根目录并做极短 TTL（如 2 秒）的内存缓存；单会话 sync/prompt 准入实时查。UI 不靠轮询，靠会话刷新/feed 重连/打开会话更新 `directoryAvailable`。
- **服务端硬门禁**：
  - `CreatePrompt`（以及所有会向 inbox 投递用户 prompt/steer 的入口）在 `session.worktree_root != ""` 且目标目录不存在时，返回 `409 directory_unavailable`（`工作目录已删除，会话为只读`），不写 inbox、不唤醒调度。
  - Runtime 的 `toolEnv` 仍然保持目录缺失返回错误的底线防御；有了准入拒绝，用户发消息不会再走到 `internal_error`。
- **UI 表现（桌面 + 手机）**：`directoryAvailable == false` 时 composer 替换/置灰为只读提示（`工作目录已删除，此会话仅可查看历史`）且发送按钮禁用；消息历史、“已创建 worktree”卡、复制目录/ID、重命名、删除会话照常可用。在 feed 重连、会话列表刷新、手动重进会话时刷新状态，不加定时轮询。

### 14.6 Agent 用 Git 命令管理 worktree 的配套与内部元数据自洁

- **权限**：Agent 在 `bash` 里运行 `git switch -c`、`git commit`、`git worktree remove` 等命令，完全走现有 shell 权限 gate 与扫描规则（ADR-0001/ADR-0014），无绕过特权，也不新增模型工具。
- **上下文提示**：worktree 会话的 system prompt 现有 `Working directory: <cwd>` 自然指向 worktree 内目录；在 `internal/instruction` 的工作目录段附近补充一句简短事实（仅当 `session.worktree_root != ""` 时）：当前目录是项目的独立 Git worktree（初始可能处于 detached HEAD），分支/提交请用普通 git 命令管理，注意与主 checkout `<Workspace.Root>` 区分。保持一两句，不泄露其它路径之外的敏感信息。
- **`worktrees` DB 元数据自洁（只动 DB，绝不动磁盘与分支）**：
  - Agent/外部 `git worktree remove` 直接删了磁盘目录时不会回调 Artemis API，因此 `worktrees` 表可能留下死行。Server 在启动 `Reconcile` 和每次 `Create` 前（加进程内 mutex 防并发）做一次轻量元数据对账：对 `path` 已不存在（`os.Lstat` 为 `IsNotExist`）、且对应源仓库 `git worktree list --porcelain` 中也无该路径（或仅剩 git 元数据可自行 prune）的行，只执行 `DeleteWorktreeRow` 删除 `worktrees` 表里的这条元数据行（有 `state='creating'/'removing'` 中断行且目录残缺的只解锁 stale lock，不自动删非空目录文件）。
  - 清理后 `prune` 只按既有 `worktree prune --expire 1.week.ago` 规则跑（不立即清别人刚产生的元数据）。
  - 新建时目标 slug 碰撞只以实时 `os.Lstat` 不存在 + 随机 4hex 重试为准，不被 DB 死行顶成 `-2`。代码与注释里不再以“fork 共用目录”作为保留多绑定的原因（`internal/state/worktree.go` 注释中提及 fork 的地方一并清理）。
  - `DeleteWorkspace` 仍不删磁盘 worktree 目录（沿用 ADR-0010/GLOSSARY）：级联删掉 `worktrees` 行后留下的是纯磁盘游离目录，不再有 UI 管理它，用户可让 Agent 用 git 命令清理。

### 14.7 路径隔离、配置边界与 Snapshot 边界（定稿）

- **修 `pathjail` 主 checkout 默认信任根**：修改 `internal/agent/tools.go` 构造 `pathjail.Options` 的逻辑（并给 `pathjail.Options` 增加明确开关，例如 `TrustWorkspaceRoot bool` 或等价语义，默认行为对非 worktree 会话不变）：当 `session.worktree_root != ""`（或 `session.Directory` 不在 `workspace.Root` 内）时，不把 `Workspace.Root` 加为免询问信任根。worktree 会话内对主 checkout 的 `read/write/edit/patch` 因此走 `external_directory` 权限判定（默认 ask 弹权限门），写 worktree 内路径走正常规则。同步修改 `GLOSSARY.md` 的 `Trusted root` 词条并补测试。
- **配置 / skills / MCP 边界**：项目配置、agents、commands、项目 skills、MCP 声明与 stdio MCP cwd 仍按 `Workspace.Root`（遵守 AGENTS.md `no worktree config` 与 ADR-0002 tighten-only）。**已知限制写入文档**：worktree 会话调用 stdio MCP 工具时 MCP 进程看到的目录是主 checkout，而非 worktree。`AGENTS.md` 按现有 `instruction.go` 规则（外部 worktree 会话预载它自己目录的 `AGENTS.md` 并以此为懒加载根）。项目持久记忆与 saved permission rules 按 `WorkspaceID` 自动共享，无需额外映射代码。
- **Snapshot**：worktree 会话从首轮 step 起就在自身 `session.Directory` 的 shadow repo 中 capture；无迁移 UI、fork 功能已彻底删除，因此天然不存在跨目录 shadow repo 基线引用问题。既有非 worktree 会话 snapshot/changes 逻辑完全不改。

### 14.8 SDK 全新重写与 OpenAPI/事件/迁移设计（不背旧兼容）

1. **`sdk/worktree.go` 全量按新模型重写**（用户明确不要求兼容旧 SDK）：
   - `CreateWorktree(ctx, req CreateWorktreeRequest)` 直接创建 **detached** worktree：`CreateWorktreeRequest` 精简为 `{WorkspaceID, BaseRef string（可选，默认 HEAD）, Name string（可选，空则服务端生成 4hex slug）}`，去掉“私有 `artemis/<slug>` 分支”语义与旧文档注释；`sdk.CreateWorktree` 返回的 `protocol.Worktree` 其 `Branch` 为 `""`（或保留字段展示游离）。
   - 删除 SDK 里的 `ForkSession`（`sdk/resources.go:290-305`），并删除只为旧“私有分支 + 会话迁移”模型存在的包装方法（如 `sdk/worktree.go` 的 `MoveSession`/`MoveSessionTo`）；同步清理 `docs/sdk/README.md` 中的 fork 与旧 worktree MoveSession 示例，替换为新的 worktree 会话创建编排示例。先全局 grep `sdk` 的调用方（`sdk/server/*_test.go` 等）并同步改成新模型测试。
   - SDK 补齐本次新编排与只读方法：`WorktreeRefs`、`StartWorktreeSession`（创建编排）、`ListWorktreeCreations`、`ActOnWorktreeCreation`（retry/without-worktree/dismiss），以及保留内部需要的 `DeleteWorktree`（仅管理/服务端自洁测试用，UI 不调）。
   - 非 worktree 无关的 SDK 方法不借机改动；HTTP 层旧 `POST /sessions/{id}/fork` 保持原样不改。
2. **OpenAPI 变更（改 `api/openapi.yaml` 后跑 `make gen`）**：
   - **删除 `/api/v1/sessions/{id}/fork` 路径与 `forkSession` operation 定义**，`make gen` 后 `protocol/oas_*.go` 中的 `ForkSession*` 类型/handler/client 路由随之消失；同步删除 `internal/daemon/session.go` 的 `Handler.ForkSession`、`internal/clientkit/session.go` 的 `Connection.ForkSession` 与 `protocol/version.go` 的 `CapabilitySessionFork = "sessionFork"`（并去掉 `internal/daemon/daemon.go` capabilities 里的 `CapabilitySessionFork` 追加；清理测试 fixture 中残留的 `"session-fork"`/`"sessionFork"` 字样）。
   - `Worktree` schema：`branch` 说明改为“为空表示 detached HEAD”（不必删字段以免大改表/协议，新模型恒为 `""`）；`CreateWorktreeRequest` 的 `name` 改为可选、`branch` 不再必填私有语义；`Session` schema 增加 `worktreeRoot`（可选 string）与 `directoryAvailable`（可选 bool，默认 true）。
   - `CreateSessionRequest` **保持不变**（新 worktree 会话由编排接口创建，不给普通创建开口乱传任意目录——安全更干净）。
   - 新增 `GET /api/v1/workspaces/{id}/worktree-refs` 与 `POST/GET /api/v1/worktree-creations`、`POST /api/v1/worktree-creations/{id}/action` 三组路径，请求/响应 schema 按 14.4 与 14.2 精简字段定义（`additionalProperties: false` 遵循文件现有风格，错误响应统一走 `apierr` 结构化 code）。
3. **SQLite migration**（取 `internal/state/migrations/` 下一个未用编号）：
   - `ALTER TABLE sessions ADD COLUMN worktree_root TEXT NULL;` 并建部分索引 `idx_sessions_worktree_root ON sessions(worktree_root) WHERE worktree_root IS NOT NULL`。
   - 重建 `worktrees` 表：**去掉 `UNIQUE(workspace_id, branch)` 约束**（detached 行 `branch` 全是 `''`，原约束会让第二个 worktree 插入失败），保留 `UNIQUE(path)`、`worktrees_by_workspace` 普通索引、原 `state` CHECK 三值和 `ON DELETE CASCADE`（`worktrees.session_id` 列保留兼容 schema 但新路径不再依赖它做占用判定）。`worktrees_one_session` 索引若保留不影响新模型（每 worktree 一个创建 session），也可顺手保留以免多余重建；只有 `UNIQUE(workspace_id, branch)` 必须去掉。
4. **事件与投影**：
   - `SessionCreatedData` 增加可选字段 `worktreeRoot string `json:"worktreeRoot,omitempty"``（`session.created` 投影更新 `sessions.worktree_root`；事件回放 / projection rebuild / export-import 自动带上关联，**不碰 `SessionForkedData`**）。
   - 新增 session 持久事件 `worktree.session.created`（`EventVersion1`，payload `{worktreePath, sha, ref, output, copiedFiles}`，output 截尾 ≤ 32 KiB）：注册进 `protocol/event.go` 的类型表与 decoder switch，并检查加入 projection rebuild 的已知事件表与 export/import 的事件白名单（实现时 grep `EventVersion1` / 事件注册表确认所有穷举 switch 一并补全）；它只投影到 client timeline marker（由 `clientcore` 从 session sync 的事件/消息流中识别，具体看 `SessionSync` 如何给客户端下发非 message 事件——实现时优先把 `SessionSync` 增量里的事件流透传给 timeline builder，或新增一张很小的 `session_worktree_markers` 投影表随 sync 下发，**绝不能写进 `messages` 表**，写 `messages` 会进模型上下文）。实现时以“不进 LLM 上下文”为硬约束选最贴合现有 sync 架构的做法。
   - **Fork 代码删除的完整清单与历史数据底线**（用户拍板“从根源不要实现 Fork”）：
     - **删除**：`internal/state/fork.go`（`Store.ForkSession` 及仅供 fork 复制/remap 的辅助函数）与 `internal/state/fork_test.go`；`internal/daemon/fork_test.go`、`sdk/server/fork_test.go` 中所有测“创建 fork”的用例；`clientkit` 与 `sdk` 的 `ForkSession` 及其 HTTP/SDK 测试；OpenAPI fork 端点（重生成）；`CapabilitySessionFork` 常量与 daemon 声明；`internal/agent` 或 `internal/state` 里仅供 fork 文本改写的函数（如 `forkShellBackgroundText` / `serverAuthoredToolCalls` / `remapForkEvent` 等——先确认只被 fork 调用再删，被共享的辅助函数保留或内联到别处）。
     - **保留的历史只读兼容（与 GLOSSARY 移除 revert 的先例完全一致）**：`protocol/event.go` 保留 `EventSessionForked` 常量、`SessionForkedData` 结构与 decode 分支（原注释改为“historical read-only compatibility only; never emitted”）；`internal/state` 的事件回放/投影（`session.forked` 创建 session 行的 projector，供已有持久日志 replay 使用）保留；`export.go`/`import.go` 对已有 `session.forked` 起始事件的导出导入放行保留；`clientcore/reduce.go` 对存量 `session.forked` 行的会话摘要处理保留（纯只读回放）。**除此之外不再有任何 `ForkSession` 创建方法、HTTP 路由或 capability**。`sessions` 表里已存在的列不删列，避免老库迁移丢字段，但新代码不再写入。
     - **测试夹具清理**：`internal/state/worktree_test.go`、`internal/state/snapshot_test.go`、`internal/state/session_model_test.go`、`internal/agent/instructions_test.go`、`internal/worktree/worktree_test.go` 等把 `ForkSession` 当“快速造第二个同目录会话”夹具的测试，改写为直接调用 `createSessionAt` 或在目标目录追加一条新的 `session.created`（不依赖 fork 功能造夹具），测试断言同步去掉对 fork 的期待。
     - **GLOSSARY 更新**：把 `GLOSSARY.md` 的 `- **Fork**: ...` 词条改成 `- **Fork (historical compatibility)**: Removed session-forking feature. No HTTP, SDK, runtime, or client entry point creates forks. Historical session.forked origin events remain decodable and replayable for stored logs and import/export, mirroring Revert (historical compatibility).`
   - 新增 server feed 全局事件 `worktree.creation.updated`（携带创建记录完整快照 + `removed bool` 表示记录完成已移除）：复用 `workspace.updated` 的非 session 归属 feed 分发通道（先核对 `internal/daemon` 发布 `workspace.created/updated` 的机制再复用），`clientcore` 维护内存 `worktreeCreations` map + `WorktreesStamp`，提供 `FetchGate` 用于首次拉取/重连校准。不轮询。
5. **`clientkit`**：补齐新端点的 HTTP 方法（遵循 `clientkit` 只 import `protocol`/标准库，不 import `clientcore`/`daemon`）。

### 14.9 分阶段实施计划与验收测试（定稿执行清单）

阶段顺序（直接在本地 `main` 工作区实现，不建分支、不 push；每个阶段聚焦测试通过再进下一阶段）：

1. **阶段 A：DB migration 与底层 `internal/worktree` / `pathjail`**
   - 新 migration：`sessions.worktree_root`、重建 `worktrees` 去掉 `UNIQUE(workspace_id, branch)`；state store 读写、`SessionCreatedData.WorktreeRoot` 投影、event decode 注册补齐。
   - `internal/worktree`：detached `Create`（`--no-checkout --detach` + `read-tree` + `checkout-index` + lock，10min 超时、输出回调、随机 4hex slug 64 次重试、monorepo `relCwd` 映射与 `start-ref-missing-subdir`、unborn HEAD 空提交 CAS）；`.worktreeinclude` 新语义（git ls-files + check-ignore、跳 symlink、`os.Root` O_EXCL、并发 16）；`Delete` 内部清理适配 detached/无分支与 DB 自洁函数（只删元数据行）；`Reconcile` 元数据回收。
   - `pathjail` 外部 worktree 会话不信任 `Workspace.Root` 的改造 + GLOSSARY 更新 + 聚焦测试。
2. **阶段 B：Fork 代码根除、OpenAPI 生成、事件、服务端创建编排与只读门禁、SDK 重写**
   - 先按 14.8 的 Fork 删除清单根除 fork 创建代码、API、capability、SDK/clientkit 方法并改写借用 fork 的测试夹具（保留历史 `session.forked` 只读回放兼容）。
   - `api/openapi.yaml` + `make gen`；`worktree.session.created` 的持久记录与 client 下发通道（保证不进 `messages`、不进模型上下文）、`worktree.creation.updated` feed 事件与 `clientcore` 创建记录投影/stamp/FetchGate。
   - 内部 `createSessionAt`（与现有 `CreateSession` 共享默认 model/agent 种子 helper）与 `CreatePrompt` 内部复用；`worktree-creations` 创建编排（内存记录、32 KiB 尾部输出、`clientRequestID` 幂等、失败 `retry/without-worktree/dismiss` 精确防重、unborn `initializeBranch`）；`GET /worktree-refs`；`CreatePrompt` 等发送入口对目录失效 worktree 会话 409 `directory_unavailable` 与 `directoryAvailable` 序列化。
   - `sdk/worktree.go` 重写（含去掉旧 MoveSession/分支语义、更新 `sdk/server` 相关测试与 `docs/sdk/README.md`），`clientkit` 补齐新方法。
3. **阶段 C：桌面 UI**
   - 先按 `DESIGN.md` 与 ZCode 参考源码写出组件 measured spec 表（开关胶囊、分支下拉、进度卡/输出块、失败按钮区、历史标记卡、只读提示条）。
   - `internal/ui`：draft worktree 开关 + 起点分支下拉 + `.worktreeinclude` 提示；worktree 草稿发送改为创建编排、创建视图与侧栏“正在创建 worktree…”行（断线/刷新可恢复）、失败三按钮与 unborn 按钮、完成后 handoff 切真实 session；历史“已创建 worktree”可展开标记卡；会话行 worktree 小图标；目录失效只读 composer。
   - `internal/clienttext/locales/en.json` 与 `zh-Hans.json` 同步，`make test-i18n`、`make designlint`、audit fixtures 与 `ui.Tester` 行为测试通过。
4. **阶段 D：移动端 UI + 全仓门禁**
   - `internal/mobileui`：新建草稿 worktree 开关与起点分支选择（底部 sheet/移动端现有 picker 样式）；创建进度与失败恢复三按钮 + unborn 按钮；历史标记卡与侧栏图标、目录失效只读 composer（手机可创建、无任何管理列表页）；移动端文案 catalog 同步。
   - 移动端行为测试、`make test-i18n`。
   - 门禁前检查系统负载（超过 30% 先等降到 30% 以下再跑）；跑 `make gen-check`、`make test-i18n`、`make designlint`、`make lint` 与完整 `make check`（全部测试与 `-race` 保留，不删覆盖）。

### 14.10 定稿验收测试场景（区分性测试，验证真实行为）

1. **草稿 worktree 新建不碰主目录且初始 detached**：主 checkout 在 `main` 且有未提交改动；草稿勾 worktree 选 `feature` 发送 → 新 session `directory` 位于 `<state>/worktrees` 内、HEAD commit 等于 `feature` 的 commit、`git symbolic-ref --quiet HEAD` 退出非 0（detached）、`git branch --show-current` 为空；`worktrees.branch == ""`；主 checkout 分支仍是 `main`、未提交改动不变；会话仍在原 Workspace 下，时间线首项为“已创建 worktree”标记且 LLM 请求的消息里不含该标记文本。
2. **远端分支候选不 fetch**：仓库有 `origin/dev` 与 `origin/HEAD` → `worktree-refs` 的 `remoteBranches` 含 `origin/dev`、不含 `origin/HEAD`；选 `origin/dev` 创建 worktree 的 git 调用日志里没有任何 `fetch`，新 worktree checkout 到 `origin/dev` 解析出的 SHA。
3. **`.worktreeinclude` 语义**：`.gitignore` 忽略 `.env` 和 `config/local.json` 但不忽略 `notes.txt`，tracked 文件为 `README.md`，`.worktreeinclude` 同时列出 `.env`、`notes.txt`、`README.md`、`build`（其中 `build` 下有 symlink）→ 新 worktree 只出现 `.env` 等**同时被忽略又匹配清单的普通文件**，`notes.txt` 不被拷贝、`README.md` 来自检出本身未被覆盖、symlink 未被复制、UI 起点下拉展示了 `.worktreeinclude` 的 pattern 提示；若某匹配目标父目录是 symlink 导致失败，整个 worktree 回滚删除。
4. **内部 git 不执行仓库 hooks/filters**：恶意 `post-checkout` hook 与 `filter.smudge` 配好 marker → 创建 worktree 后无任何 marker 文件生成（重跑 ST-06/ST-07 类测试通过）。
5. **unborn HEAD**：空仓库（已 stage 文件但 0 commit）勾选 worktree 首发 → 返回 `unborn-head`；普通 `重试` 不带确认不建 commit；带 `initializeBranch` 执行后产生 tree 为空的首次 commit（stage 的文件仍未提交），worktree detached 在该 commit 上，首条 prompt 成功发出。
6. **并发与失败重试幂等**：5 个并发 `POST /worktree-creations` 带同一 `clientRequestID` → 磁盘只新增 1 个 worktree、DB 只新增 1 个 session、首条 prompt 只发 1 次。模拟 session 已建好但首条 prompt 注入失败 → 点 `重试` 后 session 数仍 +1 总数不变、worktree 不重建、首条 prompt 最终只投递 1 次；在 session 尚未创建时点 `放弃` → 临时 worktree 目录和 DB 元数据行清理干净、草稿正文恢复。
7. **目录被外部 git 删除后会话只读不裸崩**：对 worktree 会话执行外部 `git worktree remove --force <path>`（随后 `git worktree prune`）→ Server 元数据自洁不报错且不碰其它目录；该会话 `directoryAvailable=false`；桌面与手机 composer 显示只读提示不能发送；直接调 `CreatePrompt` 返回 `409 directory_unavailable`（无新 execution、无 `internal_error`）；历史可读取、改名和删除会话成功；其它会话不受影响。
8. `pathjail` 隔离：worktree 会话对 `Workspace.Root`（主 checkout）下文件执行 `write`/`edit` → 走 `external_directory` 权限规则（默认产生权限 ask 而非直接写入成功）；对本 worktree 目录内文件写入正常完成。
9. **降级隐藏**：非 Git Workspace 与 loose task 的草稿均不显示 worktree 开关；无 `"worktrees"` capability 的 server 连接不显示开关。
10. **SDK 新模型一致性与 Fork 根除验证**：直接调用重写后的 `sdk.CreateWorktree` 创建的是 detached worktree（无 `artemis/` 分支），SDK 与 `docs/sdk/README.md` 示例跑通；全仓搜索确认无“CreateWorktree 建私有分支再 MoveSession”旧用法。**Fork 根除验证**：`POST /api/v1/sessions/{id}/fork` 路由不存在（404）、`/meta` capabilities 不含 `sessionFork`、`protocol` 无 `ForkSessionParams`、生产代码（排除 `session.forked` 历史解码/回放）无 `ForkSession` 创建函数；构造一个首事件为 `session.forked` 的历史事件日志/导出包验证仍能 decode、replay 和 import。

---

## 15. 实现与验证记录（2027-01-01）

已按 §14 定稿在本地 `main` 落地（未建分支、未 push），并逐项通过机器验证：

- **底层与迁移**：migration `0039_worktree_detached.sql`（`sessions.worktree_root`、`worktrees` 去 `UNIQUE(workspace_id, branch)` 并加 `rel_cwd`、`session_worktree_markers` 投影表）；`internal/worktree` 改为 detached `--no-checkout --detach` + `read-tree` + `checkout-index`（hardened git、10 分钟 add / 5 分钟 remove、流式输出尾 32 KiB、随机 4hex slug 64 次重试、monorepo `relCwd` 与 `start-ref-missing-subdir`、unborn CAS 空提交且保留暂存区、不加 git lock 以便 Agent 用普通 `git worktree remove` 管理、仅元数据行自洁）；`.worktreeinclude` 改为 `git ls-files --ignored --exclude-from` + `check-ignore --stdin -z` 交集、跳符号链接、`os.Root` `O_EXCL` 不覆盖、并发 16。
- **Fork 根除**：删除 OpenAPI `POST /sessions/{id}/fork`、daemon handler、`internal/state/fork.go` 与 `Store.ForkSession`、SDK/clientkit `ForkSession`、`sessionFork` capability 与所有创建 fork 的测试；借用 fork 的测试夹具改写为 `CreateSessionAt`；仅保留历史 `session.forked` 事件的只读解码/投影回放/导入导出兼容（`internal/state/fork_replay.go`，同款 revert 先例），并有专门测试证明历史事件回放与投影检查仍干净。
- **服务端编排与只读**：`GET /workspaces/{id}/worktree-refs`、`POST/GET /worktree-creations`、`POST /worktree-creations/{id}/action`；常驻 `artemisd` 内 `context.WithoutCancel` 编排、`clientRequestID` 幂等、固定 messageID 防重发；`deferPrompt` 附件两步与 `retry`/`without-worktree`/`dismiss` 全路径统一；`worktree.session.created` 持久事件投影到 `session_worktree_markers` 与客户端 `WorktreeMarkers`（不写 `messages`、不进模型上下文）；`worktree.creation.updated` 瞬时 feed 事件实时推进度（修了嵌套 ogen `json.Marshal` 产生 `null` Opt 导致 `DecodeEventData` 静默丢事件的问题，协议往返测试锁定）；`directoryAvailable=false` 时会话变只读且 `CreatePrompt` 返回 `409 directory_unavailable`；外部 worktree 会话通过 `pathjail.Options.ExcludeWorkspaceRoot` 不再默认信任主 checkout。
- **双端 UI 与 e2e**：`clientui` 共享 `WorktreeDraftBar`、`WorktreeCreationView`、`WorktreeMarkerView`、`WorktreeReadOnlyBanner` 与 `clientcore.WorktreeController` 状态机；桌面与手机草稿开关/分支下拉（本地/远端各 30 条上限、不 fetch）/创建进度与失败恢复三按钮与 unborn 空提交/持久标记卡展开/侧栏图标与创建中行/只读提示条；设置分类完全未新增（有守卫测试）。重写后的 `sdk/worktree.go` 与文档已更新。
- **门禁与测试证据**：
  - `make check JOBS=4 SHARD_JOBS=4`（干净环境、未改 `TEST_FLAGS`、保留全部测试与 `-race`）**exit=0**。
  - `make check-cross` **exit=0**、`make lint` **0 issues**、`make gen-check` 无漂移、`make designlint` 通过、`make test-i18n` 通过。
  - 真窗口 MyGo Automation e2e（`e2e/worktree_test.go`，`go test -tags e2e`）实测两轮：桌面用例（勾选+下拉选比主分支多一个提交的 `feature-start`+发送，验证主分支与主工作区完全未变、worktree detached 在 `feature-start` SHA、`.env` 被拷贝、标记卡展开见路径）与移动端用例（勾选发送+标记卡+detached+`.env` 拷贝+会话数 1）均 PASS。
