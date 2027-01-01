# ZCode 多目录项目（Virtual Project）调研与 Artemis 落地记录

日期：2027-01-01。性质：一手设计文档 + 后续裁决覆盖 + 源码实测 + 本机安装版 4.2.4 `zcode.cjs` 交叉核对 + 用户拍板边界。

路径约定：
- `$ZC` = `/Users/ijkzen/Projects/FRONT-Project/ZCode`（v4.2.0 checkout，`package.json` 版本 4.2.0）。
- `$LIVE` = `/Applications/ZCode.app/Contents/Resources`（安装版 4.2.4，`glm/zcode.cjs`）。

## 1. 参考结论与一手出处

ZCode 的多目录能力不叫 multi-root workspace，而是 **Virtual Project（虚拟项目）**：
- **概念模型**（`$ZC/docs/superpowers/specs/2026-09-09-virtual-project-design.md` §4.1 概念模型，及 `repository-contract.ts:1-23`）：项目是有稳定 `projectId` 的组织容器，`roots: ProjectRoot[]`（`rootPath`, `position`, `isPrimary`），字段还有 `name`/`nameOverridden`/`position`/`pinned`/`deleted` 与只读派生 `primaryRootStatus`。存储表 `project_roots` 主键 `(project_id, root_path)`（`schema.baseline.sql:92-102`），root 无独立 ID。
- **会话与目录解耦**（设计 spec A5/A8/A9/B1、裁决表 §3.1–3.2；源码 `project-repository.ts:116-164, 288-371, 493-523`）：
  - 每个会话只有一个固定 cwd（`root_path`）；项目内新建会话 cwd 固定为主要目录（`prepareSession` 于 `packages/services/src/project/index.ts:275-345` 解析）；编辑 roots 或切换主要目录**不迁移已有会话 cwd**；被移除 root 目录上的已有会话仍留在项目内、保留 cwd（E2/E3）。
  - 会话的 `additionalDirectories` = 项目当前 roots 中排除会话 `cwd` 的项（普通会话 `project?.roots.map(...).filter(path => path !== cwd)`；不是减 `primaryRoot`）。若主要目录从 A 改成 B，cwd 为 A 的历史会话在 B 上获得 A 为附加目录的反向关系（cwd=A 时附加=B）。
  - 0 root 项目在 `prepareSession` 时创建 `<workspaceDirectory>/<projectId>` 并原子设为主目录（`project/index.ts:309-316`，`initializeProjectRoot` 不改名）。普通未归类会话 `additionalDirectories` 为空。定时/闲时/Bot 在创建时固化 `execution_directories`（`D21/D23`）——Artemis 本次不移植该快照列。
- **CLI 不感知项目（B2/B14）**：Host 解析目录列表，CLI 只收 `additionalDirectories`（协议上限 256 项/请求，产品 `saveProject` 无 root 数上限）。CLI 侧旧 `WorkspaceScope{primaryRoot, additionalRoots}`/`--add-dir` 草案已作废。
- **生效时机（B15/B17）**：ZCode 在 runtime 实例初始化时接收 `additionalDirectories`，普通订阅/重连/冷订阅不重刷新已存在实例的目录范围；实例重建（冷恢复）时才按项目当前 roots 重新解析（4.3.1、4.3.2 验收矩阵：主目录 A 改 B 后冷恢复旧 cwd=A 会话仍 cwd=A、附加=B；两个项目共享 cwd=A 但附加 B/C 各自按 `project_id` 解析不串用）。ZCode 冷重建环境公告带增量 `Additional working directories added/removed`（`env-info.ts:131-171`）。
- **各维度是否受附加目录影响**（spec B3–B14 与源码逐行核实）：
  - 受影响：
    - 工具读写范围（B12「全部 roots 可读写」；注意 ZCode `path-policy.ts:36` 实际不做工作区外硬拦截，`additionalDirectories` 不传给权限服务）。路径相对 cwd，越 cwd 的 glob/grep 结果与工具路径显示为绝对路径（`grep.ts:249-255`、`glob.ts:157-163`、`fileDisplay.tsx`）。
    - Skills：附加目录只加**顶层** `<dir>/.zcode/skills` 与 `<dir>/.agents/skills`（不向上走到 git root），带 `namespace: basename(dir)`，产生 `qualifiedName = "<basename>/<skill>"`（`adapters/src/skills/roots.ts:55-66`、`skills/index.ts:226`；名称空间前缀**无条件添加**，不是同名时才加）。
    - Commands：附加目录加 `<dir>/.zcode/commands` 和 `<dir>/.agents/commands`，同样 namespace（`adapters/src/commands/roots.ts:54-63`）。
    - Subagents：附加目录加 `<dir>/.zcode/agents`，profile 名改为 `${namespace}/${name}`（`bootstrap/src/subagents.ts:62-72`、`runtime-subagents/index.ts:20-22`）。桌面 Host subagent 快照漏附加目录是 ZCode 已知未修 issue（`docs/issues/subagent-runtime-config-legacy/01-...md`）。
    - 环境提示：在 `<cwd>` 所在链配置不变的前提下，环境块 repository 行之后列出附加目录，纯路径列表、空列表不输出（`context/sections/env-info.ts`、`meta-user-context.md:372-376`）。普通子代理环境公告不继承该列表（`meta-user-context.md:376`）。
    - Composer `@文件`：`fileMentionProvider.ts:137-172` 搜索 `dedup([workspacePath(cwd), ...additionalDirectories])` 各 root 的 `searchWorkspaceFiles` 结果，按绝对 `path` 去重、上限截断；`mentionPath` 在 cwd root 用 `entry.relativePath`，其他 root 用绝对 `entry.path`；`ContextMentionOptionContent.tsx:29-34` 在文件名右侧渲染 `rootName` 标签；`buildFileMentionMarkdown`（`mentionMarkdown.ts:61-68`）输出 `[label](path)`，非 `./`、`../`、`/` 开头相对路径补 `./` 防 markdown 渲染器把目录名当自定义协议。
  - 不受影响（仍只按会话绑定 cwd 链或所属项目身份）：AGENTS.md（B3）、settings（B7）、项目级 MCP（B6）、hooks（B8）、plugins（B9）、permissions ruleset（B10）、agent 自写 memory（B11，按绑定目录/项目身份）。
- **项目成员与保存校验**（`project/index.ts:198-220` `saveProject`、`project-repository.ts:288-371`）：
  - 绝对路径且 `stat` 为目录，否则拒绝（`project.directory-required`）；`Set` 去重；允许父子嵌套（E5）；同一真实目录可属于多个项目（A6）；不要求 git 仓库。
  - `primary` = `input.primaryRoot`（必须在 roots 中否则 `project.invalid-primary-root`）→ 旧 primary 仍在 → `roots[0]`；`name` 未手改取 `basename(roots[0])`，未手改且 0 root 用 `defaultName`；同 Host 未删项目内重名加 ` (2)`、` (3)` 序号；`nameOverridden` 只在显式传非空 `name` 时置真。
  - 0 root 本地项目合法；远端 Source Host（`ownerHostId != "local"`）强制恰好 1 root 且创建后不可改，远端会话必须先有项目（`remote-policy.ts:5-41`、`2026-10-10-session-manage-upstream-integration.md`）。
- **主目录可用性**（`docs/project-primary-root-availability.md`、`project/index.ts:46-95`）：`primaryRootStatus` 只读实时 `stat` 派生（`ENOENT`/`ENOTDIR`/普通文件 = `missing`，其余错误 = `unavailable`；0 root 项目不标 missing；stat 挂起 30s 按 `unavailable` 且同路径在途复用）。主目录失效：标题弱化但仍可展开看历史、编辑、删除；新建与查看文件禁用并给准确提示；附加目录缺失不禁用项目；新建前 `prepareSession` 复检且不重建旧目录。
- **编辑器与 UI**（`packages/ui/src/project-sidebar/ProjectEditor.tsx:143-160, 207-215, 280-352, 418-705`、`ProjectFolderIcon.tsx`、`ProjectNodeContent.tsx:150-235`、`docs/ui/project-local-directory-picker.md`）：
  - 单一 `ProjectEditor` 承担 Create 和 Edit，弹窗内 `browsing` 布尔切换表单视图与内嵌 `DirectoryBrowser` 子视图（浏览时标题变 `选择文件夹 / Choose folder`）。
  - 表单：名称 label `项目名称` + 输入框（初始 `project?.name ?? ""`，placeholder `新项目`），源文件夹 label `源文件夹`。0 root 为 `min-h-32` 大号虚线块（FolderPlus 圆图标 + `选择文件夹` 主标签 + `browseHint` 小字）；>0 root 为带边框列表（每行 `min-h-12`：Folder 图标 + 末级目录名 title=完整路径 + `主要` 徽章或 `设为主要` 按钮 + `X` 移除按钮），末行 FolderPlus + `添加文件夹`。
  - `addRoots`（207-215 行）：`next = Set([...roots, ...values])`，原 roots 为空才设 `primary = next[0]`，`setBrowsing(false)` 选完即退回表单。移除 root 若为主目录则 `primary = next[0] ?? ""`。`设为主要` 只改草稿。
  - 底部：create 为 `取消` + `创建项目`；edit 左下 destructive `删除项目` + 右下 `取消` + `保存`。`saveProject` 仅在 `nameEdited` 时带 `name: name.trim()`，恒带 `defaultName`、`roots`、非空 `primaryRoot`。
  - 侧栏：真实目录不作为节点（A2）；图标 `rootCount > 1 ? Folders : Folder` 只表达 root 数量；右键 `查看文件 · <完整 rootPath>` 每个 root 一项；项目详情 hover 卡列全部绝对路径；composer 项目选择器与侧栏同源、底部「创建项目」、头部可选「编辑项目」快捷按钮（spec 1049/1068/1167/1171/1173 与 `ProjectNodeContent.tsx`）。
  - 项目内新增任务走 `prepareSession` 复检主目录，失败 toast 保留当前草稿/页面（`isCurrent()` 防迟到错误）。
- **其他相关裁决**：项目软删容器、会话保留（E1/E1a），跨项目 `moveTask` 改 `project_id` 不改 cwd、worktree 任务不可移（`project.worktree-task-immovable`）、目标项目不含会话目录时 `project.root-confirmation-required` 弹确认「添加文件夹」后 `addMissingRoot`（`project-repository.ts:493-523`、`ProjectSidebarNode.tsx:199-218`）；worktree 的附加目录经 `mapProjectRootsIntoWorktree` 映射（`packages/shared/src/managed-worktree/layout.ts:83-92`）且只保留存在目录（`managed-worktree-tasks/service.ts:195-213`）。创建前目录信任确认弹窗见 `docs/specs/project-creation-folder-confirmation.md`（仅创建时、不写永久信任、不碰 Hook trust）。

### 版本核对（v4.2.0 vs v4.2.4）

本机 4.2.4 `glm/zcode.cjs` 含同样的 `Additional working directories` / `added` / `removed` 常量与 `additionalDirectories` 数组 schema（`.max(256)`）、同样的 skill/subagent namespace 规则；bundle 内无 `project_roots`/`is_primary` 表结构（符合 CLI 不感知项目的 B2 架构）。项目容器层模型以 checkout 的 `project-storage`/`project-sidebar` 源码与后续覆盖裁决为准。

## 2. Artemis 落地映射与拍板记录

经 4 题 `AskUserQuestion`（中文、逐项展开捆绑子项）拍板：

1. **成员规则 = 完整 ZCode 本地规则**：允许 0..n roots（0 root 首次准备草稿/建会话时在 `<stateDir>/workspaces/<projectID>` 建目录并写入主目录，0 root 创建时不预建）；允许同一真实目录属于多个项目（去掉 `workspaces.root` 的 `UNIQUE`）；允许父子嵌套、规范路径去重保序、不存在/非目录拒绝；未手改名字取首目录 basename 并做 `(2)` 重名序号；项目级配置（`artemis.json`、权限收紧、MCP、hooks）仍锚定项目主目录。
2. **删除语义 = 保留 Artemis 硬删除**（不采用 ZCode 软删/恢复）：删除项目仍确认后连会话历史一起删除；移除 root 不动绑定该目录的会话（cwd 与归属不变）。
3. **本期不做跨项目归属移动**（不做 `moveTask`/拖拽移动/`addMissingRoot` 确认）；保留改 cwd 的 `session.moved`。
4. **外围只纳入**：设置页定义管理覆盖全部 roots（H2/D52）与完整 `@文件` 跨目录提及（B13）。明确不做：创建前目录信任确认弹窗、项目 `pinned`/项目间手动排序/置顶区。
5. **后续用户补充拍板**：创建与修改工作区目录的交互整体改为 ZCode `ProjectEditor` 模式（表单 ↔ 内嵌服务器目录浏览子视图、源文件夹列表 + 设为主要 + 移除 + 添加文件夹，Save 才落库），替换原侧栏 `+` 裸单目录选择器直接建项目、以及分离的 Rename / Change folder 表单。

Artemis 架构差异的自洽处理（详见 ADR-0043）：
- ZCode 的 `ownerHostId != "local"` 远端单目录限制不套到 `artemisd`：Artemis 所有项目的目录都在所属 `artemisd` 服务器上（ADR-0011），本地或远程配对客户端对等。
- ZCode 的 runtime 重建生效（B15）映射为 Artemis 的 Step 边界 `contextsnapshot`/`toolEnv` 重解析（不移动 cwd、不阻塞运行中会话，下一轮立即收敛），`<env>` 系统前缀按当前附加目录重渲染，不引入 append-only 增量块。
- ZCode「全部 roots 可读写」映射为 Artemis `pathjail.AdditionalRoots` 可信可写根，使文件工具与 bash `workdir`/`cd` 免 `external_directory` 询问；worktree 会话主 checkout 仍为外部目录。附加目录的 `artemis.json`（权限/MCP/hooks）与 `AGENTS.md` 绝不加载，守住 ADR-0002 tighten-only 边界。
- 多根定义复用 Artemis 现有目录布局（`.claude/skills`、`.agents/skills`、`.artemis/{skills,agents,commands}`）并命名空间为清理后的 `<basename>/<id>`，`ScopeProject` 保持 `constrainProjectAgent` 收紧约束；子代理 profile 查找/权限预检/启动与 `task` 工具描述全部贯通同一 `sessionID`。
