# UI 验证强制化：调研与可行架构

日期：2026-12-22。目标：让“机器断言”而不是“人或 agent 看自己截的图”成为 Artemis UI 正确性的门禁。
本文所有 `mygo@v0.11.1/...` 路径均在 `/Users/ijkzen/.vfox/sdks/golang/packages/pkg/mod/github.com/egoist/mygo@v0.11.1/` 下；Artemis 路径相对于仓库根 `/Users/ijkzen/Projects/GO-Project/artemis`。

## 1. 问题定义

当前 Artemis 的 UI 验证由四部分组成：

1. **截图归档**：41 个 `TestSnapshot*` 通过 `writeSnapshot` 写 PNG（`internal/ui/snapshot_helpers_test.go:14`；`grep -c "func TestSnapshot"`），仅在 `ARTEMIS_UI_SNAPSHOT` 非空时运行，否则 `t.Skip`（`internal/ui/snapshot_review_test.go:19-23`）；`make ui-review` 只是把 PNG 写到 `dist/ui-review` 供“人或 agent 逐张查看”（`Makefile:136-141`），不在 `make check` 里（`Makefile:188`）。
2. **零散几何断言**：`layoutRect` / `requireNear` / `requireGap` 对 `AccessByRole(...).Bounds` 做数值断言（`internal/ui/settings_layout_test.go:62-90`），目前 `make test-ui-layout` 只跑 provider 页与 spacing（`Makefile:132-134`）。
3. **间距 AST ratchet**：`TestUISpacingUsesTheScale` 只允许 4/8 阶梯字面量，baseline 已清零（`internal/ui/spacing_test.go:54-122`；`internal/ui/testdata/layout_spacing_baseline.txt`）。
4. **像素与行为断言**：部分测试对 `tt.Image().At(...)` 采样（`internal/ui/approval_layout_test.go:43-48`）或断言点击/状态。

缺口已被本仓库文档承认：`docs/ui-fidelity.md:141` 记录“我的验证 = 读自己写的代码 + 看自己的整窗截图”，第 5 条指出截图“不作为状态已实现的证明”（`docs/ui-fidelity.md:86`），第 12 条指出缺陷通过了 `make check`（`docs/ui-fidelity.md:220-230`）；`DESIGN.md:493-497` 要求几何断言加截图人工查看。

问题不是“缺少截图”，而是：

- 截图生产与验收是同一个 agent，**没有独立于作者的判定**；
- 截图测试默认 skip，不产生失败；
- 几何断言是点状的，未覆盖布局不变量与交互状态矩阵；
- 基线（baseline/golden）更新可以在同一工作区一键覆盖，**没有把“批准”变成人类动作**。

### 强制力等级（后文使用）

| 等级 | 含义 | 对“agent 自审通过”的抵抗 |
| --- | --- | --- |
| L0 | 仅产出 artifact（PNG、日志），不失败 | 无 |
| L1 | 仓库内机器断言（测试失败） | 弱：可改测试或环境变量绕过 |
| L2 | 受保护的 CI 机器断言，锚定数值/不变量/独立参考 | 中：必须改门禁文件，触发审查 |
| L3 | 远端人工受控的基线批准（CODEOWNERS + 分支保护 + 审批） | 强：agent 无法自我批准 |
| L4 | L2 + L3 组合 | 最强 |

## 2. 调研发现

### 2.1 MyGo v0.11.1 实际能力（可行性 ground truth）

**Tester 生命周期与输入（高支撑）**

- `ui.NewTester` / `NewTesterWith(view, w, h, TesterOptions)` 离屏渲染；时钟静止，仅 `Advance(d)` 推进（`mygo@v0.11.1/ui/headless.go:281-416`；`docs/ui/testing.md:5-30,94-110`）。
- `tt.Frame()`、`tt.FramePending()`、`tt.SetSize`、`tt.SetDark`、`tt.SetPreferences(ReduceMotion/TextScale)`、`tt.SetDirection`；`tt.Image() *image.RGBA` 返回最后一帧（`ui/headless.go:499-655`）。
- 输入：`Click` / `ClickWith` / `RightClick` / `ClickAt`、`Press/Release`、`Scroll/Wheel`、`Key/KeyDown/Type/TypeKey`、`Compose`、`Command`、`UseScreenReader`、`Announcements/Alerts`（`ui/headless.go:780-1275`）。
- `tt.Find(s)` 返回第一个文本/Label 精确匹配元素的**裁剪后的可见盒子**，可能宽高为 0；`Click` 会检查命中目标是否被覆盖或零面积，`ClickAt` 不检查（`ui/headless.go:631-655,662-780`；`docs/ui/testing.md:24-32`）。`tt.Texts()`、`tt.HasText()` 返回最后一帧全部标签（`ui/headless.go:642-655`），但无节点身份/父子关系。

**可访问性树（中等支撑，是唯一可遍历的语义树）**

- `tt.Access(name)`、`tt.AccessByRole(role, name)`、`tt.AccessAll() []AccessInfo` 读取最后一帧按屏幕阅读器顺序排列的元素；读取不会构建帧（`ui/tester_access.go:117-156`；`docs/ui/testing.md:143-199`）。
- `AccessInfo` 暴露 `Role`、`Name`、`Value`、`Description`、`Placeholder` 及大量 ARIA 状态（`Checked/Mixed/Selected/Selectable/Expanded/Busy/Disabled/Invalid/Focusable/Focused/ReadOnly/Multiline/Password/Search/Sort/HasPopup/Controls/DescribedBy/ErrorMessage/Level/PosInSet/SetSize/RowCount/ColumnCount/RowIndex/ColumnIndex/Min/Max/Now/Step/KeyShortcuts/Offscreen` 等）与 `Bounds`（`ui/tester_access.go:5-110`）。
- `Bounds` 是**被滚动容器和 clip 裁剪后的可见盒子**；完全不可见时 W/H 为 0 且 `Offscreen` 可置位（`ui/tester_access.go:20-24, 200-230`）。
- 树只包含 assistive technology 能看到的元素：`accessRole` 对无 `Label`、无焦点、非文本/图片/按钮/滚动区的普通 Box/Row/Column 返回 `false`（`ui/access.go:578-630`）；隐性/惰性/`AccessHidden` 元素跳过（`ui/access.go:668,692,815`）；modal 打开时只遍历 overlay 中 modal layer 及其后的节点，背景整个被剪掉（`ui/access.go:732-748`）；`leafRole` 会阻止继续下钻（`ui/access.go:814-860`）。

**关键负面发现（必须如实计入设计）**

1. **没有完整渲染元素树遍历 API**：`AccessAll()` 返回 flat `[]AccessInfo`，没有 `ID`、没有 `Parent`、没有深度；`platform.AccessNode.Parent` 存在但属于 internal 包（`mygo@v0.11.1/internal/platform/access.go:25-38`），外部 `_test` 包不可用。因此“每个子元素都在父元素内 / 兄弟不重叠”只能对 a11y 节点近似推导，不能对布局容器做严格断言。
2. **布局-only 容器不可见**：Row/Column/Box 等没有节点，即使给了 `Key` 也未必出现（MyGo Automation 文档明言 “Only the elements assistive technology reads are in the tree: a row or a column that lays others out has no node, keyed or not” — `docs/plugins/automation.md:150-156`）。
3. **没有 Tester 级文本截断/度量 API**：`Element.Truncated()`、`Element.Bounds()`、`Element.LayoutBounds()` 只在视图构建/上一帧可用（`ui/element.go:2402-2424`；`ui/transform.go:358`）；`Handle.Bounds(c)` 需要 `Context`（`ui/ref.go:248`）；`Context.MeasureText(width, spans...)` 只能在构建回调内调用（`ui/api_gen.go:471-479`）。`Element.Truncated` 的说明明确 “Text that NoWrap lets overflow, or a clip hides, is not cut”（`ui/api_gen.go:9056-9078`），即它只覆盖 ellipsis 截断，不覆盖 clip 裁切。
4. **没有内置 audit helper**：MyGo 没有 Apple 式 contrast/hitRegion/clipping 审计器；只有 `Tester` 查询原语与 `ui/golden`（见下）。
5. **`Find` 语义陷阱**：精确匹配、首个绘制（`rt.labels` 顺序）、返回裁剪矩形；同文本多个元素无法区分（`ui/headless.go:629-655`；`docs/ui/testing.md:24-32`）。测试应按可访问名 + 角色查（`AccessByRole`），并用前缀 helper（`internal/ui/picker_helpers_test.go:11-28`）。
6. **`ui/golden` 存在但不是审批机制**：`golden.Match(t, tt, path, tol...)` 比较像素，`Tolerance{Channel, PerMille}`，支持 `MYGO_UPDATE_GOLDEN=1` 时直接写文件覆盖（`mygo@v0.11.1/ui/golden/golden.go:1-120`）；包注释说明文本按平台不同（`golden.go:1-3`）。任何环境变量覆盖都只是 L1，不是人工批准。
7. **Automation 协议可提供父 ID**：只对 e2e 编译（`//go:build e2e` 链接 `plugins/automation`，`cmd/artemis/automation_e2e.go:5-9`），JSON `tree` 节点含 `id/parent/role/key/label/value/states/bounds`（`mygo@v0.11.1/docs/plugins/automation.md:120-170`），但同样只包含 a11y 节点，且需要真实桌面会话；`make test-e2e` 不在 `make check`（`Makefile:101-103,188`）。当前 e2e 只断言 tree 非空、capture 尺寸 ≥200（`e2e/desktop_smoke_test.go:100-240`）。

**可复用的 Artemis 测试原语**

- `layoutRect`（`AccessByRole` → `Bounds`）、`requireNear`（±0.5 DIP）、`requireGap`（`internal/ui/settings_layout_test.go:62-90`）。
- `writeSnapshot`（`internal/ui/snapshot_helpers_test.go:14`）；`overlaySettle` 推进 250ms 过动画（`internal/ui/overlay_helpers_test.go:11-16`）；`clickLabelled`/`labelledRect`（`internal/ui/picker_helpers_test.go`）。
- 像素断言示例：`internal/ui/approval_layout_test.go:43-48`；`internal/ui/automations_test.go:534-541`；`internal/ui/composer_todo_test.go:57-111`。
- 主题 token：`clientui.LightTheme()/DarkTheme()/ThemeFor`（`internal/clientui/theme.go:84-96`），已有精确色值测试（`internal/clientui/theme_test.go:9-53`）；布局常量 `Space*`、`SettingsNavWidth`、`IconControlSize=28`、`ControlHeight=32` 等（`internal/clientui/layout.go:12-80`）。

**需要编入不变量审计的 MyGo 布局陷阱**（来自本仓库经验，`docs/ui-fidelity.md` 第 2/5/8 条）：Margin/Padding 四值顺序、Gap+Margin 叠加、Row/Column 默认 `AlignItems=Center`、Scroll 内边距随内容滚动、Animate 动画布局属性撕裂缓存、FillWidth+Margin 不收缩、MinHeight 随平台字体漂移（固定 Height）、FocusBind/OnShortcut 焦点冒泡丢键、Split divider 1 DIP、Draw 先背景后子元素、Overlay 构建顺序归属、AttachTo 自动翻转。

### 2.2 参考仓库如何验证 UI

**ZCode（`/Users/ijkzen/Projects/FRONT-Project/ZCode`）**

- Electron E2E 用 WebdriverIO：`wdio run wdio.conf.ts`（`packages/desktop/package.json:43,46`），`test/e2e` 下 1103 个 `.ts` 文件。
- 明文契约：**“截图不是通过判定。截图和录像只作为失败后的人工复盘 artifact。”** 判定只来自 `data-testid` 与 `data-state/...` 等确定性 DOM 信号（`docs/conversation-session-ui-testid-contract.md:3,24-40`）。
- 几何/样式数值断言是硬门禁：例如 `borderTopRightRadius === "6px"`、logo `getBoundingClientRect()` 精确 `{left:17, top:19}`、菜单半径 8/6px、设置侧栏 268/内容偏移 268/gap 0（`packages/desktop/test/e2e/settings/general/settings-ui-polish.test.ts:91,100-106,236-247,278-287`）。
- 过程控制：新 spec 先放 `manual-review/pending`，人工确认后移出才进正式 CI（`docs/testing/bash-direct-output-e2e-coverage.md:43`；`packages/ui/test/browser/manual-review/pending/` 现有 157 个候选）。
- 本次检索未发现截图像素断言（找 `toHaveScreenshot/pixelmatch`）；截图是证据不是判定，与 `docs/ui-fidelity.md:230-239` 的调研一致。

**opencode（`/Users/ijkzen/Projects/FRONT-Project/opencode`）**

- `packages/app` 用 Storybook stories + Playwright component tests（`packages/app/package.json:31-32`；`playwright.components.config.ts`）；断言 CSS 值与 `boundingBox()` 数值（如 `packages/app/component-tests/composer.spec.ts:13-80` 的 `toHaveCSS`、`toBeCloseTo`），并用 `getByRole` 查询。
- E2E 配置截图仅失败时保留（`packages/app/playwright.config.ts:54-57`）；未发现 axe 或像素快照断言。属于“行为 + 几何数值”路线。

### 2.3 行业原始资料

**Apple XCTest `performAccessibilityAudit`（Xcode 15+）**

- 审核类型：`action`、`all`、`contrast`、`dynamicType`、`elementDetection`、`hitRegion`、`parentChild`、`sufficientElementDescription`、`textClipped`、`trait`（Apple 文档 `https://developer.apple.com/documentation/xcuiautomation/xcuiaccessibilityaudittype`）。
- 官方说明列出检查项：Element description（标签是否描述性）、Hit region（目标是否过小）、Contrast（重叠元素对比度）、Element detection、Clipped text、Traits、Dynamic Type、Parent/child、Action（镜像文档 `https://apple-docs.everest.mt/docs/accessibility/performing-accessibility-audits-for-your-app/`）。
- 机制：`try app.performAccessibilityAudit()` 在当前屏幕刷一次即**自动令测试失败**，无需写断言；闭包 `issue in return true` 逐条豁免（默认 `false` 即失败），可按 `issue.auditType`、`element.label` 过滤；audit 只覆盖当前屏，需为各视图补测试（WWDC23 10035 逐字稿 `https://developer.apple.com/videos/play/wwdc2023/10035/`）。
- 明确声明“audit 不能替代用辅助技术做真实测试”（同上）。

**Android Compose / Accessibility Test Framework**

- `enableAccessibilityChecks()` + `tryPerformAccessibilityChecks()`（Compose 1.8.0+，依赖 `ui-test-junit4-accessibility`）；任一 action 或显式调用触发检查，失败抛异常；检查 label、color contrast、小 touch target、遍历顺序；可配置 `AccessibilityValidator` 把 WARNING 也抛异常（`https://developer.android.com/develop/ui/compose/accessibility/testing`）。

**Playwright 截图与 ARIA 快照**

- `toHaveScreenshot`：等待两次连续截图一致后比较；`threshold` 默认 `0.2`（0–1 YIQ 感知色差），`maxDiffPixels` 默认未设，`maxDiffPixelRatio` 0–1，`animations` 默认 `disabled`，`caret` 默认 `hide`，`scale` 默认 `css`，另有 `mask`/`stylePath`（`https://playwright.dev/docs/api/class-pageassertions#page-assertions-to-have-screenshot-1`）。
- 基线按测试文件存 `*-snapshots/<name>-<browser>-<platform>.png`，`snapshotPathTemplate` 可改；首次缺失快照时默认**写出但测试失败**（`updateSnapshots` 默认行为），避免 CI 静默通过；`--update-snapshots` 才更新；`updateSnapshots` 可设 `all/changed/missing/none`（`https://playwright.dev/docs/test-snapshots`；`https://playwright.dev/docs/api/class-testconfig#test-config-update-snapshots`）。
- 确定性警告：渲染随 host OS、版本、设置、硬件、电源、headless 变化，应在生成基线的同环境运行（`https://playwright.dev/docs/test-snapshots`）。
- `toMatchAriaSnapshot`：YAML 表达 role/name/attributes/value/text 与缩进嵌套；`contain`（默认）/`equal`/`deep-equal` 控制严格度；缺快照默认生成但测试失败（`https://playwright.dev/docs/aria-snapshots`）。这是“a11y 树 golden”的工业先例。

**Storybook + axe-core**

- Interaction tests 用 `play` 函数 + Testing Library 查询 + `expect`，由 Vitest addon 在 CI 跑（`https://storybook.js.org/docs/writing-tests/interaction-testing`）。
- addon-a11y 基于 axe-core；文档称覆盖“up to 57% of WCAG issues”；默认 WCAG 2.0/2.1 A/AA + best-practice；结果分 violations/passes/incomplete；仅当 `parameters.a11y.test='error'` 时 CI 报错，否则 `'todo'` 仅警告（`https://storybook.js.org/docs/writing-tests/accessibility-testing`）。
- axe-core 规则清单：WCAG 2.0 A/AA 61 条、2.1 4 条、2.2 2 条、Best Practices 28 条、AAA 4 条、Experimental 7 条（`doc/rule-descriptions.md`，github.com/dequelabs/axe-core；实测行数 61/4/2/28/4/7）；结果类别含 violations 与 incomplete（需人工判定），隐藏区域（未打开菜单/弹窗）不检查，只检查渲染内容（`https://www.deque.com/axe/core-documentation/api-documentation/`）。
- Deque 研究：2000+ audits、13,000+ 页面、近 300,000 issues，自动化识别 57%；该数字按 issue 数量计，不是 WCAG 成功准则覆盖率，且 43% 不必然等于“必须人工”（`https://www.deque.com/blog/automated-testing-study-identifies-57-percent-of-digital-accessibility-issues/`）。

**Percy / Applitools（基线批准模型）**

- Percy：只能批准 snapshot，不能批准单张 screenshot；build 内全部 snapshot 批准后整个 build 才批准，源码集成只把“完整 build 已批准”标记为 check passed；支持 request changes；主分支/分支间 carry-forward，新差异或 changes requested 不继承（`https://www.browserstack.com/docs/percy/visual-testing-workflows/view-percy-build-results/approval`）。
- Applitools：match levels 为 Strict（默认，检测文本/字体/颜色/图形/位置）、Layout（检测元素出现/消失/相对位移，忽略内容/样式）、Dynamic、Ignore Colors、Exact；区域可覆盖 match level（`https://applitools.com/docs/eyes/concepts/working-with-eyes/match-levels`）；文档/营销材料强调 DOM/CSS root cause 与逐视觉检查点的显式批准。

**React Testing Library 哲学（仅用于交互矩阵的理由）**

- “The more your tests resemble the way your software is used, the more confidence they can give you.” 原则要求面向 DOM 而非组件实例、按用户方式查询（`https://testing-library.com/docs/guiding-principles`）。对应到 MyGo：用 `AccessByRole` 的 role/name 与真实键鼠输入，而不是按内部字段断言。

## 3. 可行性矩阵（机制 × MyGo 实际支撑 × 强制力）

| # | 机制 | 行业先例 | MyGo 实际支撑 | 缺口 / 限制 | 强制力上限 | 结论 |
| --- | --- | --- | --- | --- | --- | --- |
| 1 | 渲染树不变量审计（子含于父、重叠、零尺寸、越界） | Apple hitRegion/clipped/parentChild；Compose | `AccessAll()` 给 role/name/state/Bounds；`Bounds` 已裁剪；`Image()` 可抽样 | 无布局树、无 Parent、无 layout-only 容器；只有 a11y 节点；裁剪后信息有损 | L2 | **做** a11y 节点级不变量；父含子/布局容器留待上游或 instrument |
| 2 | a11y 树 golden（结构/状态） | Playwright `toMatchAriaSnapshot`；Apple elementDescription | `AccessAll()` 确定性顺序与完整状态；读取不建帧 | flat，无父子；modal 剪枝；bounds 跨平台字体敏感 | L2（+L3 基线） | **做**，只存结构+状态，不含绝对像素 |
| 3 | 交互/状态矩阵 + 帧稳定性 | Storybook play；ZCode 逐帧探针 | `Click/Key/Type/Scroll/Advance/SetSize/SetDark/ReduceMotion` + `AccessAll`/`Find`/`Image` | 需自建 fixture 表；动画需正确 settle；不能覆盖全部条件分支 | L2 | **做**；并要求交互覆盖清单 |
| 4 | 参考锚定几何/颜色断言 | ZCode computed-style/rect 断言 | `AccessByRole().Bounds`、`Find`、`Image().At()`、主题 token | 参考是 DOM，需 Playwright 提取；只能锚定 a11y 节点；文本宽度跨字体 | L2（manifest 受保护则接近 L3） | **做**，用自动提取替代手抄常量 |
| 5 | 像素 golden 对比 | Playwright `toHaveScreenshot`；Percy | `Image()` + `ui/golden`（Tolerance、Diff、env 覆盖） | 跨 OS/字体不稳；缺快照/更新流程不严；env 可被 agent 设置 | L1→L3（只有配审批） | **审慎用**：固定环境 + 人工批准；不能单独当门禁 |
| 6 | 对比度/主题 token 审计 | Apple contrast；axe `color-contrast`；Applitools accessibility | 主题 token 是 Go 值，可数学计算；`Image().At()` 可验证渲染 | MyGo 不暴露每节点前景/背景色；抗锯齿使像素直方图需容差 | L2 | **做** 静态 token 对比度全量表 + 关键表面像素抽样 |
| 7 | 文本截断/剪裁检测 | Apple textClipped/dynamicType | `Element.Truncated()`、`MeasureText` 存在但只在构建内；`Bounds` 在上一帧 | 无 Tester 级 API；clip 裁切不置 `Truncated`；需包装组件或上游改动 | L1-L2（部分） | 关键标题用组件级断言；请求上游暴露到 AccessInfo/Tester |
| 8 | 间距 AST ratchet | ZCode token 规则；本仓库已有 | `spacing_test.go` 已实现，零 baseline | 只能检查字面量，无法覆盖变量/辅助函数；改测试即可绕过（L1） | L1→L2（测试受保护） | 保留，扩展到四值顺序/半径/字号字面量 |
| 9 | 人工受控基线批准 / 晋级 | Percy approval；Applitools explicit approval；ZCode manual-review/pending | 仓库外：GitHub 分支保护、CODEOWNERS、required review、PR label | 本地 env/文件权限无法防同权限 agent；必须落在远端 | L3 | **做**，否则所有 golden 都可被自我覆写 |

## 4. 推荐架构

五层，全部挂在 `make check` 或其受保护 CI job；**每层都以机器断言失败为默认，人工只看受保护基线的 diff**。

```
fixtures (桌面/移动 × 明暗 × 200% × 空/满/错/选中)
   ├─ ① AuditScreen：渲染树不变量 & 对比度/像素审计   [L2]
   ├─ ② a11y 树 golden（结构+状态）                    [L2 + L3 基线]
   ├─ ③ 参考锚定几何 manifest（ZCode 提取 → 断言）     [L2 + L3 manifest]
   ├─ ④ 交互/状态矩阵 + 帧稳定性 + 覆盖元测试         [L2]
   └─ ⑤ 基线/门禁文件程序性管控（远端，人类批准）      [L3]
```

### ① 渲染树不变量审计（`AuditScreen`）

在每次 fixture `settle` 后、每个交互状态转换后，对 `tt.AccessAll()` + `tt.Image()` 跑统一规则，失败即测试失败：

- **命中区域**：所有可交互 role（`button/link/checkbox/switch/radio/slider/tab/menuItem/...`）可见 `Bounds.W,H >= 24`（桌面主控件用 `clientui.IconControlSize=28` / `ControlHeight=32`，`internal/clientui/layout.go:60-76`）；零面积交互节点默认失败（`Offscreen`/虚拟列表项显式豁免）。
- **越界/剪裁**：`Bounds` 必须落在窗口内容矩形内（裁剪后比较）；可见交互元素不得被裁剪到 W/H=0；`Offscreen` 不得出现在当前屏可点击集合。
- **重叠**：交互节点两两取交，按 role 表豁免“文本在按钮内/标签在控件内”的嵌套；其余重叠面积 >0 失败。无父链，因此用“包含 + role 白名单”而非祖先判断；对 e2e 可改用 Automation tree 的 `parent` 字段做精确祖先判断（`docs/plugins/automation.md:120-170`）。
- **歧义**：可交互节点不得有重复可访问名（除非显式豁免），避免 `Find/Click` 命中错误元素（`docs/ui/testing.md:24-32`）。
- **弹层互斥**：modal 打开后 `AccessAll()` 只包含 dialog 及其后 overlay 节点（MyGo 已剪枝，`ui/access.go:738-748`）；断言存在 `RoleDialog/RoleAlertDialog`、背景关键文本消失、按 Esc 后树恢复。
- **文字可读性**：`Role` 要求名称的节点 `Name != ""`；`textClipped` 目前只能对关键组件在构建期用 `Element.Truncated()` 做组件测试（见限制），并断言截断时提供 Tooltip。
- **对比度**：`internal/clientui/theme_contrast_test.go` 对 Light/Dark 的每一对语义前景/背景 token 做 WCAG 相对亮度比值（正文 ≥4.5:1、大字号/UI 边界 ≥3:1），并复用现有像素采样模式验证渲染表面确实使用不透明 token（`internal/ui/approval_layout_test.go:43-48` 已有先例）。
- **布局陷阱约束**：固定 `Height` 不使用会随字体漂移的 `MinHeight`；文本 200% 下的无重叠沿用 `TestSettingsProviderLayoutHoldsAtTwoTimesText`（`internal/ui/settings_layout_test.go:228`）；动画后 `tt.FramePending()==false`。
- **零面积/结构元测试**：同一 fixture 表驱动，不依赖 `ARTEMIS_UI_SNAPSHOT`，始终在 `go test ./internal/...` 中运行。

### ② a11y 树 golden

- 序列化 `tt.AccessAll()`：`role, name, value, states(布尔字段), level, posInSet/setSize` 等，按阅读顺序缩进为父子关系不可得时以 **扁平顺序清单** 存储；不存绝对 `Bounds`（跨 OS 字体差异），需要几何的进第 ③ 层。
- 缺 golden 默认失败（对齐 Playwright 默认 `updateSnapshots`=missing 会失败，`https://playwright.dev/docs/api/class-testconfig#test-config-update-snapshots`），`ARTEMIS_UI_PROPOSE_A11Y=1` 只写 `testdata/a11y/proposed/*.json` 并让测试仍然失败；接受基线是把 `proposed` 移到 `testdata/a11y/` 的单独人工提交。
- 覆盖每个屏幕的 light/dark、200% text、overlay open/closed、空态/错误态；这份 golden 正好捕获 label 缺失、role 变化、状态丢失、modal 后背景未移出树等回归。

### ③ 参考锚定几何（ZCode 作为独立数值源）

- 建 `internal/ui/testdata/reference_geometry.json`：每条 `{id, referenceSelector, viewport, property(rect|computedStyle), value, tolerance, artemisRole, artemisName, fixture}`。
- `scripts/extract-zcode-geometry.mjs` 用 Playwright/浏览器打开 ZCode 的组件 fixture（参考仓库已有 browser fixtures/manual-review 体系），密集提取 `getBoundingClientRect()` 与 `getComputedStyle()`；manifest 记录参考 commit SHA 与提取时间。
- `internal/ui/reference_geometry_test.go` 加载 manifest，在对应 fixture 用 `AccessByRole(...).Bounds` / `Image().At()` 断言；沿用 `requireNear` ±0.5 DIP 或按属性给定容差。
- 这些数值文件与提取脚本受 CODEOWNERS 保护（第 ⑤ 层），agent 不能单方面改锚点来匹配自己的错误渲染；这解决 `docs/ui-fidelity.md:147-159` 的“四次手抄、无断言钉住”问题。
- 限制：只能锚定进了 a11y 树的元素；对布局容器可锚定其像素边界（背景色跳变）或在其外层加带 `Label` 的语义容器。

### ④ 交互矩阵与帧稳定性

- 表驱动 fixture × 状态矩阵：idle / hover / open / running / failed / disabled / reduced-motion（`docs/ui-fidelity.md:49`），加 0/空/100%/最长文本/未选模型等极限态（`docs/ui-fidelity.md:170,183`）。
- 每次交互后同时断言：`AccessAll()` 的状态位、`Texts()` 内容、关键 `Bounds` 关系、`AuditScreen` 通过；动画用 `tt.Advance` + `FramePending`，并复用两帧像素差验证 shimmer/pulse（`docs/ui-fidelity.md` 第 4 条）。
- 帧稳定断言：例如列表追加后旧行 Y 漂移 ≤1 DIP、流式→完成行 key 不变、滚动跟随 `ScrollState` 的 `MaxY`（`docs/ui-fidelity.md:117-123`）。
- **覆盖元测试**：从每个 fixture 的 `AccessAll()` 枚举可交互名称，要求全部出现在 `interaction_manifest.json`（或递减的豁免 ratchet）；新增按钮没有交互测试就失败。复现 ZCode 的 test-id/case 契约与 Storybook play 的机械性。

### ⑤ 基线/门禁的程序性管控（最重要的一层）

仓库内的 `ARTEMIS_UI_*` 环境变量、文件写权限都不能阻止拥有同等 shell 权限的 agent，因此“人类批准”必须落在远端：

- GitHub 分支保护要求 PR 至少 1 个非作者、非 bot 的人工 approval，且 `ui-verification` 必需检查通过；GitHub 禁止自我 approve。
- 新增 `.github/CODEOWNERS` 保护：`.github/workflows/**`、`scripts/**`、`internal/ui/testdata/a11y/**`、`internal/ui/testdata/reference_geometry.json`、`internal/ui/*audit*_test.go`、`internal/ui/*golden*_test.go`、`internal/ui/*reference*_test.go`、`internal/mobileui/testdata/**`、`internal/clientui/layout.go`。改动需 CODEOWNER 审查。
- CI 增加一个轻量 job：检测 PR diff 是否改了受保护基线/门禁文件；若改了，查询 GitHub review/label（如 `ui-baseline-approved`，仅人类可加），不满足则失败。对齐 Percy“完整 build 全部批准才把 check 标为 passed”（`https://www.browserstack.com/docs/percy/visual-testing-workflows/view-percy-build-results/approval`）与 ZCode 的 pending→人工晋级（`docs/testing/bash-direct-output-e2e-coverage.md:43`）。
- 本地 `make ui-review` 保留为开发反馈（L0），不再作为提交前“已批准”的证明；最终判定来自受保护 CI。

## 5. 具体落地的下一步清单（文件级）

**第 1 步：不变量审计 + 主题对比度（先让坏渲染必然失败，不依赖人工）**

- 新建 `internal/ui/audit_helpers_test.go`：`accessRows(tt)` 归一化；`auditScreen(t, tt, auditOptions)` 实现命中区、零面积、重叠、越界、命名歧义、modal 互斥、`FramePending`；豁免表 `internal/ui/testdata/audit_waivers.json` 只减不增（仿 `layout_spacing_baseline.txt` 的 ratchet）。
- 新建 `internal/ui/audit_fixtures_test.go`：集中 fixture 表（复用 `newDesktopHarness`、`providerLayoutHarness`、`openAgentsSettings` 等现有构造函数），覆盖桌面/移动、明暗、200% text、弹层/错误/空态；测试名注明保护的不变量。
- 新建 `internal/clientui/theme_contrast_test.go`：遍历 `LightTheme()/DarkTheme()` 的语义色对做 WCAG 比值（含 `InputSurface`、`MenuPanel`、`TooltipSurface` 等）；配合现有像素采样测试锁定渲染表面。
- 新建 `internal/ui/audit_rules_test.go`：用故意违反规则的测试视图（重叠、零尺寸、重复名称、modal 背景泄漏）验证审计器自身会失败（防止审计器写错变成永远通过）。

**第 2 步：a11y 树 golden + 提议流程**

- 新建 `internal/ui/a11y_golden_test.go` 与 `internal/ui/a11y_helpers_test.go`；基线目录 `internal/ui/testdata/a11y/**`，移动端 `internal/mobileui/testdata/a11y/**`。
- 规则：缺失 golden 失败；`ARTEMIS_UI_PROPOSE_A11Y=1` 只写 `proposed/` 且仍失败；永不自动覆盖 accepted golden。序列化只含结构/状态字段（去掉不稳定 `Bounds`，除固定尺寸控件可按需单列）。
- 在 CI 中保留三 OS 运行（当前 `go test ./internal/...` 覆盖 Linux/macOS/Windows，`.github/workflows/ci.yml:56-70`），因此 golden 必须与字体无关；涉及像素/字体的断言放第 ③ 或固定环境的 job。

**第 3 步：参考锚定几何 manifest**

- 新建 `internal/ui/reference_geometry_test.go`、`internal/ui/testdata/reference_geometry.json`、`scripts/extract-zcode-geometry.mjs`（开发时针对 `/Users/ijkzen/Projects/FRONT-Project/ZCode` 运行；manifest 内记录 reference commit SHA）。
- 先迁移 `internal/ui/settings_layout_test.go` 中已有的手算常量（268/224/8/24 等）到 manifest 条目，再按 `docs/ui-fidelity.md` 的追溯表补齐 provider、transcript、composer、automation、skills、mcp、mobile settings 页面；每页至少锚定关键元素 boxes、间距与颜色。

**第 4 步：交互矩阵与覆盖元测试**

- 新建 `internal/ui/interaction_matrix_test.go`、`internal/ui/testdata/interaction_manifest.json`；移动端对应文件放 `internal/mobileui/`。
- 为每个可见可交互名称建立覆盖记录；补充键盘 Tab/Enter/Escape、FocusBind/OnShortcut、`ReduceMotion`、动画两帧像素差、列表追加不跳行断言；复用 `overlaySettle`、`clickLabelled` 等 helper。

**第 5 步：CI/流程强制**

- 新建 `.github/CODEOWNERS`；修改 `.github/workflows/ci.yml` 增加基线审批检查 job（需要 `pull-requests: read` 权限）与受保护 job 名称；在 GitHub 仓库设置中开启 main 分支保护、必需检查、禁止自审。
- 新建 `scripts/check-ui-baseline-approval.sh`：列出 PR 中受保护路径的修改并按配置输出失败原因；在 PR 模板加“是否更新 UI 基线”勾选与人工审批说明。
- 更新 `Makefile`：新增 `ui-audit`（可并入 `test-ui-layout` / `check-deps`），保留 `ui-review` 为 L0 证据；`AGENTS.md` 将“提交前必须看截图”改为“受保护审计/基线必须通过，截图仅作失败复盘”，并写入 `DESIGN.md §10.4`。

**第 6 步：向上游 MyGo 提能力请求（解锁最强的布局树审计）**

- 在 `ui.AccessInfo` 暴露 `ID`/`Parent`（或提供 `Tester.AccessTree()` 带父子与未裁剪 bounds），并把 `Truncated` 纳入最后一帧的 `AccessInfo`，以及可选的 `Tester.TruncatedTexts()`。这是消除第 ① 层盲区（布局容器、真实父含子、剪裁文本）的单一最大收益；在此之前用 Automation tree（仅 e2e）和像素边界补足。

## 6. 风险与限制

- **审计覆盖面受 API 限制**：AccessAll 缺少布局容器与父链，若用启发式包含关系会产生误报/漏报；任何豁免都必须进入只减不增的 waiver 文件并受 CODEOWNERS 保护，否则审计会被“加豁免”压垮。
- **跨平台确定性**：CI 在三 OS 跑（`.github/workflows/ci.yml:56-70`），字体度量不同；Playwright 也明确提示渲染依赖 OS/硬件（`https://playwright.dev/docs/test-snapshots`），MyGo golden 注释同样说文本按平台不同（`mygo@v0.11.1/ui/golden/golden.go:1-3`）。因此：结构 golden 与固定尺寸断言跨 OS；像素/文本宽度断言固定在单一环境（容器或指定 macOS 版本），或使用带容差的 `golden.Tolerance` 且仅作回归而非设计判定。
- **坐标是裁剪后的**：`AccessAll().Bounds` 已被滚动/ clip 剪裁（`ui/tester_access.go:20-24`），“元素被父容器裁掉一半”只能观察到尺寸变小，不能区分设计内滚动与错误裁剪；需要配合已知容器边界与滚动状态断言。
- **虚拟列表/Offscreen**：`Offscreen` 节点大量存在（`AccessInfo.Offscreen`，`ui/tester_access.go:74`），审计必须按状态豁免，不能一刀切要求所有节点可见。
- **动态内容与 flaky**：动画需 `Advance`（时钟静止，`ui/headless.go:384-416`）或 `ReduceMotion`；禁止 sleep；`FramePending()` 作为 settle 判据；否则新增门禁会引入偶发失败。
- **交互口径**：`AccessAll` 只反映 a11y 语义；纯装饰元素（无 Label 的 Box/Icon）不进树，既无法被几何审计，也不应要求可访问名；状态矩阵需从参考的条件分支枚举，而不是只枚举“典型态”（`docs/ui-fidelity.md:175-185`）。
- **成本**：每个 fixture 多次 `AccessAll()` 会构建树（虽然不建帧，`docs/ui/testing.md:193-197`）；建议一次构建供多条规则复用，并只在变更 fixture 上迭代；全量测试可能增加数秒，但相比截图渲染便宜。
- **程序性边界**：若 agent 有权限向受保护分支 push 或改 CODEOWNERS/工作流，任何仓库内机制都可被绕过；强制力最终取决于 GitHub branch protection、非作者人工审查、required status checks 和 CI 权限配置，必须由仓库管理员设置并在仓库外验证。同样，若审批者机械照点 approve，L3 退化为橡皮图章；机器层（L2）仍需独立成立，二者不可互相替代。
- **不可机器化部分**：文案质量、图标语义、动效美学、信息层级仍需要人工判断；本架构只保证可数值化/结构化的 UI 属性（几何、对比度、a11y 语义、状态机、交互结果），不假装替代真实用户测试（与 Apple “audit 不能替代辅助技术测试”的声明一致，`https://developer.apple.com/videos/play/wwdc2023/10035/`）。
