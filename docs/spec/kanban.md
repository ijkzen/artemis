# 项目看板（Kanban）规格

**Status:** accepted (2027-01-01) — 用户已评审通过，进入实现。ADR：[ADR-0044](../adr/0044-kanban-boards.md)。wire 契约以 `api/openapi.yaml` 为源（`make gen` 生成 `protocol/oas_*`，不手改生成文件），本文件定义 schema 表达不了的产品、交互、排序、并发与同步语义。实现中按 OpenAPI 现有命名约定对齐了非语义细节（见 §15 末尾“实现对齐说明”）。

规范用词：**必须（MUST）** 表示由测试或静态门禁覆盖的契约，**应（SHOULD）** 表示强默认、偏离需在评审中说明，**可以（MAY）** 表示非契约实现选择。

---

## 1. 用户已拍板的产品决策

| 议题 | 结论 | 来源 |
| --- | --- | --- |
| 「版本」的含义 | 看板只有普通的 **`name`（名称）** 属性，没有 `version` 字段、不显示「版本」属性或版本徽标。用户说的「2026 十二月是一个版本」只是给看板起名的例子。看板可以取任意名称、建任意数量，**名称不做唯一约束**，允许重名；看板身份由稳定 `id` 标识。 | 用户评审前口头纠正（原话：「只是这个看板的名称而已……你应该显示名称，而不是用版本去标记整个看板的属性。它可以有任意名称，也可以建任意看板。」） |
| 三栏与拖拽 | 每个看板固定三栏，状态枚举为 `todo`、`doing`、`done`（顺序固定、不可增删改名栏）。卡片支持手动拖拽换状态与同栏拖拽排序。 | 初始需求 |
| 归档 | 归档以**整个看板**为单位（不是单卡归档）。归档后默认不在看板列表里展示，但可通过过滤显示；归档不等于删除。 | 初始需求 |
| 卡片字段 | 标题 `title`（必填）+ 可选备注 `notes`（多行）；支持新建、编辑、删除、跨栏移动与栏内排序。搜索匹配标题与备注。 | AskUserQuestion 已选 |
| 入口与平台 | 只放在右侧栏 `+` 启动页（`PaneLauncher`）的 Open 工具区，与「文件 / 审查」并列；不加顶栏图标、不加左侧会话侧栏图标、不加项目右键菜单项。桌面、手机面板 sheet、平板右侧栏全部接入。 | AskUserQuestion 已选 |
| 归档过滤与搜索 | 看板列表与卡片搜索**共用同一个 `includeArchived` 过滤状态**（默认 `false`，UI 标签 `Show archived` / `显示已归档`）。点击搜索结果会进入对应看板、高亮目标卡片一段时间再恢复。 | AskUserQuestion 已选 + 初始需求 |

---

## 2. 术语与既有概念的边界

实现时在 `GLOSSARY.md` 增加 `Kanban board`、`Kanban card`、`Kanban archive` 三条，并遵守以下区分：

- **Workspace / Project（项目）**：看板的唯一归属单位是稳定 `WorkspaceID`。项目增删/重排 roots、切换主 root、目录改名、session `directory` 变化、worktree 会话都**不改变看板归属，也不迁移或删除看板**（ADR-0010 / ADR-0043）。
- **Loose task（内置 Tasks 工作区）**：不是用户项目。看板启动页入口对 loose-task workspace **不显示**；服务端拒绝在其下创建看板，返回既有 `409 workspace_managed`（`managedWorkspaceError`）。
- **0-root / 主目录失效项目**：看板只依赖 `WorkspaceID`，不依赖文件目录存在。0 root 项目、`primaryRootStatus` 为 `missing`/`unavailable` 的项目仍可正常打开看板、建看板、拖拽卡片。
- **Todo list（会话待办，`session.todo.updated` / `todo` 工具）**：模型和用户围绕单个会话维护的清单，存在会话事件投影里，与项目看板完全无关。看板**不读取、不写入、不双向同步**会话 Todo list，也不读写会话持久事件日志。
- **ZCode workflow `board` artifact**：ZCode `ArtifactBoard.tsx` 是 workflow journal 的只读投影，作者明确注明「无拖拽」，避免「谁是权威」的问题。Artemis 本功能**只是借用它的视觉比例与图标语言**，不复用 workflow artifact 存储或 journal 数据；本看板的权威来源是 `artemisd` 状态库。
- **Release manifest / 应用版本**：与自动更新、Git tag、`internal/release` 无关；看板 schema、API 和 UI 中均不出现 `version` / `milestone` / `release` 字段。

---

## 3. 范围与非目标

### 3.1 本版交付范围（v1）

1. 桌面与移动右侧栏启动页 `PaneLauncher` 新增「看板」工具项；点击后按现有单例标签机制新建或聚焦一个看板标签。
2. 项目内看板的创建、重命名、归档、取消归档、删除（硬删除，需确认）。
3. 固定三栏 `todo / doing / done`，列头计数与每列 `+` 新建卡片。
4. 卡片的标题+备注创建/编辑/查看（已归档看板只读查看）、删除确认、跨列拖拽改状态、同列拖拽排序、键盘/菜单等价移动与排序。
5. 卡片搜索（当前项目范围，匹配标题与备注，分页），与列表共用 `includeArchived` 过滤；点击结果切换当前看板标签到目标看板、滚动到目标卡片、静态高亮后恢复。
6. 多客户端/多端实时失效同步（瞬态 `kanban.changed` + `clientcore` stamp + `FetchGate` + 断线重连补刷）。
7. `api/openapi.yaml` schema 与端点、`make gen`、`state` SQLite 迁移与 CRUD、`clientkit` 传输封装、`clientcore` 领域封装与 stamp、`sdk` 公开 facade、`internal/clientui` 共享看板组件、两端外壳接线与完整测试。

### 3.2 非目标（本版明确不做）

- 不做自定义列、增删列、改列名、WIP 上限（列容量限制）。
- 不做卡片优先级、彩色标签、负责人、截止日期、附件、卡片内评论、卡片级归档。
- **不新增模型内置工具或 MCP 工具**：Agent 不会因为看板功能获得自动创建/移动/修改卡片的能力，也不会把看板内容注入系统提示词或记忆索引。看板数据只通过已认证客户端 HTTP API / SDK 操作（后续若要开放 Agent 工具另立需求评审）。
- 不把看板存进项目文件夹或 `artemis.json(c)`（避免污染用户 Git 仓库、避免 worktree/多 root 分歧、遵守项目配置 tighten-only 边界）。
- 不做跨项目聚合看板、不做全局 `Cmd/Ctrl+K` 面板混搜卡片（仓库当前也没有通用命令面板；本版搜索入口在搜索对话框/sheet 内，由看板工具栏触发）。
- 不做看板/卡片导入导出、不做回收站（硬删除不可恢复，归档承担「先藏起来」的需求）。

---

## 4. 入口、标签与导航契约

### 4.1 启动页工具项

- 复用 `internal/clientui/sidepane.go` 的 `PaneLauncher` / `PaneTool`，**不改 `PaneLauncher` 自身的 pinned 几何表达式**（`PaneToolIconSize=48`、圆角块、`PaneToolRowInsetY=10`、`PaneToolRowGap=12`、宽 ≥576 两列否则一列均由现有组件决定）。
- 工具项定义：
  - `Key`：`"kanban"`（DOM/元素 key 沿用 `pane-tool-kanban`，两端一致）。
  - `Icon`：新增 Lucide `square-kanban.svg`（Lucide v0.525.0，ISC license header `<!-- @license lucide-static v0.525.0 - ISC -->`），导出 `icons.SquareKanban`。
  - `Label`：en `Kanban` / zh-Hans `看板`。
  - `OnOpen`：桌面 `d.openPaneWith(paneTabKanban)`；移动 `openMobilePanelTab(mobilePanelTabKanban)`。
- 排列顺序：追加在现有工具之后，保持旧入口位置不动 —— 有活动会话时顺序为 **Files、Review、Kanban**；无活动会话（草稿页）时为 **Files、Kanban**。即宽面板两列时第一行 `Files | Review`、第二行左侧 `Kanban`；窄面板单列时依次向下排。
- 显隐条件：当前 `workspace` 存在、非 loose-task workspace、且所连 server 的 `/meta` capabilities 包含 `kanban`（`CapabilityKanban = "kanban"`，见 §9.7）。主目录缺失或 0 root **不影响显隐**；不要求存在活动会话（区别于 Review）。
- 手机端入口在 `MobileSheet` 面板内的 launcher；平板端在持久右侧栏 launcher，二者与现有 Files/Review 完全相同。

### 4.2 标签种类、单例与最近关闭

- 新增静态标签 kind：桌面 `paneTabKanban = "kanban"`，移动 `mobilePanelTabKanban = "kanban"`。
- 沿用 `openPaneWith` / `openMobilePanelTab` 的精确 kind 去重：首次点击**新建一个标签**并聚焦、展开右栏；再次点击入口**聚焦已有看板标签**，不为同一项目重复堆叠看板标签。
- 标签按 workspace 隔离，沿用现有内存态（`paneTabsByWS` / `panelTabsByWS` 等），**不落盘持久化打开的标签集或面板开合**；仅按现有规则持久化面板宽度。切项目再切回时恢复该项目的标签集。
- 标签图标 `icons.SquareKanban`；标签文字固定为 `Kanban` / `看板`（不跟随当前看板名变化，避免标签宽度频繁跳动；当前看板名显示在看板工具栏里）。
- 两端必须补齐各自 switch 分支（缺一不可，来自源码核对）：
  - 桌面 `internal/ui/sidepane.go`：`paneTabViews` / `paneInner`、`paneKindLabel`（或标签构造处）、`closedPaneTabIconTitle`、`paneTools`，以及关闭标签清理逻辑（若需要）。
  - 移动 `internal/mobileui/panel.go`：`mobilePanelTabIcon`、`mobilePanelTypeLabel`、`closedPanelTabTitle`、`panelTabTitle`、`panelTabBody`、`panelLauncherView`。
- 看板标签正常进入总览弹层（`PaneOverview`）、标签搜索与最近关闭列表（最近关闭上限 8，不排除看板，区别于 launcher 与附件预览）；从最近关闭重新打开等价于重新点击入口，并恢复该项目内存里上次选中的看板（若仍存在）。
- 项目被硬删除时，SQLite `ON DELETE CASCADE` 清理看板与卡片；若该项目看板标签仍开着，走现有 workspace 切换/`workspace.deleted` 清理路径关闭或重置该项目面板，不残留指向已删项目的可操作界面。

### 4.3 当前看板的选择与内存记忆

- 每个 workspace 在 shell 内存里记录 `lastKanbanBoardID`（不写入磁盘 prefs）。每次用户在看板选择器里选中看板、或搜索命中跳到某看板时更新它。
- 看板标签内容挂载时的选择优先级：
  1. `lastKanbanBoardID` 非空且 `GET` 详情返回 `200`：选中它（即使它已归档而过滤关闭，见 §7.3）。`404` 则清空该记忆并进入第 2 步。
  2. 请求 `includeArchived=false` 的列表第一页，非空则选中第一项 `boards[0]`。
  3. 第一页为空：进入「无可见看板」空态（§5.5）。

---

## 5. 界面布局与视觉规格

### 5.1 设计约束与参考溯源表

遵守 `DESIGN.md` 全部规则，尤其是：P5（克制表达）、LAY-04（不卡片套卡片）、LAY-07（移动端页面不横向滚动）、SHP-01/03（优先背景差和留白，单条 hairline，无阴影、无装饰彩边）、MOT-01（只动 opacity / transform / 允许的宽高度）、TYP-06（移动端正文 ≥16、辅助文字 ≥12）、CPY-04/07（无解释性脚注、错误一行短语）。

下列规格在编码前即确定，设计常量集中定义在 `internal/clientui`（新增 `kanban.go` 顶部常量或 `layout.go` 常量区），组件只引用常量，不散落字面量。间距字面量只用 4/8 阶（`0, 4, 8, 12, 16, 24, 32`），不引入 `6/10` 半步（本表面是 Artemis 自有交互看板，不声称对 ZCode 只读 artifact 做 1:1 复刻）。

| 元素 | 本规格值 | 参考 / 规范依据 |
| --- | --- | --- |
| 看板工具栏高度 | 桌面 `40` DIP，左右 inset `8`，子项间距 `8`；移动端 touch 外层高 `44` 适配 | DESIGN §5.8 `Files` 顶栏 40；A11Y-03 |
| 工具栏内容（左→右） | 看板选择器（Grow/Shrink、MinWidth 0）+ 过滤图标钮 + 搜索图标钮 + 看板操作 `...` 钮 | 把 `New board` 收进选择器弹层底部与空态主按钮，避免 4 个图标挤压名称 |
| 图标按钮尺寸 | 桌面视觉与点击盒 `28×28`；移动端外层点击盒 `44×44`（图标仍为 `16`）；工具栏按钮之间统一 `Gap(8)`，点击盒互不重叠 | DESIGN §4.3、A11Y-03；`paneIconAction` 同款 28 视觉/44 外盒手法 |
| 图标按钮尺寸核算 | 移动端 3 个 `44` 外盒 + `2×8` gap = `148`，左右 inset `16` → 选择器至少剩余 `320-164 = 156` DIP（320 宽手机上仍可读），桌面 3 个 `28` 外盒 + `2×8` gap + inset = `116` → 选择器至少剩余 `240-116 = 124` DIP | 保证最小宽度不退化；任何重叠由 `audit` fixture 机器断言 |
| 三列容器 | 横向 `ui.Scroll` 包裹 `ui.Row`，`Gap(Space8)`，四周内边距 `8`（在手机 sheet 内容区内不横向溢出，audit 验证）。桌面与平板：列宽 `MinWidth(176)` + `Grow(1)` 等分，不足 `3×176 + 2×8 + 16` 时保持 `176` 横滑；手机（sheet 内容宽 `W`）：每列固定 `max(176, W - 8)`，让右邻列只露出 8 DIP 纯列背景（下一列 `Padding(8)` 内的卡片恰好从裁剪右缘 `X` 开始，帧内不出现宽度小于触控标准的残边交互按钮） | ZCode `ArtifactBoard.tsx` 列 `w-44`(176) `shrink-0`、`gap-2`(8)、横向 `overflow-x-auto`「列在自己的容器里横向滚动」；手机露边提示可滑 |
| 列容器外观 | `t.Surface` 背景，`Radius(8)`，`Padding(8)`，`Gap(Space8)`；无阴影、默认无彩色边框 | `ArtifactBoard` 列 `rounded-lg bg-surface`；DESIGN §4.3 |
| 列头 | 高 `32`（桌面）/ `44`（touch 操作行）；左为状态文字，右为计数，活跃看板右侧另有 `+` 新建本列卡片按钮（28 视觉/44 触摸外盒，Label+Tooltip） | `ArtifactBoard` header `justify-between`；DESIGN §4.3 |
| 列头字号字重 | 桌面 `14 / 500` `t.Text`；移动 `16 / 500` `t.Text`；计数桌面 `12`、移动 `12`，`t.TextMuted`、等宽数字（`tabular-nums` 或 `FontVariantNumeric` 若 MyGo 暴露，否则等宽字体数字列宽不跳即可） | DESIGN §3.1 表、TYP-06、TYP-08；`ArtifactBoard` 计数 mono xs |
| 卡片外观 | `InputSurface(t)`（浅色 `#ffffff`、深色 `#2b2b2b`，与 ZCode `bg-card` 一致）、常驻 1px `t.Border` 细边框（`border-card-border`），`Radius(8)`、无阴影；桌面 `Padding(Space6, Space8)`（纵 6 横 8）、卡间距 `Space6`（6），触屏保留 `Padding(8)`、卡间距 `8`；稳定元素 key `kanban-card-<cardID>` | ZCode `ArtifactBoard` 卡片 `rounded-lg border border-card-border bg-card px-2 py-1.5`（`px-2`=8、`py-1.5`=6）与 `--color-card`/`--color-card-border` 实测 token（2027-01-02 用户选方案 A） |
| 卡片文字 | 桌面：标题 `13 / 500` `t.Text`（TYP-06 桌面正文下限 13），备注预览 `12 / 400` `t.TextMuted`（非空才渲染，与标题间距 `4`）；移动：标题 `16 / 500`，备注预览 `12`（整屏字号层级 16/12 两层，满足 TYP-01 与 TYP-06） | DESIGN §3.1 角色表、TYP-06；不超过 3 个字号层级 |
| 卡片文本截断 | 桌面标题与备注预览均 `SingleLine()` 单行末尾省略；触屏标题/备注各最多 `MaxLines(2)`；完整标题与完整备注在 hover Tooltip / 编辑或只读详情里提供；长文本不得撑宽列或产生卡片内横向滚动 | ZCode `ArtifactBoard` 标题 `truncate` 单行省略；DESIGN §6 长内容、§8；移动端 LAY-07 |
| 状态 chips（搜索结果、已归档徽标） | 复用 `clientui` 现有 badge/pill 原语或 4 圆角文字 chip，高 `20`、水平 inset `4`/`8`、字号 `12`（移动可 `12`）；状态同时使用文字而非只靠颜色（A11Y-05） | DESIGN §4.3 胶囊只用于状态 chip、A11Y-05 |
| 新建/编辑浮层 | 桌面 `clientui.Modal`（作为 `ui.Overlay` 直接子节点，内层不重复声明冲突外宽，遵守已沉淀的 a11y 剪枝规则）；手机 `clientui.MobileSheet`（sheet 拖拽只挂在 sheet chrome 头部，不挂在卡片列表内容区，避免与卡片长按拖拽抢手势）；平板可复用右侧栏内 Modal 或 MobileSheet，与现有 Files/设置资源表单一致 | `ProjectEditor` ADR-0043 双壳共用表单 body 模式；MyGo 浮层与触控实测约束 |

> 图标规范补充：除 `icons.SquareKanban` 外，过滤按钮使用新增 Lucide `list-filter.svg`（导出 `icons.ListFilter`，带 `<!-- @license lucide-static v0.525.0 - ISC -->`）；其余按钮只用 `icons.go` 已核实的 `icons.Plus`、`icons.Search`、`icons.Ellipsis`、`icons.ChevronDown`、`icons.Pencil`、`icons.Trash`（删除图标变量名是 `icons.Trash`，对应 `trash-2.svg`）。所有纯图标按钮必须有 `Label` 和可见 Tooltip（ICO-01）。开关一律用 `clientui.Switch`，禁止原生 `ui.Switch`（SET-08）。

### 5.2 看板工具栏控件行为

1. **看板选择器**：
   - 触发器显示当前选中看板的 `name`（单行省略）+ `ChevronDown`；若无当前看板，显示本地化的 `Select board` / `选择看板`。
   - 可访问名带稳定前缀（如 en `Board: {name}`、zh `看板：{name}`），测试按前缀点击（`Board: ` / `看板：`），不把会变动的看板名写死在查找条件里。
   - 弹层（Popover/MenuBase，注意 MyGo `MenuBase` Popup 位置只受自身 Margin 约束的已知坑，优先用受控 `Overlay` popover 或复用 `clientui` 下拉原语）内容：
     - 按 `created_ms ASC, id ASC` 顺序列出当前 `includeArchived` 过滤下的看板；每行显示看板 `name`（重名时仍各是一行，靠行本身点击选中，不自动加 ` (2)` 改名），若该行已归档额外显示 `已归档` 文字徽标；当前选中行显示选中态。
     - 列表支持游标分页（滚动到底或点击 `Load more`/`加载更多` 拉下一页，绝不在第 50 条后悄悄丢看板）；弹层内不嵌套卡片。
     - 弹层底部固定分隔线 + 一行 `Plus` + `New board`/`新建看板`（点击关闭弹层并打开新建看板对话框/sheet）。
2. **过滤按钮**（`Filter boards` / `筛选看板`）：
   - 打开小 popover，内含一行标签 `Show archived` / `显示已归档` + `clientui.Switch`，绑定该 workspace 的内存 `includeArchived`（默认 `false`）。
   - 修改 `includeArchived` **立即**作用于看板选择器列表和后续卡片搜索请求，并持久于本次 App 运行内该 workspace 的内存状态（重启 App 恢复 `false`）。
   - 若当前正打开的看板因关闭过滤而不再出现在列表里（它本身是已归档看板）：**当前打开的看板不被强行切走**，继续显示并保留 `已归档` 徽标；用户从选择器切到别的看板后再选不回来（除非重新打开过滤或用搜索开启过滤进入）。这条规则保证过滤开关不会把用户正在看的视图从脚下抽走。
3. **搜索按钮**（`Search cards` / `搜索卡片`）：打开 §7.2 的搜索对话框 / sheet。
4. **看板操作按钮**（`Board actions` / `看板操作`，无当前看板时隐藏）：
   - 活跃看板菜单项：`Rename board` / `重命名看板`、`Archive board` / `归档看板`、分隔线、破坏性 `Delete board` / `删除看板`。
   - 已归档看板菜单项：`Unarchive board` / `取消归档`、破坏性 `Delete board` / `删除看板`（**不显示重命名**，归档态除取消归档/删除/查看外只读）。

### 5.3 三栏主体与列头

- 三栏**永远按 `todo` → `doing` → `done` 顺序渲染**，空看板（一张卡片都没有）也渲染三栏，不用居中空态遮住拖拽落点。
- 列状态 wire 值与显示文案：
  - `todo` → en `Todo` / zh-Hans `待办`（另可选副提示 tooltip 不必加；栏名就是用户说的 todo 状态，中文界面给自然中文名）。
  - `doing` → en `Doing` / zh-Hans `进行中`。
  - `done` → en `Done` / zh-Hans `已完成`。
  - 搜索命中行和卡片详情里的状态文字同样使用这套本地化名称。
- 计数是该栏当前卡片实时数量（含乐观更新中的卡片，与服务端返回对齐后校正）。
- 活跃看板每列列头 `+`（`Add card` / `添加卡片`）打开新建卡片表单，初始 `status` 为该列状态；`New card` 表单里提供状态下拉（三选一，默认该列状态）供创建前调整。
- 已归档看板列头不渲染 `+`，列体仍是合法布局但**不接受卡片 drop**（卡片与列均不注册 `Drop`，`Drag` 也不启用）。

### 5.4 卡片外观状态与菜单

- 每张卡片是同一个可聚焦/可拖拽容器（不要在外层再套无意义卡片边框）。优先级从高到低的填充逻辑：
  1. `kanbanHighlight` 命中：背景 `t.SurfacePressed`（最高优先级，鼠标正悬停在该卡上也不得覆盖掉高亮）。
  2. 拖拽放置目标高亮（仅非布局动画的背景差或 1px 线，见 §6.2）。
  3. `el.Pressed()`：`t.SurfacePressed`；`el.Hovered()`：`t.SurfaceHover`；否则 `InputSurface(t)`（高对比卡面 + 1px `t.Border` 常驻细边框）。
- 点击卡片（指针位移 < MyGo `dragStart = 4` DIP，见 §6.2）：
  - 活跃看板：打开「编辑卡片」对话框/sheet，字段为 `Title`/`标题`（单行必填）、`Notes`/`备注`（多行可选），以及 `Status`/`状态` **下拉选择框**（单个触发器显示当前状态与 chevron，点开弹出 `todo`/`doing`/`done` 三项紧凑菜单，当前项打勾，支持方向键/Enter/Esc）供不拖拽时改状态。保存只调用**一次** `PATCH`（§9.1）：服务端在同一事务内校验卡片自身 `baseRevision`、处理标题/备注更新以及可选的 `status` 变化（状态变化时把卡片排到目标状态列末尾并递增 `cards_revision`），不会产生两步半截保存。
  - 已归档看板：打开「只读卡片详情」对话框/sheet，显示完整标题、完整备注与状态文字，底部只有 `Close` / `关闭`，没有 Save 和 Delete。
- 卡片快捷菜单与浮层动作分工：为保持窄卡片表面干净、避免嵌套按钮 a11y 剪枝与拖拽抢手势，卡片表面**不常驻第二个操作图标**（整个卡片就是一个 `.Drag` 点击区）。单击卡片进入编辑/详情浮层，跨列移动/改状态走浮层内的状态下拉框；桌面额外提供右键菜单与聚焦后的 `Shift+F10` 菜单作为快捷入口。**不提供 `Move up` / `Move down`（上移/下移）按钮**（2027-01-02 用户明确要求）：同列排序由拖拽（触屏按手柄）完成，菜单只保留以下动作：
  - `Edit card` / `编辑卡片`（已归档则 `View card` / `查看卡片`）。
  - `Move to Todo` / `移到待办`、`Move to Doing` / `移到进行中`、`Move to Done` / `移到已完成`（当前所在列不显示对应项，仅桌面卡片快捷菜单）。
  - `Delete card` / `删除卡片`（破坏性，仅活跃看板显示）。

### 5.5 空态与表单规格

- **无可见看板空态**（当前过滤下没有任何看板）：
  - 居中一行标题级短句 `No boards` / `暂无看板`（字号遵守 DESIGN 空状态引导或面板内紧凑空态规范，不放大到 28 营销式字号）+ 一个主按钮 `New board` / `新建看板`。
  - 若服务端实际存在已归档看板而 `includeArchived=false`，额外提供一个次级文字按钮 `Show archived` / `显示已归档`（点击把 `includeArchived` 置 `true`）。不加解释段落（CPY-07）。
- **空列**：列头正常显示（计数 `0` + 活跃态 `+`），列体上方居中一条 `t.TextMuted` 12px 短文字 `No cards` / `暂无卡片`，其余空白区域就是该列末尾 drop 区。
- **新建看板 / 重命名看板表单**：唯一字段 `Name` / `名称`（label 明确显示，不单靠 placeholder；placeholder `Board name` / `看板名称`；新建桌面自动聚焦）。按钮 `Cancel` / `取消` 与 `Create board` / `创建看板`（重命名用 `Save` / `保存`，遵循 SET-03/ProjectEditor）。
- **新建 / 编辑卡片表单**：label `Title` / `标题`、`Notes` / `备注`、`Status` / `状态`。`Status` 使用下拉框（trigger 桌面高 40 / touch 高 44，弹层项桌面高 32 / touch 高 44，当前项右侧 `Check` 图标）。新建按钮 `Cancel` + `Add card` / `添加卡片`；编辑按钮左侧破坏性 `Delete card` / `删除卡片`（点击后切到删除确认，取消确认返回原编辑浮层且**草稿不丢**），右侧 `Cancel` + `Save` / `保存`。**表单内不再渲染三枚状态并排按钮，也不渲染 `Move up`/`Move down` 按钮**。表单验证失败（如标题全空白）就地一行短错并聚焦标题字段（SET-05），不弹通用 toast。
- **删除确认**（CPY-05）：
  - 删除看板：标题/正文明确写出看板名称与后果，如 en `Delete board “<name>”? Its N cards are permanently removed.` / zh `删除看板“<name>”？其中的 N 张卡片将被永久删除，无法恢复。`（数量可从已加载详情取，未知则不写死数量、只写所有卡片永久删除）。确认按钮 `Delete board` / `删除看板`（danger），取消按钮 `Cancel` / `取消`。
  - 删除卡片：写出卡片标题与不可恢复后果，如 `删除卡片“<title>”？此操作无法撤销。`；确认按钮 `Delete card` / `删除卡片`。

---

## 6. 拖拽与等价操作规格（基于 MyGo v0.11.1 源码事实）

### 6.1 为什么不使用 `ListState.Reorder`

仓库现有队列排序（`internal/ui/composer_queue.go`）用的是 `ListState.Reorder` 单列内重排。看板需要**跨三个独立滚动容器拖动**、拖入空列/列尾，因此必须用 MyGo 窗口内类型化拖拽 `Element.Drag(value)` + `ui.Drop[T]` / `ui.DragOver[T]`，不能用 `ListState.Reorder` 拼凑跨列。

### 6.2 MyGo 实测机制与本规格的用法

以下均已在 `github.com/egoist/mygo@v0.11.1/ui` 源码核实（`dragdrop.go`、`input.go`、`touch.go`）：

1. **启动阈值与点击共存**：`.Drag(value)` 在指针按住移动达到 `dragStart = 4` DIP 后启动窗口内拖拽（`dragMove`），未超阈值松手仍是正常 click（`TestDragAndDrop` 明确断言移动 2 DIP 仍触发 `Clicked`）。拖动开始后松手**不会再触发 click**，天然区分「点开编辑」和「拖走卡片」。
   - 拖拽 value 类型为共享 Go 结构体（定义在 `internal/clientui`，如 `type KanbanDragCard struct{ BoardID, CardID string }`），不使用指针避免跨帧别名问题；值里不带标题备注等可变冗余字段，放置时以 ID 查最新投影。
   - 卡片可拖拽时 MyGo 自动绘制跟随指针的卡片副本（ghost）；Escape 键取消拖拽（`d.canceled`），不触发 Drop。
2. **内部按钮不挡拖拽**：MyGo `pressDragger` / `handPress` 机制允许从卡片内部只处理 click 的子控件按下后拖动，位移 ≥4 DIP 时把拖拽权交给外层可拖拽卡片。因此从卡片文字区或内边距起拖行为一致；点击按钮本身不拖动仍是点击。
3. **最内层目标优先（关键）**：`valueTarget` 遍历 `hitChain` 找**最内层**注册 `takes(value)` 的元素；`ui.Drop` / `ui.DragOver` 不会自动冒泡到外层列。因此：
   - **每张卡片自身**都调用 `ui.Drop[KanbanDragCard]` 和 `ui.DragOver[KanbanDragCard]` 并在卡片分支直接处理 drop。
   - **每一列主体**也注册 `Drop` / `DragOver`：实现为一个包住列内垂直 `Scroll` 且 `Grow(1)` 铺满列头以下全部高度的列内容容器（列头及 `+` 按钮在其外，不注册 Drop）。这样落在卡片间空隙、底部空白、空列提示区上的点都会沿 `hitChain` 冒泡命中这个列容器（`valueTarget` 沿 `hitChain` 从内向外找第一个接受该类型的祖先），处理「放到该列末尾」。
   - 不能指望「卡片 Drop 没处理就漏给列 Drop」——代码上抽出一个共用的 `resolveDrop(card, pointerLocalY, activeColumnCards)` 与 `commitDrop(boardID, cardID, targetStatus, beforeCardID)` 供两条分支调用。
4. **插入位置（before / after）计算**：
   - 在目标卡片上通过 `targetEl.PointerPosition()` 获取相对目标元素左上角的本地坐标 `(lx, ly)`（`input.go:2116` 文档明确返回相对元素盒的位置；并注明「读取按住最后移动的那一帧 build 看到的是松手位置」——`ui.Drop` 恰好是在收到 `droppedValue` 的那次 build 里读取，因此拿到的正是松手点）。以 `ly < targetHeight/2` 判定插入到该卡**之前**（`before`），否则插入到该卡**之后**（`after`）。目标元素高度取 `targetEl.LayoutBounds().H`（`Element.LayoutBounds()` 已核实返回未做视觉变换的布局矩形，`api_gen.go:6229`；注意**不要用 `c.Size()` 当卡片高度**——`Context.Size()` 返回窗口内容区尺寸，`api_gen.go:695`）。卡片标题/备注省略使用 MyGo 已有的 `Element.MaxLines(2)`（`api_gen.go:6591`），超长 Tooltip 提供完整文本。
   - 由目标列**排除被拖卡片后**的有序卡片列表 `rest` 计算请求锚点：插在 `rest[i]` 之前 → `beforeCardID = rest[i].ID`；插在末尾 → `beforeCardID` 缺省（null）；插在 `rest[i]` 之后等价于 `beforeCardID = rest[i+1].ID`（若 `i+1 < len(rest)`，否则缺省）。
   - 拖到列背景空白处 → `beforeCardID` 缺省，排目标列末尾。
5. **放置反馈（不动布局尺寸、不违反 MOT-01）**：
   - `DragOver` 期间**不插入会撑高列高的占位块、不做过渡高度动画**。改为在目标卡片上缘或下缘画一条固定 `2` DIP 的插入指示线（用不占布局尺寸的 absolute/overlay 绘制，或用 `Element.Draw` 绘制——若用 `Draw` 闭包，颜色必须在 build 阶段算好，闭包内不调 `Context`/`Pressed()`，遵守 `Element.Draw` 已知约束），颜色用 `t.Accent`。
   - 拖到列空白末尾区时，列内容容器或末尾提示区以 `t.SurfaceHover` 静态填充提示可放置（不缩放卡片、不加 bounce/弹簧，MOT-02）。
   - 被拖源卡片本身可加 `t.SurfaceHover` 弱化或保持原样（MyGo ghost 已跟随指针）；松开、Esc 或离开窗口后指示线随下一帧消失。
6. **自动滚动与横向窄面板限制（源码实测事实）**：
   - MyGo `dragScroll()` **只滚动带 `flagScrollY` 的垂直 Scroll**（靠近上下边缘按距离变速滚动），**没有横向 `flagScrollX` 自动滚动**。
   - 本版规格：每列内部垂直 `Scroll` 免费获得拖拽边缘纵向自动滚动；外层三列横向 `ui.Scroll` **不承诺拖拽到左右边缘自动横滚**。窄面板下用户可先横滑到目标列再拖，或使用卡片菜单/编辑表单里的「移到 Doing/Done」完成跨列移动（这些等价路径始终可用且满足 A11Y-01）。
7. **触摸端手势仲裁（源码事实）**：
   - `touch.go` 的 `longPressTarget` 把 `s.drags()` 的控件视为长按目标；按住不动达到系统 `longPressDelay` 后进入 `s.drags()` 分支：触发 `medium` haptic、设 `t.dragging = true` 并转入 `pointerMove` 拖拽路径（`touch.go:943–960`）。
   - 因此普通手指上下滑动仍滚列（不会一碰就带走卡片），**长按后拖动才搬卡片**——这正是移动端看板期望的行为，规格明确要求保留 MyGo 原生长按拖拽，不改成 4 DIP 即抢手势的自定义 pan。
   - 已归档看板卡片不调用 `.Drag(...)`，触摸长按不进入拖拽（可走详情或系统菜单）。
   - 注意 `handPress` / touch 测试必须基于 MyGo 真实时钟推进（`Tester.Advance` 或 MyGo `longPressDelay` 对应测试接口），实现时先用 MyGo 自带 `dragdrop_test.go` / touch 测试核实 `Tester` 触发长按拖拽的最小序列，并把它写进 `internal/clientui` 或 `internal/ui` 的行为测试注释。

### 6.3 乐观更新、落点幂等与失败回滚

- 松手得到有效目标（目标看板==当前看板、目标列有效、位置与当前状态+相邻位置不同）时：
  1. **立即（<100ms，STA-03）** 在本地看板视图模型里把该卡移动到目标 `(status, index)`，标记该卡 `pendingMove=true`（视觉保持正常或极轻弱化，不转全屏圈，不禁用整个看板）。
  2. 异步发 `POST .../cards/{cardID}/move`（携带 `status`、`beforeCardID`、`baseCardsRevision`）。网络超时后重发同一请求时，若第一次已提交则 `baseCardsRevision` 已过期返回 `409`（不会产生二次位置副作用），客户端收到 409 后重取 canonical 看板即收敛到一致状态，因此 `/move` 不需要额外幂等键表。
  3. 同一卡片已有未完成的 move 请求时，再次拖它：先本地继续应用最新拖拽位置，**串行发送队列**（前一请求完成后用最新返回的 `cardsRevision` 发送下一次 desired 位置，合并中间冗余目标，只保留最终目标），不并发乱序提交同一卡片。
  4. `200`：用服务端返回的规范 `card`（`position`、`revision`、`status`）和 `cardsRevision` 合并本地；若合并前无更新的本地拖拽，则清除 `pendingMove`。后台随后收到的 `kanban.changed` 经 `FetchGate` 重取时，若本地仍有 `pendingMove` 或正在编辑草稿，按 §9.6 保护规则合并不覆盖草稿。
  5. `409 kanban_order_conflict` / `409 kanban_board_archived` / 网络错误：**回滚**受影响乐观移动到最近一次服务端确认的看板快照，并触发一次 `FetchGate` 强制重取看板详情（`BeginForce`），同时显示一行短 toast（如 `卡片位置已变化` / `Card position changed`；网络失败显示 `Move failed` / `移动失败`），不重弹长教学文案（CPY-04，STA-04）。
- 客户端预判为 no-op（同列且插入后位置与拖动前完全相同）时不发请求，直接消除拖拽指示。

---

## 7. 归档、过滤、搜索与命中高亮

### 7.1 归档语义

- 归档只作用于**看板**，字段为 `archivedAt`（可选 int64 Unix ms；absent 表示活跃，归档看板为归档时间戳）。SQL 列只有 `archived_at`（NULL 表示活跃），不存冗余 `archived` 布尔列；wire 响应也只传 `archivedAt`（optional，omitempty），请求 PATCH 用 `archived: true/false` 表达归档/解归档动作。
- 归档效果：
  - 当 `includeArchived=false`（默认）时，`GET /kanban/boards` 和卡片搜索都排除 `archivedAt` 非空的看板。
  - 当 `includeArchived=true` 时，二者都包含已归档看板（搜索结果中的已归档看板卡片必须显示 `已归档` 徽标，列表行同样显示徽标）。
  - 已归档看板内容只读：服务端拒绝其下一切卡片新增、编辑、移动、删除请求，返回 `409 kanban_board_archived`；也拒绝在仍处于归档状态时改 `name`（纯改 `archived:false` 或同一请求里 `archived:false` + 新 `name` 允许，服务端先解归档再改名）。允许 `Delete board`（硬删除）和 `Unarchive board`。
  - 取消归档后 `archivedAt` 清空，看板立即恢复可编辑，回到默认列表和默认搜索范围；`includeArchived` 开关状态本身不被修改。
- 用户归档**当前正在打开的看板**时：看板不自动关闭或跳走，原地刷新为只读归档视图——`已归档` 小徽标直接内嵌在工具栏看板选择器看板名右侧（不额外占工具栏下方一行），`Unarchive board` / `取消归档` 只放在 `···`（Board actions）菜单里（页面上不渲染独立的 `取消归档` 按钮），方便用户在原菜单一键反悔；状态胶囊与列头 `+` 的即时变化即为反馈，不弹遮挡底部按钮的浮层 toast。其他已打开的客户端若正打开该看板，收到 `kanban.changed` 后静默重取详情并同样切到只读视图（若该客户端正在编辑该看板的某张卡片草稿，见 §9.6：保留草稿文本不直接抹掉，提示看板已归档且无法保存）。

### 7.2 搜索对话框 / sheet

- 触发：看板工具栏 `Search cards` / `搜索卡片` 按钮（桌面 `clientui.Modal` 居中搜索框样式，参照 `internal/ui/settings_search.go` 既有设置搜索弹窗结构；手机 `MobileSheet`；平板沿用同一移动 sheet 或右栏 overlay，与设置搜索一致）。
- 结构（从上到下，无解释性脚注，CPY-07）：
  1. `SearchField`（复用 `internal/clientui/layout.go` 的 `SearchField` 原语），placeholder `Search cards` / `搜索卡片`；打开时桌面自动聚焦输入框，手机因用户主动点了搜索按钮可正常弹软键盘。
  2. 共享过滤行：`Show archived` / `显示已归档` + `clientui.Switch`。它与 §5.2 列表过滤按钮读写**同一个** workspace 内存状态，双向实时同步。
  3. 结果列表（垂直 `Scroll` / 懒构建列表），按看板分组还是平铺由行信息决定——本规格选**平铺紧凑行**（每行自带看板名上下文，避免按看板分组在游标分页跨页时出现同名组重复头）：
     - 行高自适应内容，点击区桌面 ≥32/36（遵循 §4.3 常用列表行 32–36）、移动 ≥44。
     - 第一行：卡片标题（单行或两行省略，`t.Text`）+ 右侧状态短标签（`Todo`/`Doing`/`Done` 本地化文字 chip）。
     - 第二行（或同一 metadata 行）：看板名称 `boardName`（`t.TextMuted`）+ 若 `boardArchivedAt` 非空则 `已归档` 徽标。若命中来自 `notes` 且标题未直接显示命中上下文，第二行或附加预览片段优先展示包含命中子串的一小段备注摘要（前后各取少量字符，纯字符串截断高亮可选、不做 HTML 注入——MyGo 原生 Text 无 HTML 解析风险）。
- 查询与请求规则：
  - 输入经 `200 ms` 防抖后发请求；`strings.TrimSpace(q)` 为空时**不发请求**、清空结果列表（只显示输入框，不显示常驻教学段）。
  - 每次查询或 `includeArchived` 变化取消上一次未完成 HTTP 请求（`context.CancelFunc`），并用单调递增 generation 忽略迟到响应，保证结果永远是最后一次查询的。
  - 超过 `300 ms` 未完成显示与结果行同高的骨架行（PERF-04）；请求失败显示一行短错 + `Retry`/`重试` 按钮；无结果显示一行 `No matching cards` / `无匹配卡片`。
  - 分页：服务端返回 `nextCursor` 时列表底部显示 `Load more` / `加载更多` 按钮（键盘可聚焦）；点击追加下一页，按 `(cardID)` 去重防止刷新间隙位移重复。
  - 键盘：`Up`/`Down` 在结果行间移动选中态（选中行 `t.SurfacePressed`），`Enter` 打开当前选中结果并执行 §7.3 跳转，`Esc` 关闭搜索浮层并把焦点还给看板工具栏搜索按钮。触摸点击结果行等价于 `Enter`。

### 7.3 点击搜索结果：进入看板 → 定位 → 高亮 → 恢复

严格按以下顺序执行（确定性、可测试）：

1. 记录命中项 `target = (workspaceID, boardID, cardID)`，关闭搜索浮层。
2. **不修改** workspace 的 `includeArchived`。若命中的是已归档看板且 `includeArchived=false`，当前看板标签以「显式打开的归档看板」方式加载它，并在工具栏显示 `已归档` 徽标（选择器列表仍保持不含它的过滤状态，见 §7.1 / §5.2）。
3. 将当前**同一个看板标签**切到 `boardID`（若该看板已在当前项目加载过则直接切换视图状态；绝不为此再新开一个标签）。更新内存 `lastKanbanBoardID = boardID`。
4. 拉取该看板最新详情（若本地缓存已在内存且 `KanbanStamp` 未变可直接用，但为了确保搜索索引之后卡片没被移动/删除，优先发一次或复用进行中的详情拉取——通过 `FetchGate` single-flight 完成）：
   - 若卡片已不在返回详情里（搜索后被人删了）：正常展示该看板，不报错弹窗，最多显示一行短 toast `卡片已删除` / `Card deleted`，不设高亮。
   - 若看板已被删（`404`）：清空 `lastKanbanBoardID`、回到当前过滤下第一块看板或无看板空态，并显示一行短 toast `看板已删除` / `Board deleted`。
5. 目标卡片渲染出来后**各滚动一次定位**：
   - 垂直方向：将该列垂直 `Scroll` 滚动到目标卡片完整可见（若已完全可见则不跳）。
   - 横向方向：窄面板下若目标所在列部分或全部在横向视口外，把三列横向 `Scroll` 滚动到该列进入视口（优先露出整列）。
   - 只在该次跳转目标第一次挂载时定位一次（类似现有 `settingsJumpScrolled` 防重复滚动标志），后续因数据重取导致的重建**不再抢滚动位置**（MOT-04 精神：不强制吸底/跳动）。
   - 键盘/可访问焦点移到目标卡片（或卡片可访问节点获得焦点），让键盘用户直接可编辑/查看。
6. **静态高亮**：
   - 高亮视觉常量 `KanbanHighlightWindow = 2200 * time.Millisecond`（与既有 `clientui.SettingsJumpWindow = 2200ms` 数值一致，集中定义在 `clientui`，注释写明搜索跳转高亮窗口）。
   - 高亮样式为卡片背景 `t.SurfacePressed`（§5.4 最高优先级分支），**不做闪烁、不做呼吸、不做循环 shimmer、不改卡片高度或边框宽度**，天然满足 A11Y-10 与 MOT-03（开启减少动态效果时行为完全相同：静态底色持续 2.2s 后消失）。
   - 计时严格按 MyGo 真实 API（`c.After(d)` 的签名是**只请求再过 `d` 再渲染一帧，没有回调参数**，见 `ui/api_gen.go:315`；仓库先例 `internal/ui/settings_servers.go:638–641` 用 `remaining := window - c.Now().Sub(at); if remaining > 0 { c.After(remaining) }`）：跳转触发时从 `c.Now()` 取当前帧时钟记入 `(jumpSeq, boardID, cardID, startedAt)`；每次 build 计算 `remaining := KanbanHighlightWindow - c.Now().Sub(startedAt)`，当目标匹配且 `remaining > 0` 时置 `highlighted = true` 并调用 `c.After(remaining)` 预约到期帧；到期帧 `remaining <= 0` 自然渲染普通底色，无需回调清字段。**不用 `time.Now()` / `time.AfterFunc` / 后台 goroutine**——`c.Now()` 与 `c.After` 在 `ui.Tester` 下由测试时钟驱动，`Advance` 可确定性推进，关闭标签后也不会触发后台闭包。
   - 并发点击保护：`jumpSeq` 随每次新跳转递增并立即替换唯一的当前 `(boardID, cardID, startedAt)`：
     - 因此用户在 2.2s 内连续点卡片 A、再点卡片 B：下一帧 A **立即恢复普通底色**，B 立即以新的 `startedAt` 高亮；由于状态里只保存一个目标，根本不存在会误清 B 的 A 旧回调。
   - 用户在 2.2s 内手动切到别的看板：立即清空当前高亮目标，切回原看板时不残留旧高亮。
   - 高亮结束后恢复卡片当时的正常视觉状态（鼠标仍悬停则为 `SurfaceHover`，否则 `InputSurface(t)`），机器测试通过对比同像素在「无高亮普通态」与「高亮结束后」的颜色完全相等来验收。

---

## 8. 数据模型、SQLite 与排序并发

### 8.1 存储定位

看板与卡片是**项目级管理行数据**，采用与 `workspaces` / `automations` 相同的权威行表（`STRICT`）+ `Store.write` `BEGIN IMMEDIATE` 事务模型，**不做事件溯源投影、不进会话 `events` 表**。这样卡片反复拖拽不会在会话事件日志里制造噪音，也不会触发会话 projection 重建。

新增迁移文件：`internal/state/migrations/0041_kanban.sql`（当前最新为 `0040_workspace_roots.sql`），配套 `internal/state/kanban.go`；迁移前后遵循既有 pre-migration `VACUUM INTO` 备份、`LatestSchemaVersion`/schema 版本常量与旧版本拒绝规则。新增看板后最新 schema 版本号在实现时按仓库现有 schema version 跟踪方式同步更新。

### 8.2 表结构（逻辑契约）

```sql
CREATE TABLE kanban_boards (
  id             TEXT PRIMARY KEY,
  workspace_id   TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  name           TEXT NOT NULL CHECK (length(name) > 0),
  archived_at    INTEGER,
  revision       INTEGER NOT NULL DEFAULT 1 CHECK (revision > 0),
  cards_revision INTEGER NOT NULL DEFAULT 1 CHECK (cards_revision > 0),
  created_ms     INTEGER NOT NULL,
  updated_ms     INTEGER NOT NULL
) STRICT;

CREATE TABLE kanban_cards (
  id         TEXT PRIMARY KEY,
  board_id   TEXT NOT NULL REFERENCES kanban_boards(id) ON DELETE CASCADE,
  status     TEXT NOT NULL CHECK (status IN ('todo','doing','done')),
  title      TEXT NOT NULL CHECK (length(title) > 0),
  notes      TEXT NOT NULL DEFAULT '',
  position   TEXT NOT NULL COLLATE BINARY,
  revision   INTEGER NOT NULL DEFAULT 1 CHECK (revision > 0),
  created_ms INTEGER NOT NULL,
  updated_ms INTEGER NOT NULL
) STRICT;
```

索引（支撑过滤与固定列内顺序读取）：

- `kanban_boards`：
  - 活跃列表 keyset：`(workspace_id, created_ms, id) WHERE archived_at IS NULL`
  - 全量/含归档列表 keyset：`(workspace_id, created_ms, id)`
- `kanban_cards`：`(board_id, status, position, id)`（前缀 `(board_id, status)` 同时支撑单列过滤和搜索 join 按 board 过滤）。

外键与删除语义：

- `workspaces` 硬删除 → `kanban_boards` 级联删除 → `kanban_cards` 级联删除。`internal/state` 为看板新增的 CRUD 测试**必须实际执行 `DeleteWorkspace`** 并断言两表无残留行，而不是只看 DDL 有 `ON DELETE CASCADE`（若 `DeleteWorkspace` 实现里有手动子表清理顺序，确认其兼容新表）。
- 硬删除看板在同一事务里先删（或依赖 FK cascade 删）其卡片，提交后发布一次 `kanban.changed`（`boardID` 为被删看板 ID）。

### 8.3 字段规则与校验边界

| 字段 | 规则 |
| --- | --- |
| `board.id` / `card.id` | 前缀 UUIDv7：`PrefixKanbanBoard = "kbd_"`、`PrefixKanbanCard = "kdc_"`。加入 `protocol/ids.go` 的 `idPrefixes`（由它自动生成 Go `prefixedIDPattern`）、同步更新 `api/openapi.yaml` `ID` schema 正则，保持 `protocol/conventions_test.go` 与 wire 测试通过。 |
| `board.name` | Go 层先 `strings.TrimSpace`；长度 **1..120 个 Unicode rune**（长度超 schema `minLength/maxLength` 由 ogen 返回 `400 invalid_body`；trim 后为空或超 rune 数上限的领域校验返回 `400 invalid_params`）；**允许重名**，不加 UNIQUE 索引；不做大小写唯一；不自动改名。存储 trim 后文本。 |
| `card.title` | `strings.TrimSpace` 后长度 **1..200 个 Unicode rune**；空/全空白领域校验拒绝 `400 invalid_params`（schema minLength 失败则为 `400 invalid_body`）；存储 trim 后文本。 |
| `card.notes` | 多行字符串；写入前把 `\r\n` 归一为 `\n`，其余内部空白与换行原样保留；最大 **4000 个 Unicode rune**；可为空串 `""`（wire 始终序列化为字符串，不省略）。 |
| `card.status` | OpenAPI 枚举 `[todo, doing, done]`；非法值由 schema/手写校验拒绝 `400 invalid_params`。 |
| `position` | 服务端拥有的 fractional index 字符串，`COLLATE BINARY`（ASCII 码序与 SQLite BINARY 排序完全一致）；**任何公开 create/PATCH 请求都不接受客户端直接写 `position`**，客户端只能通过锚点表达相对位置。 |
| `baseRevision` | 看板 PATCH 校验 `kanban_boards.revision`；卡片 PATCH/DELETE 校验 `kanban_cards.revision`。 |
| `baseCardsRevision` | 拖拽 `/move` 校验 `kanban_boards.cards_revision`，防止基于过期邻接关系重排。 |

输入长度边界（120 / 200 / 4000 rune）属于 wire 入参校验上限，不是运行时配额开关；评审如有偏好可直接改这一节（另见 §15）。

### 8.4 Fractional indexing 排序算法

- 采用公开的 fractional indexing 算法语义（David Greenspan / Figma 实时有序序列方案，参考实现 `rocicorp/fractional-indexing`，其 LICENSE 为 **CC0-1.0** 公有领域贡献）：
  - 使用默认 base62 字母表 `0-9A-Za-z`（ASCII 升序即 `0..9`、`A..Z`、`a..z`）。
  - 核心函数 `generateKeyBetween(a, b *string) string`：`a == nil` 表示插到最前，`b == nil` 表示插到最后，二者均 `nil` 生成首键（参考实现首键为 `"a0"`），返回值严格满足 `a < key < b`（在 `nil` 边界按开放端判断）。
  - 在本仓库用纯 Go 自写实现（如 `internal/state/kanban_rank.go`），注释附上游 README 链接与 CC0 来源说明；**不新增第三方 Go module 依赖**，因此 `scripts/license-allowlist.txt` 不需要新增条目。
- 写入排序键时一律在 `Store.write` 的同一 `BEGIN IMMEDIATE` 事务内读取目标列当前邻居的 `position` 并生成新 key，杜绝两个并发客户端读到同一快照算出同一个 key 后并发写冲突。
- 查询列内卡片固定 `ORDER BY position COLLATE BINARY ASC, id ASC`（`id` 仅作理论同 key 极端兜底，正常算法保证互不相同）。
- 新卡默认插到目标列**最上方**：`before = nil`，`b = 当前目标列第一张卡的 position`（无卡则 `nil`），保证刚建卡片立即可见、无需滚到底部。
- 属性测试：随机生成数千次「首/尾/任意两键之间」插入，断言每个生成 key 都严格落在边界之间且全序列按字符串排序等于插入逻辑序；覆盖前缀用尽、长小数扩展等边界。

### 8.5 CAS 与冲突矩阵

`kanban_boards.revision` 与 `cards_revision` **职责分离**：

- `boards.revision`：仅在 `name` 或 `archived_at` 实际变化时 `+1`；纯 no-op PATCH（如重复归档已归档看板、提交相同名字）不增 `revision`（幂等无写入）。
- `boards.cards_revision`：任何改变卡片集合或卡片顺序/状态的写操作（新增卡、删除卡、PATCH 改了 `status`、move 实际改变位置或状态）`+1`；纯标题/备注文本修改**不改变卡片顺序，因此不递增 `cards_revision`**，避免别人改卡片文字时把正在拖拽的用户全部顶成 409。
- `card.revision`：卡片任何字段实际变化（`title`/`notes`/`status`/`position`）时 `+1`；no-op 不递增。
- `boards.updated_ms`：board 自身字段或下属卡片发生写操作时更新；`board.created_ms` 永不变（因此卡片活动不会改变看板在列表里的稳定创建顺序）。

冲突行为：

- `PATCH board`：`baseRevision` 不等于当前 `boards.revision` → `409 kanban_board_conflict`。
- `PATCH card` / `DELETE card`：`baseRevision` 不等于当前 `card.revision` → `409 kanban_card_conflict`。
- `POST card`（新建）不改他人位置（只是插列首），不强制 `baseCardsRevision`；只要看板活跃即插入（并发新建各拿不同 fractional key，都成功）。
- `POST /move`：要求 `baseCardsRevision == board.cards_revision`；不等则 `409 kanban_order_conflict`。相等时在同一事务内重新读取目标列（排除被拖卡自身）找 `beforeCardID`：
  - `beforeCardID` 若提供，必须存在于**目标看板且状态等于 move 后目标 `status`** 的卡片集合中，且不等于被拖卡片自身 `id`；否则视为过期锚点 → `409 kanban_order_conflict`。
  - 若移动后卡片状态与在目标列中的相对下标与移动前完全一致（no-op），返回当前卡片与原 `cardsRevision`，不递增版本、不发 `kanban.changed`。
  - 否则更新 `status`、`position`、`revision+1`、`updated_ms`，`cards_revision+1`；提交后发布一次 `kanban.changed`。
- 删除一个已经不存在的卡片/看板（重复 DELETE）返回 `404 kanban_card_not_found` / `kanban_board_not_found`（硬删除语义明确，客户端据此幂等收敛本地视图，不当成错误弹窗打扰用户）。

---

## 9. HTTP/OpenAPI、实时事件、客户端分层与安全

### 9.1 路径与 OpenAPI 规范

所有改动从 `api/openapi.yaml` 开始，`make gen` 重新生成 `protocol/oas_*`（绝不手改生成文件）。路径挂在项目（workspace）作用域下，与现有 `/api/v1/workspaces/{id}/...` 风格一致，用 `/kanban/...` 命名空间避免与既有 `TodoItem` 或其他资源冲突：

| 方法 | 路径 | operationId（建议） | 请求 / 参数 | 成功响应 | 关键错误码 |
| --- | --- | --- | --- | --- | --- |
| GET | `/api/v1/workspaces/{id}/kanban/boards` | `listKanbanBoards` | query：`includeArchived` bool（默认 false）、`cursor`、`limit`（默认 50，max 200，复用既有 `Limit`/`Cursor` 参数组件） | `200` `KanbanBoardList { items: [KanbanBoard], nextCursor?: string }`（固定 `created_ms ASC, id ASC` keyset） | `400 invalid_params`（cursor 非法走既有 `invalidCursor()`）、`404 workspace_not_found` |
| POST | `/api/v1/workspaces/{id}/kanban/boards` | `createKanbanBoard` | body：`{ name }` | `201` `KanbanBoard` | `400 invalid_params`、`404 workspace_not_found`、`409 workspace_managed`（loose task） |
| GET | `/api/v1/workspaces/{id}/kanban/boards/{boardID}` | `getKanbanBoard` | path `{id}`, `{boardID}` | `200` `KanbanBoardDetail { board: KanbanBoard, cards: [KanbanCard] }` | `404 kanban_board_not_found`（含跨 workspace 访问） |
| PATCH | `/api/v1/workspaces/{id}/kanban/boards/{boardID}` | `updateKanbanBoard` | body：`{ baseRevision, name?, archived? }`（至少提供 `name` 或 `archived` 之一，否则 `400`） | `200` `KanbanBoard` | `400 invalid_params`、`404 kanban_board_not_found`、`409 kanban_board_conflict`、`409 kanban_board_archived`（归档态改名且未同时解归档） |
| DELETE | `/api/v1/workspaces/{id}/kanban/boards/{boardID}` | `deleteKanbanBoard` | path | `204` 空 body | `404 kanban_board_not_found` |
| POST | `/api/v1/workspaces/{id}/kanban/boards/{boardID}/cards` | `createKanbanCard` | body：`{ status, title, notes? }` | `201` `KanbanCardMutationResponse`（卡片已插到该列顶部） | `400 invalid_params`、`404 kanban_board_not_found`、`409 kanban_board_archived` |
| PATCH | `/api/v1/workspaces/{id}/kanban/boards/{boardID}/cards/{cardID}` | `updateKanbanCard` | body：`{ baseRevision, title?, notes?, status? }`（至少一个可变字段） | `200` `KanbanCardMutationResponse` | `400 invalid_params`、`404 kanban_card_not_found`、`409 kanban_card_conflict`、`409 kanban_board_archived` |
| POST | `/api/v1/workspaces/{id}/kanban/boards/{boardID}/cards/{cardID}/move` | `moveKanbanCard` | body：`{ baseCardsRevision, status, beforeCardID? }` | `200` `KanbanCardMutationResponse` | `400 invalid_params`、`404 kanban_card_not_found`、`409 kanban_order_conflict`、`409 kanban_board_archived` |
| DELETE | `/api/v1/workspaces/{id}/kanban/boards/{boardID}/cards/{cardID}` | `deleteKanbanCard` | query：`baseRevision`（int64，required，不用 DELETE body 以兼容代理） | `204` 空 body | `400 invalid_params`、`404 kanban_card_not_found`、`409 kanban_card_conflict`、`409 kanban_board_archived` |
| GET | `/api/v1/workspaces/{id}/kanban/cards/search` | `searchKanbanCards` | query：`q`（必填）、`includeArchived`（默认 false）、`cursor`、`limit`（默认 50，max 200） | `200` `KanbanCardSearchResponse { items: [KanbanCardSearchHit], nextCursor?: string }` | `400 invalid_params`、`404 workspace_not_found` |

三种卡片写响应统一契约（写入 `api/openapi.yaml`）：

1. **统一响应结构 `KanbanCardMutationResponse`**：POST 新建卡返回 `201`、PATCH 编辑卡与 `/move` 返回 `200`，body 都是 `{ card: KanbanCard, cardsRevision: integer }`。客户端一次拿全最新卡片与最新集合排序版本（`status` 改变时 `cardsRevision` 已递增），无需再补一次 `GET` 同步本地乐观模型。
2. **PATCH card 状态变更顺序语义**：在同一 `BEGIN IMMEDIATE` 事务里校验 `card.revision == baseRevision`（及看板未归档）；若 `status` 有传且与当前不同，把卡片移到新状态列**末尾**（目标列排除自身后的最后一张卡的 `position` 作为 `a`，`b = nil` 生成 key），并更新 `title`/`notes` 中实际变化的字段；一次性递增 `card.revision` 一次、递增一次 `boards.cards_revision`，提交后只发**一次** `kanban.changed`。若无任何字段实际变化，直接返回当前状态且不增版本、不发事件。
3. **DELETE card 并发保护**：`DELETE` 不带 body，使用 query `baseRevision`（int64 required，ogen 生成 query 参数）做 CAS；不匹配返回 `409 kanban_card_conflict`。删除成功后递增一次 `boards.cards_revision`。同时让重复删除（先成功 204、客户端重试/另一标签再删返回 404）在 UI 层按幂等成功收敛，不弹错误。

路径参数命名跟随现有 workspace 子资源约定 `{id}`、`{boardID}`、`{cardID}`（参考 `/workspaces/{id}/ptys/{ptyID}`）。

### 9.2 跨归属隔离与错误码

- 所有 `{boardID}` 必须先匹配 `kanban_boards.workspace_id == path id`；所有 `{cardID}` 必须匹配 `card.board_id == path boardID`（且 board 属于 path workspace）。任一不匹配统一返回 `404`，**绝不返回 403 或泄露另一个项目的看板/卡片存在性**。
- `api/openapi.yaml` 在相应响应 description 里列出稳定错误 code 字符串：`invalid_params`、`workspace_not_found`、`workspace_managed`、`kanban_board_not_found`、`kanban_card_not_found`、`kanban_board_conflict`、`kanban_card_conflict`、`kanban_order_conflict`、`kanban_board_archived`。
- 统一错误 envelope 沿用 `ErrorBody`（`type` / `code` / `message` / `status`），不新造错误格式。

### 9.3 搜索语义与分页

- 作用域：`path id` 对应 workspace 下的所有看板；`includeArchived=false` 时只查 `archived_at IS NULL` 的看板，`true` 时两者都查。
- `q`：trim 后长度 `1..200` rune（OpenAPI `minLength: 1, maxLength: 200` schema 超限返回 `400 invalid_body`；trim 后为空白或超 rune 数上限的领域校验返回 `400 invalid_params`）。
- 匹配与大小写：对 `title` 和 `notes` 做**子串匹配，Unicode 大小写不敏感**（在 Go 里用 `strings.ToLower` / `strings.Contains(strings.ToLower(...), strings.ToLower(q))`，不依赖 SQLite `LIKE` 仅 ASCII 折叠的局限）。
  - 为避免全表无界扫描：SQL 查询先用 workspace 与 `includeArchived` 过滤 + boardID 关联，候选规模受单项目看板卡片总量约束（这是项目级个人/小团队看板，非百万行日志表）；若用 SQL `LIKE` 预过滤，`notes` 中的 `%`、`_`、`\` 必须 ESCAPE，或更简单地对 `title LIKE`（escaping 后）/候选行在 Go 侧做精确 `strings.ToLower` 复核，保证 `%` 等用户输入被当作普通字符而非通配符。测试必须包含搜索字面量 `%` 和 `_` 只命中真实含该字符的卡片。
- 排序与排名（确定性、可游标分页）：
  - `rank = 0`：`strings.EqualFold(title, q)`（完全相等，忽略大小写）。
  - `rank = 1`：`strings.HasPrefix(strings.ToLower(title), lowerQ)`（标题前缀）。
  - `rank = 2`：标题子串命中但非前缀。
  - `rank = 3`：仅 `notes` 命中（若标题和备注都命中则取更靠前的 0/1/2）。
  - 同 rank 内按 `card.updated_ms DESC, card.id DESC` 排。
  - 游标编码最后一项的 `(rank, updated_ms, id)` 及查询指纹（`sha256(q + "\x00" + strconv.FormatBool(includeArchived))` 前 8 字节即可），base64 raw URL 编码；下一页带不同 `q`/`includeArchived` 或篡改 cursor 时返回 `invalidCursor()`（既有 `400 invalid_params`）。
- `KanbanCardSearchHit` schema 字段：`card: KanbanCard` + `boardName: string` + `boardArchivedAt?: integer(int64)`（若 `card` 里冗余带 `workspaceID` 可选；为简洁本规格让 `KanbanCard` 含 `boardID` 即可，`boardName`/`boardArchivedAt` 放在 hit 外层供列表行直接渲染，避免 N+1 请求看板名）。

### 9.4 ID、Schema 与生成代码注意点

- 时间字段命名与现有 `Workspace`（`api/openapi.yaml:4888` 用 `created`）和 `Automation`（`created` / `updated`）一致：
  - `KanbanBoard` JSON 字段：`id`, `workspaceID`, `name`, `archivedAt`（optional int64，absent 表示未归档，不与 `0` 混用），`revision`, `cardsRevision`, `created`, `updated`（均为 Unix 毫秒 int64，对应 SQL `created_ms`/`updated_ms`）。
  - `KanbanCard` JSON 字段：`id`, `boardID`, `status`, `title`, `notes`, `position`, `revision`, `created`, `updated`（Unix 毫秒 int64）。
- 请求里的 `beforeCardID`、`notes`、`name`、`archived`、`status`、`title` 等 optional 字段按 ogen 的 `Opt...` / `OptNil...` 规则生成；`status` 用命名枚举类型 `KanbanCardStatus`（`protocol` 生成），不在各 handler 里散落裸字符串。
- `protocol/ids.go` 的 `idPrefixes` 决定 `prefixedIDPattern`，必须同时把 `kbd_`、`kdc_` 加进 `idPrefixes` 并同步 `api/openapi.yaml` 的 `ID` pattern（写测试断言 OpenAPI pattern 与 `NewID`/`ParseID` 行为一致，防止生成 ID 被 HTTP 参数校验 400 拒绝——这是最容易漏的坑之一）。
  - 同时检查 `protocol` 的手写 `ParseID` / 校验函数（`ids.go` 中用 `idPrefixes` 的都自动覆盖；若有手写 switch 校验类型，逐一补齐并在测试覆盖）。

### 9.5 实时同步：瞬态事件 + `KanbanStamp` + `FetchGate`

严格遵循 ADR-0026 与 `automations.changed` 的成熟模式（仓库硬约束：服务端设置类/列表类页面不能只靠一次 `Tried` 标记）：

1. **新事件类型**（写在手写 `protocol/event.go`，不是 ogen 生成文件）：
   - `const EventKanbanChanged = "kanban.changed"`，`EventVersion1` 加入 `latestVersions` 与 `DecodeEventData` switch。
   - `type KanbanChangedData struct { BoardID string `json:"boardID,omitempty"` }`（`omitempty` 便于将来无特定 board 的全量失效；实现 `eventData()`），补 `protocol/event_test.go` 编解码往返测试和 fuzz 已知类型列表（若 `event_fuzz_test.go` 有枚举列表则同步加）。
2. **发布时机与 envelope**：
   - 只在 `state.Store` 写事务**成功提交之后**发布（若走 `Store.write` 的 `pending` 机制由框架 post-commit 发布，或在 handler 里 `err == nil` 后调用 `h.publishWorkspace` / `h.publish`——与 `workspace.go` 的 `publishWorkspace` 一致）。
   - envelope：`sessionID = ""`，**`workspaceID = 该看板所属 workspace ID`**，`version = EventVersion1`。绝不伪造一个 sessionID，否则会话订阅者会收到无关会话事件。
   - 使用**瞬态事件**（`PublishTransient`），不写会话 durable log、不可回放、不产生 transcript 气泡。注意 `broker` 订阅队列满（`SubscriberQueue` 满）时会按既有策略断开慢订阅者，重连后由 `bumpAllSettingsStampsLocked` 兜底重取，因此瞬态事件允许丢、重连一定补刷。
3. **`clientcore` 改动**（`internal/clientcore/server.go`、`reduce.go` 等）：
   - `ServerCore` 新增 `kanbanStamp uint64` 与 `func (s *ServerCore) KanbanStamp() uint64`。
   - `applyDeliveredEvent` 在处理 sessionID 判空**之前**把 `protocol.EventKanbanChanged` 加进无 session 的服务器/域事件分支（可放进 `applyServerEventLocked` 的 switch，但要同时确认 envelope 携带 workspaceID 的事件不会被 `reduce.go` 前段过滤丢掉——`EventWorkspaceUpdated` 等在前面的 switch 里单独处理，所以把 `EventKanbanChanged` 与 `workspaceStamp` 类似放到 `applyDeliveredEvent` 的显式 `case protocol.EventKanbanChanged:` 分支最稳）：锁内 `s.kanbanStamp++`（无需区分 workspace，与 `AutomationsStamp` 同粒度；只有打开的看板视图会重取，开销极小），解锁后 `s.core.changed()`。
   - 在 `bumpAllSettingsStampsLocked()` 里同时 `s.kanbanStamp++`，保证 feed 重连、`server.restarted`、漏帧后自动补刷。
   - `clientcore/kanban.go` 提供领域别名/输入结构与 `ServerCore` 方法（参考 `clientcore/automation.go` 模式），内部委托给 `s.Connection()` 的 `clientkit` 方法。类型通过 `type KanbanBoard = protocol.KanbanBoard` 或 clientcore 自有结构 re-export，**保证 `internal/ui` 与 `internal/mobileui` 不直接 import `protocol`**（depguard 强制方向 UI → clientcore → protocol）。
4. **`clientkit` 改动**：新增 `internal/clientkit/kanban.go`，在 `*Connection` 上实现 `ListKanbanBoards`、`CreateKanbanBoard`、`GetKanbanBoard`、`UpdateKanbanBoard`、`DeleteKanbanBoard`、`CreateKanbanCard`、`UpdateKanbanCard`、`MoveKanbanCard`、`DeleteKanbanCard`、`SearchKanbanCards` 共 10 个方法，封装生成的 `protocol.Client` 调用、ID 解析和 `Opt` 参数构造，沿用现有 timeout/cancellation/transport 行为（走既有连接 transport，SSE/Bearer 连接复用同一套认证，Bearer 永不写入日志）。
5. **UI 层拉取与合并规则**（两端各自 controller 复用共享纯状态归并函数）：
   - 看板选择器/列表：缓存 `(workspaceID, includeArchived)` 对应结果与 `FetchGate` 状态，比较上次完成时的 `KanbanStamp()`，stamp 变了且页面活跃时静默重取；`Reset` 时清空 gate（如切 server / 断线重连）。分页游标只在非 stamp 刷新（用户点 `Load more`）时续用；stamp 触发的静默刷新重取已加载页或回到第一页并重置游标（若用户已展开很多页，逐页重拉已加载页数或至少拉前 N 页保持已展开项不消失——规定重拉 `max(50, 已加载条数)` 对应页数或按 cursor 顺序重拉直到覆盖已加载条数，简单做法为循环拉已加载页数次，一般只有 1 页）。
   - 当前打开的看板详情：维护 `(workspaceID, boardID)` 的本地看板模型 + `FetchGate`（key 包含 `boardID`，避免切看板时旧 board 请求污染新 board——`FetchGate` 按 key 区分或切 board 时 `Reset`）。`KanbanStamp()` 变化且看板标签处于打开状态时静默重取 `GetKanbanBoard`。
   - **不覆盖未保存草稿**：重取只更新服务端 canonical board/cards 列表与 `cardsRevision`；编辑对话框里的 `title`/`notes` 草稿存于独立 draft 结构，绝不用重取结果覆盖正在输入的字段。若重取发现正在编辑的卡 `revision` 已大于表单打开时的 `baseRevision`，表单顶部就地显示一行短状态 `已在其他端更新` / `Updated elsewhere`（并允许用户选择「载入最新」按钮放弃草稿重载；保存时仍会被服务端 CAS 正确拒绝 409，绝不悄悄覆盖别人修改）。
   - 本地有 `pendingMove` 时：详情重取返回后，把仍在 `pendingMove` 的本地拖拽按「待提交目标」重新叠加上去（或若对应请求已返回则以最新服务端响应为准），避免外部 SSE 早到把刚松手的卡片瞬态弹回原位再跳过去（视觉闪烁）。`kanban.changed` 来自自己的写提交时，若本地状态已经等于返回的 canonical 状态，重取结果幂等不改变顺序、不触发卡片重播进场动画（卡片 key 稳定为 card ID）。
   - 离线/重连期间：读已缓存的看板/卡片（离线提示条由既有非阻塞连接 banner 承担，SHELL-02）；写操作（新建/编辑/移动/删除/归档）允许乐观尝试并在网络失败时按 §6.3/§11 回滚或提示短错，UI 线程永不做同步网络 IO。

### 9.6 SDK 与 capability

- `protocol/version.go` 增加 `CapabilityKanban = "kanban"`，在 daemon `/meta` capability 汇总处登记，并由 `clientkit` / `clientcore` 能力判断方法暴露（`SupportsKanban()` 或现有 `HasCapability` 机制，实现时核对 `CapabilityProjectRoots` 的现有读取路径）。旧 server 未声明该 capability 时，两端 launcher **不显示** Kanban 工具项（IA-08），SDK 方法可正常返回服务端 404/能力错误，不 panic。
- `sdk/kanban.go`：在公开 `sdk.Client` 上补齐与上面 10 个端点对应的 Go 方法（如 `CreateKanbanBoard`、`ListKanbanBoards`、`GetKanbanBoard`、`UpdateKanbanBoard`、`DeleteKanbanBoard`、`CreateKanbanCard`、`UpdateKanbanCard`、`MoveKanbanCard`、`DeleteKanbanCard`、`SearchKanbanCards`），签名风格对齐 `sdk/resources.go`（显式 `ctx`、options struct、返回 `protocol` wire struct 指针或 sdk alias，与现有 `CreateWorkspaceWith` 一致），供嵌入式与外部 Go 调用方使用。`sdk` 只走公开 HTTP API，不 import `internal/daemon` 或 `internal/state`（depguard）。

### 9.7 认证、授权与安全边界

- 端点全部走既有 `auth.LocalToken.Middleware`：必须 `Authorization: Bearer`（本地 token 或已配对 device token），携带 `Origin` 的请求照旧 `403 forbidden_origin`；与 workspaces/automations 一样，**不引入新的 per-user ACL**（任何已配对设备可管理所有项目的看板）。
- **不调用 `internal/permission` 工具权限门**：permission gate 约束的是模型工具动作，看板 HTTP CRUD 是用户客户端操作；但反过来也不能因为看板绕过了 permission gate 就允许模型通过其他工具间接改看板——模型本来就不持有 Bearer token（凭证不进模型上下文与 child env），且本版不向模型暴露任何看板工具。
- 路径与文件系统零接触：看板 API 不读、不写、不 stat 任何项目目录或 `root` 参数，因此 0-root、缺失 root、worktree 删除都不影响看板，也没有 pathjail 绕过面。
- 日志与遥测：handler 用 `slog` 包装错误 `fmt.Errorf("...: %w", err)`，日志字段只记 `workspace_id`、`board_id`、`card_id`、状态码与内部错误；**不把卡片 `title`/`notes` 写进 info 日志或 telemetry span attribute**（遵守 telemetry label/attribute allowlist 原则，标题备注属于用户内容）。不把任何内容写进 `message.created`（项目硬约束与记忆规则一致）。
- 归档与搜索都不涉及凭据表，不触碰 `credentials`。

---

## 10. 文案与国际化（i18n）

所有用户可见字符串必须走 `msg()`（`internal/clienttext`），同时加入 `locales/en.json` 与 `locales/zh-Hans.json`，并通过 `make test-i18n`。键名集中在 `kanban.*` 前缀下；遵循 CPY-02（按钮动词+对象）、CPY-03（句子大小写、无感叹号）、CPY-04（错误一行短语，不带「请稍后重试」教学句）、CPY-07（无常驻说明段落）。

| Key（建议，允许微调前缀一致性） | `en` | `zh-Hans` |
| --- | --- | --- |
| `sidepane.kanban` | `Kanban` | `看板` |
| `kanban.selectBoard` | `Select board` | `选择看板` |
| `kanban.boardPickerA11y` | `Board: {name}` | `看板：{name}` |
| `kanban.filter` | `Filter boards` | `筛选看板` |
| `kanban.showArchived` | `Show archived` | `显示已归档` |
| `kanban.archivedBadge` | `Archived` | `已归档` |
| `kanban.newBoard` | `New board` | `新建看板` |
| `kanban.createBoard` | `Create board` | `创建看板` |
| `kanban.renameBoard` | `Rename board` | `重命名看板` |
| `kanban.archiveBoard` | `Archive board` | `归档看板` |
| `kanban.unarchiveBoard` | `Unarchive board` | `取消归档` |
| `kanban.deleteBoard` | `Delete board` | `删除看板` |
| `kanban.boardActions` | `Board actions` | `看板操作` |
| `kanban.boardNameLabel` | `Name` | `名称` |
| `kanban.boardNamePlaceholder` | `Board name` | `看板名称` |
| `kanban.noBoards` | `No boards` | `暂无看板` |
| `kanban.columnTodo` | `Todo` | `待办` |
| `kanban.columnDoing` | `Doing` | `进行中` |
| `kanban.columnDone` | `Done` | `已完成` |
| `kanban.noCards` | `No cards` | `暂无卡片` |
| `kanban.addCard` | `Add card` | `添加卡片` |
| `kanban.editCard` | `Edit card` | `编辑卡片` |
| `kanban.viewCard` | `View card` | `查看卡片` |
| `kanban.cardTitleLabel` | `Title` | `标题` |
| `kanban.cardNotesLabel` | `Notes` | `备注` |
| `kanban.cardStatusLabel` | `Status` | `状态` |
| `kanban.cardTitlePlaceholder` | `Card title` | `卡片标题` |
| `kanban.deleteCard` | `Delete card` | `删除卡片` |
| `kanban.moveTo` | `Move to {status}` | `移到{status}` |
| `kanban.searchCards` | `Search cards` | `搜索卡片` |
| `kanban.noSearchResults` | `No matching cards` | `无匹配卡片` |
| `kanban.loadMore` | `Load more` | `加载更多` |
| `kanban.cardDeletedToast` | `Card deleted` | `卡片已删除` |
| `kanban.boardDeletedToast` | `Board deleted` | `看板已删除` |
| `kanban.moveConflictToast` | `Card position changed` | `卡片位置已变化` |
| `kanban.mutationFailed` | `Change not saved` | `修改未保存` |
| `kanban.boardArchivedToast` | `Board is archived` | `看板已归档` |
| `kanban.updatedElsewhere` | `Updated on another client` | `已在其他端更新` |
| `kanban.loadLatest` | `Load latest` | `载入最新` |
| `kanban.retry` | `Retry` | `重试` |
| `kanban.nameRequired` | `Enter a name` | `请输入名称` |
| `kanban.titleRequired` | `Enter a title` | `请输入标题` |
按钮里的取消/关闭直接复用 `locales` 中已有的 Cancel / Close key（实现时先查现有 key 名），不重复新增 `kanban.close`。

删除确认句子因为包含对象名与数量，用完整模板 key（不把句子拆碎片拼接，CPY-06）：如 `kanban.deleteBoardConfirmTitle` / `kanban.deleteBoardConfirmBody`（en `Delete board “{name}”?` + `All of its cards will be permanently deleted and cannot be recovered.` / zh `删除看板“{name}”？` + `其中的所有卡片将被永久删除，无法恢复。`），以及 `kanban.deleteCardConfirmTitle` / `kanban.deleteCardConfirmBody`（en `Delete card “{title}”?` + `This cannot be undone.` / zh `删除卡片“{title}”？` + `此操作无法撤销。`）。所有占位符遵循仓库 `{name}` 小写花括号格式（参数 map key 如 `{"name": ...}`），时间字段名对齐 `Workspace`/`Automation` 用 `created`/`updated`。编辑/详情浮层关闭按钮直接复用全局已有 `Cancel` / `Close` locale key（实现时先查 `locales/en.json` 复用，避免重复键）。

---

## 11. 异步状态矩阵（DESIGN §6 / STA-01）

| 状态 | 看板列表 / 看板标签行为 | 禁止 |
| --- | --- | --- |
| 初次加载 | 立即渲染 40/44 工具栏骨架与三栏等宽骨架列；超过 `300 ms` 未完成才显示骨架块（与最终列/卡片尺寸一致，PERF-04、STA-02） | 全屏居中转圈、闪白屏 |
| 无看板 | §5.5 无看板空态，`New board` 主按钮；有归档且过滤关时另有 `Show archived` 次级按钮 | 只有插画或一片空白 |
| 空看板 / 空列 | 三栏始终在；空列一行 muted `No cards` + 列头 `+`；列体空白可接收 drop | 把三列换成一个不可拖拽的大空页 |
| 搜索中 / 无结果 | 旧结果在防抖/请求期间可保留并弱化或换同尺寸骨架（不闪空列表抖动）；无结果显示一行 `No matching cards` | 每次按键全列表闪烁清空 |
| 离线 / feed 断开 | 顶部/全局既有非阻塞连接 banner 提示重连中；保留内存里已读看板和卡片可读；搜索/保存失败回滚或一行短错 | 整屏错误页、把旧数据冒充刚同步的最新数据 |
| 版本冲突（409 board/card/order） | 拖拽：回滚乐观位置 + 强制重取 + 短 toast；表单：保留草稿、就地显示 `Updated on another client` + `Load latest` 按钮 | 静默吞掉冲突、用旧表单无提示覆盖别人修改、覆盖用户正在输入的文字 |
| 看板在他人端被归档 | 非编辑中：原地切只读归档视图；编辑中：保留草稿，保存被拒时提示 `Board is archived`，提供取消/关闭或先解归档入口 | 直接销毁用户已写的备注草稿 |
| 看板在他人端被删除 | 当前正看该看板：自动切到当前过滤下第一个可用看板（或空看板态）并短 toast `Board deleted` | 卡在空白标签无限重试 404 |
| 网络/服务错误 | 一行短语说清失败（如 `Change not saved`）+ 就地 `Retry`（加载失败时）或回滚（乐观拖拽/保存时） | `Something went wrong`、按钮下方多句教程（CPY-04/07） |
| 200% 字号 / ReduceMotion / 高对比 | 工具栏选择器文本截断不遮按钮；卡片备注截断或增高由内容容器承载（卡片列表垂直滚动）；高亮静态 `SurfacePressed` 无闪烁；对比度过 WCAG 表 | 字号放大后按钮重叠或主操作消失（A11Y-06） |
| 长内容 / 超 200 卡 | 标题与备注各自最多 2 行省略；横向列滚动；单列卡片数 >200 时采用懒构建/窗口化（优先验证 MyGo `ui.List` 动态行高或按可见范围懒构建方案，确保与 `.Drag` 和 `PointerPosition` 兼容，若 `List` 与跨列拖拽冲突则采用带窗口裁剪的 Column 或分页「加载更多」保持 DOM 有界并满足 PERF-02 精神） | 一次无界创建几千卡片节点卡死 UI 帧 |

---

## 12. 可访问性、触控与性能验收线

- **A11Y-01 全键盘可达**：Tab 顺序：看板选择器 → 过滤钮 → 搜索钮 → 看板操作钮（无当前看板则跳过）→ 各列 `+` → 各列卡片（按列顺序）。卡片聚焦后 `Enter` 打开编辑浮层、`Shift+F10` 打开快捷菜单，通过菜单方向键 `Enter` 完成跨列 `Move to ...`，或在编辑浮层里聚焦 `Status` 下拉框触发器后用方向键展开/移动高亮、`Enter` 选择、`Save` 提交；所有浮层 `Esc` 关闭且焦点回到触发器。
- **A11Y-03 命中盒**：桌面 ≥28×28；手机/平板 touch 外层 ≥44×44。拖拽不要求成为唯一操作路径（键盘菜单/快捷键等价覆盖）。
- **A11Y-05 不只靠颜色**：三栏状态由栏标题文字和所在栏位置共同表达；搜索结果同时显示状态文字 chip；已归档同时有 `已归档` 文字徽标；高亮来自用户主动点击搜索结果并伴随焦点移动。
- **PERF-01 / PERF-03**：所有卡片与列容器以稳定 `Key(card.ID)` / `Key(boardID)` 构建；SSE 失效重取时若卡片集合和顺序未变不得重建整个视图树或重播动画；UI 线程只做内存归并，网络与 SQLite 全在后台 goroutine/handler 池。
- **手机横滚与 LAY-07**：LAY-07 禁止「页面横向滚动和嵌套滚动」。手机 sheet 页面本身严格单列不横滚、无横向溢出；三栏横向 `ui.Scroll` 是看板主体内部的列浏览容器（与 ZCode `ArtifactBoard` 列容器自带 `overflow-x-auto` 同理，类似表格/宽代码块内部横滚），列容器高度方向由 sheet 内单列外层或面板内固定区域承载，避免垂直方向双嵌套滚动手势争抢（touch 卡片长按拖拽走 MyGo `longPress` 路径，普通上下滑优先滚当前列的垂直 `Scroll`）。

---

## 13. 验收标准（Given / When / Then）与测试计划

测试规范：优先外部 `_test` 包、`t.Parallel()`、描述性测试名并在注释写明保护的不变量；只有需要未导出状态才用 `_internal_test.go`（并注意 `t.Parallel()` 与全局 NumGoroutine 断言互斥）。夹具必须模拟服务端真实 JSON/wire 字段（特别是 `position` 服务端 fractional key、`cardsRevision`、`archivedAt` 可选字段），不能手写理想化结构掩盖服务端缺陷。凡 `daemon.Start` / `server.Start` 测试必须将 `ConfigHome`（必要时 `Home`）指向 `t.TempDir()`。测试 helper 子进程设 `GORACE=atexit_sleep_ms=0`（若新增子进程 helper）。

### 13.1 State / 迁移 / 并发（`internal/state`）

1. **迁移与备份**：新库直接到 schema 41；预置 schema 40 数据库升级后原 workspace/session 数据完整、触发 pre-migration backup；`0041` 表为 `STRICT`。
2. **项目级联与解耦**：同一项目建 2 个同名看板（允许成功且 ID 不同）；`DeleteWorkspace` 后两表计数为 0；修改 roots、切换 primary、relocate `root` 后看板和卡片原样保留且 `WorkspaceID` 不变。
3. **Loose task 与列表过滤**：loose workspace 建看板返回 `workspace_managed` 冲突；`includeArchived=false` 不返回归档看板，`true` 返回全部；游标翻页无重复无遗漏（含同 `created_ms` 不同 `id` 的并列分页测试）。
4. **CAS 与字段规则**：空白/超长 name/title/notes 拒绝且不改库；no-op rename/重复 archive 不增版本；归档后改卡片任何操作返回 `kanban_board_archived`；归档态改名被拒、同请求解归档+改名成功；重名允许。
5. **Fractional rank 性质测试**：至少 10,000 次随机位置插入（含首、尾、相邻前缀极近键）后，`ORDER BY position COLLATE BINARY, id` 严格等于期望顺序且所有 position 互不相同。
6. **并发 move 冲突**：两个并发请求携带同一个 `baseCardsRevision` 把两张不同卡插到同一锚点前——在 `BEGIN IMMEDIATE` 串行化下第一个成功、第二个 `409 kanban_order_conflict`；刷新 `cardsRevision` 后重试成功且顺序确定。纯改卡片备注不增 `cards_revision`（正在进行的拖拽不因别人改备注而冲突）。no-op move 不增 `cardsRevision`/`revision`。
7. **编辑表单 status+文本原子更新**：PATCH 同时改 `status` 与 `title` 时同事务完成、只增一次 `card.revision` 与一次 `cards_revision`，失败（如 title 非法或冲突）时两者都不改。

### 13.2 HTTP / Daemon（`internal/daemon`）

8. **OpenAPI 与生成一致性**：`make gen` 后无未提交漂移；`kbd_`/`kdc_` 生成的 ID 通过 HTTP path 参数 schema 校验（防止 OpenAPI `ID` 正则漏前缀）。
9. **跨 workspace / 跨 board 404**：用 ws1 的 `boardID` 访问 `/workspaces/{ws2}/kanban/...`、或把 ws2 boardB 的卡 `cardID` 放到 boardA 路径下，GET/PATCH/DELETE/move 全部 `404` 对应 code，数据库不变。
10. **错误码精确断言**：`baseRevision` 过期分别返回 `409 kanban_board_conflict` / `kanban_card_conflict`；过期 `beforeCardID`（已删除或属于另一列）返回 `409 kanban_order_conflict`；归档看板写卡返回 `409 kanban_board_archived`；loose workspace POST board 返回 `409 workspace_managed`；非法 `cursor` 返回 `400 invalid_params`。
11. **提交后才发事件**：订阅 SSE `/api/v1/events`（或 broker SubscribeAll），断言每次有效写只收到 `kanban.changed`（envelope `WorkspaceID` 正确、`SessionID` 为空、`BoardID` 正确），失败校验/409 冲突不发布事件，数据库回滚不发布事件；断线重连由 `KanbanStamp` bump 补刷。
12. **认证与 Origin**：无 Bearer → `401`；带 `Origin` header → `403 forbidden_origin`；合法 local token 与 paired device token → 成功。
13. **搜索正确性**：构造多看板、多状态、含中英文大小写（如 `Fix BUG` 与 `fix bug`）、`%`、`_` 字面量、已归档看板的数据：验证 title 命中与 notes 命中、rank 0<1<2<3 顺序、`updated_ms DESC, id DESC` tie-break、`includeArchived` 过滤、命中行带正确 `boardName`/`boardArchivedAt`、游标翻页与换 `q` 使用旧游标报 `400`。
14. **Agent 工具零泄漏**：断言内置工具注册表、`/tools` 或 tool definitions（按现有测试入口）不包含任何 kanban 工具；看板写操作不产生 `message.created` 事件。

### 13.3 Protocol / clientcore / clientkit / sdk

15. `EventKanbanChanged` JSON 编解码往返与 `DecodeEventData` v1 测试通过；`event_fuzz_test.go` 若枚举类型同步覆盖。
16. `KanbanStamp` 在收到 `kanban.changed` 后 `+1` 且触发 `changed`；无 `SessionID` 的 `kanban.changed` 不会被 reduce 提前丢弃；模拟 feed 重连后 `KanbanStamp` 增加；普通流式 `message.delta` **不**增加 `KanbanStamp`。
17. `clientcore` 的 10 个封装方法、`clientkit` 方法与 `sdk` 方法用 fake transport / httptest server 验证路径、query（含 `includeArchived=false` 显式传参）、body、204 处理与错误 code 透传；`go test ./internal/designlint` / depguard `make lint` 证明 UI 无 `protocol` 直接 import。
18. 无 `kanban` capability 的 `/meta` 响应下，launcher 工具列表不含 Kanban；有 capability 时包含。

### 13.4 共享组件与两端 UI 行为（`ui.Tester` 行为断言 + 渲染像素验证）

测试断言行为与像素数值，不只断言「组件存在」；点击下拉选择器用稳定 accessible-label 前缀（如 `Board: `），不把默认看板名硬编码进点击查找条件。

19. **启动页与标签单例**：桌面与移动分别构建带非 loose workspace 的界面，点击 `pane-tool-kanban` → 面板打开且新增 `kanban` 标签、激活；再次从 launcher（先切回 launcher tab）点击 → 标签总数不增加、仍激活原看板标签；关闭标签后回到相邻标签或 launcher；切换 workspace 再切回标签集恢复；标题/图标为 `看板`/`Kanban` 与 `SquareKanban`。无活动会话时入口仍在，Review 不在时看板也在。
20. **新建看板流程**：从空态或选择器底部 `New board` 打开对话框/sheet，输入 `2026 十二月` 创建 → 列表出现该名称、无「版本」徽标或版本字段；再建同名 `2026 十二月` 成功且出现两行。
21. **真实拖拽手势（鼠标）**：按 MyGo `dragdrop_test.go` 模式用 `tt.Press` → 多步 `tt.Move` → `tt.Release`（不能只直接调回调函数）：
    - 移动 2 DIP 松手：触发点击打开编辑，不发 `/move`。
    - 拖到另一张卡上半部：插入其前；下半部：插入其后；同一列内改变顺序；跨到 `doing` 列卡片之间：同时改 `status` 和位置。
    - 拖到空列底部空白：状态变为目标列且位于该列卡片末尾（对已有卡的空区追加到末尾，空列 index 0）。
    - 拖拽过程中目标卡边缘出现指示像素（在插入线位置采样 `t.Accent`），松手后指示线消失且卡片高度未被占位块改变。
    - `Esc` 在 move 中途取消：`/move` 调用数为 0，卡片回到原列原位。
22. **触摸长按拖拽与普通滚屏仲裁**：通过 `tt.TouchDown` / `TouchMove`（或 MyGo `FingerDown`/`FingerMove`）与 `Advance` 推进触摸时钟验证：手指按住立即移动超过滚动阈值只滚动列、卡片不换列不发 `/move`；长按达到 `longPressDelay` 后再移动触发拖拽并可放到另一列。已归档看板卡片长按不进入拖拽。
23. **乐观更新、串行合并与 409 回滚**：fake server 延迟响应时松手后第一帧（或 `<100ms`）卡片已在新列；连续快速拖两次同一卡只按顺序提交最终结果；fake server 返回 `409 kanban_order_conflict` 后卡片位置回滚到服务端 canonical 状态并触发重取，显示短 toast 而非长文。
24. **键盘等价改状态与移动**：仅用键盘（`Tab`/`Shift+F10` 方向键 `Enter` 或编辑表单内键盘操作）完成跨列 `Move to ...` 与编辑表单 `Status` 下拉框（方向键展开/移动高亮、`Enter` 选中、`Save` 保存），断言 PATCH `/cards/{id}` 或 `/move` 参数正确；下拉框 `Esc` 关闭不改动草稿状态，界面不出现 `Move up`/`Move down` 按钮。
25. **搜索共享过滤**：看板列表过滤 `includeArchived=false` 时不请求/不显示已归档行；在搜索 sheet 里把 `Show archived` 打开后关闭 sheet，再看列表过滤器开关也是开、选择器里出现已归档看板（共用同一状态）。反向亦成立。搜索请求只在输入停止 200ms 后发出；连续输入 3 次只让最后一次查询的结果落地（模拟前两次慢响应后到）。
26. **命中跳转与 2.2s 高亮像素级恢复**（核心验收）：
    - 构造一张位于 `doing` 栏、在 20 张卡以下的目标卡，所属看板 B2（已归档，`includeArchived=false`）。在搜索面板点击其命中行 → 搜索浮层关闭、仍在同一个看板标签（标签总数不变）、当前显示 B2 且带 `已归档` 徽标、`includeArchived` 仍为 `false`、选择器列表仍不含 B2；目标卡在三栏容器可视区域内（`AccessByRole`/`Find` bounds 非零且与滚动视口相交）、键盘焦点在目标卡。
    - 像素采样：先在普通卡或清除高亮后的同一位置采样得 `plainPixel`，触发跳转后立即渲染采样卡片同相对点得 `highlightPixel`，断言 `highlightPixel != plainPixel` 且背景等于主题 `SurfacePressed`（高对比主题下采样有效位置）；调用 `tt` 时钟 `Advance(KanbanHighlightWindow + 余量)` + 渲染帧后再采**同一点**，断言颜色精确恢复（等于无高亮基线，悬停分支一致）。
    - 连点替换：t=0 点卡片 A，t=1.0s（`Advance(1s)`）点卡片 B → A 立刻恢复普通色、B 高亮；t=2.3s（再 `Advance(1.3s)`，此时距 A 的点击已过去 2.3s）断言 **B 仍然高亮**；再 `Advance(1.0s)` 到 t=3.3s（过 B 自己的 2.2s 窗口）→ B 恢复普通色。
    - 中途手动切到 B1 再切回 B2 → 不残留旧高亮。
    - `ReduceMotion` 开启时高亮依旧静态显示、无闪烁、2.2s 后恢复。
27. **归档只读与解归档**：归档当前看板 → 原地只读、列头无 `+`、拖拽不发请求、菜单显示 `Unarchive board`；点击卡片出只读详情（有完整备注、无 Save）；点击 `Unarchive board` → 恢复编辑能力。编辑表单里模拟 `409 kanban_card_conflict` → 已输入草稿仍在、显示 `Load latest`；模拟删除确认取消 → 原编辑草稿仍在。
28. **状态矩阵与 audit fixtures**：在 `internal/clientui/audit`（或现有 audit fixture 注册处）加入看板代表态 fixture（多卡+长标题+重名+归档徽标+编辑 Modal），让既有的重叠、裁切、命中区、Modal 排他、WCAG 对比度机器检查覆盖新表面；移动 44-DIP 触控底线单独断言。设计规格常量在 `internal/designlint` 有 pinned 规则则同步登记（只在新常量需要机械锁定精确值时钉，不为每页造几何测试）。

### 13.5 真窗口 e2e 与门禁

- 在 `e2e/` 增加一个桌面真窗口 smoke 用例（若现有 harness 的坐标鼠标拖拽稳定，则包含一次跨列拖卡；否则 e2e 覆盖 launcher → 打开看板标签 → 新建看板/卡片 → 搜索命中跳转高亮，把拖拽时序留给 `ui.Tester` 高精度行为测试），遵循 `artemis-e2e-harness` 已知约束（点稳定 `ses-row`/元素 key 而非 group、菜单坐标点击等）。
- 收尾门禁（顺序执行）：
  - 迭代中只跑聚焦测试：`GODEBUG=goindex=0 go test -race -count=1 ./internal/state ./internal/daemon ./protocol ./internal/clientcore ./internal/clientkit ./sdk ./internal/clientui ./internal/ui ./internal/mobileui -run '<Kanban...>'`。
  - 静态检查：`make lint`、`make designlint`、`make test-i18n`、`make snapshot-check`（未改 models.dev 则自然通过）、`make gen` 后 `git diff --exit-code`（确认无漂移）。
  - 交叉编译检查：`make check-cross`（macOS 专属布局/测试断言不可依赖平台字体度量）。
  - **跑 `make check` 前检查系统负载**（超过 30% 先等待降到 30% 以下），高负载多会话并发时用 `make check GOFLAGS=-p=2 TEST_FLAGS="-race -parallel=2" TEST_TIMEOUT=600s` 保住全部测试与 `-race`，绝不删减覆盖来换取速度。后台跑门禁必须把 `> log 2>&1; echo "exit=$?"` 落盘再检查，不能只看管道 `tail` 的退出码。

---

## 14. 评审通过后的实施顺序（高层计划）

1. **契约与 ADR/Glossary/DESIGN**：本文件 Status → `accepted`；补 `GLOSSARY.md` 三条术语与「非 version / 非 Todo list / 非 Release」边界；`DESIGN.md` 增加看板小节（固定三栏、启动页工具项、28/44 触控、静态 2.2s 高亮、归档只读等已拍板规格，防止未来误改）；如需记录架构决策补 `docs/adr/0044-kanban-boards.md`。
2. **Schema 与 protocol 手写部分**：改 `api/openapi.yaml`（tags/schemas/ID regex/10 端点），`make gen`；改 `protocol/ids.go`、`protocol/version.go`、`protocol/event.go` 及手写事件 JSON/fuzz/约定测试。
3. **State 层**：`0041_kanban.sql`、`internal/state/kanban.go`、`kanban_rank.go` 与完整 state 测试（含迁移、级联、CAS、属性测试）。
4. **Daemon HTTP 层**：`internal/daemon/kanban.go` handlers、错误映射、路由注册、`/meta` capability、post-commit `kanban.changed` 发布；daemon 测试。
5. **客户端下层**：`clientkit/kanban.go`、`clientcore/kanban.go` + `KanbanStamp` + reduce/reconnect + `FetchGate` 接法；`sdk/kanban.go`；对应单元测试。
6. **共享 UI**：vendor `square-kanban.svg`（及 `list-filter.svg`）与 license header；`internal/clientui/kanban.go`（常量、纯 view model 归并与乐观排序/reducer、`KanbanBoardView` 三栏与拖拽、`KanbanSearchDialogBody`、看板/卡片表单 body、删除确认 body），纯 reducer 单元测试先行。
7. **两端外壳接线**：`internal/ui/sidepane.go` + `kanban.go`（controller/fetch gate/jump 状态）、`internal/mobileui/panel.go` + `kanban.go`（手机 sheet 与平板右侧栏、touch 密度）；两端 locale 补全；`ui.Tester` 行为与像素测试 + audit fixture。
8. **E2E 与全门禁**：按需补 e2e；跑静态门、`check-cross`、系统负载检查后的 `make check`。全程不 push、不建分支（按项目记忆默认直接本地 main 提交，提交前再问或按用户指令执行——本轮实现后是否提交以用户当时指令为准）。

---

## 15. 已写入本稿的默认值（请评审时重点确认）

下面 8 项在规格正文里已给出确定默认值，不影响你前面已经拍板的 5 大方向；如果有任何一项想改，直接指出编号即可：

1. **新卡插入位置**：新建卡片默认插到目标列**最上方**（立刻可见），而不是底部。
2. **看板列表顺序**：按创建时间稳定升序（`created_ms ASC, id ASC`），拖动卡片不会改变看板在列表中的顺序。
3. **标签标题与单例数量**：每个项目最多一个看板标签（与 Files 单例一致，搜索跳另一块看板时在当前看板标签内切换，不另开新标签）；标签文字固定为 `看板`/`Kanban`，具体看板名显示在栏内工具栏。
4. **归档看板只读**：已归档看板不能直接拖卡或增删改卡，只能查看详情、取消归档或删除看板；搜索命中已归档卡片时会临时把该归档看板打开在标签里（不改你的过滤开关），只读展示并高亮 2.2 秒。
5. **删除看板入口**：除了归档，还在 `...` 菜单提供硬删除看板（带确认、级联删卡、不可恢复）。若你希望只归档、不提供删除看板，可以去掉该项。
6. **窄屏三栏呈现**：桌面与平板可用宽时三列 `Grow(1)` 等分铺满、最小 176 DIP，过窄时横滑；手机 sheet 内每列宽取 `max(176, 内容宽 - 8)`，让右邻列露出约 8 DIP 纯背景提示可横滑查看三栏（不改成 Tab 切栏；相邻列可点卡片不被露边截断）。
7. **输入长度校验上限**：看板名称 120 rune、卡片标题 200 rune、卡片备注 4000 rune（仅入参合法性校验，防止异常超大文本拖垮渲染，不是配额功能）。搜索每页默认 50 条、可 `Load more` 加载全部后续页，不截断总量。
8. **模型/Agent 不参与看板**：v1 不给模型提供看板工具、不把看板注入提示词；只有你（和同一 server 的其他已配对客户端）能改看板。

### 实现对齐说明（2027-01-01，随 accepted 记录）

以下是把规格映射到 Artemis 既有生成与基础设施约定时的确定性对齐，不改变第 1 节任何用户决策：

1. 时间字段名采用现有 `Workspace` / `Automation` 的 `created` / `updated`（Unix ms int64），对应 SQL 列 `created_ms` / `updated_ms`；`archivedAt` 沿用 `endAt` 命名风格，optional int64、absent 表示活跃。
2. POST 新建卡、PATCH 编辑卡、POST `/move` 统一返回 `KanbanCardMutationResponse { card, cardsRevision }`（分别 `201` / `200` / `200`）；`GET /kanban/boards/{boardID}` 返回 `{ board, cards }` 扁平非空数组；DELETE 看板/卡片返回 `204`，DELETE 卡片的 `baseRevision` 走必填 query 参数。
3. 错误码严格遵循 `api/openapi.yaml` 头部约定：JSON body 缺失/畸形/不过 ogen schema（含 `minLength`/`maxLength`/枚举）返回 `400 invalid_body`；path/query 参数不过 schema、trim 后空白等领域校验、非法游标走既有 `invalid_params`（非法游标复用 `invalidCursor()`）；领域冲突与只读归档使用第 9 节列出的 `409 kanban_*` / `409 workspace_managed` / `404` codes。
4. 卡片搜索使用 SQL `lower()` + 转义 `%`/`_`/`\` 的 `LIKE ... ESCAPE '\'` 预过滤和 SQL `CASE` rank 子句（`0` 标题精确忽略 ASCII 大小写、`1` 标题前缀、`2` 标题子串、`3` 仅备注），按 `(rank ASC, updated_ms DESC, id DESC)` 全序 keyset 游标分页（游标绑定 `q`+`includeArchived` 的哈希，换查询参数用旧游标返回 `invalid_params`）。`lower()` 对 ASCII 做大小写折叠，对非 ASCII 保持精确子串匹配（中文完全适用），SQL `LIMIT ≤200` 保证单页返回有界（威胁模型 S10）。
5. 卡片 a11y 角色用 `RoleListItem`（底层仍是 `ButtonBase`，保留点击、`Enter`/`Space` 键盘激活与 `Label(card.Title)`），与同板允许同名卡片的语义一致，避免 `RoleButton` 触发 audit 的重名与横向露边残宽检查；搜索结果行同样用 `RoleListItem`。桌面表单按钮补 `MinHeight(32)` 过 28 命中底线。卡片表面不常驻可点击操作小按钮（避免嵌套按钮剪枝）；触屏卡片左缘另有 `44×44` 纯手势抓握手柄（`AccessHidden`），卡片本体手指滑动滚列、按手柄滑动搬卡（修正 §6.2 原推测的长按起拖：实测 MyGo `touch.go` 的 `overScroller` 会在 `.Drag` 或 `PointerPosition` 设置的 `flagDraggable`/`flagTrackPointer` 上直接把手指滑给拖拽，长按模型只对无 `flagDraggable` 路径成立）。落点 `localY` 改用板级 `IgnoreInput` 探针计算（探针在 `hitChain` 外，卡片无 `flagTrackPointer`）。所有纵向 `ui.Scroll` 外层必须带 `MinHeight(0)` 使内容真正滚动而不是撑高溢出。
6. 触屏手柄为 `AccessHidden` 纯指针抓手；同列排序由拖拽（桌面整卡、触屏手柄）完成，跨列移动用表单 `Status` **下拉框** + Save 一次原子 PATCH（或桌面右键/`Shift+F10` 菜单的 `Move to ...` 项）完成；不提供 `Move up`/`Move down` 按钮（见对齐说明 10），全键盘路径 `Tab`/`Enter`/下拉方向键/`Shift+F10` 菜单与浮层控件完整覆盖，不绑定额外全局修饰键快捷键。
7. 过滤图标钮是直接开关（Label/Tooltip 均为 `Show archived` / `显示已归档`，开启时 `SurfacePressed` 选中底色并立即翻转共享 `includeArchived` 指针），不再多弹一层小 popover；搜索视图里同时渲染 `KanbanArchivedFilterRow` 显式开关行（同一 `*bool`，外层 44×32 / 44×44 `RoleSwitch` 点击区包裹 36×20 纯视觉 `Switch`，保证 44 审计通过且点击一次只翻转一次）。两端通过 build 内 `appliedShowArchived` 差异检测统一响应任一路径的开关变更。
8. 移动端因看板标签本身已在手机的 `MobileSheet` 里（平板在右侧栏），表单/搜索/删除确认采用**看板标签内子视图栈**（顶部 44 高 `Back` 返回行 + 内容区可滚 + 底部固定按钮行），避免在手机 `MobileSheet` 上叠第二个 sheet/modal 引发遮罩、焦点圈与拖拽手势冲突；`panelSheet.OnEscape` 在非 `board` 子视图时先退一层并消费事件。平板和手机共用这一套移动子视图；桌面用窗口根部 `clientui.Modal`。`panelLauncherView` 在移动端本来就是自绘 44 高整行工具列表（非 `PaneLauncher` 方格），移动端「看板」按同文件既有样式作为第三行 `panel-launch-kanban` 加入，桌面用 `PaneLauncher` 的 `pane-tool-kanban`。
9. 无可见看板且 `includeArchived=false` 的空态在两个外壳统一提供次级 `Show archived` / `显示已归档` 按钮（有归档看板时直接揭示；无归档看板时点按也只是把过滤开关打开并停在空态，不产生错误视图）。看板重命名冲突统一走 `draft.Conflict`：暂时禁用 `Save` 并提供 `Load latest`（载入服务端最新名称与新 `baseRevision`），绝不静默更新 `baseRevision` 后让用户直接覆盖他人改名或陷入 409 死循环。搜索防抖与在途请求期间保留旧结果，只在当次查询落定且 0 命中时显示 `No matching cards`；移动失败先同步回滚到最近服务端确认的快照，再后台强取重校（强取失败也不留幽灵乐观位置）。卡片/搜索行读取失败显示 `Could not load`/`加载失败`（写入失败才用 `Change not saved`/`修改未保存`）。
10. **卡片状态交互调整（2027-01-02 用户拍板）**：用户对原「3 个状态并排大按钮 + 上移/下移按钮 + 底部多按钮」的卡片状态弹窗不满意（按钮过多），要求「改成下拉框状态，然后不要有上移下移的按钮」。因此：编辑/新建卡片表单的 `Status` 改为共享的单个下拉框（`ui.MenuBase` trigger `RoleMenuButton`、Label `Status`/`状态`，弹层 `MenuPanel` + `DropdownPanelGap` + 三项 `RoleMenuItem`，当前项打勾，选中即更新 `draft.Status` 并在菜单关闭后点 `Save` 一次 PATCH 提交，弹层宽度显式设为 `trigger.Bounds().W` 与触发器等宽）；桌面卡片编辑弹窗、移动卡片编辑子视图以及桌面右键卡片菜单里的所有 `Move up`/`Move down` 按钮全部移除，`KanbanStepBeforeID` 与 `kanban.moveUp`/`kanban.moveDown`/`kanban.atTop`/`kanban.atBottom` 四个 locale key 一并清理；同列排序回归拖拽路径（桌面整卡拖、触屏手柄拖）。
11. **桌面卡片外观方案 A（2027-01-02 用户拍板）**：用户反馈桌面卡片展示奇怪。实测原实现误用 `t.Background`（浅 `#f8f8f8` / 深 `#161616`）贴在 `t.Surface`（5% / 3% 透明层）列底上：浅色卡与列几乎无差，深色卡比列更暗像内凹黑洞；加上无常驻边框、标题和备注都 2 行换行，卡片高低参差且文本成坨。用户从 4 联对比渲染图中选定 **方案 A**（严格对齐 ZCode `ArtifactBoard.tsx` 的 `border-card-border bg-card px-2 py-1.5` 与 `truncate`）：卡片底色改 `InputSurface(t)`（白 / `#2b2b2b`）+ 常驻 1px `t.Border` 边框；桌面卡片 `Padding(Space6, Space8)`、卡间距 `Space6`（6，对应 `gap-1.5`），标题 `13/500 SingleLine()`、备注 `12 SingleLine()`（标题最小 13 受 DESIGN TYP-06 桌面正文 ≥13 约束，不能取 ZCode `text-ui-sm` 的 12px）；触屏卡面与边框同步更新，但保留触屏 `Padding(8)`、16 号标题与 2 行截断。
12. **已归档看板页面重做（2027-01-02 用户拍板）**：用户明确指出已归档页面工具栏下方单独一行「已归档」标签加「取消归档」按钮「太不体面，也不符合逻辑」（与 `···` 菜单里的取消归档重复，且移动端只放了标签没有按钮不一致）。重做后：两端删除工具栏下方整条归档横幅行（`kanban-archived-banner` / `mobile-kanban-archived-row` 移除）；`已归档` 状态以小胶囊内嵌在共享 `KanbanToolbar` 选择器 trigger 的看板名右侧（trigger a11y 标签为 `Board: {name} · Archived` / `看板：{name} · 已归档`，前缀不变），下方直接进入只读三栏；`取消归档` 只保留在 `···`（Board actions）菜单（桌面 `AccessByRole(RoleButton, "Unarchive board")` 为 false，测试已锁死）；不加成功 toast（实测 MyGo `ui.Toast` 固定底部居中 4s，会覆盖移动 sheet 底部 Cancel/保存按钮并拦截点击，而原地胶囊与 `+` 变化已直观反馈状态）。选择器 `Show archived` 过滤逻辑保持用户已确认的既有行为不变。
