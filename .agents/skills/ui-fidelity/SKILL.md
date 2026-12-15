---
name: ui-fidelity
description: Use when replicating a reference interface 1:1 (ZCode packages/ui, a design mock, a screenshot) or fixing a rendered element that drifts from its reference, in internal/ui, internal/mobileui, or internal/clientui. Runs the five-step measured-spec loop with exit criteria. 复刻 / 对齐参考 / 元素级返工.
---

# UI 复刻：实测规格五步闭环

参考源码读 `/Users/ijkzen/Projects/FRONT-Project/ZCode/packages/ui`（只读该目录，不读运行时 app）。失效模式 1–11 的根因、参考出处和提交前清单都在 `docs/ui-fidelity.md`：开工前通读一遍当检查项用，收尾时逐条过。

闭环的不变量：**验证量自己的渲染，不量自己的代码。** 读代码、看整窗截图的自查抓不住元素级漂移——历次返工都发生在自查全绿之后。每个参考测量值落成对物：代码常量 + 渲染后断言，断言读画面（`ui.Tester` 的几何与像素），不读代码。`make check` 全绿是必要条件，不是交付条件：它的测试没画过图、没量过几何，交付前第 3 步必须先过。

## 第 1 步 提取 —— 追溯表（门禁产物）

每个可见元素一行，填齐才开工：

| 元素 | 参考值 | 参考源码行号 | 我的常量/实现 | 我的断言测试 |
| --- | --- | --- | --- | --- |
| 附件删除角标 | `size-3.5` 圆、`bg-primary`、`right-0.5 top-0.5`（外缘内缩 2） | `ConversationComposer.tsx:2615-2632` | `Size(14,14).Padding(0)` 钉在芯片角上 | `TestAttachmentRemoveBadgeSitsOnTheChipsCorner` |

- 粒度到元素：徽章、把手、角标、分隔线、空态、滚动条各占一行，"组件"不是粒度。两处以上共用的元素第一次出现就抽成共享实现。
- 条件分支全枚举：参考里每个 `?:`、`??`、回退链、可选字段缺席，都变成表里的一个状态行，后面进第 4 步的 fixture。
- 属性逐值查语义：`strokeLinecap="round"` 是**两端**圆帽，`pathLength` 归一化，`transform-origin` 要查参照物。绝对定位的 inset 按芯片**外缘**折算（我方 1 DIP 边框 ⇒ 代码 inset 1 = 外缘 2）。
- 机制的来源是用户的转述、而你在参考源码里指不出对应实现时，先用一句话向用户复述机制再动手——指不出就动手是两轮返工的代价（2026-12-15 模型弹窗）。
- MyGo 边界先行：查 `internal/clientui` 是否已有该 widget；框架默认会毁还原度（Button 默认 padding、原生菜单、radio 预留槽、内容定宽），选组件前先查 `popovermenu.go` 的绘制路径——**查的是你的组件实际走的那条路径**（`MenuParts.Item()/SubmenuItem()` 的行走调用方自绘路线，框架不替你画展开箭头和勾），不是文件里相邻的路径。

**退出条件：表没填齐不开工。**

## 第 2 步 实现

- 常量直接来自表，注释里带参考行号。
- 转写即写断言：写常量的同一刻写它的渲染后断言，不留"回头补"。
- 间距先量参考里两个可见元素间的**有效距离**，不逐条翻译 class（参考的间距分散在父、子、伪元素三层）；组件内部间距由 `Gap(0)` 包裹层承担，父容器 Gap 只作用于兄弟之间。

**退出条件：表的每行都有常量和断言测试名。**

## 第 3 步 渲染后测量

`ui.Tester` 离屏渲染自己的画面，量出参考数字：

- 原语：`tt.Find` / `tt.AccessByRole(...).Bounds`（几何）、`tt.Image().At()`（像素）。
- 模板：`TestTranscriptJumpControlIsOpaque`（像素可见性）、`TestTranscriptHistoryHeaderToWorkGap`（矩形间距）、`TestTranscriptRunningVerbShimmers`（两帧像素差）、`TestAttachmentRemoveBadgeSitsOnTheChipsCorner`（角标几何）、`TestDesktopProviderRowCarriesItsArrow`（行尾箭头像素）、`TestDesktopProviderFlyoutChecksTheViewedProvider` / `TestMobileDrilldownChecksTheViewedProvider`（勾在浏览行的行尾）。
- 容差：几何 ±0（带边框的按外缘折算）；颜色不折算。
- 数错了按数改，不凭感觉调。
- **交付前的退出动作：`make ui-shot TEST=...` 跑一次并过图**——新增的每个可见元素在图里看得见、长得对；快照缺的状态（打开的子浮窗、钻取、hover）先补进 snapshot 测试再拍。这次返工的三个缺陷（行没箭头、浮窗几何、mobile 勾）全部是过图 30 秒能抓到的。

**退出条件：断言里的数字与参考一致且全绿；新增可见元素每条至少一个几何/像素断言；`make ui-shot` 的图人工过完。**

## 第 4 步 状态矩阵

- fixture 从参考的条件分支枚举（第 1 步表里的状态行），极限状态必在：0、空列表、100%、无选择/缺省模型、锁定、超长文本、最小弧。
- 一个测试渲染全部受审状态（亮/暗、开/合、各档位），`make ui-shot TEST=...` 一轮看完。

**退出条件：矩阵里没有没被 fixture 覆盖的分支。**

## 第 5 步 评审

- 按追溯表逐行核对渲染，每个元素 1:1 裁剪对比参考语义；全窗截图只证明布局没塌。
- 任何元素级返工都说明快照自查不算数：回第 1 步查该元素的表行缺了什么。
- `docs/ui-fidelity.md` 的失效模式 1–11 与提交前清单逐条过。

**退出条件：表逐行勾完、清单逐项过、门禁全绿。**
