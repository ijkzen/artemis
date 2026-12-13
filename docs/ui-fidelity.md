# 复刻参考 UI 的失效模式

这份文档记录 2026-12-14 会话记录（transcript）与 ZCode 对齐后暴露的七类缺陷。它们都被误认为是“样式微调”，但每一类都有可复用的根因。复刻任何参考界面（ZCode `packages/ui`、设计稿、截图）时，按本文逐条核对；评审时把它们当作检查项，而不是事后回想。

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
