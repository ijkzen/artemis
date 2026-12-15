# 复刻参考 UI 的失效模式

这份文档记录与参考对齐后暴露的十二类缺陷：前七类来自 2026-12-14 的会话记录（transcript）对齐，8–11 来自 2026-12-15 的 composer 队列面板返工，12 来自同日模型弹窗的连续返工。它们都被误认为是“样式微调”，但每一类都有可复用的根因。复刻任何参考界面（ZCode `packages/ui`、设计稿、截图）时，按本文逐条核对；评审时把它们当作检查项，而不是事后回想。

参考源码位置：`/Users/ijkzen/Projects/FRONT-Project/ZCode/packages/ui`。MyGo v0.11.1 的能力边界见 `internal/clientui` 现有实现。

---

## 1. 把半透明层级色当实色填充

**现象**：跳到最新按钮“没有背景色”。

**根因**：`Theme.Surface` 是 3%（浅色）/ 5%（深色）的叠加层，语义是“叠在已知底色上的一层薄雾”。把它直接用作悬浮按钮的底面，肉眼几乎不可见。参考的按钮用的是不透明的 `bg-input`（浅色 `#ffffff`、深色 `#2b2b2b`），再加 0.5 px 描边和 `shadow-composer-soft`。

**规则**：

- 浮层、悬浮控件、卡片等“有自己底面”的元素使用不透明 token：`clientui.InputSurface`、`sidebarMenuColor`、`MenuPanel`。
- `Surface` / `SurfaceHover` / `SurfacePressed` 只作叠加层，永远假设底下还有一层实色。
- 新增表面必须带像素断言：与页面底色比较，证明它真的可见（`TestTranscriptJumpControlIsOpaque`）。

**参考**：`v4/ConversationTimeline.tsx` 的 `ConversationBackToBottomButton`（`variant="outline"`、`bg-input`、`border-input-border`、`shadow-composer-soft`）。

---

## 2. 父容器的 Gap 漏进复合组件

**现象**：摘要行和展开详情之间出现约 40 DIP 的空白。

**根因**：`transcriptDisclosure` 把 header（trigger）和展开体（panel）作为两个兄弟直接放进父 `Column`。父列在两者之间插入自己的 Gap（轮次根列 20、工作行 4、组内 8），组件自己又给展开体加了顶部 padding（20），于是 20 + 20 叠加。参考的有效距离是 header 的 `pb-2`（8）+ 1 px 下边框 + 内容列上的 `mt-5`（20）——这 20 属于历史列，不属于父级 Gap；把两者相加才是 40。

**规则**：

- 组件自己拥有的间距，必须由组件内部容器（`Gap(0)` 的包裹层）承担；父容器的 Gap 只作用于“整组组件与兄弟”之间。
- 不要逐条翻译参考的 class。先在参考里量两个可见文字之间的**有效距离**，再用一条几何断言固定它（`TestTranscriptHistoryHeaderToWorkGap`）。
- 折叠组件必须带“header 底边到内容顶边”的测试；只截图看不出 20 px 的重复计算。

**参考有效值**：`Worked` 头 `pb-2` + 1 px 线 + 内容列 `mt-5`（20）；工具内容 `pt-2`（8）；思考内容 `pt-3`（12）；连续工作组 `mt-2`（8）。（`v4/ConversationTurnGroup.tsx` 的 `AssistantHistoryStatus` 与 `[&>*+*:not([data-slot='collapsible-content'])]:mt-5`、`ToolCallBlocks/ToolLayout.tsx`、`components/ai-elements/reasoning.tsx`、`ToolCallBlocks/ToolSummaryRow.tsx` 的 `ConsecutiveSummaryGroup`。）

---

## 3. 只搬了静态样式，没有搬状态

**现象**：摘要行 hover 没有高亮。

**根因**：参考的 `summary-hover-text:hover` 把文字填充提升到 `foreground`，图标通过 `group-hover` 同步提亮，箭头有 200 ms 的透明度/旋转过渡。我们只做了箭头显隐，文字始终保持 muted，所以 hover 几乎没有反馈。

**规则**：

- 每个交互行先列出状态矩阵：idle、hover、open、running、failed、disabled、reduced-motion；逐状态实现。
- 静态默认态截图不能证明状态齐全；hover/focus/open 状态需要单独截图或像素/颜色断言。
- 图标颜色也要跟随状态，不能只改文字。

**参考**：`ToolCallBlocks/ToolSummaryRow.tsx` 的 `summary-hover-text` 与 `group/tool-summary`，`styles.css` 的 `.summary-hover-text:hover`。

---

## 4. 把“运行中”当成图标动画，而不是文字状态

**现象**：`Working` 文本和正在执行的工具没有扫光。

**根因**：参考的运行状态不是转圈，而是 `animated-gradient-text`：300% 宽的横向渐变（strong 0–34%、soft 50%、strong 66–100%），4 s 线性循环，背景位置在前半周期从 100% 走到 0%，后半停在 0%。它应用在：`Working`、运行中工具的动词、运行中尾部组的统计文字、流式思考标签。我们保留了轨道 orb，却把文字做成了静态。

**规则**：

- 连续状态需要连续视觉。调研参考时 grep `animated`、`keyframes`、`transition`，不要只提取颜色和尺寸。
- 只有“本轮最后一个工作组”仍在工作；前面的组是完成态，不能整轮都扫光。
- MyGo 没有 `background-clip: text`。用合成代替：软色文字底层 + 强色文字层 + 移动的 alpha 线性掩码（`internal/clientui/transcript_shimmer.go`）。掩码只改变每帧颜色，不改布局。
- 数学部分（掩码区间、条带位置）要有纯函数测试；渲染部分要有两个时间点的像素差测试（`TestTranscriptRunningVerbShimmers`）。
- `ReduceMotion` 下退化为静态强色，不能停在一个中间态的暗带上。

**参考**：`styles.css` 的 `.animated-gradient-text` 与 `@keyframes gradient-flow`；`components/ai-elements/chat-loading.tsx`；`ToolCallBlocks/ToolLayout.tsx` 的 `kindLabelClassName`；`components/ai-elements/reasoning.tsx`。

---

## 5. 只在事件边界断言，缺少像素、几何和帧差

**现象**：上述四个缺陷全部通过了原测试。

**根因**：测试断言的是“文字存在、点击生效、列表吸底”。没有一条断言颜色是否可见、两个元素的间距是多少、动画是否真的在动。截图测试只写文件，不参与失败判定。

**规则**：

- 浮层/按钮背景 → 像素抽样，与页面底色比较。
- 折叠、列表、分组的间距 → `Rect` 间距断言。
- 扫光、脉冲、进度 → 两个时间点的区域像素差。
- 截图用于人工评审和回归存档，不作为“状态已实现”的证明。

---

## 6. 参考的间距分散在父、子、伪元素三层

**现象**：与第 2 条同源，但根因更一般：按 class 逐层照抄必然重复或丢失。

**根因**：参考里一个“header → content”的距离可能同时由 header 的 `pb-2`、内容的 `pt-2` / `pt-3` / `mt-2`、父级的 `gap-1` / `gap-5`、`[&>*+*]:mt-5` 以及 `::before` 竖线共同决定。只抄其中一层，就会像第 2 条那样把 8 变成 40。同一个教训已经出现三次：外层工作项是 `gap-1`（4）+ `padding-top: 12` = 16，组内是 `gap-2`（8）且相邻摘要行的 `padding-top` 归零，只读 `gap-1` 会把 16 写成 4；历史头是 `pb-2` + 1 px 线 + 工作内容上的 `mt-5`（20），只读 `pb-2` 会把 29 写成 9（2026-12-14 用户第二次指出）。

**规则**：先量最终像素距离，再反推实现；实现完成后用一条断言锁住最终距离，而不是锁住某个 padding 常量。

---

## 7. 用聚合状态代理行级事实，用派生角色决定行位置

**现象**：一轮运行中，这一轮里每一条「正在思考」都在扫光，即使该条思考早已结束、后面已经跑过十几个工具调用；修掉之后又出现「已查阅 N 项，执行 M 命令」这类摘要行随每次换步上下跳动。

**根因**：两个同一类的建模错误——参考把事实放在**行**上，我们把手头有的**聚合**事实抬上来再反推行的外观。

- **行级状态读的是轮级标志。** 参考的 reasoning 行自带 `state: streaming | complete | interrupted` 和 `durationMs`（`packages/shared/src/zcode-protocol-v4/rows.ts` 的 `reasoningRowSchema`）。我们的行没有这两个字段，于是拿 `turn.Running` 代理：只要这一轮没结束，每条思考都还在流；线上也没有耗时，完成后写不出 `Thought · N 秒`。
- **行位置由派生角色决定。** 参考按行流的顺序渲染，换步时只移动“折叠边界”；我们却把本轮最后一条正文从有序的 `Work` 里摘出来、渲染成“回复”，下一条正文出现时再塞回原位。于是换步时这条行在数组里移动，它后面的所有行（包括分组摘要）跟着上下跳；顺带一个真实的顺序错误：这条前言一度渲染在它自己引入的工具调用下面。

**规则**：

- 行级事实（状态、耗时、身份、位置）只存在行上；轮级/组级标志只能决定聚合外观（`Working` 行、尾部组的扫光）。“这一轮还在跑”不等于“每一条思考都还在流”。
- 参考的数据模型有、我们线上没有的字段，补字段（`api/openapi.yaml` → runtime → 投影 → 视图），不要用聚合状态代理；代理数据就是带延迟的漂移，补上真实字段后还会留下两套真相。
- 渲染列表只允许在末尾追加：派生角色最多决定“哪些行折进过程、哪一行是回复”，不得改变已有行的相对顺序或所属分组。**新数据到达会让旧行换位置，就是模型错了**——修模型，不要修动画。
- 行身份要跨状态稳定：流式行与完成行用同一个 key（`id:rsn:0`，不是 `id:rsn:live`），否则展开状态、滚动位置在完成瞬间丢失。
- 完成态要能表达“没有耗时”：`durationMs` 缺省时退化为参考自己的 `持续了几秒`，不编数字，也不用 0 秒冒充。
- 流式行还要验证“新内容可见”：单行摘要滚动到末尾、展开体跟随末尾且读者上滚后停止跟随，用 `ScrollState` 的 `X == MaxX` / `Y == MaxY` 断言，而不是截图。

**测试**：断言序列不变量，而不是最终形状——换步后旧行 Y 不变（≤1 DIP）、前言仍在它引入的调用上方、同一行在流式→完成时 key 不变、追加后分组统计只增不减。静态截图只能证明“某一帧好看”，证明不了“换帧不跳”；用 `ui.Tester` 逐帧推进并测量两个时刻的矩形（见第 5 条）。

**参考**：`v4/ConversationRowView.tsx` 的 `ReasoningRowView`、`components/ai-elements/reasoning.tsx`（`isStreaming`、`duration`、`scrollReasoningSummaryToEnd`、`useBottomFollowingScroll`）、`packages/shared/src/zcode-protocol-v4/rows.ts`。

---

## 提交前清单（复制参考界面时）

- [ ] 所有“有底面”的控件用不透明 token，并有像素可见性断言。
- [ ] 每个折叠组件的 header→body 距离有几何断言；父级 Gap 不参与内部间距。
- [ ] 交互行列出并实现 idle / hover / open / running / failed / reduced-motion 状态。
- [ ] 运行中的文字状态有扫光或等价反馈；只有尾部组是运行态。
- [ ] 动效遵守 MOT-01（只动 opacity / transform）；扫光只改颜色。
- [ ] 测试覆盖可见性、间距、帧差，而不仅是存在/点击。
- [ ] 流式行有序列断言：两帧对比证明旧行不移动、不重排、不换组，行 key 跨状态不变。
- [ ] 至少一张 hover/展开/running 状态截图进入 `make ui-review`。

---

## 复刻流程 v2：为什么还会返工，以及新的闭环

2026-12-15 的 composer 队列面板与工具条交付后又返工了四次：用量环大了一倍且缺起笔圆帽、未选模型的会话显示 0.0%、附件删除钮浮在芯片外。四次全部通过了当时的自查——截图生成过、行为测试全绿、门禁全绿。七条旧失效模式解释不了其中三件，因为它们的根因不在“某个样式抄错了”，而在**验证闭环本身缺了一环**：

- 我的验证 = 读自己写的代码 + 看自己的整窗截图。
- 参考的真实渲染从头到尾没有参与过对比。
- 参考的测量值经过“调研散文 → 记忆 → 代码常量 → 渲染”四次人手转写，没有任何一环被断言钉住。

业界把这分成两件不同的事：视觉回归（和上周的截图比，抓“改坏了”）与设计校验（和参考比，抓“从来没对过”）。快照测试只做了前者；缺的是后者。

### 8. 测量值经人手转写，渲染后没有断言钉住

**现象**：用量环铺满整个 28 DIP 触发器，参考是按钮里居中的 14 DIP 图形（`size-3.5`）。

**根因**：参考的 viewBox 24 / r10 / stroke4 / 14px 渲染在调研时是对的，写进代码时缩放链被手写错了（viewBox 缩放又乘了 `r.W/14`）。数字隔了四次转写，没有一环是断言。`TestTranscriptHistoryHeaderToWorkGap` 早就证明过“渲染后量数”能拦住这类错误，但它只被用在出过事的地方。

**规则**：

- 每个测量值（尺寸、间距、半径、透明度）落成**成对物**：代码常量 + 渲染后几何断言。断言量的是画面（`tt.Find` / `tt.AccessByRole(...).Bounds` / `tt.Image().At()`），不是代码。
- 组件所有可见元素逐项入表（见追溯表），空格即门禁。
- 绝对定位元素的 inset 按芯片**外缘**钉数（我方芯片带 1 DIP 边框，代码 inset 1 = 外缘 2）。

**参考**：`components/ai-elements/context.tsx` 的 `ContextIcon`（ICON_RADIUS 10 / ICON_VIEWBOX 24 / ICON_STROKE_WIDTH 4 / `size-3.5`）；返工样板 `TestAttachmentRemoveBadgeSitsOnTheChipsCorner`（写完当天就抓到了修复自身的 3 DIP 二次偏差）。

### 9. 端点类属性只按字面抄，没查语义、没在极限状态验收

**现象**：环的起笔是平头；参考的 `strokeLinecap="round"` 是**两端**圆帽——12 点的帽常驻，弧尾随用量移动。

**根因**：调研只记了 "round cap" 四个词，实现时按直觉做了“末端”。SVG 属性的语义没有逐值查证；40% 的弧上少一个起笔帽肉眼几乎不可见，但在 5% 的弧上“一头平一头圆”一目了然——而状态矩阵里没有小百分比的状态。

**规则**：

- 参考里的每个属性**逐值查语义**（`strokeLinecap` 两端、`pathLength` 归一化、`transform-origin` 参照物），不凭直觉读。
- 端点/边界类属性必须在极限状态验收：0、100%、最小弧、空列表。极限状态的差异，中间状态看不见。
- 像素验收不止看“有没有”，还要量覆盖角度（修完的环用像素量过：40% ⇒ −90°..54°，两端帽各外凸 stroke/2）。

**参考**：`context.tsx` 的 `strokeLinecap="round"` + `transform: rotate(-90deg)`；验收方法见返工记录（像素量角）。

### 10. 状态矩阵漏了数据分支——尤其“缺省选择”类

**现象**：未选模型的会话显示 0.0%：已用 6.6k 是对的，窗口取不到。

**根因**：窗口只从会话当前选中的模型取。上一轮实际跑在哪个模型上，服务端的 usage 报告本来就带（`providerID/modelID`），客户端没接——因为第一个 fixture 就有模型，测试从没见过没有模型的会话。参考的条件分支（三元、`??`、`||` 回退）才是状态矩阵的来源，不是“挑一个典型值”。

**规则**：

- fixture 矩阵从**参考的条件分支**枚举：每个 `?:`、每个回退链、每个可选字段缺席的状态，至少一行 fixture。
- 数据模型里已有而客户端没接的字段，接上就是修复；新会话/未选模型/空目录类“缺省状态”必须有渲染断言。
- 大百分比这类聚合显示，要与它的组成部分（明细行）分开验收：明细对、聚合错，就是窗口取错了源。

**参考**：`context.tsx` 的 `formatUsagePercent`（`maxTokens <= 0` 回退）与 Artemis 修复 `TestContextShareResolvesTheWindowFromTheTurnsModel`。

### 11. 调研粒度停在组件级，元素级规格从没提取

**现象**：文件芯片的删除钮浮在芯片右侧（兄弟节点），与缩略图芯片的角标两种样式。

**根因**：第 4 组调研提取了“48px 芯片 + 删除钮”，但删除钮本身没有一行规格——参考里它是 `right-0.5 top-0.5 size-3.5 rounded-full bg-primary`（实心主色圆、白 ×、内缩 2、压角），两张芯片共用。没有规格的元素就按直觉实现，直觉给了个兄弟节点。快照每次都拍到了它，但整窗一瞥看不出来。

**规则**：

- 清单粒度 = **每个可见元素一行**：徽章、把手、角标、分隔线、空态插图，不是“芯片组件”。
- 每行带参考源码行号；实现时对照行号，验收时对照渲染。
- 两处以上共用的元素（角标），第一次出现时就抽成共享实现，不许各写一份。

**参考**：`ConversationComposer.tsx` 附件 remove（2615-2632）；返工样板 `TestAttachmentRemoveBadgeSitsOnTheChipsCorner`。

### 12. 把“读过框架/参考源码”当成“核对过自己组件走的路径”，交付前没看过自己的渲染

**现象**：供应商触发行没有箭头、子浮窗顶边戳出父面板且勾挤在文字上、mobile 钻取列表的勾消失——三个缺陷全部通过了当时的 make check（行为测试全绿）。

**根因**：三个不同来源、同一个闭环缺口。① 我在 `popovermenu.go` 里看到 `drawnItem` 的自动展开箭头分支，就假设它对我的行生效——但 `MenuParts.Item()/SubmenuItem()` 的行走的是**调用方自绘**路线，框架不替你画箭头和勾：读过文件 ≠ 核对过自己的组件实际走哪条路径。② 浮窗几何照抄框架内部补偿（-5 顶边距）抄错了对象，宽度没有下限。③ 钻取勾的比较源用了会被外部选择清空的存储态。**交付前的第 3 步（渲染后测量 + 过图）整步被跳过**——三个缺陷都是 `make ui-shot` 过图 30 秒能抓到的。

**规则**：

- 框架能力声明必须落到“我的组件走的代码路径”上验证：顺着 `MenuParts.Item()` 的调用链走到绘制处，不是看到相邻分支就外推。
- 交付判定 = 第 3 步全过，`make check` 全绿只是必要条件。
- 用户转述的机制在参考源码里指不出对应实现时，先一句话确认再动手（本轮第 1 次返工的根源）。

**参考**：`popovermenu.go` 的 `menuParts.item()`（自绘路线）与 `drawnItem`（content 回调路线）；返工样板 `TestDesktopProviderRowCarriesItsArrow`、`TestDesktopProviderFlyoutChecksTheViewedProvider`、`TestMobileDrilldownChecksTheViewedProvider`。

### 流程 v2：五步闭环

旧循环（测量参考 → 实现 → 快照 → 整窗自查）缺的是“量自己的渲染”和“和参考比”。新循环每步有**退出条件**，不满足不进下一步：

1. **提取**（门禁产物 = 追溯表）：
   每个可见元素一行：`元素 | 参考值 | 参考源码行号 | 我的常量/实现 | 我的断言测试`。粒度到元素，条件分支全枚举，属性语义逐值查。**表没填齐不开工。**
2. **实现**：常量直接来自表；转写即写断言（第 8 条）。
3. **渲染后测量**：`ui.Tester` 离屏渲染 + `Find`/`AccessByRole().Bounds`/`Image().At()` 量自己的画面 = 参考数字（本仓库已有整套原语：`TestTranscriptJumpControlIsOpaque` 像素采样、`TestTranscriptHistoryHeaderToWorkGap` 矩形间距、`TestTranscriptRunningVerbShimmers` 两帧像素差）。容差：几何 ±0（有边框的按外缘折算），颜色不折算。**数错了按数改，不凭感觉调。**
4. **状态矩阵**：从参考的条件分支枚举 fixture，逐格快照进 `make ui-review`，极限状态（0/空/100%/超长/未选模型/锁定）必在。
5. **评审协议**（替代“整窗一瞥”）：
   - 按追溯表逐行核对渲染；每元素 1:1 裁剪对比参考源码语义。
   - 全窗截图只证明布局没塌，不证明元素规格对——**任何元素级返工都说明快照自查不算数**。

### 参考仓库自己是怎么防漂移的（2026-12-15 调研）

对 ZCode 仓库的调研结论：**它完全不用截图对比**。621 处截图调用全部只是人工复盘的证据；`docs/conversation-session-ui-testid-contract.md` 明文规定“截图不是通过判定”。它的防线按强度排序：

1. **钉死数值的几何/computed-style 断言**——E2E 里直接断言 `borderTopRightRadius === "6px"`、`{left:17,top:19}`、徽章宽 20、12px 间距、264/64px 侧栏（`settings-ui-polish.test.ts:88-145,245-247,278-287`）。错误像素在断言处失败，不靠人眼。
2. **逐帧探针**——点击前装探针，rAF + MutationObserver 逐帧采样，只存状态变化；断言同 DOM 不重建、opacity 连续、几何跳变 ≤1 次、正文只在 lock 接受后载入一次（`queue-edit-visual.ts` 的 `expectQueueFreezeEditWithoutFlash`）。防“自查通过、用户看到闪一帧”。
3. **独立 fixture × 固定矩阵**——Vite + Playwright-core 起 64 个组件级 fixture，逐个跑 390/1200 × Zai 亮暗 × 中英文（`packages/ui/test/browser/manual-review/pending/`），DPR 钉 1。
4. **test-id 单一来源 + 状态属性契约**——所有 `data-testid` 集中在 `packages/shared/src/test-ids.ts`（975 行，每个带注释），状态经 `data-edit-locked`/`data-queue-item-id` 暴露，动态后缀用稳定身份不用序号。
5. **规格先行 + 验收案例表**——规格带精确 px 与 `Case | 操作 | 断言 | 状态` 表（`composer-edit-mode.md`、`settings-sidebar-layout.md`、`case-catalog.md` B09g）。
6. **候选测试人工评审晋升**——新测试全部进 `manual-review/pending`，人工确认后才进正式 CI。

它自己承认的缺口：无自动像素对比、无 token lint——没被几何断言覆盖的 1-2px 偏差只能靠人工评审抓。这正是本流程第 3 步（渲染后量数）+ 追溯表要补的位。

映射到本仓库：第 3 步 = ZCode 的 computed-style 断言（MyGo `Tester` 的 `Find`/`AccessByRole().Bounds`/`Image().At()` 是同构原语，且更强——直接量像素）；第 4 步 = 它的 fixture 矩阵（`make ui-review` 的状态矩阵）；可访问标签约定 = 它的 test-id 契约；`make ui-review` 截图 = 它的“证据不作判定”。业界同构做法（headless 渲染提取 `getBoundingClientRect`/`getComputedStyle` 与规格对表）与第 3 步一致——Playwright 在那类团队里也是“测量仪”，不是视觉回归器。

