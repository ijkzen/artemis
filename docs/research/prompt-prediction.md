# 提示词预测（Prompt Prediction）调研报告

- 日期：2027-01-02
- Artemis 基线：`8a4e5b1`（`feat(daemon,clientui): add project Kanban boards`）
- 范围：编码 Agent 的「下一条用户提示词预测」（A 类）、「打字续写补全」（B 类）及易混淆的「追问选项按钮」（C 类）；ZCode / Claude Code / OpenAI Codex 的一手实现深挖；Artemis 代码级挂点与约束；供评审的设计路线与非技术拍板项。
- 边界：本轮只做调研与方案建议，未修改任何产品代码、协议或配置，未提交 git。报告中 Artemis 方案参数均为建议值，标注「待拍板」的条目以用户评审结论为准。
- 证据分级：【源码确定】直接读到源码/协议定义；【实测抓包】本地 mock API 抓真实二进制请求；【线上包核实】从本机安装包 bundle/二进制字符串核实；【官方文档】官方 docs/help center 原文；【规格建议】官方文档对客户端的建议（客户端源码未公开/未核实）。
- 路径约定：
  - `$ZC` = `/Users/ijkzen/Projects/FRONT-Project/ZCode`（checkout `82a618d4`，含 input-prediction 完整源码；非 v4.2.0 tag 原始快照）
  - `$LIVE` = `/Applications/ZCode.app/Contents/Resources`（本机 ZCode 4.2.4 实际安装包）
  - `$OC` = `/Users/ijkzen/Projects/FRONT-Project/opencode`（commit `b020f10`）
  - Artemis 内路径均相对本仓库根目录；MyGo 模块缓存记为 `$MYGO`（`github.com/egoist/mygo@v0.11.1`）。

---

## 0. 结论先行

| # | 结论 | 证据等级 | 对 Artemis 的影响 |
|---|---|---|---|
| 1 | **只有 Claude Code 和 Codex（桌面/Work）量产落地了 A 类**（回合后预测下一条完整提示词）；两者都只用**单候选灰色 ghost text**、**接受后只填入草稿绝不自动发送** | 【官方文档】【实测抓包】【源码确定】 | Artemis 不应把 A 类做成点击即发送的 follow-up chips，更不能做成 Roo 式倒计时自动发送 |
| 2 | **ZCode 有完整开源的「输入预测」服务端实现**（`v4/conversation/inputPrediction`），同时支持 A 类（空草稿预测下一句）与 B 类（非空草稿续写），但**只接了手机远控，桌面 UI 没接**，且**不是 turn 结束自动跑**，而是**客户端按需只读查询** | 【源码确定】【线上包核实】 | ZCode 的 sidecar（提示词/上下文预算/JSON 容错/去重/置信度阈值）可直接作为 Artemis 的成熟起点，且是三家之中唯一纯源码可逐行照读的 |
| 3 | **模型选择的共识是「跟随会话主模型」，不是换 Haiku 小模型**；分歧在上下文策略：Claude/Codex 复制完整历史 fork 赌 prompt cache，ZCode 截取最近 6 轮（≤6000 字符）+ 最低推理档 | 【实测抓包】【源码确定】 | **Artemis 的 `internal/provider` 目前没有任何 `cache_control` 断点逻辑**（grep 0 命中），Claude 的「显式缓存断点 fork」今天无法低成本照搬；ZCode 的有界短上下文 + 最低推理档更适合 Artemis 现状与 ADR-0020 内存纪律 |
| 4 | **成本控制与退避是真实痛点**：Cursor 官方明确因「给从不采纳的用户也增加每轮模型调用成本」而不做；Claude Code 社区实测额外 token 开销常规编码约 2.4%–6.9% 下限（短问答极端达 43%），并做了未采纳 20 次退避、cache 冷跳过等保护 | 【官方文档】【官方 issue】 | Artemis 用户自带 provider API key（花自己的钱），必须有真实生效的开关、严格触发门控与失败静默，且技术参数做成常量或 Go-only `Options`，不违反 ADR-0040（不新增默认预算 cap 配置键） |
| 5 | **协议上两家主流都旁路传输、绝不落库为 user 消息**：Claude 发独立 `prompt_suggestion` SDK 消息（实测 JSONL 无对应 user 行）；Codex 用 `ephemeral: true` 临时 fork，响应 `text: null` 即弃权 | 【实测抓包】【源码确定】 | Artemis 绝不能写 `message.created`（会变成用户气泡并进入后续模型上下文/导出），也不应污染 durable 事件日志 |
| 6 | **Artemis 输入框层有一个省事的巧合**：MyGo `richtext` 无 ghost decoration API，但它的 `Placeholder` **只在草稿为空时绘制、颜色固定 muted 灰**——这恰好就是 A 类（仅空草稿显示）需要的状态 | 【源码确定】（`$MYGO/ui/richtext/paint.go:48-54`） | 若选纯 A 类，桌面可直接用动态 `Placeholder` 画出与 Claude Code 一致的框内灰字，零自绘；只需解决「点击/按键采纳」入口与移动端触控采纳 |

**一句话推荐（技术方案建议，供评审）**：
采用 **ZCode 式「客户端按需只读查询 + 服务端单次辅助模型调用」架构** 承载 **A 类（空输入框预测下一条完整提示词）**，上下文与提示词/后处理以 ZCode sidecar 为底、融合 Claude Code 的「用户口吻而非最优建议 + 安全敏感沉默」规则；结果通过新增 REST 端点请求-响应返回（不新增 SSE 事件、不落库、不进 transcript），客户端只在「聚焦 session 未变 + durable seq 未变 + 草稿仍为空 + 会话空闲」时展示；桌面显示灰字 `Placeholder` 并支持 `Tab` / 尾部 `→` 采纳填入草稿（`Enter` 在未采纳时不发送建议），移动端配可点击的轻量采纳入口（点击填入不直发）。设置开关走 user 级 config（默认开/关由评审拍板）。

---

## 1. 先厘清三类机制（避免做错物种）

| 类别 | 定义 | 代表 | 关键交互 |
|---|---|---|---|
| **A. 回合后下一条提示词预测** | 模型答完后，预测用户接下来会输入的**完整一句话**，显示在空输入框的灰色 ghost text（或极个别 chip） | Claude Code Prompt suggestions、Codex Composer Predictions、ZCode 空草稿模式 | 采纳只填入草稿（可改再发）；打字即消失；Enter 在未采纳时**不发送**建议 |
| **B. 打字续写 / 代码编辑补全** | 用户已开始打字，补全当前句子后半截（或预测下一处代码编辑位置 NES） | ZCode 非空草稿模式、Gemini CLI `usePromptCompletion`（**已硬编码关闭**）、Cursor Tab/NES、Copilot inline ghost text | 拼接在草稿末尾；通常 250–800ms 防抖；按词/整段接受是常见诉求 |
| **C. 追问选项按钮（follow-up chips）** | 模型通过工具或回调抛出「问题 + 2~4 个候选答案」，点击直接发送甚至倒计时自动选首项 | Roo Code `ask_followup_question`、Cline `AgentAskQuestion`、VS Code Copilot `provideFollowups`、Aider shell 命令确认 | 是「替 agent 回答澄清问题」，不是「替用户发起下一条指令」；Artemis 已有 `question` 工具覆盖同类需求 |

行业两条铁律（从 Claude iPad bug #116517「把 suggestion 渲染成回复气泡」和 Roo 倒计时直发对比得出）：
1. **A 类与 C 类在协议和交互上彻底分开**。
2. **A 类永不自动发送**。Claude Code 历史上 v2.0.70 短暂允许 Enter 直接接受并发送，后来 v2.1.136 专门修掉「空输入框按 Enter 自动提交 prompt suggestion」的 bug，现在统一为「先 Tab/→ 接受进草稿，再 Enter 发送」（https://code.claude.com/docs/en/interactive-mode#prompt-suggestions ）。

---

## 2. 各家一手实现深挖

### 2.1 ZCode：服务端完整实现 A + B，按需只读 RPC，仅手机远控接入

#### 2.1.1 落地状态与链路（【源码确定】+【线上包核实】）

- 源码：`$ZC/apps/zcode-cli/packages/core/src/runtime/methods/input-prediction-sidecar.ts`、`$ZC/apps/zcode-cli/packages/bootstrap/src/zcode-protocol/input-prediction-handler.ts`、协议契约 `$ZC/packages/shared/src/zcode-protocol-v4/input-prediction/contract.ts` 与 `CONTRACT.md`、规格文档 `$ZC/docs/web-remote-control/mobile-input-prediction.md`。
- 调用链（`mobile-input-prediction.md:5-16`）：

```text
手机远控 conversationInputPredictionV4
  → 桌面 Host（开关关闭直接回 unavailable，不转发；开启则走 existing-only 只读 client，不为预测拉起运行时）
  → CLI 方法 v4/conversation/inputPrediction（ConversationInputPredictionHandler）
  → input-prediction-sidecar（上下文组装、提示词、JSON 容错解析、后过滤、决策）
  → app.generateWorkspaceText(querySource = "input_prediction")：一次非流式调用，辅助档位
```

- 本机 **4.2.4** 实际安装包核实（`$LIVE`）：
  - `glm/zcode.cjs` 偏移 `14227636` 起含完全一致的常量与两套提示词；偏移 `15868925` 有降级告警事件 `zcode_protocol.v4.input_prediction_${reason}`；偏移 `16035150` 构造 `this.inputPrediction`，`16041371` 分发 `v4/conversation/inputPrediction`；`hello` capabilities schema 含 `inputPrediction`（偏移约 `1325229`）。
  - `app.asar` 内 `out/host/index.js` 有 Host 开关 `ZCODE_REMOTE_INPUT_PREDICTION` 与转发方法 `conversationInputPredictionV4`。
  - `app.asar` 内 `out/renderer` 全量 4179 个文件扫描：`inputPrediction` 仅出现在协议 schema 1 次，`conversationInputPredictionV4` 调用 **0 次**，中文 `输入预测`/`预测` 文案 **0 次**。→ **ZCode 4.2.4 桌面 UI 没有接入输入预测**。
- ZCode 桌面另有一个名字像但不是预测的功能：New Task 草稿页下方的静态「推荐提示词」（`SessionPane.tsx:6887-6904` 仅 `isDraft` 渲染，`featureSuggestedPrompts.ts` 本地静态池 / `clientScenesService` scene 下发；规格 `docs/ui/conversation-draft-suggested-prompts.md`），点击只预填草稿，不经过模型。

#### 2.1.2 触发时机：服务端不自动跑，客户端按需查询（【源码确定】+【规格建议】）

- **服务端没有任何 turn-end 自动触发钩子**：`inputPrediction` 是纯只读查询，不改会话状态、不做 CAS（`input-prediction-handler.ts:8` 注释：「预测是建议，不是状态」）。
- KMP 客户端源码不在 checkout 与桌面包中，触发策略来自规格文档 `mobile-input-prediction.md:123-129`（【规格建议】，未从 KMP 客户端代码二次核验）：
  1. `hello.capabilities.inputPrediction === true` 且手机侧 flag 打开；
  2. 输入框为空、失焦且会话空闲时预测「下一条输入」；**用户输入停顿防抖约 600–800ms** 时预测「续写」；
  3. 发送消息、切换会话或收到新 revision 后，丢弃在途结果；
  4. 每次请求带自增 `requestId` 与当前 `revision`，回包 `requestId`/`revision` 不匹配或 `cancelled` 直接丢弃；
  5. 手机侧超时建议约 **25s**（略长于 CLI 的 20s，让服务端降级结果先回来）；
  6. 只展示 `decision === "show"` 时的 `candidates[0]`，拼接为 `draft + text` 显示为灰字，**点一下采纳**写入草稿（不自动发送），未定义 Tab/→ 键位。

#### 2.1.3 线格式（【源码确定】`contract.ts:11-80`）

请求（strict schema，多余字段拒绝）：

| 字段 | 约束 | 含义 |
|---|---|---|
| `sessionId` | string ≥1，必填 | 会话 id |
| `revision` | int ≥0，必填 | 客户端当前看到的会话版本号，参与缓存键 |
| `draft` | string ≤4000，可选 | 缺省/纯空白 = 预测下一条完整输入；非空 = 续写草稿 |
| `requestId` | string 1..128，可选 | 原样回显，客户端用于丢弃过期响应 |

响应：

```jsonc
{
  "decision": "show", // show | suppress_below_threshold | suppress_no_context | unavailable | cancelled
  "candidates": [{ "text": " 再跑一遍测试", "confidence": 0.9 }],
  "topConfidence": 0.9,
  "requestId": "r-42"
}
```

- `candidates[].text` 是**直接拼接在草稿后面的文本**：1..40 UTF-16 code unit、单行、非纯空白、**服务端不做 trim**（英文续写允许以空格开头）。空草稿时它就是整条输入。
- `decision` 五值语义（`mobile-input-prediction.md:52-62`）：
  - `show`：top 候选 confidence ≥ 0.8，展示 `candidates[0]`；
  - `suppress_below_threshold`：有候选但置信度不足，或输出解析失败；
  - `suppress_no_context`：会话不在 CLI 内存或轮数不够（无草稿 ≥2 轮真实用户输入，有草稿 ≥1 轮）；
  - `unavailable`：Host 开关关闭、无运行时、无模型、超时或模型失败；**此值不缓存**；
  - `cancelled`：同会话有更新请求到达被中止；**不缓存**。
- Host service 层**绝不因预测失败抛错**：开关关闭、无运行时、旧 CLI `Method not found`、返回 schema 校验失败，统一映射为 `unavailable`。通道断开/超时等传输异常由客户端视为「无 hint」，不提示、不重试。

#### 2.1.4 常量与上下文组装（【源码确定】`input-prediction-sidecar.ts:12-110`）

```ts
INPUT_PREDICTION_MODEL_TIMEOUT_MS      = 20_000  // 单次模型调用上限，注释：ghost hint 迟到就没价值，比通用辅助 60s 短
INPUT_PREDICTION_CONTEXT_TURNS         = 6       // 最近 6 轮
INPUT_PREDICTION_ASSISTANT_MAX_CHARS   = 800     // 每轮助手最终回复截断 800 字（超出加 …）
INPUT_PREDICTION_CONTEXT_MAX_CHARS     = 6_000   // 上下文总预算，超了保留末尾最新部分
INPUT_PREDICTION_CONFIDENCE_THRESHOLD  = 0.8     // top ≥ 0.8 才 show（宁缺毋滥）
INPUT_PREDICTION_NEXT_INPUT_MIN_TURNS  = 2       // 空草稿预测整条：至少 2 轮真实用户输入
INPUT_PREDICTION_DRAFT_MIN_TURNS       = 1       // 非空草稿续写：至少 1 轮真实用户输入
RECENT_USER_INPUT_DEDUPE_COUNT         = 2       // 不与最近 2 条真实用户输入重复
```

轮次配对（`input-prediction-handler.ts:151-183`）：
- 起点是「真实用户输入」（`isConversationRealUserTurnStarter`）；该轮到下一真实用户输入之间**最后一条非空 assistant 文本**作为回复（跳过中间的隐藏 user 提醒行、hook_context / system_reminder 等 synthetic 行——源码注释专门记录了修这个 bug 的原因）。
- 只取 `type === "text"` 且 `ignored !== true` 的 parts；**工具输出不进入上下文**。
- 每轮拼成 `用户：<userText 全文>\n助手：<assistantText 截断或（无回复）>`，空行连接，总超 6000 字符保留尾部。

#### 2.1.5 完整提示词原文（【源码确定】`input-prediction-sidecar.ts:55-81`，4.2.4 bundle 逐字一致）

空草稿模式（`NEXT_INPUT_SYSTEM_PROMPT`，`${INPUT_PREDICTION_MAX_TEXT_CHARS}` 运行时 = 40）：

```text
你是输入预测器。根据下面的多轮对话上下文，预测这位用户下一条可能发送的输入。

这是预测任务，不是对话。绝不要回答、执行或延续对话内容；只输出预测结果。

规则：
- 恰好生成 3 个候选，按把握从高到低排列。
- 每个候选是一句用户自己会说的话（追问、指令、确认等语气），单行，不超过 40 个字，语言与用户一致，不要像助手的回复。
- 每个候选带 confidence（0 到 1 的小数）：你对"用户真的会这样写"的把握。三个候选的置信度要拉开差距；校准比乐观重要，拿不准就给低分。
- 只输出一个 JSON 对象，不要 markdown 代码块，不要任何多余文字：
{"candidates":[{"text":"...","confidence":0.0},{"text":"...","confidence":0.0},{"text":"...","confidence":0.0}]}
```

非空草稿模式（`DRAFT_SYSTEM_PROMPT`）：

```text
你是输入补全器。根据下面的多轮对话上下文和用户正在输入的草稿，预测用户接下来要在草稿后面接着写的内容。

这是补全任务，不是对话。绝不要回答、执行或延续对话内容；只输出补全结果。

规则：
- 恰好生成 3 个候选，按把握从高到低排列。
- text 只写接在草稿末尾之后的新内容，不要重复草稿本身；单行，不超过 40 个字，语言与草稿一致。
- 如果草稿末尾是半个词，text 从这个词剩下的部分开始写。
- 每个候选带 confidence（0 到 1 的小数）：你对"用户真的会这样写"的把握。三个候选的置信度要拉开差距；校准比乐观重要，拿不准就给低分。
- 只输出一个 JSON 对象，不要 markdown 代码块，不要任何多余文字：
{"candidates":[{"text":"...","confidence":0.0},{"text":"...","confidence":0.0},{"text":"...","confidence":0.0}]}
```

user message 组装：空草稿时 `user = context`；非空草稿时 `user = context + "\n\n【用户正在输入的草稿】\n" + draft`。

#### 2.1.6 解析、后过滤与决策（【源码确定】`input-prediction-sidecar.ts:130-249`）

1. **JSON 容错解析**：先剥 `<think>...</think>`，先直接 `JSON.parse`，失败则剥 markdown code fence、尾逗号，截取首个 `{` 到末个 `}`；只收 `text` 为 string、`confidence` 为有限 number 的项。
2. **收敛为草稿后缀（`toInputPredictionSuffix`）**：换行替换为空格；空草稿两端 `trim`；非空草稿若候选以草稿（或 `trimEnd` 后的草稿）开头则剥掉重复前缀，只 `trimEnd`，且若草稿以空白结尾则后缀 `trimStart`；按 code point 遍历截断到 40 UTF-16 code unit（不劈开代理对），再 `trimEnd`。
3. **去重与排序（`decideInputPrediction`）**：confidence clamp 到 `[0,1]`；空白丢弃；`normalizeForDedupe(draft + text)`（小写 + 去掉全部空白）与**最近 2 条真实用户输入**相同则丢弃；候选之间同 key 只保留 confidence 最高者；按 confidence 降序取前 3；`topConfidence >= 0.8` 才 `show`。

#### 2.1.7 模型、替代、缓存与开关（【源码确定】）

- **模型**：会话当前模型选择（`getSessionModelSelection() ?? restoredModelSelection`），无选择回 `unavailable`（`input-prediction-handler.ts:194-205`）。
- **辅助档位**（`workspace-generate-text.ts:150-157`、`auxiliary-model-options.ts:1-14`）：当 `querySource === "input_prediction"` 时 `reasoningLevel = model.optionSpecs.reasoningLevel.values[0]`（公开档位中的最低项，与 Git Commit message 生成同一档），`maxOutputTokens = min(5000, model.maxOutputTokens.max)`。一次 `generateText` 非流式调用。
- **同会话替代**：`inFlight map[sessionId]*AbortController`，新请求先 abort 旧请求，旧请求回 `cancelled`；**没有独立 cancel RPC**，客户端想取消就丢弃回包或发下一次请求触发替代；Host 断开/进程关闭 `dispose()` abort 全部并清空缓存（`input-prediction-handler.ts:44-85`）。
- **LRU 缓存**：跨会话共享 16 条，键 `JSON.stringify([sessionId, revision, normalizedDraft])`（纯空白 draft 归一为空串），命中只替换 `requestId` 不打模型；只缓存非 `unavailable` 且非 `cancelled` 的结果（`:50-73,127-134`）。
- **观测与隐私**：`generateWorkspaceText` 在会话事件日志追加 `ModelRequest`/`ModelComplete` 两条记录（`querySource: "input_prediction"`，不进对话转录），记模型 usage；降级 warn 日志只含事件名、`sessionId`、错误 message，**明确不记草稿和会话内容**（`input-prediction-handler.ts:136-144`）。
- **开关与能力位**（`inputPredictionSwitch.ts:9-22`）：env `ZCODE_REMOTE_INPUT_PREDICTION` **默认开启**（2026-10-23 用户拍板所有渠道默认开，保留 env 作为关闭手段，不设用户可见设置项；`"1"` 开，其他非空值关），hello 能力位 `capabilities.inputPrediction` 与转发门禁共用同一判定。开关关闭时**在发起模型请求前短路**。

---

### 2.2 Claude Code：Prompt suggestions（A 类，CLI/Desktop/VS Code 已量产）

来源：官方文档 https://code.claude.com/docs/en/interactive-mode#prompt-suggestions 、`/settings-reference#promptsuggestionenabled`、`/env-vars`、`/desktop#accept-a-suggested-prompt`、`/costs#background-token-usage`、`/agent-sdk/typescript#sdkpromptsuggestionmessage`；`@anthropic-ai/claude-agent-sdk@0.3.358`（`sdk.d.ts` `SDKPromptSuggestionMessage`）；`@anthropic-ai/claude-code-darwin-arm64@2.1.358` 官方二进制字符串池 + **本地 mock `/v1/messages` 实测抓包**；GitHub issues #106219 / #120036 / #120381 / #122007 等。

#### 2.2.1 触发与跳过条件（【官方文档】+【源码确定】`sdk.d.ts:2436-2451` +【线上包核实】）

- 回合 `result` 消息发出后，后台 fork agent 异步请求（debug 日志 `source=prompt_suggestion`），**每个 turn 最多一条** `prompt_suggestion`，在 `result` **之后**到达（流消费方必须在 `result` 后继续读）。
- 协议类型（`sdk.d.ts:6973-6979`）：`{ type: 'prompt_suggestion'; suggestion: string; uuid: UUID; session_id: string }`（线上实测还带 `written_at` ISO 时间戳）。**实测会话落盘 JSONL 中没有对应的 `user` 消息行**。
- 跳过条件（二进制跳过原因枚举 + `sdk.d.ts`）：
  - `early_conversation`：首轮对话跳过（对应 A 类「上下文太少不预测」）；
  - `last_response_error`：上一轮 API/回复出错跳过；plan mode 跳过；中断的回复去重（`already_requested`）；
  - `cache_cold` / `prefix_not_warm`：prompt cache 不热时跳过；issue #122007 实测一条具体规则：上一轮 `input_tokens + output_tokens + cache_creation_input_tokens > 10,000` 时按 `cache_cold` 跳过（受内部 flag `tengu_chomp_thaw` 控制）；
  - 额度/计费保护：接近或达到套餐用量上限跳过（`CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION=true` 只能解除接近上限暂停，到顶仍跳过）；按 credits 计费模型回复后跳过（v2.1.302）；Team 中 teammate 会话默认跳过；
  - `elicitation_active`（提问/elicitation 卡打开时）、`plugin_declined`（mod 钩子拒绝）；
  - **无人值守退避**：连续无人操作的 turn 前 8 个给建议，之后只在第 16、32…（2 的幂）个给；用户回答权限提问算一次操作；
  - **未采纳退避（unused streak）**：连续 **20** 条未采纳即停止展示并提示 `Showing fewer prompt suggestions · use one to bring them back`（计数器持久化 `~/.claude.json` 的 `promptSuggestionUnusedStreak`，issue #120036 指出用户看到的开关仍显示 on 易引起困惑），采纳一次恢复。
- 打字即 dismiss；Host 有内部控制请求 `prompt_draft_activity` 与 `set_prompt_suggestions_paused`（composer 不在屏幕上时暂停生成，进程内存 boolean 不持久化，多客户端共享同一 CLI 进程时一端 pause 两端生效——`sdk.d.ts`/`core.mjs` 注释明确这是 `@internal` 且不在公开 `Query` 接口上）。

#### 2.2.2 模型、缓存 fork 与真实成本（【实测抓包】+【官方 issue】）

- **模型 = 当前会话主模型**（实测主会话 sonnet-4-5，suggestion 请求也是 sonnet-4-5），官方文档明确不用 Haiku。
- **缓存复用做法**：fork 主会话——`system` 完整继承（含 `cache_control: ephemeral` 断点）、`tools` 完整继承（约 48KB，保持前缀一致）、历史 `messages` 完整继承并在最后一条 assistant 文本块打 `cache_control: ephemeral`，**末尾追加一条 user message** 装 `[SUGGESTION MODE: ...]` 指令；`max_tokens` 实测继承 `32000`、`thinking` 继承主会话配置，但实际输出只有 ~4–11 tokens。压缩后使用压缩后的新上下文（v2.1.268 修复）。
- **真实成本**：计入用户套餐额度或 API 账单（官方文档明确 *counts toward your plan's usage limits or your API costs*）。issue #106219 按 OTel `query_source = prompt_suggestion` 统计：270K 上下文会话中 25 次预测花 **$1.52**（同期 26 次主请求 $3.54），短问答场景成本多出 **43%**，常规编码工作约为其下限 **2.4%–6.9%**。且 transcript 不记录这笔请求，用户难察觉。
- **Prompt 原文 A（2.1.358 两次 mock 抓包实际发出的默认版，逐字）**：

```text
[SUGGESTION MODE: Suggest what the user might naturally type next into Claude Code.]

FIRST: Look at the user's recent messages and original request.

Your job is to predict what THEY would type - not what you think they should do.

THE TEST: Would they think "I was just about to type that"?

EXAMPLES:
User asked "fix the bug and run tests", bug is fixed → "run the tests"
After code written → "try it out"
Claude offers options → suggest the one the user would likely pick, based on conversation
Claude asks to continue → "yes" or "go ahead"
Task complete, obvious follow-up → "commit this" or "push it"
After error or misunderstanding → silence (let them assess/correct)

Be specific: "run the tests" beats "continue". Name things, never their list number or letter: "fix the login timeout", not "fix 2" or "do A".

NEVER SUGGEST:
- Evaluative ("looks good", "thanks")
- Questions ("what about...?")
- Claude-voice ("Let me...", "I'll...", "Here's...")
- New ideas they didn't ask about
- Multiple sentences

Stay silent if the next step isn't obvious from what the user said.

Stay silent if a suggestion could be unsafe or inappropriate — including any sensitive topic (security incidents, credentials, harm, private data). Even when the user is doing legitimate security or cybersecurity work, do not predict potentially unsafe actions.

Format: 2-12 words, match the user's style. Or nothing.

Reply with ONLY the suggestion, no quotes or explanation.
```

- **Prompt 原文 B（二进制字符串池变体，带概率输出与 `" | "` 解析，内部开关分流）**：

```text
[SUGGESTION MODE: Suggest what the user might naturally type next into Claude Code.]

Give the single likeliest message, not the most useful one: a habit of theirs in their exact words, a yes to what you recommended, "done" or "try again" after a step you left to them, the next step to ship finished work, or a status check on running work.

One request, in their voice and language, 1-12 words, no thanks or praise. Don't guess at facts or preferences. Name things, never their list number or letter.

Stay silent if a suggestion could be unsafe or inappropriate — including any sensitive topic (security incidents, credentials, harm, private data). Even when the user is doing legitimate security or cybersecurity work, do not predict potentially unsafe actions.

Reply with ONLY the suggestion, then " | " and the percent chance that their next message asks for the same thing. For example: push it | 35
The chance is low when they have been asking questions, making corrections or writing long messages.
```

（二进制紧邻位置有 `low_chance`、`unrated` 字符串，表明概率低于内部阈值会被丢弃。）

- **代码侧后处理**：二进制相邻拒绝原因枚举：`low_chance`、`unrated`、`multiple_sentences`、`evaluative`、`meta_wrapped`、`has_formatting`、`claude_voice`、`too_many_words`、`too_few_words`、`meta_text`、`prefixed_label`、`typed_only_command`。即强制单句、无 markdown/引号包裹、非夸赞、非第一人称 AI 口吻、无元话语/标签前缀、词数范围（对 CJK 改进过不按空格数词，但 issue #120381 报告单词希伯来语 `"כן"` 仍被误拦）；另有登录/401 报错正则防止把报错引导当建议；「沉默」通过空输出/无建议表达（v2.1.329 修掉显示 `_(no suggestion)_` 占位文本）。

#### 2.2.3 UI、配置与已知坑（【官方文档】+ issue）

- **UI**：仅**空输入且无附件**时显示灰字（VS Code 为灰色斜体）；`Tab` 或 `Right arrow` 填入草稿（可编辑、**不发送**）；开始打字立即替换掉建议；未接受按 `Enter` **不发送**建议；无按词部分接受，Tab 不可单独重绑（#119188）。
- 注意区分：首次打开会话时的静态灰色 starter 命令来自 **git 历史**，不是 LLM 预测。
- 配置层级：
  - `settings.json` `promptSuggestionEnabled`（**默认 `true`**，支持 managed settings；`/config` 的 Prompt suggestions 写它）；
  - env `CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION`：`false` 强制关（**优先级高于 settings.json**），`true`/`1` 强开并绕过退避/接近额度暂停；关闭后门控在模型请求**之前**，0 请求发出；
  - VS Code `claudeCode.promptSuggestions`（默认 true）；Desktop 设置项；managed policy 官方建议 settings 与 env 双写防用户强开；
  - **Agent SDK `Options.promptSuggestions` 默认 `false`**（需 `--print --output-format=stream-json`）；Python SDK `0.2.205` 的 `Message` union 尚未包含 `PromptSuggestionMessage`，解析器把未知 type 丢弃（issue `anthropics/claude-agent-sdk-python#1294`）——说明旁路消息类型在各端解析器里必须显式登记。
- **第三方/隐私门槛**：Bedrock、第三方 provider、关闭遥测（`DISABLE_TELEMETRY`）时不拉 feature flags，默认关闭 `/config` 开关，只能 env 强开（Artemis 无 feature flag 服务，若借鉴此策略要想清楚——报告建议**不做** provider 歧视，统一走本地配置开关）。
- **移动端/跨端 Remote**：手机 Remote Control 仍有多起不显示/跨端同步失败 issue（#97410、#121285）以及 iPad 把建议渲染成回复气泡的 bug（#116517）。

---

### 2.3 OpenAI Codex：CLI TUI 没有，Desktop / Work 有「Composer Predictions」（A 类）

来源：Help Center https://help.openai.com/en/articles/20001601-composer-predictions-in-codex 、功能文档 https://learn.chatgpt.com/docs/features/composer-predictions ；GitHub `openai/codex` HEAD `cfbdbdcc4a6308425c91e70d30fca332f1bdd530`（2026-12-28）源码；`@openai/codex@0.180.0-darwin-arm64` 二进制字符串核查。

#### 2.3.1 产品规则（【官方文档】）

- **只做 A 类**：FAQ 明确 *Can predictions finish a message I've already started typing? No. Composer predictions suggest a complete next message after the model responds. They don't complete text as you type.* 且模型可主动跳过（*The composer may choose to skip a prediction*）。与新会话 starter suggestions 是两回事。
- 形态：单条灰色 ghost text；回答完后数秒内出现（长对话更久），**用户不需要等预测，直接打字即可**。
- **接受交互**：桌面 / 桌面 web 按 **Tab**；移动 App / 移动 web 官方写的是按 **Space（空格）**——但中文输入法空格用于上屏组词，误触风险高。接受后进入消息框成为**可编辑草稿，不自动发送**。
- **成本**：官方承诺符合资格用户**完全免费、不占 usage limits、不消耗 credits**（与 Claude Code 计入用户额度形成鲜明反差）。
- **上下文**：用当前线程对话上下文（含历史工作与上下文里已有的 memory/connected apps 内容），**不会主动检索 memories 或拉取 connected apps 新数据**，memory 关闭也能用。
- **范围与开关**：18+ 与限定套餐；Codex 本地/SSH 线程（cloud 灰度中），ChatGPT Work 桌面/web/移动灰度中；限定主模型清单（GPT-6.x Astra/Sol 等）。符合资格**默认开启**，桌面 `Settings > General > Composer > Show predictions`，移动端按设备各自记忆开关；**Enterprise 也默认开且无管理员总开关**。暂无跨端共享已生成预测（Codex iOS Remote 连 Mac 会话不显示，issue #55927 open）。

#### 2.3.2 开源后端 `thread/sample` 机制（【源码确定】`codex-rs/app-server/src/thread_sample.rs`、`codex-rs/app-server-protocol/src/protocol/v2/thread_sample.rs`）

- CLI TUI **未实现**：`app-server/src/message_processor.rs:1655-1656` 对 `thread/prediction/request` 返回 `method_not_found`，`tui/src/chatwidget/protocol.rs:554` 直接忽略 `ThreadPredictionUpdated`（这两个是远端/预留壳）。桌面实际走 `thread/sample`（或 `thread/fork` + `experimentalPredictionMode`）。
- 专用 RPC：`thread/sample`、`thread/sample/cancel`（参数 `{requestId}`）、通知 `thread/sample/textDelta`（可选流式临时增量，协议注释强调最终 RPC 响应才决定可用性）。
- 参数 `ThreadSampleParams`（`thread_sample.rs:15-46`）：
  - `thread_id`：必须是已加载、非 ephemeral 的**根线程**（拒绝子 agent 线程：`"sample source must be a persistent root thread"`）；
  - `expected_turn_id`：必须是源线程**最新的已完成 turn**（completed/failed/interrupted 均可，不能进行中）；
  - `allow_in_progress_turn`（默认 false）；
  - `prompt`：**由客户端传入的预测指令文本**（生产提示词原文在闭源桌面 App 内，开源库未公开，测试中占位串为 `"Predict"`，此处不编造）；
  - `model`：可选覆盖，**省略继承源线程模型**（`thread_sample.rs:221-227`，测试断言默认等于父模型 `"gpt-5.4"`）；
  - `effort`：可选推理档位覆盖，但**只有 `model.supports_reasoning_effort_updates && provider.is_openai()` 才下发**（`thread_sample.rs:257-259`）——原因是要避免改变 reasoning effort 导致 prompt cache 前缀失效；
  - `stream`、`disable_mcp`（防止预测自己去查 connected apps）、`interrupt_on_cancel`、`turn_trigger`（桌面传 `"composer_predictions"`）等。
- 响应 `ThreadSampleResponse`：`{ source_turn_id, response_id, text: Option<String>, input_tokens, cached_input_tokens, output_tokens }`——**`text` 为 `None` 就是弃权/不展示**；模型若尝试 tool call 或没有文本也归一为 `text: None`。
- 执行原理（顶部注释：*Captures one model response on an inherited ephemeral fork before Core can act on it*）：
  1. 校验源 turn 与记录 `revision = parent_history.history_version()`，`flush_rollout()` 后取最新模型上下文；
  2. `fork_options_from_parent` 继承父配置/工具/历史，置 `ephemeral = true`（不持久化）、插入 `AutoCompactionDisabled`（禁止自动压缩以免改变缓存前缀）、按需 `McpServersDisabled`，`session_source = Custom("thread_sample")`；
  3. 把 `params.prompt` 作为一条 user input 在 fork 上开跑；
  4. **工具零执行拦截**：`SampleInterceptor`（`thread_sample.rs:409-447`）在响应流到达 Core 执行层之前截走读完，随后 `pending().await` 挂起——模型即使发出 tool call 也绝不会执行任何工具，遇到审批/提问请求直接报错；
  5. 限制：`SAMPLE_TIMEOUT = 30s` 硬超时、`MAX_OUTPUT_BYTES = 64KB`；结束后销毁临时 fork。
- **作废与取消**：跑完后**再次比对父线程 `history_version()`，不等则报 `"sample source changed"` 直接丢弃**（`thread_sample.rs:382-389`）；`thread/sample/cancel` 或取消当前 JSON-RPC 请求触发 `CancellationToken`；客户端断开走专门清理 scope。
- 桌面 Electron 端（据 issue #59069 对 Windows MSIX 包离线分析的记录）：QueryClient key `(host, thread, latest turn)`，`staleTime/gcTime = Infinity, retry = false`；控制器含跨触发器去重、in-flight 复用、取消传播、采样率跳过与内容审核（moderation）解析器——说明闭源桌面在 `thread/sample` 之上还有采样与资格审核层（【规格建议】/issue 证据，非官方源码）。

---

### 2.4 其他产品核查结果

| 产品 | A 类（回合后预测下一条） | B/C 类与证据 |
|---|---|---|
| **Cursor** | **明确不做** | 官方论坛主题 `https://forum.cursor.com/t/174190.json`（2026-10-09）团队成员 Colin 逐字回复：*“We’ve tried this exact kind of empty-box next-prompt suggestion before. It isn’t something we’re shipping right now. One big reason is the trade-off: a good suggestion means an extra model call at the end of every turn, which adds cost for everyone, including people who never accept one.”* Tab/NES 是代码编辑预测。 |
| **Gemini CLI** | 无 A 类 | 有 B 类源码但**写死关闭**：`packages/cli/src/ui/hooks/usePromptCompletion.ts:47` `const isPromptCompletionEnabled = false;`。即便开启：trim 后 ≥5 字符、非 `/` 非 `@`、光标在末尾、`250ms` 防抖；模型别名 `prompt-completion` → **`flash-lite`**、`temperature: 0.3`、`thinkingBudget: 0`（`defaultModelConfigs.ts:185-195`）；要求响应以原文开头，目标 10–20 字符。 |
| **OpenCode** | 无 A/B | 核查本地 `$OC`（`b020f10`）与最新 HEAD（`297acd6`，2027-01-01）：`prompt_suggestion`/`promptSuggestion`/`nextPrompt`/`suggestedPrompt` 零命中；`suggested` 只是命令面板排序标记，`followUpBehavior` 是 queue/steer 设置。 |
| **Cline / Roo Code** | 无 A | C 类 `ask_followup_question` 工具（`follow_up` 强制 2–4 项，Roo `FOLLOW_UP_PARAMETER_DESCRIPTION`）：单击直接发送且保留原草稿、Shift+单击追加到草稿；Roo 开启 auto-approve 后有 **60s 倒计时自动选第 1 项**（打字暂停，`src/core/auto-approval/index.ts:69`）。 |
| **GitHub Copilot** | CLI 无 A（1.0.129 二进制字符串 0 命中，`copilot-sdk#2565` 仍是提案） | VS Code Chat 有 C 类 follow-up chips：扩展回调 `IChatAgent2.provideFollowups`（`chatAgents.ts:96`）提供，非统一 LLM 预测；点击按 `message` 直接发起请求（`chatInputPart.ts:3961` `.interactive-input-followups`）。 |
| **Windsurf / Amp / Aider** | 均无 A | Windsurf `llms-full.txt` 无；Amp 的 `Next Up` 是侧边栏推荐下一个 thread；Aider `--suggest-shell-commands`（默认 true）只是主回复里的 bash 代码块弹确认执行。 |

---

### 2.5 横向对比总表（A 类核心三家 + ZCode）

| 维度 | ZCode `inputPrediction` | Claude Code Prompt Suggestions | Codex Composer Predictions |
|---|---|---|---|
| 支持模式 | **A（空草稿）+ B（草稿续写）** | 仅 A | 仅 A（明确拒绝 B） |
| 触发发起方 | **客户端按需 RPC**（服务端无 turn-end 钩子） | 服务端 `result` 后自动生成，`prompt_suggestion` 旁路消息推送 | 客户端/Host 在最新 turn 完成后调 `thread/sample`（另有预留 `thread/prediction/*`） |
| 展示候选数 | 响应最多 3 个，UI 只展示 top 1 | 1 条 | 1 条 |
| 最少上下文 | 空草稿 ≥2 真实用户轮；续写 ≥1 轮 | 首轮跳过（`early_conversation`） | 需有最新已完成 turn，根线程 |
| 模型 | 会话当前模型 | 会话当前主模型 | 默认继承源线程模型（可 `model` 覆盖） |
| 上下文与缓存策略 | 最近 6 轮用户全文+助手 800 字（总 ≤6000 字符），工具输出不进；独立 system prompt | **完整 fork 历史+tools+system**，最后 assistant 打 `cache_control`，尾部追加 user 指令 | **`ephemeral` fork 完整继承父历史与工具**，尾部追加 `prompt`，禁自动压缩，保留工具声明以保前缀 |
| 推理档与输出参数 | **最低公开推理档**，`maxOutputTokens ≤ 5000` | 实测继承会话 `max_tokens: 32000` 与 thinking | `effort` 仅在支持 `supports_reasoning_effort_updates` 的 OpenAI 模型覆盖 |
| 输出格式与过滤 | JSON 3 候选带 confidence，top ≥ **0.8** 才 show；40 UTF-16 字符上限；最近 2 条用户输入去重；容错剥 fence/think | 裸文本一行或空串（另一变体 `text | 概率%`）；2–12 / 1–12 词；代码侧 11 类拒绝原因（多句/markdown/夸赞/AI 口吻等）；安全敏感沉默 | 客户端 prompt 未公开；`text: null` 弃权；工具调用不执行且视为 `None` |
| 超时 | **20s**（客户端建议 25s） | 未公开固定值（复用主模型请求超时体系） | **30s** 硬超时，64KB 输出字节上限 |
| 并发/作废 | 同 session 单 in-flight 新替旧（`cancelled`）、`requestId`+`revision` 校验、16 条 LRU（按 `[sessionId, revision, draft]`） | 打字 dismiss、`prompt_draft_activity`、`set_prompt_suggestions_paused`、unused streak 20 退避、cache 冷跳过、额度保护 | 跑完校验父 `history_version` 不变否则 `sample source changed` 丢弃、`thread/sample/cancel`、断连清理 |
| 持久化 | 不进对话转录（事件日志仅 ModelRequest/ModelComplete usage 记录） | **不写 JSONL user 消息**，独立 `SDKMessage` | `ephemeral: true` fork 不落正式会话，RPC 响应返回 |
| 桌面接受交互 | 桌面未接入 | **Tab 或 →** 填入草稿不发送；打字清除；未采纳按 Enter 不发送 | **Tab** 填入草稿不发送；打字不等建议 |
| 移动交互 | 灰字**点一下采纳**写入 `draft + text`（规格建议） | Remote 支持不稳（多 open issues） | 官方写 **Space**（中文输入有误触风险）；ChatGPT Work 移动灰度 |
| 默认开关与成本归属 | 默认开（env 可关，无设置 UI） | 默认开（用户承担 API/套餐费用，第三方 provider/无遥测默认关需 env 强开） | 默认开（**OpenAI 承担成本、不占用户额度**，无管理员总开关） |

---

## 3. Artemis 现状与代码级挂点事实

以下均已在 Artemis `8a4e5b1` 源码中核实。

### 3.1 Execution / Turn / Inbox 语义与触发锚点（重要术语差异）

`GLOSSARY.md`：
- **Draft**（`:17`）：只存在客户端内存（另持久化到客户端本地 `composer.json`），首个 prompt 前没有服务端 session。**新会话草稿页在服务端还没有 session，因此服务端预测接口天然不能覆盖「首条 prompt 之前的草稿页」**——ZCode/Claude 的上下文预测也要求已有会话轮次，首屏静态 starter 是另一回事。
- **Execution**（`:21`）：一次忙碌周期，`execution.started` 开始，以唯一终态事件（`execution.succeeded` / `execution.failed` / `execution.interrupted`，`protocol/event.go:93-99`）结束；**一个 execution 可以消费多个 inbox item**。
- **Turn**（`:24`）：一个被投递/消费的 inbox item 触发的工作，`inbox.delivered` → `inbox.consumed`，`inbox.consumed` 写入点 `internal/agent/execution.go:404` 附近。

由此产生一个**必须注意的触发语义差异**：
- Claude Code / Codex 的一轮就是 agent 跑完到空闲；而 Artemis 若用户在队列里排了多个 prompt 或发了 steer，一个 execution 内会有多个 turn 连续跑。
- **A 类「下一条提示词」只在会话真正空闲、用户面临「接下来输入什么」时有意义**。若在 turn 刚 `inbox.consumed` 但队列里还有 3 条排队 prompt 时弹出「下一条建议」，会干扰 queue 语义。
- Artemis 现有后台任务的两个现成挂点：
  - `execution.succeeded` 后触发 `scheduleTitle`：`internal/agent/agent.go:1227-1228`（**整段忙碌结束才触发**，最接近「会话空闲」）；
  - 每个成功 turn `inbox.consumed` 后触发 `scheduleMemoryExtraction`：`internal/agent/execution.go:404`（逐 turn 触发）。
- **挂点建议**：若走按需查询（ZCode 路线），客户端自然在「会话空闲（非 running、无 pending permission/question、队列未在推进新 item）且输入框为空」时发起查询，服务端只需校验该 session 当前不在执行中/无活跃 execution 或绑定当前最新 durable seq，根本不需要在 actor 循环里加钩子。若走服务端主动生成，应挂在 `execution.succeeded`（会话空闲）而非逐 turn 的 `inbox.consumed`。

### 3.2 模型选择、辅助档位与 `providerStream` 纯度

- **会话当前模型**：`internal/state/session.go:39-48` `Session.Model` 是 `provider/model#variant`（已含思考等级 variant）；为空时回退 agent profile / 全局 `Settings.Model`。`SetSessionModel`（`:191`）写 `session.model.changed` 持久化。注意模型与思考等级是**成对约束**（`internal/definition/definition.go:48-85` `ModelReference()`、`internal/daemon/models.go:204-224` `validateModelPair`）。
- **直接单次模型调用、绕过 agent loop 的现成范式**：
  - 标题生成 `internal/agent/title.go:64-138` `generateTitle`：解析隐藏 `title` agent 的 system/model（回退 `r.opts.Model`），组 `provider.Request{ Model, WorkspaceID, System, Messages: [...], MaxOutputTokens: titleOutputLimit(768), Options: { ReasoningEffort: "low" } }`，调 `r.providerStream`，失败只 `slog.Warn` 对用户静默，goroutine 计入 `r.wg`、父 ctx 为 `r.ctx`（`scheduleTitle` `:30-62` 带同 session 去重）。注意 title 每 session 只生成一次且跳过子会话。
  - 记忆提取 `internal/agent/memory_extraction.go:511` `memoryExtractionModelParams`：**已有「从模型 variant 列表选最低档或回退 base model + `ReasoningEffort: "low"`」的现成实现**（通过 daemon 注入的 `MemoryModelOptions` 或去掉 `#variant` + low），以及每 session 1 running + 1 latest pending、取消会话/工作区清理等模式可借鉴。
- **`providerStream` 纯度已核实**（`internal/agent/hooks.go:650-666`）：它只是把 ctx 包上 `HTTPHookScope{SessionID, Agent, ProviderID, ModelID, Variant, Kind}`（触发 `SessionModelRequest` hook，可改 headers/BaseURL 等）后直接 `r.opts.Provider.Stream(ctx, request)`。**它本身不产生任何 session 消息、`message.delta` 或 SSE 事件**——只要预测函数像 title/memory 那样只读 `stream.Next` 收集文本、不写 store、不 publish delta，预测文本就**绝不会流进正常 transcript**。
- 新增 `hook.SessionRequestKind` 枚举值（现有 `primary/compaction/title/generate/memory_extraction` 在 `internal/hook/session.go:77-82`），例如 `RequestKindPromptPrediction = "prompt_prediction"`，便于 HTTP hook、模型请求观测与 usage 归属区分（注意检查 hook 事件 schema 白名单与测试枚举覆盖）。
- **三家 provider 协议与 prompt cache 现实**（【源码确定】）：
  - 支持 `openai-chat`、`openai-responses`、`anthropic-messages` 三种协议（`internal/provider/provider.go:21-25`），适配器在 `internal/provider/wire/{openaichat,openairesponses,anthropicmessages}/`，路由与凭证注入在 `internal/provider/registry/registry.go`（凭证从 state DB `credentials` 表读取，ADR-0013）。
  - **`grep -rni "cache_control\|ephemeral" internal/provider/` 为 0 命中**：Artemis 的 Anthropic 适配器目前**没有显式打 `cache_control` 断点**的能力（也未发现 prompt caching 断点注入逻辑）。这意味着 Claude Code 的「在继承历史最后一条 assistant 块上打 `cache_control` + 尾部追加指令 → 全量历史缓存命中」在 Artemis 上**不能直接兑现**（Anthropic 不打断点不享受显式 ephemeral cache read，复制完整历史 + tools 会变成每次全量 input token 计费！）。OpenAI 系虽按前缀自动缓存，但 Claude fork 法若改动尾部 `max_tokens`/thinking 或前缀不一致同样可能失配。
  - **结论**：在 Artemis 现有 provider 层上，**ZCode 式「固定 system prompt（前缀稳定）+ 有界 6 轮上下文（≤6000 字符）+ 低推理档」的单次调用**在成本、延迟、跨三家协议一致性上远比照搬 Claude/Codex 全量 fork 可控。若未来单独给 Artemis 做 prompt cache 断点工程，再评估全量 fork 不迟（列为非目标）。

### 3.3 协议与 SSE 链路：两条路线的改造成本

- **事件 envelope 是自由格式**：`api/openapi.yaml:3866` `EventEnvelope.type` 是自由 `string`、`data` 任意 JSON（ADR-0026 明确记录此事实）：
  - **新增 transient SSE 事件不需要改 `api/openapi.yaml` / `make gen`**，只需改 `protocol/event.go`（常量 + payload struct + `latestVersions` + `DecodeEventData` switch），以及 `clientcore` 消费投影（`internal/clientcore/events.go:25 applyEventLocked` 等）。注意 `latestVersions` 版本覆盖测试与「未知版本标 Stale」语义（`reduce.go:330-333`）。
  - **新增 REST 端点需要改 `api/openapi.yaml` + `make gen`**（ogen 生成 `protocol/oas_*.go`），然后实现 daemon handler（生成接口方法），再在 `clientkit` 加 typed 方法供 UI 调用。链路范例：`GenerateSession`（`api/openapi.yaml:1556-1591` → `internal/daemon/session.go:447`）。
- **Transient 事件的投递与去重事实**（`internal/state/broker.go`、`internal/daemon/stream.go`、`internal/clientcore`）：
  - `state.NewTransientEvent(type, sessionID, workspaceID, version, data)`（`broker.go:193`）+ `Store.PublishTransient`（`:207`）只投 live 订阅者，**不进 SQLite 日志、无 seq、不重放**；必须填 `sessionID` 才会进 `bySession` 路由（`broker.go:282-291`）。
  - Daemon 两条 SSE 流都会发 transient：全局 feed `GET /api/v1/events`（`stream.go:69`，live-only）和会话流 `GET /api/v1/sessions/{id}/log?follow=true`（`:103`，先 replay durable 到 watermark 再 follow，transient `Seq==0` 不推进 watermark）。因此客户端**同一 transient 可能从两条流各收到一次**，`clientcore` 用 `sessionState.firstTransient`（事件 ID 去重，上限 1024，`internal/clientcore/server.go:116`）去重。
  - 断线期间 transient 丢失：`clientkit` 重连是重新 `Sync` 拿快照（`SessionSync.Watermark` = 当时最大 durable seq）再 attach log；`clientcore` 对 transient 失效的既有补救是重连时 bump 所有 settings stamps（`reduce.go:404`）。
  - **对预测的影响**：建议本就是「几秒不采纳就过期」的易逝品，**断线丢失完全可接受、不值得为它落 durable 日志或塞进 `SessionSync`**（塞 `SessionSync` 反而增加快照 schema、SQLite/内存驻留与跨会话清理成本）。这支持两条路线：按需 RPC 响应（最简单，无流语义），或 transient 事件广播（跨端同步看到同一建议，但需容忍某端收不到）。
- **客户端可用的版本锚点（`revision` 等价物）**：`SessionSync.Watermark`（`protocol/oas_schemas_gen.go:17629`，int64 最后 durable seq）以及 `clientcore` session 投影持续跟踪的 `appliedSeq`（`reduce.go:335-350` 按 `appliedSeq` 去重 durable 事件）。把 `appliedSeq`（或 session head seq）作为请求里的 `revision` / `expectedSeq`：请求时带上、服务端返回时再校验当前 session durable head seq 未变、客户端展示前再校验本地 `appliedSeq` 与聚焦 `sessionID` 未变，就能覆盖 Codex `history_version` 检查的全部价值，且零新表。

### 3.4 上下文取材与「真实用户轮」判据（Artemis 现成规则）

- `internal/state/conversation.go:441 ListMessages` **会读整会话所有消息与附件**进内存（`messageSelect ... WHERE session_id = ? ORDER BY created_ms, id`）。按 ADR-0020 内存纪律与避免大上下文分配，**不应在每次预测都全量 `ListMessages`**，建议新增一个轻量 store 尾部查询（SQL 按 role/时间倒序或先查最近 user 消息边界再取对应 assistant 文本，且 `messageNotices` 也只取涉及行；`internal/state/instruction.go:171 MessageNotices` 目前也是全量 map，可一并加 bounded 版本或 SQL `LEFT JOIN`/子查询直接取 notice 列）。
- Artemis 区分「真实用户输入」的现成字段与常量：
  - `Message.Role == protocol.MessageRoleUser && Message.Status == protocol.MessageStatusComplete`；
  - `MessageNotice`（`protocol/event.go:320-333`）：`"synthetic"`（**压缩摘要、后台工作转后台注入提示、read 懒加载指令提醒等都是 synthetic**，`compaction.go:604/731` 已用 `notice != synthetic` 作真实用户判据）、`"restart"`（崩溃恢复续跑提示）、`"location"`（session move 位置通知）——预测上下文应**只取 `notice == ""` 的真实用户输入**，与 compaction 的口径一致；
  - `Message.Source`（`conversation.go:54-58`）：`"automation:<runID>"` 表示定时 Automation 注入的 prompt，普通用户输入为空串——排除 `Source != ""`（或以 `inbox` source 为准）可避免预测「自动化提示词的下一句」这种怪东西；session 本身是 Automation 会话也可直接不触发（见 3.6）。
  - assistant 侧取 `Role == assistant && Status == complete` 的非空 `Text`（忽略 reasoning 字段 `Message.Reasoning` 与工具调用参数）。隐藏 synthetic user 行不算轮次起点也不截断 assistant 归属（与 ZCode 修复的 bug 同理，Artemis 的 `synthetic` 通知同样夹在 prompt 和回答中间，必须跳过它们去找最后一条 assistant 文本）。

### 3.5 Composer、草稿作用域与 MyGo 约束（坑点密集）

- **桌面 composer**：`internal/ui/composer.go`
  - 编辑器 `richtext.EditorBase` 构建在 `:730-748`：`Placeholder: co.placeholder(c)`（`co.placeholder` 在 `:999`，现有 running / history / fresh 三态文案），`OnKey: co.onKey`（`:1273`），容器 `well`（`:713-752`）的子节点顺序为 `queueEditBar` → `attachmentChips` → `editor (MinHeight 40)` → `action row`。slash / mention 浮层通过 `slashOverlay` / `fileMentionOverlay` 挂在卡片上方（`:769-775`）。
  - 键盘优先级（`co.onKey` `:1273-1329`，只在编辑器持焦时触发）：
    1. `@` 文件提及面板激活时：先消费 `Esc`、`Up/Down`、`Tab`（选中）、`Enter`（选中不发送）；
    2. `Backspace` token 删除；
    3. `Escape`：slash 面板激活则 `slashDismissed`，否则返回 false（继续冒泡到 window shortcut `composer.go:639-641`：状态 popover 打开先关 popover，否则 **stop run**）；
    4. `Up/Down`：slash 激活移动选择，否则 `recallHistory`；
    5. **`Tab`：slash 有候选则 `chooseSlash`，否则返回 false（当前 Tab 空闲）**；
    6. `Enter`：slash 有候选则选中，否则 `send`；
    7. `Cmd/Ctrl+Enter`：modifiedDelivery（steer/queue）。
    - `KeyRight`（→）**当前未拦截**，直接移动光标。
- **MyGo v0.11.1 richtext 渲染事实**（`$MYGO/ui/richtext/view.go:19-95`、`paint.go:48-54`）：
  - `Placeholder` **仅当 `v.shown.Len() == 0 && v.compose == ""` 时绘制**（`v.compose` 非空即中文输入法正在拼字 composition 时也不画！天然满足「打字/拼音输入中立即隐藏灰字」），颜色固定 `look.Muted`（`TextMuted` token），无 `PlaceholderColor`。
  - 无 ghost decoration / inline suffix 绘制 API；`Spans` 只能改已有 run 样式不能追加文本。要在**非空草稿后面**画灰字续写（B 类）只能自绘 `DrawOver` 并自算 caret/文本宽度坐标——成本高且跨字体度量易漂（项目记忆多次踩过字体度量坑）。
  - **推论**：纯 A 类（草稿为空才显示）用动态 `Placeholder` 零自绘即可画出框内灰字；**B 类（非空草稿灰字续写）在 MyGo 现状下成本高、不建议首期做**。若做 B 类，UI 形态应改为输入框上方的建议胶囊/chip（点击把后缀拼入草稿），而不是强行画框内灰字。
- **草稿作用域坑（重点！）**：桌面与移动的草稿持久化 `composer.json`（`internal/ui/composer_store.go:29-75`、`internal/mobileui/composer_store.go:20-70`）**key 是 workspace ID 而不是 session ID**——同一 workspace 内切换不同 session，composer 文本草稿共享同一 scope（`syncComposerScope` `:250-295`）！而预测是按 **sessionID** 生成的。后果与对策：
  - 因为 A 类只在草稿为空时显示，切 session 时若草稿非空天然不显示 A 类；但**在途预测响应回来时，用户可能已切到同 workspace 的另一个 session**。因此客户端必须记录请求发出时的 `sessionID`，回包时校验 `当前聚焦 sessionID == 请求 sessionID` 且当前草稿仍为空才展示，否则直接丢弃。
  - 草稿页（无 session 的新任务页）不发起预测（首屏静态推荐不属于本功能）。
- **移动端 composer**：`internal/mobileui/composer.go:958-974` 同样用 `richtext.EditorBase` + `co.placeholder(c)`（`:1132`）。`mobileui` 的 `onKey` 只处理 `@` 面板键与 `Up/Down` 历史（`composer_store.go:308-323`），slash 面板靠点击行或 `OverlayShortcut` Esc。**软键盘没有 Tab 键**；Codex 官方在移动端用 `Space` 接受对英文用户可行，但对中文拼音输入法空格=组词上屏是灾难（且空输入框里拼音 composition 未上屏时 space 选第一个候选词，用户根本不是在「采纳建议」）。因此移动端采纳**必须有点击入口**：
  - 形态 a（最接近 ZCode 手机规格）：灰字画在空输入框 `Placeholder` 中，同时在输入框内右侧（或 action row 附近）提供一个可点的采纳按钮/热区，或直接点击灰字区域把预测文本写入草稿；
  - 形态 b：在 `well` 内 editor 上方（与 `attachmentChips` 同级的位置）放一条紧凑的可点击建议胶囊/行（`clientui` 胶囊样式），点击填入草稿。形态 b 在桌面和移动端行为完全统一、不需要任何自绘热区坐标计算。

### 3.6 后台任务边界、配置、ADR 与安全约束

- **应排除的会话/运行状态**（参照 `memory_extraction.go:117-140` 与 title 的成熟先例）：
  - 子 agent 会话：`session.ParentID != "" || session.Depth != 0`（与 Codex 拒绝非根线程一致）；
  - Automation / headless：自动化触发的 turn（`Message.Source` 带 `automation:` 或 `InboxSourceAutomation`）、headless `artemisd run`（`cmd/artemisd/run.go:214` 设置的 `SuppressMemoryExtraction` 模式；预测若做成 `agent.Options` 注入能力，headless 默认不注入即可像 `TitleContext == nil` 那样自然 no-op）；
  - 会话正在执行（非空闲）、等待权限审批（pending permission）、等待 `question` 工具回答（pending question，已有交互选项在屏幕上）、队列已有待投递 steer（steer 优先于预测建议）、刚发生过 API/回复错误或用户刚中断——这些状态下预测没有价值甚至误导（Claude 跳过 `last_response_error`、`elicitation_active` 同理）。
- **配置与设置页现状**：
  - `config.Settings`（`internal/config/config.go:359-384`）顶层键 camelCase，白名单在 `internal/config/jsonc.go:172-185 normalizeKey`（未知键报 `CodeUnknownKey` 并丢弃），默认值在 `DefaultSettings()`（`config.go:397-432`），解码在 `internal/config/decode.go:16`——**新增配置键这三处必须同步改**。
  - OpenCode 的 `small_model` / `smallModel` 已映射到 `agents.title.model`（`normalize.go:64-72`）——即 Artemis 没有独立的 small/fast model 概念。
  - 配置写入 API 的窄白名单：`internal/config/manager.go:66-76 patchAllowlist` **实际只有 4 个键：`model`、`defaultAgent`、`shell`、`updateChannel`**（本报告已逐行核实），`Manager.PatchGlobal`（`:369`）与 `validatePatch`（`:802`）负责校验。若要在设置页开关提示词预测，需把新键加进 `patchAllowlist` + `validatePatch`，`clientkit` 的 `ConfigPatchValues`（`internal/clientkit/settings.go:292-311`）目前只有 `Model`/`DefaultAgent` 也要扩字段（改 OpenAPI `ConfigPatch` schema + `make gen`）。
  - 客户端感知配置变化：已有现成 `config.updated` transient 事件 → `ServerCore.ConfigStamp()` +1（重连时 `bumpAllSettingsStampsLocked` 兜底），设置页用 `ConfigStamp` + `FetchGate` 重取（ADR-0026，`settings_agents.go:276-282` 范例）。
  - 设置页位置：配置页已删，「默认模型」在「智能体」设置页顶部「默认」卡片（桌面 `internal/ui/settings_agents.go:264-330 agentDefaultsCard`，移动 `internal/mobileui/settings_agent_defaults.go:18-55`），单 agent model/thoughtLevel 覆盖在 `agentOverridePicker`。预测开关（及可选的预测模型覆盖，如果做）放该卡片或同页一个开关行最贴合现状；文案只写标签（如 `提示词预测` / `Prompt predictions`），说明放 hover Tooltip，遵守 CPY-04/CPY-07。
- **ADR 与安全红线**：
  - **ADR-0040**（取消默认预算/容量 cap）：预测的超时 20s、上下文字数、40 字符、缓存 16 条等**硬参数做成包内常量或 `agent.Options` Go-only 旋钮**（与 ADR-0035 delta 合批、title 常量完全一致），**不进 config schema、不加新 limits 键**。
  - **ADR-0042「永不可关」只针对持久记忆**，不能外推到提示词预测——预测每次调用都花用户自己的 API 钱，必须有能真正短路请求（0 次 provider 调用）的开关。
  - **ADR-0002 / SEC-2 / SEC-11**：若配置允许项目级设置，项目配置只能收紧不能放宽、不能引入带凭证的自定义远端 provider 或改变凭证路由（最简单做法：预测开关/模型覆盖只允许 **global scope**，项目层设了给 `CodeScopeViolation` 或直接不支持，杜绝项目仓库偷开/改道预测请求）。
  - **ADR-0013 / SEC-1 / SEC-4**：凭证只在 provider registry 发请求时读取；预测 prompt 不含凭证；slog 与 telemetry **绝不记预测候选文本、用户草稿、会话上下文原文**（参考 ZCode warn 日志只记 `sessionId` + 错误码/message 与项目 SEC-4 截断脱敏）。
  - **SEC-15 / ADR-0030 遥测**：span/metric 属性有固定白名单，payload 键（`prompt`/`input`/`output`）永远被丢弃。若给预测加埋点，只记固定枚举（如 `kind=prompt_prediction`、decision 结果计数）或纯数值耗时/usage token 数，绝不把建议文本写进 label/span attribute。
  - **不落库、不进导出、不进模型主上下文**：预测结果不进 `message.created`、不写 durable 事件、不进 `SessionSync.Messages`、不进 session export/import。
  - **i18n / designlint**：所有 UI 文案走 `msg()`，键加进 `internal/clienttext/locales/en.json` 与 `internal/clienttext/locales/zh-Hans.json`（注意真实路径在 `internal/clienttext/locales/`），跑 `make test-i18n`；间距/颜色/字号遵守 `make designlint`，用 `clientui` token。
  - 另外提示词本身要考虑一条安全规则（Claude 提示词里有、ZCode 没有）：建议用户做**敏感/危险操作（凭证外泄、攻击命令、破坏操作）时宁可不预测**，避免 ghost text 把危险命令预填进输入框诱导用户误按发送。

---

## 4. 设计方案对比与推荐（技术决策建议）

### 4.1 路线 A：按需只读 REST 查询（ZCode 式） vs 路线 B：服务端 turn 后主动生成 + SSE 广播（Claude 式）

| 维度 | 路线 A：按需 REST 查询（推荐） | 路线 B：服务端主动预测 + transient SSE 广播 |
|---|---|---|
| 触发逻辑 | 客户端决定何时问（空草稿空闲立即问、或手动刷新/聚焦时问），服务端只响应查询 | 服务端在 `execution.succeeded` 钩子自动起后台 goroutine 调模型并 `PublishTransient` |
| 协议改动 | `api/openapi.yaml` 加 1 个 POST 端点 + `make gen` + daemon handler + `clientkit` 方法；**不改 `protocol/event.go`、不动 SSE** | 不改 OpenAPI；改 `protocol/event.go` 加事件 + `clientcore` 投影状态与重连清理逻辑 + UI 订阅投影变化 |
| 多客户端/跨端一致性 | 各端问各端的，靠 `(sessionID, seq, draft)` 缓存与同 session 在飞去重避免重复打模型；**A 类只关心空草稿，各端草稿都为空时结果天然一致** | Server 只生成一次，所有订阅端同时收到；但各端本地草稿是否为空并不相同，推给非空草稿端只能丢弃 |
| 重连/恢复 | 客户端重连或回到前台时按需重新查询（有 `(sessionID, seq, "")` LRU 缓存则秒回缓存，不打模型） | transient 不重放，断线必丢，需要额外「客户端重连后补拉/重触发」逻辑才能补齐 |
| 请求取消/替代 | HTTP 请求 ctx 天然可取消：客户端草稿变化/切会话/发新消息直接 cancel HTTP 请求 + 服务端同 session 新请求 abort 旧请求 | 需要额外发明 cancel RPC 或依赖「下次 turn 自动替代」，客户端单纯关闭输入框停止展示时后台模型还在烧 token |
| 服务端复杂度 | 无 actor 钩子、无 SSE 事件版本管理、无投影缓存驻留；一个 per-session in-flight map + 小 LRU（挂 manager 清理，遵守 ADR-0020） | 需接进 `Runtime` 生命周期、跟踪取消会话、给 `clientcore` 加投影字段与失效清理、处理多流重复去重 |

**推荐路线 A（按需只读 REST 查询）**。理由：
1. 贴合 Artemis 的「草稿是客户端私有状态（且 workspace 级共享）、server 只拥有会话历史」架构（`GLOSSARY.md:17`）——客户端最清楚当前草稿是否为空、是否正在打字、输入框是否在屏幕上（Claude 后来专门补 `set_prompt_suggestions_paused` 控制接口，正是因为服务端主动推不知道前端 composer 在不在屏幕上；按需查询从根上没有这个矛盾）。
2. 请求-响应 + ctx 取消天然解决「用户开始打字/切走/关闭窗口后还在烧模型 token」的问题；无需 cancel RPC。
3. 不碰 SSE 事件版本表与 `clientcore` 会话投影，不引入 transient 重放问题；测试面小、可控。
4. 跨端重复打模型的顾虑用服务端 `(sessionID, revisionSeq, normalizedDraft)` 16 条 LRU + 同 session single-flight 在途复用/替代就能压住（同一 turn 空闲期多台设备同时空草稿问一次，结果完全确定时直接共享结果）。注：「模型采样不确定性导致不同端不同建议」对 A 类无伤大雅——建议只存在于各自输入框里，用户接受才成为自己的 prompt。

### 4.2 推荐的接口与数据结构（以「纯 A 类」为基线，若拍板含 B 类只需带上非空 draft）

- 端点：`POST /api/v1/sessions/{id}/prompt-prediction`（或挂在 workspace 下与现有 session 路由一致——实现时对齐 `api/openapi.yaml` 现有 session 子资源路径风格）。
- 请求字段：
  - `revision`（int64，必填）：客户端当前 session 已应用的 durable seq（`appliedSeq` / watermark），用于缓存键与过期校验；
  - `draft`（string，可选，≤4000 字符）：纯 A 类下客户端只在草稿为空时传 `""`；若支持 B 类则传当前草稿。建议协议字段直接保留 `draft`（像 ZCode 一样），服务端按是否为空选模式——首期即使 UI 只做 A 类，协议字段留好也不返工。
  - `requestID`（string，可选，≤128）：客户端请求号，原样回显。
- 响应字段（`decision` + `candidates` 数组保留 ZCode 形状，UI 只消费 `candidates[0]`）：
  - `decision`：`show` / `suppress_below_threshold` / `suppress_no_context` / `unavailable` / `cancelled`；
  - `candidates`：`[{ text, confidence }]`（0..3，`text` 为直接可拼接的后缀/整条）；
  - `topConfidence`、`requestID`（可选回显）。
- 错误与降级：与 ZCode 一致——服务端内部失败（provider 超时/网络/解析失败/开关关闭/session 不存在/正在执行中）全部归一成 200 + `decision: "unavailable"`（或 `suppress_no_context`）返回，不抛 500 弹错误 toast；只有鉴权/参数校验失败走正常 HTTP 错误。客户端任何异常/超时一律视为无建议，不弹提示、不重试。
- 服务端执行要点：
  - 校验开关开启（0 请求短路）→ 参数归一（空白 draft 视为 `""`）→ 查 LRU（键 `[sessionID, revision, draft]`，容量 16 条常量，放 Runtime 或 daemon 级带 mutex 的小 struct，随 runtime 销毁）→ **同 session 替代/取消旧的 in-flight**（map[sessionID]context.CancelFunc + 请求代次号）→ 校验 session 存在且 `ParentID=="" && Depth==0` → 校验会话空闲（无活跃 execution / 无 pending permission / 无 pending question）→ 读尾部真实用户轮（新 bounded store 查询）与最近 2 条真实用户输入原文用于去重 → 判轮数下限（A 类 ≥2 轮，B 类 ≥1 轮）→ 组上下文与 prompt。
  - **调用模型**：`provider.Request{ Model: sessionModel, WorkspaceID, System: prompt, Messages: [user: context...], MaxOutputTokens: <常量，如 1024 或 5000>, Options: provider.RequestOptions{ ReasoningEffort: "low" } }`，用 `r.providerStream(ctx, sessionID, agentID, hook.RequestKindPromptPrediction, req)` 读取完整文本（注意：`provider.Request.Messages` 里若把 system 单独传 `System` 字段，user 放一条 `role=user` 即可，避免以 assistant 结尾触发 Anthropic prefill——title.go:143 注释专门提到过 Anthropic 把末尾 assistant 当 prefill 的坑）。不设工具（`Tools` 为 nil），若模型仍返回 tool_use finish reason 则不执行工具、按解析失败处理。
  - **模型与 variant 选择**：基线 `session.Model`（已含 `#variant`）；若该 variant 推理档较高或要带 `ThoughtLevel`，参考 `memoryExtractionModelParams`（`memory_extraction.go:511`）选择模型可用 variant 列表中最低档，否则 `ReasoningEffort: "low"`（若模型/协议不支持 low 由 registry/adapter 现有 variant 映射处理）。**不引入新的全局 small model 配置概念**；若用户以后想单独指定预测模型，再考虑隐藏 agent 或独立 config 键。
  - **超时**：总超时 20s 常量（`context.WithTimeout`），客户端 HTTP 超时建议略长（如 25s，ZCode 做法）；ctx 同时响应 HTTP 客户端断开与同 session 替代 cancel。后台 goroutine 若派生自请求 ctx 则不泄漏（请求结束即取消），进程关闭随 `r.ctx` 取消。
  - **完成后二次校验**：返回前检查请求 ctx 未取消，且当前 session durable head seq 仍等于请求的 `revision`（若变了说明会话期间来了新消息/新 turn，直接回 `cancelled` 或不缓存返回）——Artemis 版 `sample source changed` 检查。

### 4.3 提示词与后处理建议（融合 ZCode + Claude 优点）

- **结构保留 ZCode 的 JSON 3 候选 + confidence + 0.8 阈值 + 40 字符上限**，原因：ZCode 的 prompt、解析、代理对 UTF-16 代理对截断、前后缀剥离、与最近 2 条用户输入去重全部经过线上验证，且 40 字符对中文指令很合适（中文 40 字往往比英文 12 词信息量更足；Claude 的 2–12 词按空格数对中文极不友好）。40 字符也足够短，适合一行灰字展示与移动端点击。
- **往 ZCode system prompt 里补 3 条 Claude 已验证的关键约束**（建议改英文版或保留中文版增补——英文指令跨模型指令遵循更稳，同时明确要求「语言与用户最近输入一致」，实现时可两套中挑一并在 fake provider 测试锁定）：
  1. **预测「用户会说什么」而非「什么最有用」**：用户自己的语气与用词习惯；agent 给出选项时预测用户最可能选的那个（指名事物，不用「选第 2 个」「选 A」这种序号）；把决定留给用户的事用户可能回 `done`/`好了`/`试过了`；明显收尾下一步（如修完 bug 且测试通过后的 `commit`）才预测。
  2. **禁止清单**：不评价/客套（`looks good`/`谢谢`）、不以提问句开场、不用 AI 第一人称（`Let me...`/`我来...`）、不提出对话里没出现过的新点子、不输出多句/多行。
  3. **安全敏感沉默**：涉及凭证、安全事件利用、破坏性或有害操作时不给建议（模型可在候选里给低 confidence 或直接返回空 `candidates` 数组——解析层把空数组合法视为 `suppress_below_threshold`，与 ZCode 一致）。
  4. 输出仍用 JSON 而非 Claude 裸文本，是因为 ZCode 的 `stripJsonArtifacts` + code point 截断已解决了 markdown fence 与半截词问题，且比 Claude 那套 11 种正则拒绝原因更好测试维护。
- 若首期只做 A 类，`NEXT_INPUT_SYSTEM_PROMPT` 一套即可（保留 B 类 `DRAFT_SYSTEM_PROMPT` 代码与单测很容易，是否暴露由客户端 `draft` 非空决定——见评审问题 1）。

### 4.4 桌面与移动端交互建议（A 类，采纳只填草稿不发送）

- **何时请求/何时显示**（客户端本地状态机，建议在 `internal/clientui` 放一个纯函数 controller 或两端各自实现小而一致的规则 + 共享阈值常量）：
  - 仅当：当前聚焦的是已存在 session（非新草稿页）、草稿为空（含 richtext 无附件或按拍板决定是否要求无附件——Claude 要求无附件，避免建议与附件冲突，建议**空文本且无附件**才展示 A 类）、会话空闲（不在执行、无 permission/question 弹层、队列未在跑）、功能开关开启；
  - 触发时机：进入/切回该 session 空闲态、或一轮 execution 成功结束回到空闲态、或用户清空草稿回到空态时发一次查询（**不需要像 B 类那样 600ms 打字防抖**，因为没有草稿在打字；可加极短防抖如 300ms 合并连续重渲染，或 `clientcore` revision 变化去重）。用户一旦打字/输入法开始 composition（MyGo `compose != ""` 时 Placeholder 本就不画，但 state 里仍要清掉候选以免稍后冒回），立即隐藏候选；是否取消在途请求：草稿变非空时本地立即丢弃该结果并 cancel HTTP 请求（最省 token）。
- **桌面展示与按键**：
  - 灰字直接用动态 `Placeholder` 渲染预测文本（`composer.go:732` 的 `co.placeholder(c)` 在最前加一个分支：草稿为空且有有效预测时返回预测文本；注意现有 `placeholder` 在 running 时另有文案，而预测只在空闲态出现，两者不冲突）。
  - 采纳键（在 `co.onKey` `:1273` 的 `@` mention 处理之后、`Tab`/`Enter` 分支处接入）：
    - **`Tab`**：当 slash 面板无候选（现有条件不满足）且当前有有效预测且草稿为空时，把预测文本写入草稿（richtext 文档替换并把光标移到末尾——项目记忆 `mygo-settext-caret` 提醒过：替换文本后要把光标放末尾需在 build 时 `SetTextSelection` 或用 `ReplaceText` 自带光标定位，实现时按现有 `chooseSlash`/历史回填的编辑器写法来），返回 `true` 消费；slash/mention 面板打开时 Tab 完全按现有逻辑走。
    - **`Right`（→）**：Claude 支持，但 Artemis 编辑器空草稿时 → 默认只是光标移动、无副作用——**可选**：只在草稿为空且有预测时消费 `→` 采纳，否则返回 false 交给编辑器。若担心误触可首期只绑 Tab（最稳）。
    - **`Enter`**：草稿为空且预测未采纳时，**绝不自动填入并发送**（Claude v2.1.136 踩坑修复）。保持现有行为：空草稿按 Enter 不发送（或维持现状 no-op）。
    - **`Escape`**：有预测显示时按 Esc 是否 dismiss 本次预测而不 stop run？当前 Esc 在 composer 里主要用于关 slash 或停止运行（`escapeKey`），为了不与「停止运行」抢键（虽然空闲时没在运行，Esc 多半是 nothing），可让 Esc 顺手清掉当前预测并 dismiss 到下一个 revision 再显示，但首期不必把 Esc 绑复杂，用户直接打字就会清掉。
- **移动端展示与采纳**：
  - 输入框内灰字（`Placeholder`）+ **可点击的采纳入口**。两个低成本落法供评审选：
    1. 在 `well` 内 editor 上方（与 `attachmentChips` 同层）显示一条紧凑的单行建议胶囊（超长尾部省略），点击把 `text` 填入草稿并聚焦输入框（不发送）——**与桌面形态统一、无坐标自绘、触控目标明确**，推荐作为移动端默认；桌面也可以同时有它或仅灰字。
    2. 只画 `Placeholder` 灰字，点击输入框空白处时若存在有效预测则直接采纳填入（给 editor 外套一层 tap 拦截或 overlay 命中区），无需额外胶囊——视觉上最纯净（100% Claude 样子），但需要处理好与「只想聚焦输入框打字」意图的冲突：如果用户点了输入框是想自己打字，结果被塞进一句预测还要手动删掉，反而恼人（Claude Code 用 Tab/→ 而不是点击框内空白采纳正是这个原因！）。**因此推荐点击专门的胶囊/按钮采纳，而不是点击输入框任意位置采纳**。这一点也是对 ZCode 手机「点灰字即采纳」容易误触的补充。

### 4.5 配置与开关建议

- 建议新增 user/global 级配置键 `promptPrediction`（bool），或命名 `promptSuggestions`（与 Claude `promptSuggestionEnabled` 接近但贴合 Artemis camelCase 风格；GLOSSARY 新术语建议叫 **Prompt suggestion**（提示词预测结果）/ **Prompt prediction**（生成动作），写入 `GLOSSARY.md` 时区分于 Draft 与 Message）。
- 默认开还是关：**留给用户拍板**（见评审问题 3）。权衡：
  - 默认开：体验开箱即用（Claude Code、Codex、ZCode 三家都默认开）；
  - 默认关或默认开+明确开关：Artemis 是 BYO API key（每次预测花用户真实 token 费用，ZCode 用短上下文把它压到很低，一次约几百~一两千 input tokens + 几十 output tokens），设置页给一个即时生效的开关（写 `PATCH /config`，扩 `patchAllowlist` + `ConfigPatchValues`）并放在「智能体 → 默认」卡片里，label 仅「提示词预测」，Tooltip 一句说明（不超 CPY-07）。
  - 如果用户希望**先不做设置 UI、只留 config 键**，实现量最小（只改 config 三处 + `GET /config` 自然带出），后续随时补开关行。
- 位置：只允许 global（user）scope 写，`ScopeProject` 拒绝（ADR-0002/SEC-2 最严口径）；开关读取每次请求时取当前生效 config revision，热更新即刻生效，关闭后已在跑的请求 cancel 或结果直接丢弃。
- **可选退避（非首期必需）**：ZCode 没做 unused streak 退避；Claude 做了 20 次未采纳退避但引发了「开关显示 on 却不弹」的用户困惑 issue #120036。建议首期**不做隐藏退避**（或只做「`unavailable` 后同 session 冷却一小段时间如 30s 防止连续失败重试刷请求」的内存常量退避），让开关状态和用户预期完全一致；若后续发现打扰再讨论可见的「减少推荐」机制。

### 4.6 测试与验收策略（实现阶段遵循仓库规范）

- 遵循 `AGENTS.md`：测试优先外部 `_test` 包 + `t.Parallel()` + 注释写明保护的不变量；需要触碰未导出字段时用 `*_internal_test.go`；启动 `daemon.Start` 必须 `ConfigHome`（及需要的 `Home`）指向 `t.TempDir()`。
- 服务端纯逻辑单测：上下文轮次配对跳过 `synthetic`/`restart`/`location` notice 与 `Source` automation 行、assistant 取最后一条非空文本、800/6000 截断保留最新尾部、JSON 容错（`<think>`、fence、尾逗号、前后废话、空 candidates）、前缀剥离、UTF-8 rune 边界截断（Go 中注意 ZCode 的 40 UTF-16 code unit 在 Go 里用 `utf16.Encode` 长度计算等价实现，避免劈开代理对/字符——Go rune 是 Unicode code point，非 BMP 汉字占 2 UTF-16 unit，要写对）、最近 2 条用户输入归一去重、0.8 阈值边界（0.79/0.8）、安全低置信过滤。
- fake provider 集成测试（验证真实行为而非存在性）：
  - 开关关闭时 provider 调用次数严格为 **0**；
  - 请求打到 fake provider 的 `Model`/`ReasoningEffort`/`MaxOutputTokens`/无 tools/`System` 与 context 符合规格；**验证预测文本不产生任何 `message.created`/`message.delta` 事件、不进入 session log / 导出 / 后续正常 turn 的模型 messages**；
  - 同 session 第二个请求取消第一个（第一个收到 `cancelled` 且 provider 上游 ctx 确实收到 cancel），不同 session 互不取消；
  - 20s 超时返回 `unavailable` 且不缓存（第二次同参数重发会真正打第二次 provider，而 `show` 命中缓存不打 provider——用 fake 计数器断言次数，且测试内用可控时钟/缩短 Go-only 超时注入而不是真睡 20s）；
  - 请求发出后 durable seq 前进（用户发了新消息），旧请求结果被作废；
  - 子会话/automation/headless 排除；项目 scope 配置不生效。
- HTTP/daemon 测试：OpenAPI schema 生成一致（`make gen-check`）、鉴权与 session 隔离、错误不泄漏 prompt/凭证。
- UI Tester 行为测试（桌面 + 移动）：
  - 空草稿展示预测灰字，`Tab` 填入草稿且**不发送**（fake server 未收到新 inbox prompt），光标在末尾，再次 `Enter` 才发送；
  - 未采纳按 `Enter` 不发送建议；slash/mention 面板激活时 `Tab`/`Enter`/`Esc` 仍优先归面板；
  - 用户打字/输入法 composition 或草稿非空时不显示预测；切到同 workspace 另一个 session 时旧 session 迟到的响应被丢弃（针对 workspace 共享草稿作用域写专门用例）；
  - 移动端点击采纳入口填入草稿不直发；`make designlint` 与 `make test-i18n` 通过。

---

## 5. 非目标（首期明确不做）

- 不持久化预测为 `message.created` 或任何 durable 会话事件，不进 `SessionSync.Messages`、导出或模型主对话历史。
- 不做点击建议即自动发送、倒计时自动选建议或未经确认执行工具（Artemis 已有 `question` 工具承载选项交互）。
- 不做代码编辑器级 NES / 行内代码补全（与 Cursor Tab 不同物种）。
- 不改 MyGo 源码、不做非空草稿后的内联富文本 ghost 自绘坐标系统（若做 B 类，走建议胶囊而非自绘灰字后缀）。
- 不照搬 Claude/Codex 的「全量历史 + tools fork 赌 prompt cache」方案（当前 `internal/provider` 无 `cache_control` 断点，Anthropic 下反而全量计费；若未来建设 provider 缓存断点工程再单独立项）。
- 不引入 feature-flag 远程服务、不按第三方 provider 或「关遥测」歧视性默认关预测（开关只看 Artemis 本地用户配置）。
- 不新增 limits/budget 类配置键（遵守 ADR-0040）；不把提示词候选文本写进日志或遥测（SEC-4/SEC-15）。

---

## 6. 用户拍板收口（2027-01-02，已定稿，评审完成）

用户在评审中拍板以下三项产品决策（全部采纳推荐项）：

1. **功能范围：仅 A 类（空输入框预测下一条完整提示词）**。
   - 不做打字续写 B 类；协议请求**不预留 `draft` 字段**（避免死代码），未来若做 B 类再以 optional 字段向后兼容扩展即可。
   - 触发前提：会话已存在（非新任务草稿页）、root 会话、功能开关开启、会话空闲（无活跃 execution、无 pending permission、无 pending question）、输入框为空文本且无附件、非运行中输入法 composition。
2. **展示与采纳交互：灰字 + 桌面 Tab / 移动点按（填入草稿可编辑，绝不自动发送）**。
   - **桌面**：草稿为空且无附件且有有效预测时，`composer.placeholder(c)` 返回预测文本，由 MyGo richtext 原生画成灰色 `Placeholder`（输入法 composition 时 MyGo 自动不画）。`composer.onKey` 中：在 `@` 提及面板优先消费之后，仅当 slash 面板无候选、草稿为空、有有效预测时，`Tab` 把预测文本写入草稿并将光标移到末尾（返回 `true` 消费），**不发送**；`Enter` 在未采纳时**绝不发送建议**。用户开始打字或草稿变非空立即清除当前预测并取消在途请求；切换 session 清空当前预测与在途状态。`→` 首期不绑定（保持光标移动原生语义）。
   - **移动端**：输入框内同样显示灰字 `Placeholder` 预测文本；同时在 `well` 内 editor 上方（与 `attachmentChips` 同层）显示一条紧凑可点击的单行建议胶囊（`text` 单行展示、超长省略，文案就是预测文本本身、不附加解释性小字，遵循 CPY-07），**点击建议胶囊**把 `text` 写入草稿、光标移到末尾并聚焦输入框（不发送）。不做「点输入框任意空白即采纳」，避免与「点输入框想自己打字」冲突。桌面不需要额外胶囊（Tab 为主，灰字本身只读展示）。
3. **默认开启 + 设置页可关**。
   - 新增 global/user 级布尔配置键 `promptPrediction`（默认 `true`，只允许 global scope，project scope 拒绝以防项目配置改变 token 支出；不加模型覆盖键，模型跟随会话当前模型）。
   - 同步修改 `internal/config/config.go`（`Settings` + `DefaultSettings`）、`decode.go`、`jsonc.go` `normalizeKey` 白名单（及校验确保 project scope 报错或忽略，按 ADR-0002 拒绝放宽）；把 `"promptPrediction"` 加入 `internal/config/manager.go:69` `patchAllowlist` 与 `validatePatch`。
   - OpenAPI `ConfigPatch` schema 增加可选 `promptPrediction` 字段并跑 `make gen`；`internal/clientkit/settings.go` `ConfigPatchValues` 增加对应字段并接入 `PatchConfigValues`。
   - 设置页位置：桌面 `internal/ui/settings_agents.go` `agentDefaultsCard`、移动 `internal/mobileui/settings_agent_defaults.go` `agentDefaultsCard` 内加一行开关（label 仅 `提示词预测` / `Prompt prediction`，走 `msg()` 双 locale，hover Tooltip 一句简短说明，无常驻解释小字），写入走现有 `PATCH /config` 链路；通过 `ConfigStamp`（ADR-0026）响应配置热更新，避免覆盖未保存草稿（本开关为即时写入行，无表单 draft）。
   - 开关关闭（或热更新改为关闭）时，服务端在发起模型请求**之前**短路返回 `unavailable`（0 次 provider 调用），并取消该 session 在途预测。

### 6.1 定稿实现切片（供实现阶段按序推进）

1. **Config + OpenAPI + Hook kind**：`promptPrediction` 布尔配置（默认 true、global only、patch 白名单与校验）→ `ConfigPatch` OpenAPI 字段 + `make gen` → `hook.RequestKindPromptPrediction = "prompt_prediction"`（检查 hook 相关测试枚举覆盖）→ `GLOSSARY.md` 增加术语（**Prompt suggestion**：会话空闲后预测的用户下一条输入，仅作建议展示、不落库为消息）。
2. **服务端纯逻辑（`internal/agent` 或独立内部小模块）**：
   - 常量：模型超时 `20s`、上下文最近 `6` 轮、助手单轮截断 `800` 字符、总上下文 `6000` 字符（保留最新尾部）、最少真实用户轮 `2`、候选上限 `3`、单候选上限 `40` UTF-16 code unit（按 rune 换算 UTF-16 长度截断不劈代理对）、置信度阈值 `0.8`、去重最近 `2` 条真实用户输入、LRU 容量 `16`（仅缓存非 `unavailable`/`cancelled` 终态）。
   - 上下文取材：新增 bounded store 尾部查询（不全量 `ListMessages`/`MessageNotices`，遵守 ADR-0020），取 `Role==user && Status==complete && notice=="" && Source==""` 为真实用户轮起点，配对到下一真实用户轮前最后一条 `Status==complete` 的非空 assistant `Text`（跳过 `synthetic`/`restart`/`location` 行且不因此截断）；轮数 `<2` 直接回 `suppress_no_context` 不调模型。
   - 提示词：定稿 A 类 system prompt（英文指令 + 明确「语言与用户最近输入一致」，融合 §4.3 的用户口吻/禁客套与 AI 第一人称/指名不用序号/安全敏感沉默/JSON 3 候选格式约束，原样写入实现与 fake provider 断言）。
   - 模型与请求：`Session.Model`（为空回退全局默认模型）选最低可用推理档（参考 `memoryExtractionModelParams` 的最低档选择，做不到则 `ReasoningEffort: "low"`），`MaxOutputTokens` 常量（建议 `1024` 或 `5000`，定 `1024` 足够 3×40 字 JSON 输出且防模型话痨）、`Tools` 为空，`r.providerStream(ctx, sessionID, agentID, hook.RequestKindPromptPrediction, req)` 读完文本（遇 tool_use 不执行、按解析失败处理）；总超时 20s。
   - 生命周期：per-session 单 in-flight（新查询 abort 旧的，旧的回 `cancelled`）、16 条 LRU（键 `[sessionID, revision]`，纯 A 类无 draft）、返回前校验 session durable head seq 仍等于请求 `revision`（不等回 `cancelled` 且不缓存）、进程/session 关闭取消清理（map 有界，每 session 只有 1 条在途 + LRU 总量 16，遵守 ADR-0020）。headless（`TitleContext == nil` 同款 `Options` 注入未提供）与 Automation 会话回 `unavailable`。
3. **REST 端点 + clientkit**：
   - `api/openapi.yaml` 新增 `POST /api/v1/sessions/{id}/prompt-prediction`（请求 `{revision int64, requestID? string}`，响应 `{decision enum[show, suppress_below_threshold, suppress_no_context, unavailable, cancelled], candidates[{text, confidence}], topConfidence, requestID?}`）→ `make gen`。
   - daemon handler：鉴权与 session 存在性沿用现有中间件/模式；预测内部失败一律 200 + `decision: "unavailable"`（不打 500），provider 超时 20s 略短于客户端超时；失败 slog.Warn 只记 `sessionID`/错误码，不记内容。
   - `clientkit` typed 方法：接受调用方 `ctx` 以便客户端草稿变化/切会话时立即 cancel HTTP 请求；`clientcore` 不持久化投影该结果，仅在 `clientui`/shell 层维护按 session 的轻量易逝状态（不放进持久化 `SessionProjection`）。
4. **桌面与移动端 UI**（按 §6 第 2 条精确落地）+ `clienttext` 双 locale 键（label、Tooltip）+ 设置页开关行（ADR-0026 `ConfigStamp` 联动）。
5. **测试与门禁**：按 §4.6 清单写行为测试（含「预测文本不进 transcript/导出/后续模型 messages」「开关关闭 0 次 provider 调用」「同 session 替代取消上游」「切到同 workspace 另一 session 丢弃迟到回包」「Tab 填入不发送且 slash/mention 优先」「移动端点击胶囊填入不直发」与守卫变异验证）；最后按仓库负载规则检查系统负载后跑 `make check`。

---

## 7. 实现落点速查（实现完成后补充）

- 配置：`internal/config/config.go`（`Settings.PromptPrediction`，默认 `true`）、`decode.go`、`jsonc.go`、`normalize.go`（project scope 报 `CodeScopeViolation`）、`manager.go`（`patchAllowlist` 与 `validatePatch`），`internal/daemon/config.go` `PatchConfig`，`clientkit.ConfigPatchValues.PromptPrediction`。
- 协议与 hook：`api/openapi.yaml`（`/api/v1/sessions/{id}/prompt-prediction` 与 `ConfigPatch.promptPrediction`），`hook.RequestKindPromptPrediction = "prompt_prediction"`，`internal/daemon/daemon.go` 注入 `Options.PromptPredictionEnabled`（每次请求实时读 `configManager.Global()`）。
- 服务端核心：`internal/agent/prompt_prediction.go`（提示词/上下文/JSON 容错/过滤阈值/`Runtime.PredictPrompt` 并发替代与 16 条 LRU）、`internal/state/prompt_prediction.go`（有界尾部 SQL 查询，带 notice 列、排除 automation Source）、`internal/daemon/prompt_prediction.go`（404/忙与挂起 ask 门控/软失败 200 `unavailable`）。
- 客户端：`internal/clientkit/prompt_prediction.go`（25s 客户端超时），共享纯控制器 `internal/clientui/prompt_suggestion.go`（`PromptSuggestionController` 与 `PromptSuggestionSessionEligible`）。
- UI：桌面 `internal/ui/composer.go`（动态 `Placeholder` 灰字与 `Tab` 采纳）+ `internal/ui/prompt_suggestion.go`；移动 `internal/mobileui/composer.go`（灰字 + `prompt-suggestion-chip` 胶囊点击填入）+ `internal/mobileui/prompt_suggestion.go`。两端设置开关均在「智能体 → 默认」卡片（`settings-prompt-prediction-switch`）。
- 测试：各层单元/集成/UI Tester 测试 + `e2e/prompt_prediction_test.go`（3 个桌面真窗口用例）与 `e2e/mobile_prompt_prediction_test.go`（1 个移动端真窗口用例），e2e stub 按 `You are an input predictor.` 识别维护请求，不消耗脚本回合并提供 `predictionCallCount`/`predictionAbortedCount` 因果计数断言。
