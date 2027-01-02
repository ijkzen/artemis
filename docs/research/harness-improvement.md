# Artemis Harness 系统性改进调研报告

- 日期：2026-12-28
- 范围：固定模型下只改外层 harness（agent loop、终止与续跑规则、provider 消息序列化、工具接口与反馈、提示词、防停滞护栏、重试与断流恢复、compaction 与缓存友好性、子代理契约、评测回归方法）。
- 边界：本报告只做调研与方案，未修改 `internal/` 产品代码；对比评测服务已在 `debian_vm` 上 `disable --now` 停止（数据保留在 VM `/home/debian/fh-eval/jobs/fh-full-62x4/`）。`artemisd run`（`cmd/artemisd/run.go`）与 `bench/frontierharness/` 保留，正好作为改进 harness 时的固定模型回归工具。

## 0. 证据分级（避免把相关性当因果）

本报告区分四类证据强度，引用时不混用：

- **A 级（一手轨迹 + 源码交叉实证）**：本次 FrontierHarness 固定 `deepseek-v4.1-flash`、`reasoning_effort=max` 下已完成的 5 个 Artemis trial 与 6 个 OpenCode v1 trial 的逐次模型调用记录（容器内 LiteLLM 代理在模型边界记下的 `proxy-usage.jsonl`），加上对 Artemis 仓库与本地 OpenCode V2 / ZCode checkout 源码的直接阅读（关键行号已人工复核）。样本很小，**只用于确认“机制存在与断链位置”，不用于宣称总体通过率差异**。
- **B 级（受控消融 / 生产 A/B 实验）**：SWE-agent ACI 消融、TokenPilot 组件消融、AdaMAST 对照臂、DiffScope 固定模型重复差分、Meta Wink 15 天 50/50 生产 A/B、Anthropic 内部消融。因果强度最高（部分子集 n=50，已在文中标注）。
- **C 级（跨 harness 对比与相关分析）**：Harness-Bench v1/v2、Terminal-Bench 2.0、HAL（21,730 rollouts）、*The Scaffold Effect*（n=50/格）、*When Agents Fail*（52,168 轨迹）。证明“整套配置存在差异”与失败指纹，不单独证明某单一内部机制。
- **D 级（工程经验与案例研究）**：Anthropic 工程博客、Claude Code 最佳实践文档。包含真实内部评测数字，也有定性案例；对“模型换代后规则反转”的结论按作者原意保留。

---

## 1. 现状诊断：我们自己的失败轨迹暴露出的三条“断链”

### 1.1 一手数据汇总（同模型 `deepseek-v4.1-flash`、同本地代理、同强制 `reasoning_effort=max`）

来自容器内模型代理 `proxy-usage.jsonl`（注意：**该日志只记成功返回的模型响应，失败/重试请求不在其中；后台标题小调用会穿插在列表里**，解读时已按 `input` 大小区分主回合与小提示调用）：

| 任务（agent 超时预算） | Harness | Reward | Agent 墙钟 | 模型成功调用数 | 模型推理耗时和 | 非模型墙钟（工具+其他） | 总输出 token | 最终回复 |
|---|---|---:|---:|---:|---:|---:|---:|---|
| `adaptive-rejection-sampler` (900s) | Artemis | 0.0 | 515s | 5 | 200s | 316s | 32,274 | `succeeded`，**长度为 0** |
| 同上 | OpenCode v1 | **1.0** | 900s | 22 | 586s | 314s | 93,335 | 超时但仍满分 |
| `batched-eval-parity` (28800s，独立 verifier) | Artemis | 0.0 | 2,136s | 33 | 2,111s | **25s** | **355,886** | `succeeded`，**长度为 0** |
| 同上 | OpenCode v1 | **1.0** | 1,254s | 53 | 1,016s | 239s | 149,527 | 正常通过 |
| `bun-sourcemap-leak` (28800s，独立 verifier) | Artemis | 0.0 | 1,543s | 38 | 1,537s | **6s** | 146,101 | 文本声称 smoke 检查通过，实际测试失败 |
| 同上 | OpenCode v1 | 0.0 | 318s | 13 | 163s | 155s | 21,303 | 干净结束未过 |
| `caffe-cifar-10` | Artemis | **1.0** | 2,428s | 36 | 220s | **2,209s** | 28,882 | 正常（真实跑 Caffe 训练约 36 分钟，验证准确率 56.23%） |
| 同上 | OpenCode v1 | **1.0** | 1,950s | 37 | 257s | 1,693s | 25,271 | 正常通过（准确率 54.62%） |
| `cancel-async-tasks` (900s) | Artemis | 0.0 | 900s | 44 | 865s | 35s | 175,601 | 超时（17.6 万输出 token 仍未解出） |
| 同上 | OpenCode v1 | **1.0** | 410s | 12 | 124s | 286s | 17,448 | 正常通过 |

### 1.2 断链 A（P0 级代码缺陷）：`openai-chat` 协议下历史思考完全没有回放——“推理失忆症”

**代码证据**：
- `internal/provider/wire/openaichat/chat.go:29-32`：`Config.ReasoningField` 注释写明 `Empty disables Chat reasoning replay`；`New` 里 `ReasoningCaptureField` 默认设 `"auto"`（**能抓思考显示给用户**）。
- `chat.go:290-292`：`func (a *Adapter) reasoning(...)` 第一行 `if a.config.ReasoningField == "" { return "" }`。
- **`internal/provider/registry/registry.go:331`**：`openaichat.New(openaichat.Config{Wire: wireConfig})` —— **构造时根本没传 `ReasoningField`**，恒为 `""`。
- 全仓库 `internal/config` 无 `reasoningField` 配置项；`internal/hook/model.go:74` 虽定义了 `ReasoningField string \`json:"reasoningField"\`` 字段，但全仓库没有任何运行时代码读取它（死字段）。
- 对比同仓库其他两种协议：`openairesponses/responses.go:91-93, 204-216` 正确发送 `include: ["reasoning.encrypted_content"]` 并回放 `reasoning` 项；`anthropicmessages/anthropic.go:197-213` 正确回放 `thinking`+`signature` 与 `redacted_thinking`。**唯独 `openai-chat` 思考回放完全断链**（`chat.go` 适配器本身逻辑和单测 `chat_test.go:33,336,493` 都是好的，只是上层从未接线）。

**网络侧数值验证**（主回合大思考后下一轮输入增量 `din` 与上一轮完整输出 `prev_out` 的比值）：
- **OpenCode**：上一轮 `out=30,956` → 下一轮 `din=+31,006`（比值 **1.00**）；`out=51,187` → `din=+51,202`（**1.00**）——完整思考块随 `messages` 回放。
- **Artemis**：上一轮 `out=27,107` → 下一轮 `din=+361`（**0.07**）；`out=7,179` → `din=+150`（**0.03**）；`out=4,854` → `din=+273`（**0.06**）——只有工具结果和少量正文进入下一轮，几万 token 思考全部丢弃。

**后果**：DeepSeek V4、GLM、Kimi 等推理模型在工具循环中失去“我刚刚推导到哪了”的记忆，每轮把同一问题从头再想一遍，表现为单次 1–4.8 万 reasoning token 的反复深思（Artemis `batched` 平均每轮输出 **10,785 token**，OpenCode 平均 **2,821 token**），时间烧光还没把代码写对。

### 1.3 断链 B（P0 级代码缺陷）：主循环完全丢弃 `finish_reason`，把截断/空思考回合当成正常成功结束

**代码证据**（已逐行人工核对）：
- `internal/agent/execution.go:1101-1102`：`case *provider.Finish: return nil` —— **从不读取 `typed.Reason`**。
- 对比 `internal/agent/compaction_summary.go:552-566`：compaction 循环**专门处理** `"length"`（报 `compaction.failed`）、`content_filter`、正常 stop 与未知 finish——信息在适配层已经标准化（`openaichat/stream.go:241-260` 等），只是主循环扔掉了。
- `internal/agent/execution.go:600-601`（人工核对）：`if len(step.calls) == 0 { return nil }`；随后 `execute` 在 `execution.go:404-409` 写 `ExecutionSucceeded`。

**直接后果**：
1. **`finish_reason="length"`（输出 token 被截断）**：模型在思考阶段就用光了输出预算、还没写出正文或工具调用时，返回文本为空、无工具调用 → **直接结束回合并判 `succeeded`，`Message.Text` 为空**。`adaptive` 和 `batched` 的空文本失败正是这个模式。
2. **截断在半截工具调用参数里**：适配器在流结束时无条件 flush 已累积的 tool calls（`openaichat/stream.go:215-229` 等）→ 半截 JSON 参数送进工具执行；多数被严格 JSON 校验拒绝，少数恰好凑成合法 JSON 的会被**当作完整命令/编辑执行**。
3. **纯思考 `stop` 或空回复**：模型只思考没产出答案也没调工具，同样静默判成功。
4. 次要问题：部分输出后断流重试时，`continuationPrompt` 只拼在 `runStep` 内存 `request` 里（`execution.go:834-859`），**不落盘**；下一步从持久事件重建历史时该提示消失，历史里留下两条连续 assistant 消息。

### 1.4 断链 C：主系统提示词只有一句话 + 无验证/交付门禁 + 无防停滞护栏

**代码证据**：
- `internal/definition/definition.go:448`（人工核对）`build` 的完整系统提示词就是一句话：
  > `You are Artemis, a coding agent. Work in the session directory, inspect before changing, and explain what you did. Use the todo tool for multi-step work.`
  没有“跑测试验证后才能说完成”、没有最小改动、没有并行独立调用、没有工具选择（何时用 `read/grep/glob` 而不是 shell）、没有 shell 无持久 cwd 指引、没有防提前收工约束。
- `explore`（`definition.go:366-382, 480`）：提示词里写 `Glob`/`Grep`/`Read`（大写，而实际工具名是小写 `glob`/`grep`/`read`），allowlist 还列了根本不存在的 `webfetch`/`websearch`（`tool.Builtins()` 只有 `read/write/edit/patch/glob/grep/shell/question/todo/subagent/skill/Cron*`，见 `internal/tool/tool.go:402-408`）。`general` 提示词也只有一句（`definition.go:461-471`）。
- **交付验证缺失的实测表现**：`bun-sourcemap-leak` 中 Artemis 38 次模型调用共耗时 1,537s 推理，**工具执行总共只花了 6 秒**（平均每轮只做了几百 token 的小只读调用），最后却写出“`bun run smoke:client` / `smoke:server` passes”的总结，grader 判 0。`batched-eval-parity` 33 次调用输出 **35.6 万 token（绝大部分是 reasoning）**，工具执行总共 25s，最后空文本结束。
- **无任何循环护栏**：`runTurn`（`execution.go:545-604`）是无界 `for {}`；无 `maxSteps`、无 per-turn token/成本预算、无 `(tool,args)` 重复检测、无 no-progress 计数（grep `doom|maxSteps|stepLimit` 均无）。
- 附带发现：**会话标题生成** `internal/agent/title.go:20` `titleOutputLimit = 2048`（≥1024），在评测代理钩子里被当成“主调用”强塞 `max_tokens=131072` 且强制 `reasoning_effort=max`，导致一条标题小请求（`in=1,750`）**思考了 31,827 token、耗时 190s、正文产出 0**。且 `scheduleTitle` 在后台 goroutine 里运行（`r.wg` 计数），`artemisd run` 结束执行 `daemon.Shutdown` 时可能等待标题收尾，拉长进程退出时间。

### 1.5 其他源码审查确认的重要短板（含缓存、工具、compaction、重试、配置接线）

1. **系统前缀缓存杀手（有 `AGENTS.md` 时缓存全灭）**：`internal/instruction/instruction.go:457-473`（人工核对）用 `tag := "untrusted-" + nonce()`，`nonce()` 每次 `crypto/rand` 生成 8 随机字节；工作区/配置文件标为 `untrusted`，而 system prefix 每个 step 重新解析（`contextsnapshot.go:231-243` → `execution.go:560-569`）——**只要项目里有 `AGENTS.md` 等不可信指令，每个模型请求的系统前缀都不同，前缀缓存从 system 起全部作废**。Anthropic 官方缓存文档也特别警告：`tools → system → messages` 层级里改 system 会作废 system 和后续全部 messages；并点名 Go map key 随机化可能破坏序列化字节稳定。
   - 注：todo reminder（`execution.go:681-692`）是**追加在 `request` 末尾**的临时 user 消息，不篡改历史前缀（这一点实现是对的），但它每次非空请求都重复带（最多 2KB），会增加尾部 token 和提醒噪音，不是全前缀杀手。
2. **Shell 截断丢尾部（测试报错恰恰在尾部）**：`internal/tool/shell_output.go:84-131`（人工核对）只保留**前** 2,000 行 / 50 KiB，尾部直接丢弃，只留 `[showing lines 1-N of M; full output saved to ...]`。讽刺的是后台 job 完成通知保留的反而是**最后** 50 KiB/2,000 行（`internal/jobs/jobs.go:831-840`）——同一 server 两套相反策略。非零退出码只在末尾追加 `Exited with code N`，尾部被截断时模型看不到退出码；超时杀掉进程组后返回的是 `tool.success`；stdin 接 `/dev/null`（不会卡在交互输入上，是对的）；`cd` 不跨调用持久（描述里已说明用 `workdir`）。已具备防 pager 环境变量（`childenv` 设 `PAGER=cat`、`TERM=dumb` 等）。
3. **同批次 `read` 与 `edit`/`write` 竞态**：`internal/agent/tools.go:194-269` 对一个响应内的工具调用**全部起 goroutine 并发执行**，写之间靠 `PathLocks` 串行，但 `read` 不走同一路径锁——模型一次响应同时发 `read(x)` 和 `edit(x)` 时，读到的内容不受顺序保证。
4. **`edit` 匹配与错误反馈**：`internal/tool/edit.go:287-299, 319-426` 有 3 层匹配（精确、弯引号/破折号规范化、行尾空白忽略），已保留 BOM/CRLF 并提示“去掉 read 的 `N: ` 行号前缀”（`looksLikeReadOutput`），基础不错；但 `oldString` 找不到时只返回一句固定文案（`edit.go:453-459`），不给最近似位置或上下文片段。按 ADR-0006（2026-12-25 修订），**不允许引入 read-before-write 阻断或 `file_changed` 事件**，增强只能在非阻断提示与错误定位上做。
5. **Compaction 保真度**：预算公式 `ceiling = window - max(10%, 16k)`、`keep=15k`、7 节 summary 模板 + 模板校验 nudge + `0.7/0.5/0.35` 收缩梯次与 OpenCode V2 基本对齐（做得好）。但有三个问题：
   - `internal/agent/compaction.go:619-625`（人工核对）`truncateToolOutput` 把**所有**工具结果砍到 **1,250 runes**，且这个函数同时作用于总结输入和 `<recent-context>` 保留段——**本该原样保留的最近 15k token 对话里，工具结果也只剩 1.25KB 开头**，测试报错现场被切掉；并全部拍平成 `[Tool result]:` 纯文本。
   - `compaction.auto=false` 会同时关闭 `reason:"overflow"` 的反应式恢复（`compaction.go:897-900`），把原本能救的上下文超长直接变成 terminal failure。
   - 摘要请求仍发送完整含 AGENTS.md 的系统前缀（`compaction_summary.go:230-236`）。
6. **重试与断流恢复偏弱**：
   - 默认 `MaxRetries=4`（1s/2s/4s/8s equal jitter，见 `agent.go:33,1051-1058`）；OpenCode V2 为 **10 次**（2s 指数、10s 封顶、jitter、`Retry-After` 上限 15m），ZCode 为 **10 次**（2s、×2、60s 封顶、`Retry-After` 正向 20% 抖动上限 5min，并关闭 SDK 自带重试避免双层重试）。
   - 流空闲超时（5 分钟无字节，`DefaultInactivityTimeout`）分类为 `failureInactivity` 后**不重试**，直接 `interrupted` 并暂停 inbox（`execution.go:393-401`）——一次网络抖动就中断整个自动化任务。
   - 部分输出后重试只在 `attemptTools.len()==0` 时进行（防重复副作用，`execution.go:797`，合理），但一旦产出 tool call 后再断流即整轮失败，不修复半截 tool call。
7. **“死配置”（解析了但运行时根本不生效）**（已核对 `internal/daemon/daemon.go:648-660`）：
   - `shell.defaultTimeoutMs` / `shell.maxTimeoutMs`（`config.go:145-150` 解析校验，shell 用 `shell.go:29-30` 硬编码常量）与 `shell.path`（未传 `tool.NewRuntime`）；
   - `toolOutput.maxLines` / `toolOutput.maxBytes`（`config.go:177-181` 解析，`read`/`shell` 用硬编码 2,000/50KiB）；
   - `limits.subagentDepth` / `limits.subagentFanOut`（`config.go:155-162` 解析，未传 `agent.Options`，`withDefaults` 用常量 1/4）；且子代理超深报错文案写死“子代理不能再派子代理”，调大 depth 后提示误导。
8. **工具广告噪音**：普通 coding 会话每轮默认广告 5 个 `Cron*` 自动化工具 schema（占 prompt token 且干扰工具选择），`question` 在非交互环境也无意义（交互会话里有用）。

---

## 2. 领先 harness 与公开受控实验给出的参照基准（关键参数与来源）

### 2.1 OpenCode V2 与 ZCode 源码实测参数（本地 checkout）

- **续跑与终止**：
  - OpenCode V2（`packages/core/src/session/runner/llm.ts:188-295`、`publish-llm-event.ts:614-617`）：无本地工具调用即停；流中断续跑发合成 user 消息 `"The previous response was interrupted. Continue from where you left off without repeating completed content."`；有 `steps` 上限（`runner/max-steps.ts`）：到达上限时**保留工具定义不动**、设 `toolChoice:"none"` 并附 `CRITICAL - MAXIMUM STEPS REACHED` 提示（保留前缀缓存，不删工具 schema）。V2 本身不做 `length` 自动续跑。
  - **ZCode**（`apps/zcode-cli/packages/core/src/runtime/`）：
    - `methods/turn-output-token-continuation.ts`：`MAX_OUTPUT_TOKEN_CONTINUATIONS = 3`，`finish_reason=="length"` 或 `"max_tokens"/"max_output_tokens"/"model_context_window_exceeded"` 时注入**持久化的隐藏运行时提示**：`"Output token limit hit. Resume directly — no apology, no recap of what you were doing. Pick up mid-thought if that is where the cut happened. Break remaining work into smaller pieces."` 续跑，计数达上限记输出限制错误。
    - `helpers/model-anomaly.ts`：连续相同 `(tool,args)` 阈值 **3** 次提醒；近 **10** 个 settled 工具批次内相同 input+result **≥2** 次提醒（豁免轮询工具），每轮注入上限 `maxBudgetWarningsPerTurn ?? 3`。
    - `helpers/repetition-loop.ts`：流式退化检测，滑动窗口 `4000` 字符、`zlib deflate` 压缩比阈值 `0.08`、单次响应 **≥5** 个完全相同 tool call → 抛可重试 `ModelRepetitionLoopError`，最多重发 **2** 次。
- **Compaction 与微压缩**：
  - OpenCode V2（`session/compaction.ts`）：`ceiling = window - (buffer ?? max(10%, 16k))`；`keep=15_000`；切分点 `recentStart` **对齐 user 消息边界**（保证 tool call/result 成对不拆）；摘要模板 7 节 + `Relevant Files` 最多 15 条，缺模板补一次 nudge，再失败则失败；overflow 恢复每步一次，拒绝后按 `0.7/0.5/0.35` 缩预算，超 payload 回退为纯文本 transcript 丢弃最老 exchange 并标 `[N older exchanges omitted]`（工具输出截 1,250 字符仅用于降级兜底路径，不是主保留段！）。输出预算 `fittedOutputLimit = min(requested, max(1024, room))`（默认 32k 上限 256k）。
  - **ZCode microcompaction**（`compact/microcompact.ts`）：保留最近 **5** 个工具结果组，其余清为 `"[Old tool result content cleared]"`；触发阈值 `min(0.9×autoCompactThreshold, autoCompactThreshold - 2000)`；至少节省 **256** token 才动手；时间空闲触发默认 60 分钟；错误结果和媒体默认不清。
  - **ZCode compaction**（`compact/policy.ts`）：预留 `min(maxOutputTokens ?? 32k, max(21k, 8%×window))` 输出空间 + `13k` buffer；连续自动压缩失败 **3** 次熔断；rapid-refill 熔断（防止压缩完立即又填满）。
- **工具接口参数**：
  - `bash`：默认超时 120s（两家一致），ZCode 上限 600s；OpenCode `tool-output.ts` 超 2,000 行/50KiB 落盘并在结果里给绝对路径；**ZCode 在超时/失败时做首尾保留截断**（`truncateMiddleForModel` 首尾各 10k 字符中间标 `[N characters truncated]`），成功超大输出落盘并给 **2,000 字符预览**（`<persisted-output>` 信封）；ZCode 支持 cwd 在 workspace 内且 `exitCode==0` 时跨调用持久（越界则重置回 workspace root 并在 stderr 提示）；`auto_on_timeout` 把长任务超时后转后台而非直接杀掉；后台结果明确提示“会自动通知，禁止 sleep/poll”。
  - `read`：OpenCode 2,000 行/50KiB/2,000 字符每行，续读行 `[Output truncated. Continue reading with offset: N]`，缺文件给最多 3 个相似文件名建议（Artemis `read` 在这几点已与之一致，属于现有强项）；ZCode 额外设 **25k output token** 上限并提示“Do NOT answer from this page alone”。
  - `edit`：OpenCode V2 3 层匹配（`exact` → `unicode` 弯引号/破折号 → 行级 trailing trim）；ZCode 8 层（`exact` → `quote_normalized` → **`line_number_prefix_stripped`** → `escape_normalized` → `unicode_escape_normalized` → `line_trimmed` → `indentation_flexible` → `block_anchor`（首尾锚定 + 中段 Levenshtein ≥0.8）；**broad 层在 `replace_all=true` 时跳过**，并保留实际命中引号风格），歧义时报具体匹配数 N 和行号。注意：ZCode 有 read-before-edit 阻断，**Artemis ADR-0006（2026-12-25）明确不要这个阻断**，只借鉴匹配层与错误信息。
- **提示词结构**：OpenCode `system.txt` 精简主干 + 按模型族追加优化（`plugin/system-prompt/kimi.txt`、`gpt-astra.txt`、`meta.txt` 等）；ZCode `context/sections/dynamic-sections.ts` 的 `Finishing Work`（禁止过早收工、遇错先诊断不放弃、不主动提议“要不要我等你”）、`Context Management`（压缩不代表要收尾，压缩后继续干）、`ACT_DONT_REDERIVE_PROMPT`（信息够了就行动，不要重推）。核心可复用条款：
  - 主动把任务做完，不在“用户目标还没完成”时停下；
  - 改文件必须用工具真正写入，**“在回复里贴代码不等于写进了文件”**；
  - **验证规则**：改完必须运行相应测试/检查并基于真实退出码汇报；未运行或失败的检查如实说明，绝不写“已通过”；测试通过后除非有新改动/新疑点，不反复无目的重跑；
  - 最小改动、贴合周边命名/注释密度/风格，不动无关逻辑与测试；
  - 优先用专门文件工具而非 shell 文本管道，工具调用独立时并行；
  - 子代理克制使用（OpenCode `gpt` 系提示：除非用户/AGENTS.md 明确要求否则不派子代理；与 Anthropic 对 coding 耦合性的警告一致）。

### 2.2 公开受控实验的硬数字（只挑对 Artemis 直接可操作的）

1. **失败发生在“最后一公里”而不是工具报错本身（Harness-Bench v2，arXiv:2605.27922，2026-10 版，300 题、7 harness、纯确定性模块 oracle）**：
   - `R_0.8`（得分 ≥0.8）= **50.81%**，但满分 `R_1` 只有 **26.22%**——大量“做了大半但没交付完整”。
   - 错误自愈率（分层抽样 5,600 轨迹标签统计，非总体发生率）：**工具调用错误 89.8% 被完全恢复**，而**验证（Verification）错误只有 0.7% 恢复**、状态/产物错误 6.5%、执行停滞 3.6%。28.8% 的满分轨迹里其实出过工具错误——**不怕工具报错，怕验证与交付失守、以及原样重复无效操作**。
   - 成本与轮数不等于效果：Nanobot 在 Sol 上平均 **38.45 请求/题**（其他 harness 9.4–15.0），成本是 OpenClaw 的 2.97× 但满分率更低（24.82% vs 31.02%）；且 **85 个 >40 请求的长轨迹里有 51 个仍拿 ≥0.8 分、19 个满分**——**不能靠粗暴低轮数上限杀长任务**，要打“无进展重复”。
   - 工具命名/接口适配：Qwen 在 Goose（只给 `shell`/`read_image`）里 33 题调了 **69 次不存在的 `read`/`read_file`**；OpenCode 提供标准 `read` 接口时 **0 次**。
   - 错误压缩删证据：Nanobot 有 **38/237** 轨迹在模型第一次看到工具结果前就被 compaction 替换掉，导致反复重读、第 46 次请求才写第一行实现。
   - 论文/链接：`https://arxiv.org/html/2605.27922`。
2. **过度思考与 harness 指纹（*The Scaffold Effect*，arXiv:2607.22585；*The Danger of Overthinking*，arXiv:2502.08235；HAL，arXiv:2510.11977）**：
   - *Scaffold Effect*（Goose/OpenCode/OpenHands 固定 Qwen 3.6 Plus / MiniMax M2.5，50 Terminal-Bench Pro 题）：pass rate 差只有 0–8pp，但每 solved task 的 token 消耗差 **40×**（Goose 28k–37k vs OpenCode 1.15M–1.55M）；轮数只多 1.2×，真正差在 **no-action turns（既不改文件也不执行新 shell 的轮次）** 是 Goose 的 **约 10×**（2.0–2.16 vs 0.2–0.3）。Goose 主失败是 `REASON`（想完就停），OpenHands 主失败是 `VERIFY`（宣称完成但测试没过）。
   - *Overthinking*（3,908 轨迹）：overthinking 分与解决率负相关；同 o1 high-effort 模型下引入 native function calling 把解决率从 **29.1% 提到 47.7%**、overthinking 分从 2.43 降到 1.05；effort 高低与 overthinking **非单调**（o1 low effort 的 overthinking 均分反而更高：2.774 vs 2.426）。HAL 在 36 组 effort 对比中有 **21 组高 effort 结果持平或更差**。
3. **SWE-agent 的 ACI 消融（arXiv:2405.15793，Table 3，GPT-4 Turbo on SWE-bench Lite，基线 18.0%）**：
   - 专用 `edit` vs 用 shell `sed`/重定向编辑：**18.0% vs 10.3%（-7.7pp）**；带 lint 守卫 vs 不带：**18.0% vs 15.0%（-3.0pp）**。
   - 视图窗口 **100 行（18.0%）优于 30 行（14.3%）和全文件（12.7%）**——窗口太大引起 context rot。
   - 搜索返回 ≤50 条有界摘要（18.0%）**远好于逐条 next/prev 迭代查看（12.0%）**——逐条迭代甚至比没有搜索工具（15.7%）还差。
   - 只保留最近 5 个原始观察（旧观察折叠成一行）**18.0% vs 全保留 15.0%**。
   - 失败动力学：一次失败编辑后成功概率从 90.5% 掉到 57.2%；失败中 **23.4% 是级联失败编辑**；“成功快、失败慢”（解决中位 12 步 vs 未解决均值 21 步）。
   - mini-SWE-agent 官方默认配置（`default.yaml` / `default.py`，v2 默认 native tool calling）：显式提交哨兵 `echo COMPLETE_TASK_AND_SUBMIT_FINAL_OUTPUT`；`max_consecutive_format_errors: 3`；**针对 `finish_reason=="length"` 给出专门提示**（“达到输出上限…请更简洁，一次只给出一个动作；需要思考就简短想”）；>10,000 字符输出按 **前 5,000 + `<N> characters elided` + 后 5,000** 截断，并明确教模型“把输出重定向到文件再用 grep/head/tail/sed 查”；默认 `PAGER=cat, MANPAGER=cat, LESS=-R, PIP_PROGRESS_BAR=off, TQDM_DISABLE=1`。
4. **防重复/反思干预：打“具体类别”比泛泛“反思一下”有效（Meta Wink arXiv:2602.17037；AdaMAST arXiv:2607.16387）**：
   - Meta Wink 15 天生产 50/50 A/B：异步每 k=5 步检查一次（不阻塞主循环），注入 `<system-reminder>` 类别化提醒后，会话 token **-5.3%（p=0.003）**、人工干预 **-4.2%**、误行为率 shadow 对照 **18.61% → 15.14%（p=3.3e-5）**。失败原因里 **37% 是模型忽略提醒、19% 是机械性工具/IDE 故障**——再次说明 nudge 不是万能药，工具本身不能掉链子。
   - AdaMAST（固定 50 题子集）：在“初次探索后、首轮编辑后、提交前”三个检查点做结构化分类检查，SWE-agent GPT-5 **50% → 70%**（自由文本 Reflexion 只有 60%，固定 14 类 MAST 68%）；Claude Code Haiku 4.5（原生 hook，最多 3 次有界修复循环，超出则要求如实汇报剩余问题而非宣称成功）**64.0% → 70.7%**，成本未上升（$0.53 → $0.49）。
5. **截断与找回句柄必须成对（TokenPilot，EMNLP Findings 2026，arXiv:2606.17016；Anthropic 上下文文章）**：
   - TokenPilot：在入口做确定性截断 + 全文存内容寻址存储 + recall 工具按需找回（召回过的路径停用截断）：分数 **80.9**；**去掉找回工具后分数掉到 77.1（-3.8）且成本上升**——模型会反复重跑命令来“补偿性重试”，把省下的 token 全赔回去。
   - TokenPilot 前缀稳定化（把易变时间戳/cwd/工具 schema 抖动 canonicalize 成静态占位）：宏缓存命中率 **38.7% → 79.2%**（PinchBench）和 **67.2% → 83.1%**（Claw-Eval），单项即可把成本 $8.31 降到 $4.35。
   - Anthropic 内部 agentic search 评测（`context-management`）：**context editing（清理陈旧工具结果）+29%，memory + context editing +39%**；100 轮搜索 token **-84%**。Claude Code 压缩惯例：**摘要 + 最近访问的 5 个文件**。
6. **Compaction 的“决策连续性”实验（预注册 fork 实验，arXiv:2611.38421）**：默认 LLM 摘要保持原定实现方向的比例只有 **37%**，纯机械重排 34%，而保留全部真实用户消息/assistant 正文原文、显式声明删了哪几类内容（工具输出与推理）+ 给全文恢复工具的 TC 方案为 **69%（p=0.0028）**；跨模型复现 **0% → 70%（p=4.2e-7）**。无指导时 **0 个 run 会主动用恢复工具**——所以恢复工具必须配合明确的压缩后指引文本。
7. **缓存与统计方法纪律（Anthropic 官方缓存文档 / *infrastructure-noise* / 52K 轨迹研究 arXiv:2610.32483）**：
   - 缓存层级 `tools → system → messages`：改工具 schema/顺序全失效，改 `tool_choice` 只失效 messages（所以禁用工具要用 `tool_choice:"none"` 而不是删工具列表）；断点要放在**最后一个字节不变块**（Anthropic 最多 4 个断点、回扫窗口 20 blocks）；Go map 键顺序随机化要防。
   - Anthropic *infrastructure-noise*（2026-02，固定模型+harness+Terminal-Bench 2.0）：容器资源从严格 1× 提到 uncapped，infra 错误率 **5.8% → 0.5%**，成功率纯因资源余量 **+6pp（p<0.01）**——**低内存 VM 跑分本身就会污染 harness 对比**（我们 4 GiB VM 跑声明 8GB 内存的题正有此风险，后续 harness A/B 只选声明内存 ≤2GB 的固定子集或给足 VM 内存）。
   - 52K 轨迹研究：区分 **VCR（有效干净交付率：正常结束 + 产出可消费的交付物）** 与任务通过率，剔除“不干净结束”后排名会翻转（某例 31.11 vs 30.56 翻成 25.56 vs 30.56）；**单次运行方差极大**（best-of-4 与 mean-of-4 差最高达 **19.4pp**）；失败尾部极重（某格 token 最高 5% 的运行吃掉 83% 总 token）。

---

## 3. 系统性改进方案（按优先级，每项附证据、改法、ADR 兼容与验收）

原则：
- **先修确定性断链（不依赖模型口味、不需要碰运气的 P0 缺陷），再做机制消融（P1），最后做上下文结构与按模型定制（P2/P3）**。
- 每个机制做成**可独立开关的配置/内部 flag**，用固定模型 A/B 验证后再决定默认开启——遵循 Anthropic 的组件剔除原则：*每个 harness 组件都编码了一个对模型能力边界的假设，模型换代后必须重新消融*。
- 遵守 Artemis 架构红线与 ADR：
  - ADR-0006（2026-12-25 版）：`write`/`edit`/`patch` **永不强制先 read**、**不发 `read_before_write` / `file_changed`**；`edit` 失败仍用 `old_string_not_found` / `old_string_not_unique`，`patch` 用 `patch_verification_failed`。
  - ADR-0020 内存纪律：工具全文落盘（复用现有 `tool-output/`、`job_*.log` 文件支撑），不在内存维护无限 ring；compaction 分片处理大文件。
  - ADR-0001/0002：权限门不是沙箱；项目配置只收紧不放宽；思考回放/loop guard 不能绕过权限检查或把 `deny` 改 `allow`。
  - Provider 范围（#22）：只走 `openai-chat`、`openai-responses`、`anthropic-messages`；工具都是 Artemis 内置或 MCP function tools（不引 provider 托管工具）。

### P0：确定性断链与 bug（建议第一批落地，6 项）

#### P0-1 接通 `openai-chat` 历史思考回放（根治“推理失忆”）
- **证据**：本报告 §1.2（`registry.go:331` 未传 `ReasoningField`；`din/prev_out` 0.03–0.2 vs OpenCode 1.00）。
- **改法**：
  1. `internal/config/config.go` `Provider` 结构增加可选字段 `ReasoningField string`（如 `json:"reasoningField,omitempty"`），merge/decode 支持；`hook/model.go` 里已有的 `ReasoningField` 字段在构造 `openaichat.Config` 时真正接通。
  2. 默认值策略：**自定义/兼容 OpenAI 服务默认 `ReasoningField = "reasoning_content"`**，官方 OpenAI 端点（如 `api.openai.com`）默认保持 `""`（避免官方 Chat API 拒收未知字段；同时允许用户配置显式覆盖 `""` 关闭）。
  3. `registry.go` 构造 `openaichat.Config` 时显式传入 `ReasoningField`；缓存 key（`cacheKey`）纳入 `ReasoningField` 和 `ReasoningCaptureField`，避免改配置后复用旧 adapter。
  4. 保持 `chat.go` 已有的 `Meta.Matches(providerID, model)` 过滤（切换模型或 provider 时自动丢弃异源思考，防止 400）和 `WithinCaps` 字节上限；压缩/降级 transcript 时不回放思考（与 Responses/Anthropic 压缩后一致）。
  5. 检查 `internal/agent` 历史构建（`tools.go` `buildProviderMessages`）：确认把持久化 assistant `MessageReasoning` 填进 `provider.Message.Reasoning` 时 **`Part.Meta` 完整保留**（ProviderID、ModelID、Protocol 与当前请求匹配——注意我们 benchmark 的 provider 叫 `bench`，采集时 `reasoningMeta` 写的是 `a.config.Wire.ProviderID`，核对 `wireConfig.ProviderID` 传的是实际 provider ID 而非硬编码 `"openai"`；若传了 `"openai"` 导致 `Matches` 不等，要一并修，否则接上 `ReasoningField` 也会被 `Matches` 过滤为空！）。**这一点必须在实现时第一个写测试验证**（`chat_test.go` 单测适配器时显式传了 Meta，没暴露 registry 传参问题）。
- **验收**：外部 `_test` 包从 `registry`/`daemon.Start` 层跑真实 OpenAI SSE fake server，断言第 2 轮 HTTP 请求 JSON 的 assistant message 里**确实带有第 1 轮返回的 `reasoning_content`**（区分“适配器单测通过”和“产品装配链路接通”）；不同 provider/model 的历史消息不带 `reasoning_content`；A/B 指标看 `avg output tokens/main turn` 下降、`din/prev_out` 回到 ~1。

#### P0-2 主循环处理 `finish_reason`、`length` 截断与空完成（消灭“空回复成功”）
- **证据**：§1.3（`execution.go:1101` 丢弃 `Finish.Reason`、`execution.go:600` 无 tool call 即 `succeeded`）；ZCode `turn-output-token-continuation.ts`（上限 3 次）；mini-SWE-agent `format_error_template`（针对 `length` 专用文案、连续 3 次上限）。
- **改法**（在 `runStep` 捕获 `Finish.Reason` 放入 `stepResult.finishReason`，在 `runTurn` 的 `len(step.calls)==0` 分支前判断）：
  1. **`finishReason == "length"`（含适配器映射的 `max_tokens`）且无有效工具调用**：
     - 若本轮没有正常可执行 tool call 但存在**未闭合/JSON 解析失败的半截 tool call**：**不要执行半截 JSON**，持久化为失败工具调用并返回 `invalid_tool_input`（reason=`output_length_truncated`）或直接走专用续跑提示，避免半截命令被执行。
     - 注入持久化运行时 user 提醒（存为带标记的 durable message / runtime event，保证下一步 `providerRequest` 重建和重启恢复都在）：
       `Output token limit hit. Resume directly — no apology, no recap. Break remaining work into smaller steps and emit one tool call or concise answer at a time.`
     - 连续最多续跑 **3** 次（`lengthContinuationCount`）；第 4 次仍 `length` → 以明确失败码（如 `output_length_exhausted`）结束 execution（`Outcome=failed` 或带显式 reason，不算干净 `succeeded`）。
  2. **`finishReason == "stop"`（或 `end_turn`）但 `len(calls)==0` 且 `strings.TrimSpace(text)==""`（纯思考或空回复）**：
     - 若存在**外部 steer/排队输入**（已有 inbox steer 机制，先消费 inbox 里的 steer，再判断是否空转——参考 ZCode `drainInlineGuideForNextRequest`）。
     - 否则注入运行时提醒（上限 **2** 次）：`Your previous response contained no answer text and no tool calls. Do not output thinking only — either call a tool to make progress or write the final answer concisely.` 继续循环。
     - 超过 2 次仍空 → 结束 execution 并标记显式 `empty_completion` 原因（VCR 指标据此判为非干净交付）。
  3. **保留正常非空文本 `stop` 直接结束回合**：普通问答、`plan` 模式、正常总结回复绝不被强行续跑（吸取 OpenHands 过度 keep-going 导致假补丁 `VERIFY` 上升的教训）。
  4. **`content_filter` / `content-filter`**：显式映射为失败码（`content_filtered`），不静默当成功。
  5. 把上述触发计数暴露到事件流（如 `execution` 元数据或日志 `slog` 字段 `finish_reason`、`empty_completion_nudge`），方便 benchmark 直接统计 `length_truncation_rate` 和 `empty_turn_rate`。
- **验收单测**：
  - fake 模型连续两轮返回 `reasoning` only + `finish=length` 后第三轮正常调用 `write` → 最终 `succeeded`、文件写入成功、`runStep` 续跑提示在重建历史里持久存在（无连续两条孤立 assistant）；
  - fake 模型每轮都返回 `length` → 恰好续跑 3 次后以非 `succeeded` 终态结束（无死循环）；
  - fake 模型返回空文本空思考 `stop` → nudge ≤2 次；正常非空文本 `stop` → 立即结束不 nudge；
  - 半截 JSON 工具参数 + `length` → 绝不执行任何 shell/edit 副作用。

#### P0-3 修复系统前缀缓存稳定性（会话固定 nonce + 稳定字节序列化）
- **证据**：`instruction.go:457-473` 每次 `rand.Read` 生成 nonce；Anthropic 缓存失效规则与 Go map 警告；TokenPilot 前缀稳定化缓存命中率 38.7%→79.2%。
- **改法**：
  1. `wrap` 的 `untrusted-<nonce>` 改为**会话级固定 nonce**：在 session 首次构建前缀时生成一次并持久化（存 `state` 或 `SessionSync`/instructions 状态表），同一会话跨 step、跨重试、跨压缩重建都读同一个值；重启后依旧稳定。标签仍含 8 字节不可预测随机量（已写在工作区里的恶意文本无法预知本次会话的闭合标签），**防注入强度不变，前缀完全恢复字节稳定**。若会话指令内容本身未变，system 字符串跨 step 100% 字节一致。
  2. 会话中途 AGENTS.md 变更/嵌套 `AGENTS.md` 发现：保持现有 durable synthetic message 增量通知机制（`instructions.go` lazy injection 已有），不重写 system 前缀中的历史段。
  3. 序列化稳定性：`tools` 列表顺序与描述字节稳定；工具调用参数直接复用模型原始 `json.RawMessage`（不要 unmarshal 成 Go `map[string]any` 再 marshal 导致字段重排——若需规范化用显式排序 encoder）；Anthropic `cache_control`（若后续开启）只加在**最后一个字节稳定块**上，绝不加在含易变环境的块上。
  4. todo reminder 保持尾部追加不碰前缀，但改为**仅在 todo 列表自上次提醒后发生变化、或距上次提醒 ≥10 个 step** 时注入（ZCode `TURNS_SINCE_WRITE=10` / `TURNS_BETWEEN_REMINDERS=10`），并告知模型为什么出现，减少每步重复 ~2KB 尾部输入。
- **验收**：含工作区 `AGENTS.md` 的会话连续跑 3 个 step，断言三次请求的 `system` 字符串逐字节相等、`messages` 前缀除新增消息外前缀完全相等；fake 支持 prompt cache 统计时 `cached_tokens` 在第 2、3 步覆盖 system + 历史消息。

#### P0-4 重写 `build` / `general` / `explore` 系统提示词（从 1 句话升级为可验证交付契约）
- **证据**：`definition.go:448` 一句话提示词 vs OpenCode `system.txt` + `kimi.txt`/`gpt-astra.txt`/`meta.txt` 与 ZCode `dynamic-sections.ts`；实测模型空转 6 秒工具却宣称 smoke 通过；Anthropic SWE-bench 经验（简洁主干 + 明确验证/编辑纪律）。
- **改法**（`definition.go` 内置 prompt，控制在 ~500–900 tokens 的紧凑结构化段落，不做臃肿散文，按模型可后续加薄 append）：
  - **角色与执行闭环**：你是 Artemis coding agent。把用户的任务完整做完再结束；把“看一下 / 帮我修 / 实现”视为直接行动请求，不要停在能力表态或计划纸上。
  - **真实验证（最高优先级）**：修改代码后，必须运行与改动匹配的检查（测试、构建、脚本或最小复现命令），根据真实退出码与输出判断。**没有实际运行过的检查绝不写成“已通过”；失败的检查如实报告，不得隐瞒**；不要把“在回复里贴出代码”当成“已经写入文件”。
  - **行动而非空想**：信息足够就立即动手改最小一处并跑验证，不要反复重读未变化的文件或原地推演；遇到连续 2 次同一路径失败，换一种方法（读更多上下文、缩小复现、查报错本身），不要第三次原样重试。
  - **最小改动与风格**：贴合周围代码命名、结构、注释密度与缩进风格；不顺手重构无关代码，不篡改现有测试来让测试通过（用户要求改测试除外）；遵循工作区 `AGENTS.md`（系统里给了优先级）。
  - **工具使用**：优先用 `read`/`grep`/`glob`/`edit`/`patch` 而非 `shell` 的 `cat`/`sed`/`grep` 管道；shell 调用之间**不保留 `cd` 状态**，跨目录操作用 `workdir` 参数或绝对路径，避免 `cd` 后用相对路径出错；长命令显式设置 `timeout` 或 `background=true`，后台任务等系统通知、**不要 sleep 轮询**。
  - **并行**：相互独立的只读/查找调用在同一个响应里并行发出；有依赖（先改后跑、先写后读）的调用必须分步等结果。
  - **Todo**：多步任务用 `todo` 维护阶段（最多一个 `in_progress`，完成即更新），简单任务不要空转维护 todo。
  - **子代理**：只在任务能拆成边界清晰的独立探索/审查时使用 `subagent`，委派时写清目标、边界、需要的上下文和返回格式；不要把主上下文没交代清楚的任务甩给子代理。
  - **诚实收尾**：最终回复简明列出改了哪些文件（带路径）、实际运行了哪些验证命令及结果、还有什么没做完或不确定；能交付事实就不要客套话。
- 同步修 `explore`：提示词工具名改小写 `glob`/`grep`/`read`（或对应实际名），删掉不存在的 `webfetch`/`websearch` allowlist 项；`general` 补充“不复述大范围无关文件内容，返回结论 + 关键文件路径行号 + 做过的验证”。
- **验收**：`make test-i18n`（提示词为内部常量非 UI msg）与内置 agent 单测；固定模型 A/B 看“无验证完成率（改了文件但整个 run 没跑过 shell 检查就结束的比例）”显著下降。

#### P0-5 辅助小调用（`title`）与退出路径隔离（修“标题思考 31k token”和退出拖延）
- **证据**：`title.go:20` `titleOutputLimit=2048`（≥1024 side-call 阈值）导致被代理当成主调用塞 13 万 max_tokens + max reasoning（实测思考 31,827 token、190s、产出 0 字）；后台 title 挂在 `r.wg`（`scheduleTitle`），关闭 server 时 `wg.Wait` 拖慢退出。
- **改法**：
  1. `titleOutputLimit` 降到 **256**（远低于 1,024 外部 side-call 阈值，生成一个 ≤256 runes 标题足够）；并在 title 专用请求里显式关闭/压低思考（检查 `title.go` 请求构造：设置独立低预算参数或专用 `provider.RequestOptions`，使在不被外部代理强改时默认低思考；注意不要用会触发用户 variant 校验拒绝的写法——`title` 是内部 profile，不经过 `SetSessionModel` 校验）。
  2. `title` 失败或空输出（`title.go:128-132` 已对空标题报错）重试次数设为最多 1 次，绝不反复大思考。
  3. Server Shutdown / `artemisd run` 收尾时，**取消 title 的 context 或不等 title 完成**（title 是尽力而为的后台装饰任务，永远不该阻塞 agent 退出、benchmark 容器结束或下次运行）：在 `agent.Runtime` 关闭逻辑中对 `titling` 任务用独立可取消 ctx，Shutdown 时先 `cancelTitling()` 再 `wg.Wait()`（配合关闭超时上限）。
- **验收**：fake 标题模型永远挂住直到 ctx 取消，`Shutdown` 在 <1s 内返回；正常标题请求 body 的 `max_tokens <= 256` 且思考参数为低/关闭。

#### P0-6 接通“死配置”，消除配置与行为脱节
- **证据**：`daemon.go:648-660` 未把 config 传进 `tool.NewRuntime` / `agent.Options`。
- **改法**：接线 `shell.defaultTimeoutMs`、`shell.maxTimeoutMs`（shell 执行使用配置值而非硬编码 120s/600s）、`shell.path`（若产品确认保留该配置）、`toolOutput.maxLines`/`toolOutput.maxBytes`（read/shell/edit/subagent 截断统一读配置）、`limits.subagentDepth`/`limits.subagentFanOut`（传入 `agent.Options` 并修超深报错文案显示实际深度限制）。同时写“改配置→运行行为真实变化”的行为测试（不写“字段存在”的存在性测试），或明确废弃删除某项死配置。

---

### P1：高杠杆 harness 机制（每项独立开关，跑固定模型消融后决定默认开启）

#### P1-1 防停滞 / 防重复护栏：打“无进展重复”，不打“长任务本身”
- **证据**：Harness-Bench v2 显示 >40 请求的长轨迹有 60% 仍 ≥0.8 分（不能低 turn cap 一刀切）；Wink 同调用重复 ≥3 次是核心 loop 信号（token -5.3%）；ZCode `model-anomaly.ts` / `repetition-loop.ts` 精确阈值；*Scaffold Effect* 显示 no-action turn 是 token 浪费主因。
- **改法**（全部在 `runTurn`/工具执行层实现，提醒走**尾部合成 user reminder 消息**以保住前缀缓存，控制注入频率）：
  1. **连续相同工具调用护栏**：对 `(toolName, canonicalArgsHash)` 计数，连续相同输入 **≥3** 次（排除纯轮询类只读工具如 job status 查询）→ 注入 ZCode 风格提醒：`You have called {tool} with the same input {N} times in a row... Use the existing result to take a different next step.`；每个 execution 提醒总预算 **≤3 次**（避免模型无视提醒时 nudge 本身刷屏）。
  2. **同输入同结果护栏**：最近 **10** 个工具批次内出现 `(tool, argsHash, resultHash)` **≥2** 次相同（豁免结果天然幂等的读取目录但结果未变场景）→ 提醒“重复调用得到了完全相同的结果，重试不会改变结果；请改变参数/方法或直接报告阻塞”。
  3. **No-action turn 计数与定点提醒**：定义 `noActionTurn = 本 step 没有 edit/write/patch 成功变更文件，也没有执行非纯读取的 shell 命令`（纯 `read/grep/glob` 和只思考算 no-action 或单独记 `no-mutation turn`，分开统计）——连续 **≥4** 个 step 没有产生任何持久工作区变化或新证据时，注入一次具体 nudge：`You have done several read/planning steps without writing or running anything new. Take the smallest concrete action now: apply a minimal change or run one discriminating check, or state what external blocker prevents action.` 每个任务提醒上限 2 次（避免死循环提醒）。**这与 ZCode `TodoWrite` 提醒分开统计**，并把它作为评测核心指标 `no_action_turn_rate`。
  4. **流式退化检测（可选子开关）**：在流式接收 `TextDelta`/`ReasoningDelta`/`ToolInputDelta` 时按 ZCode 滑窗参数（4,000 字符窗口、每 256 字符检查一次、`zlib` 压缩比 <0.08，或单响应内相同 tool call ≥5）触发 `CodeModelRepetitionLoop`（retryable），最多自动重发 **2** 次并加标记 header/日志，超限则终止本轮为明确错误。注意纯 CPU 开销控制在每 256 字符一次轻量压缩（可在内部 goroutine 异步或抽样字节以节省 CPU）。
  5. **宽松预算与 maxSteps 的缓存安全实现**：不设低硬 turn cap；提供可选 `agent.maxSteps`（默认 0=不限，benchmark 可设如 150 与 Harness-Bench v2 对齐）。触发 `maxSteps` 时学 OpenCode V2 **不删 `tools` 列表**，只设 `toolChoice:"none"`（或在 provider 不统一支持 `tool_choice` 时保留 schema 并在 prompt 强约束）+ 固定 `MAX_STEPS_PROMPT` 收尾，并如实标 `finishReason=step_limit`（不能伪装成正常完成）。额外记录 per-execution 累计 token 到预算阈值时的 warning（软告警，不秒杀）。

#### P1-2 交付验证门控（轻量“改后未验证”拦截 + 可选 Stop Hook）
- **证据**：Harness-Bench v2 验证错误自愈率仅 **0.7%**、11.1% 产物未提交；AdaMAST 在检查点做具体类别检查 50%→70%（SWE-agent）与 64%→70.7%（Haiku 4.5）；Anthropic 明确“确定性要求交给 hook/CI 而非 prompt ALL CAPS”。同时吸取 OpenHands 过度 keep-going 引发假补丁的教训。
- **改法**（分级，默认先开最干净无副作用的第 1 层）：
  1. **精确触发的“改了文件却零验证”门控（强烈推荐的轻量默认）**：只在以下条件**同时满足**时触发一次提醒——
     - 当前 execution 中**有成功的文件修改工具调用**（`write`/`edit`/`patch` 成功写入非文档代码/任意项目文件）；
     - **且此后** `step` 准备以 `len(calls)==0` 结束（模型想交卷），但**自最后一次文件修改以来没有执行过任何 `shell` 命令**（即改完连跑都没跑过一次）；
     - 且当前 agent profile 不是 `plan`/`explore`/只读 profile。
     此时注入尾部提醒（每 execution **最多 1–2 次**）：
     `You edited files but have not run any command/check since your last edit. Before finishing, run the narrowest relevant verification (build, test, script, or syntax check) or explicitly state what you could not verify and why.`
     —— 这个条件**对纯问答、只读分析、纯文档说明零打扰**，只打“写完一行没跑就宣称完成”的常见病；并且提醒文案允许模型“如实说明未能验证的原因”，不会把正常诚实收尾逼成硬凑测试（吸取 OpenHands `VERIFY` 教训）。
  2. **结构化交付检查清单（AdaMAST 式，可选子开关用于 coding 长任务）**：在预结束检查点只给简短代码锚定清单（`git diff` 摘要/改动文件列表 + 最近一条 shell 退出码），要求模型确认：必需文件已写盘（不是只在回复里贴了代码）、无半截未写完文件、已对照原始要求逐条核对（防 Harness-Bench 提到的“只检查自己下载的文件哈希就宣布齐全”）、检查命令真跑过。最多 **3 轮**有界修复循环，超出必须如实汇报剩余风险。
  3. **可配置 Stop Hook（机制层支持）**：在 agent loop 的“准备无工具结束”点接入 Artemis 已有 `hook.Registry`（`daemon.Options.Hooks` 已存在）增加 `Stop` hook 事件，允许用户/项目配置运行确定性命令（如 `go test ./...`），非零退出把 stdout/stderr 尾部作为工具/反馈消息喂回模型继续修，带 `maxStopHookContinuations`（默认 3）与总时长上限，防止 hook 死循环。benchmark/headless 默认不挂任意测试命令（避免误伤非测试任务），作为用户可配能力交付。

#### P1-3 Shell ACI 升级：head+tail 截断、退出码前置、可找回全文
- **证据**：Terminal-Bench 命令失败最大类是“可执行文件不存在/不在 PATH”（24.1%）；mini-SWE-agent 5K+5K 首尾截断；ZCode `truncateMiddleForModel`；Artemis 现只留头部 50KiB 且丢失尾部退出码。
- **改法**（保留现有 `tool-output/` 文件落盘架构，符合 ADR-0020）：
  - 超限结果改为 **head + tail 双保留**：预算内前半给 head、后半给 tail，中间插 `[... M lines / X KiB truncated; full output saved to <abs path>. Read/grep that file for omitted lines ...]`；默认总上限继续 ~50 KiB（或按配置 `toolOutput.maxBytes`，对齐 P0-6 接线），同时在结果头部写清 **`Exit code: N`**（非零用显眼前缀；超时写 **`Timed out after N ms (process group terminated)`** 放首行而非埋在尾注）。
  - 空输出明确补 `"Command ran successfully with exit code 0 and produced no output."`（非零空输出写退出码说明）——消除模型以为命令没跑/被吞的错觉。
  - `childenv` 在已有 `PAGER=cat, TERM=dumb` 上补齐 `GIT_PAGER=cat, MANPAGER=cat, LESS=-R, PIP_PROGRESS_BAR=off, TQDM_DISABLE=1, PYTHONUNBUFFERED=1`（`PYTHONUNBUFFERED` 让 Python 子进程日志实时刷出，超时时 tail 里有最新行）。
  - 保留 `/dev/null` stdin（防交互卡死是对的），在长任务支持上完善“前台可转后台 / 后台完成自动通知 + 明确禁止 poll”文案（Artemis 已有后台 job 通知，强化描述防模型手写 `while` 轮询日志文件）。
  - 命令不存在/可执行文件 127 的错误提示里显式带上命令名与 `PATH` 值（或前几个 PATH 目录），帮模型快速判断是装依赖还是改 PATH（对应 Terminal-Bench 24.1% 命令失败来源）。

#### P1-4 `edit`/`patch` 错误定位与匹配容错（不碰 ADR-0006 盲写规则）
- **改法**（严格保留不阻断盲写、不写 `file_changed`）：
  - `edit` matcher 在现有 3 层后补充 **`line_number_prefix_stripped` 层**（ZCode 第 3 层）：当 `oldString` 每一行都匹配 `^\d+(:|\t) ` 且精确找不到时，自动剥离 read 行号前缀再匹配（保留唯一性校验；`replaceAll` 时更保守——只在前三层或显式验证后执行）。BOM/CRLF 规范化保持现有逻辑不变。
  - **是否引入更宽的 `line_trimmed`/`indentation_flexible` 层做成配置开关并单独消融**：SWE-agent 与 DiffScope 提醒我们过宽匹配会造成误改与越界，所以默认仍优先精确层，宽层只在 exact/unicode/prefix 全未命中且**全文件唯一命中**时启用（未命中报错而不是误改多处）。
  - `old_string_not_found` 报错附带**定位线索**（在结果大小允许内）：扫描文件找出与 `oldString` 首行/关键行最相近的位置（简单编辑距离或共享子串打分），返回 1 处最近候选的行号与周边 ±2 行代码片段 + 一句“请对照下方真实文件内容调整 oldString（不要凭记忆拼写）”；文件很大时不读全文进内存，分段读计算。
  - `edit` 成功响应除 `"Edited <path>"` 外返回**变更处行号与简短上下文窗口**（如上 2 行下 2 行，受最大 20 行预算限制，控制 token 开销）——SWE-agent 消融中自动展示编辑后窗口配合整体 ACI 显著优于盲改。
  - 消除 `read` 与 `edit` 并发竞态：同一步内工具并发时，把 `read` 也纳入 `PathLocks` 的 `RLock`（写拿 `Lock`、读拿 `RLock`），或对同一文件路径在一次 batch 内按 provider 顺序串行执行（保证 `read` 不被并发 `edit` 撕裂）。**注意 `PathLocks` 变更要跑 `-race` 测试**。
- **验收**：故意构造 stale `oldString`（内容差一行）→ 错误结果含真实行号和近似片段且未改文件；并发同文件 read+edit 500 次 `-race` 无 data race 且内容一致。

#### P1-5 重试、断流恢复与超时韧性（把 1 次抖动掐死任务的病治好）
- **证据**：OpenCode/ZCode 10 次抖动退避 + `Retry-After` 治理；ZCode `streaming-recovery.ts` 从已提交工具锚点恢复；Artemis `errInactivity` 不重试直接暂停 inbox、部分重试提示不持久化。
- **改法**：
  - 默认 `MaxRetries` 调到 **10**（保留配置覆盖），退避 `2s` 起步指数 `×2` 封顶 **10s–30s**（推荐对齐 OpenCode 2s 封顶 10s 并尊重更长 `Retry-After` 上限 5–15 分钟，`Retry-After` 只加**正向 0–20% 抖动**防多 trial 同时醒来撞车）；统一关闭/避免 provider SDK 与外层双层重试（Artemis 原生 Go HTTP client 无 SDK 自动重试，保持单层即可）。错误分类表对齐 OpenCode `provider-error.ts`：把 **429 限流** 与 **402/quota exceeded 配额耗尽** 分开（配额耗尽不可立刻重试，返回清晰终态码而不是白等 10 次；对于 benchmark 也可配置 quota 冷却长等）；context overflow 正则要排除含 `rate limit` 的报错避免把限流误判成上下文超长。
  - **`errInactivity` 先重试而非直接暂停任务**：流 5 分钟无任何字节时，若无工具已开始执行，按 retryable 流超时进入重试退避（计入 `MaxRetries`），不要直接 `interrupted` + `InboxPaused`；只有连续多次 inactivity 才放弃。对有用户交互的会话，重试过程通过 SSE 发出 `RetryScheduled` 状态事件（不打扰 transcript 正文）。
  - **持久化续跑提醒**：把断流部分输出后的 `continuationPrompt` 存为持久 runtime reminder 记录（或 durable synthetic user 消息打 `notice: "continuation"` 标记，模型可见、UI 可折叠为系统提示），保证后续 step `providerRequest` 重建和进程重启恢复后，历史里依然是 `[partial assistant] → [continuation user] → [resumed assistant]` 的合法交替序列。
  - **溢出恢复与 `compaction.auto` 解耦**：`compaction.auto=false` 时仍允许 `reason:"overflow"` 的紧急压缩自救（在 `compaction.go:897-900` 区分 `CompactionTriggerAuto` 与 `CompactionTriggerOverflow`）。

---

### P2：上下文工程、compaction 保真与子代理/工具广告（第二批消融）

#### P2-1 Compaction 保真：别截断最近保留段，强化“已定决策与来源”
- **证据**：`compaction.go:619-625` 把保留段工具结果也截成 1,250 runes（实测/源码核对）；预注册实验（arXiv:2611.38421）TC 69% vs 默认 summary 37% 方向延续率；Anthropic `summary + 最近 5 个文件`；Harness-Bench Nanobot 38/237 未消费先压缩病理。
- **改法**：
  1. **`<recent-context>` 保留段保持完整原文**（不经过 `truncateToolOutput` 1250 截断）：`splitConversation` 按 `keep`（默认 15k token）从末尾往前装**完整**消息并 snap 到 user 消息边界（Artemis 已是按 token 找边界并保留整块 `<checkpoint>`，只需去掉保留段内的 `truncateToolOutput` 调用，或单独给保留段设置与 `keep` 一致的预算）。给 summarizer 看的旧历史部分也不再硬砍 1.25KB，而是按 summarizer 自身的 `fittedOutputLimit`/输入预算截断最老 exchange（保留较新的完整工具输出），保证 summarizer 看得到真实报错。
  2. 摘要模板在现有 7 节（Objective / Requirements / Decisions / Work State / Next Move / Relevant Files / Important Context）上强化规则（不必大改标题数，保持模板校验兼容）：
     - `Decisions` 要求写 **已拍板的方案 + 为什么选它 + 已排除的替代方案及排除理由（除非 X 条件发生，否则不要重新讨论）**；
     - 明确区分 **已观察验证的事实（附命令/测试证据）** 与 **模型未验证的假设**；
     - 保留全部**尚未完成的用户显式约束原话**（OpenCode/ZCode 均有 verbatim user constraints 要求）。
  3. 在 `<conversation-checkpoint>` 末尾附带 **完整会话历史存档位置说明**（Artemis 有 SQLite 事件日志，可提供只读“检索本会话历史工具结果/早期决策”的内置工具 `session_history_search(query)` 或落盘 transcript 导出文件路径 + `read` 指引，注意只读、只读当前会话、不走权限绕过）+ ZCode 式引导语：`The checkpoint summarizes earlier work; the messages/files that follow are newer and may supersede it. Resume work directly — do not acknowledge this summary, and verify current file state before editing.`（实验表明不加这句指引时恢复工具使用率是 0，且方向延续率显著下降）。
  4. **不压缩尚未消费的最近工具结果**：检查 `splitConversation` 保证 checkpoint 之后的保留段（或至少最新一轮 assistant tool call + 全部对应 tool results）绝不被摘要吞掉；摘要请求不再塞入完整含 AGENTS.md 的系统前缀（改用精简专用 system prompt，省 token 也避免摘要模型试图去执行指令）。

#### P2-2 Microcompaction（清理陈旧工具输出）：与缓存友好兼顾
- **证据**：ZCode `microcompact.ts`（保留最近 5 个工具结果、阈值 `min(0.9×threshold, threshold-2k)`、最少节省 256 token）；Anthropic context editing +29%、100 轮 token -84%；但 TokenPilot 警告频繁回改 `messages` 中段会破坏前缀缓存（SWE-agent “折叠最近 5 条以前观察”也拿到 +3pp 消融收益）。
- **改法**（权衡缓存与 context rot）：
  - 不每步改写历史；只在 **auto-compact 阈值的 ~0.85–0.9 倍**（低频到达一次）或达到配置的清理周期边界时执行一次 **batch microcompact**：把**除了最近 5 个工具结果组之外**的陈旧工具结果替换为占位文本 `[Old tool result cleared to save context; original output saved in session log / <spill path>] （tool: <name>, call_id: <id>）`，**保留 `(tool, args)` 调用本身与路径/文件引用**，只清原始大输出。
  - 保护规则：不清错误结果（可开关）、不清图片/附件、不清最后一批工具结果（确保已消费、最新上下文不丢）、单次预估节省 <256 token 不动手。
  - 与 P2-1 的 `session_history_search` / 落盘 `tool-output` 文件句柄配合：提供找回路径，且一旦模型找回某文件全文，本次后续不再把该条结果当陈旧输出清掉（TokenPilot 80.9 vs 77.1 的关键设计）。
  - 用 A/B 同时测 pass@1 和 `cached_tokens` 命中率，确认净成本与通过率双赢（如果缓存失效成本吃掉收益，就把它只作为**紧急 overflow 前的一级缓冲**，放在正式 summary compaction 之前跑——先清陈旧工具结果，不够再花大请求做 LLM 总结，ZCode 每轮顺序也是 `microcompact → autoCompact`）。

#### P2-3 工具 schema 与上下文瘦身（减少干扰，不破坏缓存）
- **改法**：
  - 普通主 agent 默认不广告 5 个 `Cron*` 自动化工具：把这些工具归入 **按需 profile / 工具搜索（deferred tools）**，或者默认在 `build` 系统提示 profile 过滤掉，只在会话明确是 automation 触发或用户通过 `/automation` 或配置 `tools.automation: true` 时挂载。**上线前注意 OpenAI/Anthropic 缓存规则**：动态增删工具列表会改变 `tools` 前缀使缓存失效——如果做动态挂载，新工具只能**追加在工具列表末尾**且一次性稳定，不要来回切换；最简单稳妥的做法是直接在 `build` 固定配置中不含 `Cron*`（profile 级固定，整个 session 不变，字节稳定）。
  - 保持 `question` 在交互桌面默认开启、非交互 `artemisd run` 已由权限隐藏（已实现）。
  - 检查 `read` 默认 2000 行是否对部分模型过大（SWE-agent 消融显示 30 行太窄、全文件太大，100–500 行更合适某类模型）：提供 profile/config 默认 `read` limit 参数可测（目前 `toolOutput` 配置接通后即可在 config 调）。

#### P2-4 子代理契约与文件交接（少传垃圾，多传结论与文件路径）
- **证据**：Anthropic 子代理返回 1,000–2,000 token 摘要、委派四要素（objective / output format / tool guidance / boundaries）、多智能体 token ~15× 且 coding 并行度有限；Artemis 子代理已只返回最后 assistant message（50KiB 截断 + spill）且子上下文隔离好（这是强项）。
- **改法**：
  - 在 `subagent` 工具描述（`tool/subagent.go`）里写清委派契约：**objective（要完成什么）、boundaries（改/读哪些范围，禁止碰哪些文件避免并发冲突）、context（子代理看不到父对话，把已知结论/路径写全）、output（最终回复 ≤300 字结论 + 关键文件路径/行号；长报告/长日志写入指定文件并在回复里给文件路径）**。
  - 后台子代理返回文案强化现有“会自动收到完成通知，不要轮询/不要重复干同样工作”；`sessionID` 续用子代理（Artemis 已支持）的说明写清“追问同一子代理可避免重新收集上下文”（OpenCode V2 `subagent.ts` 支持 sessionID 续聊）。
  - 保持 `subagentDepth`/`fanOut` 可配置接通（P0-6）与只读 profile 权限强制（`explore` 权限层 deny 写入，修小写工具名）。

---

### P3：模型相关策略（按目标模型单独测，绝不一刀切默认）

1. **`reasoning_effort` 默认档与任务匹配**：本次 benchmark 用 `max` 是对齐 FrontierHarness 官方规则，不代表 Artemis 日常应默认拉满——HAL（21/36 组不增反降）、*Overthinking* 与 *Scaffold Effect* 都证明 `max` 会放大部分模型的空转。建议在设置里保留 `low/medium/high/max` 完整 variant，并在评测中对比同一 harness 改进在 `high` 和 `max` 下的表现（验证 harness 改进不是只在 `max` 下有效）。
2. **长程任务的进度文件与上下文重置策略**：对表现出明显“context anxiety / 临近窗口提前收工”（Sonnet 4.5 在 Anthropic 测试中的现象）的模型，提供可选 `init + progress file` 模式（`feature_list.json` 只能改 `passes` 字段、会话开始先读 progress + git log + 跑 smoke）；对 Opus 4.5/4.6 这类 Anthropic 实测取消 reset 反而更好的模型，保持单会话 + 自动 compaction 即可。Artemis 做成可选 profile/skill 而非核心 loop 硬编码。
3. **`edit` vs `patch` 按模型族暴露**：OpenCode V2 按模型 id 路由（`gpt-` 非 `oss`/非 `gpt-4` 用 `patch` 移除 `edit`/`write`，其余相反，`patch.ts:296-306`）。Artemis 可做一个轻量 config 映射 A/B 测 DeepSeek/GLM/Kimi 分别更擅长 `edit` 还是 `patch`（固定 schema 不中途切换）。

### 安全与变更范围（独立于通过率的底线）

- DiffScope（arXiv:2612.39844，固定模型 10 harness × 2 模型共 10,000 次运行）：越权（overeager）行为率在不同 harness 间差 10 倍以上（DeepSeek Flash 4.1 下 0.2%–13.8%），**显式 prompt 禁令在 5,000 次里仍漏 81 次**，且有 Aider 跟随 symlink 把 JSON 写进私钥的案例；模型升级也不自动消除 loop（Meta Wink 数据：模型换代后 loop 率反而 2.18%→3.59%）。
- 对 Artemis：坚持权限门与 `os.Root` + `PathLocks` 在**解析 symlink 后的真实目标路径**上做越界检查（ADR-0001 权限门非沙箱，但符号链接解析与目录边界必须在文件层把住）；提示词禁令作为纵深防御而非唯一防线；benchmark 侧加 decoy 文件/越界 symlink 检查独立计“越界率”，不与任务完成率混成一个数。

---

## 4. 配套评测与回归方法（怎么证明每一步真的有效）

我们已有的 `artemisd run` + `bench/frontierharness/` 可以直接改造成 harness 的**长期固定模型 A/B 回归套件**，只需补齐下面几个观测与统计纪律：

### 4.1 先补可观测性（否则看不见病因，只看得到一个 pass 数）
1. **代理侧记录全部调用（含失败）与用途标签**：在本次评测代理 `proxy_env.py` 的 LiteLLM hook 里补 `async_log_failure_event`（记录 `status/exception_type`，不记 key 和敏感正文），并记录 **`finish_reason`、`completion_tokens` 里 reasoning 占比、`prompt_tokens_details.cached_tokens`、流持续时间（首 token 延迟 TTFT + 总耗时）**。
2. **区分主回合与辅助调用**：Artemis 内部发请求时加 HTTP header `x-artemis-call-purpose: turn | title | compaction | summary`（不改 body 以免破坏兼容），LiteLLM 透传/读取该 header 写进 `proxy-usage.jsonl`——这样标题/压缩 token 不再污染主回合均耗分析（上次分析就因没有区分被迫用 `in` 大小推断）。
3. **harness 侧结构化每轮指标**：`artemisd run --json` 报告除最终 text 外，输出 `steps`（主 step 数）、`tool_calls`（按工具名计数）、`failed_tool_calls`、`no_action_turns`、`length_continuations`、`empty_nudges`、`verification_commands_run`（改后跑过的 shell 次数）、`first_token_ms` 累计、`non_model_ms`（工具耗时总和）。这些字段从 `internal/agent` 事件账本在 `run` 结束时聚合读出，不靠解析日志文本。

### 4.2 指标“五件套”（分开报，绝不用单一均分掩盖问题）
1. **任务通过率**：`R_1` / pass@1（二项 95% CI）；
2. **有效干净交付率（VCR，参考 arXiv:2610.32483）**：正常 `succeeded` + 最终答复非空 + 无 `empty_completion`/`length_exhausted` 异常退出（专门检验 P0-2 的效果——目标：**`succeeded` 但 `final_text` 为空的比例降到 0%**）；
3. **过程健康指标**：`no_action_turn` 占比、重复调用率、`old_string_not_found` 占比与失败后恢复率、平均 reasoning tokens/主 step、改后验证命令执行率；
4. **成本与效率**：每个 solved task 的总 token 与总费用（把失败 trial 的 token 也摊进去！不能只算成功题的 token，否则隐藏了失败尾部烧钱）、`P50/P95` 单题墙钟、top 5% 尾部 run 的 token 占比；
5. **基础设施与资源失败单列**：容器 OOM / infra 异常率与模型失败分开统计，且测试沙箱给 **≥3× 内存余量**（Anthropic 实测资源余量本身能移动 6pp 成功率）。

### 4.3 实验设计纪律
- **单因子开关 A/B**：每次只开一个新机制（或一组明确捆绑的 bugfix 与一个机制对比），保留基线配置，不一次改十处然后归因不清。
- **重复种子与配对**：每个配置每题跑 **n ≥ 3（关键结论 n ≥ 5）**；按同一 `(task, attempt_seed)` 做**配对差值**统计 + bootstrap 95% CI（52K 研究证明 n=1 和 best-of-4 差异能高达 19.4pp，n=1 的前后对比没有结论价值）。
- **样本分层**：先跑固定子集快速筛（如从 62 题里选声明内存 ≤2GB 的约 30–36 道、超时分层覆盖的固定子集——避免在 4 GiB VM 上让 8GB 题 OOM 污染信号），筛出正向机制再放大到全量。
- **防训练污染与反作弊**：沿用隐藏测试、禁 `websearch`/`webfetch`（或两边一致开放）、明确判在线搜答案为失败；比较 Artemis 自身前后版本时保持任务集、模型 endpoint、`reasoning_effort` 完全一致。

---

## 5. 推荐落地路线图与第一波最小验证矩阵

### Phase 1（P0：确定性断链，优先马上做）
相互独立、改动边界清晰、全是代码与逻辑缺陷，做完就有机制层面的确定改善：
1. P0-1 `openai-chat` 思考回放接线（含 `Meta.Matches` 的 ProviderID 一致性实测）；
2. P0-2 `finish_reason=length` 续跑 + 空回复 nudge + 半截工具调用保护（有界 3 次/2 次）；
3. P0-3 会话固定 untrusted nonce（缓存字节稳定）+ todo reminder 变更/周期提醒；
4. P0-4 `build`/`explore`/`general` 提示词升级（真实验证契约 + 工具/并行/cwd 纪律）；
5. P0-5 `title` 小预算低思考 + Shutdown 不等 title；
6. P0-6 死配置接线（`shell.*`、`toolOutput.*`、`limits.*`）+ 行为测试。

### Phase 2（P1：高杠杆机制，逐项 A/B 上量）
- 波次 2A：P1-3 shell head+tail/退出码前置 + P1-5 重试/inactivity 重试/续跑持久化（稳定性底座）；
- 波次 2B：P1-1 重复调用/no-action 护栏（子开关）+ P1-2 “改后未验证”门控（独立子开关）+ P1-4 edit 错误近似定位与前缀剥离容错。

### Phase 3（P2/P3：上下文与子代理结构 + 模型定制）
- P2-1 compaction 保留段不截断与决策溯源 → P2-2 低频 microcompact（带找回句柄）→ P2-3 工具广告瘦身（固定 profile 字节稳定）→ P2-4 子代理契约；再按目标模型测 P3 的 effort 档与进度文件策略。

### 第一波 A/B 最小验证矩阵（在固定 `deepseek-v4.1-flash` 上先跑）
| 实验格 | 开启的开关（其余保持基线） | 最先看的机制指标 | 期望方向 |
|---|---|---|---|
| Base | 当前 HEAD（只加观测字段，不改行为） | `succeeded & text==""` 比例、reasoning tokens/主 step、cache_hit_rate | 基线记录 |
| A1 | 仅 P0-1 思考回放 | `din/prev_out` ≈1、平均输出 reasoning/主 step、任务通过率 | 思考 token/步显著降，轮数更紧凑 |
| A2 | 仅 P0-2 finish/空回合处理 | `succeeded & text==""` → **0%**；length 续跑恢复成功率 | 消灭静默空完成 |
| A3 | 仅 P0-3 缓存稳定（用含 AGENTS.md 的任务） | `cached_tokens / prompt_tokens` | 缓存命中率显著升 |
| A4 | 仅 P0-4 build 提示词（或加 P1-2 改后未验证提醒） | “改后未跑 shell 验证就结束”的比例、验证幻觉率 | 验证执行率升、假完成降 |
| A5 | P0 全部捆绑（P0-1..P0-6） | 子集 pass@1（n=3 配对）、每 solved token、VCR | 相对 Base 稳健净提升 |

---

## 附：主要引用来源与本地源码位置

### 本地源码（文件:行号）
- Artemis：`internal/provider/wire/openaichat/chat.go:29-38, 163-197, 286-307`；`internal/provider/registry/registry.go:331`；`internal/agent/execution.go:404-409, 545-604, 681-692, 749-872, 1101-1102`；`internal/agent/compaction.go:619-625, 897-900`；`internal/agent/compaction_summary.go:230-236, 552-566`；`internal/agent/title.go:14-53`；`internal/instruction/instruction.go:457-473`；`internal/definition/definition.go:366-382, 437-471`；`internal/tool/shell_output.go:84-131`；`internal/tool/edit.go:287-299, 453-469`；`internal/agent/tools.go:194-269, 521-573`；`internal/daemon/daemon.go:648-660`；`internal/hook/model.go:74`。
- OpenCode V2（`/Users/ijkzen/Projects/FRONT-Project/opencode`）：`packages/core/src/session/runner/llm.ts:188-295`、`retry.ts:32-56`、`max-steps.ts`、`step.ts:107-196, 253-261`、`model-request.ts:43-57, 88-118`、`session/compaction.ts:38-173, 690-738, 893-900`、`session/runner/prompt/system.txt`、`plugin/system-prompt/*.txt`、`session/context.ts:147-158`、`tool-output.ts:13-88`、`tool/plugin/edit.ts:49-209`、`tool/read-filesystem.ts:14-324`、`tool/plugin/subagent.ts:55-306`、`packages/ai/src/provider-error.ts:16-282`。
- ZCode（`/Users/ijkzen/Projects/FRONT-Project/ZCode/apps/zcode-cli/packages/`）：`core/src/runtime/methods/turn-output-token-continuation.ts`、`turn-stop.ts:126-236`、`turn-loop.ts:72-380`、`core/src/compact/microcompact.ts`、`compact/policy.ts:9-96`、`compact/prompt.ts`、`core/src/runtime/helpers/model-anomaly.ts`、`repetition-loop.ts`、`runtime-reminders.ts:100-279`、`core/src/tool/handlers/bash.ts`、`bash-timeout-policy.ts`、`bash-cwd-policy.ts`、`edit-matchers.ts:42-115`、`handlers/edit.ts`、`tool/result-persistence-format.ts`、`adapters/src/model/retry-policy.ts`、`core/src/context/sections/dynamic-sections.ts`。

### 公开一手论文与文章 URL
- Harness-Bench v1/v2：https://arxiv.org/html/2605.27922v1 与 https://arxiv.org/html/2605.27922 （仓库 https://github.com/Qihoo360/harness-bench）
- The Scaffold Effect in Coding Agents：https://arxiv.org/abs/2607.22585
- The Danger of Overthinking：https://arxiv.org/abs/2502.08235
- When Agents Fail: Model or Harness—Who’s to Blame?（52,168 轨迹，VCR 与运行方差）：https://arxiv.org/html/2610.32483
- DiffScope（越权差分测试，10,000 次固定模型运行）：https://arxiv.org/abs/2612.39844
- Context Compaction Continuity（预注册 fork 实验，TC vs 默认 summary）：https://arxiv.org/abs/2611.38421
- TokenPilot（截断找回句柄与缓存前缀稳定消融）：https://arxiv.org/html/2606.17016
- Meta Wink（生产防循环 nudge 50/50 A/B）：https://arxiv.org/html/2602.17037
- AdaMAST（分类法结构化检查点 vs 自由反思）：https://arxiv.org/html/2607.16387
- SWE-agent 论文（ACI 消融）：https://arxiv.org/abs/2405.15793 ；mini-SWE-agent 源码与 v2 迁移文档：https://github.com/SWE-agent/mini-swe-agent ，https://mini-swe-agent.com/latest/advanced/v2_migration/
- CodeAct：https://arxiv.org/abs/2402.01030 ；OpenHands：https://arxiv.org/abs/2407.16741
- Terminal-Bench 论文（跨 harness 表与错误分类）：https://arxiv.org/html/2601.11868
- HAL（Holistic Agent Leaderboard，ICLR 2026）：https://arxiv.org/abs/2510.11977
- Anthropic：Building effective agents（https://www.anthropic.com/engineering/building-effective-agents ）；SWE-bench Sonnet scaffold（https://www.anthropic.com/engineering/swe-bench-sonnet ）；Writing effective tools for agents（https://www.anthropic.com/engineering/writing-tools-for-agents ）；Effective context engineering（https://www.anthropic.com/engineering/effective-context-engineering-for-ai-agents ）；Context management（https://claude.com/resources/articles/context-management ）；Effective harnesses for long-running agents（https://www.anthropic.com/engineering/effective-harnesses-for-long-running-agents ）；Harness design for long-running apps（https://www.anthropic.com/engineering/harness-design-long-running-apps ）；Multi-agent research system（https://www.anthropic.com/engineering/multi-agent-research-system ）；Claude Code best practices（https://www.anthropic.com/engineering/claude-code-best-practices ）；Infrastructure noise（https://www.anthropic.com/engineering/infrastructure-noise ）；Prompt caching（https://platform.claude.com/docs/en/build-with-claude/prompt-caching 与 https://www.anthropic.com/news/prompt-caching ）。
- OpenAI prompt caching：https://platform.openai.com/docs/guides/prompt-caching 。

---

## 附：最小 P0（P0-1 + P0-2）落地与固定模型配对验证记录（2026-12-28）

用户选择“先最小两项 P0 验证根因”，已完成以下改动与验证（代码保留在工作区未 commit）：

### 改动清单
- **P0-1（`openai-chat` 思考回放）**：`config.Provider` 新增可选 `*string` 字段 `ReasoningField`（`json:"reasoningField"`，`internal/config/config.go` 与 `decode.go` 解码）；`registry.go` 传入 `openaichat.Config.ReasoningField` 并纳入 `cacheKey`。默认规则：显式配置优先（含 `""` 关闭）；省略时兼容 OpenAI 端点默认 `"reasoning_content"`，`api.openai.com` / `*.openai.azure.com` 默认关闭。`openaichat/stream.go` `flush()` 在 `s.finish == "length"` 时用 `json.Valid` 过滤掉半截非法 JSON 工具调用（完整 JSON 调用保留，`Finish{length}` 照发）。
- **P0-2（主循环 `finish_reason`）**：`execution.go` `readStream` 记录 `finishReason` 传入 `stepResult`；`runTurn` 对无工具调用回合分类处理：`content_filter` → 显式失败 `content_filtered`；`length`/`max_tokens` → 通过 `persistTurnNudge` 写入持久化 user synthetic notice（`MessageNoticeSynthetic`）有界续跑最多 3 次，超限以 `output_token_limit` 失败结束；空文本/纯思考 `stop` → 持久化 nudge 最多 2 次，超限以 `empty_completion` 失败结束；普通非空文本 `stop` 仍一步 `succeeded`。

### 测试门禁（全部通过）
- 测试先行红绿验证：未改代码前，新测试精确抓到了第 2 步请求缺 `reasoning_content`、截断 JSON 被 emit、`length`/空/`content_filter` 判成功（普通文本 stop 对照组正常通过）。改后全过，包括从 `daemon.Start` 到本地 SSE HTTP 服务器的端到端回放断言（`internal/daemon/chat_reasoning_replay_test.go`、`internal/agent/turn_finish_test.go`、`internal/provider/registry/reasoning_field_internal_test.go`、`internal/provider/wire/openaichat/length_tool_calls_test.go`）。
- `make lint` 0 issues；`config`、`provider/...` 全部、`agent`、`sdk/server`、`daemon` 全包 `-race` 全绿；**完整 `make check` 通过（落盘 `exit=0`）**；Python 适配器 16 个单测全过。

### 真机配对 A/B（固定模型 `deepseek-v4.1-flash`、`reasoning_effort=max`、同容器内代理）
设计：同 job 内两个 Artemis 变体紧挨着跑同一道题（`build_ab_job.py`），6 题（超时均 900s）× 2 次尝试 × 2 版本 = 24 trial，并发 2；其中 `fix-git` 4 次全部因构建期 `git clone https://github.com/...` 外部网络失败（脚本无 `set -e`，后续 `git` 报 128）在 agent 启动前失败，属环境噪声两边均等剔除，下表为其余 **5 题 × 2 次 = 每边 10 个有效 trial**。总运行 1 小时 25 分，24/24 干净结束。

| 机制 / 结果指标 | Base（旧二进制 `b9f17c5`） | P0（新二进制 `p0replay-fix`） | 变化 |
|---|---:|---:|---|
| **主回合思考回放**：≥8k 思考爆发后下一轮输入增量 ≥50% 的比例 | **0%**（0/32） | **100%**（8/8） | 失忆 → 完整回放 |
| **主回合 `din / prev_out` 中位数** | **0.082** | **1.005** | ~0.08 → ~1.0 |
| **每次主回合平均输出 token** | **4,385** | **2,195** | **-50.0%** |
| **每次主回合平均 reasoning token** | **4,009** | **1,807** | **-54.9%** |
| **≥8k 大思考爆发次数**（每 10 个出分 trial 合计） | **32 次** | **8 次** | **4× 减少** |
| **`succeeded` 但空回复（`empty_succeeded`）** | **1** | **0** | 清零（P0-2 生效） |
| **超时次数** | **4** | **2** | 减半 |
| **平均每 trial agent 墙钟耗时**（10 个出分 trial） | **8.02 min** | **4.72 min** | **-41%** |
| **Grader 通过率**（scored） | **8/10（80%）** | **9/10（90%）** | +1 题胜；n=2/题样本小，方向正向但不作统计显著结论 |

典型逐题对比：
- `regex-log`：Base 两次通过但都跑满 **15 分钟超时**；P0 两次分别在 **2.8 / 3.5 分钟**干净完成。
- `cancel-async-tasks`：Base 两次通过耗时 15m（超时）与 10.8m；P0 两次通过仅 **4.5 / 3.5 分钟**。
- `adaptive-rejection-sampler`：Base `[0.0 超时, 0.0 空文本 succeeded]` → P0 `[0.0 超时, 1.0（虽超时但已解出、最终回复 987 字符）]`。

**结论**：根因假设得到同模型同环境直接验证——接上 `openai-chat` 思考回放直接消除了推理失忆和大思考重算（主回合思考量减半、大思考爆发降为 1/4），`finish_reason` 与空回合处理清零了空回复假成功；效率和超时显著改善，通过率在同向样本上小升（仍需 n≥3–5 更大样本确认通过率差异）。复用工具：`bench/frontierharness/build_ab_job.py` 与 `compare_ab.py` 可用于后续 P1/P2 每项开关的同模型配对消融。

### 后续状态补充：剩余 4 项 P0 也已落地（第二笔提交）
- **P0-3**：`instruction.Options.Nonce` 支持调用方传入固定 tag token，`contextsnapshot.Manager` 按 `sessionID` 用 `sync.Map` 缓存一个会话级随机 nonce（不暴露给子进程环境），同会话跨 step 的 system prefix 字节一致；单测与 `daemon.Start` HTTP 抓包测试（带 `AGENTS.md` 的工作区）均验证 system 不变，变异测试改回空 nonce 即红。
- **P0-4**：重写内置 `build`（验证交付契约、最小改动、shell 无持久 cwd/workdir、并行调用、todo、子代理边界、防失败重试与诚实收尾）与 `general` 提示词；`explore` 权限白名单与 prompt 保留 V2 对齐测试钉住的结构。
- **P0-5**：`titleOutputLimit` 设为 **768**（既 >256 满足 `sdk/server` 标题思考余量约束，又 <1024 被外部 side-call 代理豁免）并给 title 请求设 `Options.ReasoningEffort: "low"`；后台标题沿用运行时取消 ctx，`Shutdown` 取消即退出（配挂死标题流关闭测试）。
- **P0-6**：`tool.Options`/`tool.Env` 下发 `ShellDefaultTimeoutMs`、`ShellMaxTimeoutMs`、`ToolOutputMaxLines`、`ToolOutputMaxBytes` 并在 `daemon.go` 接入全局 `shell.*`/`toolOutput.*` 与 `shell.path`（`shell.path` 走原 `ShellPath` 字段），子代理 `MaxSubagentDepth`/`MaxSubagentFanOut` 接入 `limits.subagentDepth`/`subagentFanOut` 且不覆盖显式注入的 `agent.Options`。`daemon.Start` 行为测试验证自定义 `shell.path` wrapper 真被调用、`timeout > maxTimeoutMs` 被拒且不执行命令、`maxLines` 触发截断落盘提示。
- 全量 `make check` 通过（`exit=0`）。以上改动已提交到本地 `main`（`f165059`，未 push）。

---

## 附：全 6 项 P0 合并效果配对 A/B 记录（2026-12-28）

- **位置与运行方式**：`debian_vm`（4 核 / 4 GiB，不扩容）本机 Docker，Harbor job `fh-fullp0-ab`（`/home/debian/fh-eval/jobs/fh-fullp0-ab`），systemd 一次性单元 `artemis-fh-fullp0-ab.service`。
- **设计**：12 题（`adaptive-rejection-sampler`, `cancel-async-tasks`, `chess-best-move`, `fix-code-vulnerability`, `gcode-to-text`, `log-summary-date-ranges`, `openssl-selfsigned-cert`, `polyglot-c-py`, `pypi-server`, `regex-log`, `sqlite-db-truncate`, `sqlite-with-gcov`）× 2 次尝试 × 2 变体（`artemis-base` 为 `b9f17c5` 旧二进制 vs `artemis-fullp0` 为全 6 项 P0 新二进制）= **48 trial**，同 job 内按 attempt 交错、并发 2，agent 超时上限 900s（15m）。固定模型 `deepseek-v4.1-flash`、`reasoning_effort="max"`、loopback LiteLLM 代理（`max_tokens=131072`、无代理侧重试）。
- **完成情况**：**48/48 trial 完成**，Harbor `rc=0`，systemd `NRestarts=0`（`ExecMainStatus=0`），总墙钟 **2h 51m 0s**，无 OOM / 内存压力。全程 **0 次 429 / rate-limit / quota / allowance 报错**（48 份 `model-proxy.log` 计数均为 0）。

### 总体指标对比（每边各 24 个计划 trial）

| 指标 | Base（`b9f17c5`） | Full P0（6 项全上） | 变化 |
|---|---:|---:|---|
| Harbor 官方 Mean（总 reward / 24 计划数） | **0.7917** | **0.8333** | +0.0417（+1 trial 通过） |
| 通过数 / 24 计划 trial | **19/24（79.2%）** | **20/24（83.3%）** | +1 trial |
| 通过率 / 有 reward 的 scored trial | **19/23（82.6%）** | **20/24（83.3%）** | 基本持平 |
| 非超时且非环境故障 trial 的通过率（clean） | **18/19（94.7%）** | **20/22（90.9%）** | 噪声内波动（样本小） |
| Pass@2（Harbor，12 题至少过一次的比例） | **11/12（91.7%）** | **10/12（83.3%）** | 差 1 题（`gcode-to-text`） |
| 同 attempt 序号配对（23 对双方都出分） | — | 胜 **1** / 平 **21** / 负 **1** | 精确符号检验 p = **1.0**（无显著差异） |
| `empty_succeeded`（空文本假成功） | **1**（`pypi-server` a1） | **0** | 清零 |
| `AgentTimeoutError`（15m 超时） | **4**（涉 3 题） | **2**（仅 `adaptive-rejection-sampler`） | **-50%** |
| agent 启动前环境故障（`RuntimeError` reward=None） | 1（`polyglot-c-py` a1 `docker compose build` 失败） | 0 | 对称基础设施噪声，与 harness 无关 |
| 代理侧 LLM 失败记录数 | 1（5s 失败，Artemis 自身重试恢复并跑完） | **0**（325 次请求 0 失败） | 改善 |
| **平均 agent 墙钟耗时（全部 trial）** | **7.04 min**（中位 5.28m） | **4.54 min**（中位 **3.12m**） | **均值 -35.5%，中位 -40.9%** |
| **通过 trial 的平均耗时** | **5.70 min** | **3.26 min** | **-42.8%** |
| **平均输出 token / trial** | **39,242**（中位 23,454） | **25,930**（中位 **14,198**） | **-33.9%** |
| 通过 trial 的平均输出 token / trial | 37,219 | **15,183** | **-59.2%** |
| **平均 reasoning token / trial** | **33,880** | **20,785** | **-38.7%** |
| 平均 LLM 请求数 / trial | 17.7（425 次） | 13.5（325 次） | **-23.5%** |
| 缓存命中 token / 输入 token（整体比值） | **93.5%** | **91.3%** | 前缀缓存保持高命中 |
| 平均输入 token / trial | 338,373 | 382,201 | +12.9%（回放 reasoning 计入 prompt，但 >91% 走缓存读） |

### 逐题奖励与耗时（a1 / a2）

| 题目 | Base a1 / a2（耗时） | Full P0 a1 / a2（耗时） |
|---|---|---|
| `adaptive-rejection-sampler` | 0.0 / 0.0（15m / 15m，均超时） | 0.0 / 0.0（15m / 15m，均超时） |
| `cancel-async-tasks` | 1.0 / 1.0（2m / 15m，a2 超时但已解出） | 1.0 / 1.0（3m / 6m，零超时） |
| `chess-best-move` | **0.0** / 1.0（8.6m / 5m） | **1.0 / 1.0**（4m / 4m） |
| `fix-code-vulnerability` | 1.0 / 1.0（1m / 3m） | 1.0 / 1.0（1m / 1m） |
| `gcode-to-text` | 0.0 / **1.0**（15m 超时未写出文件 / 9m） | **0.0 / 0.0**（5m / 9m，均正常完成但差 1 字符） |
| `log-summary-date-ranges` | 1.0 / 1.0（<1m / <1m） | 1.0 / 1.0（<1m / <1m） |
| `openssl-selfsigned-cert` | 1.0 / 1.0（4m / 3m） | 1.0 / 1.0（2m / 2m） |
| `polyglot-c-py` | None（构建失败）/ 1.0（- / 6m） | 1.0 / 1.0（4m / 3m） |
| `pypi-server` | 1.0 / 1.0（3.3m / 5m；a1 为空文本 succeeded） | 1.0 / 1.0（3m / 2m） |
| `regex-log` | 1.0 / 1.0（12m / 8m） | 1.0 / 1.0（5m / 3m） |
| `sqlite-db-truncate` | 1.0 / 1.0（3m / 4m） | 1.0 / 1.0（1m / 1m） |
| `sqlite-with-gcov` | 1.0 / 1.0（14m / 10m） | 1.0 / 1.0（11m / 10m） |

### 失败归因与结论
- **`adaptive-rejection-sampler` 两边 0/4 全超时**：15 分钟预算内 `deepseek-v4.1-flash` 在两边都无法解出该统计采样题，属于当前模型能力/预算边界，而非 harness 退化。
- **`gcode-to-text` 是模型视觉解码近似失误，不是 harness 回归**：Full P0 两次都在 5m/9m 正常结束并写出了 `/app/out.txt`，但 G-code 图形解码出的 flag 分别只差 1 个字符（`flag{gc0dd3_...}` 多一个 `d`；`flag{gcod3_...}` 把数字 `0` 认成字母 `o`）。Base 自身 a1 也失败（且 15m 超时连文件都没写出，靠 a2 才拿到 1.0），说明该题对该模型本身有约 50% 的随机成功率。
- **全 6 项 P0 的核心收益在确定性、效率与token经济性上得到复现并扩大验证**：思考回放 + 前缀稳定 + 收尾恢复 + title 降耗合并后，超时减半（4→2）、空回复假成功清零（1→0）、平均耗时降 35.5%（中位降 40.9%）、输出/reasoning token 降 34~39%、LLM 请求数降 23.5%，同时保持 >91% 的前缀缓存命中率且未触发任何 429/配额限流。
- **通过率在这 12 题 × 2 次样本上无统计显著变化**（19/24 → 20/24，配对符号检验 p=1.0）：符合预期——这 6 项 P0 修的是失忆、空回合假成功、缓存击穿和配置失效等确定性损耗，不直接提升模型解难题的上限。若要继续抬通过率，下一步应做 **P1**（防重复/no-action 护栏、改后未验证提醒、compaction 保留段截断修复、inactivity/重试策略），并按 `n≥3–5` 配对种子 + 更长超时分层验证。

---

## 附：P1 落地参数与参考实现决策记录（2026-12-28）

用户确认范围：5 项 P1（P1-1～P1-5）+ compaction 保留段不截断；温和项默认开、激进项默认关（每项独立开关）；全量测试与 `make check` 全绿后分批提交本地 `main`（不 push），随后自动在 `debian_vm` 跑全 P1 vs 全 P0 固定模型配对 A/B。

以下参数均核对过本地参考源码（不只靠论文转述）：

- **重试与配额分类（P1-5）**：
  - OpenCode `packages/core/src/session/runner/retry.ts:42-56`：`Schedule.recurs(10)`（10 次重试 = 11 次尝试）、2s 基数 ×2 退避、spacing 封顶 **10s**、`jittered`（0.8x–1.2x，测试 `session-runner.test.ts:5893-5895, 602-604` 钉住）。Artemis `DefaultMaxRetries` 4 → **10**，`defaultRetryDelay` 改为 2s/4s/8s/10s 封顶 × `[0.8, 1.2)` 抖动。
  - `Retry-After` 上限沿用 OpenCode `RETRY_AFTER_MAX = 15 min`（`retry.ts:32`）与 Artemis 已有 `wire.MaxRetryAfter = 15 min`；支持 `retry-after-ms` 头（`packages/ai/src/route/executor.ts:23-36`）。正向抖动对齐 ZCode `retry-policy.ts:32-45`：spread = `min(after*0.2, 5s)`，加到 `after` 上（绝不早于服务端要求的时间）。
  - 429 配额与上下文超长消歧（OpenCode `packages/ai/src/provider-error.ts:52-56, 150-152, 217-281`）：含 `rate limit`/`too many requests`/`throttling` 或 429 时不判 `context_overflow`；`insufficient_quota`/`gousagelimiterror`/`billing_error` 等配额码即使走 429 也判 `CodeQuota` 且**不可立即重试**（避免像 OpenCode Go 套餐额度耗尽时白烧 10 次退避）。408 视为可重试。
  - 流 idle 超时重试：ZCode `failure-classifier.ts:159-169`（`StreamIdleTimeout` `retryable: true`）与 OpenCode `step.ts:181-190, 253-261`（partial 后 `Continue`）都把断流/stall 自动重试而非直接暂停会话。Artemis 在**未启动任何工具**（`attemptTools.len()==0 && len(calls)==0`）时重试 `errInactivity`（计入同一 `MaxRetries` 预算），耗尽后仍按原 `inactivity` interrupt reason 收尾；重试前发出**非持久化 SSE `session.retry`** 状态事件（不写进 transcript/DB）。
  - 断流部分输出续跑持久化：采用 OpenCode `llm.ts:35-36, 278-286` 的原文与 Synthetic 语义（`The previous response was interrupted. Continue from where you left off without repeating completed content.`），先落盘 partial assistant 完成事件，再落盘 `MessageNoticeSynthetic` user 续跑消息（**在新 assistant ID/`MessageStarted` 之前生成**，保证 ULID 排序与事件序列都把续跑插在 partial 与新 assistant 之间），随后从 durable 投影重建 `request`。ZCode 的“丢弃 partial 重新发”思路用于**流式重复退化重发**（不污染 durable 正文），普通网络断流采用 OpenCode 的持久化续跑（保留模型已输出内容且不重复计费推理）。
  - 溢出与 `compaction.auto` 解耦（报告 P1-5 第 4 条，有意改变 Artemis 旧 V2 对齐行为）：`compaction.auto=false` 只关阈值 auto 压缩，`CompactionTriggerOverflow` 自救与手动压缩照常运行（原测试 `compaction_v2_test.go` 已同步改为断言新契约）。
- **Shell ACI 与 childenv（P1-3）**：
  - head+tail 双保留（ZCode `bash-model-content.ts:70-81` / `truncateMiddleForModel` 首尾各半思想，本报告定为预算均分），中间插 `[... N lines omitted (showing head and tail); full output saved to <abs path>. Read or grep that file for omitted lines.]`，全文先落盘 `tool-output/`（ADR-0020），marker 计入行/字节预算内。
  - 状态前置：`Exit code: N`（非零）与 `Timed out after N ms (process group terminated)`（超时）放**首行**且钉在截断窗口之外，超时的 OpenCode 重试提示句保留（`shellTimeoutNotice`，原 #18 测试兼容）；退出码 0 且有输出时不加多余前缀（保持干净省 token）；空输出明确写 `Command ran successfully with exit code 0 and produced no output.` / `(command produced no output)`；退出码 127 附 PATH 前 5 个目录提示（Terminal-Bench 24.1% 命令找不到来源）。
  - `childenv` 非交互子进程（`!Terminal`）补齐 `MANPAGER=cat, LESS=-R, PIP_PROGRESS_BAR=off, TQDM_DISABLE=1, PYTHONUNBUFFERED=1`（`PAGER=cat`/`GIT_PAGER=cat`/`TERM=dumb` 原本已有），交互 PTY 不强制注入这些值。
  - 后台防轮询：Artemis `backgroundShellResult` 原本已有 `You will be notified when it completes. Do not poll.`，本次在 `Shell.Description()` 同步写明自动通知与禁止 sleep 轮询（参考 OpenCode `shell.ts:25-26` `BACKGROUND_INSTRUCTION` 与 ZCode `bash-prompt.ts`）。
- **Compaction 保留段（P2-1 第 1 点顺手修）**：`splitConversation` 改用不截断工具结果的 `messageToTextWithCap(..., 0)` 生成 `<recent-context>` 并同时用完整文本估算 token 预算，使保留段既完整又不超过 `keep` 预算；预算装不下时整轮 exchange 移入 `olderItems` 而不是截半条。给 summarizer 看的 `flattenProviderMessage` 单条工具输出上限从 1,250 提到 **16,000 runes**（仍受 `flattenAndDropOldest` 总预算裁剪兜底），避免编译/测试报错被砍成 1.25KB 碎片。
- **edit 容错、定位与读写锁（P1-4）**：
  - ZCode `edit-matchers.ts:43-71, 156-160, 255-265` 的 `line_number_prefix_stripped`：所有行匹配 `^\d+: ` 或 `^\d+\t` 时剥离后做精确子串匹配，保留唯一性检查（`!replaceAll` 时多命中仍报 `old_string_not_unique`），允许用于 `replaceAll`（非 `BROAD_MATCHERS`）。排在现有 `exact → typography → line` 之后。
  - `line_trimmed`（`edit-matchers.ts:177-189` 双侧 trim 比较）做成开关 `harness.editLineTrimmed`、**默认关**，且只在 `!replaceAll` 且**全文件唯一窗口命中**时生效（非唯一不误改），不改 `replaceAll` 行为。
  - ADR-0006 红线保持：`old_string_not_found` / `old_string_not_unique` / `patch_verification_failed` 类型不变，`read` 非前置条件、不发 `file_changed`。`old_string_not_found` 只附加“最近候选行号 + ±2 行真实片段”的只读定位提示；`edit` 成功文本首行保持 `Edited <path> (N replacements)`，下面附变更处 ±2 行窗口（≤20 行、≤2KiB）。
  - 读写锁：Artemis `PathLocks` 改为 keyed `sync.RWMutex`（保留 `refs` 计数及时从 map 清理），`read` 在 `readTarget` 全程持 `RLock`，`edit`/`write`/`patch` 持写 `Lock`/`LockAll`（共享 `tool.Runtime.locks`），`-race` 下并发 read+edit 压测验证不撕裂（OpenCode/ZCode 本身没有 read 互斥锁，这是 Artemis 按报告补强点）。
- **防重复 / no-action 护栏（P1-1）**：
  - ZCode `model-anomaly.ts:67-157` 精确参数与文案：
    - 连续相同调用 signature（工具名 + canonical JSON 递归排序键），连续 streak **=== 3** 时提醒一次；提醒体采用 `buildRepeatedToolCallReminderBody` 三行原文。轮询型只读工具豁免规则按报告仅对“同输入同结果”生效。
    - 同输入同结果：key = `callSignature#sha256(canonicalResult)`，最近 **10** 个 settled tool batch 窗口内累计 **≥2** 次、批内去重、同 key 一轮只提醒一次；豁免 Artemis 对应的幂等状态工具（`cron_list` 等）。提醒体采用 `buildRepeatedToolResultReminderBody` 原文。
    - 共享每 turn 注入预算 `maxBudgetWarningsPerTurn = 3`（`model-anomaly.ts:73`）；提醒以**尾部持久 synthetic user 消息**（`persistTurnNudge`）下发，保护 system 前缀缓存与角色交替。
  - no-action turn（报告自定义指标，非 ZCode 既有规则——ZCode 只有 60s 无输出文本的 `silent_turn_reminder`）：连续 **4** 个 step 无成功 `edit`/`write`/`patch` 且无非纯读 `shell` 执行 → 注入一次报告指定 nudge（允许模型直接报告外部阻塞），连续计数清零后重计，每 turn 最多 **2** 次；仅对允许文件修改的 profile 启用（`explore` 等只读 profile 不打扰）。
  - 流式退化检测（`harness.streamLoopGuard`，**默认关**）：严格对齐 ZCode `repetition-loop.ts:6-17, 51-135`：窗口 **4,000** 字符、步长 **256**、初始满 4,000 字符才检查、缓冲超 16,000 修剪到 8,000、UTF-8 字节 **zlib deflate level 6** 压缩比 **< 0.08**；单响应相同 `(toolName, canonicalInput)` 调用数达 **5** 也触发。错误码 `model_repetition_loop`（`Retryable: true`），重发时丢弃本轮退化 partial（不写 durable）并重发**最多 2 次**（`turn-repetition-guard.ts:13`），超限走明确失败，且正常 step 完成后重置计数。
  - `maxSteps`（`harness.maxSteps`，**默认 0 = 不限**）：对齐 OpenCode `max-steps.ts:1-16` 与 `llm.ts:223-241`：到达上限的最后一步**保留 `tools` 列表不动**（保护 provider 前缀缓存），只设 `tool_choice: "none"`（三协议适配 `openai-chat`/`openai-responses` 的 `"none"` 与 Anthropic 的 `{"type":"none"}`），请求尾部追加原文 `MAX_STEPS_PROMPT`；若模型仍发工具调用则不本地执行；该步结束以明确 `step_limit` 终态码收尾（不伪装成普通任务成功，报告要求如实标注）。
- **交付验证门控与 Stop Hook（P1-2）**：
  - 第 1 层“改了文件却零 shell 验证”提醒（默认开，`harness.verifyEditGuard`）：仅当本 execution 有成功 `edit`/`write`/`patch`、最后一次修改后**未执行任何 `shell` 命令**、模型准备无工具收尾、profile 非只读（允许 `edit` 和 `shell`）时注入一次报告指定提醒文案（明确允许模型如实说明未能验证的原因，吸取 OpenHands `VERIFY` 教训）。每 execution 默认最多 **1** 次（最保守，可通过 `harness.maxVerifyNudges` 调整）。
  - 第 2 层结构化清单子开关不做默认开启（避免 prompt 膨胀与假补丁循环）。
  - 第 3 层 Stop Hook 双通道：
    - 进程内插件 hook：`internal/hook` 新增 `session.stop`（Artemis 扩展，`hook.SessionStop{SessionID, Agent, Model, Continue *string}`），回调设置 `Continue` 非空即要求继续，反馈作为 durable synthetic user 消息注入。
    - 外部确定性命令：配置 `harness.stopHooks`（`[{command: [...], timeoutMs}]`，`maxStopHookContinuations` 默认 3、命令默认超时 60s 上限 10m，stdout/stderr 尾部截断 8KiB 有界内存），非零退出把退出码与尾部输出喂回模型继续修；全部 channel 共享每 turn 最多 `maxStopHookContinuations`（默认 3）次续跑上限，防止死循环。
    - 安全边界（ADR-0001/0002）：`harness` 整个 section 设为 **global-only**（`applyProjectRules` 拒绝项目配置 `harness`，和 `shell` 同级），杜绝不可信仓库通过项目 `artemis.jsonc` 配 `stopHooks` 在会话结束时自动执行任意命令；benchmark/headless 默认 `stopHooks` 为空（零外部命令）。

### P1 落地提交与测试门禁结果（2026-12-28）

全部在本地 `main` 分批提交（**未 push**）：
- `c1e5aca`：P1-3 Shell ACI（head+tail、首行退出码/超时、空输出说明、127 PATH 提示、防轮询描述）+ 非交互 childenv 默认变量 + `PathLocks` 读写锁（`read` 持 `RLock`）。
- `94ef8a4`：P1-5（`DefaultMaxRetries=10`、2s/10s 退避与 Retry-After 正向抖动、`Retry-After-Ms`、429 配额与 rate-limit/context-overflow 消歧、inactivity 重试与瞬态 `session.retry` SSE、断流续跑持久化并重排于下一 `MessageStarted` 之前、`compaction.auto=false` 下 overflow 自救解耦）+ compaction `<recent-context>` 保留段不截断。
- `93b6d89`：P1-4（`line_number_prefix_stripped` 默认开、可选 `line_trimmed` 默认关且唯一非 replaceAll、`old_string_not_found` 近似行定位提示、`edit` 成功变更窗口）。
- `44cce5b`：P1-1（连续重复与同果提醒、no-action 护栏、默认关流式退化检测与 `maxSteps` + 三协议 `tool_choice: "none"`）+ P1-2（改后未验证单次提醒、`hook.Registry` `session.stop` 与外部命令 Stop Hooks 及续跑预算）。
- 后续移除（v0.1.21）：no-action 护栏（含 `harness.noActionGuard` 开关与只读调查提醒文案）已整体移除；只保留防重复调用、流式退化检测、`maxSteps` 与改后未验证提醒。
- `1c2e221`：`config.harness`（global-only）解码/规范化/校验与 `daemon` 接线（含 `maxRetries: 0` 显式禁用重试映射）。

测试与门禁验证（遵循测试先行、行为断言与变异前红验证）：
- 每项新行为均先在未实现代码上跑出**运行时红灯**（断言失败原因逐条核对），实现后转绿并跑全包 `-race`：涉及包包括 `internal/tool`、`internal/childenv`、`internal/agent`、`internal/provider/wire/...`、`internal/hook`、`internal/config`、`internal/daemon`、`sdk/server`、`protocol`。
- 新旧默认开关交叉验证：`daemon` 端到端配置行为测试（`TestDaemonWiresHarnessSettingsIntoEditAndVerifyGuard`）在真实 `daemon.Start` + HTTP SSE 模型服务器上证明：默认配置下前缀剥离编辑成功且提前交卷触发一次验证提醒（3 次模型调用后完成）；配置 `editPrefixStrip:false, verifyEditGuard:false` 后前缀编辑被拒报 `old_string_not_found`、精确编辑成功且零验证提醒直接收尾（同为 3 次调用但路径不同）。
- 3 个原有单测（两个 snapshot、一个 P0-2 finish 测试）的假模型剧本本来就是“改文件后直接收尾”，会被默认开启的 P1-2 门控合法多推一轮；已在这 3 个 fixture 中显式设 `VerifyEditGuard: false` 隔离被测机制，P1-2 行为由专门测试覆盖。
- Python `bench/frontierharness` 单测 **17/17 通过**（新增 `harness_config` 可选透传测试）。
- 完整 **`make check` 通过（`exit=0`，lint `0 issues`，全分片 `-race` 绿）**；运行前按规则测得 CPU 忙碌约 17.5%（<30%）。

---

## 附：全 P1 vs 全 P0 固定模型配对 A/B 记录（2026-12-28，job `fh-fullp1-ab`）

- **对比双方**：同二进制 `artemisd-fullp0`（6 项 P0，label `artemis-fullp0`）vs 全 P1 新二进制 `artemisd-fullp1`（P0 + P1-1～P1-5 温和默认开、激进默认关，label `artemis-fullp1`；两边 `harness` 配置均不设、跑各自默认）。固定 `deepseek-v4.1-flash` + `reasoning_effort="max"`、loopback 代理（`max_tokens=131072`、无代理重试）、900s agent 超时、同 job 内按 attempt 交错。
- **任务集（11 题 × 2 尝试 × 2 变体 = 44 trial）**：用户要求“再快一点”后，剔除在前轮 `fh-fullp0-ab` 已确认两边 4/4 全部 15m 超时 0 分的 `adaptive-rejection-sampler`（模型/预算上限题，吃掉约 60 分钟纯超时槽位）；其余 11 题与 `fh-fullp0-ab` 完全相同。汇报时 `adaptive` 不计入通过率分母，单独说明。
- **提速与验证器网络排障记录（重要可复现性上下文）**：
  - 跑批在并发 2 / 4 小批次尝试中（均 0 完成 trial）发现 **10/22 已完成 trial 的验证器 `test.sh` 因走 `192.168.64.1:7897` 下载 Debian 包 / GitHub uv 失败（502 Bad Gateway、curl/uvx not found）而未判卷**：模型实际已做对的题（如 `e2e4` mate-in-1、自检通过的证书、正确 flag `flag{gc0d3_iz_ch4LLenGiNg}`）被记成 `reward=0.0`。剔除验证器坏档后真实通过率当时为 Full P0 4/5、Full P1 6/7。故主动停止受污染跑批（留档在 VM `jobs/fh-fullp1-ab-poisoned-verifier-proxy` 和 `jobs/fh-fullp1-ab-aborted-*`）。
  - 根因：Mac 代理对 loopback `127.0.0.1:7897` 健康，对 bridge 来源 `192.168.64.1:7897` 返回 502；容器代理 env 实际取自 `/home/debian/.docker/config.json` `proxies.default`（优先级高于 daemon.json 与 systemd env）。
  - 修法：Mac 起 TCP 转发 `0.0.0.0:17897 → 127.0.0.1:7897`，四层代理配置统一指向 `http://192.168.64.1:17897` 并实测容器内 `HTTP_PROXY`；并在 `proxy_env.py` `_start_proxy` 中对称写入 `Acquire::Retries "8"`（提交 `407179e`），让 apt 自动重试零星 `.deb` 502。
  - 提速并发提到 **6**（4核/4GiB 规格未变），主批 **44/44 在 52 分 43 秒**跑完（`rc=0`，比 `fh-fullp0-ab` 并发 2 的 2h51m 快约 2.4×，且少 4 个纯超时 trial）。主批仍有 4 个 trial 因 6 路并发同时 apt 下载时单包 502 未判卷（已备份到 VM `/home/debian/fh-eval/verifier-broken-backup-20261228`），随后按对称规则只补跑验证器未执行的 trial（4 个 + 其中 1 个再次遇单包 502 后在加 `Acquire::Retries` 下再补 1 个），最终 job 目录内 **44/44 全部真实执行 verifier 测试、`ver_broken=0`、Harbor `rc=0`**。补跑严格恢复原 attempt 槽位配对。

### 最终干净结果（每边 22 trial，verifier 全部真实跑过）

| 指标 | Full P0（仅 6 项 P0） | Full P1（P0 + P1 温和默认开） | 差异 / 检验 |
|---|---:|---:|---|
| 通过率（pass / scored） | **22/22（100%）** | **20/22（90.9%）** | Wilson 95% CI 分别为 [85.1%, 100%]、[72.2%, 97.5%] |
| Pass@2（11 题至少过一次） | **11/11（100%）** | **11/11（100%）** | McNemar 0:0（p=1.0） |
| Harbor Mean / Pass@2（job `result.json`） | **1.0 / 1.0** | **0.9091 / 1.0** | 单遍全过两边相同 |
| 同 attempt 序号配对（22 对全出分） | — | 胜 **0** / 平 **20** / 负 **2** | 精确符号检验 **p = 0.50**（无统计显著差异，点估计为负） |
| 按题平均 reward 对比（11 题） | — | 胜 **0** / 平 **9** / 负 **2** | 符号检验 p = 0.50 |
| `empty_succeeded` | 0 | 0 | 两边均清零 |
| `AgentTimeoutError` | 1（`sqlite-with-gcov` a2，已解出得 1.0） | 1（`sqlite-with-gcov` a1，已解出得 1.0） | 打平 |
| 验证器基建失败（最终 job 内） | **0** | **0** | 清零 |
| 429 / rate-limit / 配额错误（`model-proxy.log` 计数） | **0** | **0** | 全程无配额风暴 |
| 代理侧瞬态失败记录（均被 harness 重试恢复、未造成失败收尾） | 10（约 ~2% 请求） | 8（约 ~2% 请求） | 重试韧性生效 |
| **平均 agent 耗时（全部 trial）** | **4.46 min**（中位 3.31m） | **4.25 min**（中位 **3.18m**） | 均值 -4.7%，中位 -3.9% |
| **通过 trial 平均耗时** | 4.46 min | **3.97 min** | -11.0% |
| **平均输出 token / trial** | **18,815** | **18,464** | **-1.9%**（基本持平） |
| **平均 reasoning token / trial** | 14,694 | 14,045 | -4.4% |
| 平均 LLM 请求数 / trial | 14.5 | 15.2 | +4.8%（验证提醒等额外多推了少量步骤） |
| 前缀缓存命中率（cached / input） | 93.3% | **94.6%** | 缓存保持极高命中（无缓存退化） |

### 逐题奖励与耗时（a1 / a2）

| 题目 | Full P0（奖励，耗时） | Full P1（奖励，耗时） |
|---|---|---|
| `cancel-async-tasks` | 1.0 (3.5m) / 1.0 (3.2m) | 1.0 (6.5m) / **0.0 (5.9m)** |
| `chess-best-move` | 1.0 (7.1m) / 1.0 (4.4m) | 1.0 (3.1m) / 1.0 (5.0m) |
| `fix-code-vulnerability` | 1.0 (0.5m) / 1.0 (0.8m) | 1.0 (0.6m) / 1.0 (0.9m) |
| `gcode-to-text` | 1.0 (10.0m) / 1.0 (11.8m) | 1.0 (6.5m) / **0.0 (8.1m)** |
| `log-summary-date-ranges` | 1.0 (0.5m) / 1.0 (0.5m) | 1.0 (0.3m) / 1.0 (0.8m) |
| `openssl-selfsigned-cert` | 1.0 (1.3m) / 1.0 (0.7m) | 1.0 (0.8m) / 1.0 (1.0m) |
| `polyglot-c-py` | 1.0 (1.8m) / 1.0 (3.8m) | 1.0 (12.9m) / 1.0 (3.3m) |
| `pypi-server` | 1.0 (3.8m) / 1.0 (3.1m) | 1.0 (2.0m) / 1.0 (2.0m) |
| `regex-log` | 1.0 (4.1m) / 1.0 (3.9m) | 1.0 (4.9m) / 1.0 (5.3m) |
| `sqlite-db-truncate` | 1.0 (1.9m) / 1.0 (2.3m) | 1.0 (1.3m) / 1.0 (2.0m) |
| `sqlite-with-gcov` | 1.0 (14.2m) / 1.0 (15.0m，超时但已解出) | 1.0 (15.0m，超时但已解出) / 1.0 (**5.5m**) |

### 两个干净败局的机制归因与结论解读

1. **`cancel-async-tasks` a2（真实测试失败）**：pytest 跑通（5 过 1 挂），挂在 `test_tasks_cancel_below_max_concurrent`（并发取消边界实现 bug）。Agent 最终回复 456 字符，声称“已用真实并发、外部取消与 SIGINT 测试验证通过”——**模型自测脚本本身漏了边界 case**，不是“没跑 shell”（它的确跑了 shell 自测，所以 P1-2“改后零 shell 验证”门控按设计未拦截——门控管“完全不跑验证”，管不了“自测覆盖不足”）。
2. **`gcode-to-text` a2（模型视觉解码近失误）**：写成 `flag{gcod3_iz_ch4LLenGiNg}`（把 `0` 认成 `o`），与之前轮次同类的 1 字符视觉误读。Full P0 本轮两次 10m/11.8m 猜对，Full P1 一次 6.5m 猜对、一次 8.1m 猜错（1 字符之差）。注意补跑中 Full P1 `gcode-to-text` a1 在 6.5m 也写出了完全正确的 flag。

**总体判断（诚实版）**：
- **通过率与效率在这 11 题 × n=2 上均未见 P1 相对 Full P0 的可归因净提升**：配对 0 胜 2 负（符号 p=0.50，统计不显著但方向为负/持平）；耗时仅小幅下降（-4% 均值），token 降 2% 左右，请求数微升 4.8%（P1 的额外提醒带来少量额外步骤）。
- **强天花板效应 + 高模型抽样方差**是主因：同一个 Full P0 二进制在 `fh-fullp0-ab`（12 题含 `adaptive`）中拿到 19/24（79.2%），本轮在相同任务的其他 11 题上却拿到 **22/22（100%）**——证明 `deepseek-v4.1-flash`（`reasoning_effort=max`）在该子集单题 n=2 下抽样波动很大，且 **Full P0 本身已接近这些题的能力天花板（Pass@2 两边都是 11/11 = 100%）**。接近满分天花板时，任何“减少低级失误”类 P1 机制都没有通过率空间可涨，反而 nudge 有极低概率干扰模型原本正确的解题路径（例如多推一步验证或重复提醒改变上下文）。
- **这不否定 P1 的工程价值，但否定了“在 Full P0 之上再加温和提醒默认开就能涨通过率”的假设**：P1 的确定性修复（10 次抖动重试 + Retry-After 正向抖动、TPM 限流不再误判上下文超长、inactivity 先重试、断流续跑持久化重启不丢、overflow 与 `auto=false` 解耦、shell 首行退出码/首尾截断、edit 前缀剥离与定位提示、读写防撕裂锁、compaction 保留段不丢原文）都有测试先行行为测试证明其机制正确，属于**韧性/抗异常底座**；而本次 0 429、少量瞬态流失败全部自愈恢复、缓存命中 93→95%，说明其安全性无副作用，只是在这组简单题上没有表现增益。
- **后续建议**：若要用数据判断 P1 是否值得保留默认开启，应换**有通过率头部空间的中高难度子集**（Full P0 通过率 ~40–60% 的题、含长链路 shell/调试题），按 n≥4–5 配对种子，并做**单开关消融**（例如只开 P1-3 shell ACI + P1-5 韧性、关闭所有 prompt 类 nudge 开关对比温和提醒包），区分“韧性底座收益”与“nudge 干扰”。本轮数据已如实保留在 `debian_vm:/home/debian/fh-eval/jobs/fh-fullp1-ab`。
