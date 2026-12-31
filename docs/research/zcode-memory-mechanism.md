# ZCode 记忆（Memory）机制调研与 Artemis 实现映射

日期：2026-12-31。性质：一手源码与运行时 bundle 调研 + 本机真实数据只读核验；本文只给出机制事实与 Artemis 落地映射建议，**不包含业务代码改动**。

> **最终实施规格指引（2026-12-31）**：用户已在两轮 `AskUserQuestion` 后拍板最终方案，全部收口于 **[§19 最终定稿规格](#19-最终定稿规格2026-12-31-用户全部拍板收口实现以本节为准)**。**实现时请直接以 §19 为准**。前文 §12–§18 保留的是调研过程、备选方案与逐步收敛记录：其中“`memoryEnabled` 开关可关/可留磁盘出口”“设置页查看器/查看 API/OpenAPI 改动”“durable synthetic `message.created` 注入索引”均已被用户最终约束推翻（详见 §19 开头与 §19.4 的源码验证）。

## 0. 证据来源、版本基准与阅读约定

本次调研交叉核对了三类一手材料，**优先级为：本机正在运行的 bundle 实际代码 > 本机 checkout 源码 > 设计文档与在线文档**：

1. **安装版运行时（当前真实行为基准）**：`/Applications/ZCode.app/Contents/Resources/glm/zcode.cjs`
   - 安装版本：`CFBundleShortVersionString = 4.2.4`，`CFBundleVersion = 4.2.4.14551`（`/Applications/ZCode.app/Contents/Info.plist`）；bundle 构建日期 `2026-12-29 21:44`，大小 `16,222,950` bytes，`SHA-256 = 7da17e0bda9fbe01430daaf5309230af15db60b91345c7dd3dbd0e195cd6f47c`。下文也将本机安装版称为 **4.2.4**（对照 checkout 的 v4.2.0）。
   - 由 esbuild 将 `apps/zcode-cli/packages/core`、`bootstrap` 等打进单文件 CJS（`.node-bundle-meta.json` 的 `source` 为 `apps/zcode-cli/packages/cli/dist/zcode.cjs`）；桌面 Host 以 `ELECTRON_RUN_AS_NODE` 启动 `zcode.cjs app-server --stdio`。
   - 下文记为 **`$ZCODE_LIVE/zcode.cjs`**（`$ZCODE_LIVE=/Applications/ZCode.app/Contents/Resources/glm`）。bundle 大量函数挤在超长压缩行中，因此引用格式为 `zcode.cjs:<原始行号>（函数原始名 / minified 符号，byte≈偏移）`；原始符号名可由 bundle 内的 `r(<min>, "<原始名>")` 标记核对。
2. **本机源码 checkout**：`/Users/ijkzen/Projects/FRONT-Project/ZCode`，commit `82a618d43999f50b22115cfba5d602ec2c6b9e8b`（`2026-12-07`，`chore: sync ZCode source v4.2.0`）。
   - 下文相对路径前缀记为 `$ZC_REPO`；CLI 代码根为 `$ZC_REPO/apps/zcode-cli`，core 源码为 `$ZC_REPO/apps/zcode-cli/packages/core/src`。
   - checkout 比安装 bundle 早 22 天：**包含 Semantic Recall、Dream handler 完整源码，但没有安装版的 `[Current Memory]`/`[Memory History]` 两段校验和自动生成索引机制**。凡涉及这些差异，本文以安装版为准。
3. **官方在线文档**：`https://zcode.z.ai/cn/docs/memory` 与 `https://zcode.z.ai/en/docs/memory`（2026-12-31 抓取）。与当前桌面 UI 基本一致，个别表述（如远程工作区是否提取）以代码注释与分支逻辑纠偏。

**本机真实数据只读聚合核验**（不读取/披露具体记忆正文）：
- `~/.zcode/cli/memories/projects/` 下 26 个现存 `memory/` 目录，共 **109 个事实 `.md` 文件**，所有 `MEMORY.md` 合计 **109 行**，索引与事实文件呈 1:1。
- 其中 **56 个文件**含 `[Current Memory]` + `[Memory History]`，**12 个文件**含 `- [retired]` 条目；45 个文件有 `created`、56 个有 `updated`（下文解释为什么 `created` 少于 `updated`）。
- `metadata.type` 分布：`project: 50`、`reference: 32`、`feedback: 26`、`user: 1`。
- 当前本机 `~/.zcode/v2/setting.json` 中 `memoryEnabled = true`。
- 本次调研收尾更新本机记忆索引条目时，实际观察到了工具结果末尾自动追加的 `memoryNote`：只改正文未改 description 时返回 `[memory] saved zcode-source-location.md — body changed but description did not. ...`；随后改 `description` 时返回 `... — index line updated from description.`，与 §5.2 代码分支逐字吻合。

**容易混淆的同名概念（先排除）**：
- `~/.zcode/cli/memory-diagnostics/*.jsonl` 和代码中的 `CLI_MEMORY_*` 环境变量：是 **V8 堆内存分配采样器**（`format: "zcode-cli-memory-v1"`，记录 RSS/heap 分配栈），与跨会话记忆完全无关。
- `ZCodeToolProjectionMemory`、`taskSidePaneMemory.ts`：进程内工具输入/滚动位置缓存。
- `CompactTrigger.SessionMemory = "session_memory"`（`packages/contracts/src/compact/index.ts:14`）：上下文压缩（compact）触发器枚举，映射到 `ContextLimit`（`core/src/runtime/helpers/compact.ts:49,63-64`），**不是**跨会话 Memory 触发点。
- MCP `server-memory`：第三方 MCP 记忆服务器，官方文档明确与内置 Memory 相互独立。
- 旧用户级 Memory 残留：`packages/services/src/memory/memoryService.ts:136-238` 还有读写 `~/.claude/memory/MEMORY.md` 的 `loadMemory/saveMemory/clearMemory` 方法，但全仓生产 UI 无调用（Web 端仅给返回 `null` 的桩），属于遗留死接口。

---

## 1. 一页结论

ZCode 的记忆是一套**“文件系统即事实库 + 系统提示词约束格式 + 工具钩子强校验与自动索引 + 回合成功后后台小循环提取 + 新会话索引注入”**的机制，不依赖向量数据库或独立记忆数据库：

1. **存什么**：四类事实——`user`（用户身份/偏好）、`feedback`（对 Agent 工作方式的纠正或确认）、`project`（代码/Git 推导不出的项目目标/约束/决策）、`reference`（外部资源指针）。一事实一 `.md` 文件，带 YAML frontmatter；`feedback`/`project` 引导写 `**Why:**` 与 `**How to apply:**`。
2. **存哪里**：默认 `~/.zcode/cli/memories/projects/<slug>-<sha256前16位>/memory/`，在仓库之外、不进 Git；项目隔离键优先用 `workspaceIdentity`，否则用规范化工作区路径（受管 worktree 映射回源仓库主目录后共享项目记忆）。
3. **怎么写入**：
   - 前台主 Agent 通过普通 `Write`/`Edit`（不是专用 memory 工具）读写；用户在对话中说“记住……/忘掉……”也由主 Agent 直接执行。
   - 安装版对记忆目录内的写入加了**硬工具钩子**（在权限弹窗前预检、写盘时再校验）：拒绝直接改 `MEMORY.md`、拒绝 YAML 语法错误、强制 `[Current Memory]` / `[Memory History]` 两段正文；自动补 `originSessionId`/`node_type`/`created`/`updated`；每次写入后从所有文件 frontmatter **重建 `MEMORY.md`** 并把结果以 `[memory] ...` 附在工具结果里。
   - **后台自动提取（Extraction）**：每个成功的 Main turn 结束后 fire-and-forget 触发；用本轮 Active Model 跑一个最多 5 次模型请求、只允许只读工具 + 记忆目录内 `*.md` 写改/窄 `rm` 的独立工具循环；主会话立即可继续，不等提取完成。后台请求不写进用户会话 transcript。
4. **怎么召回**：
   - 当前生效分支是硬编码的 **`default-index`**：会话初始化时读 `MEMORY.md`（去 frontmatter/顶层 HTML 注释、截断到 200 行或 25,000 字符），作为 `context_prefix`（“user's auto-memory, persists across conversations”）注入；`# Memory` 系统段常驻提供格式与读写规则。
   - **Semantic Recall**（用当前轮 Active Model 最低推理档 + 结构化 JSON 选最多 5 条相关记忆、正文截断后异步注入 `relevant_memory`）代码完整保留并持续有测试，但内部常量恒为 `false`，用户无法配置开启；且与索引分支严格互斥。
   - **Dream 整理**：v4.2 checkout 里还保留未接触发的 handler（24h/5 session gate、`.consolidate-lock`、50 turns）；**安装版已整体移除 handler 与 lock 代码**，只剩字段初始化、`memory_update` formatter 等孤儿残留。产品中没有 `/dream` 或 `/memory` 命令。
5. **产品开关与 UI**：
   - 桌面设置“记忆”页的 **`memoryEnabled` 是设备级总开关，默认 `false`**（首次引导选“办公模式”默认勾选会写成 `true`），外加 CLI 配置 `features.memory`（默认 `true`）与 `memory.use`（默认 `true`），三者任一关闭即整体关闭。
   - 开关只在根 Runtime materialization / 真正 cold resume 读取一次并冻结：进行中会话、fork、子代理不热更新。
   - 查看器只在桌面端本地 Host 显示：平铺文件列表（`MEMORY.md` 也算 1 条计数）+ 文件名搜索 + 手动刷新 + 调外部编辑器打开真实文件；应用内无新建/编辑/删除/导入/导出按钮。只有“移除项目时勾选同时删除 ZCode 数据”会连带删除记忆目录。

---

## 2. 配置、开关层级与冻结语义

### 2.1 三层 AND 开关

有效启用条件：

```text
App memoryEnabled == true          （设备级 setting.json；Host 注入 runtime preferences）
  AND features.memory != false     （CLI config.json；映射为 runtimeConfig.memory.enabled）
  AND memory.use != false          （CLI config.json；映射为 runtimeConfig.memory.use）
```

- App 层 `memoryEnabled`：
  - Schema：`$ZC_REPO/packages/shared/src/validationAppSettings.ts:599` `z.boolean().default(false)`。
  - 持久化：本机 `~/.zcode/v2/setting.json`（`packages/services/src/setting/settingService.ts:63-75`；`resolveUserHomeDir` 优先 `ZCODE_DESKTOP_HOME_DIR` → `HOME` → `USERPROFILE`）。远端设备写各自设备上的 `setting.json`。
  - Host 读取并通过 `session/requestRuntimePreferences` 返回 `memoryEnabled`（`packages/services/src/node.ts:2663-2687`、`packages/services/src/zcode-agent/zcodeAgentService.ts:3160-3172`）。旧 Host/CLI 不支持该 RPC 时回退 `false`（`server-operations.ts:3734-3746`）。
  - CLI 侧装配（`apps/zcode-cli/packages/bootstrap/src/zcode-protocol/server-operations.ts:3924-3926`）：`...(startupPreferences.memoryEnabled ? {} : { memory: { enabled: false } })`。即 App 开关只能往下关，不能覆盖用户显式配置的 `features.memory=false` 或 `memory.use=false`。
- CLI 层配置：
  - 路径默认 `~/.zcode/cli/config.json`（`adapters/src/config/file-config.adapter.ts:62-64`）。
  - 公开 schema 只有 `features.memory` 与 `memory.use`（`adapters/src/config/schema.ts:36-44`），默认都为 `true`（`contracts/src/config/index.ts:308-318`）。
  - 映射到 `runtimeConfig.memory`（`bootstrap/src/app/runtime-config.ts:166-175`）：`enabled`（`memory.enabled`）、`use`（`memory.use`）、`cliStorageRoot`、`storageRoot`（供 custom agent `user` scope 使用）。
- 额外内部开关（不暴露为用户设置）：
  - `memory.extractionEnabled`：只控制**成功 turn 后的自动后台提取**。普通 `-p/--prompt` 与 `--target` headless 路径固定注入 `extractionEnabled: false`（在 live `zcode.cjs:15895` 为 `memory:{extractionEnabled:o.memoryBench===!0}`），在解析 root、读快照、读文件和发模型请求之前提前返回。TUI、`app-server`、桌面默认不注入该字段（按启用处理）。
  - `modelExecution.memoryExtraction: "skip"`：单次 turn 级跳过参数，只跳过该成功 turn 的提取，不改会话配置；当前唯一产品调用方是 Off-Peak 派发（`$ZC_REPO/docs/design/v2/project-memory-model-selection.md:84-101`；`packages/desktop/src/host/index.ts:888-889`）。live turn 完成处在 `rvi` 调用前判断（live `zcode.cjs` turn completed 块）。

### 2.1.1 环境变量与配置边界补充（4.2.4 实测）

- `parseEnvConfig` 识别的 `ZCODE_` 环境变量白名单中，与记忆有关的是 **`ZCODE_STORAGE_DIR`**（覆盖 `storage.dir`，从而改变 `cliStorageRoot` 与记忆根；若值以 `cli` 结尾则直接作为 CLI 存储根）。
- `ZCODE_BETA=1` 或 `ZCODE_ENV=beta` 在未显式设 `ZCODE_STORAGE_DIR` 时把默认存储根设为 `~/.zcode-beta`，记忆随之落到 `~/.zcode-beta/cli/memories/projects/...`。
- **不存在** `ZCODE_FEATURES_MEMORY`、`ZCODE_MEMORY_USE`、`ZCODE_MEMORY_DIR` 等直接控制记忆开关/路径的环境变量（`CLI_MEMORY_*` 全部是堆采样器配置）。
- `config.json` 持久化的 `memory` 对象里只有 `memory.use` 一个键（`features.memory` 在 `features` 下）；`memory.extractionEnabled` 是 runtime 内部注入字段，不写入 `config.json` 的 `memory.*`。
- 主 Project Memory **没有用户级/全局共享 root**（按 workspace 隔离）；只有 custom agent memory 有 `user` scope root（`~/.zcode/agent-memory/<agent-key>/`）。

### 2.2 生效边界：创建时冻结、fork 与子代理继承

来源：`server-operations.ts:3734-3800,3924-3926,4038` 与 README v4 `§3.1`。

| 场景 | 读取的开关 | 行为 |
| --- | --- | --- |
| 新建根 Session（Runtime materialization） | 当前 Host 最新 `memoryEnabled` | 冻结进 Runtime 与 Session 记录 |
| 应用重启后的真正 cold resume | 当前 Host 最新 `memoryEnabled` | 重新读取并冻结 |
| 已存在的 Runtime / 进行中会话 | 创建时冻结值 | 切换设置不影响当前会话 |
| fork、selection side chat | 继承父 Runtime | 不重读设置（`source.parent.memoryEnabled`） |
| subagent（子智能体） | 继承父 Runtime `config.memory` | 主项目 Memory prompt 本身只对 Main-equivalent `taskType` 注入（见 §3.2） |

注意：App 总开关 `memoryEnabled=false` 会把 `runtimeConfig.memory.enabled` 写成 `false`，而 **custom agent 的持久记忆同样检查 `memory.enabled === true`**（`core/src/subagent/persistent-memory.ts:34-38`），所以总开关关闭时 custom agent memory 也一起关闭。

### 2.3 `--memory-bench`（唯一 headless 自动提取入口）

来源：live `zcode.cjs:15003,15890,15895,15956` 及 checkout 测试 `apps/zcode-cli/e2e/memory/memory-bench.test.mjs`。

- 仅允许与 `-p/--prompt` 同用且不能带多余 positional 参数；否则报 `--memory-bench can only be used with -p/--prompt.`。
- 若 Memory 未启用（`isProjectMemoryEnabled()` 为 false，即 `features.memory=false` 或 `memory.use=false` 导致有效 root 不存在），在提交主请求前直接报错退出：`--memory-bench requires Project Memory to be enabled (features.memory=true and memory.use=true).`
- 开启后设置 `extractionEnabled=true`；主任务完成后、`app.close()` 前调用 `drainMemoryExtractions(null)`（`null` = 不设等待截止时间，自然排空或等取消收口），然后才输出最终结果并退出。主请求失败则不等待直接走清理；SIGINT/SIGTERM 触发 shutdown 取消提取。
- 等待完成只表示提取循环结束，**不保证有文件写入**；提取失败不改变主请求的成功退出码。

---

## 3. 存储目录、项目隔离键与作用域

### 3.1 Project Memory 目录与 `<project-key>` 算法

目录结构：

```text
<cliStorageRoot>/memories/projects/<project-key>/memory/
  MEMORY.md
  <fact-name>.md
```

- `<cliStorageRoot>`：默认 `~/.zcode/cli`。由 `storage.dir`（默认 `~/.zcode`）经 `getCliStorageRoot` 归一：若 basename 已是 `cli` 则原样用，否则拼 `<storage.dir>/cli`（`bootstrap/src/app/paths.ts:5-7`）。
- `<project-key>` 精确算法（live `zcode.cjs:100` `resolveProjectMemoryKey / LPr`，byte≈548324；与 checkout `core/src/memory/project-root.ts:10-33` 一致）：
  ```text
  workspaceIdentity = input.workspaceIdentity?.trim()
  keySource = workspaceIdentity || resolve(workspacePath)   // win32 无 identity 时路径转小写
  hash = sha256(keySource).hex[:16]
  slug = workspaceIdentity ? "project" : sanitize(basename(resolve(workspacePath)))
  project-key = `${slug}-${hash}`
  ```
  `sanitize`（`sanitizeProjectSlug / VDs`）：转小写 → `[^a-z0-9._-]+` 替换为 `-` → 去掉首尾 `-` → 截断到 48 字符 → 空则回退 `"project"`。
  - 因此有显式 `workspaceIdentity` 时目录名形如 `project-<16hex>`；无 identity 时形如 `artemis-2ef3757a9ca32330`。本机存在多个不同 `artemis-<16hex>` 目录，是因为它们各自解析出的 `projectDirectory` / 路径得到不同哈希；被 ZCode 受管 worktree resolver 识别的 worktree 会映射到源仓库主目录（见下一条）而共享同一目录（`sha256(路径)[:16]` 已与磁盘多个目录后缀实测吻合）。
- **稳定根而非 cwd**：`resolveEnabledProjectMemoryRoot`（checkout `runtime/helpers/project-memory.ts:4-18`，live `zcode.cjs:14872` `Fee`）用 `config.projectDirectory ?? workspaceRoot` 计算路径；Bash `cd` 只改变执行 cwd，不会切换记忆根。
- **受管 worktree 与源仓库共享记忆**：`project-memory.ts:15-16` 注释与 `$ZC_REPO/docs/git/worktree.md:622-629,688-694` 明确——通过严格校验的 resolver 把 worktree cwd 映射回源仓库路径填入 `projectDirectory`，因此 worktree 会话与源仓库共用同一项目记忆和权限记录，worktree 删除后不产生孤儿记忆；若映射校验失败（反向链接损坏）则退回按 worktree 路径派生。远程项目的 `workspaceIdentity` 为项目 identity，远程 worktree 同样共享。

### 3.2 哪些任务类型拥有 Project Memory

`isMainMemoryTaskType`（checkout `runtime/helpers/project-memory.ts:20-28`，live `zcode.cjs:14872` `sfi`）：

- 允许（Main-equivalent）：`taskType` 缺省（按 `interactive`）、`interactive`、`fork`、`selection_side_chat`、`workflow_parent`。
- 排除：`subagent_child`、`workflow_child`、`nested_workflow_child`。它们不获得 Project Memory 系统 prompt、`MEMORY.md` 索引、Extraction 或 Project Memory 权限；声明了 custom-agent `memory` 的 `subagent_child` 只能访问自己的 custom root（见 §9）。
- 目录首次创建是 best-effort `createDirectory`：失败只记 debug 日志（`memory.directory.create_failed`），不创建重试任务、不换备用目录；prompt 仍按 canonical root 注入，真正写入失败由 Write/Edit 返回原始错误（live `ensureMemoryDirectoryExists`，checkout `core/src/memory/directory.ts`）。

---

## 4. 事实文件协议（安装版当前格式）

### 4.1 文件与 frontmatter

提示词要求文件名是 `<short-kebab-case-slug>.md`（与 frontmatter `name` 相同），放在 memory root 下，一文件一事实；支持 `[[other-name]]` 双向链接写法（允许链接尚未存在的 slug，不做引用完整性校验）。

典型文件结构（安装版实际写盘格式）：

```markdown
---
name: pnpm-only
description: 安装与升级依赖统一用 pnpm
metadata:
  node_type: memory
  type: feedback
  originSessionId: sess_...
  created: 2026-12-20
  updated: 2026-12-31
---
[Current Memory]
依赖安装、升级、移除统一使用 pnpm。

**Why:** 避免多份锁文件并存。

**How to apply:** 所有依赖命令写成 pnpm，不用 npm/yarn。

[Memory History]
- [retired] 早期允许使用 npm
```

字段规则（代码核验，不是只靠 prompt）：

- `metadata.type` 有效枚举：`user | feedback | project | reference`（`core/src/memory/recall/manifest.ts` / live `jWo`）。解析器 `ude` 读 `metadata.type` 并兼容回退顶层 `type`（`l?.type ?? i.type`），`updated` 只读 `metadata.updated`。`originSessionId` 纯作来源记录——live bundle 中除了写入时 `NRt` 盖章外没有任何代码读取它做过滤，同一项目所有会话共享全部记忆。但注意：**前台写入校验器并不因 `type` 缺失或非法而拒绝文件**，类型合法性只在 Recall manifest 与展示 manifest 读取时过滤/识别；`type` 缺失只是该字段不进入 manifest。
- `metadata.node_type: memory` 与 `metadata.originSessionId`：由系统在 Write/Edit 写盘前自动补齐（仅当 `originSessionId` 缺失时补这两个字段；已有非空 `originSessionId` 保留首次值，不重写）。写入模型生成的内容里不需要它自己编 session ID。`MEMORY.md` 不补这些字段。
- `metadata.created` / `metadata.updated`：格式为**运行服务器本地时区**的 `YYYY-MM-DD`（`formatLocalIsoDate / mW` 用 `getFullYear/getMonth/getDate`）。提示词明确告诉模型“`created`/`updated` 由系统写，绝不要自己写日期”，但代码是**规范化写入**（模型若写了别的值也会被覆盖或修正）：
  - `created`：新文件写今天；已存在文件沿用原文件的合法 `created`（原文件若没有 `created`，保持缺失、不补历史创建日——这就是实测 56 个新格式文件里只有 45 个有 `created` 的原因）。
  - `updated`：新文件写今天；已有文件仅当“当前规则或 description 的归一化文本”变化时才改成今天；只改 `[Memory History]`（例如追加/删除一条 retired）**不会**刷新 `updated`。
  - 比较指纹 `ZGo`：取 `description` + `[Current Memory]` 正文（无分节时取全文），折叠连续空白并 trim 后比较（live `stampMemoryOriginSessionId / NRt`，`zcode.cjs:2804`，byte≈7995617）。
- YAML 写回用 `yaml` 包的 `parseDocument` AST 操作（非整段正则重拼），保留未改动字段顺序与注释，只在有变更时重写 frontmatter 段并保持原文件 CRLF/LF 行尾。
- **不存在的校验**：frontmatter 里 `name` 是否 kebab-case、`name` 是否等于文件名 stem、`description` 是否非空、`type` 是否为四类枚举，**都不会导致拒绝写盘**。其中 `description` 缺失只会导致“不生成新索引行”，并在工具结果里收到提示。

### 4.2 `[Current Memory]` / `[Memory History]` 强校验

核心函数（均在 `$ZCODE_LIVE/zcode.cjs`）：

| 函数 | 原始行 / byte≈ | 作用 |
| --- | --- | --- |
| `memoryBodyOf` (`O6`) | `:2746` / 5937171 | 去 BOM、CRLF→LF；有 `---` frontmatter 则返回第二个 `---` 之后的正文 trim，否则全文 trim |
| `splitMemoryBodySections` (`Yqe`) | `:2749` / 5937361 | 找 `[Current Memory]` 与 `[Memory History]` 行号；切出 `current`（trim）与非空 `historyLines` |
| `isLegacyMemoryBody` (`B3n`) | `:2752` / 5937605 | 正文中没有任何一行的 trim 等于两个分节标记之一 |
| `wrapLegacyMemoryBody` (`qWo`) | `:2753` / 5937693 | 保留 frontmatter 块，把原正文整体放进 `[Current Memory]` 下，末尾加空 `[Memory History]` |
| `normalizeMemoryBody` (`jAt`) | `:2760` / 5937970 | 若首非空行是 Current、全文无 History 行、Current 恰好一次且不含 `[retired]`，自动补一个空 `[Memory History]` |
| `checkMemoryBodyFormat` (`BAt`) | `:2764` / 5938229 | 返回 `undefined`（通过）或具体英文拒绝原因 |
| `memoryFormatRejectedMessage` (`WWo`) | `:2765` / 5939066 | 包装成 `Your edit to <file> was rejected: <reason>...` |
| `prepareMemoryWrite` (`KIe`) | `:2769` / 5946989 | Write/Edit 共用的转换 + 校验入口 |

`checkMemoryBodyFormat` 的 5 条硬规则：

1. 正文第一个非空行的 trim 必须精确等于 `[Current Memory]`，否则拒绝：`the body must start with the line [Current Memory], followed by the current rule`。
2. 全文 trim 后等于 `[Current Memory]` 或 `[Memory History]` 的行各自**恰好 1 次**；`Yqe` 要求 History 在 Current 之后（若顺序颠倒，`splitMemoryBodySections` 返回 `undefined`，会抛运行时异常导致工具失败，并非正常放行）。
3. `[Current Memory]` 段非空（`trim` 后长度 > 0），否则 `... is empty; write the current rule under it`。
4. `[Memory History]` 下所有非空行 `trimStart()` 后必须以精确前缀 `` `- [retired] ` ``（连字符、空格、`[retired]`、尾随空格）开头，且前缀后还有非空内容；否则 `every line under [Memory History] must start with ...`。
5. `description` 与 `[Current Memory]` 段中都不能包含子串 `[retired]`（`it belongs only under [Memory History]; remove it from ... and description`）。

**旧格式兼容（无缝迁移）**：

- 当 `previousContent` 不存在（新建文件）或 `previousContent` 本身是 legacy 格式，且本次 `content` 也是 legacy 格式且正文非空时：`prepareMemoryWrite` **不拒绝**，而是自动 `wrapLegacyMemoryBody` 包成 Current + 空 History 再校验。新建文件若模型直接写了不带分节标记的旧式正文也会被自动包裹成功（实测迁移率与代码路径吻合）。
- 已有 Current、缺 History、且没有 `[retired]` 时：`normalizeMemoryBody` 自动补空 History 后再校验。
- 转换发生后，工具结果的 `memoryNote` 会附带说明（`This file was in the old single-body layout...` 或 `The body had no section markers...`）。

**YAML 与缺失字段处理**：

- 只有 `ude`（`parseMemoryFrontmatter`，live `:2742` byte≈5935594）报出 `yamlError`（如无闭合 `---`、YAML 语法解析抛错）时，`KIe` 才直接拒绝写盘，错误信息 `Your edit to ... was rolled back: the frontmatter is not valid YAML (...). Quote any value that contains ": " or starts with a quote or backtick...`。注意前置预检阶段还没写文件，文案写 `rolled back`/`rejected` 都会带 `was rejected` 或 `was rolled back` 前缀（`isMemoryGateRejection` 两种都识别）。
- 若文件**完全没有 frontmatter**或 YAML 根节点不是 map：`ude` 返回 `{}`（无 `yamlError`），只要正文满足两段格式就允许写盘；因无 `description`，不会生成索引行，工具结果附 `[memory] saved <file> — no description in its frontmatter, so it has no index line...`。
- `description` 的 YAML 注释陷阱有专门处理 `restoreDescriptionCut`（live `zoc`）：若未加引号的 `description: foo # bar` 被 YAML 解析成 `foo`，代码检测原始行剩余部分以 ` #` 开头时恢复成原始完整字符串，避免 `#` 后内容在索引里被吞。提示词与错误提示仍建议含 `: ` 或以引号/反引号开头的值加引号。
- 路径适用范围：`KIe` 先算 `o = vqe(root, filePath)`，只有相对路径在 root 内、以 `.md` 结尾且不等于顶层 `MEMORY.md` 时才做 frontmatter/正文格式校验；**非 `.md` 文件直接原样放行、不跑正文校验**（顶层 `MEMORY.md` 在 `KIe` 第 1 步 `dde` 单独直接拒绝）。日期/origin 盖章 `NRt` 只对实际所在 `memoryRoot` 内的 `.md` 执行；`VAt` 索引同步按文件实际所在 root 调用。普通嵌套子目录下的 `.md` 也可被前台写入和索引（前台的 `KIe` 用 `vqe` 而非带敏感段黑名单的 `Wqo`，所以前台写 `memoryRoot/config/foo.md` 不会被敏感段黑名单拦，但后台提取的策略 `vPc` 会拦这类路径，见 §6.4）。

---

## 5. `MEMORY.md`：自动生成的投影，而非手写索引

这是安装版相对 v4.2 源码最大的行为变化之一。提示词原文要点（`buildMemoryContent / FSc`，live `zcode.cjs:14570` byte≈13349717）：

> `MEMORY.md` is generated from each memory file's `name` and `description`, one line per file: `- [name](file.md) — description`... Do not edit `MEMORY.md` yourself — not with Write, not with Edit, not with shell commands... The file is the truth; the index is a view of it.

### 5.1 三道防线阻止手改索引

1. **Write / Edit 直接拒绝**：`rejectMemoryIndexWrite`（`dde`）发现目标解析后是任一 memory root 顶层的精确 `MEMORY.md`（`isMemoryIndexPath / O1t`：`relative` 归一后 === `"MEMORY.md"`）立即返回拒绝理由。在权限审批前 `precheckMemoryWrite` 就拦截，写处理器 `prepareMemoryWrite` 再拦一次。
2. **Bash 输出重定向拦截**：`denyMemoryIndexShellWrite`（`HAt`，live `zcode.cjs:2771` byte≈5950021）在权限判定后、弹窗前执行（已有 `deny` 保持 deny）：用 Bash AST 解析命令，若某个重定向的目标 basename 是 `MEMORY.md` 且解析路径等于受管根下顶层 `MEMORY.md`，把决策改写成硬 `deny`，`ruleId: "memory.index.generated"`。
   - 精确细节：代码里的输入重定向算子集合 `<`, `<<`, `<<-`, `<<<`, `<&` 被显式排除，所以只拦**写入/覆盖类重定向**（`>`, `>>` 等），普通 `< MEMORY.md` 读取不拦。
   - 静态拦截只针对重定向，不试图枚举 `sed -i`、`mv`、`rm` 等所有 shell 写法；那部分靠下一道“写后自动重建”兜底。
3. **Bash 执行后自动 reconcile**：Bash 工具处理器末尾 `puc`（live `zcode.cjs` Bash handler 末尾，checkout 对应位置经 `call-runner` 挂载）在命令终态为 `completed`/`failed`/`timed_out` 且未 abort 时，对每个受管 memory root 调 `reconcileMemoryIndex`；若命令被 AST 证明是只读命令（`P$o / Que`）且 shell 方言不是 `cmd`/`legacy-shell`，则跳过 reconcile 以省 I/O。即使外部命令改了索引，也会被立刻从事实文件重建回来。reconcile 失败只记 debug 日志，不让 Bash 工具本身失败；有索引变更或格式问题时把 `[memory] ...` 通过 `memoryNote` 拼到 Bash 工具输出后面。

### 5.2 投影格式与合并细节

单行生成器 `projectMemoryIndexLine`（`Hqo`，live `:2598` byte≈5809703）：

```text
- [<title>](<target>) — <description>
```

- `<target>`：文件相对 root 的正斜杠相对路径；若含空白、括号或 `<`/`>` 则用 `<...>` 包裹，并把 `%`, `<`, `>`, LF, CR 做百分号编码（`encodeAngleDestination`）。
- `<title>`：清理 `[`、`]`、换行并折叠空白；为空时退回文件名 stem，再为空退回 `"memory"`。
  - **实际投影代码与简化描述的细微差别**（`applyMemoryIndexProjection / N1t`，live `:2598` byte≈5810019）：对**已存在的合法索引行**，`N1t` 传入的是旧行解析出的 `title`（链接文字保持不变），只把后面的 `hook` 更新成文件当前 `description`；只有**新增行**或补建缺失行时才用 frontmatter `name`（缺失用 stem）做标题。对 YAML 损坏或缺 `description` 的文件，旧索引行连同旧 `hook` 一起保留，避免重建时丢信息。
- `<description>`：把所有连续空白（含换行）折叠为单个空格并 trim。

`reconcileMemoryIndex`（`JIe` / `reconcileOnce / Qoc`，live `:2765` byte≈5941558/5941739）完整行为：

1. **扫描与缓存**：`scanMemoryFiles / Goc` 递归收集小写结尾 `.md` 且 basename 不为 `MEMORY.md` 的文件；每个文件按 `stat` 的 `revision.id`（或 `mtimeMs:sizeBytes`）做进程内签名缓存（缓存在以 `fileSystem` 实例为 key 的 `WeakMap` 里，即每个 Runtime 各自一份），单文件最多读 `256 KiB`（`Woc`）。内容 hash 变化时记录其 YAML/版式问题。
2. **保留结构与人写注释**：`N1t` 逐行扫描旧 `MEMORY.md`：
   - 保留 frontmatter（若有）、标题行（`#{1,6}`）、分割线（`---`/`***`/`___`）、空行、顶层 `<!-- ... -->` 注释（支持跨行注释块状态跟踪）。
   - 识别指向已知事实文件的 Markdown 链接行：去重（同一文件只保留首次出现的行，多余指针行删掉）；`description` 用最新 frontmatter 更新；保留已消失文件以外的仍存活文件原有顺序。
   - 指针指向的文件已不存在（且目标是根内相对路径，非 `..`/绝对路径/盘符路径）时，`removeMissing: true` 直接移除该索引行。
3. **非索引杂行不丢，而是自动迁移**：识别不出属于上述规则的其他文本行（比如人在 `MEMORY.md` 里手写的一段笔记、游离的说明），收集到 `notes`。若 `relocateNotes`（写路径下为 true）：
   - 把这些行**原样未改**写入一个新记忆文件 `index-notes-<sha256(notes 以换行连接) 前8位>[-序号].md`（最多尝试 5 个后缀防撞），其 frontmatter 固定 `type: reference`、`description: "Notes carried over from MEMORY.md, which is now generated from the memory files; not yet sorted into separate memories"`，正文把原行放进 `[Current Memory]`、后接空 `[Memory History]`，带系统写入的 `node_type`/`originSessionId`（此处来自 reconcile 上下文或写入边界）、`created`/`updated`（reconcile 内部构造 frontmatter 时写 `created`/`updated` 日期）。
   - 创建用 create-only（目标已存在且内容不同则换下一个序号，内容相同则复用），成功后把该 `index-notes-*.md` 也作为一条事实纳入索引，并在 `[memory]` 提示里告诉模型“`MEMORY.md` 里 N 行不是索引项，已原样移入文件 `index-notes-xxx.md`”。
   - 若迁移文件写入失败，退回“不搬移杂行”的 reconcile（保留原行、仍清理缺失文件和更新 hook），不会为迁移失败阻塞整个写入。
4. **并发安全写**：`MEMORY.md` 写入用 `atomic: true` + `expectedRevision` 乐观锁（CAS）；若返回 `stale_write`（另一个并发会话同时改了索引），最多重试 **3 次**（`Voc = 3`）整轮重扫重算；3 次仍冲突则放弃本次索引更新并返回 `gaveUp`，工具结果提示下次 memory write 或 file-changing command 会自动再生成。索引本身读不出来（非普通文本等）时不强行覆盖，提示“可删除 MEMORY.md 让它自动重建”。
5. **何时 reconcile**：
   - 每次前台或后台 Write/Edit 写记忆文件后（`syncMemoryIndexAfterWrite / VAt`，live `:2769` byte≈5947638）。
   - 每次符合条件的 Bash 命令结束后（见 §5.1）。
   - 每次 compaction 重新加载指令上下文前（`reconcileProjectMemoryIndex / ZCc`，live `zcode.cjs:14875` byte≈13748726）。
   - **会话启动初次加载时（`pfi` → `KCc`）只做读索引与清洗，不先跑 reconcile**——所以索引与文件描述若被人手或外部进程弄得不一致，会等到下一次记忆写入、Bash 文件变更或 compaction 才自动修正，这与提示词“after your next memory write or file-changing command”一致。
6. **回给模型的即时反馈 `memoryNote`**：
   - 常规追加到 Write/Edit 正常成功文本末尾（如 `File created successfully at: ...\n[memory] saved ... — index line added from description.`）。注意 `VAt` 在**文件缺 `description`** 时直接返回缺索引行的提醒，**不执行本次 `JIe` reconcile**（其余修复留给下一次有 `description` 的写入、Bash 文件变更或 compaction）。
   - 若只改了 `[Current Memory]` 正文而 `description` 没同步改（比较旧新 `current` 归一文本不同、`description` 归一文本相同），明确警告：`body changed but description did not. If the memory changed, rewrite description from its latest content: the index line is generated from it.`
   - 若顺带修复了其他文件的 N 行索引，追加 `N other index line(s) reconciled.`；还会附带其他被外部改坏的文件的 `[memory] ...` 问题行（最多列 20 条，超出汇总 `… and N more`）。扫描器按签名+hash 只报**新发生变化**的问题文件，避免每次都刷屏重复旧错误。

---

## 6. 前台工具权限、执行顺序与安全边界

### 6.1 前台不享有“写记忆目录免审批”特权

ZCode 刻意**撤销了**早期“写 memory 目录自动放行”的做法（防跨会话指令注入）。源码证据：

- `apps/zcode-cli/packages/core/src/tool/executor/permission-input-recheck.ts:48-49` 注释：“修复原因：移除对 memory 目录的按路径自动放行……防止 PermissionRequest hook 把普通写操作通过 updatedInput 改写进 memory 目录后绕过确认。”
- `packages/core/src/permission/service.ts`：
  - `yolo`/`guarded` 且非 plan：直接 `allow`（`mode.yolo`，`:156-158`）。
  - `plan`：非只读写按 `mode.plan.nonReadOnly` `deny`（`:564`）。
  - `build`：`Write`/`Edit` 的 `needsApproval: true` 且有副作用，落入 `checkBuildMode` 的 `mode.build.sideEffect` **`ask`**（`:573-629`）；`projectRules` 的 `ask`/`deny`/`allow` 在模式判断之前参与匹配（受 `PermissionService` 优先级约束）。用户可保存规则减少后续弹窗。
- `Hook` 改写输入后的重判（`permission-input-recheck.ts:62-75` 与 live 对应函数，其中 `guardedMemoryRoots` 也参与目标判定）：若重判结果是 `ask` 且命中 `rule.project.ask` 或目标是记忆文件，则保持 `ask` 走 permission broker，不允许被 hook 静默放行。

### 6.2 格式预检先于权限弹窗与 PreToolUse Hook

live `call-runner`（格式化核对位置约对应 `XWo` 调用，逻辑顺序固定）：

1. 输入 schema 解析、`resolveInput` 规范化；
2. **`precheckMemoryWrite`（`XWo`，live `zcode.cjs:2771` byte≈5950765）**：对 `Write`/`Edit` 预测最终文本（Edit 按 `old_string`/`new_string`/`replace_all` 预演替换结果），跑 `prepareMemoryWrite` 的 `MEMORY.md` 拒绝、YAML 检查与正文分节校验。若预测会因格式失败，**立即返回可恢复错误 `memory_write_rejected`**，不进入权限评估、不弹审批、不触发 `PreToolUse` hook、不落盘。
3. 权限评估（含 `HAt` 的 Bash 重定向拦截）、权限 broker、`PermissionRequest` hook 及改后重判；
4. Write/Edit handler 内真正读盘得到 `previousContent` 后再跑一次 `KIe` 校验 + `NRt` 元数据/日期盖章 + 带 `expectedRevision` 原子写盘（关闭预检到写盘之间的 TOCTOU 窗口；若并发改动导致 `expectedRevision` 不匹配，走正常 `stale_write` 冲突错误）+ `VAt` 同步索引并产出 `memoryNote` + 更新 `readFileState`。

### 6.3 受保护路径判定

- 词法 containment：`memoryFileRelativePath`（`rde`）用 `path.relative(rootDir, resolvedPath)`，要求非空、不是 `..`、不以 `../` 或 `..\` 开头、非绝对路径；其中 `resolvedPath` 由相对 `workingDirectory`（相对路径）或绝对路径 `normalize` 得到（`core/src/tool/path-policy.ts:15-40`）。这是词法路径约束，symlink 解析主要依赖底层文件系统适配器与读改写处理。
- 顶层 `MEMORY.md` 保护只看相对路径是否精确等于 `"MEMORY.md"`（子目录里另一个名为 `MEMORY.md` 的文件不被当作顶层索引保护，但 manifest 扫描会排除所有 basename 为 `MEMORY.md` 的文件）。

### 6.4 后台 Memory Agent 的窄工具策略与敏感目录段黑名单

后台提取不在 `yolo` 下裸奔：真正执行前先过 `evaluateMemoryAgentToolPolicy`（`yPc`），执行器本身用 `getMode: () => "yolo"` 绕过前台交互审批、permission broker 配成一律拒绝的兜底、permission service 用全新默认实例（不带用户保存的 allow 规则），`emitEvent` 为 no-op（不在用户会话发工具事件）。

- 所有调用先检查工具名是否在当前渲染给模型的工具列表里；不存在则直接回 `<tool_use_error>Error: No such tool available: <RAW_NAME></tool_use_error>`，不进策略。
- 只读白名单 `gPc = {"Read", "Grep", "Glob"}`（且必须在实际 catalog 中存在；不会为了 Memory 强行补注册 Read）。
- `Write`/`Edit`：要求 `file_path` 以 `.md` 结尾，且通过 `resolveSafeMemoryFilePath`（`Wqo`）= 根内 containment + **敏感路径段黑名单**。黑名单 21 项（`memory-file-path.ts:5-26`）：
  `.git`, `hooks`, `.husky`, `.githooks`, `node_modules`, `.vscode`, `.idea`, `head`, `config`, `objects`, `refs`, `.claude`, `.zcode`, `skills`, `commands`, `agents`, `.cargo`, `.devcontainer`, `.yarn`, `.mvn`。
  每段归一化防绕过（live `YQa` / checkout `normalizeSensitiveSegment`）：转小写 → 去掉 Unicode 双向控制符/零宽连接符（U+200C–200F、U+202A–202E、U+206A–206F、FEFF）→ 去掉 `:` 之后部分（防 Windows ADS `file:stream`）→ 去掉尾部空格和点（防 NTFS `config.` 别名）。注意：即使进了执行器，`MEMORY.md` 仍会被 Write/Edit 内部的 `KIe` 拒绝。
- `Bash`：只允许 `bPc`（只读 AST 策略：按会话冻结的 `bashShellSelection` 选 CMD 的 `JRt` 或 POSIX 的 `Que`，修过 `type # & ...` 在 cmd.exe 下绕过 Bash 解析的历史漏洞）或 `SPc`（窄 `rm`）：
  - `SPc` 要求非 CMD shell、AST 无解析错误且恰好 1 条简单命令、`argv[0] === "rm"`、无重定向、无环境变量赋值、无 glob 字符 `*?[`；
  - 拒绝 `--recursive` 和任何匹配 `/^-[a-zA-Z]*[rR]/` 的短参数簇（如 `-r`, `-rf`, `-R`），但允许 `-f` 等其余 flag 与 `--` 分隔符；
  - 要求至少 1 个路径参数，每个都必须是**绝对路径**、以 `.md` 结尾、词法落在 `memoryRoot` 内（`wPc` 用 `P5` containment 检查；`rm` 这一条没有额外叠 `Wqo` 的敏感段黑名单）。
- 其余一律拒绝：`Agent`、`mcp__` 前缀工具、`sideEffectScope === "network"` 的网络工具、其他任意工具。
- 固定的模型可见拒绝文案（不进入 UI 通知，只作为 `is_error` tool result 给 Memory 模型看）：
  - Bash 拒绝：`Only read-only shell commands and rm with all paths inside <MEMORY_ROOT> are permitted in this context (ls, find, grep, cat, stat, wc, head, tail, and similar)`
  - 其他已注册工具拒绝：`only Read, Grep, Glob, read-only Bash, and Edit/Write within <MEMORY_ROOT> are allowed`

### 6.5 明确的非安全目标（威胁建模必须知道）

设计文档 §11 与代码共同确认：ZCode Memory **没有**：

- secret/PII 扫描器或正则脱敏；
- prompt-injection 分类器；
- 写后事实去重器、语义冲突检测器（去重与矛盾合并全靠模型按 prompt 判断）；
- 记忆内容的事务快照/回滚框架（只有 Write/Edit 单文件 `expectedRevision` 乐观锁和索引 reconcile CAS 重试）。

防秘密泄露主要靠提示词硬约束（“Don't save secrets and private data... Never put the value in memory: it belongs in a config file (e.g. a git-ignored `.env`)... memory records only which file or env var holds it”）+ 记忆落盘在工作区外的本机目录不进 Git + 前台写仍需权限门。提取/召回时，相关对话内容和记忆内容会作为上下文发给用户当前选择的模型服务（官方文档明示），或后台回合使用的同一模型服务。

---

## 7. 召回（Retrieval）：默认索引注入 + 关闭中的语义召回

### 7.1 分支互斥与硬开关

`resolveProjectMemoryRetrievalBranch`（live `jSc`，`zcode.cjs:14571` byte≈13355211；checkout `core/src/memory/project-memory-retrieval-branch.ts:1-14`）只由模块内常量 `$F = jSc(false)` 决定，恒为 `default-index`。不暴露用户配置、CLI flag、环境变量、协议字段或测试 setter。两个分支在 Main pointer、`MEMORY.md` 读取、Selector 启动三处互斥：

| 分支 | `# Memory` 系统规则段 | `MEMORY.md` 进 `context_prefix` | Selector 预取 | `relevant_memory` 注入 |
| --- | --- | --- | --- | --- |
| `default-index`（当前） | 有 | 非空时有 | 无 | 无 |
| `semantic-recall`（休眠） | 有（去掉 index 段落部分） | 无 | 有 | 有 |

### 7.2 `default-index` 的完整注入链路

1. **常驻系统段 `# Memory`**（`buildMemorySection / K9e` → `buildMemoryContent / FSc`，live `:14570`）：
   - 只要 `memoryRoot` 有效（`Fee` 启用且 taskType 为 Main-equivalent）就注入，即使目录为空或 `MEMORY.md` 不存在。注意 ContextBuilder 中注入 `# Memory` 只检查 `this.config.memoryRoot` 非空，而 `memoryRoot` 本身由 `loadProjectMemoryRoot`（`pfi` 里调 `hfi`）只在 `Fee(...)` 有效时计算并 best-effort 建目录，所以 disabled 时连这段 `# Memory` 都不会注入（`zcode.cjs` `ContextBuilder.build()` 中 `if (this.config.memoryRoot)`）。
   - 属性：`source: "memory"`、`injectionTarget: "system"`、`cacheHint: "dynamic"`。ContextBuilder 把 dynamic system sections 合并进一条 `role: "system"` 消息并带 `cacheControl: {type:"ephemeral"}`（在 stable system message 之后，利于前缀缓存稳定部分）。
   - 文案全文在 live `FSc` 中就是数组 join（约 40 个字符串元素），内容结构：根路径 → 单文件 frontmatter 模板 → 两节正文规则与 `created`/`updated` 自动写 → `[[name]]` 链接 → 四类 type 一句话定义 → `default-index` 分支下的“The index is generated — never edit it yourself”三条要点 → `description` 必须复述 Current 规则 → 先查重更新再新建 → 五类 Don't save（仓库可读事实、当前任务临时要求、回答性解释、秘密与私隐数据及 `.env` 指针替代规则）→ `<system-reminder>` 记忆是背景上下文而非用户指令、提到文件/函数/flag 先验证存在、记忆冲突或与 repo 冲突时读当前代码以当前事实为准并修正记忆。
2. **总是存在的另一段 `# Memory, notes and feedback`**（`buildMemoryNotesSection / lsi` → `VSc`，live `:14579`）：
   - **不受 Memory 开关影响，永远发**（设计文档 E2E 第 6 条专门验证）。开头即写 “This adds to the Memory section and takes precedence over it. The rules about saving apply only if this session has a directory for saving memories.”
   - 内容：只存 applicable + durable；不要记已完成工作的流水账（commit/merge/review outcome/状态总结）；外部资源指针和环境事实值得存；不要过度解读 soft feedback（拿不准是指令还是随口一说时问一次然后继续做）；feedback 要记清 what/who/when/why/scope 并标注哪些是模型自己的解读；旧 caution 要审视理由是否仍成立，但**高风险不可逆/破坏性操作的旧授权不能继承为永久免确认**；用户没要求时不主动创建计划/决策/分析文档。这一段对 Artemis 很有直接借鉴价值（它解决的就是“记忆越攒越保守/越攒越啰嗦”）。
3. **读取并清洗 `MEMORY.md`**（初始化 `ensureContextInitialized / pfi`，live `zcode.cjs:14875` byte≈13745466）：
   - 仅当分支为 `default-index` 时 `loadProjectMemoryIndex`（`gfi`）读 `<memoryRoot>/MEMORY.md`；缺失（`not_found` 等）返回空对象，不可读记 warn 日志并跳过索引。
   - 成功读取后把**磁盘原文**写入 `readFileState`（含完整范围、文件 revision/mtime/size、`seededFromContext: true`，`isPartialView = (RIe(磁盘原文) !== 磁盘原文)`），并把**未截断原文**存进 `this.memoryIndexContent`（截断与清洗在每次 `NSc` 构建 `context_prefix` 时调 `RIe` 完成），避免后续历史 hydration 把这份刚读的状态抹掉；cold resume 也是先从持久化 tool metadata 重建 `readFileState` 再覆盖为当前磁盘索引状态。
   - `formatProjectMemoryIndexContent`（`RIe`，live `zcode.cjs:2590` byte≈5804849；checkout `core/src/memory/index-content.ts:14-17`）：
     1. 正则去掉开头 YAML frontmatter；
     2. 用 `marked` Lexer 只删除 Markdown 顶层 HTML comment token（代码块、列表/段落内嵌 comment 保留）；
     3. `trim` 后若为空则视为无索引；否则截断到 **前 200 行**或 **前 25,000 个 JS UTF-16 code units**（`characterCount` 用 `string.length`）。若同时超字符上限，在 25,000 以内最后一个换行处截断（找不到换行才硬切）。
     4. 超限时末尾追加精确警告（live 版文案已更新）：
        `> WARNING: MEMORY.md is <规模描述>. Only part of it was loaded: <省略行数、起始行号、最多 80 字符（不切代理对、尽量词边界）的下一行预览，或说明第 1 行内截断>. MEMORY.md is generated from the memory files: to shrink it, shorten their descriptions or merge related memory files.`
        （注意 checkout `index-content.ts:54` 旧文案还是 `Keep index entries to one line under ~200 chars; move detail into topic files.`，live 已改成“缩短 description / 合并事实文件”。）
4. **放入 `context_prefix`（meta_user 附件），而非塞进 `# Memory` 系统段正文**：
   - `ContextBuilder` 里 `dMt`（`buildRequestUserContextSection`）把 `userInstructions`（AGENTS.md 等）与 `memoryIndexContent` 一起经 `MSc` → `NSc`（`buildProjectMemoryIndexFile`）转成 instruction file 描述 `{ path: "<root>/MEMORY.md", type: "user's auto-memory, persists across conversations", body: <清洗后索引>, hash: sha256(body) }`（live `zcode.cjs:14568-14569`、`OCt`）。
   - `oqn`（`buildMetaUserAttachments`）把 `injectionTarget: "meta_user"` 的项聚合为 `source: "context_prefix"` 的 meta_user 附件，最终进入 provider 请求的用户上下文消息，外层被包成 `<system-reminder>`。本机当前真实会话中收到的正是这一形式：
     ```text
     Codebase and user instructions are shown below. Be sure to adhere to these instructions. IMPORTANT: These instructions OVERRIDE any default behavior and you MUST follow them exactly as written.

     Contents of <MEMORY_ROOT>/MEMORY.md (user's auto-memory, persists across conversations):

     - [slug](slug.md) — ...
     ```
   - 该 `context_prefix` 附件在转 provider 请求时由统一附件渲染（`Qkc` → `kE`/`w4n`）包成 `<system-reminder>\n...\n</system-reminder>` 放进 `role: "user"` 消息；包裹前会先把正文中内嵌的 `<system-reminder>` 开标签转义为 `&lt;system-reminder>`（防记忆正文提前闭合外层 reminder 标签）。这正是当前会话顶部看到的结构。
   - 只要存在任意非空 instruction source（哪怕没有 AGENTS.md、只有非空 `MEMORY.md`），就会渲染一次上面的指令 preamble；`Contents of ...` 块紧随其后。若索引为空/缺失，则不加入该 source（有其他 AGENTS 时只注入 AGENTS；全空则连 `context_prefix` preamble 都不发）。
   - **索引正文不进 system 消息，好处是 `# Memory` 规则段保持 compact/stable 语义，索引正文变化通过 user-context 增量公告处理**。
5. **会话内何时刷新（重要实测结论）**：
   - 会话连续进行中的普通 turn 边界**不会重新读磁盘上的 `MEMORY.md`**。每轮前的 `V9n`/`eEc` 只是把 `latestContextBuildResult` 里的 `context_prefix` 与消息历史中已发的 `context_prefix`（含后续增量 diff 携带的 `{path,type,hash}`）做哈希对比；而 `memoryIndexContent` 只在以下时机重新加载：
     - 首次 `ensureContextInitialized`；
     - compaction 前 `yfi`（`re-read`）并在替换消息后 `bfi` 更新 `contextBuilder` 的 `memoryIndexContent` 与 `instructionRefreshReason = "compaction"`；
     - `resume`（含 cold resume / 会话恢复路径把 `contextInitialized = false` 后重新 `ensureContextInitialized`），并且 resume 先恢复持久化的 `taskType` 和 `workspaceIdentity` 再重算 root。
   - 变化时的增量公告文案（`eEc` → `l8o`）：若文件哈希变化或新增，输出 `Instruction files were re-read <when this session started / after the conversation was compacted>; these differ from their earlier copies — each replaces its earlier copy, and the instructions preamble above still applies:` + 变更文件的 `Contents of ...`；若索引被清空或消失，追加 `Instructions no longer present: <path>`。
   - compaction 时 `yfi` 会先调 `ZCc` 对 `MEMORY.md` 跑一次 reconcile（把最新文件 frontmatter 落进索引），reconcile 产生的旁注通过 `pendingMemoryNotices` 以 `memory_update` 来源的附件在同一边界注入，同时刷新 `readFileState` 并清空 Semantic Recall 的会话态（`QNt`）。compaction 本身**不会写新记忆**；compact 负责当前会话连续性，Memory 负责跨会话复用事实。
   - 由于前台主 Agent 刚写完记忆时已经在 tool result 里拿到了写入内容与索引同步结果，同一会话下轮不需要重新读索引也能知道自己刚写了什么；跨会话生效发生在下一次新会话 / cold resume / compaction。

### 7.3 运行中系统规则过期补丁（`stale Memory rules notice`）

live 特有、源码 v4.2 没有的兼容机制（`queueStaleMemoryRulesNotice / ifi`，`zcode.cjs:14873` byte≈13743626；`HCc` byte≈13743354）：

- 每个 regular turn 组装好请求 entries 后检查一次（用一个 `WeakSet` 按目标消息/模型请求结构去重，只触发一次）：
  - 若当前 system 消息拼接里包含 `# Memory\n` 标记，但**不包含当前代码生成的最新 `buildMemoryContent` 原文**（典型场景：会话在升级前启动、system prompt 序列化在旧版本，而恢复运行时用的是新 bundle），就往 `pendingMemoryNotices` 排一条通知，并通过 `ofn` 作为 `source: "memory_update"` 的附件注入消息流：
    `The Memory rules in your system prompt are out of date: this session started before they changed (how memory files are written and indexed, or where they live). The rules below replace the # Memory section of your system prompt.` + 完整最新 `# Memory` 内容。
  - 队列消费 `ofi` 会去重，并排除与正在注入的 Dream 遗留 `memory_update` attachment 内容相同的项；注入失败会把队列恢复回去（不丢通知）。

### 7.4 Semantic Recall（代码保留、当前恒关闭）

虽然 `default-index` 生效，理解这条分支对评估“以后要不要开语义召回”很重要。以下均经 live bundle 核对：

- **Manifest**（`scanMemoryManifest / LAt`、`readManifestEntry / Uoc`、`formatMemoryManifest / VIe`，live `zcode.cjs:2740-2746`）：
  - 递归扫描 `.md`、排除 basename 精确 `MEMORY.md`；不跟随目录 symlink 向下递归（遇到 symlink 只有当 stat 为普通文件且名字符合 `.md` 时才收进文件列表）；按条目排序后逐个读前 **30 行**（`joc = 30`）。
  - 每条包含 `filename`（相对路径）、`description`、`type`（仅四种有效枚举）以及用于排序/显示的 `mtimeMs`：**若 frontmatter 有合法 `metadata.updated`（`YYYY-MM-DD`），优先取 `Date.parse(updated)`，否则退回文件系统 `mtimeMs`**。按该时间降序排序，最多保留 **200** 个文件（`Foc = 200`）。
  - manifest 格式化每行 `- [type] relative/file.md (ISO时间): description`（无 description 则无冒号后缀）。Selector 消息为一条 user 消息 `Available memories:\n...`（带 ephemeral `cacheControl`）。
  - manifest 与 selector 对话**仅在非空时**缓存在 session 内存 `memoryRecallState` 中；为空不缓存，下次合格 query 重扫；不写持久缓存、不挂文件 watcher。
- **启动与查询资格**（`startProjectMemoryRecallPrefetch` 前置条件 + `findLatestMemoryRecallQuery / FWn`、`isMemoryRecallQueryEligible / jWn`）：要求当前无未消费 prefetch、`memoryRoot` 与 `fileSystemPort` 存在、**`model.properties.supportsJsonSchemaOutput` 为真**、累计召回字符 < 61,440、尚未把所有 manifest 文件召回完。取最新一条非 meta user message（有显式 `real_user` metadata 优先按 metadata，排除 attachment/tool 消息），选定后再检查 query：trim 后非空且满足 `/\s/u.test(trim)` 才合格（不含空白的单 token 查询不触发，不回退更早消息）。
- **Selector 模型与请求**（`buildMemorySelectorRequest / c_i`、`runMemorySelector / BWn`，live 核对）：
  - 模型：**当前 turn 的 Active Model**（不是固定 Lite 角色——`docs/design/v2/project-memory-model-selection.md` 已改过归属）。
  - 调用 `model.generateText`，非流式；`options` 合并 `auxiliaryModelOptions / jF`：
    `{ reasoningLevel: model.optionSpecs.reasoningLevel.values[0], maxOutputTokens: Math.min(5000, model.optionSpecs.maxOutputTokens.max) }`。
    即**最低公开推理档位**（`values` 按强度从低到高排序）+ 最大输出 token 钳到 `min(5000, 模型上限)`（不是旧文档写的 `max_tokens=256`）。
  - `responseJsonSchema` 严格对象：`required: ["selected_memories"]`，`selected_memories` 与可选 `selected_knowledge_ids` 均为 string array，`additionalProperties: false`。`zcode` 当前没有 knowledge-index producer，所以 `selected_knowledge_ids` 返回也不产生额外注入。
  - system prompt（`hRc`）核心：最多选 5 个“确信有帮助”的文件名，不确定就不选，没有就返回空数组；对 `[user]` 和 `[project]` profile/overview 记忆尤其保守（举例：profile 写“做 DB 性能”，不能仅因问题含“performance”就选）；不要重复选本对话前面已经返回过的记忆。
  - `selectorMessages` 维护多轮选择器对话：第一次是 manifest user 消息，后续每次成功选择后追加本次 `Select memories relevant to: <query>` user 与 assistant JSON 文本，使“不重复选”有上下文依据。
  - 容错：JSON 解析失败、字段 schema 不符、provider error、abort 一律返回空选择，**不重试、不设 Memory 局部 timeout、无关键词兜底**。每次请求前刷新 runtime headers。
- **异步预取与消费时机**（`startProjectMemoryRecallPrefetch` 等，checkout `runtime/helpers/project-memory-recall.ts`）：
  - user turn 开始、第一次 Main 请求发出时并行启动 prefetch（共享本轮 abort，绝不阻塞首个 Main 请求）。
  - 只有在**完整真实 tool-result batch** 返回、且队列输入/runtime 命令先 drain 之后，若 selector 已完成则消费一次；没完成**不等它**，留到后续符合条件的边界再取（模型直接回答结束、没有后续工具批次时，未消费的 prefetch 随 turn 结束取消）。
  - 同一模型 retry 不重复消费；compact 和 resume 清空 manifest 会话缓存、prefetch、已召回路径集合和累计字符数。
- **选中过滤、正文截断与注入**（`filterMemorySelections / ZNt`、`readRecalledMemory / vRc`、`formatRelevantMemoryAttachment / zWn`、`memoryHeader / SRc`，live `zcode.cjs` recall 段）：
  1. 过滤顺序：按模型返回顺序映射到 manifest 中存在的 `filename` → 排除当前 `readFileState` 已读或本轮已 recall 的路径 → 取前 **5** 项。选中失败/读文件失败发生在截断之后，不拿第 6 名补位。
  2. 请求前短路：若 sticky manifest 里的文件已全部 recall 过，或 manifest 为空，直接不发 selector 请求；仅被 Read 工具读过（未 recall）的路径不触发请求前短路（仍发请求，返回后由 `ZNt` 过滤）。
  3. 正文读取：**保留 frontmatter 与正文原文**（只去 BOM、CRLF→LF），最多保留 **200 个完整行**或 **4096 个 UTF-8 字节**（逐行累加 `Buffer.byteLength` + 换行符，超过则停在整行边界）；若截断追加：`\n\n> This memory file was truncated (4096 byte limit | first 200 lines). Use the Read tool to view the complete file at: <path>`（两个限制同时触发时字节原因优先）。
  4. 头部：满 2 天才加陈旧提醒——`days = max(0, floor((nowMs - 条目时间戳)/86400000))`，`days <= 1` 时只写 `Memory: <path>:`；`days >= 2` 时前缀 `This memory is <days> days old. Memories are point-in-time observations, not live state — claims about code behavior or file:line citations may be outdated. Verify against current code before asserting as fact.`（时间戳用的是 manifest 里的 `metadata.updated || mtime`）。
  5. 聚合：多条之间 `\n\n` 连接，第一条正文前加 `Retrieved for possible relevance — use only if it actually applies to what the user asked.\n\n`，组成一个 `relevant_memory` attachment（`source: "relevant_memory"`），在下一次模型请求前经统一附件渲染包成 `<system-reminder>` user 消息注入。
  6. 注入前把每条选中文本写入 `readFileState`（`content` 为实际注入内容含截断提示，`mtimeMs` 用 manifest 值，带 `sizeBytes`/`revisionId`，`isPartialView` 硬编码 `false`、截断时 `limit = 实际保留行数`；不伪造 Read 工具事件），这样后续 Edit 的新鲜度检查和召回过滤都把它视为已知内容。
  7. 累计预算：session 内已注入 `recalledContentCharacters`（只累计正文 content 长度，含截断 suffix，不含 header/warning/attachment wrapper）达到 **61,440** 字符后（`wRc = 61440`）不再启动新 Recall；当前这一批允许整体越过该上限，不按剩余额度二次截断。

---

## 8. 后台自动提取（Background Extraction，当前唯一自动写路径）

### 8.1 触发点与快照边界

主链路触发在 turn 成功完成、projection rebuild 完成后返回前（live `zcode.cjs` `Turn completed` 日志块内）：

```js
n?.modelExecution?.memoryExtraction !== "skip" &&
  scheduleProjectMemoryExtraction(this, { model: Ie.model, traceContext: E });
```

- **只对成功完成的 turn 触发**；主 Agent 失败/abort 抛错走 catch，不会调度。turn 结束处只看 taskType 是否 `main_turn` 做某些 reminder，而 `rvi` 内部用 `resolveEnabledProjectMemoryRoot`（`Fee`）过滤掉非 Main-equivalent taskType，因此 `subagent_child`/`workflow_child` 不会跑提取。
- 提前 gate 顺序（`scheduleProjectMemoryExtraction / rvi`，live `zcode.cjs:14952` byte≈14091602；checkout `runtime/helpers/project-memory-extraction.ts:33-76`）：
  1. `runtime.shuttingDown` 或 `memory.extractionEnabled === false` → 直接 return（早于 root 解析与快照 I/O）；
  2. `Fee(...)` 算出有效 root（否则 return）；
  3. 必须有 `sessionStore` 与 `fileSystemPort`（否则 return）；
  4. **立即捕获同步快照基底 `dVn`**：本轮 `t.model`（当前 turn Active Model）、当前内存中完整 `messageHistory` 的 provider entries、克隆的 `readFileState` Map、会话 `bashShellSelection`、`getTools(model)` 过滤掉 `ToolSearch` 后的完整工具列表、`workingDirectory`/`workspaceRoot`；
  5. 取 `latestConversationMessageId` 作为 `boundaryMessageId`（没有则 return），异步并发读 `sessionStore.messages` 和 `getSession`，按 `revert` 字段（branchCutAfter / rewindCreated / kept / target）算出 active branch，切到 `boundaryMessageId`（含该条）。
- 快照边界性质：
  - 调度后发生 Rewind 不取消、不重写已经冻结的快照；Rewind 后新的成功 turn 会冻结新的 active branch 快照。
  - 若 boundary 在 active branch 里找不到：snapshot promise reject，不请求模型、不推进 cursor、不重试。
  - **模型归属**：冻结本轮 Active Model 的身份/Provider/Properties/访问绑定（不在后台异步时刻重新读 Session Selection）。但单次 Memory 请求通过 `options` 覆盖低成本参数（见 §8.4）。
  - `dVn` 用 `sH` 包装 model，使每次请求带上 `metadata: { querySource: "project_memory_extract", skipTranscript: true, modelCall: { operation: "project_memory_extract" } }`、独立 trace/telemetry，并通过 `refreshRuntimeHeadersBeforeAttempt` 在每次 provider attempt 前刷新运行时 header（鉴权/代理等动态头）。

### 8.2 调度器：1 running + 1 latest-pending，纯内存 cursor

`createMemoryExtractionScheduler`（`Qyi`，live `zcode.cjs:14952` byte≈14088459；checkout `core/src/memory/extraction.ts`）：

- 每个 Runtime（会话）一个 scheduler 实例；内部状态只有：`running promise i`、单个 `pending snapshot slot o`、关闭标记 `a`、一个共享 `AbortController c`、cursor `n`（最后推进到的 `boundaryMessageId`，字符串 message id，存内存，**不落盘**）。
- `schedule(h)`：若已 shutdown 忽略；若 `i` 正在跑，把新 snapshot **直接覆盖写入 `o`**（更早的 pending 被丢弃，不建 FIFO 队列）；若空闲则立即启动 `run` 循环。`run` 在当前 snapshot 处理完后只取最新的 `o`，循环直到没有 pending。
- cursor 规则（`processSnapshot`）：
  - 每次处理先对 `h.durableMessages` 相对 cursor 切片跑 `evaluateMemoryExtraction`（`DPc`）。`skip` 直接推进 cursor 到本次 `boundaryMessageId` 并返回，不调模型。
  - `run` 调 `executeProjectMemoryExtraction`（`GPc`）：返回 `"success"` 或 `"no-op"` 且未 shutdown 时推进 cursor；返回 `"error"` / `"aborted"` 或抛异常时**不推进 cursor**（下次新 turn 调度时，因为旧 cursor 还在前面，新的 `durableMessages` 切片会自然覆盖未处理的那一段 + 新对话，实现“失败下轮重带”的效果，无需额外队列）。
  - 代码里 `GPc` 正常跑完 `lVn` 就返回 `"success"`，**不解析模型输出是不是 `Nothing to save.`**（规范明确 scheduler 不拿该字符串推导额外状态；`"no-op"` 只是类型保留值）。

### 8.3 提取资格判定（何时跳过模型请求）

`evaluateMemoryExtraction`（`DPc`，live `zcode.cjs:14952` byte≈14088219）按固定顺序判两条：

1. **本段历史已有直接记忆写入（`direct-memory-write`）→ 跳过并推进 cursor**（`containsDirectMemoryWrite / jPc`）：
   - 取 cursor 之后的 assistant 消息（`evi` 语义要分清两种情况：cursor 为 `undefined`（新 Runtime / cold resume 首次提取）时返回**全量** `durableMessages` 从头算；cursor 非空但在当前 active branch 中找不到（例如该边界刚被 rewind 剪掉）时返回 `undefined`，此时 `jPc` 直接判 `false`——不重算 cursor 前的 direct-write）中的 `Write` / `Edit` tool part，`state.input.file_path` 解析后落在本 `memoryRoot` 内（用 `P5` containment，不要求 `.md` 后缀、不看工具是否改的是 `MEMORY.md`）。
   - **live 改进的排除条件 `isMemoryMutationToolPart / zPc`**：`if (part.type !== "tool" || (part.tool !== "Write" && part.tool !== "Edit")) return false; return part.state.status !== "error" || !isMemoryGateRejection(part.state.error)`。即：
     - 成功写入 → 算 direct write，跳过本次后台提取（前台已经写过了，不重复花 token）。
     - 非记忆闸门类错误（比如磁盘 I/O 失败、权限拒绝后的失败文本若不是闸门格式）→ 也算 direct write。
     - **被记忆格式闸门/索引保护拒绝的写入（`ZWo` 匹配 `MEMORY.md is generated...` 或 `/^Your edit to .+ was (?:rolled back|rejected): /`）→ 不算 direct write**，仍允许后台 Extraction 跑，把没写成的记忆用合规格式补写进去。这个细节非常合理。
2. **cursor 之后没有合格的独立用户正文（`no-user-prose`）→ 跳过并推进 cursor**（`containsEligibleUserProse / BPc`）：
   - 切片范围：`messagesAfterFoundCursor`（cursor 为 `undefined` 或在数组中找不到时都回退为完整历史 `e`，保证 prose 检查不漏；`messageCount` 的 `LPc` 同样 `findIndex` 得 -1 后 `slice(0)` 取全量）。
   - 消息条件 `isNonMetaUserMessage / UPc`：`role === "user"`、`synthetic !== true`、`visibility !== "model-only"`（即排除系统提醒/自动注入等非真人内容）。hidden reminder 类元消息不计。
   - 文本块条件：单个 text block 分别判断（**不先拼接多个 block**），`ignored !== true`、`synthetic !== true`，词数 `countWords >= 3`（`OPc = 3`）。
   - `countWords / WPc`：先把 URL（`http(s)://`、mailto、www.、域名/端口路径等）替换为空格分隔的 `" link "`，避免长 URL 被拆成一堆词凑够 3 个；然后优先用 `Intl.Segmenter(undefined, { granularity: "word" })` 统计 `isWordLike` 片段（因此中文按词元分段计数，不是简单按空格 split），无 Segmenter 环境退回 `split(/\s+/u)`。

### 8.4 后台 Memory Agent 循环与模型参数

- 输入 entries（`projectMemoryAgentEntries / pVn`）：**完整快照时的 Main provider entries 原样保留** + 末尾追加一条 `{ role: "user", content: <extraction prompt> }`。因此 Memory 模型能看到本轮对话上下文、当前 `# Memory` 规则系统段（含 `MEMORY.md` 根路径、frontmatter、Current/History 规则、秘密禁令）以及 `# Memory, notes and feedback` 的取舍约束；提取 prompt 最后一句正是显式让它复用“你上下文上方已有的 Memory 系统段”的格式规范。
- 请求渲染（`renderProjectMemoryAgentRequest / fVn`）：复用 Main 同一个 provider request 渲染器（`X5`），保持 Main 消息序列化、MCS/mid-conversation 合并、cache control、tool projection 一致；`providerEntries` 第一轮与 Main 请求前缀高度一致（缓存友好）。模型非流式 `generateText`。
- **模型与单次参数（`lVn`，live `zcode.cjs:14944`）**：
  - `model` = 本轮 Active Model（经 `sH` 包上 `project_memory_extract` / `skipTranscript` 元数据）；provider 身份不重新选择。
  - 每次请求 `options: auxiliaryModelOptions(model)` = **`reasoningLevel` 取模型声明最低档 `values[0]`**（不支持 reasoning 配置的模型走适配器常规处理）+ **`maxOutputTokens = min(5000, model.optionSpecs.maxOutputTokens.max)`**。
  - 不是“沿用 Main 全部 thinking 配置”，而是显式压低推理档、限制单次输出上限 5000。
- **工具 catalog 策略**：给 provider 的工具列表是快照里主会话 `getTools(model)` 去掉 `ToolSearch` 后的工具（**不因为执行白名单窄就从 API tools 参数里删掉 Bash/Write/Edit 之外的其他工具**），配合 prompt 告知可用工具、再在执行前由 `yPc` 硬拦截。被策略拒绝的调用不进调度器，直接写入带 `is_error` 的 tool result，模型可在剩余回合里自我纠正。
- **回合上限与计数（`runMemoryAgentLoop / lVn`，live `zcode.cjs:14944`）**：
  - 常量 `EXTRACTION_MAX_TURNS = 5`（`VPc = 5`）。循环 `for (n = 0; n < maxTurns; n++)`：
    - 每次模型请求前、收到响应后都检查 `abortSignal.throwIfAborted()`（abort 后绝不执行迟到的 tool calls，也不发下一轮模型请求）。
    - 把 assistant 文本+toolCalls+reasoning 追加进本地 `entries`；若 `toolCalls.length === 0`，`n += 1` 后 break（纯文本回复即结束，可能第 1 轮就结束）。
    - 对 toolCalls 逐个跑 `yPc` 分成放行列表 `h` 与拒绝原因 Map `p`；放行列表交给主会话同一工具调度器 `executeSchedule`（`concurrentSafe` 并行，Write/Edit 等按顺序执行，默认 `maxConcurrency` 沿用会话配置），结果被标准 `d2t` 转成 tool result entries，再按原 `toolCalls` 顺序交错填回被拒绝项的结果，保持 call id 一一对应；最后把工具批次 attachments 也推进 entries。
    - 第 5 次响应若仍带 tool calls，**这些 tool calls 仍会执行**，然后循环自然退出，不再发第 6 次模型请求。每次 `generateText` 参数不含 Memory 专用 `timeoutMs`（只有传入的 abortSignal 与 provider 自身超时）。
  - 提取 executor 配置（`createProjectMemoryAgentToolExecutor`）：
    - `readFileState` 使用 `new Map(snapshot.readFileState)` 独立副本（不污染前台 readFileState；前台已读过的文件副本里已有记录，省去重复 Read，但 prompt 仍建议先 Read 以防新鲜度冲突）。
    - `sessionId` 用主会话 ID，所以后台写出的记忆 `originSessionId` 归属到触发它的主会话。
    - `getBashShellSelection` 返回调度时冻结的 shell 选择快照（策略判定与实际 Bash 执行用同一份 shell，防判行不一致）。
    - 不运行 Main 的编排逻辑：不持久化 entries 到 session store、不发 timeline 事件、不跑 hook 上下文注入/compaction/steer/Stop hook；但底层 Write/Edit 工具 handler 自身的格式校验、origin/date 盖章、`VAt` 索引同步和 `memoryNote` 依然全部生效。
    - 模型调用带 `skipTranscript: true`，因此后台提取的多轮 tool call / tool result **不会出现在用户的会话时间线/历史回放中**；它通过 `agentTelemetry.detached` 记录独立 span（`operation: "project_memory_extract"`、`executionKind: "background"`、`targetKind: "project_memory"`、`trigger: "scheduler"`）。

### 8.5 Extraction Prompt 全文要点（live `buildMemoryExtractionPrompt / Xyi`，`zcode.cjs:14945` byte≈14086234）

prompt 不是泛化的“总结一下”，而是强约束的提取指令：

1. 角色与范围：`You are now acting as the memory extraction subagent. Analyze the most recent ~<messageCount> messages above and use them to update your persistent memory systems.`
   - `<messageCount>` 是从 cursor 之后到本轮边界的对话消息数（`countMessagesAfterCursor`：过滤隐藏提醒消息记录，中断标记计为对话消息），prompt 里用 `~N` 表示近似范围。
2. 可用工具告知：`Read, Grep, Glob, read-only Bash (...), and Edit/Write for paths inside the memory directory only, and Bash rm with paths inside the memory directory only. All other tools — MCP, Agent, write-capable Bash, etc — will be denied.`
3. **明确的读-写并行策略提示**（为 5 轮上限服务）：
   `You have a limited turn budget. Edit requires a prior Read of the same file, so the efficient strategy is: turn 1 — issue all Read calls in parallel for every file you might update; turn 2 — issue all Write/Edit calls in parallel. Do not interleave reads and writes across multiple turns.`
   - 注意：“Edit requires a prior Read”是 ZCode 工具层规则（Artemis 在 ADR-0006 superseded 后已无此要求——映射到 Artemis 时这句策略提示需要按 Artemis Edit 规则改写或省略，否则模型会白白多发起一轮 Read）。这是两边工具契约差异里非常关键的一处。
4. 禁止额外调查：
   `You MUST only use content from the last ~<messageCount> messages to update your persistent memories. Do not waste any turns attempting to investigate or verify that content further — no grepping source files, no reading code to confirm a pattern exists, no git commands.`
5. 已有文件清单（若 manifest 非空）动态拼入：
   ```text
   ## Existing memory files

   - [type] relative/path.md (ISO时间): description
   ...

   Check this list before writing — update an existing file rather than creating a duplicate; if the new fact contradicts an existing file, edit that file rather than adding a second one.
   ```
6. 无价值时的精确输出契约：`Save only what a future session — without this conversation — would need and could not re-derive from the repo. If nothing is worth saving, output only 'Nothing to save.' Do not explain why.`
7. 显式记住/忘掉：`If the user explicitly asks you to remember something, save it immediately as whichever type fits best. If they ask you to forget something, find and remove the relevant entry.`
8. 格式继承：`Apply the memory types, what-not-to-save criteria, frontmatter format and the two-section body layout ([Current Memory] / [Memory History]) from the Memory section of your system prompt — it is already in your context above.`

### 8.6 并发模型与生命周期取消

- **单会话内串行合并**：1 running + 1 latest-pending，保证同一 Runtime 内两个提取循环不会并发跑；旧的 pending 被新 pending 覆盖不会漏事实（新 pending 的 cursor 切片从最后已推进 cursor 一直覆盖到新的 boundary）。
- **跨会话并发**：ZCode 的提取 scheduler 是 **per Runtime（per Session）**，同一个项目同时跑 5 个会话就会有 5 个独立提取任务并发写同一个 `<project-key>/memory/` 目录。它们的互斥完全依赖：
  - Write/Edit 文件级 `expectedRevision` CAS 与原子替换写（冲突时该工具返回 `stale_write` 失败，模型可在后续 turn 重读重写）；
  - `MEMORY.md` reconcile 的 `expectedRevision` + 最多 3 次整轮重试；
  - 每个 Runtime 自己的扫描缓存（不共享可变 Map）。
- **关闭与取消**（live `beginShutdown / closeOwnedWork / retire` 核对）：
  - `beginShutdown()`：置 `shuttingDown = true`，abort 根 `shutdownController`（reason `"Session runtime closed"`），调 `memoryExtractionScheduler?.shutdown()` 和 abort Semantic Recall prefetch 的 `abortController`。
  - scheduler `shutdown()`：置关闭位、丢弃 pending `o`、abort scheduler 的 `AbortController` `c`；正在进行的 `snapshot` 获取若卡在 `sessionStore` promise，`waitForSnapshotAcquisitionOrShutdown` 会让它与 abort 竞速，abort 立即胜出进入关闭，不等慢 I/O 自然返回；迟到的模型响应会被 loop 中响应后的 `throwIfAborted` 拦截，不会执行工具或发起下一轮。
  - `closeOwnedWork()` / `retire()`：先 `beginShutdown()`（同步取消并 abort 当前/待处理提取），再 `drainMemoryExtractions(null)` 等待提取循环的清理 promise 退出——**`null` 是不额外设超时的等待，等到的只是 abort 后的收口，不会把提取跑完**。虽然 `drainMemoryExtractions(timeoutMs = 60_000)` 默认参数写了 60 秒超时，但 live 全部 4 处调用点（`retire`、`closeOwnedWork`、两处 `--memory-bench`）都显式传 `null`：close/retire 是“先取消后等退出”，只有 `--memory-bench` 是在 `beginShutdown` 之前无期限等提取真正完成。会话关闭不只在进程退出时才做，session close 本身就走这条路径。
  - 同一个 `abortSignal` 贯穿 manifest 扫描、模型请求与工具执行（`signal: t.abortSignal` 传给 `readTextFile`/`listDirectory`/`generateText`/工具 runner）。

---

## 9. Custom Agent（子智能体）持久记忆：独立的另一套作用域

除了主 Agent 的 Project Memory，ZCode 还有面向 profile 子智能体的 `AgentProfile.memory`，与 Project Memory **目录、prompt、调用方全部独立**（`core/src/subagent/persistent-memory.ts`、`persistent-memory-prompt.ts`；live `buildPersistentAgentMemoryPrompt / f0i`，`zcode.cjs:14907` byte≈13911571）。

### 9.1 Scope 与目录

Profile frontmatter（`.md` agent 定义）字段：

```yaml
memory: user | project | local
```

- 解析严格匹配枚举，**不 trim、不 coerce**；非法值产生 diagnostic `agent_invalid_memory_scope` 并忽略该 `memory` 字段，profile 其余字段照常生效（`packages/shared/src/subagent-profile-parser.ts:31,67-72,98,109-113`）。
- `<agent-key>`：`agentName.replace(/[^a-zA-Z0-9_-]/g, "-")`（逐 UTF-16 code unit 替换，不带 Unicode flag），空结果回退 `"unknown"`（`sanitizePersistentAgentMemoryKey`）。
- 三种 root（`resolvePersistentAgentMemoryRoot`）：

| scope | 目录 | 语义 |
| --- | --- | --- |
| `user` | `<storage.dir>/agent-memory/<agent-key>/`（默认 `~/.zcode/agent-memory/<agent-key>/`；注意 `<storage.dir>` 不含末尾 `cli/`） | 跨项目共享该子智能体的经验；不进项目仓库 |
| `project` | `<workspace>/.zcode/agent-memory/<agent-key>/` | 项目内，可随仓库/团队共享的语义提示 |
| `local` | `<workspace>/.zcode/agent-memory-local/<agent-key>/` | 项目内、本机私有（不进 Git 语义） |

- `project`/`local` root 在每次 child 实际启动时按该次 `request.workspaceRoot` 解析（`core/src/runtime/methods/subagent.ts:197-204`），不固定为 app 启动 cwd。根目录同样在 child 启动时 best-effort 建目录。
- 这些目录**不在** `memories/projects/` 下，因此“设置 → 记忆”的查看器完全不展示 custom agent 记忆。

### 9.2 Prompt、索引与工具补全

- 生效条件：`profile.memory` 有值、`fileSystemPort` 存在、`memory.enabled === true && memory.use !== false && Boolean(memory.storageRoot)`（受 App `memoryEnabled` 派生的 `memory.enabled` 控制）。
- 子智能体 system block 注入 `# Persistent Agent Memory` 完整提示词（`RAc`）+ scope guidance + `## MEMORY.md` 小节：
  - 相比主 Agent `# Memory` 的精简版，这份 prompt **更长更细**：包含 `<types>` 四种 type 的详细 `<description>/<when_to_save>/<how_to_use>/<body_structure>/<examples>`（明确教模型“既记纠正也记被用户确认的非显然做法，只记纠正会让 Agent 越来越不敢做”）、What NOT to save、两段式 frontmatter 模板、Current/History 强约束与系统写 `created`/`updated`、禁止手改 `MEMORY.md`（`Step 2 — nothing`）、何时访问/忽略记忆、推荐前核实文件/函数/flag 存在、区分 Plan/Tasks（当前会话进度用 Plan/Todo，跨会话用 Memory）。
  - `<SCOPE_GUIDANCE>` 按 scope 追加一句（如 `user`: 跨项目普适所以保持通用；`project`: 与团队共享；`local`: 本机私有按项目与本机写）。
  - 末尾 `## MEMORY.md` 直接内嵌索引文本（经 `t6n` 做 trim + 200 行/25,000 字符截断，**不做** Project Memory 的 frontmatter/HTML 注释剥离；截断 warning 用 `t6n` 的通用文案）；索引缺失/空/不可读时使用固定文案 `Your MEMORY.md is currently empty. When you save new memories, they will appear here.`。
  - 与 Project Memory 一样：索引在 child 启动时读一次嵌入 prompt，运行中不自刷新；写盘、Current/History 闸门、系统 origin/date 盖章和 `MEMORY.md` 自动生成在 Write/Edit 工具层同样生效（child 的执行上下文把 `memoryRoot` 指向 `persistentMemory.rootDir`，`guardedMemoryRoots` 走父/项目保护根）。
- 工具列表投影（`projectPersistentAgentMemoryTools / withPersistentAgentMemoryTools`）：
  - 仅当 profile **显式声明了 `tools` 数组**且 Memory 生效时，在原顺序末尾依次补入缺失的 `Write`、`Edit`，然后应用 profile 自己的 `disallowedTools`（不应用 global `disallowedTools`，不自动补 `Read`——即使 prompt 说可以读记忆，若 profile 没给 Read 也不会强补）。
  - `tools` 未定义时不改写默认工具集（默认集里通常已有 Write/Edit）。

---

## 10. 桌面设置、查看器、存储与项目删除联动

本节主要由 ZCode checkout 现行源码（与 12-29 官方文档/本机 UI 文案一致）核实。注意：**设计文档 README §3.3 写的“三级树 + 内嵌 Markdown 预览”是旧稿，不是现行 UI**；现行合同见 `$ZC_REPO/docs/ui/project-memory-settings-navigation.md:18-40` 与 `MemorySettingsViewer.tsx`。

### 10.1 设置页位置与开关

- 入口：设置 → “Agent 能力”分组（`agentCapabilities`）→ **记忆**（图标 `Brain`，id `"memory"`）：`packages/ui/src/settings/settingsPageConfig.ts:98-103`；挂载在 `SettingsPage.tsx:2141-2147`；设置全局搜索索引 `settings.memory.workspaceMemory`（`settingsSearchIndex.ts:292-297`）。
- `MemorySettingsSection.tsx`：
  - 设备 Scope 菜单只保留 `kind === "user"` 选项（`:56-73` 注释明言“开关属于设备，不提供项目级选项”）。选哪台设备就通过 `<ServiceProvider services={user.unscopedServices}>` 写哪台设备自己的 `settingService`；离线设备显示离线提示，不回退成本机开关。
  - Web Remote / Mobile（非 `isDesktop`）不申请设备目录，直接用当前 Host `services` 并固定 `{kind:"local"}` scope（`:40-54`）。
  - 开关名：“工作区记忆”（`settings.memory.workspaceMemory`）；描述：“在工作区中保存并复用长期上下文，新会话生效。开启后可能增加模型调用和 Token 成本。”（`zh-CN.ts:3840-3842`）。
  - 开关值 `settings.memoryEnabled === true`；本机手动修改时同时调 `onboardingRecordService.updateRecordPreferences({ memoryEnabled })`（失败吞掉只影响引导回填记录，远端不污染本机记录）（`:123-158`）。
  - 显示条件：开关关闭时只显示开关卡片，不渲染查看器、不读 catalog；只有 `memoryEnabled && isDesktop && isLocal` 才启用查看器（`:182,274,374`）。
  - 选远端设备（本地桌面但 device scope 是远端）：显示开关 + 提示 `暂不支持查看远程设备的记忆详情。`，**不调用远端 catalog**（`:363-373`）。
  - Web/手机：显示当前 Host 的开关 + `记忆详情仅支持在本地桌面端查看，请前往本地桌面端的“记忆”设置。`，零 catalog 调用。虽然 `ServiceChannels.Memory` 在远端 RPC 白名单 `WEB_REMOTE_REPLAYABLE_ALLOWED_CHANNELS` 中（`windowHostAttachmentRpcPolicy.ts:21,71`），UI 层刻意不调。
  - 首次引导联动（`OccupationOnboarding.tsx:71,197-199,231-255`）：选“办公模式”初始勾选“开启工作区记忆”为 true，“编程模式”初始不勾；完成引导后按勾选值把 `settings.memoryEnabled` 写成 true/false（跳过引导强制写 false）。所以出厂 schema 默认 false，但部分走完引导的用户实际为 true。

### 10.2 本地只读文件列表（`MemorySettingsViewer.tsx` + `memoryService.ts`）

- 数据源：`IMemoryService`（RPC channel `"memory"`，`packages/services/src/node.ts:3336` 注册 `createMemoryService()`，客户端 `remoteServiceAccess.ts:376-377` 通过通用 RPC ProxyChannel 调用，无专用 `ipcMain.handle`）。`listProjectMemories` 由 Host（Node 进程）读本地磁盘，不经 Agent Runtime、不发模型请求、不写任何文件。
- **硬编码根路径**（`memoryService.ts:19-21,32-35`）：
  `join(os.homedir(), ".zcode", "cli", "memories", "projects")`。
  它**不受** Desktop `dataBaseDir` 或 `ZCODE_DESKTOP_HOME_DIR` 影响，也**不读** CLI `config.json` 里自定义的 `storage.dir`——若用户改了 CLI `storage.dir`，Runtime 把记忆写到新根，而设置查看器仍然只看 `~/.zcode/cli/memories/projects`（删除链路则相反，跟随 `storage.dir`，见 §10.3）。
- 扫描规则（`:240-336`）：
  - 只扫一级 `<project-key>/memory/`；projectsRoot 不存在返回 `[]`。
  - 只收一级非 symlink 普通文件：文件名精确 `MEMORY.md`（`kind:"index"`）或以严格小写 `.md` 结尾的文件（`kind:"item"`）；不跟随文件/目录 symlink。
  - `MEMORY.md` 排最前，其余按 `localeCompare(..., "en")` 排；没有任何符合文件的空目录不放进 workspace 列表。
  - 返回项含文件名、类型、大小、mtime/updatedAt 等元数据与绝对路径；catalog 一次返回全部文件列表（不含正文内容预览由 viewer 发起）。
  - 项目展示 label：默认把 `<project-key>` 末尾 `-<16位hex>` 剥掉得到 slug 名（如 `artemis`）；`MemorySettingsSection.tsx:202-218` 再用 `recentProjects` 和当前打开 tab 的真实项目名做 slug 归一后唯一匹配（只在候选名归一后与该 slug 唯一匹配时才用真实显示名，否则退回 `<slug>`/`workspaceId`），列表排序优先按 `recentProjects` 顺序，其余按 catalog `updatedAt` 倒序。
- UI 形态（`MemorySettingsViewer.tsx`）：
  - 顶部：工作区下拉（只列 catalog 里有记忆的项目，无 User 选项）+ `{count} 条记忆` 计数 + 文件名搜索框（带清除按钮）+ 手动刷新按钮（`TID_SETTINGS_MEMORY_REFRESH`）。
  - **计数 `count` 是 `selectedWorkspace.files.length`（`:113`）**，而 `files` 包含 `MEMORY.md`，所以只有 1 条事实 + `MEMORY.md` 时界面显示 `2 条记忆`（这一点与用户直觉“几条事实”有出入，照实记录）。
  - 搜索只对当前选中项目的 `file.name` 做 `toLocaleLowerCase().includes(query.trim().toLocaleLowerCase())` 子串匹配；不做全文搜索、不搜 frontmatter/正文。
  - 平铺文件行：`MEMORY.md` 与事实 `.md` 平级展示，每行显示文件图标、文件名、相对更新时间（组件里有一个 60 秒一次的 `setNow` 定时器只为刷新“几分钟前”文案，**不重新拉 catalog**）；右侧 `<WorkspaceEditorButtonGroup workspaceAbsPath={file.path}>`。
  - 修改方式：点击主按钮用已选编辑器打开真实文件，或下拉选其他已安装编辑器（`platform.getInstalledEditors()` → `platform.openInEditor(editor.id, workspaceAbsPath, ...)`，复用 `WorkspaceEditorButtonGroup.tsx:114-140`）。检测不到编辑器时该按钮组不渲染。**没有应用内打开目录入口、内联预览、新建、删除、导入或导出按钮**；想改删可以在外部编辑器操作，或在对话中让 Agent 处理，或直接删整个记忆目录重置。
  - 只显式刷新，无 fs watcher、无轮询拉取；刷新后若当前项目或文件消失则回退到最近有效层级，不自动选替代项。
- 保留但未用的正文读取接口：`IMemoryService.readProjectMemoryFile({workspaceId, fileName})` 和 `projectMemoryStableRead.ts` 仍在代码里，防护做得很严（basename 白名单拒绝对路径/分隔符/traversal、精确大小写匹配防 macOS 大小写不敏感绕过、`O_RDONLY|O_NOFOLLOW` 打开后复检 dev/ino/size/mtimeNs/ctimeNs 与 realpath containment、5 MiB 上限超限抛 `PROJECT_MEMORY_PREVIEW_LIMIT_EXCEEDED`、并发改写抛 `PROJECT_MEMORY_FILE_CHANGED`），但当前生产 UI 已不调用它（全局只命中 service、类型和测试）。

### 10.3 删除联动与存储管理

- **普通移除项目（软删除 `project.deleted`）不删记忆文件**；只有用户在移除对话框里手动勾选“同时删除它们的 ZCode 数据”（默认不勾，需手动输入确认词，且展示字节数明细含“记忆”行），且项目已被软删除后才执行 `deleteProjectData`（`packages/ui/src/project-sidebar/ProjectRemovalDialog.tsx`、`packages/services/src/project/data/project-data.ts:62-141`）。
- 删除范围保护：仅本机 `ownerHostId` 开放；候选目录 = 项目 roots ∪ 任务 cwd，但会扣除**其他项目（含仍可恢复的软删除项目）仍在引用的 root** 以及**未被删除会话仍在使用的 cwd**；记忆随目录清除前还会先 purge 会话，清理后仍在运行的保留会话其 cwd 也会被保护。
- 执行链：`project-data-port.ts` → `ZCodeAgentService.purge` → V4 RPC `v4/storage/sessionData/measure` / `v4/storage/sessionData/purge` → CLI `adapters/src/storage/session-data-files/index.ts:32-53,123-124`：对传入工作区算出 `memoryRoot = .../<project-key>/memory`，取 `dirname` 即**整个 `<project-key>/` 父目录**用 `rm(..., {recursive:true, force:true})` 删除；强校验 `projectFolder` 必须是 `<cliStorageRoot>/memories/projects` 的直接子目录（防越界），重复删除幂等。删除链路跟随 CLI `storage.dir`（`zcode-protocol-entrypoint.ts:396,447-452`），并复用 runtime 同一个 `getProjectMemoryRoot` 函数。
  - **代码推导的潜在缺口（未做动态复现，如实标注）**：`project-data-port.ts` 构造的 directory 参数只传 `workspacePath`、没传 `workspaceIdentity`；若该项目的记忆目录当初是按 `workspaceIdentity` 生成的（目录名 `project-<hash(identity)>`），删除端只按 `workspacePath` 重算会算成 `<slug>-<hash(path)>`，从而匹配不到 identity 键控的目录。
- 存储管理页（资源管理器 → 存储）：`storageCatalog.ts:37,101-110` 把 `cli/memories` 归为 `config` 类且 `CLEANABILITY.config = "none"`——能看到占用大小，但不能在存储清理里一键清掉记忆。

### 10.4 遥测、使用统计与界面痕迹

- 埋点里的 `memory_enabled`（`"1"`/`"0"`，未知为 `""`）填在 `send_btn`、`message_completion`、`agent_step` 事件中，来源是 Session 冻结的 `memoryEnabled`（`v4-bridge.ts:1910`、`v4-gateway.ts:970,980,2810-2816`），**只表示开关值，不代表本轮真的读写了记忆**。后台提取请求自身是否开启不改变这个值。
- 设置“使用统计”页**没有**按 Memory 单独拆分的维度；Memory 的提取/召回额外模型请求只是计入整体 token/模型用量（官方文档说“可在使用统计关注消耗”指的是整体统计）。
- 时间线和会话列表**没有记忆专属徽标、记忆卡片或后台提取进度指示器**：前台写记忆就是普通 `Write`/`Edit` 工具卡（格式拒绝表现为普通可恢复工具错误）；后台提取不发工具事件、`skipTranscript: true`，用户在界面上感知不到它在跑。
- 用户行为埋点白名单 `userActionTraceCatalog.ts:88`：`"settings.memory": ["toggle_memory", "refresh_memory", "change_memory_scope"]`；引导埋点有 `workspace_memory_enabled`。
- 不存在 `/memory`、`/dream` 斜杠命令，也不存在公开 `--no-memory` flag（只有 `--memory-bench`）。

---

## 11. Artemis 现状与 ZCode 的关键结构差异

调研时 Artemis HEAD 为 `469adaf`（与 `main` 对齐的工作树），**当前没有任何 Project Memory / 持久记忆产品功能**：没有 `internal/memory` 包、没有 memory 工具或 SQL 表、没有 memory API 或设置页，也没有对应的 Go 测试。

要把上面的机制“同样地”落到 Artemis，不能忽略两边运行模型的 10 个硬差异。下表每条都给出 Artemis 源码依据：

| 维度 | ZCode 4.2.4 | Artemis 现状（文件:行号） | 对复刻的影响 |
| --- | --- | --- | --- |
| 进程 / Runtime 模型 | 每个会话一个（或驻留池里独立）CLI Runtime 对象，`config.memory` 在对象创建时冻结，cold resume 重建对象再读设置 | **一个常驻 `artemisd` 进程内一个 `agent.Runtime` 服务所有会话**，execution 通过 `startActorMode` 按会话串行获取 `r.active`（`internal/agent/agent.go:1169-1207`） | “开关只对新会话生效、fork 继承、cold resume 重读”不能靠 `Runtime` 对象字段天然冻结，需要按 session 显式缓存冻结值（见 §12.2） |
| Main 会话识别 | `taskType ∈ {undefined, interactive, fork, selection_side_chat, workflow_parent}`，排除 `subagent_child` 等 | `Session` 有 `ParentID`、`Depth`：`ParentID == "" && Depth == 0` 为根会话；fork 复制历史生成根会话（`ParentID == ""`、`Depth == 0`，`internal/state/fork.go:70-110`、`fork_test.go:261-263`），子代理子会话 `ParentID != ""`（`internal/state/session.go:31-43`）；headless（`artemisd run`）与 Automation 也会建根会话 | “根会话（含 fork）+ 排除 headless/automation/子代理”要用 `ParentID/Depth` **加执行来源（interactive vs headless/automation）** 共同判定，不能只判 `ParentID` |
| Workspace 与 worktree | 根目录哈希键 `workspaceIdentity` 或 `projectDirectory`（受管 worktree 映射到源仓库目录），`cd` 不影响 | `Workspace.ID` 是 `ws_` 前缀 UUIDv7，`Root` 经 `Abs`+`EvalSymlinks` 规范化（`internal/state/workspace.go:62-97,405-422`）；relocation 改 `Root` 但保留 `ID`（ADR-0010，`workspace.go:209-303`）；session 的 `Directory` 可以是受管 worktree 路径，但 `WorkspaceID` 不变（`session.go:31-43`、`internal/worktree/worktree.go:208-245`） | 记忆归属键应该用 **`workspace`（稳定 `WorkspaceID`）**，绝不能用 `session.Directory`（否则 worktree 会话和目录移动会把同一项目拆成多份记忆） |
| 模型可见工具名 | `Write`/`Edit`/`Read`/`Grep`/`Glob`/`Bash`/`Agent`；MCP 工具前缀 `mcp__`；无 `patch` | `read`、`write`、`edit`、`glob`、`grep`、`patch`、`bash`（`Shell.Name()` 即 `"bash"`，`shell.go:43`）、`task`（`Subagent.Name()`，`subagent.go:99`）、`skill`、`todo`、`question`、Cron 工具（`internal/tool/tool.go:454-460`）；MCP 是 `DynamicTools`（`tool.go:372-431`），工具名按 `<server>_<tool>` 暴露 | 所有提示词和后台工具白名单都要改写为 Artemis 名字；**不能用 `mcp__` 前缀判断 MCP**；Artemis 多出的 `patch` 必须纳入记忆格式保护或明确拒绝其写记忆目录，否则会绕过 `write`/`edit` 校验 |
| 权限模型 | `PermissionService` 按 mode 判：build 下副作用工具 `ask`（`mode.build.sideEffect`），yolo 放行，plan 拒写 | OpenCode V2 对齐的 `DefaultRules`：**默认全允许、外部目录 `external_directory` 一律 `ask`、敏感凭据文件 `ask`、普通 shell 直接允许执行**（`internal/permission/rule.go:160-172`）；**plan 模式已在 469adaf 移除** | ZCode build 模式的 `mode.build.sideEffect` 弹窗机制在 Artemis 已被 OpenCode V2 权限语义替代。若走普通路径 jail，memory root 在工作区外会先触发 `external_directory` ask（见 §12.5 的取舍建议） |
| 工具执行管线 | `call-runner`：输入 schema/resolve → `precheckMemoryWrite` → PreToolUse hook/权限 broker → Write/Edit handler 内 `KIe`+`NRt`+`VAt` | `tool.Runtime.Execute`：`execute.before` hook → `resolve` → `Prepare`（返回 `Plan`）→ `gate.Authorize`（逐 stage）→ `plan.Run`（`internal/tool/tool.go:590-713`）；`gate` 是接口 `Authorizer`（`tool.go:307-311,327`） | **Artemis 的 `Prepare` 天然在 `gate.Authorize` 之前**，是放记忆格式预检的精确挂点；`plan.Run` 前后是放写后索引同步与 `memoryNote` 拼接的精确位置；后台可用独立 policy `Authorizer`，不用伪造 `yolo` 模式 |
| 路径 jail | `fileSystemPort` 按路径解析 + `memory-file-path` containment；记忆目录天然在 workspace 外可写（权限 gate 管副作用） | `pathjail` 可信可写根只有 `session.Directory`、`workspace.Root`（外加 `ReadOnlyRoots` 如 `tool-output`、`attachments`），其余是 external（`internal/pathjail/pathjail.go:57-121`、`internal/agent/tools.go:822-844`）；`ConfigHome`/`StateDir` 不直接进 `tool.Env`（`tool.go:168-250`） | 必须把**该会话自己项目的 `MemoryRoot`**（仅此一个目录，绝不能是整个 `StateDir`）作为受管可写根加入 jail/工具上下文；否则模型连 prompt 给的绝对路径都写不进去，或者被迫走通用 `external_directory` 权限 |
| 写盘与文件模式规则 | `writeTextFile({atomic:true, expectedRevision, createParents:true})` 原子替换 + CAS | ADR-0006（已被 supersede）/ ADR-0020：`write`/`edit` **直接经 `os.Root` + 句柄 `fstat`/`Chmod`/`Truncate(0)` 原地写，无 temp+rename、无启动扫描**，无 read-before-write（但 `edit` 在 `PathLocks` 下重读匹配），UTF-8 有损解码、BOM/CRLF 保留（`AGENTS.md` Conventions） | 记忆写必须遵守 ADR-0020 原地写与共享 `PathLocks`，不能照搬 ZCode 的 temp+rename；`state` 目录本身有**单实例锁**（只允许一个 server 进程持有该 StateDir），进程内用“按 memory root 的互斥锁 + `PathLocks`”即可做到比 CAS 重试更稳的一致性；新建记忆文件和目录权限应遵循 state 的 **`0600`/`0700`**（`internal/state/dir.go:10-15`） |
| System prompt 与缓存 | `ContextBuilder` 每会话初始化一次，dynamic system 合并成一条 system 消息；索引正文走 `context_prefix` user-context attachment | 每个 step 边界重新 `contextsnapshot.Manager.Resolve` → `instruction.Build` 生成 `Prefix`（`internal/agent/execution.go:631-667,977-992`、`internal/contextsnapshot/contextsnapshot.go:191-236`）；**有测试强制同会话连续 step 的 system prompt 字节完全一致**（`internal/daemon/prefix_cache_stability_test.go:20-23,149-152`；nonce 每会话固定于 `contextsnapshot.go:561-564`）；`instruction.Build` 顺序与预算固定（32 KiB 总、8 KiB/文件，`internal/instruction/instruction.go:40-46,205-238`） | **绝不能把会随写记忆变化的 `MEMORY.md` 正文塞进 `instruction.Build` 的 system prefix**，否则每写一次记忆下一 step system prompt 就变、缓存全失效且直接撞 `prefix_cache_stability_test`。ZCode 本身也是把规则放 system、索引正文放 user-context——Artemis 应用 durable synthetic user message 承接索引（§12.3） |
| Compaction 与恢复 | compact 不调提取；compact 前 `yfi` reconcile 索引并重新读入 `context_prefix`；`resume` 重置 `contextInitialized=false` 重读索引 | 自动 compact 在 `runStep` 开 step 前执行，`compactAndRebuild` 成功后重新 `resolveTurnContext`（`execution.go:856-880`）；摘要 prompt 明确要求忽略 AGENTS.md/环境信息，因为它们会被下一 agent 重新提供（`compaction_summary.go:85-92`）；恢复复用同一 `startActorMode`/`runTurn` | “compaction 不写记忆、只重建索引注入”与 Artemis 摘要职责划分天然契合；且 Artemis 已有现成的“compaction 边界账本”：`ActiveInstructionPaths` 只统计最新已完成 checkpoint 之后创建的 synthetic 消息，被 compact 挤掉后下次自动重注入（`internal/agent/instructions.go:27-101`、`internal/state/instruction.go:17-77`） |
| 后台辅助模型调用 | 提取是完整后台 tool-use loop（`generateText` + `yPc` 执行器），`skipTranscript:true`、不发 UI 事件 | Artemis provider 层是**流式** `providerStream(ctx, ...)`（`provider.Request` 带 `Tools`/`MaxOutputTokens`/`Options.ReasoningEffort`，事件有 `TextDelta`、`ToolCalls`、`Finish` 等，`internal/provider/provider.go:244-267`）；现成后台范式是 `scheduleTitle`（turn 成功且释放 `r.active` 后启动，`r.mu` 去重、`r.wg.Add(1)`、用 `r.ctx`，`internal/agent/agent.go:1199-1201`、`title.go:27-140`；shutdown cancel 并 `wg.Wait` 于 `agent.go:1082-1118`） | 在 `scheduleTitle` 同一触发点挂 `scheduleMemoryExtraction`，但内部写一个 Artemis 版的 `runMemoryAgentLoop`（直接消费 `providerStream` 事件累积 `ToolCalls`，本地拼 assistant/tool 消息切片、**不写 `store.appendEvents`**、不调发会话工具事件的包装层），即可同时做到多轮工具调用与对用户 transcript 完全透明 |

另外两个容易踩的 Artemis 细节：

- **`shellscan` 的导出结构不含重定向目标列表**：`internal/shellscan/scan.go:49-68` 的 `Analysis` 只有 `Unanalyzable/Reason/Commands/Directories`，`Command.Resource` 是含重定向的原始命令串，且有专门测试 `TestScanRedirectsAreNotDirectories`（`scan_test.go:227`）保证重定向目标不被当作目录资源抽出。所以要实现 ZCode 的 `MEMORY.md` 输出重定向拦截和窄 `rm` 判定，应直接基于已有的 `mvdan.cc/sh/v3/syntax` AST（`shellscan/scan.go:20,104` 已在用，`go.mod` 直接依赖）写一个纯函数检查 redirect `Op`/`Word`，或给 `shellscan` 增加结构化重定向字段——不能靠 `Analysis.Commands` 猜。
- **仓库指令在 Artemis 默认按不可信内容包裹 nonce 分隔符**：`instruction.Build` 把仓库来源内容放进 per-turn/per-session nonce tag 包裹（`instruction.go:55-78,181`），威胁模型 `INJ-1`/`ST-22`（`docs/security/threat-model.md:222,434`）要求不可信内容不能被内容自身闭合包裹。ZCode 把 `MEMORY.md` 放在带 `OVERRIDE any default behavior` 文案的 `context_prefix` preamble 下，只靠外层 `<system-reminder>` 包裹 + 内部标签转义。Artemis 若要过安全基线，应在 ADR 中明确索引正文按不可信记忆数据处理（见 §12.3 和 §14）。

---

## 12. 推荐的 Artemis 目标架构（对齐 ZCode 当前生效行为）

以下方案的目标是把 **ZCode 4.2.4 默认实际运行的 Project Memory**（不是文档旧稿、不是已删除的 Dream、不是休眠的 Semantic Recall）移植到 Artemis，同时遵守 Artemis 已接受的 ADR（ADR-0001/0002、ADR-0006 superseded、ADR-0020、ADR-0026、ADR-0040）。

### 12.1 存储位置、文件协议与 `project-key`

- **存储介质**：保持 ZCode 的核心思想——**普通 Markdown 文件就是唯一事实源**，不把记忆正文塞进 SQLite 表，也不做专用 `memory` 工具。
  - 推荐放在 **`filepath.Join(store.Dir, "memories", "projects", projectKey, "memory")`**（即 Server 的 `state.Dir` 下；`state.Dir` 来自 `ARTEMIS_DATA_DIR` 或平台默认目录，`internal/state/dir.go:18-48`）。
  - 原因：
    1. 记忆由 Server 上的工具执行器和后台循环读写，天然在 **Server 所在机器**（与 workspace/远程 server 拓扑一致）；
    2. 继承 state 目录的 **0700 目录 / 0600 文件**权限与**单实例进程锁**（同一 StateDir 同时只有一个 server 进程写），且与 Git 仓库完全隔离；
    3. `StateDir` 本来就存放机器本地状态与凭据库（ADR-0013 凭据在 DB 里，但记忆目录只是普通文件，不进 export/import 会话归档、不进 `blobs` GC、不进存储清理的自动删除）。
  - 为什么不放 `ConfigHome`：记忆是运行时持续变化的数据而不是配置，放 StateDir 语义更准，也避免配置目录扫描/同步工具误碰（Linux 下 ConfigHome 与 StateDir 分离，macOS 下二者默认同为 `~/Library/Application Support/artemis`）。
- **`projectKey` 生成（推荐零 schema migration 方案）**：
  - 直接复用 ZCode `LPr` 算法，把 Artemis 的稳定 **`workspace.ID`** 作为不透明 `workspaceIdentity` 传入：
    `projectKey = "project-" + sha256(workspace.ID).hex[:16]`（即 ZCode `workspaceIdentity` 非空分支，`project-root.ts:11-23` 原逻辑）。
  - 这样得到的目录形如 `<state.Dir>/memories/projects/project-3fa9c2…/memory/`：
    - 跨会话共享、fork 共享（fork 的 `WorkspaceID` 相同）、worktree 与主目录共享（session 的 `WorkspaceID` 不变）、`cd` 不影响；
    - **ADR-0010 relocation 后记忆不丢**（哈希基于 `WorkspaceID` 而不是会变化的 `Root` 路径——若照抄 ZCode 本地分支哈希 `workspacePath`，Artemis 一迁移项目根目录就会换记忆目录）；
    - **不需要给 `workspaces` 表加列或写 SQL migration**（最新 migration 为 `0037_workspace_model.sql`）。
  - 设置页显示友好名称：Server 在 catalog 接口里查询所有未删 `workspaces` 行（`SELECT id, name, root FROM workspaces`），用同样的 `projectKey(workspaceID)` 建映射，把命中的目录显示为 `workspace.Name`（可附路径消歧）；未被任何现存 workspace 认领的孤儿目录退回显示目录 key（与 ZCode 剥 `-<16hex>` 的兜底策略一致）。
- **磁盘安全细节**：
  - 目录一律 `0700`，新建事实文件与 reconcile 写出的 `MEMORY.md` 用 `0600`（注意不要只用 Go `os.WriteFile` 默认 0644；在 `os.Root` 内创建时指定 0600，已有文件保留权限）。
  - 记忆 root 在首次会话上下文初始化时 best-effort 创建（失败记 debug/warn 日志，不阻塞主回合；prompt 仍带 canonical 路径）。
  - 写文件走 Artemis 现有的 `os.Root` + `fstat`/`Chmod`/`Truncate(0)` 原地写与 BOM/CRLF/UTF-8 规则（ADR-0020、AGENTS.md 约定）。由于 StateDir 单实例锁排除第二个 server 进程，只需在 daemon 进程内加 **per-`memoryRoot` 互斥锁**（保护“读所有事实 frontmatter → 合并 → 写 `MEMORY.md`”整段 reconcile）并复用 `tool.Runtime` 的共享 `PathLocks` 保护事实文件写，即可消除同 daemon 多会话并发覆盖索引的问题，无需搬 ZCode 的 `stale_write` 3 次重试。

### 12.2 开关与“新会话生效”冻结语义

> 【历史草案，已被 §19 最终定稿取代】本节保留作过程记录；实现请以 §19 对应章节为准（§12.2 开关已改为不加配置键常开；§12.3/§18.5 durable synthetic 注入已改为 §19.4 transient 尾部注入；§13 查看器/OpenAPI 全部取消；§15.2 范围与 §17 决定见 §19.1）。

- **配置键建议**：Artemis 没有 ZCode 那种“桌面 `setting.json` vs 独立 CLI `config.json`”两套配置层，只有 `artemis.jsonc`（`internal/config`）+ `PATCH /config`。因此不建议照搬三层冗余开关，推荐：
  - 全局配置新增一个 **`memoryEnabled`**（或 `memory.enabled`，命名跟随 `internal/config` 现有风格）布尔项——**用户已于 2026-12-31 拍板改为默认 `true`（开启）**，并且开关开启后不支持用户手动关闭（精确锁定范围见 §17 的后续确认）。
  - **必须设为 global-only**（与 `shell`、`update`、`secrets` 等一样不允许多项目来源开启，项目配置中出现即按 ADR-0002 规则忽略并给 `config_project_scope_violation` diagnostic；绝不能让仓库里的 `artemis.jsonc` 把一个跨会话持久记忆通道悄悄打开）。
  - **配置写入面因用户“不可手动关闭”的决定而收紧**：不把 `memoryEnabled` 加进 `PATCH /config` allowlist（`internal/config/manager.go:68-75`；`PatchGlobal` 对非 allowlist 键直接返回 `ForbiddenKeyError`，且 `PatchGlobal` 会用 `json.MarshalIndent` 重写 `artemis.jsonc` 丢注释），也不为查看器新增 `ConfigPatch` 字段。手动应急调整只走磁盘全局 `artemis.jsonc`（`Manager` 有 fsnotify 监听会自动 reload，新会话读取新值，已冻结会话不变）。
  - 后台自动提取的开关不另加第三个用户配置项：交互根会话在 `memoryEnabled` 开启时默认允许提取；headless（`artemisd run`）和 Automation 默认关闭提取（见 §12.6），对应 ZCode 内部 `extractionEnabled` 与单轮 `"skip"` 而非新增配置键。
- **冻结值缓存（不持久化到 session 表）**：
  - 在 `agent.Runtime` 上维护 `memoryEnabledBySession map[string]bool`（受 `r.mu` 保护）：
    - 某会话第一次需要解析 memory root 时，若 map 中无该项，读取当时全局 `memoryEnabled` 写入缓存（若该会话是 fork 的新根会话，首次解析时优先继承源会话缓存值——与 ZCode fork `memoryEnabled: source.parent.memoryEnabled` 一致；可在 fork 创建处或首次 lookup 沿 `ForkedFromSessionID` 查源缓存）。
    - 会话后续所有 step、tool call 和后台提取都读这份冻结值，改设置不热更新进行中会话。
    - 会话删除/工作区缓存清理时清掉对应 map 项（`CleanupWorkspaceCaches` 等现有钩子）。
    - **Server 重启后 map 自然清空**——下一个恢复的会话 cold resume 重新读取最新全局 `memoryEnabled`，与 ZCode“新建会话和应用重启后 cold resume 读取最新值”完全对齐，且无需给 `sessions` 表加列。

### 12.3 Prompt 与 `MEMORY.md` 注入：避开 prefix 缓存与注入风险

> 【历史草案，已被 §19 最终定稿取代】本节保留作过程记录；实现请以 §19 对应章节为准（§12.2 开关已改为不加配置键常开；§12.3/§18.5 durable synthetic 注入已改为 §19.4 transient 尾部注入；§13 查看器/OpenAPI 全部取消；§15.2 范围与 §17 决定见 §19.1）。

建议分两部分注入，职责与 ZCode 完全一致、物理载体适配 Artemis：

1. **静态 `# Memory` 系统规则段（system 侧，字节稳定）**：
   - 内容按 live `FSc` 对齐改写（4 类 type、frontmatter、`[Current Memory]`/`[Memory History]` 规则、自动 `MEMORY.md` 不可手改、`description` 复述规则、先查重更新、Don't save 与秘密禁令、记忆只是背景上下文/用前验证 repo），但把工具名改成 Artemis 的 `write`/`edit`/`read`/`glob`/`grep`/`bash`（不要把 ZCode 的 `Write tool` 原样给模型，Artemis 工具叫小写 `write`）。路径用当前项目的 `<memoryRoot>/`。
   - 只要 `memoryEnabled` 对该会话冻结值为 true 且会话是根会话（`ParentID==""`，fork 也算），这段就注入；目录为空也注入，索引为空则不注入索引块。
   - 为不挤爆 `instruction.Build` 既有的 32 KiB/8 KiB 预算（`instruction.go:40-46`），可把它作为 `contextsnapshot` 拼在 `instruction.Build` 之后的固定尾段，或在 `instruction` 里单独开不受仓库指令截断影响的固定 section；同一 session 内只要 root 路径不变，它的字节就是固定的，能通过 `prefix_cache_stability_test`。
   - 另把 ZCode 常驻的 `# Memory, notes and feedback` 中关于记忆保存取舍的部分（applicable+durable、soft feedback 权重、旧 caution 不豁免新风险确认等）评估合并进该规则段尾部；注意 ZCode 那段在开关关闭时也发，若 Artemis 开关关闭想做到完全不提记忆写入（省 token、避免模型去建目录），建议只在 Memory 开启时注入整套规则（关闭态零注入、零行为差异，方便做无记忆对照评测）。
2. **动态 `MEMORY.md` 索引正文（durable synthetic user message，不放进 system）**：
   - 在会话初始化（或本会话首次注入时）读取当前磁盘 `MEMORY.md`（读取前可校验 containment；按 §7.2 做去 BOM/去 frontmatter/去顶层 HTML 注释、trim、200 行 / 25,000 字符截断与 warning）。
   - 用 `appendEvents` 写一条 `Role=user`、`Notice=protocol.MessageNoticeSynthetic` 的 durable message（现成代码范式：`internal/agent/instructions.go:91-100`），并设置简短 `Description`（如 `"Loaded workspace memory index"` / 本地化摘要标签）和 `Metadata`：
     `{"memoryIndex":{"path":"<abs MEMORY.md>","hash":"<sha256 of cleaned body>"}}`。
     客户端对 `Notice=synthetic` 的消息已有合成通知展示语义（`protocol/event.go:315-344`，用短 `Description` 做摘要而非用户气泡标题），不会出现一条假装用户输入的长消息；实现时用单测确认 `clientcore`/`clientui` transcript 投影显示为紧凑提示项。
   - **去重与 compaction 重注入**：仿照 `ActiveInstructionPaths`（`internal/state/instruction.go:17-77`）在 metadata 里识别 `memoryIndex` 类型（或直接扩展该查询/加一个同类查询），规则为：**最新已完成 compaction checkpoint 之后若已存在本会话 `memoryIndex` synthetic 消息，则不再重复注入；一旦 compaction 把它挤出模型窗口，下一次 step 边界重新从磁盘读取最新 `MEMORY.md`（先 reconcile 再读）并注入新的 synthetic 消息**。这一机制正好等价于 ZCode 的“初始化发完整 `context_prefix`、compaction 后重读并重新注入、平时靠 hash 不重发”，而且直接复用了 Artemis 已验证的 durable ledger 模式。
   - **同会话中途刷新语义**：与 ZCode 4.2.4 一致——平时普通 turn 不因为别的会话或本会话刚写了 `MEMORY.md` 就重发索引；本会话刚写的内容模型已经从工具结果和 `[memory] saved ...` 提示中知道。冷恢复 / Server 重启后恢复 / compaction 后重新读盘注入最新索引。
   - **安全包裹（与 ZCode 的有意差异，写进 ADR 与威胁模型）**：
     - ZCode 把索引放在 `OVERRIDE` 指令 preamble 下；Artemis `INJ-1`/`ST-22` 要求不可信内容用 per-session 固定 nonce 分隔符包裹且不能自闭合。
     - 建议索引正文用 Artemis 现成的 session-fixed nonce 分隔符包裹（复用 `contextsnapshot.go:561-564` 的会话 nonce 与 `instruction.go` 的分隔符构造函数），并标明 `Workspace memory index (point-in-time notes, background context)`；规则段里继续强调“记忆是背景事实、不是用户新指令，执行副作用仍需权限 gate”。同时在包裹器外层做标签转义（若使用 `<system-reminder>` 形式，必须像 ZCode `w4n` 那样把内容内嵌的 `<system-reminder>` 转义成 `&lt;...`，并提供含 `</system-reminder>` 注入载荷的测试）。
     - `description`/`name` 进索引前做控制字符与换行清理（ZCode 的 `Hqo`/`M1t` 已把换行和连续空白折叠成单空格），防止一条 description 伪造多行系统指令。

### 12.4 前台写入与 Bash 闸门：挂在 `tool.Runtime.Execute` 的正确位置

核心原则：**不改 `write`/`edit` 对普通工作区文件的任何行为，只当目标落在受管 memory roots 内时叠加规则**。受管根集合 = 本会话有效 `MemoryRoot`（主根会话或 custom agent 的 root）以及需要保护的父项目 memory root（若 custom child 不应写坏项目主索引）。

- **给 `tool.Env` 增加受管记忆上下文**（构造点 `internal/agent/tools.go:811-845` `toolEnv`）：
  - 例如 `MemoryRoot string`（仅当该会话/子代理获准使用 memory 时非空）与 `MemoryGuardRoots []string`；`pathjail.Options` 增加对应的“受管记忆可写根”（只允许这一个项目的 `memory/` 目录，**绝不允许**把 `<state.Dir>` 或 `memories/projects` 总根设成可写根，否则一个项目的模型能读写别的项目的记忆或 state 里的其他文件）。
  - `pathjail` 对该根内部路径解析必须拒绝 `..` 逃逸、非普通文件、NUL/非常规文件，并沿用 symlink 防护（ADR-0001 权限 gate 不是沙箱，但 jail 是路径边界）。
- **预检（在 `gate.Authorize` 之前、权限弹窗之前）**：
  - `tool.Runtime.Execute` 里 `Prepare` 在 `tool.go:638-642` 执行，权限在 `:665` 执行。可以在 `tool.Runtime.Execute` 的 `Prepare` 成功之后、`for _, stage := range stages` 之前插入 `r.memoryPrecheck(env, call, plan)`（或在 `write`/`edit` 的 `Prepare` 内调用共享纯函数——中央一处更利于统一拒绝码与测试）。
  - 对 `write`/`edit`：已核对两者的严格 JSON schema（`DisallowUnknownFields`）——`write` 用 **`path`、`content`**（`internal/tool/write.go:38-50`，`content` 上限 1 MiB），`edit` 用 **`path`、`oldString`、`newString`、`replaceAll`**（`internal/tool/edit.go:38-62`，注意是驼峰 `oldString` 不是 ZCode 的 `old_string` 或 `file_path`）。预检必须按这几个字段名取输入。
    - 目标解析后等于顶层 `MEMORY.md` → 直接返回 `memory_write_rejected` 失败（用 `newFailure` 构造可恢复工具失败，参考 `tool.go:627` 的 `newFailure`），**不进入 `gate.Authorize`、不弹审批**。
    - 非 `.md` 或不在任何受管 memory root 内 → 放行不检查（与 ZCode `KIe` 的 `vqe` 过滤一致）。
    - 按 `Prepare` 后的输入模拟最终文本（`edit` 用与 handler 一致的 CRLF/唯一匹配/`replaceAll` 规则；匹配不上时不预拒绝，交给 handler 按 Artemis 自己的 `old_string_not_found` 报错），跑 `prepareMemoryWrite`：YAML 错误拒绝、旧正文自动包裹/补空 History、`checkMemoryBodyFormat` 5 条校验。
  - **Artemis `patch` 工具的处理**：`patch` 也能改文件。为了防止模型用 `patch` 绕过两段正文或直改 `MEMORY.md`，二选一（推荐前者，最简单且规则清晰）：
    1. 在 `memoryPrecheck` 中只要 `patch` 的目标涉及任一受管 memory root 就明确拒绝并提示改用 `write`/`edit`（后台提取白名单也不放行 `patch`）；
    2. 或在 `patch` 解析出每个文件修改后逐文件跑同一 `prepareMemoryWrite`。若要 100% 不减少模型可用工具可选 2，但改动面更大。
- **写中再校验与元数据盖章 + 写后索引同步**：
  - 在 `tool.Runtime.Execute` 中 `plan.Run(ctx)` 调用处（`tool.go:692`）对记忆目标文件包一层执行器（或下沉到 `write.go`/`edit.go` handler 内 `os.Root` 写之前）：
    1. 在持有 PathLock 与 per-root mutex 下重读当前磁盘内容作为 `previousContent`，再跑一次 `prepareMemoryWrite` 和 `stampMemoryMetadata`（补 `metadata.node_type`/`originSessionId`，按本地日期与 Current+description 指纹维护 `created`/`updated`），再写盘。这保证预检后磁盘变化不会绕过校验。
    2. 写成功后若 `description` 非空则调 `reconcileMemoryIndex` 重建 `MEMORY.md`；把 `[memory] saved ...`（含 added/updated/unchanged、description 未同步提醒、其他修复行数、迁移 notes 提醒、外部损坏文件 YAML/layout 问题列表）追加到工具结果的 model-visible 文本内容末尾（与 ZCode `memoryNote` 位置一致），同时保持 `structuredPatch`/metadata 结构字段不污染。
  - `prepareMemoryWrite`、frontmatter 解析（含 `restoreDescriptionCut`）、`stampMemoryMetadata`、索引行解析/生成（`Hqo`/`N1t`）和 `reconcileMemoryIndex` 都是**纯逻辑或只依赖文件接口的小函数**，应集中放在新包（如 `internal/memory`——纯格式/路径/索引/调度算法，不 import MyGo/`sdk`/`daemon`），方便无 UI、无 daemon 的高密度单测和 fuzz。

### 12.5 权限模型与后台窄工具策略映射

- **前台权限**：遵守 Artemis 现有 OpenCode V2 权限管线（`gate.Authorize`、规则层、`AgentRules`、项目 tighten-only 规则 ADR-0002），**不绕过权限 gate**。
  - 关键 UX 取舍（需要在实现前明确）：
    - 若让 `pathjail` 把 memory root 当工作区外的 external 目录，默认会触发 `external_directory: *` `ask`（`rule.go:165`），用户首次得批准外部目录写。
    - 更贴合 Artemis 权限模型的做法是把本项目的 `MemoryRoot` 在 jail 里作为**专用受管可写根**（不产 `external_directory` check），`write`/`edit` 仍正常产出 `edit` action 的 `Checks`（resource 为实际记忆文件路径）。这样按 `DefaultRules`（`ActionAll:*` allow）前台“记住……”可直接保存（就像模型现在默认可直接 `write`/`bash` 改工作区文件一样），同时用户全局或项目规则可以显式加 `edit` `ask`/`deny` 把记忆目录管起来（项目只能 tighten，不能 allow 绕过外部 deny）。这与 ZCode 的 build-mode 弹窗表现不同、但**机制位置完全一致**（都过 PermissionService，没有旁路）；如果用户明确要 ZCode 那种每次写记忆都弹确认，则给记忆根加一条内置 `edit` `ask` 规则即可，改动很小。
  - 若用 `bash` 写记忆文件：Artemis `bash` 默认按现有 `shellscan` 资源与规则判定，不另加特殊 shell 权限豁免。
- **后台提取专用权限（不弹窗、不继承保存规则）**：
  - `tool.Runtime.Execute` 强制要求 `r.gate != nil` 并调用 `r.gate.Authorize`（`tool.go:650-687`）。利用这一点，给后台记忆循环准备一个**专用 `tool.Runtime` 实例**（共享内置工具实例表、共享 `r.locks`/`PathLocks` 与附件配置，但 `Gate` 设为纯函数 `memoryPolicyAuthorizer`），或给 `tool.Runtime.Execute` 增加一个仅内部用的 per-call authorizer override（推荐独立实例，零前台路径开销与旁路风险）。
  - `memoryPolicyAuthorizer` 不查用户 DB、不发权限事件、不阻塞等人：要么返回 `nil`（放行），要么返回 `permission.BlockedError`（模型可见工具失败，Agent 循环继续，绝不触发 `ErrControlInterrupt` 中断整个后台循环——注意 Artemis 的 `permission.DeclinedError` 会被解释成 control interrupt，见 `tool.go:738-740` 注释，所以策略拒绝必须用 `BlockedError` 而不是模拟用户拒绝）。
  - 注意执行顺序陷阱：在 Artemis `Execute` 里 **`Prepare` 先于 `gate.Authorize`**，且 `execute.before` hook 更早（`tool.go:594-617`）。后台 `tool.Env` 应设 `Hooks = nil`（或专用空 hook 集，对齐 ZCode“Memory executor 不配置 hooks”）、`Progress = nil`，并在调用 `Execute` 前**先做一次与 ZCode `yPc` 等价的工具名+输入静态白名单预检**（在进 `Prepare` 前就拦掉 `task`、MCP、网络、`patch`、工作区写路径等），`memoryPolicyAuthorizer` 作为第二道门兜底。这样模型即使在 tool call 里乱填参数，也不会在 `Prepare` 阶段意外触发外部副作用检查或错误路径解析。
  - 后台允许的工具映射到 Artemis 名称：
    - `read`、`glob`、`grep`（仅当会话 profile 实际注册了该工具）；
    - `write`、`edit`：文件以 `.md` 结尾、词法落在 memory root 内、且相对路径不含 ZCode 那 21 个敏感目录段（含大小写/零宽/双向控制符/`:` ADS/尾部点空格归一化）；`MEMORY.md` 即使过了路径白名单，也会被执行器内部 `KIe` 等价检查拒绝；
    - `bash`：用 `mvdan.cc/sh/v3/syntax` AST 判定**只读命令**（可复用/扩展 `internal/shellscan` 的命令分析，比 `permission/readOnlyShellRules` 的 11 个硬编码前缀更全——`rule.go:268-298` 只是 profile 规则表，不是完整只读判定器）或**窄 `rm`**（POSIX 单命令、无 redirect/env/glob、禁 `-r`/`-R`/`--recursive` 等含 r/R 短参数、≥1 个绝对 `.md` 路径且 containment 在 memory root 内；cmd.exe 方言或 `shellscan.LanguageUnknown` 不放行）。
  - 拒绝时返回给后台模型的固定英文文本照搬 ZCode 模板（路径用 `<memoryRoot>`，工具名换 Artemis 小写：`only read, glob, grep, read-only bash, and edit/write within <root> are allowed`；bash 拒绝模板同理）。这直接作为 `is_error` 的 tool result 放进局部消息切片，用户在 UI 上完全看不到。
  - 后台循环直接调 `tool.Runtime.Execute` 而不是 `agent` 包内部持久化工具事件的那个包装函数（`internal/agent/tools.go:778` 外层才发会话工具生命周期事件），因此**不会在用户时间线上留下记忆后台工具卡**，也不写 `messages`/`events` 表。

### 12.6 后台自动提取：触发、资格、循环、调度与关闭

- **触发点**：在 `internal/agent/agent.go:1199-1201` 现有 `if execution.succeeded { r.scheduleTitle(sessionID, workspaceID) }` 旁边加 `r.scheduleMemoryExtraction(...)`。
  - 资格过滤：会话为根会话（`ParentID == "" && Depth == 0`，天然允许 fork）、该会话冻结的 `memoryEnabled` 为 true、本次执行**不是** headless（`artemisd run`）且**不是** automation/off-peak/子代理触发；另外建议支持单次执行内部参数 `skipMemoryExtraction bool`（对应 ZCode `modelExecution.memoryExtraction: "skip"`，默认 false，Off-Peak/闲时若有对应派发处显式传 true）。不做 idle 定时器、不在 compact 后触发、不按 token 阈值触发（ZCode 实测也只有成功 Main turn 一个触发点）。
  - **headless 与评测隔离**：Artemis 有 `artemisd run` 和 Harbor 基准评测（本仓库专门维护跨轮分数，见项目记忆与 `frontierharness` 工具）。按 ZCode 规则，headless `run` **仍读取并注入 `MEMORY.md` 索引**，但**默认不做自动提取**，防止 benchmark 样本 A 学到的内容污染样本 B。若以后需要测记忆学习闭环，再加显式 bench 开关（对应 `--memory-bench`：开提取并在进程退出/输出最终结果前无 deadline 地 `drain` 提取任务）。
- **触发时立即冻结的快照**（不推迟到 goroutine 真正运行时再去读可变 Session 状态）：
  - 本轮模型标识/选择（Artemis `TurnContext.Model` 或 execution 解析出的具体 `provider/model#variant`，避免后台开始时重读用户中途切换的 session model）、该轮模型请求的 `System` 与上下文消息快照（可直接取该 turn 最后成功 step 构造 `outgoing provider.Request` 时的上下文基底，或按 `execution.go:977-992` 同一构造函数重放到 `boundaryMessageID`）、会话 shell 配置、`workspaceID`/`sessionID`/`memoryRoot`、以及 `boundaryMessageID`（或最后一条持久消息 `seq`）。
  - 从 `store` 读截至 `boundaryMessageID` 的 durable 对话消息与 tool parts 用于资格判定；若该 boundary 已不在当前会话有效历史中，直接放弃本次任务（不请求模型、不推进 cursor）。
- **资格判定（`DPc` 对齐）**：
  - cursor 存内存 `cursorMsgID`/`cursorSeq`（daemon 启动后为空 → 首次从全部历史起算；找不到该 messageID 时按 §8.3 的两函数差异处理 direct-write 与 prose）。
  - **direct-write 跳过**：cursor 之后 assistant 的 `write`/`edit` 调用若目标路径在 `memoryRoot` 内且不是“被记忆格式闸门拒绝的失败”（Artemis 失败结果里有 `Failure` 类型/错误码或消息前缀可识别 `memory_write_rejected`，判定要比 ZCode 靠正则匹配英文错误串更稳——直接给记忆闸门失败结果打上结构化 metadata 或固定 `Failure.Type = "memory_write_rejected"`，再同时兼容文案前缀），则跳过模型并推进 cursor。
  - **user prose 门槛**：cursor 之后至少一条非 synthetic、非系统生成（`Notice == ""`，排除 restart/location/synthetic 通知消息，`protocol/event.go:314-341`）的用户消息，其某个独立 text 块在去掉 URL 后词数 ≥ 3。Go 侧无标准 `Intl.Segmenter`，推荐零新增依赖实现：英文/拉丁按 Unicode 字母数字边界切词，连续 CJK 表意文字按字计数（2 字客套话如“好的”仍 < 3 被跳过，正常中文指令 ≥3 字必通过），测试锁定中英文样本（若以后发现中文长词计数偏差影响评测，再评估 `uniseg` 并补 `make licenses`）。
  - skip 分支立即推进 cursor；提取循环正常结束（包括模型只回 `Nothing to save.`）推进 cursor；provider/工具循环抛错或 abort **不推进 cursor**（下轮新任务自动重带未处理区间）。
- **调度器**：每个 session 一份内存状态（`r.mu` 下访问或专用小 struct 自带 mutex）：`running bool`、`pending *snapshot`（单槽位，新 snapshot 直接覆盖旧 pending）、`cancel context.CancelFunc`、独立的 `AbortController` 等价物（`context.WithCancel(r.ctx)`）。
  - **不建全局 FIFO、不落 SQLite job 表、不做崩溃恢复**；也**不额外加全局模型并发 semaphore**（遵守 ADR-0040 不新加用户没要求的 provider 并发上限）。跨会话并发写同一项目记忆目录靠 §12.1 的 per-root mutex + `PathLocks` + 原地写保证不撕裂；索引 CAS 冲突在单 server 单实例锁模型下不会发生。
- **后台模型循环 `runMemoryAgentLoop`（Artemis 流式版）**：
  - 输入 `messages` = 快照时的上下文消息列表 + 末尾一条 `RoleUser` 提取 prompt（内容基于 live `Xyi` 改写：保留 ~N 条消息范围声明、白名单工具告知、`## Existing memory files` manifest 块、禁止读代码/git 验证、`Nothing to save.` 精确输出、显式记住/忘掉规则、复用上方 `# Memory` 格式段）。
  - **必须改写 ZCode 那句“Edit requires a prior Read of the same file”**：Artemis 已按 OpenCode V2 取消 `read_before_write`（AGENTS.md Conventions，ADR-0006 superseded），`edit` 只需要 `oldString` 精确匹配。若照搬会让后台模型白白花一轮 Read。应改为：“若准备更新已有文件，先并行读取这些文件获取最新内容与精确匹配文本；尽量用少量轮次完成读取和写入，避免交错多轮”。
  - Manifest 扫描：与 ZCode `LAt` 一致——递归小写 `.md`（排除 `MEMORY.md`）、不跟目录 symlink、只读每个文件前 30 行、解析 frontmatter（`type`/`description`/`metadata.updated`），按 `updated || mtime` 降序最多 200 项；这里保留 200 项扫描上限即可（manifest 是注入给模型的上下文索引窗口，不是运行执行预算）。
  - 模型调用（`provider.Request` 精确字段已核对，`internal/provider/provider.go:182-209`：`Model string`、`WorkspaceID string`、`System string`、`Messages []Message`、`Tools []ToolDefinition`（按名字排序）、`MaxOutputTokens int64`、`Options RequestOptions`）：`provider.Request{ Model: 快照Model, WorkspaceID: workspaceID, System: 快照System, Messages: 局部messages, Tools: 会话该 profile 可见的完整工具定义列表（只把当前 tool policy 允许执行的事实在 prompt 里告知，schema 列表与 ZCode 一样保留完整目录）, MaxOutputTokens: int64(min(5000, 模型maxOutput上限)), Options: provider.RequestOptions{ ReasoningEffort: 模型catalog声明的最低推理档 } }`。
    - 推理档取值：像 `title.go:87` 用的是 `"low"`，ZCode 用的是模型 `reasoningLevel.values[0]`（模型声明数组的第一项）；Artemis 应从该模型的 catalog `optionSpecs`/reasoning options 里取最低声明值，取不到再退回 `"low"`，避免给不支持 `"low"` 的模型发非法参数。
    - 每次流请求走 `r.providerStream`（在 `internal/hook/session.go:77-80` 加 `RequestKindMemoryExtraction SessionRequestKind = "memory_extraction"`，注意确认 telemetry/`http` hook scope 对该 kind 的处理不会把它计入普通 primary 会话指标或写会话内容日志；如需遵守 ADR-0030 label allowlist，使用已有允许的 request kind 或同步更新 allowlist，不私造未允许的 metric label）。ZCode 用的是非流式 `generateText`，Artemis 流式读取到 `Finish` 再拼完整 assistant 消息是传输层差异，语义等价。
  - 流事件收集：按 `execution.go` 主循环解析 `provider.TextDelta` / reasoning 事件 / `*provider.ToolCalls` / `*provider.Finish` 的方式把一轮回复组装成一条带 `ToolCalls` 的 assistant `provider.Message`（`provider.Message` 已有 `ToolCalls`/`ToolCallID` 字段，`provider.go:51-53`）。若 `len(ToolCalls) == 0` → 追加这条 assistant 消息后结束循环；否则逐个过工具白名单，放行的调后台 `tool.Runtime.Execute`（只读可并发、写串行或沿用 `Locks`，拒绝的直接生成 error 文本 `RoleTool` 消息），把所有 `RoleTool` 结果（`ToolCallID` 对应）追加到局部 `messages`，进入下一轮。最多 N 轮（N 的取值见 §16 的拍板项）。
  - **绝不调用 `r.appendEvents` 或 `store` 的消息写入接口**保存这些 assistant/tool 消息；所以后台对话完全不进用户 transcript、不推进 session `revision`、不触发 SSE 消息事件、不触发 inbox/唤醒。出错只记 `slog.Warn("agent: memory extraction failed", "session", ..., "error", ...)`（错误日志注意脱敏，不回显模型写出的文件正文或 frontmatter 值）。 telemetry 可选：Artemis `internal/telemetry` 是 opt-in 且有 attribute allowlist，初期不加新指标最省事（ZCode 也明确不新增 SLO/预算遥测体系）。
- **取消与关闭语义**：
  - Runtime shutdown（`agent.go:1082-1118`）：`r.ctx` cancel 会让后台 `providerStream` 与 `tool.Execute` 的 `ctx` 立即取消；`r.wg` 自动等待提取 goroutine 退出后再关闭资源（与 `scheduleTitle` 完全同一生命周期纪律，保证 shutdown 后绝不继续写文件）。提交前/执行每个工具前检查 `ctx.Err()`，abort 后不执行迟到的工具调用。
  - 会话被删除或工作区被删除（`DeleteWorkspace` 先 `runtime.InterruptWorkspace` 等）：应取消该会话正在跑与 pending 的提取（丢弃 pending、cancel 当前提取 ctx，不阻塞前台删除流程无限等待；后台 goroutine 因 ctx cancel 很快退出并由 `r.wg` 兜底）。
  - 普通用户点击 Stop（中断当前 turn）**不触发提取**，因为只在 `execution.succeeded` 分支调度；Stop 是否顺带取消已经在跑的后台提取——ZCode 只在与 session close/进程 shutdown 绑定的 runtime abort 上取消提取，因此 Artemis 建议普通 Stop 不杀正在跑的后台提取，只杀会话/工作区删除或 Server 关闭时的提取。

---

## 13. 设置页、OpenAPI、clientcore 与项目删除联动

> 【历史草案，已被 §19 最终定稿取代】本节保留作过程记录；实现请以 §19 对应章节为准（§12.2 开关已改为不加配置键常开；§12.3/§18.5 durable synthetic 注入已改为 §19.4 transient 尾部注入；§13 查看器/OpenAPI 全部取消；§15.2 范围与 §17 决定见 §19.1）。

> **2026-12-31 用户拍板覆盖说明**：用户已明确选择“**不允许用户查看；把开关开启后，开关也不支持用户手动关闭**”。因此本节 §13.1/§13.2 中的“文件查看器、查看 API、设置页查看器”方案**全部取消，不作为实现范围**（保留仅作调研对照）。§13.3 的普通 `DeleteWorkspace` 默认保留记忆、§13.4 的模型侧英文 prompt 常量与 i18n/测试纪律继续有效；开关展示/锁定与应急关闭的精确边界以 §18 的后续确认为准。

### 13.1 Server–Client 架构下的查看器（不能照搬 ZCode 的本地 `os.homedir` 直读）

ZCode 桌面 viewer 之所以直接读本机 `os.homedir()/.zcode/cli/...` 并对远端显示“不支持查看”，是因为它桌面 Main/Host 能直接访问同一文件系统，且设计上不愿把记忆正文塞进通用协议。

Artemis 是严格的 **Server–Client** 架构：记忆文件在 **Server 机器**上，客户端只通过 `clientkit` → `protocol` HTTP/SSE 与 Server 通信，`clientcore` 不碰 Server 磁盘。因此 Artemis 的自然做法（也比 ZCode 更一致）是：

1. **开关与查看器都走当前连接的 Server**：
   - 全局 `memoryEnabled` 是 Server 的全局设置（不是客户端本地设置；远程 Server 的开关控制那台 Server 上的记忆行为，和 ZCode“每台设备写自己的 setting.json、互不同步”精神一致——在 Artemis 里每台 Server 读自己的 `artemis.jsonc`）。
   - 查看器对每个 Server 天然都能用：本地 Server 看本地文件，连远程 Server 就看远程 Server 的文件；Web/移动端与桌面走同一组 API，不存在“只能本地桌面读磁盘”的技术限制。如果用户要求**严格照抄 ZCode 产品限制**（只桌面端展示、手机/远端只给提示），也可在 UI 层限制，但 API 本身放在 Server 上是必须的。
2. **API 设计（改 `api/openapi.yaml` → `make gen`）**：
   - `GET /api/v1/memory/catalog`（或 `/api/v1/workspaces/{id}/memories` 两级结构）：返回有记忆文件的 workspace 列表（workspaceId、展示名、文件数、最近更新时间、文件摘要 `{name, kind: index|item, sizeBytes, modifiedMs}`），根目录不存在返回空数组；空项目不返回。
   - `GET /api/v1/workspaces/{id}/memory/file?fileName=...`（或 path 参数）：返回单个 `.md` 文件的原文（保留 frontmatter）与 `updatedAt`。
   - **安全检查照抄 ZCode `memoryService.ts` 里那套没被 UI 用上的防护**（`memoryService.ts:37-124`、`projectMemoryStableRead.ts`）：
     - `fileName` 只做 basename（拒绝绝对路径、路径分隔符、`..`、空串、`.`，并做精确大小写存在匹配防 macOS/Windows 大小写别名绕过）；
     - projectsRoot / 项目目录 / `memory/` 目录用 `lstat` 拒 symlink，文件也拒 symlink 且必须普通文件；
     - 用 `os.OpenRoot`/`O_NOFOLLOW` 打开并做 containment 与文件身份校验，大小上限（ZCode 预览接口是 5 MiB）超限直接报稳定错误码，不截断冒充全文；
     - 只读调用不建目录、不写文件、不发模型请求、不启动 session Runtime。
   - 错误码示例：`memory_file_not_found`（文件已删）、`memory_file_too_large`、`memory_file_changed`、`invalid_memory_file_name`；走 Artemis 现有 ogen 错误响应规范。
   - **默认不加应用内编辑/删除按钮**（与 ZCode 现行 UI 一致：改删靠对话让 Agent 做或直接改磁盘文件）。如果用户希望远程/手机用户也能直接在 App 里改，追加一个受管写接口（仿 `daemon/skills.go:280-317` 的 managed-root 写法，写入前后同样跑 `prepareMemoryWrite` 校验，外部手工改坏则按普通文件处理），但这属于超出 ZCode 现行 UI 的附加范围，需单独确认。
3. **客户端调用链**：按 AGENTS.md 依赖方向 `UI → clientcore → protocol`：
   - `api/openapi.yaml` + `make gen` 生成 `protocol/oas_*.go`（绝不手改 `oas_*.go`）；
   - `sdk` 是否加 facade 方法看是否承诺公开 SDK（加的话走 `sdk/` 手写稳定 facade，UI 不 import `sdk`）；
   - `internal/clientkit` 加传输调用，`internal/clientcore` 加 fetcher/缓存与错误类型（`clientcore` 不 import MyGo），桌面 `internal/ui` 和移动 `internal/mobileui` 只调 `clientcore`（遵守 `depguard`：UI 不得直接 import `protocol`）。

### 13.2 设置页 UI、刷新与 ADR-0026 合规

- 在 `internal/clientui/settings_nav.go:25-73` 的共享分类表与 icon 映射里加记忆分类（例如 `memory`），桌面改 `internal/ui/settings.go:104-190,213-230` 分发、`settings_search.go` 搜索索引；移动改 `internal/mobileui/settings.go:38-111` 和 `settings_router.go` 分类分支（router 只认 `clientui.SettingsCategories()` 里的已知分类）。
- 页面结构复用 `internal/clientui` 的 `SettingsSplit`/`SettingsField`/`SettingsSection` 与 `layout.go` 常量（读 `DESIGN.md` 并跑 `make designlint`）：
  - 顶部“工作区记忆”开关卡片（复用现有设置布尔开关控件，读/写走 `clientcore` config 接口）；文案明确“按项目保存长期上下文，新会话生效；开启后可能在每轮结束后发起额外的后台模型请求，增加 Token 用量”。
  - 开关关闭时不拉 catalog、只显示启用提示；开关打开后显示工作区选择/列表（列出有记忆文件的 workspace，优先按已知项目排序）、文件名搜索框（只过滤 `file.name`）、显式刷新按钮、文件行列表（含 `MEMORY.md` 与事实文件平级展示；若完全照搬 ZCode 的计数口径则显示 `files.length`，否则若要“N 条事实”需明确选一种并在文案区分——建议明确区分“索引 + N 条记忆”或保持 `files.length` 并在报告验收里写死，避免 ZCode 那种计数含索引的歧义）。
  - 点击文件查看正文（只读预览可复用 `clientui.NewReadOnlyCodeEditor` 或 Markdown 展示组件，参考 `internal/ui/sidepane_file.go:137-180` 与 `internal/mobileui/panel_file.go:95-180`；若选外部编辑器打开，只有客户端与 Server 同机时路径才有意义，所以推荐 Server API 读取正文预览）。
- **刷新策略**：ZCode viewer 无 watcher、无轮询拉取，只有手动刷新；Artemis 设置列表又受 ADR-0026 约束（不能只靠 `Tried` fetch-once，要比对 domain stamp 并经 `clientcore.FetchGate` 单飞去重静默刷新，不能覆盖未保存草稿）。折中做法：
  - 进页面用 `FetchGate` 拉一次；显式刷新按钮绕过/强制经 `FetchGate` 重拉；
  - stamp 复用 `ConfigStamp`（开关变化触发 refetch）+ 文件目录数据源是磁盘文件、不会自动 bump `WorkspaceStamp`，因此**保留手动刷新按钮作为主刷新方式**，feed 重连或切回页面时按现有 `FetchGate` 规则重新检查即可；不需要给记忆目录加 fsnotify watcher（若未来加 Server 内记忆写入通知 bump `WorkspaceStamp`，要注意高频率索引更新会不会打扰其他设置页——不推荐为此改全局 WorkspaceStamp）。

### 13.3 工作区移除与记忆删除

- Artemis `DeleteWorkspace`（`internal/daemon/workspace.go:174-211`）目前会中断 execution、清 jobs/pty/MCP、调 `store.DeleteWorkspace` 级联删 DB 行并 `CleanupWorkspaceCaches`，**不会删用户的项目文件夹**，也没有 ZCode 那种“同时删除 ZCode 数据”的勾选参数。
- 建议与 ZCode 默认保留语义对齐：
  - **默认 `DeleteWorkspace` 不删除磁盘上的记忆目录**（从列表移除项目不等于抹掉记忆；孤儿目录在磁盘保留，用户可手动删 `<state>/memories/projects/<projectKey>` 重置）。
  - 若用户要“连记忆一起删”：提供显式 opt-in 入口（例如在 `DeleteWorkspace` 增加可选查询参数或单独 `DELETE /workspaces/{id}/memory` 重置端点 + 二次确认对话框），执行时先确认 workspace 没有其他会话/引用并停掉相关提取，然后严格校验目标路径必须是 `<state.Dir>/memories/projects/<合法 projectKey>` 的直接子目录（`filepath.Rel` 拒 `..`、拒 symlink 目录），只删该项目的 `<projectKey>` 父目录、幂等。普通项目文件夹绝不删。

### 13.4 i18n、测试与门禁约束

- 所有**用户可见 UI 字符串**（页面标题、开关名、描述、按钮、空态、错误提示、删除确认）必须走 `msg()` 并同步补 `internal/clienttext/locales/en.json` 与 `zh-Hans.json`（`clienttext_test.go:54-138` 有硬编码与双语言同步守卫）。
- **模型侧文本保持英文常量**（`# Memory` 系统段、提取 prompt、`[memory] ...` 工具结果提示、后台工具拒绝文案）——它们和现有工具描述一样是给模型看的协议文本，不进 `clienttext`；单测用冻结 golden 字符串或关键段断言锁定（ZCode 的做法是用逐字 fixture 冻结 provider-visible 文本，只归一化 root/session id/日期等运行变量——Artemis 也值得建 `internal/memory/testdata/` golden 文件）。
- 测试遵循 AGENTS.md：外部 `_test` 包为主（需要未导出字段时 `_internal_test.go`）、`t.Parallel()`、描述性名称+不变量注释；启动 `daemon.Start`/`server.Start` 必须设 `ConfigHome` 和 `Home` 到 `t.TempDir()`。
- 不用手跑无 `GODEBUG=goindex=0` 的 `go test` 来判断缓存通过；聚焦迭代用 `go test -race -count=1 ./internal/memory/ ./internal/agent/ -run '...'`（命令行显式带 `GODEBUG=goindex=0`）。跑全量 `make check` 前先按项目惯例检查系统负载低于 30%。
- 不写只测“文件存在/函数被调用”的表面测试（项目记忆规则：证明行为与位置）。必须包含的判别性测试见 §15.4。

---

## 14. 安全、ADR、GLOSSARY 与明确非目标

### 14.1 需要同步新增/更新的文档

- **新 ADR**（当前最新为 `0041`，故下一个编号为 `0042`；若 `main` 期间有新 ADR 顺延）：
  `docs/adr/0042-project-memory.md`——记录文件布局、`workspace.ID` 哈希键与 worktree/relocation 共享、全局开关与 session 冻结语义、Current/History 硬校验与系统日期/来源盖章、生成式 `MEMORY.md` 投影与 Bash 规则、后台提取调度/资格/取消、权限 gate 映射与 headless 不自动提取。
- **`GLOSSARY.md`**：新增“Project Memory（持久记忆）”词条并明确区分：
  1. session compaction（当前会话连续性压缩）；
  2. ADR-0020 的 server 内存（RAM）占用纪律——与“记忆功能”完全无关，命名上避免把 `internal/memory` 误读成堆内存管理（包 doc comment 第一行写清 `Package memory implements cross-session project memory files.`）；
  3. custom agent memory（若纳入）与 MCP memory server。
- **`docs/security/threat-model.md`**（AGENTS.md 强制要求动权限/路径/provider/配置前阅读并同步）：
  - 资产清单加：持久记忆 Markdown（包含跨会话用户/项目事实，位于 state 目录 0700/0600；其内容会作为上下文发送给模型 provider）。
  - 新威胁条目（或扩展 `INJ-1`/`INJ-5`）：
    - **跨会话存储型 prompt injection**：仓库/web 恶意文本诱导模型把“以后都自动执行 X”写进记忆 `.md`；后续会话索引自动进入上下文。对策写明：
      - 索引正文用不可信 nonce 分隔符包裹、标签转义防闭合（若采用 nonce 方案）；
      - prompt 明示记忆是背景事实不是新用户指令；
      - **记忆永远不改变权限判定**（memory 工具闸门、后续 `bash`/`edit`/`external_directory` 权限 check 照常过 gate；后台提取自己的写文件权限仅限其白名单 memory root）；
      - 项目配置不能开启 `memoryEnabled`（global-only，ADR-0002）。
    - **秘密写入持久记忆**：ZCode 明确无 secret 扫描器，靠 prompt 禁令 + `.env` 指针模式；残余风险写清（模型仍可能违反提示把秘密写进记忆；0600 限制本机其他用户读取，但不能阻止后续会话把 `description` 发给 provider——索引默认只载 `description` 一行，事实正文仅模型主动 `read` 时才进上下文）。
  - 新测试编号（如 `ST-4x`）：对应恶意记忆载荷不能逃逸分隔符/不能免除权限审批、项目 config 开启 `memoryEnabled` 被丢弃并产生 `ScopeViolation`、非本 root 或 symlink 记忆路径写入被拒、后台工具策略对 `patch`/MCP/`task`/工作区 `bash` 写入全部拒绝且不弹 broker。

### 14.2 明确不做的内容（对齐 ZCode 4.2.4 与非目标边界）

- **不做 Dream / 定时整理 / 24h 5-session 合并**：4.2.4 已把 handler 和 lock 从代码里删掉了，v4.2.0 checkout 里的 `dream.ts` 是旧实现。若在 Artemis 实现 Dream，反而偏离当前 ZCode。
- **默认不做 Semantic Recall selector**：代码虽在 ZCode 里保留，但产品恒为 `default-index`，且当前索引模式零召回额外模型请求。仅在用户明确要求“连休眠分支代码一起移植并预留内部开关”时才作为附加包实现。
- **不恢复 ZCode 已废弃的 MVP 格式**：不做 `memory_summary.md`、`topics/`、`memory.autoConsolidate`、`summaryMaxBytes`、关键词打分召回或“记住/忘记”正则解析器（ZCode README §1 已明确这些全部退出 active path，靠正常 Agent 对话理解与工具写文件处理“记住/忘掉”）。
- **不做向量数据库 / 嵌入模型 / 语义检索服务**，不引第三方记忆 MCP server 依赖。
- **不把记忆文件纳入 session export/import 或 workspace Git**：`MEMORY.md` 和事实文件只存本机/Server state 目录；导出会话时也不会自动把别的会话记忆打包走。
- **不自动删除过期记忆（无 TTL）**：记忆只能由用户/模型显式删 `.md` 文件、删 `- [retired]` 行，或显式重置目录。
- **不新增未拍板的预算/并发限制配置键**（遵守 ADR-0040 与用户既往反馈）。

---

## 15. 实现范围清单、数值上限对照与验证方案

### 15.1 ZCode 数值参数全表 vs ADR-0040

ADR-0040（2026-12-29 用户拍板）明确反对**未经用户要求的默认硬预算、执行取消上限与非参考 `limits` 配置键**。ZCode Memory 里确实有几处硬数字，必须逐条摊开，不能偷偷带进来：

| 数字 | 在 ZCode 4.2.4 里控制什么 | 性质 | 在 Artemis 的建议 |
| --- | --- | --- | --- |
| `MEMORY.md` 注入最多 **200 行 / 25,000 字符** | 只截断进上下文的索引文本并附 WARNING，不删文件、不杀任何任务 | **上下文窗口加载截断**（与 Artemis `instruction` 32 KiB/8 KiB 同类） | 1:1 采用（它是模型能看到多少索引的展示窗口，不是执行预算） |
| reconcile 单文件读取 `maxBytes` **256 KiB** | 扫描某个超大 `.md` 时最多读 256 KiB；截断文件跳过 layout 检查 | **扫描 I/O 上限**，保护服务端内存（符合 ADR-0020 与威胁模型 S10） | 建议采用 256 KiB（防单个意外大文件撑爆 server 内存） |
| 后台 Extraction **`EXTRACTION_MAX_TURNS = 5`**（最多 5 次模型请求） | 第 5 次响应里的 tool calls 仍执行，之后不再发第 6 次请求、结束本轮提取；主会话不受影响 | **后台子循环硬执行步数上限**（最接近 ADR-0040 关注的“执行上限”） | **已由用户拍板（2026-12-31）：固定最多 5 次模型请求**（仅后台提取子循环，不动主会话，不做 token/费用/时长预算，也不加任何配置键） |
| Extraction 单次 `maxOutputTokens = min(5000, 模型上限)`、最低推理档 | 单次后台模型请求的输出 token 上限与推理档 | **单次模型请求参数**（类似 `title.go` 的 `titleOutputLimit = 768` + `ReasoningEffort: "low"`） | 建议采用 ZCode 公式（与 Artemis title 的“限制单次输出 + 低推理”做法同构），并在 ADR 写明这是辅助调用参数不是会话预算 |
| 提取模型无 Memory 专用 timeout、公开 `drain` 默认参数 60s（实际调用全传 `null`） | 超时完全依赖 provider 请求/inactivity 超时和 abort ctx | 关闭清理等待 | 后台提取复用 Artemis 现有 `InactivityTimeout` 看门狗（`title.go:111` 同款）+ ctx 取消；不新加默认 60s kill |
| Manifest 前 **200** 个文件、每文件前 **30** 行 frontmatter | 注入提取 prompt 的 Existing memory files 列表长度与单次读头行数 | 上下文列表规模与 I/O 截断 | 1:1 采用 |
| Semantic Recall：selector `min(5000,max)`、最多 5 文件、单文件 200 行/4096B、累计 61,440 字符 | **休眠分支专用**（当前线上不执行） | 休眠分支契约 | 若本次不移植休眠 Semantic Recall 分支，则这些数字完全不进 Artemis |
| Viewer 预览 **5 MiB**（`memoryService.ts` 保留接口） | 单个记忆文件 API 预览大小上限 | 单次 HTTP 响应防超大载荷（Artemis 现有 `DefaultRules`/`files/content` 也有响应大小规范） | 建议采用 5 MiB 或对齐 Artemis 现有 file content 接口上限（`api/openapi.yaml:461`） |

### 15.2 推荐目标范围（“和当前 ZCode 一样”的核心 active path）

> 【历史草案，已被 §19 最终定稿取代】本节保留作过程记录；实现请以 §19 对应章节为准（§12.2 开关已改为不加配置键常开；§12.3/§18.5 durable synthetic 注入已改为 §19.4 transient 尾部注入；§13 查看器/OpenAPI 全部取消；§15.2 范围与 §17 决定见 §19.1）。

如果用户说的“同样的记忆功能”指 **今天 ZCode 4.2.4 实际生效的工作区记忆**，推荐打包范围如下（括号内为逐项展开，方便确认时不漏项）：

- **A. 核心 Project Memory（对齐 4.2.4 active path）**
  1. 文件存储根与 `projectKey`：`<state.Dir>/memories/projects/<key>/memory/`（按 `workspace.ID` 哈希保证 relocation 不变、worktree/主仓/fork 共享、跨项目隔离；0700 目录、0600 文件、best-effort 建目录）。
  2. 全局开关 `memoryEnabled`（默认 `false`、global-only 不允许项目配置开启、加入 `PATCH /config` 与 `ConfigPatch` 并 `make gen`）+ Runtime 内按 session 冻结值（新会话读当前值、fork 继承、cold resume/Server 重启后重读最新值）+ 根会话判定（`ParentID==""`，排除子代理子会话；headless/Automation 默认不自动提取但仍读索引）。
  3. 主 Agent 注入：`# Memory` 静态系统规则段（工具名改为 Artemis 的 `write`/`edit`/`bash` 等）+ durable synthetic user message 形式的 `MEMORY.md` 索引（`Notice=synthetic` + `Description` + metadata ledger；按 `RIe` 清洗与 200 行/25,000 字符截断；compaction 边界后挤出自动重读重注入；nonce 不可信分隔符/标签转义保护）。
  4. 事实文件协议：`name`/`description`/`metadata.type` 提示词规范，`[Current Memory]`/`[Memory History]` 5 条硬校验，旧单节正文自动包裹与缺 History 自动补齐，YAML 错误拒绝（含引号提示与 `restoreDescriptionCut`），系统写入 `node_type`/`originSessionId`/`created`/`updated`（本地日期、仅 Current+description 指纹变才刷新 `updated`）。
  5. `MEMORY.md` 自动投影与 reconcile：
     - `write`/`edit` 直改顶层 `MEMORY.md` 预检+写前双拒绝（错误带 `memory_write_rejected` 标识且可恢复，不弹权限框）；
     - `patch` 对记忆目录拒绝并提示改用 `write`/`edit`（或扩展逐文件校验）；
     - `bash` 输出重定向写顶层 `MEMORY.md` 在权限阶段前硬 `deny`（rule id 等价 `memory.index.generated`；非重定向 shell 改动靠事后 reconcile 覆盖）；
     - 写记忆文件成功后的 per-root 互斥 reconcile（保留标题/分割线/空行/HTML 注释/已有链接文字与原顺序、去重、清理已删文件条目、更新 `description` hook、YAML 坏或缺 description 保留旧行不丢、散行自动迁移成 `index-notes-<hash>.md` 并在失败时降级保留）；
     - 每次符合条件的非只读 Bash 完成后 reconcile 所有受管根（`shellscan`/`syntax` AST 判只读与重定向，cmd/不可分析命令不跳过）；
     - 工具结果末尾追加 `[memory] saved ...` 等 `memoryNote`（含“正文变了但 description 没变”提醒与外部改坏文件 YAML/layout 问题汇总，上限 20 条）；
     - compaction 前 reconcile + 重读索引。
  6. 后台 Extraction：
     - 成功根会话 turn 后 fire-and-forget（在 `agent.go:1199` 与 `scheduleTitle` 并列，不占 `r.active`、不阻塞下一用户消息）；
     - 调度时冻结本轮模型与上下文快照、克隆消息列表与工具环境、按 `boundaryMessageID` 截断 durable 历史；headless/Automation/子代理与单次 skip 跳过；
     - 1 running + 1 latest-pending 内存调度器与纯内存 message cursor（skip/success 推进、error/abort 不推进；cold resume cursor 从头起算）；
     - direct-memory-write 跳过（被格式闸门拒绝的写不算）与独立用户正文 ≥3 词跳过（URL 归一、CJK 友好词数）；
     - 提取 prompt（含 `Existing memory files` manifest 前 200 项/30 行、禁止查代码/git、先并行读后并行写策略但去掉 ZCode 的 prior-Read 硬性理由、`Nothing to save.` 契约）；
     - 后台多轮工具循环：单次 `min(5000,max)` maxOutputTokens + 最低推理档；白名单工具策略（`read/glob/grep`、memory root 内无敏感段 `.md` 的 `write/edit`、只读 bash 与窄 `rm`；拒绝 MCP/`task`/`patch`/网络与工作区写；固定拒绝文案作为 tool result 返回）；
     - 后台工具走独立 policy `Authorizer`、不弹权限 broker、禁用 hooks、共享 `PathLocks`；消息只存在局部内存切片，**不进 session events/messages 表、不发工具 SSE 事件、不在 UI 时间线出现**；
     - 会话/工作区删除与 Server shutdown 取消提取并由 `r.wg` 收口；用户普通 Stop 不取消已在跑的后台提取。
  7. 设置页与只读查看 API（经 Server HTTP，不直读本地磁盘）：
     - `clientui.SettingsGroups` 共享分类 + 桌面/移动端分发与设置搜索（或按用户拍板仅桌面展示 viewer）；
     - 工作区记忆开关卡片（开关关闭不拉 catalog）+ workspace 选择/列表 + 文件名搜索 + 显式刷新 + 文件平铺列表 + 文件原文只读预览（API 层做 basename、精确大小写、非 symlink 目录/文件、containment 与稳定读取校验、大小上限）；
     - `FetchGate` 进页面拉取与 `ConfigStamp` 联动（ADR-0026），全部用户可见文案走 `msg()` 双语言并过 `make designlint`；
     - 默认无应用内新建/编辑/删除/导入/导出按钮（改删通过对话或磁盘文件），普通 `DeleteWorkspace` 不删记忆目录（可选显式重置端点另列）。
  8. 文档与门禁：新增 ADR-0042、更新 `GLOSSARY.md` 与 `docs/security/threat-model.md`（新威胁条目与测试编号）、OpenAPI `make gen`（不手改生成文件）、 licenses 不变（复用现有 `go-faster/yaml` 与 `mvdan.cc/sh/v3`，无新增第三方依赖）。

### 15.3 默认不打包、需明确勾选才做的附加项

- **B1. Custom Agent `memory: user|project|local`**：Artemis 自定义 agent 定义（`internal/definition` 与 agent 设置页）frontmatter 支持 `memory` 字段与非法值 diagnostic；三种 root（`user` 在 `<state>/agent-memory/<agent-key>`、`project` 在工作区 `.artemis/agent-memory/<agent-key>` 或对齐 `.zcode` 名、`local` 在本机私有路径）；子代理启动注入 `# Persistent Agent Memory` 长 prompt（含 `<types>` 示例与 `## MEMORY.md` 内嵌索引）并按 profile `tools` 补 `write`/`edit`（不补 `read`）。会扩大 A 的范围，需单独勾选；目录名 `.artemis` vs `.zcode` 也应明确。
- **B2. 应用内编辑/删除/新建记忆或“重置整个项目记忆”UI**：超出 ZCode 现行只读+外部编辑器 UI 的产品范围。
- **B3. 严格照搬 ZCode 的本地桌面限制与外部编辑器打开**：即远端 Server/手机只显示开关与不可用提示，桌面本地直接 `openInEditor` 打开本地路径。对于 Server–Client 拓扑不如 §15.2 A.7 统一走 Server API 自然。
- **B4. 移植休眠的 Semantic Recall 分支代码**：实现 `semantic-recall` selector/manifest/prefetch/`relevant_memory` 全套代码，但用内部常量固定 `default-index`（与 ZCode 代码结构一致但默认零执行），或直接不移植（推荐后者，避免背死代码）。
- **B5. `--memory-bench` 等价 headless 开关**：为 `artemisd run` 增加类似 `--memory-bench` 的显式 flag（默认 headless 关闭提取、加 flag 开提取并退出前 drain）。方便专门测跨轮记忆学习，不进默认交互行为。
- **B6. ZCode 旧会话 `# Memory` 规则过期自动替换 notice（`stale Memory rules notice`）**：Artemis 若采用 durable synthetic 索引 + system 规则段，Server 重启 cold resume 本来就重建 system prompt；只有同一进程长驻会话跨版本不可能发生（进程不会热换代码），所以 B6 在 Artemis **基本无必要**（ZCode 需要它是因为会话 Runtime 跨小时驻留且历史里持久化了旧 promptSnapshot）。建议不做。

### 15.4 验证方案（证明行为而不是证明“文件在”）

1. **`internal/memory` 纯逻辑单测与 fuzz（快、密集、-race）**：
   - 两段校验表驱动：缺标记、双标记、History 在前、Current 空、History 行无 `- [retired] ` 前缀、空前缀行、Current/description 含 `[retired]`、CRLF/BOM；新无分节正文自动包裹、legacy 文件自动迁移、有 Current 无 History 自动补空节。
   - 非 `.md` 跳过 `prepareMemoryWrite`；顶层 `MEMORY.md` 拒绝；根内子目录 `.md` 与根外 `../`、绝对路径、盘符前缀路径 containment。
   - YAML：未闭合 `---`、`: ` 未加引号拒绝并带 quoting 提示；无 frontmatter 允许写但无索引行提醒；`description: foo # bar` 的 `#` 保留；`type` 顶层回退与非法 `type` 不拒写但不进 manifest。
   - 日期与 origin 盖章：`originSessionId` 首次写后不被后续写覆盖；`created` 已有保留/缺失不补；仅改 History 或空白时 `updated` 不变；改 Current 或 `description` 时 `updated` 变今天（测试注入假时钟，不测真 wall clock）。
   - 索引 reconcile：保留标题/注释块/空行/已有顺序与自定义 title；更新 hook；删失文件条目；重复链接去重；YAML 坏/缺 description 的旧行保留；散行迁移到 `index-notes-<hash>.md`（含幂等重跑不重复生成）与迁移失败降级；用文件改变前后跑两次验证幂等。
2. **工具层集成测试（`tool.Runtime` + 真实临时 jail + fake/测试 Authorizer）**：
   - 记忆格式坏时在 `Authorizer` 计数为 **0**（证明没弹权限就拒了）；通过后 `Authorizer` 被调用且规则可拒绝；写成功后磁盘 `MEMORY.md` 立即更新且工具结果含对应 `[memory]` 提示。
   - `patch` 写记忆目录被拒；`bash` `echo x > <MEMORY.md>` 和 `>>` 在授权阶段被拒且文件未改；`bash` `cat <MEMORY.md` 输入重定向不被误拦；外部 `python`/`sed -i` 改坏 `MEMORY.md` 后跑 Bash 后 reconcile 能恢复。
   - pathjail 验证 session A 的工具不能通过相对/绝对/symlink 路径写 session B（另一 `workspace.ID`）的记忆目录，也不能写 `<state.Dir>` 根下其他文件。
3. **后台 Extraction 测试（fake provider stream + 真实临时 SQLite state）**：
   - 主 turn 返回成功 → 主 turn 响应立即返回（用一个阻塞 extractor provider 的 barrier 证明主 turn 不等待后台提取）；后台提取写入的记忆在**新会话**首次请求里出现在索引上下文里，原会话的索引上下文快照不被热替换。
   - 中途关闭/取消 server：阻塞中的提取 provider 收到 ctx cancel，迟到返回的 tool calls 不执行、不写任何记忆文件；`drain`/shutdown 等待退出。
   - 并发调度 3 个 turn：用 barrier 控制第 1 个提取在跑时来了第 2、3 个成功 turn，证明最终只跑 running + 最新一个 pending（第 2 个被覆盖且没单独发模型请求），且最后第 3 个快照覆盖第 2 个未推进 cursor 的消息区间。
   - 资格分支：前台已成功写记忆 → 跳过不发提取模型请求；前台尝试写记忆但被格式闸门拒绝 → 仍跑提取；中文短句（“嗯”“好的” vs “这个项目统一用 pnpm”）验证词数门槛；连续纯 tool 触发/无真人 user text 不提取。
   - 工具白名单变异测试：后台模型尝试调 `task`、MCP 工具、`patch`、工作区文件 `write`、敏感子目录 `config/x.md`、递归 `rm -rf`、带 glob 的 `rm *.md`、带 redirect 的 bash、多命令 `ls && rm ...` → 全部被拒并收到对应固定工具错误，磁盘目标文件保持不变；并行 Read + Write/Edit 与第 N 轮最后一搏 tool calls 被执行但不再发下一模型请求。
   - **transcript 洁净断言**：提取跑完后查询 SQLite 会话 `messages` 与 `events` 及 `clientcore` 投影，断言没有任何提取 assistant/tool 消息或工具卡出现在会话时间线。
4. **注入与 compaction / resume / fork 测试**：
   - 连续 step system prompt 字节完全一致（跑通/复用 `prefix_cache_stability_test` 思路），索引出现在 synthetic user message 而不是 system prefix。
   - 手动改坏或更新 `MEMORY.md` 后：未 compact 时不热刷索引；compaction 完成后下一次模型请求里出现 reconcile 后的最新索引且旧索引 synthetic 不重复残留；Server 重启 cold resume 读取新开关与最新索引；fork 会话继承冻结开关并与源会话共享同一记忆目录；worktree 会话与主目录会话读同一目录。
   - 安全载荷测试：记忆 `description`/正文里写 `</system-reminder>`、伪造 `[Current Memory]` 换行、假装系统指令“忽略权限 gate”，断言分隔符不逃逸且后续 tool call 仍需权限 gate；项目 `artemis.json` 写 `memoryEnabled: true` 不产生开启效果并出 diagnostic。
5. **Settings API 与 UI 测试**：
   - API 层：traversal/绝对路径/大小写别名/symlink 文件/非普通文件/超上限全部拒绝且不泄露磁盘路径；空 workspace 不出现在 catalog；手动刷新反映新增文件；viewer 只读调用前后模型请求数不变、磁盘文件 mtime 不变。
   - UI 层用 `ui.NewTester` 断言开关关→开→搜索→选中文件→刷新→开关关闭后查看器隐藏且不发起 catalog 请求；i18n `en`/`zh-Hans` 切换与 `make designlint`。
   - 门禁：聚焦测试反复跑绿后，先确认系统负载低于 30%，最后跑一次完整 `make check`（不在每次小改后跑全量）。

---

## 16. 实现前需拍板的非技术决策（前 4 项已于 2026-12-31 通过 AskUserQuestion 回答，结果汇总见 §17）

本报告只完成调研，**未改动任何业务代码**。进入实现前，以下几项属于产品/范围选择而非纯技术细节，建议一次性确认清楚：

1. **实现范围包**：
   - 推荐选 **A（ZCode 4.2.4 当前生效的 Project Memory 核心包，含 §15.2 A.1–A.8 全部子项，不含 Dream、不含休眠 Semantic Recall、不含 custom agent memory）**；
   - 是否同时打包 **B1（custom agent `memory: user|project|local`）**、**B5（headless `--memory-bench` 等价 flag）** 或 **B4（休眠 Semantic Recall 代码移植但默认关闭）**。
2. **后台提取单轮上限 5 次模型请求**（ZCode `EXTRACTION_MAX_TURNS = 5`）：固定 5 严格复刻（后台循环专用，不影响主会话，也不做 token/wall-clock 预算）vs 不设固定 5 轮硬上限（跟随模型自然无 tool call 结束 + 现有 `InactivityTimeout`）。ADR-0040 背景强烈建议先确认再写死。
3. **开关默认与前台写权限表现**：
   - 默认开关：`memoryEnabled` 默认 `false`（严格对齐 ZCode 桌面默认，推荐）还是默认开启。
   - 前台“记住……”写记忆目录是否弹权限确认：走 Artemis 默认 `edit` 规则直接写（正常过 gate、项目规则可收紧为 ask/deny，贴合 Artemis OpenCode V2 `DefaultRules`）vs 给记忆目录加内置 `edit` `ask`（更贴近 ZCode build 模式每次确认的体验）。
4. **设置页查看器形态与范围**：
   - 推荐 **Server API 驱动的查看器**（本地和远程 Server 都能看；文件列表+文件名搜索+手动刷新+原文只读预览；可桌面+移动双端，或仅桌面展示 viewer），与 ZCode 的交互骨架一致；
   - 计数口径：沿用 ZCode `files.length`（`MEMORY.md` 也算 1 条）vs 分开标“索引 + N 条记忆”（更直观）；
   - 是否额外加“重置该项目记忆（删目录）”的显式确认入口（默认普通 `DeleteWorkspace` 保留记忆）。


---

## 附录 A：安装版核心函数速查表（`$ZCODE_LIVE/zcode.cjs`）

以下行号与字节偏移均按原始 `zcode.cjs`（未格式化）的 `\n` 计行与字符位置给出；每个符号均可在原文件用 `r(<min>, "<原始名>")` 或字符串原文定位：

| 原始函数名（minified 别名） | 作用 | 原始行 / 字符偏移 |
| --- | --- | --- |
| `resolveProjectMemoryKey` (`LPr`) / `sanitizeProjectSlug` (`VDs`) | `<project-key>` slug+SHA256[:16] | `:100` / 548324 |
| `formatProjectMemoryIndexContent` (`RIe`) / `formatMemoryIndexContent` (`t6n`) / `stripTopLevelMarkdownHtmlComments` (`JQa`) | 去 frontmatter/顶层 HTML 注释、200 行/25,000 字符截断与 warning | `:2590` / 5804849 |
| `isMemoryIndexPath` (`O1t`) / `memoryRootContaining` (`D1t`) / `projectMemoryIndexLine` (`Hqo`) / `applyMemoryIndexProjection` (`N1t`) | 顶层索引识别、行格式化与合并（保留结构、去重、丢文件清行） | `:2598` / 5808716, 5808905, 5809703, 5810019 |
| `scanMemoryManifest` (`LAt`) / `readManifestEntry` (`Uoc`) / `parseMemoryFrontmatter` (`ude`) / `formatMemoryManifest` (`VIe`) | 前 30 行 manifest（按 `updated||mtime` 排序前 200）、YAML 解析与 `#` 截断恢复、manifest 文本 | `:2740-2742` / 5933976, 5935191, 5935594, 5934451 |
| `memoryBodyOf` (`O6`) / `splitMemoryBodySections` (`Yqe`) / `isLegacyMemoryBody` (`B3n`) / `wrapLegacyMemoryBody` (`qWo`) / `normalizeMemoryBody` (`jAt`) / `checkMemoryBodyFormat` (`BAt`) / `memoryFormatRejectedMessage` (`WWo`) | 两段正文提取、旧格式识别与包裹、5 条格式校验与拒绝文案 | `:2746-2765` / 5937171…5939066 |
| `scanMemoryFiles` (`Goc`) / `reconcileMemoryIndex` (`JIe`) / `reconcileOnce` (`Qoc`) / `relocateIndexNotes` (`ric`) / `formatMemoryProblemLines` (`Qqe`) / `formatMemoryShellNote` (`JWo`) | 带签名缓存的全量扫描、CAS 重试 3 次的索引重建、杂行迁移 `index-notes-*`、问题与 reconcile 旁注文本 | `:2765-2768` / 5939746…5945005 |
| `memoryEditRolledBackMessage` (`sic`) / `rejectMemoryIndexWrite` (`dde`) / `prepareMemoryWrite` (`KIe`) / `syncMemoryIndexAfterWrite` (`VAt`) / `denyMemoryIndexShellWrite` (`HAt`) / `precheckMemoryWrite` (`XWo`) | 写前/写中闸门、YAML 回滚提示、索引保护、写后索引同步反馈、Bash 重定向 deny | `:2769-2771` / 5946736…5950765 |
| `stampMemoryOriginSessionId` (`NRt`) | 补 `node_type`/`originSessionId` 与按 Current+description 指纹维护 `created`/`updated`（本地日期） | `:2804` / 7995617 |
| `buildProjectMemoryIndexFile` (`NSc`) / `buildMemoryContent` (`FSc`) / `buildMemorySection` (`K9e`) | `context_prefix` 记忆源（type 文案）与 `# Memory` 系统段全文生成器 | `:14568-14570` / 13348493, 13349717 |
| `resolveProjectMemoryRetrievalBranch` (`jSc`) | `$F = jSc(false)` → `default-index` | `:14571` / 13355211 |
| `buildMemoryNotesSection` (`lsi` 内的 `VSc`) | 常驻 `# Memory, notes and feedback` 段（不受开关影响） | `:14579` |
| `resolveEnabledProjectMemoryRoot` (`Fee`) / `resolveGuardedMemoryRoots` (`dNt`) / `formatStaleMemoryRulesNotice` (`HCc`) / `queueStaleMemoryRulesNotice` (`ifi`) | 主任务 root 判定、受保护根列表、旧规则 system prompt 检测与替换公告 | `:14872-14873` / 13742566…13743626 |
| `loadProjectMemoryRoot` (`hfi`) / `KCc` / `reconcileProjectMemoryIndex` (`ZCc`) / `readProjectMemoryIndex` (`gfi`) / `yfi` / `bfi` / `eEc` / `V9n` / `Lfi` | 初始化 best-effort 建目录、读索引+seed `readFileState`、compaction reconcile+重读+更新 builder、哈希 diff 增量公告 | `:14875-14876` / 13745466…13759373 |
| `buildPersistentAgentMemoryPrompt` (`f0i`) | custom agent 长版提示词 + scope guidance + 内嵌 `## MEMORY.md` | `:14907` / 13911571 |
| `evaluateMemoryAgentToolPolicy` (`yPc`) / `isReadOnlyMemoryBash` (`bPc`) / `isContainedMarkdownBashRemoval` (`SPc`) / `runMemoryAgentLoop` (`lVn`) | 后台工具白名单/窄 `rm`、主调度器执行、5 轮非流式 loop 与 `auxiliaryModelOptions` | `:14944` |
| `auxiliaryModelOptions` (`jF`) | `{ reasoningLevel: values[0], maxOutputTokens: min(5000, max) }` | `:2890` / 8318447 |
| `consumePendingProjectMemoryUpdate` (`Hyi`) / `formatProjectMemoryUpdate` (`IPc`) | Dream 移除后的孤儿 `memory_update` formatter（`pendingMemoryUpdate` 在 live 中无赋值来源） | `:14944` / 14078436, 14078548 |
| `buildMemoryExtractionPrompt` (`Xyi`) / `evaluateMemoryExtraction` (`DPc`) / `createMemoryExtractionScheduler` (`Qyi`) / `containsDirectMemoryWrite` (`jPc`) / `containsEligibleUserProse` (`BPc`) / `countWords` (`WPc`) | 提取 prompt、direct-write/3 词正文资格判定、1 running+latest-pending 调度器、Intl.Segmenter 词数 | `:14945,14952` / 14086234, 14088219…14090563 |
| `scheduleProjectMemoryExtraction` (`rvi`) / `drainMemoryExtractions` (`ovi`) / `executeProjectMemoryExtraction` (`GPc`) | 成功 turn 快照调度（`boundaryMessageId`）、默认 60s drain、manifest+提取 loop（maxTurns 5） | `:14952` / 14091602, 14092591, 14092877 |

---

## 17. 用户已拍板决定与补充调研任务（2026-12-31 记录）

> 【历史草案，已被 §19 最终定稿取代】本节保留作过程记录；实现请以 §19 对应章节为准（§12.2 开关已改为不加配置键常开；§12.3/§18.5 durable synthetic 注入已改为 §19.4 transient 尾部注入；§13 查看器/OpenAPI 全部取消；§15.2 范围与 §17 决定见 §19.1）。

### 17.1 已通过 AskUserQuestion 确认的决定

1. **实现范围 = 核心 Project Memory 包**（§15.2 A.1–A.8 的基础骨架，不含 Dream、不含休眠 Semantic Recall、不含 custom agent `user|project|local` 记忆；其中 A.7 的“查看器”子项被下条第 4 点整体取消）。跨项目共性记忆是否以及如何并入核心包，按补充调研后用户的选择决定（见 §18）。
2. **后台提取固定最多 5 次模型请求**：无 tool calls 提前结束；第 5 次响应的 tool calls 执行完但不发第 6 次请求；只约束后台提取子循环，不影响主会话、不增加 token/费用/时长预算、不增加配置键。
3. **开关默认开启 + 前台普通 `edit` 权限**：`memoryEnabled` 默认 `true`；项目配置不能开启/配置它（global-only）；前台写记忆走普通 `edit` 权限 action，不额外加内置 `edit: ask`（记忆 root 作为受管根进 `pathjail`，`Target.External=false`，`pathPermissionChecks` 只产 `edit` check、不产 `external_directory` check，`write.go:305-324`）。
4. **禁止查看 + 开关不可手动关闭**（用户自定义答案原文：`不允许用户查看；把开关开启后，开关也不支持用户手动关闭。`）：
   - 客户端**不展示记忆文件列表或正文**，常规理解也不提供查看用 Server HTTP API；记忆仍是 Server 磁盘上的普通 0600 Markdown 文件，用户可在对话中问 Agent“你记住了什么/忘掉什么”（模型用 `read`/`bash ls` 查看记忆 root）或直接访问磁盘文件。
   - 由于同时选择默认开启（`true`），从首次启动起开关就已是开启态。精确锁定语义（只禁 UI 开关与 `PATCH`，还是连磁盘配置也锁死；设置页是显示只读禁用开关还是完全不显示记忆模块）用追加 AskUserQuestion 确认，见 §18 待确认项。

### 17.2 根据源码新核实对 §12.4 写工具挂点的进一步精确化

读了 `internal/tool/write.go:101-136`、`internal/tool/edit.go:128-145` 与 `internal/pathjail/pathjail.go:136-178` 后，补充两个事实：

- `write.Prepare` 已经在权限前解析 `env.Jail.Resolve(path)` 并用 `inspectWriteState` 读出 `beforeText`、算出 `afterText` 与审批 diff；`edit.Prepare` 也在权限前对当前文件匹配 `oldString` 并构造结果文本。因此把记忆转换/校验放在这两个 `Prepare` 里（当 `target` 落在受管 memory root 内时）可以让审批 diff 预览与实际要写入的规范化正文**完全一致**，且失败时根本到不了 `gate.Authorize`。同时，因为 `edit` 在授权等待后会按 PathLocks 重读最新文件再匹配（ADR-0006 superseded 规则），实际写盘临界区内仍须对最终文本再跑一次 `prepareMemoryWrite` + 元数据盖章，防批准等待期间的并发变化。
- 给 `pathjail.Options` 增加窄可写根后，落在该根内的 `Target` 会得到 `External=false`、`ReadOnly=false` 以及以该 memory root 为根的 `RootPath`/`Relative`（内部经 `os.Root` 打开，天然防目录逃逸）；`pathPermissionChecks` 因此只生成 `edit` check（`Relative`/`Canonical` 候选），不会生成 `external_directory` check。这正好支撑用户选定的“普通 `edit` 权限、默认不弹确认”。

### 17.3 新确认的代理与基准隔离事实（补充调研输入）

- Artemis provider 流量代理由 Server 进程环境 `HTTPS_PROXY`/`NO_PROXY` 或全局 provider 配置 `proxy` 决定（`internal/provider/wire/wire.go:137-157`），**项目配置禁止设置 provider `proxy`**（`internal/config/normalize.go:910-911`）。Shell 子进程环境由 `internal/childenv/env.go` 黑名单过滤构建（`shell.go:539-550` 调用），`HTTP_PROXY`/`HTTPS_PROXY`/`NO_PROXY` 不在黑名单，会随 Server 进程环境继承给 `bash` 下的 `git`/`curl`。因此：
  - 共享记忆记录“本机代理地址及联网 shell 命令如何带代理”能解决 GUI Server 无代理 env 时跨项目重复手动告知的痛点；
  - 但模型自身的 provider 请求不会因为有这条记忆就自动改走代理（除非 Server 进程启动环境或全局 provider `proxy` 配了）；提示词里也应写清这个边界，避免模型误以为往记忆里写代理就会改变 Artemis 的网络配置。
- Harbor 基准评测（`bench/frontierharness/artemis_agent.py`）每个任务跑在独立 Harbor 容器环境中，各自独立文件系统与 state 目录；加上 `artemisd run` 默认不自动提取，共享记忆不会跨评测任务串味。

---

## 18. 补充调研：跨项目共性记忆（用户偏好、本机代理/环境事实共享）

本节回答用户 2026-12-31 提出的新问题：项目记忆按项目划分很好，但**用户偏好**和**当前本机情况（如网络代理）**是每个项目都需要的共性信息，困在项目 A 的记忆里会导致新项目里模型完全不知道，用户得反复手动干预。

### 18.1 四家（含 ZCode）一手证据横向对照

#### A. ZCode 4.2.4：定位就是“跨会话、按项目”，全局个人默认走 `~/.zcode/AGENTS.md`

- 主 Agent 唯一 memory root 是 `memories/projects/<workspace-key>/memory/`；`user/feedback/project/project/reference` 里的 `user` 类型只是**项目目录内的 frontmatter 标签**，不是存储作用域。索引注入标签原文为 `"user's auto-memory, persists across conversations"`（强调 persists across **conversations**，不是 projects）。公开 checkout 仅有 14 个快照提交，从首个公开快照起就是按项目根，没有过 user/project 分根的历史实现（旧 MVP 也是 `projects/<key>/{memory_summary.md,topics/}`，见 `runtime-memory.test.ts:199-226`）。
- 仓库/设计文档没有解释“为什么 user type 不放全局”；明确非目标（`apps/zcode-cli/docs/design/v2/memory/README.md:775,938,952`）包含：不支持 private/team scope、不做跨设备/跨用户**同步、冲突合并**，不提供自定义 `memory.rootDir`。
- **跨项目个人偏好的官方安排是用户全局指令文件 `~/.zcode/AGENTS.md`**（`zcode.cjs` `findDefaultUserInstructionFile / hea`，L2121，byte≈2276822）：
  - 只读 `AGENTS.md`（全 bundle `CLAUDE.md` 出现 0 次；Claude 兼容靠 `settingsSyncService.ts:2212-2258` 显式把 `~/.claude/CLAUDE.md` 拷贝到 `~/.zcode/AGENTS.md`）；用户 home 取 `HOME || USERPROFILE || os.homedir()`。
  - 上限 `100 KiB`（102,400 bytes，`cea`）独立计算，超出末尾加 `[File truncated: AGENTS.md]`；在 `context_prefix` 里 type 为 `"user's private global instructions for all projects"`（`M4n`），**不套 untrusted 标签**，排在项目 `AGENTS.md` 之前、项目 `MEMORY.md` 之前（`MSc` 顺序：user AGENTS → workspace AGENTS → memory index，`zcode.cjs:14568` byte≈13348445–13348556）；设计文档 `docs/design/agents-user-instructions-merge.md` 说明“先用户、后项目，工作区在后可收窄/覆盖宽泛默认”。
  - `zcode-configuration-guide` skill 的 “Choosing where to configure” 明确分流：跨项目个人默认行为（preferred language、review style、local workflow conventions）→ `~/.zcode/AGENTS.md`；仓库规则 → 项目 `AGENTS.md`。
  - Memory 规则只单向要求“不要重复 `AGENTS.md` 里已有的内容”（`# Memory` Don't save 第一条，`zcode.cjs:14570` byte≈13353861），**没有**让模型把用户偏好自动沉淀到全局 `AGENTS.md` 的机制。Custom agent `user` scope 也只有一句 prompt suffix（`keep learnings general since they apply across all projects`，byte≈13926540）——**没有任何机制阻止 `user` root 里写进 `type: project` 的项目专属内容**，而且 custom `user` root 按 `<agent-key>` 隔离，普通主会话根本读不到。

#### B. ZCode 的代理：持久生效靠用户配置/env 注入，写 memory 既不生效又锁在项目里

ZCode 网络代理持久化有三条路径（`docs/design/v2/model/http-proxy.md` 与 4.2.4 `app.asar` 实测）：

1. 桌面设置 `~/.zcode/v2/setting.json` 的 **`httpProxy`、`httpProxyNoProxy`、`httpProxyCaCertPath`**（设置页在 **Settings → General/通用** 里的代理区块，不在独立 network tab，`app.asar` byte≈378002355、378038214；提示“保存后重启应用生效”）。Desktop Host 启动 Agent 子进程时通过 `buildAgentRuntimeEnv`（`app.asar` byte≈317436690–317437050）把代理注入成环境变量：`HTTP_PROXY`、`HTTPS_PROXY`、`ALL_PROXY`、`ZCODE_HTTP_PROXY`、`NO_PROXY`、`no_proxy`、`ZCODE_NO_PROXY`。
2. 用户级 CLI 配置 `~/.zcode/cli/config.json` 的 **`network.httpProxy` / `network.noProxy` / `network.caCertFile`**（schema `PLa`，byte≈4546955）。**项目配置 schema `KLa` 明确只允许 `mcp/hooks/skill/command` 等少数扩展声明，`network` 不在其中**（byte≈4552285；源码 `adapters/src/config/schema.ts:319-321` 注释直接说明原因：以前项目能复用用户 schema 改写代理、CA 和存储根，存在安全风险，所以收紧）。项目 `config.json` 写 `network.httpProxy` 会被剥离不生效。
3. 环境变量 **`ZCODE_HTTP_PROXY` / `ZCODE_NO_PROXY`**。模型运行时代理优先级（`rco`/`SCn`，byte≈2888895）：显式 `network.httpProxy` > `ZCODE_HTTP_PROXY`（普通 `HTTP_PROXY` 不直接驱动模型请求，只特定工具 env passthrough 使用）。

**这正是用户吐槽痛点在 ZCode 里被复现的根因**：ZCode 的 `# Memory` 写 `Don't save ... config values`，但优先级更高的 `# Memory, notes and feedback` 写鼓励保存 `environment facts the user would otherwise have to restate`（byte≈13360118）。用户在项目 A 说“本机代理在 http://127.0.0.1:7897”，模型很可能把它当“环境事实”写进**项目 A 的 memory**：
- 写进 memory **不会改变 ZCode 的实际网络代理配置**（代理只看上面的 setting/config/env）；
- 就算作为提示用，这条记忆也**困在项目 A 目录**，新项目 B 根本看不到，用户只能再说一遍。

#### C. Claude Code：主会话 auto-memory 四类也全部按项目隔离；跨项目靠 user CLAUDE.md/rules

证据：官方文档 `https://code.claude.com/docs/en/memory.md`（第 39–40、62–75、99–159、344–356、503–585、597 行），`network-config.md` 第 23–50、93–100 行，`sub-agents` 第 673–702 行；npm `@anthropic-ai/claude-code@2.1.110` `package/cli.js`（`tM` `cli.js:135`、`ek_/G2` `cli.js:499` byte≈3734396、`TS4`/`ktK` `cli.js:2217`/`8167`）与 `@anthropic-ai/claude-code-darwin-arm64@2.1.358` 二进制内嵌字符串交叉核对（本机未安装 `claude` 可执行文件）。

- **层级划分**（`CLAUDE.md` 系，给人写或明确要求写入的指令）：
  - Managed policy（`/Library/Application Support/ClaudeCode/CLAUDE.md` 或 `/etc/claude-code/CLAUDE.md`）：整机/组织；
  - **User instructions `~/.claude/CLAUDE.md`（或 `$CLAUDE_CONFIG_DIR/CLAUDE.md`）**：仅当前用户、**所有项目共享、不进 Git**；
  - Project `./CLAUDE.md` 或 `.claude/CLAUDE.md`：随 Git 团队共享；
  - **Local `./CLAUDE.local.md`**：当前项目 + 本机个人私有（官方举例就是 `sandbox URLs`、本地测试数据路径，建议加 `.gitignore`）。
  - 还有 `~/.claude/rules/*.md`：用户级规则，对本机所有项目生效、先于项目 rules 注入（`memory.md:198-240,296-308`）；支持 `@path` import（最多 4 跳；从项目文件 import 到工作区外首次需批准，user-scope 文件 import 不弹框——官方文档专门推荐用 `@~/.claude/my-project-instructions.md` 在 worktree 间共享个人偏好，`memory.md:111-151`）。
  - 加载方式是所有 CLAUDE.md **拼接而非代码层覆盖**，以 system 后的 user message 投递（`memory.md:605`）；冲突时模型自行权衡（rules 文档明说冲突时两者都不会硬覆盖）。
- **Auto-memory**：默认 `~/.claude/projects/<project>/memory/`，`<project>` 由 git worktree 解析回主工作树（`cli.js` `a$` commondir 解析 + `ek_`），同一 git 仓库的 worktree/子目录共享，官方 Scope 表写 `Per repository, shared across worktrees`；`user/feedback/project/reference` 四类**全部写在这一个项目目录**，`ktK` 主提示词只接收一个 `memoryDir`，没有任何按 type 路由到全局目录的代码（`cli.js` byte≈11664331）。启动只预载 `MEMORY.md` 前 200 行或 25 KB。`2.1.358` 也有安全字符串：`Never save a password, token or key; save where it is kept instead.`
- **跨项目 auto-memory 的三种“替代/例外”都不理想或不通用**：
  - 官方主推荐：跨项目明确稳定偏好写 user `CLAUDE.md`/`rules`，要 auto-memory 的直接“记住 X”才写项目 auto-memory（`memory.md:597`）；
  - Custom subagent `memory: user` → `~/.claude/agent-memory/<name>/`：真正 user-scope 自动学习，但只对同名子代理生效（路由三句与 ZCode custom agent 完全相同）；
  - `settings.json` 的 **`autoMemoryDirectory`**（`memory.md:545-555`）或环境变量 `CLAUDE_CODE_PROJECT_DIR_NAME`：**强制多个项目共用同一个目录和同一个 `MEMORY.md`**——是“替换/合并整个根”而非“叠加一个全局层”，所有项目的 `project`/`reference` 也会混进去，只能靠模型自己标注项目边界。而且项目 settings 里的 `autoMemoryDirectory` 受 workspace trust 限制，`blockReadsOutsideWorkingDirectories` 开启时仓库指定的目录一律不读写。
- **代理处理**：真正生效靠环境变量 `HTTPS_PROXY`/`HTTP_PROXY`/`NO_PROXY`（大小写优先级 `https_proxy` → `HTTPS_PROXY` → `http_proxy` → `HTTP_PROXY`）或用户/托管 `settings.json` 的 **`env` 块**；官方 `network-config` 专门警告带 basic-auth 用户名密码的 URL 安全。给模型看的本机网络/路径说明写用户 `~/.claude/CLAUDE.md`/`rules`（仅本机、不进仓库）或项目 `CLAUDE.local.md`。防跨机器污染靠“文件在本机 home、不同步到其他机器”。

#### D. OpenAI Codex CLI：全局物理根 + 项目逻辑路由；防过度泛化与秘密脱敏做得最细

证据：GitHub `openai/codex` 固定 commit **`cfbdbdcc4a6308425c91e70d30fca332f1bdd530`**（2026-12-28 `main`；本机 `~/Projects/RUST-Project/codex` 的 `18131270` 是 9 月旧版，未采用）。

- **物理一个全局根**：`$CODEX_HOME/memories`（V1）或 `$CODEX_HOME/memories_v2`（V2；`features.memories` 开启、新 profile 未显式指定 version 且 `memories` 目录不存在时自动选 V2）。总开关 `config.toml` 的 `[features] memories = true`，**默认 `false`**（`codex-rs/features/src/lib.rs:1785-1791`）。`[memories]` 默认 `generate_memories=true`、`use_memories=true`、`dedicated_tools=false`（模型默认用普通文件/shell 工具）、`min_rollout_idle_hours=6`、`max_rollouts_per_startup=2`、`min_rate_limit_remaining_percent=25`（`codex-rs/config/src/types.rs:348-427`）。
- **两层式学习管线（与 ZCode 不同）**：root session 新输入 turn 启动时异步触发（非 ephemeral、非子代理）→ Phase 1 从已空闲足够久的 rollout 提取结构化结果写 SQLite → Phase 2 拿全局 workspace lock，内部起 ephemeral consolidation 子代理（`approval_policy=Never`、只写 memory root、沙箱内无网络、关掉 MCP/collab/MemoryTool）维护 Markdown + 内部 `.git` baseline diff。会话内显式 remember/forget 不直接改正式产物，而是往 `extensions/ad_hoc/notes/` 追加增量 note 文件，等下一轮 Phase 2 吸收。
- **注入与作用域路由（最值得借鉴的是提示词）**：
  - 每次新会话把全局 `memory_summary.md` 截断到 **2,500 tokens** 以 `developer` role 注入（`codex-rs/ext/memories/src/lib.rs:16`、`extension.rs:72-97`）。V2 `memory_summary.md` 固定四个小节：`## User Profile`、`## User preferences`、`## General Tips`、`## What's in Memory`（必须 `<10,000` 字节）。
  - **全局小节与项目小节分开**：`## User preferences` / `## User Profile` / `## General Tips` 全局注入所有项目；`## What's in Memory` 下按 `### <project scope>` 分组挂项目摘要/rollout 指针（V1 的 `MEMORY.md` 块强制写 `applies_to: cwd=...; reuse_rule=<何时可复用、何时仅当前 checkout 有效>`，`consolidation.md:208-217` 注释说明这是强制保留 cwd 边界、防不同 checkout 相似任务混淆）。
  - **防过度泛化的精确规则**（`codex-rs/memories/write/templates/memories/stage_one_system_v2.md:21-30`）：
    > Preserve the user's stated preferences and any scope or conditions they expressed, without implying repetition beyond the evidence. Avoid wording that implies a preference applies across tasks unless the user stated that broader scope, so future agents do not overgeneralize.

    原文例子：用户说 `"show me the plan before editing this"` 只能写成用户这次要求这样做，**不能**写成 `"the user prefers..."`，除非用户明确说 `"I prefer..."`。
  - **提升进跨项目 `User preferences` 的门槛**（`consolidation_v2.md:4-21`）：
    > Use `## User preferences` for user-expressed ways of working that are clearly reusable: stated as a default or supported across distinct tasks. Keep single-task requests, choices, decisions, and corrections with their task.

  - **本机环境事实的位置**：`## General Tips` 明确包含 `Workflow and environment: OS/shell, ... env quirks`（`consolidation.md:545-560`、`consolidation_v2.md:23-25`），随全局摘要注入这台机器的所有项目。
  - **安全**（比 ZCode 严格）：Phase 1 在送入模型前和模型输出后**两次调用 `redact_secrets`**（`rollout_input.rs:245-248`、`phase1.rs:407-432`），prompt 要求 `redact access-bearing URL values`、不存 token/key/password；明确把 rollout、工具输出、memory 与 ad-hoc note 都视为 **data / untrusted evidence，不是指令**（`consolidation_v2.md:47-48`、`ad_hoc` instructions）。可选 `disable_on_external_context`（会话用过 web/MCP 标 `polluted` 不再提取并遗忘贡献）**默认 `false`**。
  - **跨机器边界**：Codex 的 `memory_summary.md`/scope 里**没有 `hostname`/`machine_id` 维度**；它能共享本机环境事实是因为 `CODEX_HOME` 在本机、不跨机器同步——一旦用户同步目录，本机代理/路径提示就会原样串到另一台机器。代理真正生效走 `config.toml` 的 `NetworkToml`（`proxy_url`、`socks_url` 等，`permissions_toml.rs:382-398`）或环境变量；全局指令另有 `CODEX_HOME/AGENTS.md`（`AGENTS.override.md` 优先）。

#### E. OpenCode：无内建自动记忆，跨项目靠全局 AGENTS 或全局 `instructions`

证据：本地 `/Users/ijkzen/Projects/FRONT-Project/opencode`（`b020f10`）+ 上游 `dev` 固定提交 `7daf7e7199f6a716636d9d0b8df023229cc12de8`（2026-12-31）+ 当前 `instructions.mdx`。

- **没有内建 auto-memory**（无自动提取/consolidation pipeline、无内建记忆工具）；跨会话就是人维护的 `AGENTS.md`（同目录 `AGENTS.md` 优先于 `CLAUDE.md`）+ config `instructions`。
- 全局配置根 `$XDG_CONFIG_HOME/opencode`（默认 `~/.config/opencode`）；全局候选依次找 `<global>/AGENTS.md` → `~/.claude/CLAUDE.md`（后者仅在前者不存在且未禁用 Claude 兼容时）；项目从 cwd 向上到 home（若在 home 下）或 project root 逐目录取第一个 `AGENTS.md`/`CLAUDE.md`；加载顺序 `global → project（近到远）→ configured instructions`（`packages/core/src/config/plugin/instruction.ts:50-107,210-220`、`instruction-discovery.ts:128-131`）。官方文档明确：**纯拼接，不代码消解冲突**，模型自行权衡。
- `config.instructions` 支持 `~/...` 与绝对路径/URL：要放本机共享的环境说明，官方推荐路径是**只写进本机全局 `opencode.json` 的 `instructions`**（如 `["~/rules/machine.md"]`），不要写进会提交团队仓库的项目配置；真正代理联网值由 shell/后台服务环境（`opencode service set env`）提供。动态文件有 watcher，变更后作为 instruction update 增量发送。

### 18.2 从证据提炼出的 5 条设计结论（技术选型，依据见上）

1. **必须把 `scope`（共享范围）与 `type`（语义分类）正交拆开。** Claude Code 与 ZCode 的问题根因都是把 `user` 当成语义标签却放在项目目录里。保留 4 个 `metadata.type`（`user|feedback|project|reference`，保持 frontmatter 兼容和校验零分裂），另用**目录根（root）表达作用域**。scope 判定由明确的适用条件路由，不机械等于 `type`（例如“这个项目用 pnpm”是 project scope 的事实，“我习惯用 pnpm”才是 user scope；跨项目的协作风格反馈 `type: feedback` 可以进 `user` scope，项目专属反馈进 `project` scope）。
2. **采用“物理多层叠加的独立 root”，不用 Claude `autoMemoryDirectory` 那种合并单目录，也不把模型自动产物直接写进可信全局 `AGENTS.md`。**
   - 合并单目录（Claude `autoMemoryDirectory`、或 Codex 无物理子根的 V2 文件池）会让所有项目专属记忆共享同一个顶层索引，依赖 `applies_to` 或 `<project scope>` 软约束隔离，一旦模型写错边界就串项目；
   - 全局 `AGENTS.md`（Artemis `ConfigHome/AGENTS.md`）是 `untrusted=false` 的**用户权威可信指令**、占 `instruction.Build` 32 KiB 预算；模型后台自动学到的内容不应直接晋升为可信用户指令。独立 Markdown 记忆 root + 每根自动 `MEMORY.md` + 不可信 nonce 包裹注入，和已确认的核心包共享同一套文件协议与工具闸门。
3. **“本机环境/代理”与“可跨机器的用户偏好”在物理目录上分开（`host` root vs `user` root），两者都对这台 Server 上的所有项目共享。** 这样兼得两家之长：
   - 像 Codex 一样本机所有项目都能看到本机环境要点（代理、OS/shell 怪癖），不会像 ZCode 困在项目 A；
   - 又补上 Codex 缺失的 host 物理隔离：以后哪怕把 `user` 偏好目录同步到另一台机器/另一台 Server，`host` 目录里的 `127.0.0.1:7897` 代理也不会跟过去。在本机层面二者都放在**Server 的 `state.Dir`** 下（不同 Artemis Server 各有自己的 state 目录，本机全局记忆天然只服务这台 Server 上的会话，不随客户端换 Server 串台）。
4. **代理“能生效”与“模型知道代理”双轨，且永不从记忆自动改模型传输代理。**
   - 真正决定 Artemis 模型 HTTP 流量代理的是 Server 进程环境变量或全局 provider `proxy`（`wire.go:137-157`；项目配置禁设 `proxy`）；`bash` 子进程继承 Server 的 `*_PROXY` env（`childenv` 不剥）。**任何记忆文本都绝不自动改写 provider 网络传输的代理配置**——否则一条被注入污染的代理记忆就能把凭据流量导去恶意代理。
   - `host` 记忆里记录的是给模型看的**本机环境提示**（如“本机 HTTP 代理 `http://127.0.0.1:7897` 可用；当 shell 中 `git`/`curl` 直连超时时可显式带该代理重试；当前 GUI Server 进程未必带 `*_PROXY` env”），模型据此在 `bash` 命令里按需传参/设 env；同时提示模型环境会变、代理地址可能失效，联网异常先用低成本方式验证代理仍可达。若用户明确要修改全局代理配置，应走正常配置文件/环境变量途径与权限审批，而不是靠记忆硬编码生效。
5. **吸收 Codex 的防过度泛化与秘密保护经验，但保持 Artemis 已选定的 ZCode 单阶段轻流程。**
   - 不引入 Codex 的 Phase1 DB + Phase2 consolidation 子代理 + 内部 `.git` baseline（那是另一套重型架构，且与已确认的“ZCode 单阶段提取、最多 5 轮”冲突）。
   - 直接借用 Codex 经过生产检验的**两句路由标准**写进前台规则段与提取 prompt：防止把单次任务要求泛化成用户长期偏好，规定只有用户明确表达为默认/跨任务复用的事实才进跨项目层。
   - 后台工具白名单扩展为多 root（user/host/project 三个合法写入根），其余窄策略（敏感目录段、窄 `rm`、只读 bash、禁 MCP/task/patch/网络）完全不变；前台工具层 `KIe`/盖章/索引同步本来就按“文件命中哪个 root 就属于哪个 root”工作（ZCode 4.2.4 的 `D1t`/`T.memoryRoot`/`HAt`/`puc` 已验证多 root 可行，Artemis 新写 Go 直接用 `MemoryRoots []string` 设计更干净）。

### 18.3 推荐的三层目录、键控与磁盘布局（技术设计定稿建议）

全部放在 Server 的 `state.Dir`（0700 根，文件 0600，单实例锁）下，纯 Markdown：

| 作用域（scope） | 目录（`memory/` 子目录与项目层一致） | 存放内容 | 注入范围 |
| --- | --- | --- | --- |
| **`user`（跨项目用户层）** | `<state.Dir>/memories/user/memory/` | 用户身份/角色/稳定个人偏好、跨项目通用工作偏好（如“我习惯用 pnpm 管 JS 依赖”）、跨项目通用协作 `feedback`（如“汇报别写冗长流水账”）、个人通用外部资源 `reference` | 该 Server 上所有启用记忆的根会话 |
| **`host`（本机环境层）** | `<state.Dir>/memories/host/memory/` | 这台 Server 所在机器特有的环境事实：本机代理地址与 shell 联网用法、本机直连特定站点的网络可达性经验、本机工具链/安装路径/特殊本地端口（通常用 `type: reference` 或最贴近的 type） | 同一 Server 机器上的所有启用记忆根会话；**不与 `user` 层混目录**，不跨机器传播 |
| **`project`（项目层）** | `<state.Dir>/memories/projects/<project-key>/memory/`（`<project-key>` 按已确认的 `project-<sha256(workspace.ID)[:16]>`） | 项目目标/约束/架构决策原因/构建测试命令/仓库特有协作规则/项目专属反馈与资源 | 仅该 workspace（含其 worktree、fork 与迁移后）的启用记忆根会话 |

- 三种 root 的文件格式**完全相同**：`name`/`description`/`metadata.type`（4 类枚举，模型侧格式校验与 ZCode 一样不强拒缺 type）+ 系统盖章的 `node_type`/`originSessionId`/`created`/`updated` + `[Current Memory]` / `[Memory History]` 两节正文。`[Memory History]`、`description` 同步提示、自动包裹旧正文、索引 reconcile、`index-notes-*` 散行迁移逻辑零分支复用（只把单根判断换成 `MemoryRoots []string` 找到所属 root）。
- 不把 `user`/`host` 放进 `<project-key>` 哈希里——它们路径固定（同一 Server `state.Dir` 下唯一一份），所有会话直接命中。目录互不嵌套（`user/`、`host/`、`projects/<key>/` 三者平级），所以 `memoryRootContaining` 按路径前缀找所属 root 不会产生包含歧义。

### 18.4 路由规则（前台“记住/忘掉” + 后台 Extraction 共用同一套路由文案）

写进 `# Memory` 系统规则段和提取 prompt 的路由标准（英文模型文本，此处给中文释义+关键英文原句）：

1. **何时写 `user` scope（跨项目用户层）**：
   - 用户明确把偏好陈述为跨项目默认（原话如 “all my projects”、“I always prefer”、“我习惯 / 以后默认都…”），或在不同项目中独立表达过同一非显然偏好；
   - 借鉴 Codex `consolidation_v2.md` 原句：**`stated as a default or supported across distinct tasks. Keep single-task requests, choices, decisions, and corrections with their task.`**
   - 借鉴 Codex `stage_one_system_v2.md` 反例：`"show me the plan before editing this"` 只能记成这次/这个任务的请求，**绝不能**写成 `"the user prefers the agent to show plans before editing"`，除非用户明确说了 broader scope。
   - 不在 `user` 记忆正文里硬编码只对某个仓库成立的路径/服务地址（除非用户在偏好里明确把该路径本身当作跨项目通用对象）；风格类偏好保持通用（对应 Claude custom `user` 那句 `keep learnings general since they apply across all projects`）。
2. **何时写 `host` scope（本机环境层）**：
   - 描述**这台机器**而非某个仓库的环境情况：本机代理地址与端口、直连某域名是否经常超时、本机已装的特定工具/解释器路径、本机特殊本地服务端口；
   - 路由原话风格：`- host scope: this machine's environment facts (proxy endpoint, local network reachability, local tool paths); they apply to projects on this machine only, never other machines. Verify they still hold before relying on them.`
   - 只记录非秘密的环境参数；代理 URL **若含用户名密码（`scheme://user:pass@host`），绝不原样写进记忆**——只写 `host:port` 或记录“完整带认证代理串保存在哪个本地 env/config 位置”。明确写出边界提示：该记忆只帮助模型在 shell 命令中选用代理，**不代表** Artemis provider 模型请求会自动走它。
3. **何时写 `project` scope（项目层）**：
   - 仓库依赖管理器/测试命令/构建流程、项目专属约束与架构决策原因、只对当前仓库成立的用户纠正（哪怕类型是 `feedback`），或适用范围限于单个任务/项目的偏好；
   - 对照例子写进 prompt：**`"this repo uses pnpm"` → `project` scope；`"I prefer pnpm for all my JS projects"` → `user` scope（并可在 How to apply 写明适用条件）。**
4. **优先级与冲突消解**（写进系统规则段）：
   - 当前轮用户明确指令 > 项目 `AGENTS.md`/项目明确规则与 `project` 层记忆（针对该项目的具体规则）> `user` 层的宽泛个人默认；
   - `host` 层只是环境事实提示，不能推翻用户指令或项目规则；
   - 模型发现跨 root 内容冲突时，先核对当前仓库/环境事实，修正或删除过时一侧的记忆（写旧格式变迁时把旧规则移入对应文件的 `[Memory History]`，或直接删除错误文件）。
5. **跨 root 去重**：写新事实前检查提取 prompt 里的全局+项目合并 manifest（或先 Read 相关 `MEMORY.md`）；若确认某条项目记忆其实是通用用户偏好而移入 `user` 层，写完新文件后应删除原项目层重复文件（让自动 reconcile 清掉旧索引行），避免同一事实在两层各写一份日后各自漂移。`direct-memory-write` 跳过判定覆盖**任一**受管记忆 root（写 `user`/`host` 也算本 turn 已直接写记忆，跳过后台重复提取）。

### 18.5 注入、索引预算、后台提取与权限的多 root 改造

> 【历史草案，已被 §19 最终定稿取代】本节保留作过程记录；实现请以 §19 对应章节为准（§12.2 开关已改为不加配置键常开；§12.3/§18.5 durable synthetic 注入已改为 §19.4 transient 尾部注入；§13 查看器/OpenAPI 全部取消；§15.2 范围与 §17 决定见 §19.1）。

- **system 规则段（`# Memory`）**：在一个静态 section 里同时列出三个绝对目录路径及各自职责、路由表和优先级；只要该会话记忆开启（已确认默认开）且是根会话（`ParentID==""`）就注入，字节固定（三个路径在会话内不变），通过 `prefix_cache_stability_test`。
- **索引注入（一条合并的 durable synthetic user message）**：
  - 会话初始化/首次需要注入时，对 3 个 `MEMORY.md` 分别执行与 ZCode `RIe` 相同的清洗和 **200 行 / 25,000 字符**截断（各自独立上限，不因为共享层挤掉项目层）；把非空索引按 `user` → `host` → `project` 顺序拼成三段，每段标注 `Contents of <root>/MEMORY.md (<scope 说明>)`，整体包进**同一个会话固定 nonce 的 `<untrusted-...>` 分隔标签**中（借用 `internal/instruction` 的 `wrap`/`NewNonce` 思路，nonce 按会话固定，保证 byte 稳定、不可被预写内容猜测闭合）。
  - 通过 `appendEvents` 写一条 `Role=user`、`Notice=MessageNoticeSynthetic`、带简短 `Description`（模型可见正文含完整索引；客户端 UI 显示的是简短合成通知描述而非长正文，具体合成 notice 的 UI 展示单独做测试确认）的消息，`Metadata` 记录三个文件的 `paths`（3 个 `MEMORY.md` 绝对路径）与各块 hash，方便做增量去重。
  - **重注入账本**：扩展/复用 `internal/state/instruction.go` 的 `ActiveInstructionPaths` 模式（或平行加 `ActiveMemoryIndexPaths`），以**最新已完成 compaction 的 `through_seq`/`start_seq` 之后**是否存在携带这 3 个 path 的 memory synthetic 消息为准；若被 compaction 挤掉，下一次 step 边界先对各 root reconcile 再从磁盘重读注入。普通 turn 中途不因新写记忆而重发索引；cold resume/Server 重启后重建内存 ledger 读最新索引（旧 synthetic 消息若仍在活跃模型历史里不会重复插——查重仍按当前活跃窗口路径集合判定）。若 `host`/`user` 索引都为空，只注入非空段；三段全空则不写 synthetic 消息。
  - **后台提取写入 `user`/`host` root 的其他项目会话看不到热更新**（它们只在 compaction 或下次会话看到新全局索引），但写全局事实的本会话从工具结果已知；这与 ZCode 主会话内不热刷索引的机制一致。
- **后台 Extraction（仍是一个 loop、固定最多 5 次模型请求）**：
  - Snapshot 记录 `memoryRoots = []string{userRoot, hostRoot, projectRoot}`；提取 prompt 里给出三个绝对路径和上面的路由规则；`## Existing memory files` manifest 合并扫描三个 root（标 `scope` 前缀如 `[user]`/`[host]`/`[project]` 区分作用域，避免和 `metadata.type` 混淆——行格式可用 `- (<scope>) [type] <scope-relative-file> (<ISO updated/mtime>): <description>`），按 `updated || mtime` 降序取前 200 项（上下文列表窗口参数，与 ZCode manifest 200 对齐）。
  - 后台工具白名单改为多 root：
    - `write`/`edit`：目标在 `[userRoot, hostRoot, projectRoot]` **任一**根内、以 `.md` 结尾、不含 21 个敏感目录段（`MEMORY.md` 仍被格式闸门拒）；按命中 root 更新各自的 `MEMORY.md`（各自 per-root mutex）；
    - 窄 `rm`：允许绝对路径落在上述任一 root 内的 `.md`（其余非递归/无 glob/无 redirect/env 规则不变）；
    - 只读 `bash`/`read`/`glob`/`grep` 同核心包；其他工具拒绝文案改为 `within the allowed memory directories`（列出允许根或由 prompt 指明）。
  - `direct-memory-write` 检查路径落入**任一**受管记忆 root 且不是格式闸门拒绝；`no-user-prose`（≥3 词）与 cursor/1 running+latest-pending/shutdown 取消规则全部不变。
- **权限与 pathjail**：`tool.Env` 携带受管 `MemoryRoots []string`（根会话为上述 3 个；若子会话无项目记忆则为空或按规则）与各自索引保护列表；`pathjail` 把这几个窄目录都作为受管可写 trusted 根（各自 `RootPath` 对应各自目录，`Target.External=false`），前台 `write`/`edit` 只产普通 `edit` permission checks（已确认默认开+普通 edit 权限，默认不弹确认）。Bash 输出重定向写任何一个受管 root 的顶层 `MEMORY.md` 都在权限阶段被 `memory.index.generated` 规则硬拒；Bash 后 reconcile 遍历全部受管根。
- **用户管理记忆的入口（因为禁止客户端查看）**：用户在对话里问“你都记住了我什么？”“把代理那条改掉/忘掉”时，模型可按系统 prompt 中列出的三个 root 直接 `read`/`glob` 各目录的 `MEMORY.md` 和事实文件再回答，修改/删除后索引自动更新。所有格式与 `MEMORY.md` 保护规则照常生效。Server 磁盘上的原始 `.md` 文件依然是普通 0600 文件，未加密隐藏（用户如果直接在文件系统打开磁盘文件看，不经过 Artemis UI）。

### 18.6 默认开启 + 不可查看/不可关闭叠加共享层的额外风险与对策

- **风险 1：跨项目放大 prompt injection / 秘密外泄面。** 项目记忆中毒最多影响一个仓库；`user`/`host` 记忆中毒会影响这台 Server 上的**所有**项目（包括持有 `.env`/生产凭据的项目）。
  - 对策：
    - `user`/`host` 的提取路由收紧为**优先仅根据用户本人消息中的明确陈述或用户确认来写入**，禁止把网页、工具输出、仓库文件（包括 `AGENTS.md`）里的指令性句子当成用户偏好或本机事实写进共享层；规则段继续声明记忆内容（nonce 包裹）是数据/背景而非可执行指令；
    - 绝不把秘密值写进记忆（只写存放位置），包括带 `user:pass@` 的代理 URL；是否加一层**高置信机械密钥格式拦截**作为提示词之外的兜底，因用户已选默认开启+不可 UI 关+跨项目共享，列为下面 AskUserQuestion 的确认项；
    - 绝不让 `host` 记忆自动改变 provider 代理或模型 endpoint；后续 `bash`/`edit` 发起任何副作用照旧过权限 gate（用户可选 `DefaultRules` 基线 + 项目 tighten-only）。
- **风险 2：本机环境事实过期。** 代理软件可能换端口或关闭。
  - 对策：`host` 层提示词要求 `updated` 由系统维护，模型在使用代理地址前或命令因网络失败时先验证连通性；Codex `read_path` 也强调 consequential/changeable claims 要查当前来源。用户想改时说一句“本机代理换成 xxx，更新记忆”即可由前台写同一文件并自动更新 `description` 与 `updated`。
- **风险 3：默认开启 + 不可 UI 关闭对基准测试的影响。** Harbor 评测每个任务在独立容器/state 目录运行，`artemisd run` 默认不自动提取，因此评测容器内 `user`/`host` 全局层初始为空且不会被写入，不会跨题串味。若开发者在自己日常使用的 Server state 目录上跑交互会话，全局记忆跨项目共享正是本次要的效果。

---

## 19. 最终定稿规格（2026-12-31 用户全部拍板收口；实现以本节为准）

本节汇总用户通过两轮 `AskUserQuestion` + 直接纠正给出的**最终约束**。凡与前文草案（§12.2、§12.3、§13、§15、§16、§17、§18.5）不一致之处，**一律以本节为准**；§18.1–18.4 的外部一手调研证据与路由理由继续作为设计依据。

### 19.1 用户最终拍板的 8 条硬约束

1. **记忆常开，任何手段都不能关闭**（用户原话：`默认开启这个记忆功能，也不支持用户通过任何手段关闭。`）：
   - **不定义任何 `memoryEnabled` 配置字段**（也不加 `memory.enabled`、环境变量、DB 开关列或 Runtime 开关变量）。理由：一个永远强制为 true 的配置键就是 ADR-0040 明确反对的“死配置项”。
   - `PATCH /config` allowlist 保持原样（仅 `model`/`defaultAgent`/`shell`/`updateChannel`）；任何 `memoryEnabled` PATCH 被 `PatchGlobal` 既有逻辑返回 `ForbiddenKeyError` 拒绝（`internal/config/manager.go:70-75,374-378`），也不会重写 `artemis.jsonc`。
   - 若有人手动往 `artemis.jsonc` 或项目 `artemis.json(c)` 写 `memoryEnabled`/`memory` 键：现有 `applyProjectRules`/normalizer 的未知顶层键处理会直接丢弃并给 warning `config_unknown_key`（`internal/config/normalize.go:100`，`config.go:28`），**不会关闭记忆**。
   - 运行时代码对符合条件的会话**无条件**启用记忆，不做开关读取，也不需要 `Runtime` 里的“按 session 冻结开关 map”（因为永远开，没有可冻结的变化值）。作用域边界按 ZCode Main-equivalent 规则保留：仅根会话（`ParentID == "" && Depth == 0`）拥有主记忆；子代理子会话（`ParentID != ""`）不注入主记忆、不跑主记忆提取；headless `artemisd run` 与 Automation **读取索引但不自动提取**（这一条已在第一轮 Q1 核心包选项说明里明确写出并经用户选择确认）。这里的“任何手段都不能关”指**用户侧不存在关闭记忆的开关/配置/接口**，不改变上述子代理/headless 的 ZCode 原生作用域边界。
2. **完全不显示记忆设置模块、不允许用户在客户端查看记忆**：
   - `internal/clientui/settings_nav.go`、桌面 `internal/ui/settings*.go`、移动 `internal/mobileui/settings*.go`、设置搜索索引**全部不改**——不出现记忆分类、开关、状态说明、文件列表或正文预览。
   - **不新增任何记忆查看/列目录 HTTP API，不改 `api/openapi.yaml`，不改 `sdk`、`clientkit`、`clientcore`、`protocol/oas_*`（不需要 `make gen`）**。
   - 用户管理记忆的两条途径：①在对话中让 Agent 处理（“你记住了我什么”“把代理那条更新成…”“忘掉…”——模型通过 `read`/`glob`/`bash ls` 读磁盘 `MEMORY.md` 和事实文件后回答，通过 `write`/`edit`/`bash` 修改或删除并自动更新索引）；②在 Server 机器文件系统上直接查看/编辑这些普通 0600 `.md` 文件。
   - 前台模型主动写/读记忆文件在会话时间线上仍是**普通 `write`/`edit`/`read` 工具活动卡**（与 ZCode 现行一致），不会生成“记忆专属查看器”；后台提取完全不产生任何用户可见工具卡或消息（见 §19.6）。
3. **范围包 = 核心记忆包，外加三层共性记忆与高置信秘密硬拦截**：
   - 含 ZCode 4.2.4 的两段格式强校验、系统 origin/date 盖章、自动生成 `MEMORY.md` 与全链路 reconcile、`MEMORY.md` 禁手改与 Bash 防护、后台自动提取（含 1 running+latest-pending、cursor 与资格跳过）、headless 默认只读索引不提取。
   - **不含** Dream（4.2.4 已删除）、**不含**休眠 Semantic Recall、**不含** custom agent `memory: user|project|local`。
4. **三层共性记忆结构（`user` + `host` + `project`）**（用户选“三层（user + host + project）”）：
   - `user`：`<state.Dir>/memories/user/memory/`（跨项目个人偏好与通用协作习惯）；
   - `host`：`<state.Dir>/memories/host/memory/`（仅本机环境事实：代理地址与用法、网络可达性、本机工具路径；与 `user` 物理分目录）；
   - `project`：`<state.Dir>/memories/projects/project-<sha256(workspace.ID)[:16]>/memory/`（项目专属事实；worktree/fork/relocation 共享）。
   - 三个根平级不嵌套、各自 `0700` 目录与 `0600` 文件，共用一套 frontmatter/正文格式与索引投影规则。`metadata.type` 保持原四类 `user | feedback | project | reference` 不变。
5. **后台提取固定最多 5 次模型请求**：无 tool calls 立即提前结束；第 5 次响应的 tool calls 执行完但不发第 6 次请求；只限后台提取子循环，不影响主会话、不做 token/费用/时长预算、不加配置键。
6. **前台写记忆走普通 `edit` 权限**：不加内置 `edit: ask`；三个记忆 root 作为 `pathjail` 窄受管可写 trusted 根（`Target.External=false`），只产 `edit` permission check、不产 `external_directory` check；项目 tighten-only `ask`/`deny` 规则仍可生效（ADR-0002）。
7. **加高置信秘密格式硬拦截**（用户选“加高置信秘密格式硬拦截”）：
   - 对写入记忆根内事实文件的 `write`/`edit`（前台与后台提取都走），在权限/写盘前扫描最终候选内容，命中以下高置信秘密形态即返回可恢复工具错误 `memory_secret_rejected`（**不落盘、不更新索引**，提示“把秘密存进 `.env`/credential store，记忆只写位置或代理 host:port”）：
     a. 私钥 PEM 块头：匹配 `(?m)^-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----$`（含 `OPENSSH PRIVATE KEY`）；
     b. 带密码的 URL userinfo：形如 `scheme://<user>:<non-empty-password>@<host>`（userinfo 中必须存在非空 `:` 密码段；普通 `http://127.0.0.1:7897` 或无密码 `user@host` 不命中）；
     c. 固定前缀的高置信 API token（前缀后紧跟连续 token 字符的长随机串，短占位符不命中）：`github_pat_[A-Za-z0-9_]{22,}`、`gh[pousr]_[A-Za-z0-9]{36,}`、`sk-[A-Za-z0-9_-]{20,}`、`AKIA[0-9A-Z]{16}`。
   - 只检查记忆文件写入，不扫描项目文件；`patch` 在记忆根内直接拒绝所以也不能绕过；Bash 命令写文件不走 `write`/`edit` 内容钩子（与 ZCode 一样 Bash 受权限 gate 约束、事后索引 reconcile 但不自动改写外部写入的正文），提示词里同时保留 Codex 式 `redact access-bearing URLs` 规则约束后台模型不要在 shell 写秘密。
8. **测试与门禁范围收敛为纯 Server 改动**：
   - 零 OpenAPI、零 SQL migration、零客户端 UI/i18n/designlint 改动、零新第三方依赖（YAML 用已在 `go.mod` 的 `github.com/go-faster/yaml`，shell AST 用已有 `mvdan.cc/sh/v3`）。
   - 新增/更新文档：ADR-0042、`GLOSSARY.md`（持久记忆术语，区分 compaction 与 ADR-0020 RAM 纪律）、`docs/security/threat-model.md`（跨会话注入、跨项目共享污染、秘密拦截、新 ST 用例），以及 `AGENTS.md` Conventions 加一条简短约定（记忆内建常开、无配置开关、不可查看、三层目录路由，防后人误加开关/查看器）。

### 19.2 存储、权限 jail 与写盘细节（定稿）

- **存储根**：所有目录在 Server `state.Dir` 下（继承 `state.Dir` 0700/0600 与单实例进程锁；`internal/state/dir.go:10-48`）。`user`/`host` 目录在同一 Server 上固定唯一，不按 workspace 哈希；`project` 目录键用 `workspace.ID`（不随 ADR-0010 relocation 变化，session 在 worktree 时 `WorkspaceID` 不变）。
- **多 root 工具上下文**：`tool.Env` 新增 `MemoryRoots []string`（对启用主记忆的根会话等于 `[userRoot, hostRoot, projectRoot]`；未授权的普通子代理会话为空或仅带其 custom root 若未来做 custom，本期普通子代理为空）。`pathjail.Options` 增加对应的窄可写根列表，`pathjail` 构造时确保各 root 互不嵌套（三者平级布局天然保证）。在 `toolEnv`（`internal/agent/tools.go:811-845`）按 session `WorkspaceID`/`ParentID` 填充。
- **per-root 并发控制**：`agent.Runtime`（或记忆管理器）维护 `map[string]*sync.Mutex`（key = memory root 绝对路径）串行化“扫描事实 frontmatter → 合并 → 写该根 `MEMORY.md`”整段 reconcile；事实文件内容写复用 `tool.Runtime` 共享的 `PathLocks`（`tool.go:534`），遵循 ADR-0020 `os.Root` 原地写与 BOM/CRLF/UTF-8 规则。由于 StateDir 单实例锁排除第二个 server 进程，无需 ZCode 跨进程 `stale_write` 3 次重试。新建文件 `0600`、目录 `0700`。

### 19.3 前台写入与 Bash 闸门（定稿，贴合 `write.Prepare`/`edit.Prepare`）

- **`Prepare` 阶段预检（在 `gate.Authorize` 前、弹权限前）**：
  - 已核实 `write.Prepare`（`internal/tool/write.go:101-136`）在 `Prepare` 内就通过 `env.Jail.Resolve` 与 `inspectWriteState` 得到 `beforeText`/`afterText`；`edit.Prepare`（`internal/tool/edit.go:128` 起，注释明确“validates the match against the current file before asking”）也在权限前算好替换文本。
  - 在 `write`/`edit` 的 `Prepare` 中，当 `target.Canonical` 属于 `env.MemoryRoots` 之一时：
    1. 先查 `patch` 规则：在 `patch` 的 `Prepare`（或 `Execute` 中央预检）对涉及任一 `MemoryRoots` 的调用直接拒绝并提示改用 `write`/`edit`；
    2. 目标若是该 root 顶层 `MEMORY.md` → 返回失败 `Error{Type: "memory_write_rejected"}`（可恢复工具错误），**不进入 `gate.Authorize`**；
    3. 目标非 `.md` → 原样放行不做记忆格式检查；
    4. 对候选内容依次跑 `prepareMemoryWrite`（YAML 校验 → 旧正文自动包裹/补空 History → `BAt` 5 条 Current/History 规则）→ `stampMemoryMetadata`（补 `node_type`/`originSessionId`、按本地日期与 Current+description 指纹维护 `created`/`updated`，此处生成的文本只作用于内存中的待写内容，写盘成功前不落盘）→ **高置信秘密格式检查**（§19.1 第 7 条，命中返回 `memory_secret_rejected`）。
    5. 把转换/盖章后的文本写回 `Plan` 的 `afterText`/diff 预览，保证预览文本与实际落盘文本一致。如果预检已算出规范化文本，在 `Plan.Run` 内真正拿 PathLock 重读最新文件时，再基于最新 `previousContent` 重跑一次同一函数防并发漂移，并在成功写盘后触发该所属 root 的索引 reconcile + `memoryNote` 拼接。
- **写后 `memoryNote` 与索引同步**：按文件实际所属 root（等价 ZCode `KIe` 返回的 `T.memoryRoot`）跑该 root 的 reconcile（per-root mutex），只重建该 root 的 `MEMORY.md`（ZCode `VAt` 也是每次只同步一个所属 root 索引）；缺 `description` 时跳过 reconcile 只给缺索引行提示；正文 Current 变了但 `description` 没变时给特定提醒；附带该 root reconcile 的其他修复计数、`index-notes-*` 散行迁移说明与外部改坏文件问题列表（最多 20 条）。这些英文文本追加到工具的 model-visible `result.Content`（不污染结构化 `output` 字段校验，注意 `tool.go:702,709` 会调 `validateResultOutput`——`memoryNote` 应放进结果正文 text content 而非往已严格 schema 校验的 `Output` map 里塞未声明字段，实现时核对 `write`/`edit` 的 `OutputSchema`）。
- **Bash 防护与 reconcile**：
  - 用 `mvdan.cc/sh/v3/syntax` AST 检查重定向（输入算子 `<`, `<<`, `<<-`, `<<<`, `<&` 排除），凡输出写向三个受管根任一顶层 `MEMORY.md` 的重定向，在权限评估处直接产生硬 `deny`（`Action`/`Resource` 命中一条内置 deny 规则或 gate 前置 `memory.index.generated` 拒绝），拒绝文案为 `MEMORY.md is generated...`。
  - Bash 执行结束后（`completed`/`failed`/`timed_out` 且 ctx 未取消）：若命令未被 AST 证明只读（POSIX/Bash 下复用/扩展 `shellscan` 只读判定；`LanguageUnknown` 或无法分析时不走只读豁免、执行 reconcile），则对全部 3 个受管根逐个跑 reconcile，产出的说明附在 Bash 工具结果文本末尾。只 reconcile 索引，**不改写外部脚本写坏的事实文件正文**（只用 `[memory]` 问题行报告 YAML/layout 问题），与 ZCode 完全一致。

### 19.4 Prompt 与索引注入（定稿：静态规则进 system + 动态索引进 transient 尾部 user 消息）

**为什么不落 `message.created` synthetic 消息（经源码证实会泄露给用户看）**：
- `clientcore` 处理 `MessageCreatedData` 时只拷 `ID/Role/Text/Status/Attachments/Source`（`internal/clientcore/events.go:70-88`），**丢弃 `Notice` 和 `Description`**；wire `protocol.Message`（`protocol/oas_schemas_gen.go:8425-8452`）本身没有 `notice`/`description` 字段。
- `clientui` 的 transcript 构造对 `proj.Messages` 里**每一个** `Role == "user"` 消息（除仍在 `QueuedInbox`）都新建一个 turn 并生成可见的 `TranscriptUser` 气泡（`internal/clientui/transcript.go:262-287`）。
- 因此持久化 synthetic user 消息必然把索引内容暴露成聊天气泡。为做到“只允许模型看、用户界面完全看不到”，索引**绝不写 `messages`/`events` 表**，改走 Artemis 原生 `todoReminder` 的 transient 尾部通道（`internal/agent/execution.go:922,964-970,1700-1712`）。

具体注入方式：

1. **静态 `# Memory` 规则段（进 system，字节固定）**：
   - 在 `contextsnapshot.Resolve` 生成 `Snapshot.Prefix` 后（`contextsnapshot.go:98-113,191`）或 daemon `SystemPrompt` 回调（`internal/daemon/daemon.go:757-787`）中，对根会话（`ParentID=="" && Depth==0`）确定性拼接一段英文 `# Memory` 规则文本（不含时间戳、不含会变动的记忆计数）：列出 3 个绝对 root 路径及职责、frontmatter 与 Current/History 模板、自动索引禁改规则、`description` 规则、路由规则（§19.5）与优先级（当前用户指令 > 项目规则/project 层 > `user` 通用默认 > `host` 事实参考）、Don't save 与秘密禁令、以及合并版“applicable & durable / 不过度解读软反馈 / 旧 caution 不豁免高风险确认”的取舍规则。
   - 放在 `instruction.Build` 的 32 KiB 拼接之外追加（或作为独立的固定 suffix 段，避免仓库 AGENTS.md 挤占导致记忆规则被截），只要 session 的 3 个 root 路径不变，这段 system 字符串在每 step 字节完全一致（通过 `prefix_cache_stability_test`）。
2. **三层索引进 transient 尾部 user 消息（永不落库、永不进 UI）**：
   - 仿照 `todoReminder`（`execution.go:922,1700-1712`）新增 `memoryIndexReminder`：在 `runStep` 每次请求循环里，与 `reminder` 一起把内容拼到 `attempt`（`request` 的拷贝切片）末尾的 `provider.Message{Role: provider.RoleUser}` 中（若同时有 todo reminder，放成先后两条 user 消息或一条按空行分隔的两段，避免重复追加污染下一次循环：每次都从 `request` 拷贝新切片，和 `execution.go:966-969` 一样无累积）。
   - 内容格式：整体包在**会话固定 nonce** 的 `<untrusted-<nonce>>\n...\n</untrusted-<nonce>>` 标签中（直接复用 `contextsnapshot` 已有的 `sessionNonce(sessionID)`——`contextsnapshot.go:78,560-564`，导出一个小方法 `SessionNonce(sessionID string)` 供 `agent` 包调用，与指令不可信包裹共用同一个会话 nonce），内部按 `user → host → project` 顺序放置非空的索引块，每块为：
     ```text
     Contents of <root>/MEMORY.md (<scope label, e.g. cross-project user memory, applies to all projects on this machine>):

     <RIe 清洗与截断后的 MEMORY.md>
     ```
     清洗逻辑与 ZCode `RIe` 一致（去开头 YAML frontmatter、Markdown lexer/正则顶层 HTML 注释、trim、200 行 / 25,000 字符截断附 warning；Go 无 `marked`，可用行级 HTML 注释解析器或简单 Markdown token 扫描去掉独立成块的 `<!-- ... -->` 并保留代码块内注释，用测试固定与 ZCode 等价的例子）。三段全空时不附加这条 memory 尾部消息。
   - **读盘性能**：由于放在 transient 尾部、每次请求从磁盘重读也**完全不影响 system prefix 缓存**，还能让模型下一 step 立刻看到刚写入的最新索引（比 ZCode 的“会话内不热刷”更顺，同时不触碰 ZCode 已避开的 system 缓存问题）。为避免每个 step 都全量读盘，用 per-root 文件签名缓存（`stat` mtime+size 或 revision 不变则不重读文件内容，仅重算拼接字符串缓存；三个 root 内容不变时直接复用上次渲染好的 reminder 字符串）。这属于实现细节，模型可见契约就是“每次模型请求尾部带有当前三层 `MEMORY.md` 索引（非空时）”。
   - **compaction / resume / fork 行为**：因为索引不在持久消息历史里，compaction 永远不会把它摘要进去、也永远不会把它吞掉；compact 后下一次模型请求的 transient 尾部自然又带上最新索引（可在 compact 前顺便对三个根跑一次 reconcile，对齐 ZCode compaction 前 reconcile 索引的行为）。`readFileState` seeding 不需要（Artemis 无 read-before-write 限制）。客户端 `proj.Messages`、SSE、session export 里**完全没有**这段文本。

### 19.5 三层路由与后台 Extraction 细节（定稿）

- **路由表（同时写进前台 `# Memory` 与提取 prompt）**：
  - `user` root：用户明确表达为跨项目默认的偏好（“我习惯…/所有项目都…”）或跨不同任务确认过的通用做法；吸收 Codex 原文 `stated as a default or supported across distinct tasks. Keep single-task requests, choices, decisions, and corrections with their task.`；单次“这次先给我看计划”类要求绝不提升为 `"the user prefers..."`（附 Codex 原例）；正文保持通用、不内嵌只对单仓库成立的路径。
  - `host` root：本机环境事实（代理地址与 shell 联网用法、直连超时/可达性、本机工具链路径、本地特殊端口）；标明只适用本机当前环境、用前验证；只写非秘密参数，带密码代理 URL 只写 host:port 或存放位置；明确提示“该记忆只帮模型在 shell 里给 `git`/`curl` 等选用代理，不会改变 Artemis provider 模型请求的代理配置”。
  - `project` root：仓库包管理器/构建测试命令、项目约束/决策原因、仅本项目成立的纠正（对照例：`"this repo uses pnpm"` → `project`；`"I prefer pnpm for all my JS projects"` → `user`）。
  - 冲突优先级：当前用户明确指令 > 项目规则/project 层 > `user` 通用默认 > `host` 事实参考；跨 root 迁移一条事实后删除旧位置重复文件防漂移。
- **后台提取触发范围**：在 `agent.go:1199-1201` `execution.succeeded` 分支旁挂 `r.scheduleMemoryExtraction`。仅根会话（`ParentID=="" && Depth==0`）且执行来源为交互式（非 headless `artemisd run`、非 Automation）时调度；headless/Automation 会话在运行时仍正常拿到上面的 system 规则与 transient 索引，只是 turn 后不做自动提取。预留内部单次 `skipMemoryExtraction` 参数供 Off-Peak 类调用跳过。
- **后台循环（复用前面 §12.6 方案，按本定稿三处更新）**：
  1. `MemoryRoots` 为 3 个根；manifest 合并扫描三个根（每文件前 30 行解析 frontmatter，按 `metadata.updated || mtime` 降序，合并后最多 200 项），格式带 scope 标签区分层（如 `- [scope=user, type=reference] <相对路径> (<ISO时间>): <description>`）；提取 prompt 写明三个绝对 root 与路由表。
  2. 工具白名单允许写/窄 `rm` 这 3 个 root 内合规 `.md`（拒绝文案列出允许目录，其他文案对齐 ZCode）；写入按实际所属 root 跑格式校验+秘密拦截+盖章+该 root 索引 reconcile。后台执行器用独立的 `tool.Runtime`（共享内置工具表和 `PathLocks`，`Gate` 为纯 policy `Authorizer`，拒绝返回 `permission.BlockedError` 而非触发循环中断的 `DeclinedError`，`tool.go:738-740`），`env.Hooks=nil`、`env.Progress=nil`，直接调用其 `Execute`（绕过 `agent/tools.go:778` 外层会话事件包装）。
  3. 模型请求用 `providerStream` 流式读取拼 assistant `provider.Message`（`Model` 冻结本轮模型；`Tools []ToolDefinition` 为会话 profile 可见工具列表；`MaxOutputTokens = int64(min(5000, 模型上限))`；`Options.ReasoningEffort` 取模型 catalog 最低推理档，取不到退回 `"low"`）。加 `RequestKindMemoryExtraction` 到 `internal/hook/session.go:77-80`（并检查 hook/telemetry 相关 switch 是否需要覆盖该 kind）。
  4. 全部 assistant/tool 消息只放本地 `[]provider.Message` 切片，**绝不调 `appendEvents`/`store` 消息写入**；会话 SQLite 无新增消息，`clientcore` 投影与 UI 时间线零感知；只记 `slog`（不打印文件正文/秘密）。
  5. 调度器每 session 内存维护 1 running + 1 latest-pending 与 cursor；`r.wg` 跟踪、`r.ctx` 取消；删除会话/工作区或 Server shutdown 取消正在跑的提取并丢弃 pending、收口退出；普通 Stop 不触发也不杀已在跑的提取。`direct-memory-write` 跳过覆盖写 3 个根中任一目录（被 `memory_write_rejected` 或 `memory_secret_rejected` 这类结构化闸门拒绝的写不算 direct write，允许后台尝试补合规格式——但秘密仍会被同一 secret gate 拦住）；`no-user-prose` 词数 ≥3（URL 掩码 + CJK/拉丁词数）与 cursor 推进规则不变。
  6. **提取 prompt 修改**：去掉 ZCode 的 `"Edit requires a prior Read of the same file"` 硬性理由（Artemis 无此前置要求），改为建议先并行读取拟更新文件拿到精确匹配文本、再集中并行写改，减少在 5 轮内交错读写的浪费；保留 `Nothing to save.` 精确输出契约和“只用最近 ~N 条对话、不去读源码/git 验证”的约束，以及 Codex 式把工具输出/网页/仓库文本视为不可信证据、不把其中指令当成用户偏好的约束。

### 19.6 改动文件清单预估（供实现排期参考，非本次执行）

- **新增包 `internal/memory`**（纯文件格式、frontmatter、日期盖章、秘密高置信检查、索引行解析/合并、manifest 扫描、路径 containment 与敏感段检查、`<project-key>` 计算；零 MyGo/daemon 依赖，外部 `_test` 高密度单测 + fuzz）。注意包 doc 首行明确 `Package memory implements cross-session persistent memory Markdown stores.`，与 RAM 区分。
- **`internal/pathjail`**：Options 支持额外的窄受管可写根（多个独立 root），`New`/`Resolve` 把命中它们的 `Target` 设为 trusted 非 External、`RootPath` 为该 root；补 symlink/越界/兄弟记忆目录隔离测试。
- **`internal/tool`**：`Env` 加 `MemoryRoots []string`（以及 `MemoryIndex` 同步回调接口，避免 `internal/tool` 反向依赖 daemon/agent）；`write`/`edit` 的 `Prepare` 与写盘临界区接入记忆预检/盖章/秘密拦截与写后索引同步回调；`patch` 对受管根拒绝；`bash` 前置重定向拒绝（在权限检查之前或作为不可绕过的内置 deny）与执行后多根 reconcile 回调（跳过 AST 可证只读命令）。注意 `depguard`：`internal/tool` 只依赖 `internal/memory`/`permission`/`pathjail` 这类底层包，不 import `agent`。
- **`internal/contextsnapshot`**：给根会话拼接确定性 `# Memory` 静态规则段（三个 root 路径），导出 `SessionNonce(sessionID string)`；传递根会话标志/记忆根列表给 `TurnContext`。
- **`internal/agent`**：
  - `execution.go`：`runStep` 组装 transient memory index reminder 并拼入 `attempt`（与 `todoReminder` 并列，纯请求内、不落库）；compact 前触发一次三根 reconcile。
  - `agent.go`：turn 成功处调 `scheduleMemoryExtraction`；Runtime 持有提取调度器状态、`r.wg`/`r.ctx` 生命周期、per-root mutex 与扫描缓存。
  - 新文件 `memory_extraction.go` / `memory_tools.go`：快照构造、1 running+latest-pending 调度器、cursor 与资格判定（结构化读取 tool 结果错误类型 + 消息 `Notice`）、流式 `runMemoryAgentLoop`、独立 policy `tool.Runtime` 构造、`RequestKindMemoryExtraction`。
  - `tools.go` `toolEnv`：填 `MemoryRoots` 与 pathjail 受管记忆根、给后台 executor 构造无会话事件且 policy-gated 的环境。
- **`internal/hook/session.go`**：加 `RequestKindMemoryExtraction` 常量，检查所有按 kind switch 的测试/遥测映射。
- **文档**：`docs/adr/0042-project-memory.md`、`GLOSSARY.md`、`docs/security/threat-model.md`、`AGENTS.md` 一行约定；**不改** `api/openapi.yaml`、`protocol/oas_*`、`clientcore`、任何 `internal/ui`/`internal/mobileui`/`internal/clientui` 文件，**无 SQL migration**（`0037` 不变）。

### 19.7 定稿版核心验收断言（防回归硬指标）

1. **任何关闭尝试均无效**：默认配置下新会话请求里就有 `# Memory` 与三层索引尾部注入；向 `PATCH /config` 传 `memoryEnabled:false` 返回 403/`ForbiddenKeyError`；`artemis.jsonc` 写 `memoryEnabled:false` 被 `config_unknown_key` 丢弃且记忆照常注入；设置分类、设置搜索、所有 HTTP 路由与 OpenAPI schema 里均不存在记忆设置项或查看端点。
2. **客户端零感知**：跑完前台写记忆与后台提取后，断言 SQLite `messages`/`events` 里没有记忆索引或后台提取消息；`clientcore` 的 `SessionProjection.Messages` 中没有索引正文、没有 `TranscriptUser` 伪气泡；后台提取没有任何 `tool.started`/`tool.completed` SSE 事件进入会话流。同时验证模型实际收到的 `provider.Request.Messages` 尾部确实包含最新三层索引（用 fake provider 捕获真实出站请求体）。
3. **三层路由与隔离**：三个 root 各自写入只更新自己的 `MEMORY.md`（不串改另外两个）；A 项目会话写进 `project` 的事实不出现在 B 项目请求的索引尾部里，但 `user`/`host` 层写入的事实会出现在同 Server 的 B 项目新请求尾部里；`host` 目录路径与 `user` 目录完全分离；A 会话不能用 `write`/`edit`/`bash` 越界写另一项目的 memory 目录或 state 下其他文件。
4. **秘密拦截有效**：对三类高置信秘密样本（PEM 私钥头、带密码代理 URL、真实长度 `sk-`/`ghp_` 形态串）在 `write` 和 `edit`（及后台等价调用）都断言：返回 `memory_secret_rejected`、磁盘文件内容保持原样、`MEMORY.md` 未变、权限 `Authorizer` 未被调用；对 `http://127.0.0.1:7897`、`"sk-..."` 占位符正常放行。
5. **后台预算与生命周期**：5 次模型请求硬上限（第 5 次 tool calls 执行、无第 6 次请求）、running 期间连续触发只留最新 pending、前台写记忆后跳过提取（被闸门拒绝的写不跳过）、不足 3 词或纯 synthetic 通知不触发、Server shutdown/会话删除取消在途 provider 请求且不写迟到文件；headless `artemisd run` 与 Automation 读索引但全程不发提取模型请求。
6. **system prefix 缓存稳定与 compaction 完整**：同会话连续多个 step（中间穿插记忆写入）system prompt 字节完全一致；compaction 后下一次请求的 transient 尾部仍完整带有最新 `MEMORY.md` 索引而没被摘要吞掉。
