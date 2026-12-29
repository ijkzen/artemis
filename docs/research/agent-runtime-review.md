# Artemis Agent Runtime 缺陷与量化改进调研

- 日期：2026-12-28
- Artemis 基线：`75b4ab6aa6c8d39efc778b02745ca19908fcab5f`（本次审查起点；P0-1 修复提交为 `34e54ba`，Phase 0 夹具提交为 `964ca2c`）
- 范围：`internal/agent` 的准入、turn/step 循环、取消、工具并发、compaction、崩溃恢复、后台任务，以及支撑它们的 `internal/state`、provider stream、`jobs` 和 headless 观测出口。
- 边界：初始审查是只读产品源码审查 + 一个隔离的最小 bug 复现 + 现有 runtime 测试；随后完成的 P0-1 产品修复、Phase 0 故障注入夹具和 **Phase 1（P1-5 观测与基准）** 已纳入本文。**P1/P2 产品运行行为默认值仍未改变**（Phase 1 只加观测、指标、headless `--json` 增量字段和基准）。Phase 1 的实测数字均为固定 fake provider 微基准与观测开销测量（见 §7），**不是**真实模型任务质量 A/B，也不代表多会话真实负载下的延迟/吞吐收益。
- 与既有报告的关系：[harness-improvement.md](harness-improvement.md) 主要解决固定模型下的任务质量、harness 和 A/B；本文聚焦常驻 Server runtime 的正确性、可用性、资源治理和性能工程，不重复已修复的 finish reason、重试、shell 截断等问题。

## 0. 结论先行

Artemis 不是“缺少现代 runtime 基础设施”：它已经具备单会话单 actor、durable inbox/event log、执行 claim 与开始事件同事务、工具调用先于执行落盘、恢复次数上限、后台通知幂等投递等能力。这些基础比“重启后只恢复一张消息快照”更完整。

当前最值得处理的问题依次是：

| 优先级 | 发现 | 证据等级 | 主要影响 |
|---|---|---|---|
| P0 | execute panic 丢失部分正文；保留正文后 recover 又会因 nil `reasoningTrace` 二次 panic | **已由真实 execute 测试分阶段复现并修复** | panic 时正文持久化与进程级 panic 隔离 |
| P1 | 默认 auto 且跳过压缩的普通 step 读取两遍全量历史，实际压缩 step 读取三遍；compaction 后仍按全历史扫描 | 源码确定 | 长会话 SQL、JSON decode、分配与 GC 随历史持续增长 |
| P1 | 工具停止是 `cancel()` 后无超时 `Wait()`；通用 Tool 没有强制 deadline | 源码 + Phase 0 故障注入确定；Shutdown/资源影响需测量 | 不响应 context 的工具会让 actor 和终态事件长期卡住；优雅 Shutdown 最终会超时并留下未知状态 |
| P1 | provider 在工具已开始后断流，即使错误可重试也固定失败，不能从已提交 tool result 续跑 | Phase 0 committed-result 故障注入已复现 | 弱网下把已完成的工具工作变成 execution 失败 |
| P1 | `limits.executionsProvider=4` 没有生产消费者；缺 turn/agent-tree 总预算与跨会话、前台工具的统一资源包络 | 死配置源码确定；严重度需压测 | 配置承诺与实际行为脱节；多会话/子代理/工具可放大 provider、进程、内存与成本压力 |
| P1（先导） | 没有 turn 阶段耗时分解、按 attempt 指标和 runtime 性能基准 | **Phase 1 已落地最小观测、指标、`--json` 字段与四个基准套件** | 已能拆解逻辑/物理 attempt、TTFT、工具权限/运行/cleanup 与 context load 次数；P1-1/2/3/4 的行为收益仍需各阶段实测 |
| P2 | 单调度 goroutine 同步做多次 SQLite 查询，所有会话共享队头阻塞 | 源码确定；需压测定级 | 一个慢存储调用拖延无关会话的 wake/done/resume |
| P2 | 所有流中工具一律并发，没有 read-only/concurrent-safe 能力和工具级并发上限 | 源码与现有测试确定 | mutation 与 shell/verification 可交错；高扇出缺乏背压 |
| P2 | interrupt 只有 session ID，没有 expected execution/turn ID | Phase 0 真实延迟 HTTP 请求已复现 | 网络延迟下旧 Stop 可能误停刚开始的新 execution |
| P2 | SIGKILL 丢失当前 streaming 正文/reasoning；工具副作用恢复仍是 at-least-once | 源码明确 | 崩溃后部分内容丢失，非幂等副作用结果存在不确定性 |
| P2 | 若干按 session 缓存的锁/标记不随删除回收 | 源码确定 | 大量短生命周期会话造成缓慢、单调的内存驻留 |
| P2 | 每个非空 text/reasoning delta 都立即生成一个 transient event，无时间/字节合批 | 源码确定 | 高 token 速率下放大 JSON、锁、SSE 和客户端渲染开销 |

**推荐顺序不是按“看起来先进”排列，而是：先修 P0 → 不加行为变化地补观测和基准 → 修历史重建、取消与断流 → 最后用负载数据决定资源治理默认值。**

## 1. 方法、版本与证据纪律

### 1.1 参考版本

| 项目 | 一手源码 | 本报告使用的 commit |
|---|---|---|
| Codex | `/Users/ijkzen/Projects/RUST-Project/codex` | `18131270fe82ef947830840eb5d6923d4b82609f`（2026-09-30） |
| OpenCode V2 | `/Users/ijkzen/Projects/FRONT-Project/opencode` | `b020f1018b69dc539d11f7822a52ddaf5d792888`（2026-09-30） |
| ZCode | `/Users/ijkzen/Projects/FRONT-Project/ZCode` | `82a618d43999f50b22115cfba5d602ec2c6b9e8b`（2026-12-07） |

这些行号只承诺对应上述 commit。尤其 Codex/OpenCode checkout 不是 2026-12-28 的最新上游；本报告不把它们冒充为最新版本的全面审计。

### 1.2 证据标签

- **已复现**：本次实际执行了能区分有无问题的最小测试。
- **源码确定**：控制流、调用次数或 API 形状可直接从当前源码推出，不需要猜测。
- **结构风险**：缺陷机制存在，但用户影响和优先级必须通过负载、故障注入或真实轨迹定量。
- **参考差异**：只说明参考实现有一个可借鉴机制，不自动证明该机制适合 Artemis，也不自动证明它能提高任务通过率。

## 2. 三个参考实现真正值得借鉴什么

| 维度 | Codex | OpenCode V2 | ZCode | 对 Artemis 的意义 |
|---|---|---|---|---|
| 单会话执行 | 单 active task；submission 串行 | 每 session 一个 busy period + doorbell | turn reservation + command queue | Artemis 的 `active` 单 actor 方向正确，无需重写 |
| 取消 | 100ms 优雅等待后 abort Tokio task；进程另有强杀路径 | endpoint 先 ack，finalizer 异步 | 精确 execution ID 防陈旧 Stop；流中工具 abandon 有 250ms 等待边界 | Artemis 需要“停止确认、工具实际终态、执行终态”分别可观测且有界 |
| 持久化与恢复 | rollout writer、恢复前验证 turn/environment/权限条件 | write-ahead claim、10 次恢复、at-least-once | SQLite message/part/entry + 中断工具补尾 | Artemis claim 设计已接近 OpenCode；可借鉴 Codex 的恢复前置条件和 ZCode 的故障注入 |
| 工具调度 | 默认不支持并行；`RwLock` 让声明安全的工具并行，其余互斥 | 收到调用即并发，未设统一工具并发上限 | 默认 `maxConcurrency=10`；按 readOnly/concurrentSafe/destructive 分组；流中仅安全只读工具 | Artemis 不宜在“全部并行”和“全部串行”间二选一，应引入能力元数据与调度边界 |
| 资源治理 | 子代理 limiter；有跨 agent-tree 的共享 RolloutBudget 机制 | 跨 session 与恢复均不限制总并发 | workflow/subagent 有按 provider/model 的准入、公平轮转与冷却；主代理首发走 observer 直发，重试才参考冷却；工具/进程/内存另有专门限制 | OpenCode 的无限并发是本地 Agent 的取舍；Artemis 是常驻 Server，应独立测容量和公平性 |
| 历史/compaction | 以最新 Compacted 为重建基点 | 从最新 completed compaction 的 seq 起读 | message/part 物化存储 + checkpoint | Artemis 应先消除重复读取，再让读取范围随 active history 而不是全历史增长 |
| 可观测性 | turn e2e/TTFT/tool/token 指标；TurnProfile 分 sampling/compaction/tool_blocking 等 | 有 OTLP logs/tracing，但 runtime metrics 很少 | turn/step/model attempt/tool/compaction metrics；按 attempt 的 usage、TTFT、retry_count | Artemis 可直接组合 Codex 的阶段归因与 ZCode 的 attempt 账本，不必发明另一套分析术语 |
| 性能基准 | 没有现成 agent-turn 性能门禁；CI 主要 smoke bench | 核心 turn/tool/compaction 无持续基准 | 少量 perf repro 默认 skip 且不卡阈值 | 不能照搬一个现成套件；Artemis 需要自己建立可回归的 runtime 基准 |

关键参考锚点：

- Codex 工具并行锁：`core/src/tools/parallel.rs:205-209`；默认非并行：`tools/src/tool_executor.rs:122-124`。
- Codex 两阶段取消：`core/src/tasks/mod.rs:911-977`；TurnProfile：`core/src/turn_timing.rs:59-79,299-343`。
- Codex 指标：`otel/src/metrics/names.rs:3-72`；共享预算：`core/src/rollout_budget.rs:25-75`、`core/src/agent/control/budget.rs:11-20`。
- OpenCode 历史边界：`packages/core/src/session/history.ts:31-56,81-108`；恢复：`session/execution/restart.ts:23-99,220-228`。
- OpenCode 100ms delta 合批：`session/runner/publish-llm-event.ts:78-79,155-177`；中断快速确认：`session/run-coordinator.ts:147-193`。
- ZCode 工具调度：`apps/zcode-cli/packages/core/src/tool/scheduler.ts:48-58,85-103,154-202`；流中安全准入：`apps/zcode-cli/packages/core/src/runtime/methods/streaming-tool-coordinator.ts:399-422`。
- ZCode 收齐/合成结果、提交配对并从已提交 tool result 恢复：`apps/zcode-cli/packages/core/src/runtime/methods/streaming-tool-coordinator.ts:78-126,213-255,438-453`、`apps/zcode-cli/packages/core/src/runtime/methods/turn-tools.ts:88-119`。
- ZCode 指标：`apps/zcode-cli/packages/telemetry/src/agent-metrics.ts:44-185`；按 attempt 账本：`apps/zcode-cli/packages/adapters/src/storage/session-store/schema.baseline.sql:101-143`。
- ZCode 陈旧 Stop 防护：`apps/zcode-cli/packages/bootstrap/src/zcode-protocol-v4/commands/handlers/session-flow.ts:305-372`。
- ZCode workflow/subagent 准入与主代理 observer 例外：`apps/zcode-cli/packages/bootstrap/src/app/workflow-concurrency-governor.ts:67-78,501-521`。

## 3. 逐项缺陷与改进方案

### P0-1：execute panic 的部分正文 flush 与 recover 二次 panic

**状态：已修复；真实 execute 回归测试已覆盖。**

基线中的问题不是单独一次 nil 解引用，而是两个串联缺陷：

1. `runStep` 原来用 `defer r.clearStreaming(sessionID)` 清理内存流。发生 panic 时，该 defer 先于 execute 的 recover 运行，导致 recover 的 `Streaming()` 查询拿不到当前 message，部分正文没有 `message.completed` 落盘。
2. 将正常/错误返回的清理移到 `runTurn` 的 runStep 调用之后，panic 展开不再提前清理，execute recover 因而能进入 `completeMessage(..., reasoning=nil)`；此时 `reasoningTrace.data()` 对 nil receiver 访问 `t.parts`，会真正产生第二次 panic 并终止测试进程。
3. 最终修复同时包含：正常/错误返回仍在 `endStep` 前清理 streaming；panic 留给 execute recover flush；`data()` 把 nil trace 视为空数据。
4. 独立 diff 审查又发现重试交接中“旧 message 已完成、streaming 仍指向它”的窗口。`completeMessage` 现在成功提交后立即按 `(sessionID, messageID)` 清理对应 streaming entry，避免后续二次 panic 重复完成旧消息；新 internal 测试先证明旧行为会留下该 entry，再验证修复且不影响其他会话。

新增 `TestExecutionPanicFlushesPartialAndSettlesLedgerExactlyOnce` 从真实 Runtime 调度入口注入 provider panic，让当前工具实际启动并在 panic 时 cancel/join，同时预置一个历史 open tool call。它逐项断言：部分正文只有一个完成事件、当前工具有一个 `aborted` 终态、历史 open call 只有一个 `internal_error` 终态、execution 只有一个 `failed(code=panic)`、streaming entry 被清理、inbox reset 为 pending 且以 error 暂停、claim 被释放，且没有 succeeded/interrupted/consumed 等错误事件。

验证是分阶段完成的：基线下测试因部分正文缺失而失败；只移动 streaming 清理时测试进一步复现 recover 的 nil 二次 panic；加入 nil 防护后同一测试及全部账本断言通过。此前仅直接调用 `completeMessage` 的 overlay 只能证明 nil 方法本身会 panic，不能证明 execute 在基线上可达该分支；本段以真实 execute 测试纠正了那个过强表述。

Go 中任何 goroutine 的未捕获 panic 都会终止进程。title/background watcher 等其他 goroutine 的 panic 隔离仍是后续审查项，本轮没有借 P0 扩大修改范围。recover 当前仍只保存正文，不重写 usage/reasoning；若要保留这些材料，需要把它们挂到执行状态，而不是继续依赖 runStep 的局部变量。

**量化验收**：故障矩阵中 uncaught panic = `0/N`，每个已公告 tool call 的 terminal 数 = 1，每个 execution 的 terminal 数 = 1；不仅断言测试进程“没退出”，还逐项检查事件账本。

### P1-1：每个 step 重复全量重建，compaction 没有降低存储扫描成本

**状态：已修复（Phase 2 子项 1 完成，ADR-0031）**。Phase 2 已把 auto-skip 的 `loadConversation` 从 2 次降到 1 次、完整压缩步从 3 次降到 2 次（复用一致 snapshot 与已重建请求），并将 checkpoint 边界下推到单只读事务内的 SQL 查询（legacy `structured` 行走全量兼容分支）。实测 `auto-skip` 在 10k checkpoint 后历史的 mean 耗时降低 **97.8%**、SQL 行数从 `50,103` 降到恒定 **52**、`allocs/op` 从 ~50.2 万降到 ~1,030；无 checkpoint 的 `auto-skip` 加载次数与扫描量精确减半、耗时 -46.7%。完整前后对比表与 `make check exit=0` 见 **§8.1**；下文「原始缺口/诊断」保留作历史基线。

**P1-1 基线说明（Phase 1 实测）**：上述 2 次/3 次 `loadConversation` 已由 `TestCompactionTraceHierarchyAndP1ContextLoadBaseline` 和 `artemis.context_loads` 根 span 属性断言钉死，`BenchmarkRuntimeContextBuild` 实测的 SQL 扫描行数与上下文构建耗时见 §7 的 Phase 1 基线表；其中 `checkpoint=after` 固定 20 条活跃尾部消息但扫描行数仍随 checkpoint 前旧历史增长，直接量化了“compaction 限制 token 未限制 SQLite 扫描”的当前行为。

1. `runStep` 先调 `compactAndRebuild`（`internal/agent/execution.go:772-797`）。
2. `runCompaction` 在判断是否低于阈值之前调用 `loadConversation`（`internal/agent/compaction.go:883-959`）。
3. 即使本次没有 compaction，`runStep` 随后又从 `providerRequest` 调一次 `loadConversation`（`execution.go:797`，`compaction.go:475-480`）。
4. 若真正压缩，`compactAndRebuild` 已在 `compaction.go:868-880` 重建过一次请求，但 `runStep` 丢弃其返回的 messages，之后又重建。

每次 `loadConversation`（`compaction.go:356-379`）读取：

- 全部 messages + 全部附件元数据：`internal/state/conversation.go:446-471`；
- 全历史 `tool.called/success/failed` 并逐条 JSON decode：`internal/state/tool_events.go:51-114`；
- latest compaction、全部 message creation seq、全部 message notice：`internal/state/instruction.go:133-181`。

因此，在 auto 开启但未触发压缩的普通 step 中，`loadConversation` 固定发生 **2 次**；实际发生压缩时是 **3 次**（runCompaction、compactAndRebuild 内重建、runStep 再重建）；auto 关闭时因提前返回只有 1 次。更重要的是，`activeHistory` 是读完全部数据后再从最新 checkpoint 过滤（`compaction.go:382-421`）；所以 compaction 限制了发给模型的 token，却没有限制 SQLite 扫描和 JSON decode 的全历史成本。

当每步新增相近历史量时，累计工作量趋近二次增长；长会话即使 active context 已稳定，仍会不断增加本地 CPU、分配和 GC 压力。

**建议分两步，便于归因**：

1. **复用同一次一致读取**：auto 判断和 request build 共用 snapshot；压缩成功时直接使用刚重建的 request。先将“auto 开启且本次跳过压缩”的普通 step 从 2 次 `loadConversation` 降为 1 次，并消除实际压缩 step 的第三次读取。
2. **把 active boundary 下推到存储查询**：checkpoint 模式从最新 completed checkpoint 的 seq/creation boundary 起读消息和工具事件；工具调用建立物化 projection 或按 boundary 查询，避免每步从事件表重放全部工具历史。读取使用一个只读 transaction，明确 `conversationSnapshot` 的一致性语义。legacy 非 checkpoint compaction 的 `effectiveRecent` 仍依赖 `FirstKeptMessageID` 到 `StartSeq` 的旧消息（`compaction.go:424-448`），必须保留兼容读取分支，不能一刀切只查 boundary 之后。

OpenCode 的 `session/history.ts:31-56,81-108` 已从最新 completed compaction 的边界读取，证明“活跃上下文有界、存储读取也应有界”是可实现的；这不是要求照搬它的物化存储替换 Artemis event log。

**量化验收**：

- 固定 fake provider，构造 `N=100/1k/10k` 历史消息及多轮 compaction，采集每 step SQL 次数、扫描事件数、扫描字节、JSON decode 字节、分配字节、context-build P50/P95。
- 第一步优化的确定性断言：“auto 开启且本次未压缩”的普通 step，全量 `loadConversation` 次数 `2→1`，即这一阶段的全量扫描约减半；实际压缩 step 通过复用 compactAndRebuild 已重建的 request，从 **3→2**。**这些都不是整轮延迟同比例下降的承诺**。若未来要在压缩步做到 3→1，需要另行实现“旧 snapshot + 新 compaction 记录在内存中直接构造新 request”，并用字节/hash 对照证明与 DB 重读一致。
- 第二步的扩展性断言：checkpoint 前的历史翻倍时，活跃上下文不变，则读取事件数和 context-build 时间应基本不随旧历史增长。
- 正确性同时比较优化前后 provider request 的规范化字节/hash，覆盖普通、含附件、含 reasoning、含并发工具、连续 compaction 和 pending inbox 场景。

### P1-2：工具取消等待没有上限，Shutdown 只能超时退出

**状态：已修复（Phase 2 子项 2 完成，ADR-0032）**。工具取消现在走统一的 `ToolCancelGrace`（默认 **250ms**，Go `Options` 可调，不进 config）有界宽限：`stop()` 和 `wait()` 的取消分支都在宽限到期后把仍未完成的已启动工具落盘为 `tool.failed(outcome_unknown)`（明确告知副作用未知、不谎称 aborted），execution 无需等 `Run` 返回即可落 `interrupted/user`（或模型失败路径的 `execution.failed`）。每 slot 在锁内原子提交保证**迟到真实结果绝不写库或翻转 `ToolExchanges` 状态**（比 ZCode 原生 abandon 更严），straggler goroutine 由 `Runtime.RunningAbandonedTools()` 持续计数到退出。实测不合作工具 exec 终态 p50 从原先的不可达（`—`）变为 **253.3–253.6ms**，cooperative/shell/permission/ab-switch 正常路径基本不变（详见 §8.2）。下文保留原始问题机理与 Phase 0 历史表征说明。

- `stepTools.stop()` 只有 `cancel()` + `wg.Wait()`，没有 deadline：`internal/agent/tools.go:324-331`。
- 通用 `tool.Runtime.Execute` 最终直接 `plan.Run(ctx)`：`internal/tool/tool.go:660-678`；接口没有强制“必须响应 ctx”或独立的执行超时。
- actor 必须等 runStep 中所有工具 joined 后才写终态；`Runtime.Shutdown` 虽会等 actor，但自身可被调用方 ctx 打断（`internal/agent/agent.go:855-887`）。daemon 又把优雅关闭封顶为约 10s（`internal/daemon/daemon.go:1171-1208`），所以真实后果不是 Shutdown 调用永久阻塞，而是**到时返回错误、执行/工具终态未落盘，残留 actor/工具继续与后续 DB 关闭竞争**。

内置 shell 和 MCP 各自有超时/进程清理，这是优点；但它们不能证明未来内置工具、hook、文件 IO 或异常分支都会及时响应 context。一个不合作的 `Run` 就足以让 session 永远 active，并让终态不落盘。

**（历史表征记录）**原 Phase 0 测试 `TestInterruptUncooperativeToolWaitsForRunReturn`（P1-2 落地时已翻转为目标断言并改名为 `TestInterruptUncooperativeToolSettlesBoundedUnknownBeforeRunReturn`）曾通过公共 `Runtime.Interrupt` 和 durable projection 建立了可重复闸门：工具进入 Run、收到 `ctx.Done()` 后仍被测试扣住满 **500ms**，此时 execution 保持 running 且 open tool call 为 1；测试释放 Run 后，execution 才进入 interrupted/user，并最终各有一个 tool.failed 和 execution.interrupted，同时没有 tool.success、execution.succeeded/failed。250ms 是参考 Codex 100ms 与 ZCode 250ms 后选定的**初始夹具目标**，500ms 观察窗为目标保留定时器/调度余量，二者都不是已修改的生产默认值；Phase 1 仍需测量并确认最终预算。目标实现若承诺在该 grace 内进入 terminal/unknown，会在当前现状断言上变红；测试清理闸门保证失败时不会永久挂住，也没有把不合作 goroutine 误报为已回收。

**建议**：

- 给工具执行建立统一的 timeout/cancellation contract；shell/process/MCP 继续负责真正杀死外部资源，通用层不能把“ctx 已 cancel”误当成“副作用已停止”。
- 将三个时点分开度量：API 收到 Stop、execution 终态落盘、工具/子进程实际回收。
- 超过 cleanup grace 后进入显式 `outcome_unknown`/degraded 状态并保留追踪，不能 detach 后忘记仍在运行的 goroutine，也不能伪造普通成功。
- Go 没有安全的通用 goroutine kill；不要照搬 Codex 的 `JoinHandle.abort` 文案而不实现工具协作、进程组清理和有界收尾。

参考：Codex 100ms 后硬取消 task（`core/src/tasks/mod.rs:911-977`）；ZCode 的 250ms abandon 常量、`unknown_execution_state` 与有界等待见 `apps/zcode-cli/packages/core/src/runtime/methods/streaming-tool-coordinator.ts:45,168-187,438-453` 和 `streaming-tool-synthetic-result.ts:21`。

**量化验收**：对可合作、忽略 ctx、卡在权限、卡在进程清理四类工具分别测 `interrupt_ack_ms`、`execution_terminal_ms`、`tool_settled_ms` 的 P50/P95/P99/max。grace 只约束 Stop/execution 进入文档化终态或 unknown 的速度；实际 tool settle 和 goroutine 回收单独计时，永久不配合的 goroutine 只能保持可追踪，不能承诺回基线。对可合作工具和外部进程，残留进程/goroutine 最终回到基线；对不合作工具，unknown 不被误报为 aborted-and-stopped，残留数量必须持续可见。另断言 daemon 在既定 shutdown 预算内超时返回，而不是无限挂起。

### P1-3：工具开始后断流即失败，缺少“从已提交结果继续”的恢复层

**状态：已修复（Phase 2 子项 3 完成，ADR-0033）**。新增显式 `ReadOnlyTool` 能力白名单（首批准入内建 `read`，非接口同名假工具/MCP/shell/write 一律拒绝）与干净结算检查（`aborted`/`outcome_unknown`/未落盘绝不洗成安全），把已 settled 工具结果分为 `recoverable`（全干净只读，100% 续跑且旧工具重调 0 次）/ `partial_unsettled`（部分只读含 aborted/unknown，不自动恢复）/ `ineligible`（非只读/mutation/输入非法/partial start，不自动恢复）三档策略；可恢复路径从 durable 历史尾部 `RoleTool` 结果直接发后续模型请求（无 user nudge、同一 `step` 边界、`MaxRetries` 预算约束）。正式 `RuntimeStreamRecovery` 基准实测：可恢复场景恢复率 **1.000**、策略遵循率 **1.000**、重调/orphan/unknown 全 **0**、恢复窗 p50 **~2.17–2.18ms**；部分完成与 mutation 两档策略遵循率均为 **1.000**（详见 §8.3）。`TestProviderFailureCancelsToolsWithoutRetry` 使用非只读 `"hanging"` 工具，作为 `ineligible` 策略测试保持通过未改。下文保留原始缺口分析作背景。

Artemis 会在 provider stream 尚未 Finish 时启动工具（`internal/agent/execution.go:1269-1349`）。一旦任何 call 开始，错误路径明确禁止 retry/compaction（`execution.go:911-962`），目的是避免原请求重放导致工具重复执行。这是正确的风险意识，但当前实现把所有可恢复断流也直接变成 terminal failure。

`internal/agent/tool_concurrency_test.go:597-677` 更把“工具开始后，即使 rate-limit retryable 也只调用 provider 一次、execution failed”锁成现有行为。

Artemis 当前出错路径已经会停止并 join 工具、让每个 call 写入 success/failed，再关闭 assistant message（`internal/agent/execution.go:876-920,1062-1071`）；因此**首次结果配对落盘已经存在，缺的是在同一 turn/claim 内利用这些已配对结果发后续 provider 请求**。下一轮用户输入本就能重建这些结果。

**（历史 Phase 0 夹具描述）**原 `TestRetryableStreamFailureAfterCommittedToolResultStopsExecution`（P1-3 落地时翻转改名 `TestRetryableStreamFailureAfterCommittedToolResultRecovers`）曾等到实时订阅观察到 durable `tool.success` 后才注入 retryable rate-limit 断流，避免把“Run 已返回”误当成“结果已提交”。工具使用真实内建 `read`，测试 wrapper 只增加 Run 计数并保留具体 Read 类型；第二个 provider call 只有在请求保留原 user 消息、尾部 assistant call 的 ID/name/input 正确、RoleTool 的 call ID 配对且正文包含已提交读取结果时才返回成功，否则返回错误。另有 `TestCommittedReadContinuationRejectsUnpairedRecoveryRequest` 反例自测，防止这个恢复校验器空转。当时实测只调用 provider 一次、read 只运行一次、execution 为 failed/rate_limited（现已翻转，见 §8.3），tool.called/tool.success 各一次且没有 orphan call。P1-3 已把同一夹具翻转为两次 provider 调用和 execution succeeded，同时继续保持旧工具运行次数为 1；丢弃或错配 committed result 的错误续跑无法得到恢复成功响应。

ZCode 的参考路径不是简单重放原请求：先收齐/合成已接受工具的 result，提交配对历史，再从最新已提交 tool result 开新流（`apps/zcode-cli/packages/core/src/runtime/methods/streaming-tool-coordinator.ts:78-126,213-255,438-453`、`turn-tools.ts:88-119`）。但它的流中执行只准安全只读工具，且对超时未落定者保留 `unknown_execution_state`；不能把这套机制直接外推成“mutation/shell 恢复也必然无重复副作用”。

**建议**：

- 增加 turn 级恢复：复用当前已落盘的 message/tool 配对，从 durable conversation 构造后续请求，而不是重新执行旧 batch。
- 第一批只覆盖已安全 settle 的只读/幂等工具；对 mutation/shell、尚未公告的 call、不完整 tool arguments、已执行但结果未知者分别定义“可恢复、需人工、不可恢复”，不能用 `aborted/unknown` 把它们洗成安全。
- 若短期无法证明安全，至少把错误码和用户提示区分为“断流发生在已有工具之后”，不要与不可重试 provider 失败混在一起。

**量化验收**：在 `ToolCalled 后 / tool success 后 / 部分 sibling 完成后 / Finish 前` 注入网络错误；统计恢复成功率、每个 provider call ID 的实际工具执行次数、orphan call/result 数、unknown outcome 数和恢复额外 token。只对明确声明可恢复的只读/幂等且已 settle 场景要求恢复率 100%、runtime 主动重复调用旧工具 = 0、provider 历史配对错误 = 0；对 mutation/unknown 场景，验收目标是策略被遵守且 unknown 可观测，**不能保证模型之后绝不重做副作用**。不能只断言最终 execution 变成 succeeded。

### P1-4：provider 限流配置未接线，常驻 Server 也缺统一资源包络

**状态：原 Phase 3 子项 1 实现（ADR-0036，`8f28d4f`）已被 ADR-0040 整体取代撤回（2026-12-29 用户复核拍板，详见 §9.6 与 ADR-0040）**。用户核查后指出 `executionsProvider=4` 并非自己拍板、后台 job 容量不该去限制前台 shell、预算表从未要求加；源码与记录核查证实：`4` 是 `cd00460` 遗留 23 天无消费者的死配置默认值，报告原文写的是“**可选** cap / **可选的** budget”，而 ADR-0036 做成了默认硬 cap（4）与默认硬预算（15M token / 30m），其中 15M 在 ZCode 本来只是软提醒常量（从不停止 turn），30m 是自拟 `3×10m`。现行行为（ADR-0040）：① provider 模型请求并发**不限**，`providerStream` 直连 `Provider.Stream`；② 无默认树预算、`budget_exceeded` 终态路径已删除，`harness.maxSteps`（默认 0 不限）保留；③ `limits` 只剩 `subagentDepth`（1）与 `subagentFanOut`（4）两个活键（`<1` 拒绝只作用于项目源以保护 ADR-0002，全局用户配置不受该 `<1` 限制），6 个非 OpenCode `limits` 键按 `config_unknown_key` 警告忽略；④ 后台 shell job 按 OpenCode V2 重写为**数量零上限**、`BackgroundAll` 无条件全量转后台、`RecentFinished` 只裁已消费且无待投递通知的历史（`pty` 8/16 与 `inbox` 100 回到固定内置默认）。以下保留修复前原始证据与 §9.1 当时点实测作历史记录，不代表当前行为。

当前边界分散且没有覆盖整条执行树：

- `limits.executionsProvider` 在默认配置中明确为 **4**（`internal/config/config.go:152-163,394-418`），也有解析和配置测试；但全仓生产代码没有任何消费者。它当前不构成真实 provider 并发上限，属于配置契约与 runtime 行为脱节。
- 调度注释明确没有 global/per-workspace execution quota：`internal/agent/agent.go:938-942`。现有测试 `TestSchedulerRunsBeyondRetiredGlobalAndWorkspaceQuotas` 证明 12 个 session 可同时进入 provider stream（`scheduler_quota_test.go:120-191`）。本次实际运行该测试通过：`ok ... 2.826s`。该测试使用直接注入的 fake provider，证明的是 actor scheduler 不截流，不是对已声明 provider 配置的测试。
- 每个 step 为每个模型 tool call 启动一个 goroutine：`internal/agent/tools.go:241-295`，没有工具级 cap。
- jobs 的默认 16/session、64/global 只限制 background；`foreground` 明确绕过检查与计数：`internal/jobs/jobs.go:240-261,356-361`。`StartForeground` 入口在 `internal/jobs/block.go:12-18`；`BackgroundAll` 转后台时也不重新检查 cap/增加计数（`block.go:64-117`），而 `finishLocked` 对 foreground 提前返回（`jobs.go:545-569`），所以前台工作连 finished retention 都不走同一套生命周期。
- 子代理有每 parent fan-out=4、depth=1（`internal/agent/subagent.go:208-243`），但没有整棵树的 token/cost/wall-clock 总预算。
- `Harness.MaxSteps` 默认 0=unlimited（`internal/agent/agent.go:70-73`）；已有的 repeat/no-action nudge 是提示，不是资源硬上限。

OpenCode 也采用无限跨 session 并发，所以不能靠“与 OpenCode 一致”排除风险。ZCode 在 workflow/subagent 上提供按 provider/model 的准入、公平轮转与冷却，但主代理首发是 observer 直发、不排队也不看冷却，只有重试参考冷却（`apps/zcode-cli/packages/bootstrap/src/app/workflow-concurrency-governor.ts:67-78,501-521`）；Codex 则提供子代理 limiter 和共享 RolloutBudget 机制。Artemis 的 Server/Automation/多客户端场景需要自己的容量模型，不能误抄 ZCode 的主代理例外。

**建议**：

- 先明确 `limits.executionsProvider` 的契约：它限制的是每 provider 的逻辑 execution 槽，还是物理 HTTP attempts；title/compaction 等辅助调用是否计入。历史上的 quota 移除提交保留了该字段且 spec 仍写“still apply”，但当前没有实现可供推断。不要在不改文档的情况下悄悄选择一种语义。再建立统一 envelope，让 root execution、subagent、主模型/辅助模型请求、前台/后台进程都纳入可观测计数，并决定是否另加全局、workspace、provider/model 和 agent-tree 限制。
- 子代理、automation/workflow 的 provider/model 准入需要公平排队与 Retry-After 冷却共享，避免独立重试形成惊群；交互主代理首发可在“未选择物理 attempt 硬 cap”或明确不受该 cap 约束时采用 ZCode 的 observer 直发以避免额外等待，重试再进入共享冷却。**若选择对所有主请求实施物理 attempt 硬 cap，则这些请求必须全部经过准入闸，不能再 observer 直发。**
- 对自动化、headless 和 agent tree 提供可选的 step/token/cost/wall-clock budget；超限有独立 outcome，不能伪装普通成功。不要未经评测就给交互长任务设武断的小 maxSteps。
- foreground shell 不能因“不是 background job”而完全脱离进程容量统计。

**量化验收**：先设 `executionsProvider=2` 并同时驱动 8 个 session；按已定契约断言“每 provider 活跃 execution 数”或“物理 HTTP attempt 数”中的目标项始终 ≤2，同时分别报告这两项以及 title/compaction/subagent 的贡献，不能混报。所有请求最终完成且公平无饿死。随后在 `1/8/32/128` session、`0/4/16` 子代理扇出和不同工具批次下记录 active streams/processes/goroutines、RSS/heap、429 率、queue wait P50/P95/P99、solved tasks/CPU-second、每任务 token/cost。限流后的硬不变量是选定 cap 从不被突破、队列无饿死；吞吐是否提高必须由数据回答，不能预设“限流一定更快”。

### P1-5（先导工作）：观测与 runtime 基准不足，导致改进不可证伪

**状态：Phase 1 已落地最小观测、低基数指标、`--json` 增量字段与四个最小基准套件（见 [ADR-0030](../adr/0030-runtime-observability-opt-in-and-label-allowlists.md)）；P1/P2 调度、取消、重试与 compaction 默认值均未改。** 下述“原始缺口”是修复前状态，不再代表当前代码状态。

**原始缺口（修复前）**：

- 全仓没有 Go `BenchmarkXxx`；现有 `bench/frontierharness` 是任务质量/端到端评测，不是 runtime 性能基准。
- `artemisd run --json` 的 `headlessReport` 只有 `outcome/reason/code/detail/error/text/sessionID/model/durationMs`。
- runtime 有 durable events、tool `DurationMs` 和 message usage，但缺统一的 logical model call vs physical attempt、queue wait、TTFT、stream idle、compaction wait、permission wait、tool cleanup 维度；`session.retry` 是 transient 事件不落盘，compaction summary 重试/nudge/shrink 也不发 retry 事件，无法从 durable log 回放重建。
- 有 pprof（ADR-0019），但 pprof 回答采样时的 CPU/heap/goroutine，不等价于每个 execution 的因果耗时分解。

Codex 的 `TurnProfile` 将时间拆为互斥相位并保证加和守恒（`core/src/turn_timing.rs:58-351`）；ZCode 的 `agent-metrics.ts:44-245` 区分 `model_call`/`model_attempt`、首 provider event / 首 text、stream max idle、label 白名单与 `creation_drop`/`abandoned` 计数，并按 `maxActiveWriters` 限制活跃 span writer（`agent-trace-runtime.ts:104-180`）。本轮直接组合了 Codex 的互斥相位守恒模型与 ZCode 的 attempt/标签白名单/容量保护思路，没有另造分析术语。

**Phase 1 已落地的观测与导出模型**（span 名与因果树）：

```text
invoke_agent（gen_ai.operation.name=invoke_agent，每个 execution 唯一 root trace）
  ├─ inbox.wait
  ├─ context.build
  │    └─ compaction（含 summary 的 model.call(role=compaction) → model.attempt(role=compaction)）
  ├─ model.call（逻辑调用，role=primary；含 attempts/backoff_ms）
  │    └─ model.attempt（每次物理 Provider.Stream 调用，cause 区分 initial/retry/continuation/repetition_resend/overflow_compaction）
  ├─ tool.call（与 model.call 同级，反映流中工具并发；含 prepare_ms/permission_ms/run_ms 分段，独立 tool 时长）
  └─ snapshot.capture / event.append
```

- **依赖与 OTel 对齐决策**：新建纯标准库叶子包 `internal/telemetry`，不新增任何第三方模块（`go.mod` 与 `scripts/license-allowlist.txt` 不变，`make licenses` 不受新依赖影响），**不注册全局 OTel `TracerProvider`/`MeterProvider`**（否则会激活 ogen `protocol/oas_*.go` 全部 HTTP server/client span 和 `otelogen` 直方图）。span 带 `gen_ai.operation.name`（`invoke_agent`/`chat`/`execute_tool`；`compaction` span 另带 `"compaction"`，这是**自定义扩展值**而非官方 OTel `gen_ai.operation.name` 枚举值，接 OTLP 时需知悉）、模型名属性用 `gen_ai.request.model`（截断到 128 字节），以及非零时的 5 类 `gen_ai.usage.{input,output,reasoning,cache_read,cache_write}_tokens` 属性；内部指标名用 `artemis.*` 点分名（如 `artemis.agent.turn.duration`、`artemis.agent.context_build.duration`、`artemis.model.attempt.ttft`、`artemis.tool.execution.duration`），Prometheus 文本输出转为 `*_seconds`/`_total`（如 `artemis_agent_turn_duration_seconds`）。若未来接 OTLP，`artemis.model.call.duration` 对应 `gen_ai.client.operation.duration`、`artemis.model.tokens`（label `token_type`）对应 `gen_ai.client.token.usage`（映射写于 ADR-0030）。**Phase 1 未实现 OTLP wire 网络 exporter**（避免新增 OTLP/protobuf 依赖图），落地导出为本地 Prometheus 文本 `GET /metrics` 与本地 JSONL 文件，另有 `telemetry.SpanExporter` Go 接口供后续扩展。
- **导出开关与安全边界（全部默认关闭）**：
  - `agent.Options.Telemetry` 为 `nil` 时热路径只做 nil 判断，**在 `time.Now()` 之前返回，`AllocsPerRun == 0` 有测试断言**，不起 goroutine/timer/listener；每执行状态随 actor 结束释放，不在 idle session 上留常驻 map。
  - `artemisd` 新增 `--metrics-listen`（env `ARTEMIS_METRICS_LISTEN`）与 `--telemetry-spans-file`（env `ARTEMIS_TELEMETRY_SPANS_FILE`）；桌面托管子进程仅在对应 env 非空时按独立 argv 元素转发。两者均**只能由 CLI/env 或 Go Options 开启，不能由 `internal/config` 配置文件开启**（ADR-0002，未知 config 键被忽略并有测试证明）。
  - `/metrics` 监听器复用 pprof 的 loopback 绑定后校验、`Origin`/`Sec-Fetch-Site`/`Host` 防护、超时与 64 KiB 头/体上限，自带 `ServeMux` 只挂 `GET /metrics`，绝不挂 `Server.Handler()`、`http.DefaultServeMux`、OpenAPI、`sdk` 或 relay。span JSONL 文件用 `Lstat` 前置校验拒绝非 regular 文件和符号链接（FIFO 不会阻塞打开），并强制 `0600`。
- **低基数与隐私白名单**：每个 metric 的 label key 集合与每个 label 的枚举 value 集合都是硬编码白名单，未知 value 归一到 `"other"`；`tool_kind` 只放 16 个内建工具名、`mcp` 或 `other`；`error_code` 只放 `provider` 已知码与固定 runtime 码；`sessionID`、`executionID`、`toolCallID`、model/provider ID 绝不进入 metric label（有 canary 扫描测试验证 metric 文本不含 session ID/secret，且 500 个不同高基数值下序列数不增长）。span 属性也有 key 白名单、字符串长度/控制符清洗、数值非负校验和 32 key/span 上限；`prompt`/`input`/`output`/`arguments`/`result`/`error_message` 等键一律丢弃，错误只记归一 `error_code`/`error_type`，**不记原始 `err.Error()`**；Phase 1 不添加任何正文采集开关。
- **容量保护与故障隔离**：活跃 span 上限 `maxActiveSpans`（默认 4096，超出计 `capacity` drop 并返回零分配 no-op 句柄）；异步队列容量默认 2048，producer 非阻塞 `select ... default` 投递，满则丢弃并计 `queue_full`（队列 channel 从不 close，杜绝 send-on-closed panic）；`Shutdown` 将未闭合 span 统一按 `abandoned` 关闭并计 `artemis.telemetry.spans.abandoned`。exporter 在**单个后台 worker goroutine** 上按批执行（每批带默认 2s timeout 并包 `recover`），错误/panic 计入 `artemis_telemetry_export_errors_total` 后继续处理后续批次；exporter 若无视 ctx 永久卡死，最多卡住这一个 worker，执行线程永不阻塞，`Shutdown` 按调用方 ctx 超时返回而不挂住 daemon。刻意**不**为每批另起 goroutine（否则永久卡死的 exporter 会造成无界 goroutine 泄漏）。另有同步 `SpanHandler` 模式（`artemisd run` 和测试使用，零后台 goroutine、零队列丢弃，回调 panic 隔离并计数）和 FIFO `Flush(ctx)` 屏障（ForceFlush 语义，供基准在计时区外对齐 warm-up/末轮 span）。daemon `Shutdown` 在 runtime Shutdown 之后、store close 之前 best-effort flush 自有 telemetry；失败只 `Warn`，不影响 daemon Shutdown 返回值；调用方注入的 `Agent.Telemetry` 归调用方所有，daemon 不关闭。
- **账本与守恒不变量（有专门测试）**：
  - 每个 terminal execution（含成功、失败、用户中断、`execute` panic）恰有一个 root `invoke_agent` span 与唯一 `traceID`；root 关闭 defer 注册在 recover defer **之前**，保证 LIFO 下 recover 先完成 partial message 和终态落盘、root 最后闭合，子 span 均先于 root 结束。已 claim 执行的**所有** span 顶层 `executionID` 字段均等于该 execution ID（root 在 claim 提交后写入；claim 自身的 `event.append` 开始时 `executionID` 尚未由 SQLite 生成，在 `End` 前用已提交的 `events[0].ID` 回填；有全 span 断言）。
  - `tool.call` 的 outcome 与 durable `session.tool.success`/`session.tool.failed` 一一对应（含 `error_type=aborted` 的取消 `tool.failed`），测试逐 `toolCallID` 对账；`tool.Runtime.Execute` 原有 `DurationMs` 语义未改。
  - `model.attempt`（`role=primary`）覆盖单次 `Provider.Stream` 调用及 stream 读取（`stream.Close` 含在内），在工具 join 之前闭合，所以是物理模型请求时长。恒等式 `modelAttempts = modelCalls(attempts>0) + retries + continuations + repetitionResends + overflowCompactions` 由 attempt loop 所有 `continue` 出口的 `nextCause` 划分保证，并由测试断言；token 计数每次 attempt 只累加一次该 attempt 的 `Usage`（绝不按 delta 累加）。
  - 执行耗时用单活跃相位栈（只在执行 goroutine 上操作，无锁）切分 `queue`/`contextBuild`/`compaction`/`model`/`tool`（执行线程 join/cleanup）/`retryBackoff`（主模型 backoff）/`unaccounted`，整数 ms 满足 `unaccountedMs = totalMs - sum(其他 6 项) >= 0`，七项之和**精确等于** `totalMs`。
  - **口径说明（避免误读）**：① 流中工具与主模型 stream 并发重叠的墙钟归入 `modelMs`（Codex 式不重叠相位），单工具完整独立时长看 `tool.call` span 和 `DurationMs`；`compactionMs` 包含 compaction 内 summary 模型调用和 summary 退避，`retryBackoffMs` 专指主模型 retry 退避。② `queueMs`/`inbox.wait` 是 **`execute` 内部 actor 取件窗口**（不是 prompt admit→actor 开始执行的调度排队，后者看 Scheduling 基准的 `admit_to_started` 与 durable `TurnTimingBook`）；`compactionMs`/`compaction` span 在 `runCompaction` 的 auto-skip/阈值门槛**通过之后**才开始，门槛前的锁、`loadConversation`、`estimatePrompt` 时间经由 `compactAndRebuild` 调用时计入外层 `contextBuildMs`。③ `artemis.agent.context_build.duration` 是 `context.build` span 的 **inclusive** 时长直方图（包在 `compactAndRebuild` 外层时含内部 `compaction`，常规 auto-skip 归 `outcome="skipped"` 而非 `failed`），而 `timing.contextBuildMs` 是相位 self 时长（不含 `compactionMs`），两者定义不同。④ `artemis.model.tokens` 统计**物理 attempt** 吞吐（每次 attempt 的最后一次 `Usage` 计一次，含发出 Usage 后失败的 attempt），而 `run --json` 的 `usage` 汇总 durable `message.completed` 与 compaction 落盘 usage——发生重试时前者大于后者是预期差异。⑤ `title` 生成在 `execution.succeeded` 后独立 goroutine 运行、`GenerateSession` 是独立瞬态 API，二者**不纳入** execution 的 `modelCalls`/`modelAttempts`/usage/cost（避免 title 用量无 durable 归属导致账本对不上）；子代理子会话有自己的 session/execution/root trace，不滚入父 execution 计数（跨会话 agent-tree 预算属于 P1-4）；`Harness.MaxSteps` 的收尾 step 走正常 `runStep`，正常计入。
- **不改变运行时行为的审查不变量（含变异反证）**：
  - **B1 取消父 context 不变**：primary `attemptCtx` 的取消父始终是 `attemptTools.ctx`（仅用 `ContextWithSpan` 覆盖逻辑父 span 指针），保证工具 permission control decline 触发 `attemptTools.cancel()` 时模型流立即取消。临时把父改回 `callCtx` 做红色变异后，`TestControlDeclineCancelsStreamIdenticallyWithTelemetryOnAndOff` 如期失败（off/on 取消延迟 `1.627ms / 2.000227s`，撞到 2s `InactivityTimeout`）；恢复后转绿，且 off/on 持久事件类型序列完全一致。
  - **panic 不误报成功、终态落盘失败不误报成功**：命名返回 span（`model.call`/`context.build`/`compaction`/summary `model.call`）defer 用 `recover()` 以 `failed` 闭合后原值 re-panic；root 的 `succeeded`/`failed`/`interrupted` 只在 durable 终态批次 append **成功后**写入（`execution.started` 已落库但终态 append 失败时 root 以 `failed` + `error_code` 闭合，有 SQLite trigger 阻断测试）；容量挤掉 root span 时 turn duration 指标仍直接记录且不重复计数；`Flush` 与 `Shutdown` 并发或 worker 先退出时不会永久卡住（均有 `-race` 回归测试）。

**`artemisd run --json` 增量契约**（只改 `cmd/artemisd`，不改 `sdk`/`protocol`/OpenAPI）：

- 旧字段完全保留原语义：`outcome`/`reason`/`code`/`detail`/`error`/`text`/`sessionID`/`model`（仍是原始 `--model` flag）/`durationMs`（仍含 daemon 启动到 `Run` 返回的总墙钟）。FrontierHarness 的 `artemis_agent.py`/`compare_ab.py` 只读 `outcome`/`text` 并忽略多余 JSON 键，兼容无破坏。
- 新增字段（计数字段与 `timing` 子字段均不带 `omitempty`，零值也显式输出）：`executionID`、`resolvedModel`（取 `inbox.delivered` 的实际解析模型）、`steps`（窗口内 `step.started`）、`modelCalls`（发起至少一次 attempt 的 primary 逻辑调用）、`modelAttempts`（primary 物理请求）、`compactions`（窗口内不同 `CompactionID` 的 `session.compaction.started`）、`compactionModelAttempts`（summary 物理请求）、`toolCalls`/`toolFailures`、`retries`/`continuations`/`repetitionResends`/`overflowCompactions`、`usage`/`costUSD`、`traceFound`（bool，始终输出）、`timing{totalMs,queueMs,contextBuildMs,compactionMs,modelMs,toolMs,retryBackoffMs,unaccountedMs}`。
- `usage` 对窗口内 durable `message.completed` 按 `MessageID` 去重求和（含 partial flush 消息；P0-1 后 `completeMessage` 对每个 message ID 恰好一次）加按 `CompactionID` 去重的 compaction usage；`costUSD` 用 `catalog.FormatCost` 六位小数（advisory，非计费）。`traceFound=true` 表示观测到该 execution 的 root span，span 来源计数与相位 timing 有效；`traceFound=false` 时 span 来源计数保持 0（**不能解读为零模型活动**，durable `steps`/`toolCalls`/`usage` 仍有效），`timing.totalMs` 退化为 durable 事件时间差并全部放入 `unaccountedMs`（七桶之和恒等于 `totalMs`，纯函数 `applySpanObservability` 有单测覆盖兜底路径）。`Run` 后读取报告数据用 `context.WithoutCancel(ctx)` + 8s 超时，SIGINT/SIGTERM 取消主 ctx 后仍能输出完整 JSON。`artemis run` 的进程内采集器走同步 `SpanHandler`，并等待 root span 到达后读取 trace，无 sleep 轮询、无遗漏末轮 span 竞态（有测试断言）。

**Phase 1 四个最小基准套件（外加 `BenchmarkRuntimeTelemetryOverhead`）**：

- `make bench` 已加入 `Makefile`（可用 `BENCH`/`BENCH_PKG`/`BENCHTIME`/`BENCH_COUNT` 覆盖，默认 `-benchmem`，**故意不加 `-race`** 因为 race 会显著扭曲纯 Go SQLite 计时；正确性与 race 由普通 `-race` 测试保障；`Makefile` 已导出 `GODEBUG=goindex=0`）。基准**不进入 `make check`**（普通 `go test` 不带 `-bench` 不执行 `BenchmarkXxx`）。
- 所有基准用固定 fake/闭包 provider，**不保留请求切片**（避免 `fake.Provider` 在 `b.N` 轮里无限累积 `requests`），零真实模型网络，事件驱动订阅 `Recv(ctx)` 等待而非 sleep 轮询，样本切片预分配，逐 op 停表模式用 `b.StopTimer()` + `b.ResetTimer()` 清掉 loop 前时长/内存计数（Go 1.27 `StopTimer` 会累加前段时长，单写它会污染 `ns/op`）。
- 配套夹具不变量测试全部放在常规测试套件中（`make check` 会跑并带 `-race`），证明夹具真的到达声明的边界、账本恰好一次、请求配对一致，杜绝“基准在测错误夹具”。
- 各套件细节、实测结果与开销数字见 §7 的 Phase 1 验证与实测记录。

### P2-1：调度器的同步 SQLite I/O 造成跨会话队头阻塞

**状态：Phase 3 子项 3 已落地（ADR-0038，实测与门禁见 §9.3）**。`Runtime.loop` 已迁至 `internal/agent/scheduler.go` 且**自身零 SQL**：命令只做内存状态机更新，资格读取改为单会话单 SQL 往返的 `Store.ReadScheduleEligibility`（`/*schedule-elig*/`，无 payload 解码，锁检查 `Locks.Held` 留在 loop 应用时内存复查）。会话三态 `idle/queued/probing` 保证**同会话至多 1 个探针 SQL 在飞**（`probing` 期间新 wake 只递增 `gen`、不再排队或并发起第二个探针，完成时 `gen` 不匹配直接重排 1 次最新检查），全局最多 4 个按需 goroutine 并发（空闲时 0 个驻留 worker），因此单个慢会话即使遭遇 wake 风暴也只占 **1 个 worker + 1 条读连接**；会话回 idle 时 `stateMap`/`gen`/`lastWS` 全部删项自清理（零常驻 map 残留）；`doneCmd` 原先 2 次 `hasRunnable` 合并为至多 1 次异步检查；`Shutdown` 新增等待 `loopDone`（含全部在飞探针 SQL 退出）。`InterruptTree` 把目标执行的内存取消放到任何 descendant SQL **之前**（快速 cancel-dispatch 契约），ack 仍在树内取消与逐会话 `ReleaseExecutionClaim` 完成后返回，HTTP handler 复用 `InterruptTree` 返回的后代 ID 做 jobs 取消、不再二次 `DescendantSessionIDs`。以下为修复前原始证据保留。

`Runtime.loop` 在同一个 goroutine 中接收所有 wake/resume/done，然后同步执行 `hasRunnable`/`canRecover`：`internal/agent/agent.go:943-1054`。一次 `hasRunnable` 可顺序查询 move control、compaction control、pause 和 pending items；这些检查共享一个 5s context，而 `firstRunnable` 内部另建自己的 5s context（`:954-984`），不是“每项各 5s”，但慢查询仍串行占用唯一调度循环。`startReady` 又逐 session 执行这些查询。

因此，一个慢 SQLite 调用不只影响自己的 session，还阻止 loop 处理其他 session 的 done/wake；1024 容量的 `cmds` 只会把问题后移成生产者等待。`Interrupt` 也在返回前同步查 descendant tree（`agent.go:595-634`）；daemon 在 jobs manager 非空时会再查一次（`internal/daemon/session.go:488-507`）。

**建议**：调度循环只处理内存状态和命令；把带 I/O 的 eligibility 解析移出全局串行点，或用单次批量/物化查询替代每 session 多查。合并 Interrupt 的 descendant 查询，明确“快速 ack”和“终态完成”两个契约。

**量化验收**：对一个 store 操作注入 50/200ms/5s 延迟，同时持续提交其他 session 的 wake/done；记录 scheduler command wait、wake→active、done→successor、interrupt ack 的分位数。目标不是“永不等待存储”，而是单个慢 session 不把无关命令按 `延迟 × session 数` 串行放大。

### P2-2：工具并发缺能力声明与并发上限

**状态：Phase 3 子项 2 已落地（ADR-0037，实测与门禁见 §9.2）**。16 个内建工具全部实现独立 `SafetyProvider` 元数据（5 个可并行、11 个串行屏障；不改 P1-3 `ReadOnlyTool` 恢复范围），MCP 按 `readOnlyHint`/`idempotentHint`/`destructiveHint` 推导且权限 `AskByDefault` 不放宽，`execute.before` hook 存在时保守降级串行；Artemis 流式 `tools.start` 用**增量分组 + 组完成 channel 链**保留流内工具即启动，整组 join 波次并发上限默认 `ToolMaxConcurrency=10`（`0` 默认、`<0` 精确关闭恢复旧并发）、组间严格串行；`tool.called` 顺序、provider-order 结果回传与 `PathLocks` 原样保留。实测陈旧验证读从 `off` 中位 12.5%/16.7% 降到精确 0（全样本），跨类交织为 0（详见 §9.2）。以下为修复前原始证据保留。

`stepTools.start` 对同批 calls 全部启动 goroutine（`internal/agent/tools.go:218-296`），现有测试还明确证明并发 overlap 和按 provider 顺序回传结果（`tool_concurrency_test.go:370-490`）。结果顺序问题已经处理得好。

剩余问题是**副作用之间没有通用调度语义**：PathLocks 可保护同一路径的 read/edit/write，但不能阻止 shell verification 与同批 mutation 交错，也不能限制一次模型响应的工具扇出。

参考实现并不一致：OpenCode 同样激进并发；Codex 默认非并行、仅声明安全者并行；ZCode 默认 cap=10，并将不可并行工具作为串行屏障。合理方向是引入 `readOnly/concurrentSafe/destructive` 等元数据和组间屏障，而不是退回全部串行。

**量化验收**：

- 对 `edit(x)+shell(test x)`、`write(x)+read(x)`、多个独立 read、多个独立 path edit 建立对抗测试，验证安全组合仍并行、危险组合不错位。
- 报告每批最大并发、工具等待时间、verification 读到旧版本的比例、危险组合交织次数和独立只读 batch 的吞吐。
- 目标：危险组合交织为 0，独立只读并行收益保留，maxConcurrency 永不突破；不要仅以总耗时变短证明正确。

### P2-3：Stop 没有目标代际，可能误停新 execution

**状态：Phase 3 子项 4 已落地（ADR-0039，实测与门禁见 §9.4）**。`api/openapi.yaml` 的 interrupt 路由新增可选 JSON `requestBody`（`InterruptRequest`，必填字符串 `expectedExecutionId`、`additionalProperties: false`）并已 `make gen`（`gen-check` 通过）；`Runtime` 新增 `InterruptExpected`（`activeExecution.execID` 在 `AppendClaimedBatch` 提交后原子发布，Step 1 在**同一次 `r.mu`** 内比对当前活跃执行 ID 与取消目标；`mismatch`/`idle` 为**纯内存零 SQL 的 202 no-op**——不取消执行/ask、不释放 claim、不取消 jobs、不动收件箱；match 的 Step 3 后代循环不含根会话并过滤 `startedAt <= cutoff`）；daemon 只在 `applied=true` 时取消 jobs；SDK `Interrupt` 变为 `opts ...InterruptOption` 变参（零选项仍发无 body legacy 请求，`WithExpectedExecutionID` 传代际）。原 Phase 0 夹具 `TestDelayedInterruptForCompletedExecutionStopsSuccessor` 已翻转为 `TestDelayedTargetedInterruptForCompletedExecutionLeavesSuccessorRunning`（断言 202 且 B 继续运行、日志 0 个 `execution.interrupted`），`TestLegacyHTTPInterruptWithoutExecutionGenerationStopsSuccessor` 未改名未改断言且全绿；实测 `mismatch 1000/1000` 不停 B 且 1000 次零 SQL，`match 1000/1000` 只停目标不停无关会话；`targeted-match` 的 `stop_ack→terminal`（`ack→terminal` p50）约 0.32ms 与 legacy 相当，`mismatch` noop 平均约 57ns/次、零分配零 SQL。以下为修复前原始证据保留。

当前 OpenAPI 的 interrupt 只有 path session ID（`api/openapi.yaml:1271-1287`），生成的 `InterruptSessionParams` 也只有 ID（`protocol/oas_parameters_gen.go:5560-5573`），SDK 同样只传 sessionID（`sdk/resources.go:386-395`）。Server 收到后直接停止“当时的当前 execution”。

如果客户端显示 execution A 时点击 Stop，请求到达前 A 已结束、B 已开始，旧请求会停止 B。ZCode 用 `expectedForegroundExecutionId` 对 mismatch 返回 noop，专门隔离这类陈旧操作（`session-flow.ts:305-372`）。

`TestDelayedInterruptForCompletedExecutionStopsSuccessor` 在 SDK/真实 HTTP handler 边界注入：A 仍 running 时创建带 `expectedExecutionId=A` 的 POST /interrupt，transport 确认收到请求后才允许 A succeeded；随后启动并保持 B running，最后释放该请求。当前 server 尚不识别这个 prospective 字段，实测响应 202 且 B 进入 interrupted/user，因此夹具真实覆盖了“请求创建于 A、送达于 B”的陈旧因果链，而非事后调用普通 Stop。未来 targeted mismatch 实现应把该夹具翻转为 B 继续运行；独立 `TestLegacyHTTPInterruptWithoutExecutionGenerationStopsSuccessor` 复用同一 A→B 延迟传输闸门，但通过现有 SDK 发送无 body、无 expected ID 的真实请求，必须始终保持当前 session-wide 结果，不能跟着翻转。

**建议**：wire 变更从 OpenAPI 开始，增加可选 expected execution/turn ID；匹配才停止，mismatch 返回明确 noop/conflict；旧客户端不传时保留当前 session-wide 语义。同步处理后代树的目标归属，避免父代际变化后误停新子树。

**量化验收**：可重复调度旧 A 结束、新 B 开始、Stop 到达的交错；mismatch 场景 `1000/1000` 不停 B，match 场景 `1000/1000` 只停 A；legacy 请求保持兼容。另测 `stop_ack→terminal` 延迟，避免把防误停变成新的卡顿。

### P2-4：崩溃恢复仍有“部分内容丢失 + 副作用未知”两个不同窗口

**状态：源码明确；两个窗口不能混为一谈。**

1. **内容窗口**：text/reasoning delta 只进内存与 transient SSE（`internal/agent/execution.go:1303-1322,1444-1459`）。`StreamingMessages` 的注释直接说明崩溃时正文为空，因为 delta 从不存储（`internal/state/conversation.go:604-614`）；Recover 随后把该 message 标为 completed（`internal/agent/recover.go:135-170`）。现有真实 SIGKILL 测试只断言 streaming row 存在和后续 resume 成功，没有断言已发出的 `"partial output before SIGKILL"` 被保留（`sdk/server/daemon_restart_test.go:353-492`）。
2. **副作用窗口**：`ResumeSuspended` 明确写明 at-least-once；若进程死在外部副作用与 durable tool result 之间，单 actor 不能防止重复外部效果（`recover.go:192-210`）。

这不是 Artemis 独有：Codex/OpenCode 也不持久化每个流式 delta，OpenCode 同样承认 at-least-once。因此不要把“抄某个参考实现”当成答案。ZCode 的用户 Stop 会补写 cancelled stream snapshot，但这也不等于 SIGKILL 内容持久化。

**建议**：

- 内容侧可选做按时间/字节的 checkpoint（例如评估 100ms 或固定字节窗口），或至少在恢复历史中把空 completed partial 标成 interrupted/truncated，避免把丢失包装成完整回答。
- 副作用侧区分 idempotent/read-only、可恢复、有未知外部效果的工具；记录 effect intent/result/uncertain 状态。通用 shell 无法获得真正 exactly-once，不应作此承诺。
- 自动恢复前可评估 Codex 式的环境/权限/turn 前置条件；Artemis 当前虽已记录 `ConfigRevision`，恢复主路径并没有据此做等价门禁，这需要安全语义评审，而不是直接加字符串比较。

**量化验收**：在 message.started、每个 delta、tool.called、外部 effect 后/result 前、result 后/execution terminal 前、compaction begin/complete 等点故障注入。分别报告 `persisted_prefix_bytes / emitted_prefix_bytes`、最大丢失时长/字节、重复 effect 数、unknown effect 数和恢复墙钟；内容保留率提升不能用来掩盖副作用重复率。

### P2-5：部分 per-session 缓存没有删除生命周期

**状态：已修复（Phase 2 子项 4 完成，ADR-0034）**。`compactLocks` 改为带引用计数 `refs` 的条目池（`refs==0` 才从 map 删除），不仅删会话清理，平时 compaction 与所有等待者释放后条目就自洁归零，空闲会话零残留；`snapshot.Manager.repos` 改为 `refs` 租约 + `retire` 延迟回收（同一 shadow 目录全局最多一个 `*repository` 实例，绝不破坏 `repo.mu`/`index.lock` 不变量）；`snapshotDisabled` 按 session/workspace 清理并接入 `DeleteSession`/`DeleteWorkspace`。正式 `RuntimeSessionChurn` 实测 N=1,000/10,000（非 git）与 N=1,000（git）三类缓存残余条目全部精确 **0**，goroutine 差值全部 **0**（详见 §8.4）。磁盘 shadow git 对象仍遵循 ADR-0021 不动。

- `Runtime.compactLocks` 只 `LoadOrStore`，全仓没有对应 `Delete`：`internal/agent/agent.go:379-382`、`internal/agent/compaction.go:243-246`。
- `snapshotDisabled` 对非 Git session 记录标记，只在以后 capture 成功时删除：`internal/agent/snapshot.go:14-41`；session 删除没有对应清理。
- snapshot Manager 的 `repos` 也按 canonical directory 常驻：`internal/snapshot/snapshot.go:564-607`。

这与 ADR-0021 明确接受“snapshot rows/objects 不自动 prune”的磁盘取舍不同；这里讲的是 Runtime 内存索引生命周期，不应借 ADR 豁免。

**建议**：在 session/workspace 删除与 idle eviction 路径回收无引用的 lock/marker/repository；若 lock 删除与正在等待者存在竞态，使用带引用计数/代际的 entry，而不是简单 `sync.Map.Delete`。

**量化验收**：连续创建→执行/压缩→删除 `N=1k/10k` 个短会话，强制 GC 后比较 entry 数、goroutine 数、heap inuse/RSS；删除稳定后 entry 数回到基线，不能随 N 线性残留。对“删除时另一个 compaction 正在等锁”做 `-race` 对抗测试。

### P2-6：流式事件逐 delta 发布，缺少合批与速率治理

**状态：已修复（Phase 2 子项 5 完成，ADR-0035）**。默认采用 **`30ms` trailing 窗口 + `4096` 字节 / `128` 条触发阈值**（`agent.Options` 字段可调，`DeltaBatchWindow < 0` 完全关闭，不进 config 文件），由本轮 `RuntimeDeltaFanout` 扫参与 `/usr/bin/time` 进程 CPU 实测选定（30ms 同时是 ZCode 已接线 `DELIVERY_PROFILES.continuous` 窗口，并在实测中同时取得最少事件 39/订阅者与最低 CPU 1.02 CPU-s）。合批仅作用于 live transient `message.delta`/`message.reasoning` 与内存实时缓冲，工具边界与流尾强制 flush、拼文 SHA-256 零误差。实测中速/高速 delta 事件减少 **98.8%–99.3%**、慢订阅者 drop 率 **1.0 → 0.0**、中速进程 CPU **-86.9%**、高速 CPU **-78.2%**、64 订阅者分配字节 **-94.4%**（完整数据见 §8.5）。**§5 Phase 2 五项至此全部完成。**

每个非空 TextDelta/ReasoningDelta 都立即 JSON marshal、创建事件并调用 `PublishTransient`（`internal/agent/execution.go:1303-1322,1444-1459`）。`PublishTransient` 本身不做合批，直接在 broker lock 下逐订阅者入队（`internal/state/broker.go:191-208,280-307`）。每订阅者队列 4096 是有效保护，但高速细粒度 delta 会增加锁竞争、事件分配、SSE frame 和客户端 reducer/render 次数。

参考：OpenCode 以 100ms 合批 delta；ZCode 的连续 UI 流以 16ms/4096 字符/128 条触发 flush，后台事件另有 1.5s/96 条合批。它们说明“按路径选择延迟与合批”比单纯扩大队列有效。

**建议**：在 server 或 client 边界按 message ID 保持顺序地合批，Finish/Close/Interrupt/会话删除前强制 flush；评估 16/50/100ms 和字节阈值，不先拍定单一数值。不要合批 tool terminal/permission 等控制事件。

**量化验收**：固定 1k/10k/100k 个小 delta，订阅者 `1/8/64`，记录 events/s、SSE bytes、broker lock wait、server/client CPU、heap alloc、端到端首/末 token 延迟和慢订阅者 drop 率；优化前后拼接正文 SHA-256 完全一致，flush 后无残留，新增展示延迟不超过所选窗口。

## 4. 怎么量化：统一实验框架

### 4.1 四层指标，不混成一个“总分”

1. **正确性**：uncaught panic、重复 terminal、重复 effect、orphan tool call/result、陈旧 Stop 误杀、provider 请求字节/hash 差异。
2. **恢复能力**：断流恢复率、崩溃后内容保留率/丢失窗口、unknown outcome 数、恢复耗时、恢复预算耗尽率。
3. **性能与资源**：wake→active、context build、TTFT、model/tool/compaction/event append 的 P50/P95/P99；SQL 数/扫描字节；RSS/heap/goroutine/process；SSE events/s。
4. **任务效果与成本**：沿用 FrontierHarness 的 pass@1/Pass@k、每 solved task token/cost、全部 trial 的墙钟；模型任务必须配对重复，不能用 runtime 微基准替代任务质量评测。

### 4.2 最小基准矩阵

| Suite | 变量 | 主要输出 | 对应发现 |
|---|---|---|---|
| `RuntimeContextBuild` | 历史 100/1k/10k；checkpoint 前后；auto 开/关；实际 compact/跳过 | SQL/事件/字节、alloc、P50/P95、request hash | P1-1 |
| `RuntimeScheduling` | session 1/8/32/128；store fault 0/50/200ms；wake storm | wake→active、command wait、吞吐、分位数 | P1-4、P2-1 |
| `RuntimeToolScheduling` | readonly/mutation/shell 组合；batch 1/4/16/64 | 并发、交织、吞吐、错误验证率 | P1-4、P2-2 |
| `RuntimeCancellation` | cooperative/uncooperative/approval/process；A→B 代际切换 | ack/terminal/settled、残留资源、误停次数 | P1-2、P2-3 |
| `RuntimeStreamRecovery` | 输出前/后、工具前/中/后、部分 sibling 完成 | 恢复率、重复 effect、orphan、额外 token | P1-3 |
| `RuntimeCrashMatrix` | 每个持久化边界 SIGKILL/写失败 | 内容保留、unknown effect、terminal/claim 不变量 | P0-1、P2-4 |
| `RuntimeDeltaFanout` | delta 大小/速率；subscriber 1/8/64；合批窗口 | events/s、CPU、带宽、drop、末 token 延迟 | P2-6 |
| `RuntimeSessionChurn` | 1k/10k 创建/删除；删除与 compaction 竞态 | 缓存 entry、heap/RSS、goroutine | P2-5 |

**Phase 1 最小落地范围与上表关系**：第 5 节 Phase 1 只要求四个最小套件（`RuntimeContextBuild`、`RuntimeScheduling`、`RuntimeCancellation`、`RuntimeCrashMatrix`），本轮已全部落地；上表中的非最小套件对应各修复阶段实施（避免在只加观测阶段为未落地的策略预写空基准）：其中 `RuntimeStreamRecovery` 已随 Phase 2 P1-3 正式落地（3 场景 × off/on = 6 个子基准，见 §8.3 与 ADR-0033）；`RuntimeSessionChurn` 与 `RuntimeDeltaFanout` 也已分别随 Phase 2 P2-5、P2-6 落地（见 §8.4、§8.5）；Phase 3 P2-2 的 `BenchmarkRuntimeToolScheduling`（23 个子基准格，见 §9.2 与 ADR-0037）也已落地——**§4.2 的 8 个矩阵套件全部落地并纳入 `make bench` 默认正则**（ADR-0036 曾额外补 30 格 `BenchmarkRuntimeProviderEnvelope` 使默认行数到 115/154，该补充套件已随 ADR-0040 随限流器一并移除，不属于上述 8 矩阵套件）。此外 Phase 3 落地了 `RuntimeSchedulingIsolation`（13 格，随 `RuntimeScheduling` 默认正则覆盖，P2-1）与 `RuntimeTargetedStop`（3 格，P2-3），**当前默认 `make bench` 单轮共 124 行**（ADR-0040 移除 `ProviderEnvelope` 后实测，`154 − 30 = 124`）。落地参数有两处与上表示例值不同，均已在 ADR-0030 记录理由：

1. `RuntimeScheduling` 的 store fault 落在 `inbox_items` SQL 查询延迟 `0/5/20ms` 而非 `0/50/200ms`：实测 8 个 session 一轮会触发约 45 条 `inbox_items` 查询，50/200ms 逐条延迟串行叠加到约 2.3s/9.2s 每轮（正式参数确定前的初步试跑 `b.N=1` 实测为 2.33s 和 9.17s/op），主要反映“查询次数 × 固定延迟”而非调度器竞争行为；0/5/20ms 保留毫秒级存储抖动对调度延迟的影响且基准可在合理时间收敛。SQL tap 的 `delayNS` 支持任意时长，后续压测仍可自行加大。
2. `RuntimeContextBuild` 在单一 store 上用**零写入稳态路径**测量 `context-load`（1 次 `providerRequest`，即 `auto` 关闭时的加载）与 `auto-skip`（`compactAndRebuild` 跳过 + `providerRequest`，Phase 1 基线时实测 `context_loads/op` 为 1 与 2；Phase 2 P1-1 后为 1 与 1，见 §8.1），历史规模取 100/1k/10k 条消息，checkpoint 维度为 `none`/`after`（真实手动 checkpoint + 固定 20 条 checkpoint 后消息）。`auto-compact` 全量压缩步本身会写 checkpoint 导致状态跨轮漂移，其每次 step 3 次 `loadConversation`（对比 `auto` 关闭 1 次、skip 2 次）由专门的 `context_loads` 不变量测试精确断言，避免基准为追求稳态而测假路径。

### 4.3 实验纪律

- 微基准用固定 fake provider，禁止真实模型网络延迟污染 context/scheduler 测量；Go benchmark 跑多轮并用 `benchstat` 比较，保留机器、负载和 Go 版本。
- 集成故障测试要注入**能区分实现差异的边界**，不能只用“正常成功”fixture。每个守卫先做变异/反例，证明它确实会抓旧行为。
- 任务质量 A/B 沿用既有报告纪律：同模型、同任务、同 seed 配对，关键结论每格至少 n=5，并报置信区间；既有全 P1 实验已展示接近天花板时通过率没有提升空间，不能拿它证明 runtime 性能无效。
- 所有优化同时报平均值与尾部；资源治理必须另外报公平性、429 和 queue wait，不能只报总吞吐。
- 安全/隐私是独立门槛：telemetry 不默认导出正文、凭证、工具参数或高基数 session 标签；不得为可观测性把敏感内容送到外部服务。

## 5. 推荐落地路线

### Phase 0：立即正确性修复

- **已完成**：修 P0-1，并补 execute 真 panic、nil trace、账本恰好一次测试。
- **已完成**：将 P1-2 的不合作工具、P2-3 的陈旧 Stop、P1-3 的工具后断流写成确定性故障注入 fixture，逐项记录当前行为与后续目标行为，并用临时目标断言完成红色反证；这些夹具不改变 P1/P2 产品行为，也不表示对应改进已经落地。

### Phase 1：只加观测和基准，不改调度默认值

- **已完成**：建 execution(`invoke_agent`)/inbox wait/context build/compaction/model call/model attempt/tool/snapshot/event append span 树与低基数 metrics（严格 label/attribute 白名单、容量上限、非阻塞队列、exporter 错误/panic/挂死隔离、`abandoned` 计数；详见 P1-5 与 ADR-0030）。
- **已完成**：落地 `RuntimeContextBuild`、`RuntimeScheduling`、`RuntimeCancellation`、`RuntimeCrashMatrix` 四个最小基准套件（外加 `BenchmarkRuntimeTelemetryOverhead` 专测 `off`/`on-sync`/`on-async`/`on-jsonl` 开销与 `spans/op`、`file_bytes/op`），每个套件都有常规 `make check` 下的夹具不变量测试，并支持 `-benchtime`/`-count` 多轮对比（本地未安装 `benchstat` 时的复算方式见 §7）。
- **已完成**：扩充 `artemisd run --json`（`steps`、logical `modelCalls`、physical `modelAttempts`、tool calls/failures、retries/continuations、usage/cost 与守恒 `timing` 分解），保持旧字段与退出码兼容。
- **如实未做的边界**：未接 OTLP 网络 wire exporter（仅本地 Prometheus 文本与 JSONL 及 Go `SpanExporter` 接口，零新模块依赖）；未实现 §4.2 另外四个非最小矩阵套件；**未改任何 P1/P2 调度、取消、重试、compaction 默认值**。

### Phase 2：确定性强、可独立验收的优化

- **已完成 P1-1**：先将 auto 未压缩路径读取 2→1、实际压缩路径复用已重建 request 3→2，再将 checkpoint active boundary 下推到单只读事务的 SQL 查询（带 legacy 兼容分支）；两步归因拆分与前后基准对比见 §8.1 与 ADR-0031。
- **已完成 P1-2**：统一 `ToolCancelGrace`（默认 250ms，ZCode 对齐、Phase 1 基线校准余量）有界取消契约，合成 `outcome_unknown` 工具终态与迟到结果原子互斥，straggler 计数持续可见；前后 Cancellation 基准对比见 §8.2 与 ADR-0032。
- **已完成 P1-3**：只对显式 `ReadOnlyTool` 且已干净 settle 的工具实现 committed-result 恢复（runtime 主动重调旧工具 = 0），`partial_unsettled`（aborted/unknown）与 `ineligible`（mutation/同名/非法输入）走不自动恢复的独立策略并附明确失败说明；新增 `RuntimeStreamRecovery` 基准落地（原 §4.2 留给 P1-3 的套件），见 §8.3 与 ADR-0033。
- **已完成 P2-5**：`compactLocks` 引用计数锁池自洁（`refs==0` 删除）、snapshot 仓库句柄租约 + retire 安全逐出、`snapshotDisabled` 随 session/workspace 删除清理；新增 `RuntimeSessionChurn` 基准（N=1k/10k/1k 实测残余 0、goroutine 零增长），见 §8.4 与 ADR-0034。
- **已完成 P2-6**：用 fake-provider `RuntimeDeltaFanout` 扫参选定默认 `30ms` 窗口 + `4096B`/`128` 阈值（30ms 同为 ZCode 已接线 continuous 窗口），工具边界/流尾强制 flush 且拼文 SHA-256 无损，慢订阅者 drop 1→0，进程 CPU -79%~-87%；详见 §8.5 与 ADR-0035。Phase 2 五项至此全部落地。

### Phase 3：用数据定资源治理与工具调度默认值

- **P1-4（原 ADR-0036 硬限流/envelope 接线已被 ADR-0040 取代撤回）**：按用户复核拍板，模型请求并发恢复不限（`providerStream` 只挂 `HTTPHookScope` 后直连 `Provider.Stream`，无 provider 准入排队/AIMD/共享冷却包装）；`limits` 配置段只保留 `subagentDepth`（1）与 `subagentFanOut`（4）并保留项目源 `<1` 收紧校验（仅这两项），其余 6 个非 OpenCode limits 键删除并按 `config_unknown_key` 警告忽略；`inbox`（100）与 `ptys*`（8/16）回到固定内置默认。jobs 部分按 OpenCode V2 `Job`/`Shell` 重写为后台 job 数量零上限、前台转后台无 cap 拦截、保留裁剪只针对已消费且无待投递通知的历史（详见 §9.6 与 ADR-0040）。
- **已完成 P2-2（工具安全元数据、并发 cap 与串行屏障）**：保留只读并行（纯 `readonly/b4` 全对重叠且吞吐与 `off` 持平；混合格只读簇 28=C(8,2) 全重叠）与 provider-order 结果语义、`tool.called` 顺序；真实内建 `write→read` 陈旧验证率从 `off` 中位 12.5%/16.7%（样本 0%–20.8% / 0%–50%）降到 `on` 全样本 **0.000**，跨安全类区间交织 `on` 全为 **0**，`maxConcurrency` 从不越上限；吞吐上屏障顺序化与只读超 cap 的代价如实报告（见 §9.2 与 ADR-0037）。
- **automation/headless/agent-tree 预算（曾随子项 1 以 ADR-0036 落地，现已按用户明确决定全部移除，ADR-0040）**：用户明确指示“不要加预算表”。核查确认该默认硬预算超出报告“可选 budget”与用户此前在 harness 轮拍板的“token 阈值软告警不秒杀”原则，且 15M 在 ZCode 是软提醒常量。现已删除全部树预算代码、`Options.Budgets`、`Options.Headless`、`budget_exceeded` 终态与遥测指标、对应测试和 `ProviderEnvelope` 基准；`harness.maxSteps`（默认 0 不限）保持不变。三家参考（OpenCode 无预算；Codex `RolloutBudget` 默认关且需显式 `limit_tokens`；ZCode goal/workflow token 预算可选默认不限）也均无默认开启硬 token 预算。
- **已完成 P2-1（用户本轮确认的 Phase 3 扩展项：调度器同步 SQLite 队头阻塞治理）**：`Runtime.loop` 自身零 SQL，改由有界按需异步探针跑单 SQL 资格读取 + `gen` 代际与 loop 侧锁复查；`Interrupt` 目标先内存取消再查后代树且 HTTP 合并去重 descendant 查询，`Shutdown` 等待 loop 与全部探针退出；明确 cancel-dispatch / ack / terminal 三段契约（详见 §9.3 与 ADR-0038）。
- **已完成 P2-3（用户本轮确认的 Phase 3 扩展项：targeted Stop `expectedExecutionId`）**：OpenAPI 可选 JSON body + `make gen`、SDK 变参 `WithExpectedExecutionID`、`Runtime.InterruptExpected` 原子匹配与零 SQL noop、后代树 cutoff 归属保护、Phase 0 陈旧夹具翻转且 legacy 兼容测试原样保留（详见 §9.4 与 ADR-0039）。至此本轮确认的四项子任务（报告三项 + P2-1 + P2-3）均已各自独立提交本地 `main`；随后用户复核子项 1 时拍板撤掉其中的树预算、provider 限流与 6 个 `limits` 键并按 OpenCode V2 重写 jobs 生命周期（ADR-0040 追加一笔修正提交，见 §9.5/§9.6）。用户明确排除的 P2-4 未做。

## 6. 不应误报为缺陷的事项

- **单会话单 actor、durable claim、恢复次数上限**：已经存在且覆盖较强，不需要另造一套 runtime。
- **工具结果按 provider 顺序回传、下一 step 等全部工具**：现有并发测试已明确覆盖，不应把“完成顺序不同”误写成“模型看到乱序”。
- **delta 不逐条落 SQLite**：这是参考实现也普遍采用的写放大取舍；问题是是否有明确的丢失窗口和恢复标记，而不是简单要求每 token 一个事务。
- **at-least-once 外部副作用**：通用 shell/网络工具无法靠本地 event log 得到真正 exactly-once；目标是识别、标记和减少未知窗口，不是承诺不可能的性质。
- **snapshot 磁盘不自动回收**：ADR-0021 已明确接受单调磁盘占用；本文只把 Runtime 内存 entry 的无生命周期回收列为问题。
- **参考实现的 benchmark**：三者都没有可直接搬来的完整 agent-turn 性能门禁。Artemis 应把“补可证伪基准”视为自身工程机会，而不是等待上游给出答案。

## 7. 本次实际验证记录

- **P0 修复验证**：临时 overlay 先证明 nil `completeMessage` 会 panic；随后真实 execute 测试在基线上因 partial text 未落盘而失败，在只移动 streaming 清理的中间版本上复现 recover 二次 nil panic，最终修复后通过所有事件/投影断言。临时 overlay 已删除。P0-1 已提交为 `34e54ba`。
- **Phase 0 目标反证**：分别临时翻转三个目标断言并运行真实夹具：不合作工具在 250ms 后仍为 running；committed read 后断流仍只有 1 次 provider 调用；带 `expectedExecutionId=A` 的延迟 HTTP Stop 送达后 B 为 interrupted/user 而非 running。三次均按预期红色失败，随后已恢复当前行为断言并重新验证绿色。它们分别证明当前没有 250ms 内有界终态、没有第二次 provider 调用、targeted Stop 仍误停 B；P1-3 的红色运行尚未走到续跑分支，continuation 请求校验器由独立 synthetic 正/反例覆盖，真实 runtime 续跑与请求校验的串联仍留待 P1-3 实现后验收。
- **Phase 0 绿色回归**：agent 侧对不合作工具、committed-result 断流、continuation validator 反例、execute panic、既有 provider failure 执行 `GODEBUG=goindex=0 go test -race -shuffle=on -count=10 ./internal/agent -run '^(TestCommittedReadContinuationRejectsUnpairedRecoveryRequest|TestInterruptUncooperativeToolWaitsForRunReturn|TestRetryableStreamFailureAfterCommittedToolResultStopsExecution|TestExecutionPanicFlushesPartialAndSettlesLedgerExactlyOnce|TestProviderFailureCancelsToolsWithoutRetry)$'`，通过（16.684s）；SDK 侧执行 `GODEBUG=goindex=0 go test -race -shuffle=on -count=10 ./sdk/server -run '^(TestDelayedInterruptForCompletedExecutionStopsSuccessor|TestLegacyHTTPInterruptWithoutExecutionGenerationStopsSuccessor|TestInterruptFlushesPartialOutputAndClosesTheExecution)$'`，通过（14.261s）。这些是当前行为 characterization，后续目标行为落地时只翻转各段指定的 targeted/bounded/continuation 断言，legacy 兼容断言保持不变。（注：该行是 Phase 0 时点的历史执行记录；其中 `TestInterruptUncooperativeToolWaitsForRunReturn` 与 `TestRetryableStreamFailureAfterCommittedToolResultStopsExecution` 已分别在 Phase 2 P1-2/P1-3 翻转为目标断言并改名为 `TestInterruptUncooperativeToolSettlesBoundedUnknownBeforeRunReturn`、`TestRetryableStreamFailureAfterCommittedToolResultRecovers`，且 Phase 3 P2-3 已把 `TestDelayedInterruptForCompletedExecutionStopsSuccessor` 翻转为目标断言并改名为 `TestDelayedTargetedInterruptForCompletedExecutionLeavesSuccessorRunning`（`TestLegacyHTTPInterruptWithoutExecutionGenerationStopsSuccessor` 保持原名原语义），请勿直接复制含旧名的 `-run` 命令。）
- `GODEBUG=goindex=0 go test -race -count=1 ./internal/agent -run '^TestSchedulerRunsBeyondRetiredGlobalAndWorkspaceQuotas$'`：通过（2.826s），确认当前 scheduler 允许 12 个 session 同时进入 fake provider。
- `GODEBUG=goindex=0 go test -race -count=1 ./internal/agent`：通过（60.374s）。说明上述缺口未被当前 agent 包回归测试捕获，不代表已验证修复。
- `GODEBUG=goindex=0 GORACE=atexit_sleep_ms=0 go test -race -count=1 ./sdk/server -run '^TestDaemonSIGKILLCrashRestartAutoResumes$'`：通过（2.372s）。该测试证明恢复主路径可用，但不断言崩溃前 partial text 保留。
- 独立只读复核已检查核心调用链，并据此修正取消验收、恢复副作用承诺、ZCode 引用、compaction 次数、provider 限流语义和 Shutdown 超时口径。
- P0 修复后的内部 panic/stream/tool 聚焦套件通过（3.352s），SDK streaming/interrupt/reconnect 套件通过（2.088s）；完整 `make check` 最终退出码为 0。
- 新文档通过 whitespace/link-target 检查。

### Phase 1（P1-5）实际验证与正式实测基线（2026-12-29）

#### 1. 验证证据、静态门禁与跨平台检查

- **聚焦 `golangci-lint`（v2.15.0）**：对 `./internal/telemetry/... ./internal/agent/... ./internal/tool/... ./internal/state/... ./internal/daemon/... ./cmd/artemisd/... ./cmd/artemis/...` 运行结果为 `0 issues.`（退出码 0）；最后一次 Overhead 夹具改动后对 `./internal/agent` 复跑同样 `0 issues.`（日志 `/tmp/artemis-p1-lint.log`、`/tmp/p1-agent-lint2.log`）。未使用任何 `nolint` 豁免（SQL tap 显式不实现弃用的 legacy `driver.Execer`/`Queryer`，统一走 context 接口，SA1019/QF1001/ST1023/SA4004 均按规则改代码消除）。
- **聚焦 `-race` 测试（全部 `GODEBUG=goindex=0`、`-count=1`，逐项 `rc=0`）**：
  - `./internal/telemetry` 全包（1.531s）；agent 遥测与四套件夹具聚焦 17 个测试（17.648s）；`internal/tool` `TestExecuteStageObserverLifecycleAndIsolation`（1.330s）；`internal/state` `TestOpenWithOptionsCustomOpenDBPreservesPragmasAndPools`（1.817s）；`internal/daemon` 5 个 metrics 生命周期与安全测试（4.456s）；`cmd/artemisd` 全包（10.702s，含 `run --json` 新字段、`traceFound`、`usage`/`cost` 去重求和与失败 turn）；`cmd/artemis -run DebugSpawnArgs`（1.338s）。汇总 `focused_suite_exit=0`（`/tmp/artemis-p1-focused-tests.log`）。
  - 后续增补的严格不变量测试也单独通过 `-race`：新夹具测试 `TestOverheadBenchmarkFixtureKeepsTurnShapeFixed` 以及加入「trace 内所有 span 的顶层 `ExecutionID` 必须等于已 claim 的 execution ID」强断言后的 `TestExecutionTraceTreeAcrossTerminalPaths`、`TestCompactionTraceHierarchyAndP1ContextLoadBaseline`、`TestTraceSpansDoNotReportSucceededOnPanicUnwind`、`TestControlDeclineCancelsStreamIdenticallyWithTelemetryOnAndOff`（5 个测试合并跑 5.579s，`ok`）。
  - `TestNilRecorderAndClosedRecorderHaveZeroAllocations` 断言 `Telemetry == nil` 及已关闭 recorder 的 `StartSpan`+`End` 在 `testing.AllocsPerRun` 下为 **0 alloc**；canary 测试断言 metric 文本不含 session ID/secret 且 500 个不同高基数 label 输入下序列数不增长；根 span 容量被挤掉（`MaxActiveSpans=1`）时 turn duration 指标仍精确计数一次且不重复；`Flush` 与 `Shutdown` 并发及 exporter `Close` panic/error 均有确定性回归测试。
- **`make licenses`**：退出码 `0`（纯标准库 `internal/telemetry` 零新增第三方模块，`go.mod` 与 `scripts/license-allowlist.txt` 均未改动）。`gofmt` 对所有改动 `.go` 文件检查为空列表；`git diff --check` 无空白错误。
- **`make bench` target 实跑验证（非只看定义）**：以默认 `BENCH` 正则（不覆盖 `BENCH`）执行 `make bench BENCHTIME=3x BENCH_COUNT=1 BENCH_PKG=./internal/agent`，输出打印 `== bench ==`，实际匹配并跑完 **61 个基准行**：ContextBuild 24、Scheduling 13（fanout 8 + wake-storm 2 + store-fault 3）、Cancellation 10、CrashMatrix 10、TelemetryOverhead 4，`ok github.com/ijkzen/artemis/internal/agent 24.672s`，target 退出码 `0`（日志 `/tmp/artemis-p1-make-bench-smoke.log`）。证明默认 `BENCH` 正则五个套件全部能命中、`make bench` 不是空目标。
- **跨平台编译与 vet（`CGO_ENABLED=0 GODEBUG=goindex=0`）**：
  - 非测试代码全量 `./cmd/... ./internal/... ./protocol/... ./sdk/...` 在 `darwin/arm64`、`linux/amd64`、`windows/amd64` 三平台 `go build` 全部 `rc=0`（含 `internal/tool` 非测试代码在 Windows 编译通过）。
  - Phase 1 涉及包（`internal/telemetry`、`internal/agent`、`internal/state`、`internal/daemon`、`cmd/artemisd`、`cmd/artemis`、`protocol`、`sdk`、`sdk/server`）在三个 GOOS 上 `go vet` 和测试二进制交叉编译（`go test -exec=true -p 4`）全部 `rc=0`；`internal/tool` 的 `go vet` 与测试编译在 `darwin/arm64`、`linux/amd64` 上 `rc=0`。
  - **HEAD 既有、与本轮无关的 Windows `check-cross` 失败（如实报告，未顺手改无关文件）**：直接跑 `make check-cross` 在 `windows/amd64` vet 阶段报错 `vet: internal/tool/shell_aci_test.go:36:19: undefined: unixShellPath`（`make` 退出码非 0）。原因：`shell_aci_test.go` 由既有提交 `c1e5aca`（2026-12-28，shell ACI）引入且没有 `//go:build` 约束，却调用了仅定义在 `//go:build unix` 文件 `shell_unix_test.go` 中的 `unixShellPath`。在 `git archive HEAD` 导出的**完整干净 HEAD 树**中单独执行 `GOOS=windows GOARCH=amd64 go vet ./internal/tool` 逐字复现同一错误（`full_head_windows_vet_rc=1`，日志 `/tmp/artemis-head-full-win-vet.log`）；上述两个文件 Phase 1 均未改动，`.github/workflows/` 也没有调用 `check-cross`，本地 `make check` 不包含 `check-cross`。
    - **后续跟进（Phase 1 提交后独立修复）**：已将依赖 Unix shell/exit 127/process group 的两个执行测试与 `runACIShell`/`countTextLines` 原样迁入新建的 `//go:build unix` 文件 `internal/tool/shell_aci_unix_test.go`，平台无关的 `TestShellDescriptionDiscouragesPolling` 留在不带标签的 `shell_aci_test.go`（Unix 下零测试丢失、Windows 下可编译且可运行）。修复后完整 `make check-cross` 三目标（`darwin/arm64`、`linux/amd64`、`windows/amd64` 的 vet + 测试交叉编译）实测退出码 **`0`**，本机 `internal/tool` 全包 `-race`（14.360s，3 个 ACI 测试全部实际运行通过）与 `golangci-lint`（`0 issues.`）通过。
- **FrontierHarness Python 测试未在本地运行（环境缺依赖，如实说明）**：`python3 -c 'import harbor'` 实测报 `ModuleNotFoundError: No module named 'harbor'`，系统 Python 无 Harbor 包，因此 `bench/frontierharness/test_frontierharness.py` 未在本地执行。本轮**没有修改任何 Python 文件**，只改了 `bench/frontierharness/README.md` 兼容说明；现有 `artemis_agent.py` / `compare_ab.py` 仅消费 `outcome`/`text` 等旧字段（旧字段与退出码均有 `cmd/artemisd` 测试验证未变）。

#### 2. 关键守卫的变异/反例反证

- **B1（工具 control decline 取消模型流的父 context 不能因挂 span 而改变）**：`TestControlDeclineCancelsStreamIdenticallyWithTelemetryOnAndOff` 先用真实 `RejectedError` + park 住的 provider stream 断言 off/on 都在 `<1s` 内取消（远小于 2s `InactivityTimeout`）、终态均为 `interrupted`、reason 均为 `user`、durable 事件类型序列完全一致、`guarded` 工具 `Run` 执行 0 次。
  - **红色反证**：临时把 `internal/agent/execution.go` 中 `attemptBase := telemetry.ContextWithSpan(attemptTools.ctx, callSpan)` 改成 `telemetry.ContextWithSpan(callCtx, callSpan)`（使流取消父绑到外层 `callCtx` 而非工具的 `attemptTools.ctx`），执行聚焦 `-race` 测试如期**失败（`red_exit=1`）**：`stream cancel latency off/on = 1.62725ms/2.000227167s, want both well under InactivityTimeout (2s)`（on 侧流没有及时被取消，一直等到 2s 不活跃超时才断开；日志 `/tmp/artemis-b1-red.log`）。
  - **恢复转绿**：还原回 `attemptTools.ctx` 后同一测试 `ok github.com/ijkzen/artemis/internal/agent 2.378s`（`green_exit=0`，日志 `/tmp/artemis-b1-green.log`）；全仓 `rg TEMP_MUTATION_B1` 无残留标记。
- **其他反例证明测试不是摆设**：
  - SQLite 持久 trigger 阻断 `execution.succeeded` 插入时（`TestRootTraceNotSucceededWhenTerminalAppendFails`），execution 行保持 `running`、提交事件里 `execution.succeeded` 计数为 0、root span 以 `failed` + 非空 `error_code` 闭合且没有任何子 span 残留为 `abandoned`（证明 root 不会谎报成功）。
  - SQLite `TEMP TRIGGER ... RAISE(ABORT)` 写失败注入（`RuntimeCrashMatrix` write-fault）实测 `recover_error_rate = 1.000`（下表）：每次 `agent.Recover` 都被真实事务中止回滚，测试另行断言零被阻断事件落盘、execution 仍 `running`、claim 仍持有。
  - 三个专项夹具测试在 Phase 0 已用临时翻转断言做过红色反证（不合作工具、已提交工具结果后断流、带 `expectedExecutionId` 的陈旧 Stop），本轮保留其 characterization 断言并直接复用为 Cancellation 基准的语义底座。

#### 3. 正式微基准环境、纪律与复算方式

- **硬件 / OS / Go**：Apple M4 Pro（12 物理核 / 12 逻辑核）、48 GiB 内存（`51539607552` 字节）、macOS 24.6.0（Darwin `24.6.0`，arm64）、`go version go1.27.4 darwin/arm64`。代码基点 `git_head=964ca2cb95780e9228133d41155e3953cd879096` + Phase 1 未提交工作区改动。
- **同一个二进制跑全部正式数据**：全部最小套件与 Overhead 数据均由**同一个**预先编译的无 `-race` 测试二进制 `/tmp/artemis-agent-bench.test`（`GODEBUG=goindex=0 go test -c -o ... ./internal/agent`）产生，二进制 SHA-256 为 `8faa063d711f587df1a3757745d39b7ad8fc4e3e354bd73eacb3d38e964efa19`，正式开跑前先空跑一次预热二进制（避免 macOS Gatekeeper/XProtect 首次执行扫描落入计时窗）。**没有**把最小套件和 Overhead 拆在不同代码版本上跑。
- **不加 `-race` 的原因**：race 插桩会把纯 Go SQLite（`modernc.org/sqlite`）与同步原语开销放大数倍至十几倍，扭曲微基准（race 正确性由上面的 `-race` 测试和后面的 `make check` 保证）。`GODEBUG=goindex=0` 与 Makefile 一致（防 go1.27 模块索引缓存失真）。
- **负载与互斥**：正式基准跑前 `top -l 2 -n 0 -s 2` 第二次采样 CPU 为 `9.27% user, 6.65% sys, 84.7% idle`（忙碌 **15.3%**，低于 `<30%` 门槛）。按既定纪律口径以 **CPU 占用百分比**（非 `vm.loadavg` 数值）判定负载；运行期间所有基准与 Overhead **串行独占执行**，不并发跑测试或编译（macOS `vm.loadavg` 含 UNINT I/O 等待线程，仅作为辅助信息记录于 meta/manifest：最小套件区间 loadavg1 在 2.67–4.23 之间，Overhead 15 次子进程开跑前 loadavg1 在 `2.25`–`2.95` 之间；Overhead manifest 每次进程 `rc` 全为 0）。
- **运行时间窗（UTC）**：最小套件 `2026-12-28T21:51:02Z` 至 `21:55:48Z`（meta `/tmp/artemis-p1-bench-meta.txt`）；Overhead 从 `2026-12-28T21:55:51Z` 开始（manifest `/tmp/artemis-p1-overhead-manifest.txt`）。
- **原始日志与复算命令**：
  - 原始标准 Go benchmark 文本保存在 `/tmp/artemis-p1-bench-{context,sched,sched_fault,cancel,crash}.txt` 与 `/tmp/artemis-p1-overhead-<mode>-rep<1..3>.{txt,time}`（每行 `Benchmark...` 都是标准格式，可直接喂给 `benchstat`）。最小套件每个 cell 均为 `-test.count=5`（5 轮独立重复），下表除特别注明外给 **5 轮的 median (min–max)**。
  - 本机**未安装 `benchstat`**（`which benchstat` 为空，为避免引入额外下载/安装副作用未临时联网安装），因此本报告用纯 Python 标准库脚本对 5 轮原始行计算 median/min/max（解析逻辑见 `/tmp/artemis_bench_stats.py`）；若日后装了 `benchstat`，直接 `benchstat /tmp/artemis-p1-bench-context.txt` 等即可重算置信区间与 p 值。
  - 等价的日常复跑方式（`Makefile` 已加 `make bench`，默认 `BENCH='Runtime(ContextBuild|Scheduling|Cancellation|CrashMatrix|TelemetryOverhead)'`、`BENCH_PKG='./internal/agent/...'`、`BENCHTIME=200ms`、`BENCH_COUNT=1`，可用环境/命令行变量覆盖；**`bench` 不在 `make check` 内**）：
    ```sh
    # 1) ContextBuild（24 个子项：mode × history × checkpoint × telemetry）
    make bench BENCH='^BenchmarkRuntimeContextBuild$' BENCH_PKG='./internal/agent' BENCHTIME=200ms BENCH_COUNT=5
    # 2) Scheduling（fanout 与 wake-storm 按时长；store-fault 用固定轮数）
    make bench BENCH='^BenchmarkRuntimeScheduling/(fanout|wake-storm)' BENCH_PKG='./internal/agent' BENCHTIME=1s BENCH_COUNT=5
    make bench BENCH='^BenchmarkRuntimeScheduling/store-fault' BENCH_PKG='./internal/agent' BENCHTIME=3x BENCH_COUNT=5
    # 3) Cancellation（5 模式 × off/on，固定 20 个计时 op/轮）
    make bench BENCH='^BenchmarkRuntimeCancellation$' BENCH_PKG='./internal/agent' BENCHTIME=20x BENCH_COUNT=5
    # 4) CrashMatrix（4 边界 × off/on + 2 写失败边界，固定 20 op/轮）
    make bench BENCH='^BenchmarkRuntimeCrashMatrix$' BENCH_PKG='./internal/agent' BENCHTIME=20x BENCH_COUNT=5
    # 5) TelemetryOverhead（日常 quick 跑；正式 CPU/RSS 口径见下方 Overhead 小节）
    make bench BENCH='^BenchmarkRuntimeTelemetryOverhead$' BENCH_PKG='./internal/agent' BENCHTIME=2000x BENCH_COUNT=1
    ```
  - 所有基准的夹具不变量测试放在普通 `_test.go` 中（带 `-race` 进入 `make check`）；fixture setup、`CreateSession`、崩溃模板制作、DB 克隆、SQL 预置均在计时器外完成（逐 op 停表循环在 loop 前执行 `b.StopTimer()` + `b.ResetTimer()`，已对照 Go 1.27.4 `src/testing/benchmark.go` 源码核实 `StopTimer`/`StartTimer` 的 `netAllocs`/`netBytes`/`duration` 累加语义）。`B/op` 与 `allocs/op` 是 stdlib `B` 在计时区间内的**进程级**分配增量除以 `b.N`。

#### 4. 四个最小套件正式实测结果

##### 4.1 `BenchmarkRuntimeContextBuild`（P1-1 基线）

| mode | history | checkpoint | runs/格 | mean ns/op off ms | mean ns/op on ms | 样本 P50 off → on ms | 样本 P95 off → on ms | mean Δ(on/off) | SQL 查询/op | SQL 行/op | loads/op(on) |
|---|---|---|---|---|---|---|---|---|---|---|---|
| context-load | 100 | none | 5 | 0.397 (0.383–0.419) | 0.367 (0.366–0.368) | 0.355 → 0.348 | 0.662 → 0.556 | -7.57% | 6.0 | 250 | 1.00 |
| context-load | 100 | after | 5 | 0.420 (0.419–0.423) | 0.434 (0.433–0.436) | 0.399 → 0.411 | 0.627 → 0.646 | +3.30% | 6.0 | 301 | 1.00 |
| context-load | 1k | none | 5 | 2.963 (2.939–2.976) | 3.068 (3.061–3.086) | 2.934 → 3.044 | 3.125 → 3.211 | +3.57% | 6.0 | 2500 | 1.00 |
| context-load | 1k | after | 5 | 3.027 (3.024–3.056) | 3.144 (3.139–3.174) | 3.012 → 3.128 | 3.188 → 3.328 | +3.87% | 6.0 | 2551 | 1.00 |
| context-load | 10k | none | 5 | 30.848 (30.314–30.963) | 31.824 (31.669–32.091) | 29.308 → 30.244 | 32.674 → 33.980 | +3.16% | 6.0 | 25000 | 1.00 |
| context-load | 10k | after | 5 | 29.651 (29.529–29.857) | 30.718 (30.287–30.955) | 29.292 → 30.199 | 31.612 → 32.859 | +3.60% | 6.0 | 25051 | 1.00 |
| auto-skip | 100 | none | 5 | 0.748 (0.747–0.751) | 0.777 (0.773–0.780) | 0.703 → 0.731 | 0.976 → 1.005 | +3.93% | 15.0 | 501 | 2.00 |
| auto-skip | 100 | after | 5 | 0.876 (0.873–0.902) | 0.907 (0.901–0.912) | 0.824 → 0.855 | 1.104 → 1.139 | +3.56% | 15.0 | 603 | 2.00 |
| auto-skip | 1k | none | 5 | 6.098 (6.074–6.131) | 6.306 (6.292–6.344) | 6.047 → 6.267 | 6.336 → 6.644 | +3.41% | 15.0 | 5001 | 2.00 |
| auto-skip | 1k | after | 5 | 6.187 (6.135–6.242) | 6.367 (6.348–6.400) | 6.130 → 6.356 | 6.447 → 6.656 | +2.91% | 15.0 | 5103 | 2.00 |
| auto-skip | 10k | none | 5 | 61.906 (61.793–63.092) | 63.844 (63.645–65.881) | 59.116 → 61.070 | 63.721 → 65.087 | +3.13% | 15.0 | 50001 | 2.00 |
| auto-skip | 10k | after | 5 | 59.227 (59.055–60.898) | 61.038 (60.890–61.394) | 58.574 → 60.267 | 60.931 → 63.018 | +3.06% | 15.0 | 50103 | 2.00 |

注：mean ns/op 为 Go 原生每 op 均值，括号内为 5 轮均值的 min-max；样本 P50/P95 为每轮内部样本分位数在 5 轮间的 median（完整 min-max 见原始日志 ctx_build_p50_us/ctx_build_p95_us）；本表 mean Δ 为本格 on 相对 off 的 mean 中位数相对差。


24 格汇总（每格 5 轮 median 之间的相对差）：ns/op Δ 范围 -7.57%..+3.93%；B/op Δ 范围 -0.16%..+0.30%；allocs/op Δ 范围 +0.01%..+0.41%。

**读数与 P1-1 结论基线**：

- **重复全量加载被精确量化**：`context-load`（`auto` 关，每轮 1 次 `providerRequest`）在 `telemetry=on` 下实测 `context_loads/op` 恒为 **1.00**，SQL **6.0 次/op**；`auto-skip`（`auto` 开但未达压缩阈值，即最常见的「开着 auto 但不用压缩」日常路径）每轮 `context_loads/op` 恒为 **2.00**，SQL **15.0 次/op**。10k 消息历史下 `context-load` 扫描 `25,000` 行（`checkpoint=none`）/`25,051` 行（`checkpoint=after`），`auto-skip` 翻倍到 `50,001` / `50,103` 行；`auto-skip`（off 列 mean）约 `59.2–61.9ms`，约为单次 `context-load`（off 列约 `29.7–30.8ms`）的 **2.0 倍**（「开着 auto 但没压缩」在日常每步上付出约两倍上下文加载墙钟）。注：表中 SQL 查询/行数列取 off 行的 SQL tap 计数（`context_loads` 指标计数在 on 行读取；同一夹具 on 行的 SQL 查询/扫描行与 off 相同，具体逐行值见原始日志）。`auto` 实际触发全量压缩时的 **3 次** `loadConversation` 不在稳态表内测量（全量压缩会写 checkpoint 导致跨轮状态漂移），已由专门的 `context_loads` 不变量测试精确断言（`auto` 关 1 次、auto-skip 2 次、全量压缩步 3 次）。
- **checkpoint 省 token 不省存储扫描**：`checkpoint=after`（真实手动 checkpoint + 固定 20 条 checkpoint 后消息）把送给模型的活跃消息压到 checkpoint 后尾部（夹具测试断言活跃消息有界），但 SQL 扫描行几乎不变（10k 时 `25,000 → 25,051`、auto-skip `50,001 → 50,103`）。这直接量化了 P1-1 为什么要做「active-boundary 存储查询」，而不只是 prompt 裁剪。
- **P1-1 后续优化的量化靶子（当前未改）**：把 `auto-skip` 的 `loads/op` 从 2 降为 1、10k 历史的 SQL 扫描行从 ~50k 降到与活跃窗口相关，即对应 `auto-skip` mean 墙钟从约 60ms 向单次 `context-load` 的约 30ms（无 checkpoint 时）靠拢。Phase 1 未改该路径。
- **ContextBuild 上挂 telemetry（同步 `SpanHandler` + metrics）的成本**：`allocs/op` 增量极小（24 格范围 **+0.01%..+0.41%**），`B/op` 增量 **-0.16%..+0.30%**（请求重建本身已分配几十万次对象，span 记账分配占比很小）。`mean ns/op` 除最小一档 `100/none`（-7.57%，亚毫秒档噪声，off 区间 `0.383–0.419` 与 on 区间 `0.366–0.368`）外其余 **11 格为 +2.91%..+3.93%**，P50/P95 方向一致（多数格 on 略高于 off）——即同步 handler + histogram 在 `context.build` 上有约 3% 量级的实测墙钟增量，不是零。

##### 4.2 `BenchmarkRuntimeScheduling`（P1-4 / P2-1 基线）

| 配置 | runs | b.N 范围 | admit→started p50 off ms | admit→started p50 on ms | admit→started p95 off ms | admit→started p95 on ms | submit p50 off → on ms | execs/s off → on |
|---|---|---|---|---|---|---|---|---|
| fanout sessions=1 | 5 | 522–538 | 0.000 | 0.000 | 1.000 | 1.000 | 0.203 (0.202–0.204) → 0.207 (0.204–0.209) | 175.0 (172.2–176.5) → 171.0 (170.5–171.6) |
| fanout sessions=8 | 5 | 84–100 | 3.000 | 3.000 | 5.000 | 5.000 | 1.583 (1.576–1.602) → 1.597 (1.554–1.605) | 426.6 (404.3–435.2) → 412.0 (406.9–424.6) |
| fanout sessions=32 | 5 | 25–27 | 12.000 | 12.000 (12.000–13.000) | 36.000 (35.000–38.000) | 36.000 (35.000–38.000) | 5.863 (5.766–6.045) → 5.926 (5.809–5.981) | 571.9 (568.3–577.1) → 571.2 (562.0–574.4) |
| fanout sessions=128 | 5 | 6–6 | 54.000 (53.000–55.000) | 55.000 (54.000–56.000) | 82.000 (81.000–86.000) | 82.000 (80.000–86.000) | 24.140 (23.520–24.280) → 24.340 (23.620–24.360) | 708.0 (700.8–717.6) → 700.3 (684.9–703.0) |

| 场景（telemetry 关） | runs | b.N | ns/op median (min–max) ms | admit→started p50 / p95 ms | submit p50 / p95 ms | execs/s |
|---|---|---|---|---|---|---|
| wake-storm off (sessions=8) | 5 | 81–97 | 19.20 (18.32–19.54) | 3.000 / 5.000 | 1.576 (1.549–1.597) / 1.929 (1.900–2.021) | 416.7 (409.3–436.8) |
| wake-storm storm (4×N 并发 Wake) | 5 | 87–97 | 18.99 (18.56–19.59) | 3.000 / 5.000 | 1.577 (1.555–1.610) / 1.944 (1.883–1.985) | 421.2 (408.3–431.0) |
| store-fault delay=0ms | 5 | 3–3 | 13.07 (12.53–13.67) | 2.000 (2.000–3.000) / 5.000 (5.000–6.000) | 1.603 (1.563–1.897) / 2.686 (2.554–2.906) | 612.0 (585.1–638.2) |
| store-fault delay=5ms | 5 | 3–3 | 302.11 (299.92–303.13) | 104.000 (99.000–110.000) / 154.000 (153.000–154.000) | 157.300 (156.800–160.000) / 161.200 (158.900–162.200) | 26.5 (26.4–26.7) |
| store-fault delay=20ms | 5 | 3–3 | 1021.98 (1012.15–1026.84) | 363.000 (360.000–381.000) / 514.000 (511.000–518.000) | 534.700 (529.800–540.100) / 536.900 (534.700–541.300) | 7.8 (7.8–7.9) |

**读数与调度结论基线**：

- **fanout 扩展曲线（干净可复现）**：`admit→started` 的 p50 随并发 session 数增长：1 会话 `0ms`（p95 `1ms`）、8 会话 `3ms`（p95 `5ms`）、32 会话 `12ms`（p95 `36ms`）、128 会话 `54–55ms`（p95 `82ms`）。注意此处 `admit→started` 由「该会话自己的 `AdmitPrompt` 完成时刻」到 durable `execution.started` 的 `CreatedMs` 相减得到，两者都是**整数 Unix 毫秒**，存在 1ms 量化粒度（所以 p50 呈整数 ms）；它不含模型流耗时，模型侧耗时看 span。吞吐从 1 会话 ~175 execs/s 升到 128 会话 ~708 execs/s。
- **telemetry on/off 在调度指标上基本一致**：fanout 各档 off/on 的 `admit→started` p50/p95 高度重叠（`submit` p50 与 `execs/s` 区间亦重叠），差异在测量噪声内。
- **`submit` 是串行 admission 成本**：`submit_p50_ms` 从 1 会话的 `0.203ms` 线性涨到 128 会话的 `24.14ms`（约 `0.19ms/session`），对应基准中逐个同步调用 `store.AdmitPrompt` 的提交窗口（衡量向 inbox 提交命令的 SQL 写入等待，不含后续执行）。
- **wake storm 未造成惊群退化**：8 会话下额外起 4 个 goroutine 各发 N 次 `Wake`（`storm`）对比普通 `off`，`admit→started` p50/p95 均为 `3ms / 5ms`、吞吐 `416.7` vs `421.2` execs/s（区间重叠）——现有 `Wake` 合并/去重信号在 8 会话下吸收了额外唤醒。
- **存储抖动对调度的放大（P2-1 直接证据）**：对 `inbox_items` 查询注入每查询 `0 / 5 / 20ms` 延迟时，8 会话一轮（`b.N=3` 轮/次、5 次）平均墙钟为 **`13.07ms → 302.11ms → 1,021.98ms`**，`admit→started` p50 从 `2ms → 104ms → 363ms`（p95 `5ms → 154ms → 514ms`），吞吐从 `612.0` 跌到 `26.5` 再跌到 `7.8 execs/s`（5ms 延迟带来 ~23× 轮耗时放大，20ms 带来 ~78×）。放大幅度远超单次 5/20ms 延迟，说明共享 SQLite 连接池/串行查询把存储抖动传导到了跨会话调度与 admission——这正是 P2-1 指出的同步 I/O 队头阻塞机制。参数替换理由（为何用 `0/5/20ms` 替代 §4.2 示例 `0/50/200ms`）见 §4.2 与 ADR-0030。

##### 4.3 `BenchmarkRuntimeCancellation`（P1-2 / P2-3 基线）

| 模式 | telemetry | runs | ns/op（计时 measure mean）ms | Interrupt ack p50 ms | tool 终态 / cancel_delivery p50 ms | 同列 p95 ms | exec 终态 p50 ms |
|---|---|---|---|---|---|---|---|
| cooperative-tool | off | 5 | 0.478 (0.452–0.482) | 0.030 (0.029–0.032) | 0.112 (0.105–0.115) | 0.132 (0.123–0.167) | 0.479 (0.444–0.487) |
| cooperative-tool | on | 5 | 0.475 (0.472–0.672) | 0.029 (0.028–0.029) | 0.108 (0.107–0.111) | 0.132 (0.121–0.141) | 0.478 (0.455–0.486) |
| uncooperative-tool | off | 5 | 0.033 (0.032–0.035) | 0.030 (0.029–0.031) | 0.032 (0.030–0.033) | 0.038 (0.035–0.041) | — |
| uncooperative-tool | on | 5 | 0.034 (0.033–0.035) | 0.029 (0.029–0.030) | 0.032 (0.031–0.033) | 0.038 (0.037–0.038) | — |
| permission-wait | off | 5 | 0.457 (0.451–0.473) | 0.029 (0.028–0.029) | 0.103 (0.102–0.108) | 0.124 (0.116–0.128) | 0.458 (0.444–0.470) |
| permission-wait | on | 5 | 0.499 (0.471–0.534) | 0.029 (0.028–0.032) | 0.112 (0.106–0.121) | 0.154 (0.123–0.209) | 0.484 (0.477–0.505) |
| shell-process | off | 5 | 23.631 (23.487–23.803) | 0.038 (0.037–0.043) | 23.110 (23.000–23.210) | 23.480 (23.250–23.590) | 23.650 (23.520–23.730) |
| shell-process | on | 5 | 23.640 (23.551–23.934) | 0.038 (0.035–0.041) | 23.060 (23.020–23.110) | 23.390 (23.220–23.830) | 23.600 (23.550–23.670) |

| 模式 | telemetry | runs | ns/op（计时 measure mean）ms | Stop A 调用 p50 ms | A 终态 p50 ms（距 Stop t0） | B 开始 p50 ms | B 终态 p50 ms |
|---|---|---|---|---|---|---|---|
| ab-switch | off | 5 | 2.017 (2.006–2.210) | 0.028 (0.026–0.029) | 0.387 (0.377–0.392) | 1.050 (1.024–1.058) | 2.031 (2.008–2.041) |
| ab-switch | on | 5 | 2.158 (2.065–2.284) | 0.028 (0.027–0.031) | 0.391 (0.380–0.430) | 1.073 (1.044–1.126) | 2.138 (2.068–2.179) |

注：`median (min–max)` 括号内为 5 轮间的 min–max；p50/p95 列是「每轮固定 N=20 个计时 op 的分位数」在 5 轮间的 median（不展开区间，原始日志复算命令见 §7 复算小节）；`uncooperative-tool` 第 6/7 列是 `cancel_delivery_p50_ms`/`p95_ms`（ctx 取消送达延迟），release 及最终收尾不计时（当前无界等待行为原样保留，exec 终态列故为 `—`）；`ab-switch` 的 `ns/op` 计时窗含 A 终态+B 完成整个代际切换 `measure`。

**读数与取消/代际结论基线**：

- **计时口径提醒**：`ns/op` 只统计计时 `measure()`（不含夹具准备、不含收尾 `cleanup`），是计时窗内 `b.Elapsed()/b.N` 均值（括号内为 5 轮 mean 的 min–max）；`ack` 是 `Runtime.Interrupt` / Stop 调用本身的返回耗时（~`0.03ms`，证明 Interrupt 是非阻塞投递）。
- **cooperative / permission-wait**：cooperative 工具收到取消后落终态 p50 为 `0.112ms`（off）/`0.108ms`（on），execution 终态 p50 `0.479ms` / `0.478ms`（`ns/op` 约 `0.478` / `0.475ms`）。`permission-wait` 取消时真实 `permission.Gate` 的 ask 等待及时返回，工具终态 p50 `0.103ms`（off）/`0.112ms`（on），exec 终态 p50 `0.458ms`（off）/`0.484ms`（on，`on` 区间 `0.477–0.505` 略高于 `off` 的 `0.444–0.470`）；夹具测试断言 permission 等待工具 `Run` **0 次**执行、恰好一次 `tool.failed`、零 open tool call。
- **uncooperative-tool（P1-2 核心现状）**：ctx 取消**送达** `Run` 的延迟仅 `0.032ms`（p95 `0.038ms`，off/on 相同）——取消信号本身几乎瞬时到达；但工具忽略 ctx 时，终态只能等 `Run` 自行返回，**当前没有有界终态保证**，因此计时窗在测完 `cancel_delivery` 后即停表，release 和最终收尾放在计时区外，`exec 终态` 列明确记为 `—`（绝不用假的快速 `ns/op` 掩盖无界收尾）。夹具测试单独验证 release 前 execution 仍为 `running`、release 后为 `interrupted/user` 且账本恰好一次。后续 P1-2 加取消宽限期后，应把「取消→终态（超宽限期强制收尾）」纳入计时并对比这张基线。
- **shell-process（真实进程终止）**：真实 `tool.Shell` 运行 `sleep 30` 后取消，端到端工具终态 p50 `23.11ms`（off）/`23.06ms`（on），exec 终态 p50 `23.65ms`/`23.60ms`——主要耗时在真实子进程组终止与回收（~23ms 内核/进程清理时间），`Interrupt` ack 仍只有 `0.038ms`；telemetry on/off 区间高度重叠（差值远小于进程回收时间波动）。
- **ab-switch（Stop A → 起 B 代际切换）**：A 终态距 Stop 调用起点 `t0` 的 p50 为 `0.387ms`（off）/`0.391ms`（on），B 开始 `1.050ms`/`1.073ms`，B 完成 `2.031ms`/`2.138ms`。`on` 略慢但区间重叠；注意本夹具的 B 路径是「A `execution.interrupted` 落盘 + 撤回 A 剩余项 + `ResumeInbox` + 重新 admit B + `Wake`」的完整恢复+新命令路径（含队列恢复操作）。当前 Stop 仍无目标代际（P2-3 的误停缺陷已由 Phase 0 characterization 测试钉住），这张表给后续 targeted Stop 提供「不拖慢正常 A→B 切换」的对照基线。（注：「当前 Stop 仍无目标代际」属当时记录；targeted Stop 已于 Phase 3 子项 4 落地，实测延迟对照见 §9.4 与 ADR-0039。）

##### 4.4 `BenchmarkRuntimeCrashMatrix`（P0-1 / P2-4 基线）

| SIGKILL 边界 | telemetry | runs | ns/op（含 recover+resume 计时窗）ms | recover p50 / p95 ms | resume p50 / p95 ms |
|---|---|---|---|---|---|
| streaming | off | 5 | 1.827 (1.799–1.869) | 0.367 (0.366–0.369) / 0.436 (0.401–0.530) | 1.407 (1.403–1.423) / 1.568 (1.499–1.781) |
| streaming | on | 5 | 1.823 (1.794–1.854) | 0.361 (0.356–0.366) / 0.430 (0.388–0.481) | 1.423 (1.414–1.446) / 1.591 (1.541–1.606) |
| tool-called | off | 5 | 1.859 (1.827–1.880) | 0.386 (0.384–0.401) / 0.456 (0.420–0.558) | 1.429 (1.419–1.439) / 1.571 (1.566–1.599) |
| tool-called | on | 5 | 1.906 (1.865–1.968) | 0.393 (0.382–0.403) / 0.469 (0.427–0.590) | 1.465 (1.438–1.481) / 1.657 (1.610–1.791) |
| tool-settled | off | 5 | 1.834 (1.824–1.886) | 0.365 (0.358–0.379) / 0.439 (0.387–0.603) | 1.430 (1.424–1.433) / 1.568 (1.522–1.826) |
| tool-settled | on | 5 | 1.864 (1.844–2.121) | 0.380 (0.367–0.385) / 0.462 (0.442–0.536) | 1.465 (1.433–1.506) / 1.626 (1.541–1.950) |
| after-step | off | 5 | 1.879 (1.841–1.927) | 0.376 (0.372–0.386) / 0.458 (0.442–0.641) | 1.443 (1.429–1.457) / 1.566 (1.509–1.766) |
| after-step | on | 5 | 1.889 (1.860–1.919) | 0.375 (0.364–0.386) / 0.445 (0.408–0.476) | 1.471 (1.444–1.492) / 1.648 (1.593–1.797) |

| 写失败边界 / 触发器 | runs | ns/op ms | recover_fail p50 / p95 ms | recover_error_rate |
|---|---|---|---|---|
| tool-called / block-tool-failed | 5 | 0.268 (0.257–0.286) | 0.255 (0.242–0.271) / 0.331 (0.309–0.348) | 1.000 |
| streaming / block-exec-interrupted | 5 | 0.297 (0.292–0.311) | 0.284 (0.276–0.302) / 0.368 (0.346–0.384) | 1.000 |

**读数与崩溃恢复结论基线**：

- **真实 SIGKILL 模板 + 每 op 字节级克隆**：四种边界（`streaming`、`tool-called`、`tool-settled`、`after-step`）的崩溃状态都由真实子进程跑到目标持久化点后 `Process.Kill()` 产生（不是手工伪造状态行），模板每个子基准只建一次，每个计时 op 从模板字节级克隆 DB/WAL/SHM 到新 0700 目录（0600 文件），因此 `resume_attempts` 不会跨轮累积、每个 op 面对的都是同一份新鲜崩溃现场。DB 克隆、`state.Open`、重订阅、清理由 `prepareCrashOp`/`cleanup` 放在计时区外，`ns/op` 只含 `Recover → Start → ResumeSuspended → 等到终态` 的计时窗。
- **干净恢复耗时**：四个边界的 `recover` p50 都在 `0.36–0.39ms` 区间（对账孤儿工具调用、释放/标记 claim 等纯恢复落账很快），`resume` p50 都在 `1.41–1.47ms`（续跑一轮假模型到 `succeeded`），合计计时窗 `ns/op` 在 `1.82–1.91ms`。`tool-called`（模型已发出工具调用但崩溃时工具结果未提交、存在未知副作用窗口的边界）on 侧 `ns/op` median `1.906ms` 略高于 off `1.859ms`，其余三格 on/off median 接近（`tool-settled` on 有单个离群 max `2.121ms` 拉宽上限，median `1.864` vs off `1.834`）。所有 clean 恢复 op 在基准内强制断言恢复后 execution 终态为 `succeeded`（非成功直接失败），夹具测试另行断言零 open tool、claim 释放、`execution.started` 数等于执行终态事件数、已提交工具结果原样进入恢复后的模型请求。
- **恢复层的诚实边界（不夸大 P2-4 已解决）**：① 本基准衡量的是 agent 层 `state` 重开 + `Recover` + `ResumeSuspended`，不是完整 daemon HTTP/TLS 进程重启（完整 daemon SIGKILL 重启已有 `sdk/server/daemon_restart_test.go` 覆盖）；② 对 `streaming` 边界，SIGKILL 前已流式下发但**尚未落盘**的增量正文按当前 P2-4 语义仍会丢失——夹具测试与 ADR 明确断言的是 durable `message.started`/claim 存在与恢复后账本闭合，**不声称**保留了未落盘 partial 文本；③ `tool-called` 刻画的是「未知副作用窗口」：恢复会把孤儿 open 工具闭合为 `tool.failed` 且不自动重放副作用工具（由夹具断言），但崩溃前那次工具在外部世界是否已生效属于 at-least-once 本质限制（§6 已列为不误报项）。
- **写失败边界（确定性事务中止，不是随机故障）**：在 writer 单连接上装 `TEMP TRIGGER ... RAISE(ABORT)` 分别阻断恢复路径的 `tool.failed` 闭合写入和 `execution.interrupted` 写入，`agent.Recover` 在 `20` 次/轮 × `5` 轮里 **100% 返回错误**（`recover_error_rate = 1.000`），失败返回耗时 p50 仅 `0.255ms` / `0.284ms`（快速失败回滚），事务原子回滚、零部分事件落盘（夹具测试断言）。这为后续在恢复写路径加有限重试/降级闭合提供了「每次失败耗时 ~0.3ms」的成本基线。

#### 5. `BenchmarkRuntimeTelemetryOverhead`：CPU / RSS / 分配 / 事件量实测

##### 5.1 夹具设计修正的诚实披露（重要）

Overhead 基准第一版在同一个 session 上连跑 2,000 轮且未设置 `ContextWindow`（默认 `0`，`internal/agent/agent.go:152-154` 注释明确「never auto-compacted」，因此 2,000 轮里一次压缩都没发生）。它的诊断试跑给出了 **`off` 约 18.04ms/op、7.82MB/op、75,060 allocs/op**——一个两句假文本的单轮不可能天然这么贵：真实原因是**会话历史随轮数线性膨胀，每轮 `loadConversation` 跑 6 条全量历史查询（`compaction.go:365-386`）**，导致 O(N²) 上下文加载与海量 GC 淹没遥测本身。这组数字**作废、不作为开销结论**。

修正方案（已落入最终代码和 `make check` 测试）：每轮用 `runOverheadFixtureTurn` 在**全新 session** 上执行一次固定形状单轮（2 个短 text delta + usage + stop、无工具），使每轮模型输入消息数与上下文构建工作量严格 O(1) 恒定；并加三重硬约束：

1. 模型 provider 闭包逐轮校验 `len(req.Messages)` 与首轮完全一致（漂移即 benchmark 失败，绝不在 actor goroutine 里直接 `b.Fatal`）；
2. `telemetry` 开启的三档在计时窗结束后于计时器外 `waitRoots` + `Flush` 屏障对齐，硬断言投递/导出的 span 总数 `== 15 * b.N`（精确 `15.00 spans/op`）、`on-async` 的 `dropped_spans_per_turn == 0`（丢一个 span 基准直接失败，杜绝 `spans/op` 悄悄少算）；
3. 常规测试 `TestOverheadBenchmarkFixtureKeepsTurnShapeFixed` 在 `-race`/`make check` 下跑 5 轮，断言 5 个独立 execution、每 execution 恰好 15 spans、root `succeeded`、每轮 span 的 `ExecutionID` 完整、provider 调用总数恰为 5（无隐藏 title 调用混入）且每轮请求消息数恒定。

修正后 `off` 基线回落到约 **1.78ms/op、301KB/op、3,190 allocs/op**，本节全部数字都来自修正后的同一二进制（SHA-256 见上）。

##### 5.2 正式测量协议

- 用 `/usr/bin/time -l` 包住**预编译测试二进制**本身（二进制环境 `GODEBUG=goindex=0`，实测命令形式为 `/usr/bin/time -l <binary> -test.run='^$' -test.bench='^BenchmarkRuntimeTelemetryOverhead$/^mode=<mode>$' -test.benchmem -test.benchtime=4000x -test.count=1 -test.timeout=10m`），**每个进程跑固定 4,000 个计时轮**（`4000x` 让 `b.N` 固定 4,000、跳过 Go 自动升档校准，避免校准轮污染进程 CPU/RSS 累计；计时窗外还有 1 轮 warm-up）。
- **每模式 3 个完全独立的进程**，按 **round-robin 交错顺序** 执行（rep1: `off → on-sync → on-async → on-jsonl`，再 rep2、rep3 同序），消除热漂移与「先跑的全是 off」顺序偏差；另外单独测 3 次**空进程**（`-test.run='^$' -test.bench='^$'`）得到二进制+Go runtime 本身的 RSS 底数：median **15.14 MiB**（范围 `14.92–15.30 MiB`）。
- 每个进程单独记录 `/usr/bin/time -l`（写 stderr 到独立 `.time` 文件）与 benchmark stdout（`.txt`），每次进程开跑前后记录负载（manifest 全部 `rc=0`）。下表给 **3 个进程的 median（min–max）**；差值表用**中位数之差**计算（4 种模式交错跑，中位数差比单进程比值稳健）。
- 口径说明：① Go `ns/op` 是计时循环内单轮 wall mean（`execution.succeeded` 事件到达即返回，不含计时器外的 root 收尾对齐与 `Flush`）；② `/usr/bin/time` 的 `user_s`/`sys_s`/`cpu_s`（=`user+sys`）是**整个进程跨全部线程**的内核记账 CPU 秒，包含 SQLite 初始化、1 轮 warm-up、计时循环、末轮 `Flush` 与关闭清理（这些非循环部分相对 4,000 轮循环占比很小：进程 `real_s` median 为 `7.15s` off、`7.06–7.23s` on，4,000 轮循环 wall 约 `7.0s`，非循环开销约 1%–2% 量级；对 `on-async`/`on-jsonl` 后台 worker 在计时窗口内持续干活，其 CPU 也全部计入 `cpu_s`）；③ 峰值 RSS 是进程生命周期高水位，空进程底数 15.14 MiB 仅作参照，跨模式比较用同口径 `off` 作基准。

##### 5.3 实测结果（4,000 轮/进程，3 进程 median（min–max））

| 指标 | `off`（Telemetry=nil） | `on-sync`（同步 SpanHandler + metrics） | `on-async`（有界队列 + worker + 内存 sink） | `on-jsonl`（队列 + worker + 真实 0600 JSONL） |
|---|---|---|---|---|
| `ns/op`（单轮 wall mean） | 1,775,765 ns（1,773,214–1,778,189）≈ 1.776 ms | 1,795,727 ns（1,791,495–1,796,902）≈ 1.796 ms | 1,751,440 ns（1,743,164–1,758,300）≈ 1.751 ms | 1,756,967 ns（1,751,350–1,762,588）≈ 1.757 ms |
| `B/op`（计时窗进程级分配字节 / b.N） | 301,509（301,467–301,513） | 312,507（312,495–312,770） | 312,083（311,945–312,111） | 317,556（317,535–317,696） |
| `allocs/op`（计时窗进程级分配次数 / b.N） | 3,190（3,190–3,191） | 3,337（3,336–3,338） | 3,336（3,336–3,337） | 3,414（3,414–3,414） |
| 进程 `user_s` | median 7.03 s（6.99–7.05） | median 7.29 s（7.26–7.30） | median 7.32 s（7.31–7.32） | median 7.40 s（7.39–7.43） |
| 进程 `sys_s` | median 3.49 s（3.49–3.51） | median 3.56 s（3.55–3.56） | median 3.57 s（3.55–3.57） | median 3.60 s（3.59–3.60） |
| **进程总 CPU（user+sys）** | **10.52 s（10.48–10.56）** | **10.85 s（10.81–10.86）** | **10.88 s（10.87–10.89）** | **11.00 s（10.98–11.03）** |
| 进程 `real_s`（墙钟） | median 7.15 s（7.14–7.16） | median 7.23 s（7.22–7.24） | median 7.06 s（7.03–7.08） | median 7.08 s（7.06–7.10） |
| **峰值 RSS（MiB）** | **48.52（48.14–48.88）** | **48.41（48.11–49.58）** | **50.19（50.00–51.02）** | **50.77（50.30–50.89）** |
| `spans/op`（精确交付/导出） | —（无 telemetry） | **15.00**（硬断言精确相等） | **15.00**（硬断言精确相等） | **15.00**（硬断言精确相等） |
| `dropped_spans_per_turn` | — | —（同步无队列） | **0.0**（硬断言精确为 0） | — |
| `file_bytes/op`（JSONL 字节/轮） | 0 | 0（不写文件） | 0（内存 sink） | **5,972 B/轮**（≈5.83 KiB/轮；15 spans 平均 ~398 B/span） |

##### 5.4 相对 `off` 的开销汇总（中位数之差）

| 开启模式 | 单轮 wall `ns/op` Δ | 进程总 CPU Δ | `user_s` Δ | `sys_s` Δ | 峰值 RSS Δ | `B/op` Δ | `allocs/op` Δ | 每轮导出量 |
|---|---|---|---|---|---|---|---|---|
| `on-sync` | **+19,962 ns（+0.020 ms，+1.12%）** | **+0.33 CPU-s（+3.14%）** | +0.26 s（+3.70%） | +0.07 s（+2.01%） | **-0.11 MiB（-0.23%）** | +10,998 B（+3.65%） | +147（+4.61%） | 15 spans（内存回调，不落盘） |
| `on-async` | **-24,325 ns（-0.024 ms，-1.37%）** | **+0.36 CPU-s（+3.42%）** | +0.29 s（+4.13%） | +0.08 s（+2.29%） | **+1.67 MiB（+3.45%）** | +10,574 B（+3.51%） | +146（+4.58%） | 15 spans（异步队列导出，0 丢弃） |
| `on-jsonl` | **-18,798 ns（-0.019 ms，-1.06%）** | **+0.48 CPU-s（+4.56%）** | +0.37 s（+5.26%） | +0.11 s（+3.15%） | **+2.25 MiB（+4.64%）** | +16,047 B（+5.32%） | +224（+7.02%） | 15 spans + 5,972 B 文件写入 |

##### 5.5 开销结论（不声称「零开销」，也不误读异步 wall 下降）

1. **开启遥测就有真实、可测的成本，绝不是零开销**：最小无工具单轮（基线约 1.78ms）上，打开遥测后**进程总 CPU 增加约 3.1%–4.6%**（每 4,000 轮多耗 0.33–0.48 个 CPU 秒），`user_s` 全面增加（+0.26 到 +0.37s），`sys_s` 也全面增加（`on-async`/`on-jsonl` 的后台 channel 唤醒与 JSONL `write` 系统调用使 `sys_s` 增 `+0.08s`/`+0.11s`）。计入 timed 循环的分配每轮多 **~146–224 次分配、~10.6–16.0 KB**（异步/JSONL 模式已把后台 worker 在计时窗内的编码分配计入）。
2. **同步模式 `on-sync` 直接拉长生产者单轮 wall**：3 个进程的 `on-sync` `ns/op` 区间（`1,791,495–1,796,902`）与 `off` 区间（`1,773,214–1,778,189`）**完全不重叠**，单轮 wall 净增约 **+20µs/turn（+1.12%）**——因为在执行/协调线程上同步跑 span handler 和指标记录。峰值 RSS 中位数差 `-0.11 MiB` 但**区间重叠**（`48.11–49.58` vs `48.14–48.88`），正确结论是「同步内存 handler 模式下未测出可分辨的 RSS 增长」，而不是宣称内存严格零变化。
3. **异步模式 `on-async`/`on-jsonl` 的 `ns/op` 略低是「卸载到别的核」效应，不是变快了**：它们的单轮 wall median 比 `off` 低 1.06%–1.37%（区间与 `off` 不重叠），原因是 span 编码/写文件移到独立 worker goroutine 并行执行，测试线程看到 `execution.succeeded` 就推进下一轮；但**总 CPU 反而更高**（`+3.42%` / `+4.56%`）、`sys_s` 更高，且峰值 RSS **确实稳定增加**（`on-async` +1.67 MiB、`on-jsonl` +2.25 MiB，三次进程的 min–max 区间均与 `off` 完全不重叠），对应 4,096 容量队列缓冲与在途 `SpanRecord`/`Attrs` map（`on-jsonl` 另有 64 KiB `bufio.Writer` 和 JSON 编码缓冲）。看异步开销必须看 `cpu_s` 与峰值 RSS，不能只看 `ns/op`。
4. **事件量与磁盘量级**：本最小单轮固定 **15 spans/turn**。JSONL 实测 **5,972 B/turn**（~5.83 KiB/turn、约 398 B/span，4,000 轮约 23.9 MB 文件，跑完基准自动清理）。若按这个最小形状外推，持续跑 1 小时 30 turns/s 的高强度压测会产生约 `5972 × 30 × 3600 ≈ 645 MB/小时` JSONL（正常人类交互 turn 频率远低于此，但说明 `--telemetry-spans-file` **只适合按需短时开启诊断，不适合作为常驻默认日志**——这也正是它默认空关闭、没有 config 键能开启的原因）。`on-async` 内存 sink 下 4,000 轮 `0` 丢弃；生产若接慢速网络 exporter，默认 2,048 队列满后会按设计非阻塞丢弃并计 `artemis_telemetry_spans_dropped_total{reason="queue_full"}`，执行线程不被拖慢（该行为有专门测试，但慢网络 exporter 不在本次本地基准内）。
5. **适用边界（外推限制）**：本组开销数字测的是**最小无工具单步 turn + 短假流 + 本地内存/本地文件 sink**。真实带工具、多步、重试、compaction 的 turn 会有更多 `tool.call`/`event.append`/`model.attempt` span 和更多 delta 事件：span 成本近似随 span 密度增长，TTFT/idle 的 per-event 局部变量更新在 delta 很多时也会增加 actor 侧算术开销（仍是纯局部算术、无锁）；`on-jsonl` 写远端/慢盘或开启网络 OTLP exporter（Phase 1 未实现）会呈现不同的 I/O 曲线。默认 `agent.Options.Telemetry == nil` 路径不触发上述任何 span/指标/时钟/分配代码（`AllocsPerRun == 0` 已断言），**默认部署零新增后台活动与导出开销**。

#### 6. 全量 `make check` 终验结果（实跑通过）

- 跑前按纪律用 `top -l 2 -n 0 -s 2` 测得 CPU 为 `10.28% user, 7.45% sys, 82.25% idle`（忙碌 **17.75%**，低于 30% 门槛；记录在 `/tmp/artemis-phase1-make-check-preload.txt`）。
- 命令：`make check > /tmp/artemis-phase1-make-check.log 2>&1`（前台输出全部重定向落盘，脚本末尾显式追加 `make_check_exit=$?` 到同一日志并以该退出码退出，不经管道吞码）。
- 结果：**`make_check_exit=0`**，日志 `--- FAIL` / `^FAIL` 行数为 **0**，`panic` 行数为 0；本地时间窗 `2026-12-29T06:02:58`–`06:04:47`（墙钟 **108.1s**，分片+测试缓存生效下包含本轮全部新增测试）。
- 覆盖的 `== target ==` 段落全部跑完：`test-fast`（输出分片全 `ok`：`__internal_ui (30s)`、`__internal_mobileui (30s)`、`__internal_daemon (89s)`、`__internal_state (89s)`、`__sdk_server (89s)`、`__internal_agent (108s)`、`rest (103s)`）、`snapshot-check`、`gen-check`（零生成代码漂移）、`fmt-check`、`vet`、`test-i18n`、`designlint`、`build`（`bin/artemisd`、`bin/artemis`、`bin/artemis-relay` 全部构建成功）、`mygo-i18n-check`（`1,332 messages in en, zh-Hans`，本轮零新增用户可见 UI 文案）、`lint`（全仓 `./cmd/... ./internal/... ./protocol/... ./sdk/... ./examples/...` 结果 **`0 issues.`**）。
- 结论：在默认 `agent.Options.Telemetry == nil` 下，全仓现有测试、竞态检测、设计规范、i18n、生成代码与 lint 闸门零回归；Phase 1 所有新增夹具不变量测试与观测回归测试均随 `make check` 在 `-race` 下执行通过。本轮**未运行真实模型任务 A/B**（Phase 1 不改运行默认值，任务质量 A/B 无对象可比较，如实声明）。

## 8. Phase 2 逐项实施与量化验收记录

> 范围与节奏（2026-12-29 用户拍板）：按报告 §5 依次完成整个 Phase 2 五项（P1-1 → P1-2 → P1-3 → P2-5 → P2-6），**每个子项独立通过聚焦测试、基准对比与 `make check` 后直提 `main`（不建分支、不 push）**。Phase 1 的 §7 实测数字保持历史基线原貌；Phase 2 各项前后对比记录在本节。

### 8.1 子项 1：P1-1 上下文加载去重与 active-boundary 存储下推

**设计文档**：[ADR-0031](../adr/0031-conversation-snapshot-consistency-and-boundary-reads.md)（含 OpenCode `session/history.ts:78-135` 边界 SQL + 单事务加载、Codex/ZCode 常驻内存历史取舍、以及 Artemis 因外部 `AdmitPrompt`/`LoadInstructions` 可随时追加 `message.created` 而不采用内存真相源的论证）。`GLOSSARY.md` 新增 **Conversation snapshot** 词条并区分文件树 **Session snapshot**。

**落地的两层改动**：

1. **Step 1 复用同一次一致 snapshot / 请求（`2→1` 与 `3→2`）**：`runCompactionWithSnapshot` 把 `compactionMutex` 内加载的 snapshot 传给 `compactAndRebuild`——routine skip 直接用该 snapshot `requestForSnapshot` 构建请求（`auto-skip` 的 `loadConversation` 从 **2 次降为 1 次**；`auto` 关闭时在 `runCompaction` 门槛前跳过，由 `compactAndRebuildInner` 自己做 1 次 `providerRequest`，保持 1 次）；实际压缩时 `runStep` 复用 `compactAndRebuildInner` 在 `CompleteCompaction` 后已重建的请求（完整压缩步从 **3 次降为 2 次**，不再丢弃已重建请求后第三次重读）。`ErrNothingToCompact` 复用 pre-fail snapshot（`status='failed'` 行不会成为 `LatestCompaction`）。`overflow` 分支原本就已复用 `rebuilt`，保持不变。
2. **Step 2 单只读事务 + checkpoint 边界 SQL 下推（legacy 兼容分支）**：`loadConversation` 改走新增的 `state.Store.ReadConversation`——在 reader 池（`query_only(1)`）上**开启一个只读事务**，`LatestCompaction` 与其余 5 条查询全部在同一事务内执行（`s.Read` 后台连接不再有跨查询撕裂快照），返回后 `Rollback` 释放 WAL 读标记。最新 completed compaction 为 `checkpoint` 且边界 seq > 0 时，messages（按 opening 事件 `seq > boundarySeq` 子查询）、attachments、tool events（扫 `seq > boundarySeq` 后按返回消息 ID 过滤；tail assistant 的 `tool.called`/`success`/`failed` 全部在其 `message.started` 之后故必在窗口内）、creation seqs、notices 全部在 SQL 过滤；Go 侧 `activeHistoryAfter` 等谓词原样保留做第二道过滤。非 checkpoint 的 legacy `structured` 行或边界 ≤0 走同事务内的全量兼容分支，保住 `FirstKeptMessageID` 索引回退和 `effectiveRecent` 从旧消息序列化 `<recent-context>` 的行为。
3. **边界与账本不变量**：不引入常驻内存会话历史缓存或 idle session map（ADR-0020）；无 OpenAPI/wire/迁移变更；`Telemetry == nil` 关闭路径 `ReadConversation` 只跑一次（`loadConversation` 的 telemetry 计时器仍只在 `r.opts.Telemetry != nil` 时注册）。请求一致语义：本步请求绑定到 compaction 判断时的单一一致快照，外部写者在快照与 provider 请求之间追加的消息在下一步请求可见（不会跨 5 张投影表撕裂本步视图）。

**新增/更新的测试验收（均带 `-race` 实跑通过）**：

- `internal/state` `TestReadConversationConsistentSnapshotAndBoundaryBranch`：验证 checkpoint 边界分支只返回边界后 10 条消息且 `Seqs` 全部 > 边界；在并发外部 `AdmitPrompt` 写协程持续写入下连读 40 次，每个返回 message 都有非零 `Seqs[m.ID]`（零跨查询撕裂）。
- `internal/agent` `TestBoundaryLoadConversationMatchesFullLoadParity`：用两次真实 checkpoint 压缩 + 含附件/reasoning/工具成功与失败/合成 notice/外部 pending prompt 的历史，对比 `loadConversation`+`requestForSnapshot` 与「公开 store getters 全量加载参照快照」的 `requestForSnapshot` —— **JSON 字节完全相等、`activeHistory` 消息序列完全相同**，且 bounded 快照的消息数严格等于活跃 tail 数（远小于全表消息数）。legacy `structured` 且 `Recent=""` 行验证走全量分支（`BoundarySeq=0`）、请求与全量参照字节一致、且 `<recent-context>` 块含旧保留消息文本。
- `TestBoundaryPushDownScalesIndependentOfPreCheckpointHistory`：checkpoint 后固定 20 条活跃消息，checkpoint 前旧历史从 **200 → 4,000（20 倍）** 时，两者各自与**本库全量参照**请求字节一致、活跃消息条数相同，且单步 SQL 结果行数 `large <= small + 2`（实测近乎相等）且 `< 2000`。
- `TestContextBuildBenchmarkFixturesScalingAndLoadCounts` 更新为优化后目标：`auto` 关与 `auto-skip` 单步 `context_load` 计数 delta 均为 **1**，`checkpoint=after` 单步 SQL 行 `< 500`（10k 前基线是 `50,103`）。
- 现有 `TestCompactionTraceHierarchyAndP1ContextLoadBaseline` 从记录现状的 2/3 翻转为目标 **1（auto skip）/ 2（auto compact）**，live 全链路 `-race` 测试通过；span 树变化（skip 时请求构建并入 `compactAndRebuild` 的单个 `context.build` span，少一个 `context.build` span，最小 turn 总 span 数 **15 → 14**）已同步更新 `overheadExpectedSpansPerTurn` 并在 ADR-0030 顶部加修订指针（Phase 1 基线数字不改）。

**`BenchmarkRuntimeContextBuild` 前后正式对比**：

- 同机（Apple M4 Pro / Go 1.27.4）、`GODEBUG=goindex=0`、无 `-race`、预编译二进制 `-benchtime=200ms -test.count=5`、跑前 CPU 空闲 `83.91%`（忙碌 **16.09%**，<30%）。旧值来自 Phase 1 正式基线日志 `/tmp/artemis-p1-bench-context.txt`，新值来自同一参数预编译二进制 `/tmp/artemis-agent-p2-1-bench.test`（SHA-256 `8f49d331dc88463e142b975ddfef5afe2ed1c7ad38eeaae447a9abb1f0c0bdd1`），原始行 120 条（24 格 × 5 轮）全部通过（`context_bench_rc=0`，无 FAIL）。下表为各格 5 轮 median。

| mode | history | checkpoint | 加载次数/op 前→后(on) | SQL 查询/op 前→后(off) | SQL 行/op 前→后(off) | mean ns/op off 前→后(ms) | mean ns/op on 前→后(ms) |
|---|---|---|---|---|---|---|---|
| context-load | 100 | none | 1 → 1 | 6 → 8 | 250 → 251 | 0.397 → 0.475 | 0.367 → 0.493 |
| context-load | 100 | after | 1 → 1 | 6 → 8 | 301 → 52 | 0.420 → 0.279 | 0.434 → 0.291 |
| context-load | 1k | none | 1 → 1 | 6 → 8 | 2,500 → 2,501 | 2.963 → 3.515 | 3.068 → 3.603 |
| context-load | 1k | after | 1 → 1 | 6 → 8 | 2,551 → 52 | 3.027 → 0.434 | 3.144 → 0.444 |
| context-load | 10k | none | 1 → 1 | 6 → 8 | 25,000 → 25,001 | 30.848 → 36.410 | 31.824 → 33.572 |
| context-load | 10k | after | 1 → 1 | 6 → 8 | 25,051 → 52 | 29.651 → 1.288 | 30.718 → 1.287 |
| auto-skip | 100 | none | 2 → 1 | 15 → 9 | 501 → 251 | 0.748 → 0.478 | 0.777 → 0.493 |
| auto-skip | 100 | after | 2 → 1 | 15 → 9 | 603 → 52 | 0.876 → 0.286 | 0.907 → 0.291 |
| auto-skip | 1k | none | 2 → 1 | 15 → 9 | 5,001 → 2,501 | 6.098 → 3.292 | 6.306 → 3.383 |
| auto-skip | 1k | after | 2 → 1 | 15 → 9 | 5,103 → 52 | 6.187 → 0.440 | 6.367 → 0.443 |
| auto-skip | 10k | none | 2 → 1 | 15 → 9 | 50,001 → 25,001 | 61.906 → 32.989 | 63.844 → 34.162 |
| auto-skip | 10k | after | 2 → 1 | 15 → 9 | 50,103 → 52 | 59.227 → 1.304 | 61.038 → 1.302 |

**关键读数（全部来自上表原始日志实算）**：

- **`auto-skip`（日常最常见路径）**：`context_loads/op` 12 格全部 **2 → 1**，SQL 查询数 **15 → 9**（`compactionTargetFor` 2 + `runCompaction` 一次 `ReadConversation` 6 + `ListPendingItems` 1 = 9；少了整整一次 6 查询的 `loadConversation`）。无 checkpoint（只能去重、不能下推边界）的 10k 场景：SQL 行 `50,001 → 25,001`（精确减半），`allocs/op` `510,576 → 260,398`（减半），`B/op` `61,167 → 35,452 KiB`（减半），mean 墙钟 off `61.91 → 32.99ms`（**-46.7%**）、on `63.84 → 34.16ms`（**-46.5%**）。
- **`checkpoint=after`（有活跃 checkpoint 的后续每步）**：SQL 结果行数在 `100` / `1k` / `10k` 旧历史下全部收敛为 **恒定 52 行**（原 `301` / `2,551` / `25,051` 甚至 auto-skip 的 `50,103` 行）——**彻底脱离 checkpoint 前历史规模**。 **两步归因拆分（回应“两步分开 benchmark”的归因要求）**：`auto-skip/checkpoint=none` 因尚无 checkpoint 可下推，正好单独隔离体现 Step 1 的效果（加载 2→1、行数与分配精确减半、mean 耗时 -46.7%）；`checkpoint=after` 则叠加 Step 2 边界下推——Step 1 单独作用只会把 `50,103` 行减半到约 `25,051` 行，Step 2 再把它从 `25,051` 压到 `52` 行。10k 下 `auto-skip` mean 墙钟 off `59.23 → 1.30ms`（**-97.8%**）、on `61.04 → 1.30ms`（**-97.9%**），`allocs/op` 从 **~50.2 万次降到 ~1,030 次（-99.8%）**，`B/op` 从 **~44.4 MiB 降到 ~405 KiB（-99.1%）**。即使 `context-load`（auto 关但仍每步请求构建）在 `checkpoint=after` 10k 下也从 `29.65ms → 1.29ms`（**-95.7%**）。
- **如实说明的口径变化与未优化格**：① 本节新基准的 `runOnce` 两个模式统一走真实 `runStep` 的完整 pre-step 路径（`compactionTargetFor` + `compactAndRebuild`）；Phase 1 旧 `context-load` 行曾绕过这两步直接调 `providerRequest`（漏算了生产 `runStep` 必走的 `GetSession` 2 条 SQL/`sessions` 1 行和 `compactionMutex`/gate 开销）。因此 `context-load` 行的 `SQL 查询` 普遍 `+2`、`SQL 行` 普遍 `+1`，这是**基准口径补齐真实生产路径**而非运行时新增了 2 条查询；同口径看旧代码在生产 `runStep` 上 `context-load` 本来就会多走 `GetSession`（真实 `runStep` 生产代码本次未在 `GetSession` 上改动）。② 无 checkpoint 的 `context-load`（纯全量读 1 次）：不能下推边界（还没有 checkpoint），但新增了 `ReadConversation` 单只读事务包装与补齐的 `compactAndRebuild` 路径，mean 墙钟 off 从 `0.397→0.475ms`（100 条）/`30.85→36.41ms`（10k）、on 从 `31.82→33.57ms`（10k，5 轮分布 off 新值 `[35.02..37.04]` 及一次 `32.50` vs 旧 `[30.31..30.96]`）。这是一次全量加载场景下的轻微事务/基准路径成本，如实记录不粉饰；有 checkpoint 的稳态路径（长会话主路径）则全部大幅改善。③ 压缩步的 `3→2` 没有做成 `3→1`（报告 §P1-1 明确把 3→1 留作需额外内存合成字节/hash 证明的未来工作）；但压缩后那次 `providerRequest` 重读本身也走了边界下推，因此压缩后的重建扫描也大幅降低。正式压缩步的 `context_loads=2` 已由 live 测试断言。
- **回归验证与门禁**：聚焦 `-race` 新测试与更新测试全过；`internal/state` 全包 `-race`（`rc=0`）与 `state`/`agent` 聚焦 `golangci-lint`（`0 issues.`）通过；`TestOverheadBenchmarkFixtureKeepsTurnShapeFixed`（更新为 14 spans/turn）`-race` 复跑通过，Overhead 冒烟四档 `spans/op` 全部 `14.00`、`dropped_spans_per_turn` 为 `0`。

**`make check` 全量终验**：跑前 CPU `9.25% user, 6.90% sys`（忙碌 **16.15%**，<30% 门槛），后台执行 `make check` 日志落盘并显式追加退出码（`/tmp/artemis-p2-1-make-check.log`）：**`make_check_exit=0`**，`--- FAIL`/`^FAIL` 行数 **0**，全仓 `lint` **`0 issues.`**，`gen-check`/`fmt-check`/`designlint`/`build`/i18n/`snapshot-check` 全过，`test-fast` 七个分片输出全部 `ok`（`ui`/`mobileui`/`daemon`/`state`/`sdk_server`/`internal_agent`/`rest`），墙钟 200.5s（本地时间窗结束于 `2026-12-29T07:38:24`）。日志：`/tmp/artemis-p2-1-make-check.log`。

### 8.2 子项 2：P1-2 统一工具取消宽限与 `outcome_unknown` 契约

**设计文档**：[ADR-0032](../adr/0032-bounded-tool-cancel-grace-and-outcome-unknown.md)；`docs/security/threat-model.md` §7 新增残余风险第 12 条并在 §8 增加 ADR-0032 说明；`GLOSSARY.md` 新增 **Outcome unknown (tool)** 词条；ADR-0030 状态行追加白名单修订指针。

**落地的契约语义**：

- **统一有界取消宽限（默认 250ms）**：`DefaultToolCancelGrace = 250ms`（对齐 ZCode `STREAMING_TOOL_CANCEL_DRAIN_TIMEOUT_MS = 250`；用 Phase 1 实测的 cooperative 终态 p50 ~0.48ms 与真实 shell 终止 p50 ~23.65ms 校准有 >10× 余量）。可通过 Go `agent.Options.ToolCancelGrace` 覆盖（`<=0` 归一为默认），**不进 `internal/config` 配置文件**（ADR-0002）。Codex 的 100ms 依赖 tokio `JoinHandle::abort()`（drop future 跑 `Drop`），Go 无安全 goroutine kill，因此**不声称** 100ms 强杀语义。
- **两条等待路径都有界**：`stepTools.stop()`（`cancel()` + 有界 drain，`stopped` 保证幂等重复调用立即返回）以及 `stepTools.wait()`（正常流结束未取消工具时不加超时；等待期间 `t.ctx` 被取消——如用户 Stop 或兄弟工具 control-decline——立即切换到有界 grace timer）都不再调用无界 `wg.Wait()`。`controlInterrupt()` 与 `outcomes()` 改为在 `slot.mu` 下读字段，不再 `wg.Wait()`。timer 只在取消后懒创建，启动后把 `ctx.Done()` select case 置 `nil` 防关闭信道自旋。
- **每 slot 原子终态提交（比 ZCode 更严的一点）**：`executeToolCall` 改为只计算并返回 `(out, terminalToolFact, callErr)`，不再自行写库。goroutine 包装器通过 `slot.commitTerminal` 在 `slot.mu` 临界区内完成「查是否已结算 → 写 durable `tool.failed`/`tool.success` → 标记 `finished`、写 `slot.outcome/err`」；宽限超时的 `closeSlotOutcomeUnknown` 在同一把锁内完成合成终态写入。因此一个 `tool.called` **永远只落一个 durable 终态**：迟到的真实结果（即使返回非空成功 `Result`）在锁内看到 `closedUnknown` 直接丢弃，既不会写 `tool.success` 也不会翻转 `ToolExchanges` 重放状态（ZCode 源码注释自己承认 abandon 后 durable part 可能被迟到执行器覆盖，Artemis 这里消除了该窗口）。
- **终态形状（wire 零 schema 改动）**：超时未决工具写普通 `session.tool.failed`，`Error.Type = "outcome_unknown"`，消息明确写出「取消后 N ms 内未完成、结果与外部副作用未知、可能仍在后台运行、**并非已知已 aborted**、重试前先检查现场不要盲目重复副作用操作」。用户 Interrupt 的执行终态仍是原有 `execution.interrupted(reason=user)`；模型流失败等非用户取消路径仍落 `execution.failed`；两者都在宽限内完成落库（此时 `OpenToolCalls` 已为 0、claim 按原逻辑释放）。cooperative 工具照常落 `aborted`（`failureOf` 对 `context.Canceled` 的映射不变）；bare permission reject 的 control-decline 槽位保留真实 `aborted` 终态与 `ErrControlInterrupt`，`controlInterrupt()` 行为不变。
- **straggler 永不遗忘且永不碰已关 store**：`Runtime.abandonedTools`（单个 `atomic.Int64`，无 per-session map，符合 ADR-0020）+ 公开只读方法 `Runtime.RunningAbandonedTools()`：在 `closeSlotOutcomeUnknown` 持锁转换时 +1 并标 `abandonedCounted`，在该 goroutine 的退出 `defer`（在其 `commitTerminal` 已经拒绝写库之后）清零计数并 -1。所以 `RunningAbandonedTools()` 回到 0 是强保证——所有 straggler 不仅已从 `Run` 返回，而且已经越过了丢弃迟到写入的闸门。永远不退出的 goroutine 在进程内持续被计数可见（诚实暴露 Go 无强杀限制）。
- **观测对齐**：`tool.call` span 在宽限关闭时以 `failed` 和 `error_type="outcome_unknown"` 闭合（带齐 `prepare_ms`/`permission_ms`/`run_ms`，由 slot 上的 `atomic.Int64` 阶段累加器提供），迟到 goroutine 再调 `span.End` 为 once-only no-op，因此 `child ≤ root`、每个 `toolCallID` 与 durable `tool.failed` 配对、7 桶耗时精确守恒全部保持；root 新增整数属性 `artemis.outcome_unknown_tools`；`artemis.tool.cleanup.duration` 增加 `outcome="outcome_unknown"` 桶。`"outcome_unknown"` 已加入 `outcomeNormalizer`/`errorTypeNormalizer` 有界枚举白名单。

**测试与变异/反例验收（均 `-race`）**：

- Phase 0 characterization 测试翻转并改名为 `TestInterruptUncooperativeToolSettlesBoundedUnknownBeforeRunReturn`（自定义 `ToolCancelGrace=120ms`）：用 `store.SubscribeSession` **事件驱动**等 `execution.interrupted`（无 sleep 轮询），断言终态落库时 `runExited` 信道**仍未关闭**（证明没等 `Run` 返回）、执行 `interrupted/user`、open tool 为 0、`tool.failed` 恰 1 且 `Error.Type == "outcome_unknown"`、`tool.success` 为 0、`RunningAbandonedTools() == 1`；随后释放工具，等计数归零后再断言 `tool.failed` 仍为 1、`tool.success` 仍为 0、`ToolExchanges` 仍为 `error/outcome_unknown`。该测试在 P1-2 未实现时（旧 `running` 断言）本来是红的，翻转后即绿。
- 新增 `tool_cancel_contract_test.go`（全部 `t.Parallel()` 外部包测试）：
  - `TestCooperativeInterruptKeepsAbortedTypeInsideGrace`：cooperative 工具落 `aborted` 而非 `outcome_unknown`，`RunningAbandonedTools()` 始终为 0。
  - `TestLateToolSuccessNeverOverwritesOutcomeUnknown`（对抗用例）：straggler 释放后返回**非空成功 `Result`**（含哨兵 payload），断言 durable `tool.success` 仍为 0、`tool.failed` 仍为 1、重放 `ex.Content` 只含 `outcome_unknown` 告警文本而不含迟到 payload（与 `buildProviderMessages` 同源验证下次模型上下文看不到迟到结果）。
  - `TestUncooperativeToolDuringModelFailureClosesWithinGrace`：非重试模型错误在工具已进入 `Run` 后到达（夹具用 `<-entered` 排序保证工具确实先进入 `Run`，修正了初版夹具里模型先报错导致工具走 pre-cancelled 的路径），`execution.failed` 和 `outcome_unknown` `tool.failed` 在 release 前各落一次。
  - `TestUncooperativeToolTraceAndMetricsInvariants`：开启 telemetry 的未知关闭路径跑 `assertSingleRootConservedTrace(..., "interrupted")` 全部不变量通过，root `artemis.outcome_unknown_tools == "1"`，`tool.call` span 有 `error_type=outcome_unknown`，metric 有 `artemis_tool_cleanup_duration_seconds_count{outcome="outcome_unknown"} 1`。
- 内部测试 `tool_cancel_grace_internal_test.go`：钉住默认 250ms 与 `<=0` 归一；直接调用 `stepTools.wait()` 测取消分支，证明 `wait()` 在 `Run` 未退出前按宽限返回且槽位 `closedUnknown`、无 open tool、计数在 release 后归零。
- 聚焦 `-race` 组合（上述全部 + 既有 `ToolDecline`/`ControlDecline`/`ExecutionPanic`/`ToolConcur` 等）通过（11.733s）；`internal/agent` **全包 `-race`** 通过（`agent_full_race_exit=0`，`ok ... 79.900s`），证明既有工具并发、decline、子代理、取消测试在 cooperative 路径上零回归。

**`BenchmarkRuntimeCancellation` 前后正式对比**：

- 同机同参数（`20x` 固定轮数 × `count=5`，无 `-race`，预编译二进制，跑前 CPU `82.96%` 空闲/忙碌 **17.04%**）。旧值取自 Phase 1 `/tmp/artemis-p1-bench-cancel.txt`，新值取自 `/tmp/artemis-p2-2-bench-cancel.txt`（二进制 SHA-256 `6e0648d9422f08fd7dcb8d614532da974a76c435c069e5efc7a345e86d3f3745`，50 条基准行 `cancel_bench_rc=0` 无 FAIL）。下表为各格 5 轮 median（ms）。**uncooperative 计时口径说明**：旧代码终态要等 `Run` 返回，所以旧 `measure()` 只计时 `cancel_delivery` 就把 release 放到计时窗外，`exec_terminal` 列只能为 `—`；P1-2 后终态在宽限内自带落盘，因此新 `measure()` 用 `r.sub.Recv(ctx)` **事件驱动**等到 tool 终态 + execution 终态落库后才停表（release 与 straggler 回收仍留在计时窗外由 `cleanup` 做），并同时报告 `exec_terminal`/`tool_terminal`/`cancel_delivery` 三组指标——不是同一指标变慢了 7000 倍，而是从「只测信号送达」变成了「实测终态落盘时间」。

| 模式 | telemetry | ns/op(ms) 前→后 | exec 终态 p50(ms) 前→后 | tool 终态 p50(ms) 前→后 | ack p50(ms) 前→后 | cancel_delivery p50(ms) 前→后 |
|---|---|---|---|---|---|---|---|
| cooperative-tool | off | 0.478 → 0.616 | 0.479 → 0.593 | 0.112 → 0.170 | 0.030 → 0.048 | — → — |
| cooperative-tool | on | 0.475 → 0.651 | 0.478 → 0.614 | 0.108 → 0.182 | 0.029 → 0.046 | — → — |
| uncooperative-tool | off | 0.033 → 253.185 | — → 253.300 | — → 252.500 | 0.030 → 0.058 | 0.032 → 0.062 |
| uncooperative-tool | on | 0.034 → 253.584 | — → 253.600 | — → 252.600 | 0.029 → 0.053 | 0.032 → 0.055 |
| permission-wait | off | 0.457 → 0.454 | 0.458 → 0.454 | 0.103 → 0.103 | 0.029 → 0.029 | — → — |
| permission-wait | on | 0.499 → 0.483 | 0.484 → 0.475 | 0.112 → 0.113 | 0.029 → 0.029 | — → — |
| shell-process | off | 23.631 → 23.583 | 23.650 → 23.560 | 23.110 → 23.030 | 0.038 → 0.038 | — → — |
| shell-process | on | 23.640 → 23.628 | 23.600 → 23.590 | 23.060 → 23.040 | 0.038 → 0.037 | — → — |
| ab-switch | off | 2.017 → 1.894 | — → — | — → — | 0.028 → 0.027 | — → — |
| ab-switch | on | 2.158 → 1.957 | — → — | — → — | 0.028 → 0.027 | — → — |

**基准结论**：

- **P1-2 目标达成**：`uncooperative-tool` 的 `exec_terminal_p50_ms` 从不可达的 `—` 变为 **`253.300ms`（off）/ `253.600ms`（on）**，`tool_terminal_p50_ms` 为 `252.5/252.6ms`——在 250ms 默认宽限 + ~3ms SQLite 落库开销内完成 execution 终态（远小于 daemon ~10s 关闭预算，也远小于不合作工具自身的无限挂起）。
- **cooperative / 外部进程 / 权限等待不受影响**：`shell-process` exec 终态 p50 `23.65 → 23.56ms`（off）/`23.60 → 23.59ms`（on）——真实进程组回收时间完全没变，说明 250ms 宽限从不误伤正常终止；`permission-wait` `0.458 → 0.454ms`（off）/`0.484 → 0.475ms`（on）保持亚毫秒；`ab-switch` A→B 代际切换 `ns/op` `2.017 → 1.894ms` / `2.158 → 1.957ms` 正常。三处区分时点（`ack` ~0.03–0.06ms、`exec_terminal`、straggler 实际回收）清晰分离。
- **如实记录的小增量**：`cooperative-tool` exec 终态 p50 从 `0.479 → 0.593ms`（off）/`0.478 → 0.614ms`（on），约 **+0.11ms/次取消**——来自每次取消创建的 1 个 `time.Timer`、每 slot 的 mutex 临界区提交与 done 信道通知（原先是无锁裸字段 + `wg.Wait()`）。绝对增量约 110µs，换来所有路径的有界保证；后台未引入常驻 goroutine。

**跨平台编译与全量门禁**：`make check-cross` 实测 **`check_cross_exit=0`**（darwin/arm64、linux/amd64、windows/amd64 三目标 vet + 测试交叉编译全过；日志 `/tmp/artemis-p2-2-check-cross.log`）。`make check` 全量终验（跑前 CPU `9.45% user, 6.74% sys` = 忙碌 **16.19%**，<30%）日志 `/tmp/artemis-p2-2-make-check.log`：**`make_check_exit=0`**，`--- FAIL`/`^FAIL` 行数 **0**，全仓 `lint` **`0 issues.`**，`gen-check`/`fmt-check`/`designlint`/`build`/i18n/`snapshot-check` 全过，七个分片测试输出全部 `ok`（`ui`/`mobileui` 13s，`daemon`/`state`/`sdk_server` 71s，`internal_agent` 89s，`rest` 85s），墙钟 **117.8s**（结束于本地时间 `2026-12-29T07:57:23`）。

### 8.3 子项 3：P1-3 安全已 settle 只读工具的 committed-result 断流恢复

**设计文档**：[ADR-0033](../adr/0033-committed-result-stream-recovery-policy.md)；ADR-0030 状态行追加 `artemis.committed_result_recoveries` 白名单修订说明；`GLOSSARY.md` 新增 **Committed-result recovery (tool stream)** 词条。

**核心结论：与 ZCode / Codex 参考源码一致，从已提交历史尾部（工具结果）直接续发模型请求，不插 user nudge、不重跑旧工具**：

- 参考依据：ZCode `turn-model-step.ts:362-374` 在模型步骤 catch 里调 `recoverFromModelFailure` 后返回 `"continue"`，且**不设置** `normalInputPreparationPending`，因此不向历史追加合成 user 消息，下一轮请求直接从已提交的 `turnRequestState.entries`（尾部 assistant tool calls + tool results）构建；`turn-tools.ts:137-139` 把已在 `streamedResultsById` 中的调用从待执行列表剔除，绝不重跑。Codex `session/turn.rs:1618-1750` 的采样重试循环在首次请求后把 `initial_input` 置 `None`，后续每次重试都从当前 `ContextManager` 历史重建 prompt（流中工具结果早已写入该历史），因此重试天然以已提交工具结果结尾。Artemis 用 `buildProviderMessages` 已有的 `assistant(ToolCalls) → RoleTool` 投影与 `providerRequest` 重读 durable 历史实现了**完全相同的请求形状**（不采用 Codex/ZCode 的常驻内存历史缓存，理由同 ADR-0031）。

**安全边界与三档明确策略（接口白名单 + 干净结算，绝不把 aborted/unknown 洗成安全）**：

1. **显式 `ReadOnlyTool` 能力接口，防同名冒充**：`internal/tool` 新增 `ReadOnlyTool`（`ReadOnly() bool`），本批只给内建 `*tool.Read` 实现；嵌入 `*tool.Read` 的包装器自动继承。MCP、`shell`/`write`/`edit`/`patch`、以及仅仅名字叫 `"read"` 的自定义 `planTool` 一律不满足接口（有专门防伪测试）。`tool.Runtime.SafeForCommittedRecovery` 还要求 `input` 为非空合法 JSON 且 **不存在任何 `HookExecuteBefore` hook**（因为 `Execute` 在解析工具前运行该 hook 且允许改名 `event.Tool`，存在改名 hook 时保守拒绝自动恢复，绝不为了检查而二次执行 hook 回调）。
2. **干净结算定义**：槽位 `isCleanlySettled()` 要求 `durableWritten && !closedUnknown && failureType != "aborted"`（durable 终态确实已 append 落盘、不是宽限合成关闭、不是取消产生的 `aborted`）。真实非取消类读失败（如落盘的 `file_not_found`）算已结算，取消/超时产生的 `aborted`/`outcome_unknown` 一律不算。
3. **三档策略**（`internal/agent/tool_recovery.go` `classifyCommittedRecovery`）：
   - `recoverable`（全部 `calls` 都有 durable `tool.called` 且数量一致、全部只读安全、全部干净结算）：在 `MaxRetries` 预算内 **100% 自动续跑**，旧工具重调次数 **0**。
   - `partial_unsettled`（全部只读但 `clean < total`，如 sibling B 被 `stop()` 取消成 `aborted` 或落入 `outcome_unknown`）：**不自动续跑**，不洗白 aborted/unknown；按原 `code`（如 `rate_limited`）失败一次，`Message` 附加明确的「partial/uncertain tool settlement: K of N ... no tools re-run」策略说明，已提交结果保持配对、`OpenToolCalls` 为 0、零重调。
   - `ineligible`（含 mutation/write/shell/同名非接口/输入非法/`start` 部分失败）：**不自动续跑**，`Code` 保持不变（客户端兼容），`Message` 附加非只读/需人工检查副作用说明，零重调、结果配对完整。预算耗尽的可恢复批则附加「recovery retry budget exhausted」说明。

**账本与步边界不变量（测试逐一钉死）**：

- 恢复块放在 `runStep` 主循环内（条件 `kind == retry && code != repetition_loop && ctx.Err() == nil && recoverable && attempts < MaxRetries`）：`attempts++` + 发 transient `session.retry`（UI 可见重试进度）+ `sleepRetryTraced` 退避（**先于 `completeMessage`**：若退避被用户中断，走 `closeOpenMessage` 把仍开着的流式 assistant 消息恰好关闭一次后 `errInterrupted`，绝不产生第二条 `message.completed`）→ `completeMessage` 闭合工具调用所在的 assistant 消息（`status=complete` 后才会进入 `buildProviderMessages`）→ `providerRequest` 从 durable 历史重建 `request`（尾部为 `RoleTool` 结果，**不调用 `persistTurnNudge`**）→ 分配新 assistant `messageID` 并发 `EventMessageStarted{Step: step}` → 清空本 attempt 局部累加器（含 `calls = nil` 使恢复成功回答后 `runStep` 直接返回文本、不让 `runTurn` 多开一轮工具 step）→ `nextCause = "continuation"` → `continue`。
- **Step 不变**：`execution.step` 与 `step` 不变，全步仍只有 **1 个 `step.started` 和 1 个 `step.ended`**，快照边界完整包住本步。
- **消息恰好一次**：工具调用 assistant 消息与恢复回答 assistant 消息各自 `message.completed` 至多 1 次（测试断言 2 个 `message.started` 对应 2 个不同 `messageID` 各 1 次 `message.completed`）。
- **Trace 恒等式**：恢复沿用同一个 `model.call` 逻辑 span（1 个 primary `model.call`），产生 2 个 primary `model.attempt`（`initial` 与 `continuation`），`cause` 复用有界白名单值 `"continuation"`，恒等式 `modelAttempts = modelCalls + retries + continuations + repetitionResends + overflowCompactions` 原样精确成立（`assertSingleRootConservedTrace` 实测通过）；root 新增整数属性 `artemis.committed_result_recoveries`（白名单已加），用于在 `run --json` 的 `continuations` 中单独区分工具结果恢复。

**报告验收矩阵四边界 + mutation/同名对抗全部有测试（`-race` 实跑通过）**：

- Phase 0 测试翻转改名 `TestRetryableStreamFailureAfterCommittedToolResultStopsExecution` → `TestRetryableStreamFailureAfterCommittedToolResultRecovers`：等 live durable `tool.success` 后才注入 `rate_limited`，断言 **execution `succeeded`**、`model` 调用 **2** 次、`read` 工具 `Run` **仍只有 1 次**（runtime 主动重调 **0**）、`tool.called`/`tool.success`/`execution.succeeded` 各 1、`tool.failed`/`execution.failed`/`execution.interrupted` 全 0、无 open calls（恢复模型侧由未放宽的 `committedReadContinuation` 校验器把关，若丢结果或错配 ID 直接给模型返回错误使恢复失败——恢复 100% 成功证明配对正确）。
- `TestStreamFailureAtToolCalledBeforeResultDoesNotRecover`（`ToolCalled 后`）：读工具在 `Run` 中被取消成 `aborted` → 策略 `partial_unsettled`，execution `failed/rate_limited` 且带 partial 说明，模型调用 1、读运行 1、无 open/orphan。
- `TestStreamFailureAfterPartialSiblingCompletionPolicy`（`部分 sibling 完成后`）：`pathSelectiveRead` 嵌入真实 `*tool.Read` 只让 `b.txt` 卡 `<-ctx.Done()`，A 的 `tool.success` durable 且 B 确认 parked 后才断流 → 不自动恢复，A success 与 B failed 配对、`runs` 总数精确 2（零重调）、模型调用 1。
- `TestCommittedRecoveryTwoSettledReadsTailBothRoleTool`（多工具全 settle / `Finish 前`）：两个 `read` 的 `tool.success` 都 durable 后断流 → 恢复请求末尾**两条**连续 `RoleTool` 消息分别配对两个 call ID（严格尾部配对验证器）→ 恢复成功，两次读各运行 1 次。
- `TestMutationWriteSuccessBeforeStreamFailureNotAutoRecovered`：`write` 真实落盘后断流 → 不自动恢复，`out.txt` 内容完好且 `write` 只执行 1 次、模型调用 1 次、带非只读策略说明。
- `TestCustomSameNameReadToolNotEligibleForRecovery`：自定义同名 `"read"` 假工具 → 接口防伪拦截，不恢复、只跑 1 次。
- `TestCommittedRecoveryTraceAndStepLedgerConservation`：开启 telemetry 的完整恢复，跑过 `assertSingleRootConservedTrace` 全部不变量 + 1 个 `model.call` / 2 个 `model.attempt`（含 1 个 `cause=continuation`）+ `committed_result_recoveries="1"` + 1 对 `step.started/ended` + 2 个不同 `messageID` 各 1 次 `message.completed` + 最终落盘正文为恢复答案。

**`BenchmarkRuntimeStreamRecovery` 新增落地与正式实测**：

- 按 §4.2 原预留计划（`RuntimeStreamRecovery` 留待 P1-3 阶段）本次正式实现并加入 `make bench` 默认 `BENCH` 正则（61 → **67** 个默认子项：新增 3 场景 × off/on = 6 个子基准）。每个 op 全新 store/session/runtime，setup 与 `cleanup` 都在计时器外；计时窗严格为「关闭 `failCh` 注入断流 → `sub.Recv` 观察到 durable execution 终态」（`ns/op` 即平均恢复窗耗时，另报 p50/p95）。固定 fake provider 不保留请求切片；`usageTrackingStream` 只统计每次物理 `Stream` 的 `Usage` token。每个 op 硬断言 `policyOK`（失败即 benchmark `b.Fatal`），另在 `make check` 中以 `TestStreamRecoveryBenchmarkScenariosMeetPolicies`（`-race`）跑全部 6 格夹具（实测 1.76s 全过）。
- 正式参数：预编译无 `-race` 二进制 `-benchtime=20x -count=5`（每格 20 个计时 op × 5 轮），`GODEBUG=goindex=0`，下表为 5 轮 median：

| scenario | telemetry | runs | recover_success | policy_compliance | tool_reruns/turn | orphan | unknown | 断流→终态 p50 / p95 ms | 恢复 input / output tok | mean ns/op ms |
|---|---|---|---|---|---|---|---|---|---|---|
| read-committed-success | off | 5 | 1.000 | 1.000 | 0 | 0 | 0 | 2.165 / 2.438 | 220 / 14 | 2.184 |
| read-committed-success | on | 5 | 1.000 | 1.000 | 0 | 0 | 0 | 2.180 / 2.395 | 220 / 14 | 2.243 |
| partial-sibling-abort | off | 5 | 0.000 | 1.000 | 0 | 0 | 0 | 0.508 / 0.703 | 0 / 0 | 0.545 |
| partial-sibling-abort | on | 5 | 0.000 | 1.000 | 0 | 0 | 0 | 0.520 / 0.688 | 0 / 0 | 0.558 |
| mutation-write-committed | off | 5 | 0.000 | 1.000 | 0 | 0 | 0 | 0.463 / 0.604 | 0 / 0 | 0.482 |
| mutation-write-committed | on | 5 | 0.000 | 1.000 | 0 | 0 | 0 | 0.488 / 0.645 | 0 / 0 | 0.525 |

**读数**：

- **`read-committed-success`**：可恢复场景恢复率 **`recover_success_rate = 1.000`（100%）**，策略遵循率 `policy_compliance_rate = 1.000`，runtime 主动重调旧工具 **`tool_reruns_per_turn = 0`**，`orphan_open_calls_mean = 0`、`unknown_outcomes_mean = 0`（无 unknown、无 orphan、零重跑全部满足报告硬性指标）。恢复窗（含 1ms 退避、请求重读、恢复模型流及终态落库）实测 p50 仅约 **2ms** 级（见上表精确值）；每次恢复的额外模型输入/输出 token 为夹具设定的恢复请求实测 `Usage`（`220 / 14`，来源是恢复请求把已提交历史+工具结果重发给模型——本夹具显式 Usage 常量，真实 token 增量即恢复请求重读的上下文开销）。
- **`partial-sibling-abort` 与 `mutation-write-committed`**：`recover_success_rate = 0` 是**策略有意不自动恢复**（不是恢复失败！），因此必须看 `policy_compliance_rate`（两格均为 **`1.000`**）：严格执行了「不把 aborted 洗成安全、不对 mutation 盲目重跑」，且两格的 `tool_reruns_per_turn`、`orphan_open_calls_mean`、`unknown_outcomes_mean` 全部为 **0**（`aborted` 合作取消路径无 unknown，P1-2 的 `outcome_unknown` 兜底未触发也不需要触发），恢复额外模型 token 为 0（未发起恢复模型请求）。

其他已通过的子门禁与基准：正式 `StreamRecovery` 基准 `recovery_bench_rc=0`（预编译二进制 SHA-256 `c9f2abd372e29efd67dc4a47228cf825ff9e4af8a2d72a71d28a9643c6a9ef35`，原始日志 `/tmp/artemis-p2-3-bench-recovery.txt`）；`make licenses` **`licenses_exit=0`**（零新模块）；`make check-cross` **`check_cross_exit=0`**（日志 `/tmp/artemis-p2-3-check-cross.log`）。首轮 `make check`（`/tmp/artemis-p2-3-make-check.log`）全仓 lint 输出 `0 issues.`、`agent`/`state`/`sdk_server`/`rest` 等全部分片除一项外通过，唯一失败项为 `internal/daemon` 的 `TestInboxPromoteReorderAndResume`（`session reads paused with no pause event in the log`）——该项属于项目记忆库 `gate-flaky-under-load.md` 已明确收录的既有负载 flake（2026-12-24 在 loadavg ~31 下首现同一文案断言、与当轮改动无关），本轮在后台闸门完全结束后单跑 `-race -count=3` 实测 **通过（4.019s，`rc=0`）**。随后按纪律在 CPU <30% 下重跑全量 `make check`：

- **重跑结果**：跑前 CPU `CPU usage: 16.60% user, 7.98% sys, 75.41% idle`（忙碌低于 30% 门槛），后台 `make check` 日志 `/tmp/artemis-p2-3-make-check2.log`：**`make_check_exit=0`**，`--- FAIL`/`^FAIL` 行数 **0**，全仓 `lint` **`0 issues.`**，七个测试分片输出全部 `ok`，墙钟约 35.9s（本地结束时间 `2026-12-29T08:14:04`）。P1-3 全量门禁通过。

### 8.4 子项 4：P2-5 per-session 内存缓存生命周期回收

**设计文档**：[ADR-0034](../adr/0034-session-cache-lifecycle-refcounted-entries.md)。明确区分 **ADR-0021 的磁盘 shadow git 对象不自动 prune 策略**（保持不动）与本轮治理的 **Runtime/Manager 内存 map 条目无生命周期问题**（纯内存治理，零磁盘数据删除）。`snapshotDisabled` 清理逻辑保留原有「同一非 git 会话告警只打一次」的语义，仅在会话/工作区删除后回收。

**全量审计结果**：`Runtime` 上其它 session 键 map（`instructionInFlight`（内层清空即删外层键）、`titling`、`streaming`、`compactInflight`、`fgSubagents`、`bgSubagentWatchers`、`active`、`deleting`）源码核查均已有 settle/释放清理，只有报告点名的 `compactLocks`、`snapshotDisabled`、`snapshot.Manager.repos` 三个存在无回收残留，全部针对这三处落地。

**为什么不能简单 `sync.Map.Delete`（两个真实的并发陷阱均已规避）**：

1. **锁的 ABA 双锁陷阱**：若把「无人持有的 `*sync.Mutex`」从 `compactLocks` 直接删掉，可能撞上「goroutine A 已经 `Load` 到指针 M1 但还没调用 `Lock()`」——删除后 goroutine B 新建锁 M2 并加锁，A 恢复后加锁 M1，两个 goroutine **同时进入同一会话的 compaction 临界区**！落地改为教科书级**引用计数互斥条目**：`compactLockEntry{mu sync.Mutex, refs int}`（指针不拷贝 mutex），在 `compactLockMu` 内**先查 map 并 `refs++` 再放开锁去 `mu.Lock()`**；释放时**先 `mu.Unlock()` 再在 `compactLockMu` 内 `refs--`，仅当 `refs == 0`（既无持有者也无等待者）才从 map 删除**。证明：`refs==0` 删条目时没有任何 goroutine 持有未计入引用的锁指针，且旧 `mu` 在 `refs` 归零前已经解锁——新创建条目与旧条目在时间上完全不相交。**额外收益**：不仅删 session 时清理，正常 compaction 结束、最后一个等待者释放后条目就自动回收，空闲 session 也**不再**残留 `compactLocks` 条目（原 `compactionMutex` 无测试直调，已由 `lockCompaction` 替换，`runCompactionWithSnapshot` 锁持有区间完全不变）。
2. **仓库句柄双实例与活 `index.lock` 互删风险**：`snapshot.Manager` 的 `Capture` 注释明确依赖「同进程所有索引写者持有同一个 `repo.mu`」才安全删除 `index.lock`；若在别的 `Capture` 仍在使用 `repo1` 时删掉 `m.repos[key]` 并新建 `repo2`（带另一个 `repo2.mu`），两个实例会互以为独占而互删活索引锁。落地改为 **`refs` 租约 + `retire` 标记**（`m.mu` 保护）：`Capture`/`ChangedFiles`/`Diff`/`Restore`/`Changes` **全部 5 个调用点**（grep 核对无遗漏）都持租约 `defer release()`；`ForgetScope`/`ForgetWorkspace` 只标 `retire=true` 并在 `refs==0` 时才从 map 删除。若 `retire` 期间又有新调用到达，**仍复用同一 `*repository` 实例**（继续 `refs++`，`retire` 保持置位）而不是另建第二个实例——因此任意时刻同一 shadow 目录全局**最多只有一个 `*repository` 实例**。等 `refs` 归零删条目后，未来真有需要重读该会话时再经幂等 `initRepository` 从磁盘现有 repo 和持久 index 重建（`HEAD`/`index` 已存在即跳过重写，实测重建后 `Capture` 完全正常）。

**删除路径接线**：

- `snapshotDisabled` 的 value 改为存 `workspaceID`（string），清理同工作区标记时纯内存 `Range` 完成、零额外 SQL。
- `Runtime.CleanupSessionCaches(ctx, ids)`：删除这些 session 的 `snapshotDisabled` 标记并对仍能查到 `session` 的项调 `Snapshots.ForgetScope`；**绝不手动删 `compactLocks`**（引用计数自洁，手动强删会破坏安全）。
- `Runtime.CleanupWorkspaceCaches(workspaceID)`：调 `Snapshots.ForgetWorkspace` 并按 `workspaceID` 清理 `snapshotDisabled`，纯内存无 DB 读取。
- `daemon.DeleteSession`：在 `BeginDeleteTree` 预留内、`store.DeleteSession` 前调 `CleanupSessionCaches`（此时 `GetSession` 还能读到目录做 scope 逐出，且预留保证新 wake 不会在删除中途启动执行；若 store 删除失败也只是多一次可重建缓存重建，无副作用）。
- `daemon.DeleteWorkspace`：在 `store.DeleteWorkspace` 成功后调 `CleanupWorkspaceCaches`（`ForgetWorkspace` 走租约 retire，哪怕仍有异步快照收尾在跑也安全）。

**测试与反例验收（均 `-race` 实跑）**：

- `TestRefcountedCompactionLockRaceSafetyAndSelfClean`：① 32 goroutine × 60 轮在 4 个共享 session ID 上抢锁，临界区内用 `atomic.Int32` 计数 `Add(1)` 必须 == 1（含 `20µs` 驻留窗口放大竞争），断言互斥零违规、结束后 map 长度 **0**；② **1,000 个不同 session ID 顺序加解锁**后 `len(compactLocks) == 0`（旧 `LoadOrStore` 代码会残留 1,000 条、此测试在旧代码必红）；③ holder 持锁期间 16 个等待者阻塞竞争释放后全部拿到锁并归零。
- `TestCleanupSessionAndWorkspaceCaches`：真实 git 仓库与非 git 工作区分别验证 `captureStep` 把 `CachedRepositories()` 变成 1、`snapshotDisabled` 变成 2 个；session 清理只清目标、不碰无关会话的 git repo 缓存；非 git 工作区级联删除后 `CleanupWorkspaceCaches` 纯内存把残余标记清零；git session/工作区清理后 `CachedRepositories()` 归 0。
- 并发租约对抗 `TestRepositoryCacheLeaseEvictionConcurrentWithCapture`（`package snapshot_test`）：6 个 goroutine 连续不停 `Capture` 同时主线程交错调 `ForgetScope`/`ForgetWorkspace` 30 轮，**所有并发 Capture 零错误成功**；收尾 `ForgetScope` 后 `CachedRepositories() == 0`，随后再 `Capture` 又能从磁盘已有 shadow 库正常成功并重建缓存。
- `make check` 内的 churn 验证（`TestSessionChurnReturnsCachesToBaseline` N=1,000 非 git 循环 + `TestSessionChurnBenchmarkFixtureResiduesZero` 跑基准原 helper）：带**非空前置断言**（先 probe 验证目标缓存确实被填充非 0，绝不让「缓存根本没建出来」空转拿到 0 残余），清理后断言三类缓存残余全 0、goroutine 数不增（`delta <= 2`，预热与强制 GC 后测）。

**`BenchmarkRuntimeSessionChurn` 新增落地与正式实测**：

- 按 §4.2 原预留计划（`RuntimeSessionChurn` 留给 P2-5 阶段）本次正式实现并加入 `make bench` 默认正则（默认子项数 67 → **69**：`non-git` 与 `git` 两格）。
- 计时循环为「`CreateSession` → `captureStep` → 一次 `lockCompaction` → `CleanupSessionCaches` → `store.DeleteSession`」（`mode=non-git` 每轮都会写 `snapshotDisabled` 标记，`mode=git` 每轮还对预先初始化好初始 commit 的真实 git 工作区跑真实快照 git 子进程并填充 `Manager.repos`；shadow git 初始化在预热轮已完成，不计入计时区）。循环前跑非空 probe 确认目标缓存非空且清理归零，强制 GC 后记录 `heap_before_gc` 与 `goroutines_before`；循环结束后强制 GC 记录残余条目（基准内硬断言三类残余全为 0）、`HeapAlloc` 与 goroutine 数。
- 正式参数说明：预编译无 `-race` 二进制，`GODEBUG=goindex=0`。`non-git` 模式无外部 git 子进程（单轮 ~12ms 级），跑 N=1,000（3 轮）与 **N=10,000**（1 轮）；`git` 模式单轮要起多个真实 git 进程（实测单轮 ~173ms），跑 N=1,000（1 轮）——N 与轮数差异如实标注，所有格基准内置残余全 0 断言均通过。下表为各格 median（单轮格即实测值）：

| mode | N 会话 churn/轮 | 轮数 | ns/op ms（每会话建+快照+锁+删） | residual compactLocks / snapshotDisabled / repos | heap GC 前→后 KiB（差值 KiB） | goroutine 前→后（差值） |
|---|---|---|---|---|---|---|
| non-git | 1,000 | 3 | 12.153 | 0 / 0 / 0 | 1242 → 1264（+22） | 6 → 6（+0） |
| non-git | 10,000 | 1 | 8.899 | 0 / 0 / 0 | 1084 → 1328（+244） | 6 → 6（+0） |
| git | 1,000 | 1 | 123.761 | 0 / 0 / 0 | 1084 → 1240（+156） | 6 → 6（+0） |

**门禁与回归验证**：`make check-cross` **`check_cross_exit=0`**（日志 `/tmp/artemis-p2-5-check-cross.log`）；`make licenses` **`licenses_exit=0`**（零新增依赖）。全量 `make check` 日志 `/tmp/artemis-p2-5-make-check.log` 结果 **`make_check_exit=0`**，`--- FAIL`/`^FAIL` 行数 **0**，全仓 `lint` **`0 issues.`**，七个测试分片输出全部 `ok`（`ui`/`mobileui` 19s，`daemon`/`state`/`sdk_server` 74–75s，`internal_agent` 103s，`rest` 99s）。既有 `internal/snapshot` 快照捕获/恢复/移动测试与 `internal/daemon` 会话/工作区删除测试全部 `-race` 通过。

**读数补充（如实解释堆数字）**：三档残余 map 条目都是**精确整数 0**，goroutine 差值都是**精确 0**。强制 GC + `FreeOSMemory` 后的 `HeapAlloc` 差值很小但不为绝对 0（N=1k 非 git +22 KiB，N=10k 非 git +244 KiB，N=1k git +156 KiB）——注意基线本身也有百 KiB 量级的 Go runtime/SQLite 池波动（两行 `heap_before` 分别为 1242 和 1084 KiB），该增量反映运行时池/基线波动而非缓存条目随 N 线性残留：若缓存按会话残留，10,000 会话光 `snapshotDisabled` + `compactLocks` 键值（含字符串 session ID）就至少数千 KB 且条目数会是 10,000/10,000 而非 0（旧代码在夹具测试里正是如此，新夹具的 `N=1,000` 非空断言证明了清理确实生效）。git 模式 `ns/op`（123.8ms/会话）主要花在真实 `git` 子进程快照而非缓存操作（非 git 模式同逻辑仅 ~9–12ms），git 模式 N=10,000 未跑是避免数十分钟纯 git 子进程重复开销，差异已在测试参数上明确标注。

二进制 SHA-256 `361724725e30dbb4250114ce0f7eae6c4909b75913c0c478b5e363da85583a67`（`/tmp/artemis-agent-p2-5-bench.test`），各组原始输出在 `/tmp/artemis-p2-5-churn-non-git-1k.txt`、`/tmp/artemis-p2-5-churn-non-git-10k.txt`、`/tmp/artemis-p2-5-churn-git-1k.txt`（`churn_*_rc` 全为 0）。

### 8.5 子项 5：P2-6 以 fake-provider 数据选 delta 合批参数与治理

**设计文档**：[ADR-0035](../adr/0035-delta-coalescing-window-and-thresholds.md)；`GLOSSARY.md` 新增 **Delta coalescing** 词条；`protocol/event.go` 为 `EventMessageDelta` / `MessageDeltaData` 与 `EventMessageReasoning` / `MessageReasoningDeltaData` 补充「Text 为连续片段、窗口内可合并相邻 delta、按接收顺序拼接严格等于完整原文」的文档注释（**零 wire/OpenAPI 字段变更**，ogen 生成代码未动、`gen-check` 验证零漂移）。

**源码核查后的参考口径（不照搬未接线代码）**：

- **OpenCode V2**：`packages/core/src/session/runner/publish-llm-event.ts:78` `deltaBatchInterval = 100`（100ms **trailing-edge** 定时器，按 fragment 合并 `pending` 字符串，无字符/条数阈值；`end()`、`step-finish`、`failAssistant` 均先 flush 尾部再发终态；`publishPending` 在新块开始前先 flush 保持跨块顺序）。
- **ZCode**（核查了 import 接线关系）：
  - `continuousStreamCoalescer.ts:3-5` 的 `16ms / 4096 / 128` 算法本身是相邻同 key 合并 + 阈值 flush + 非合并事件前先 flush，但在该 checkout **没有任何 import 调用方**（属于未接线快照代码），且其 `dispose()` 直接丢弃 pending（用于断连拆除而非流结束）。因此**只借用它的 `4096` 字节和 `128` 条阈值与非合并边界先 flush 原则，不把 `16ms` 冒充为 ZCode 线上前台窗口**，尾部也绝不丢弃。
  - ZCode **真正接线**的前台连续流窗口是 `packages/shared/src/zcode-protocol-v4/core.ts:35-56` `DELIVERY_PROFILES` 的 **`continuous.flushWindowMs = 30`**；`1500ms / 96` 的 `zcodeSessionEventCoalescer.ts` 只接在 `background-summary` 模式（且 `dispose()` 会 flush）。这也解释了为什么我们最终默认选 30ms 不是凭空拍数：它同时是参考接线值和我们实测 Pareto 最优点。

**落地机制**：

- **参数**：默认 **`DeltaBatchWindow = 30ms`**、`DeltaBatchMaxBytes = 4096`、`DeltaBatchMaxEvents = 128`，全部是 `agent.Options` 字段（`<=0` 或 `==0` 规则：`Window == 0` 用默认 30ms、**`Window < 0` 显式关闭合批**恢复逐条立即发布；字节/条数 `<=0` 用默认），**不进 `internal/config` 配置文件**（ADR-0002）。关闭路径 `dc == nil` 跑原始内联代码，零新 goroutine/timer/分配。
- **合批范围严格限于 live fan-out**：只合批 `Runtime.streaming` 实时缓冲更新与 transient `message.delta`/`message.reasoning`（相邻同类型合并成连续片段，分类型交错仍保持到达顺序）；`text.WriteString`/`reasoning.append` durable 累加、repetition detector、全部工具/权限/重试/`message.completed`/execution 终态事件**一律不合批不延迟**。每次 flush 在锁内换出 pending 缓冲后，在 `flushMu` 串行保护下更新 streaming 并调用**一次**可变参 `PublishTransient(events...)`（一次 broker 锁入队一批合并事件，同时减少 broker 锁、JSON marshal、队列项、SSE 帧与客户端 reducer 次数；每个合并事件用新 `evt_` ID，客户端 transient ID 去重不会误杀）。
- **trailing timer + 零丢信号唤醒**：`time.Timer` 只由 worker goroutine 自己 Reset/Stop（无跨 goroutine timer 竞态）；`add` 只在「缓冲从空变非空（`wasEmpty`）」或「字节/条数阈值命中」时向 cap-1 缓冲 `wakeCh` 非阻塞投递信号——批次中途 token 不逐条唤醒 worker，cap-1 缓冲保证信号不丢；worker 只在 `len(c.parts) == 0` 时 disarm，批次有数据时 timer 必在 ≤ window 内触发或阈值触发。
- **顺序与尾部强保证**：`flushMu` 串行化整次 flush 发布，`ToolCalls` 分支在 `tools.start` 前调 `dc.flushSync()`（文本先于 durable `tool.called` 入队，测试断言 `prefixPos < toolCalledPos`）。`defer dc.close()` 注册在 `defer stream.Close()` 之后（LIFO 先跑 `dc.close()`），`close` 置 `closed` 拒新写、停 worker 并阻塞 `<-doneCh>` 等 worker 跑完最后一次 flush 再退出——所以 **`readStream` 返回时全部缓冲 delta 已经同步进入订阅者队列**，必然早于随后 append/publish 的 `message.completed` 与 execution 终态（Finish/错误/用户中断/panic 全路径 LIFO 均保证，测试与基准硬断言 `message.completed` 后 0 条 delta）。worker 生命周期严格等于单次 `readStream`，测试断言连续创建关闭 200 次 worker 后进程 goroutine 数回到基线（±2），idle session 零常驻 goroutine。

**正式实测设计（全部同一无 `-race` 预编译二进制，SHA-256 `59e036d81ce9e77e5661411b7fe453716dfaf60dc70b50b63da50abedd0e9448`）**：

- `BenchmarkRuntimeDeltaFanout` 共 **16 格**（10 格窗口扫参：`subs=8` 下 `rate5k`（N=5,000 原始 delta、目标 `burst=5/ms`）与 `rate50k`（N=10,000、目标 `burst=50/ms`）两档 × `window ∈ {off, 16ms, 30ms, 50ms, 100ms}`；加 6 格 fanout 扩展：`window ∈ {off, 30ms}` × `subs ∈ {1, 8, 64}`，N=5,000）。阈值统一用默认 4096B/128 条，原生定时循环 `-benchtime=3x -count=3`（48 条基准行，`delta_bench_rc=0`）。
- 真实 `Runtime` + 真实 broker `PublishTransient` + 真实 `store.SubscribeSession` 读者；快读者在 goroutine 里跑真实 `protocol.DecodeEventData` 解码拼接（把客户端解码成本算进去）；**每格额外挂 1 个完全读取前不消费的慢订阅者**测 4096 队列溢出 `slow_subscriber_drop_rate`。
- **额外进程 CPU/RSS 实测**：对上述扫参的每窗口每速率，各跑 **3 个独立预编译二进制进程**（`-test.benchtime=8x`（rate5k）/ `6x`（rate50k）固定轮数跳过校准，30 个进程 `rc` 全为 0，按 `off → 16ms → 30ms → 50ms → 100ms` round-robin 交错消除热漂移）用 `/usr/bin/time -l` 量真实进程 `user_s`/`sys_s`/总 CPU 秒与峰值 RSS。下表与差值全部由脚本从这些原始日志计算（本机未装 `benchstat`，用 stdlib Python 中位数脚本，原始文件在 `/tmp` 保留可用 benchstat 复算）。

**窗口扫参表（5 轮中 3 轮正式值；每格 3 个样本 median）**：

| rate 档（subs=8） | window | count | delta 事件/订阅者/轮 | delta JSON 字节/订阅者 | 事件降幅 vs off | 首 delta 延迟 mean ms | slow sub drop 率 | turn wall p50 ms | allocs/op (median) |
|---|---|---|---|---|---|---|---|---|---|
| rate5k | off | 3 | 5000.00 | 370,000 | 0.0% | 2.58 | 1.000 | 1003.0 | 145,008 |
| rate5k | 16ms | 3 | 60.00 | 43,960 | 98.8% | 19.09 | 0.000 | 1004.0 | 26,655 |
| rate5k | 30ms | 3 | 39.00 | 42,574 | 99.2% | 28.45 | 0.000 | 1008.0 | 25,750 |
| rate5k | 50ms | 3 | 39.00 | 42,574 | 99.2% | 29.22 | 0.000 | 1009.0 | 25,781 |
| rate5k | 100ms | 3 | 39.00 | 42,574 | 99.2% | 29.12 | 0.000 | 1007.0 | 25,769 |
| rate50k | off | 3 | 10000.00 | 740,000 | 0.0% | 2.50 | 1.000 | 202.9 | 269,523 |
| rate50k | 16ms | 3 | 67.00 | 84,422 | 99.3% | 6.00 | 0.000 | 208.2 | 46,270 |
| rate50k | 30ms | 3 | 67.00 | 84,422 | 99.3% | 5.80 | 0.000 | 208.5 | 46,233 |
| rate50k | 50ms | 3 | 67.00 | 84,422 | 99.3% | 5.97 | 0.000 | 208.9 | 46,277 |
| rate50k | 100ms | 3 | 67.00 | 84,422 | 99.3% | 5.99 | 0.000 | 208.8 | 46,285 |

**fan-out 扩展表（subs = 1/8/64）**：

| window | subs | count | delta 事件/订阅者 | delta 帧率/s（p50 轮） | JSON 字节/订阅者 | 首 delta ms | slow drop 率 | turn p50 ms | B/op (median KiB) |
|---|---|---|---|---|---|---|---|---|---|
| off | 1 | 3 | 5000.0 | 4,965 | 370,000 | 3.90 | 1.000 | 1007.0 | 134,851 |
| off | 8 | 3 | 5000.0 | 4,962 | 370,000 | 3.87 | 1.000 | 1008.0 | 347,980 |
| off | 64 | 3 | 5000.0 | 4,943 | 370,000 | 5.08 | 1.000 | 1011.0 | 1,150,717 |
| 30ms | 1 | 3 | 39.0 | 39 | 42,574 | 29.19 | 0.000 | 1008.0 | 3,992 |
| 30ms | 8 | 3 | 39.0 | 39 | 42,574 | 29.05 | 0.000 | 1008.0 | 10,688 |
| 30ms | 64 | 3 | 39.0 | 39 | 42,574 | 30.48 | 0.000 | 1012.0 | 64,324 |

**进程 CPU/RSS 表（每格 3 个独立交错进程 median (min–max)）**：

| rate 档（subs=8，固定轮数） | window | 进程数 | 进程总 CPU user+sys median (min–max) s | CPU 降幅 vs off | user CPU median s | sys CPU median s | 峰值 RSS median MiB | ns/op median ms |
|---|---|---|---|---|---|---|---|---|---|
| rate5k | off | 3 | **7.760** (7.610–7.790) | +0.0% | 5.530 | 2.220 | 33.4 | 1012.1 |
| rate5k | 16ms | 3 | **1.140** (1.140–1.140) | -85.3% | 0.650 | 0.490 | 30.2 | 1011.2 |
| rate5k | 30ms | 3 | **1.020** (1.020–1.050) | -86.9% | 0.580 | 0.450 | 30.0 | 1009.7 |
| rate5k | 50ms | 3 | **1.030** (1.010–1.050) | -86.7% | 0.580 | 0.450 | 29.7 | 1009.8 |
| rate5k | 100ms | 3 | **1.050** (1.050–1.060) | -86.5% | 0.590 | 0.460 | 30.2 | 1010.2 |
| rate50k | off | 3 | **2.710** (2.690–2.730) | +0.0% | 2.010 | 0.680 | 36.5 | 203.8 |
| rate50k | 16ms | 3 | **0.570** (0.560–0.590) | -79.0% | 0.410 | 0.160 | 32.8 | 210.1 |
| rate50k | 30ms | 3 | **0.590** (0.580–0.590) | -78.2% | 0.420 | 0.170 | 32.1 | 211.0 |
| rate50k | 50ms | 3 | **0.600** (0.590–0.610) | -77.9% | 0.420 | 0.180 | 32.0 | 210.9 |
| rate50k | 100ms | 3 | **0.590** (0.590–0.610) | -78.2% | 0.420 | 0.170 | 32.2 | 210.7 |

**读数与默认值决策依据（为什么选 30ms 而不是 16/50/100ms）**：

1. **`rate5k` 下 30ms 是实测 Pareto 最优点**：`off` 每订阅者 5,000 条事件/370KB JSON、慢订阅者 drop 率 1.000、进程总 CPU 7.76 CPU-s。`16ms` 把事件压到 60 条（-98.8%）、CPU 降到 1.14 CPU-s（-85.3%），首 delta 19.09ms；**`30ms` 把事件进一步压到 39 条（-99.2%，比 16ms 少 35%）、CPU 降到 `1.02 CPU-s`（-86.9%，五格最低）**，慢订阅者 drop 0.000，首 delta 均值 28.45ms（只比 16ms 多 ~9.4ms 首 token 显示延迟）。`50ms` 和 `100ms` 的事件数**仍是 39 条**——128 条原始 delta 阈值在该速率下约 ~25ms 就已触发 flush，窗口再加大完全不减少事件/CPU，反而严格被 30ms 支配（50/100ms CPU 1.03–1.05s 且无任何事件收益）。因此 30ms 以极小且封顶的显示窗口延迟（≤30ms）换到了中速档最少的事件数和最低的实测 CPU。
2. **高速突发档（`rate50k`）窗口间差异被阈值抹平，合批收益依旧巨大**：所有窗口都把 10,000 事件压到 **67 事件/订阅者**（**-99.3%**），JSON 字节 740,000 → 84,422（**-88.6%**，省的是 ~65.5 万字节的事件 JSON 信封开销），进程 CPU 从 **2.71 CPU-s 降到 `0.57–0.60 CPU-s`（-77.9% ~ -79.0%）**，慢订阅者 drop 从 1.000 归零；首 delta 均值只有 `~5.8–6.0ms`（对比 off 的 2.5ms 仅多 ~3.3ms），因为首波 128 条很快触发 flush。`30ms` CPU 0.59s 与最快的 16ms 0.57s 相差 0.02s（在 0.58–0.59 min–max 区间重叠内属噪声级）。turn wall p50 被定速流本身 ~203ms 主导（off ~202.9ms，on ~208.5ms，差 ~5ms 来自流 pacing 下 128 条批次节奏与尾部调度，正文完整性零差异）。
3. **Fan-out 订阅者扩展（1/8/64）与慢订阅者保护**：`off` 下 64 订阅者单轮进程分配 **1,150,717 KiB（~1.12 GiB）**、慢订阅者全部 drop（`slow drop = 1.000`），快订阅者事件帧率约 4,943 帧/s。`30ms` 下 64 订阅者 `B/op` 降到 **64,324 KiB（~62.8 MiB，降幅 ~94.4%）**，单订阅者 39 事件（帧率约 **39 帧/s**，降两个数量级），慢订阅者 drop **全部 0.000**，turn wall p50 几乎不变（~1012ms vs ~1011ms，定速流主导），首 delta 延迟稳定在窗口量级（`~29–30ms`）。所有快读者非 drop 者的拼接 SHA-256 与预期全文哈希**零不一致**、`message.completed` 后 delta **全 0**（基准循环内逐轮硬断言）。
4. **如实的取舍与边界说明**：
   - **首 token 显示延迟**：慢/中速细 token 流下首个可见 delta 均值从 ~2.6ms 上升到 ~28ms（30ms 窗口的代价）；新增展示延迟上界不超过所选窗口（trailing 定时器从首个待发表 chunk 起算，缓冲在 `readStream` 返回前全部发出）。在 50k/s 高速流下因为 128 条阈值秒触发，首 delta 延迟只多了 ~3ms。若特定 Go 调用方在意首 token 毫秒级响应，可通过 `Options.DeltaBatchWindow = -1` 关闭（不进 config 文件，用户项目配置无法改）。
   - **背景档 100ms/150ms 未选为前台默认**：OpenCode 的 100ms 对应它 fragment 粒度且不带 128 阈值，本轮为对齐公平给 100ms 格也加了 128 阈值，数据已表明在 128 阈值下 100ms 相对 30ms 没有事件或 CPU 收益；ZCode 的 150ms/1500ms 分别属于 replayable 后台档与 `background-summary` 模式，本报告不拿它们做前台正文默认。
   - **慢订阅者 drop=0 的含义与边界**：本夹具 N=5k/10k、单会话非交互读慢订阅者显示合批在测试速率下消除了队列 4096 溢出；若客户端长时间完全不消费（分钟级）仍可能积满队列被 broker drop，broker 原有的 drop→resync 语义未改（这是正确兜底，不承诺无限慢客户端永不 resync）。合批只减少正常速率下的事件压力。
   - **`tool.progress` 与 permission/终态未合批**：严格按报告「不要合批 tool terminal/permission 等控制事件」执行，`tool.progress` 也未改动（`tool_progress` 有自己的 gate 与 32KiB 上限）。

**`sdk` 测试契约与文档同步说明**：首轮全量 `make check` 只有 `sdk/server` 分片 1 的两个测试失败——`TestPromptStreamsTextAndClosesOneExecution`（写死收到 2 个 delta 且首块必须是 `"Hello, "`，实际 30ms 窗口把两块合成 1 个 `"Hello, world."`）与 `TestReconnectMidStreamRestoresTheMessageWithoutDuplicatingTokens`（`Hold` 期间写死收满 3 个 delta，实际合并后块数变少但拼接文本完整）。按 ADR-0008（`sdk` pre-v1.0 experimental）与 `SessionLog` 契约（承诺 durable 序号连续与 transient 不重放，不承诺逐 token 分块边界），把这两处断言升级为**同等或更强的分块无关契约**：非持久化、作用域正确、块数区间 `1..N`（不超过原 provider delta 数）、仍在 `message.completed` 前（或模型仍 `Hold` 期间）全部到达、**按序拼接严格等于完整全文**（`"Hello, world."` / `"one two three"`），原有 durable 序号断言（`message.completed:8`、`log.synced:7`、重连回放 0 条 delta）全部原样保留。同时补充 `sdk.SessionLog` godoc 与 `docs/sdk/README.md` 的 chunk 拼接说明，更新后 `./sdk/...` 全量 `-race` 通过（`sdk_all_race_exit=0`）。

**门禁与基准目标全量实跑结果**：

- `make licenses`：**`licenses_exit=0`**（零新增第三方模块，`go.mod`/`license-allowlist` 未改）。
- `make check-cross`：**`check_cross_exit=0`**（三目标 vet + 测试交叉编译全过，日志 `/tmp/artemis-p2-6-check-cross.log`）。
- `make bench` 默认 `BENCH` 正则实跑冒烟：`make bench BENCHTIME=3x BENCH_COUNT=1 BENCH_PKG=./internal/agent`（不覆盖 `BENCH`）退出码 `make_bench_smoke_rc=0`，实际匹配并跑完 **85 个基准行**（`ContextBuild` 24 + `Scheduling` 13 + `Cancellation` 10 + `CrashMatrix` 10 + `TelemetryOverhead` 4 + `StreamRecovery` 6 + `SessionChurn` 2 + `DeltaFanout` 16 = 85），脚本硬断言 `lines == 85` 通过——证明 `make bench` 默认正则包含全部已落地矩阵与 Overhead 套件且无一遗漏（日志 `/tmp/artemis-p2-6-make-bench-smoke.log`）。
- 全量 `make check`（日志 `/tmp/artemis-p2-6-make-check.log`）：**`make_check_exit=0`**，`--- FAIL`/`^FAIL` 行数 **0**，全仓 `lint` **`0 issues.`**，`gen-check`（`protocol/event.go` 仅注释改动，ogen 零漂移）/`fmt-check`/`designlint`/`snapshot-check`/`build`/i18n 全过。七个测试分片输出全部 `ok`：
  - `ok   __internal_ui (15s)`
  - `ok   __internal_mobileui (15s)`
  - `ok   __internal_daemon (15s)`
  - `ok   __internal_state (15s)`
  - `ok   __sdk_server (18s)`
  - `ok   __internal_agent (98s)`
  - `ok   rest (93s)`
- 完成时间（本地）：`2026-12-29T09:07:20`。同一性说明：正式扫参二进制（SHA-256 前缀 `59e036d8...`）编译时 `DefaultDeltaBatchWindow` 已是 `30ms` 候选值，扫参确认后**未改动任何 `internal/agent` 生产代码**；仅在扫参后把两个钉死逐 token 块数的 `sdk/server` 测试改为拼接全文+块数区间契约，并补充 `sdk` godoc/README 与 `protocol/event.go` 文档注释。随后用同一工作区代码跑全量 `make check` 全绿。


### Phase 2 五项总收尾小结

本轮按用户确认范围把 §5 的 Phase 2 五项依次全部落地，每项独立提交到 `main`（未 push，未建分支）：

| 子项 | 本地 commit（未 push） | 核心改动与关键量化结果 | 设计文档 |
|---|---|---|---|
| P1-1 上下文重复加载与全量扫描 | `41adb01` | auto-skip `loadConversation` 2→1、压缩步 3→2；单只读事务一致快照 + checkpoint 边界 SQL 下推（legacy 全量兼容）。10k checkpoint 后 auto-skip mean 耗时 -97.8%、SQL 行 `50,103 → 恒定 52`，分配次数 ~50.2 万 → ~1,030 | ADR-0031 |
| P1-2 工具取消宽限与 unknown 契约 | `b5d8de1` | `ToolCancelGrace` 默认 250ms，合成 `tool.failed(outcome_unknown)` 与迟到结果按槽位锁原子互斥（绝不覆盖），straggler 由 `RunningAbandonedTools()` 持续计数；不合作工具 exec 终态 p50 从无界变为 `253.3–253.6ms`，shell/cooperative 正常路径不变 | ADR-0032 |
| P1-3 已提交只读结果断流恢复 | `29cb664` | 显式 `ReadOnlyTool` 接口（内建 `read`）+ 干净结算三档策略（`recoverable`/`partial_unsettled`/`ineligible`），从 durable 尾部 `RoleTool` 结果直接续发模型请求（无 nudge、零旧工具重调）。`RuntimeStreamRecovery` 基准恢复成功率 1.000、策略遵循率 1.000，恢复窗 p50 ~2.17ms | ADR-0033 |
| P2-5 会话内存缓存生命周期 | `0abfbfd` | `compactLocks` 引用计数锁池 `refs==0` 自洁；`Manager.repos` 租约+retire 保证单实例安全逐出；`snapshotDisabled` 随 session/workspace 删除清理并接入 daemon。`RuntimeSessionChurn` N=1k/10k/1k 实测残余条目全 0、goroutine 零增长 | ADR-0034 |
| P2-6 delta 合批参数与治理 | 本笔提交（hash 见 `git log`） | 30ms trailing 窗口 + 4096B/128 阈值 + 工具边界/流尾强制 flush，单 `readStream` 生命周期 worker，`Window<0` 可关。delta 事件 -98.8%~-99.3%，慢订阅者 drop 1→0，30ms 窗口下中/高速进程 CPU -86.9% / -78.2%，64 订阅者分配 -94.4%，拼文 SHA-256 零误差 | ADR-0035 |

**Phase 2 边界与未做项（如实声明）**：未改 P1-4（provider 限流配置与资源包络）与 P2-1（调度器同步 SQLite 队头阻塞，属 Phase 3 用数据定资源治理范围）、P2-2（工具并发能力声明与并发上限，故 §4.2 的 `RuntimeToolScheduling` 套件仍留待 P2-2 阶段，§4.2 的 8 个矩阵套件除留给 P2-2 的 `RuntimeToolScheduling` 外其余 7 个均已落地：`RuntimeContextBuild`、`RuntimeScheduling`、`RuntimeCancellation`、`RuntimeCrashMatrix`、`RuntimeStreamRecovery`、`RuntimeSessionChurn`、`RuntimeDeltaFanout` 均已实现并纳入 `make bench` 默认正则）；未做真实模型任务 A/B（Phase 2 微基准全部用固定 fake provider 测量 runtime 机制收益，任务通过率影响仍需真实模型 A/B 才能下结论，不拿微基准替代任务质量结论）。**注**：上段 P1-4 未做项属 Phase 2 收尾时点的历史记录，曾在 Phase 3 子项 1 落地（ADR-0036），后由 ADR-0040 按用户决定撤回（见 §9.6）。

## 9. Phase 3 逐项实施与量化验收记录

### 9.1 子项 1：P1-4 provider 准入契约/资源包络与 automation/headless/agent-tree 预算

> **历史记录声明（ADR-0040，2026-12-29）**：本节记录的是 ADR-0036（`8f28d4f`）当时点的实现、基准与门禁。该实现中的 provider 准入限流器/排队/AIMD/共享冷却、默认 15M/30m 硬树预算与 `budget_exceeded`、jobs 前台 `RecentFinished` 混杂与 `BackgroundAll` 容量半路拒绝、`ProcessStats`/`ResourceEnvelope`/`ActiveTreeBudgets` 以及 6 个 `limits` 键接线已于同日按用户复核决定整体移除（见 §9.6 与 ADR-0040）。本节数字保留作当时点证据，**不代表当前运行行为或当前默认 `make bench` 行数**（当前默认 124 行）。

**设计文档与契约**：ADR-0036（`docs/adr/0036-provider-admission-budget-and-envelope.md`）、ADR-0002 正值 limits 修订、ADR-0030 白名单/基准增补、`GLOSSARY.md`（**Provider admission (executionsProvider)** 与 **Tree budget** 两词条）、`docs/spec/core-tools.md`、`docs/security/threat-model.md`（CFG-1/DOS-10）。

**已定契约摘要**（详细推导与参考源码行号见 ADR-0036）：

- **`limits.executionsProvider` 单位与作用对象**：按 `providerID` 分桶的**严格（委派）物理模型流尝试并发预算**，不是逻辑会话执行槽，绝不在工具执行或重试退避期间占槽（模型流在 `Finish`/错误/`Close` 首次发生时即释放 permit，退避零持槽）。**严格委派类** = 子代理会话（`Depth>0`，按父会话 ID 聚合成 `\0subagents:<parentID>` 公平队列，ZCode `sessionSubagents` 同款）、automation turn（按具体 run ID 轮转）、headless `artemisd run`（`agent.Options.Headless=true` 注入）。
- **交互根会话 = observer**：OpenCode V2「有活即可运行、不做全局/工作区会话配额」保持不变——交互根 turn（及其会话外 sidecar）首发不排队不看冷却立即放行，但**计入桶 `inFlight`**、把 429 喂入共享 AIMD/冷却桶，且**重试等待取 `max(本地退避, 共享剩余冷却)`**（冷却抬升延迟时加 `min(rem/5, 5s)` 正向抖动并封顶 15m，ZCode `runner-retry.ts:92-111` 对齐）。`TestSchedulerRunsBeyondRetiredGlobalAndWorkspaceQuotas`（12 会话）与 `TestAdmissionHasNoGlobalOrWorkspaceExecutionCap`（10 会话）零改动通过。
- **硬不变量与公平**：配置顶 `N` 永不越（`growthLimit=initial=N`，严格 `strictInFlight <= inFlight <= effectiveCap <= N` 即便同时有 observer 流也成立）；项目配置只能把 `limits.executionsProvider` 降到正整数 `M <= N`（per-workspace 子 cap 不越 `min(N,M)` 且某 workspace 子 cap 满不会队头阻塞其他 workspace）；严格队列按 `runID` FIFO + `runOrder` 轮转（对齐 JS Map 插入序的 ZCode `nextRunWithWaiters`），fast-path 仅 `waiters==0` 不插队；ctx 取消 O(1) 链表摘除，grant 与 cancel 竞态时立即以 `ended` 释放 permit 防漏槽；`admissionTicket` 自身 `sync.Once` 恰好一次结算，冷却 timer 每桶至多一个（`timerGen` 防陈旧回调）且仅在有 waiter 且冷却有效时挂载，空闲零 timer，`Shutdown` 停全部 timer 并唤醒全部排队者。
- **429 冷却口径**：只有 `CodeRateLimited` 且 `RetryAfter > 0`（≤15m 上限）才延长桶 `cooldownUntil`；**配额耗尽（`CodeQuota` 即便 HTTP 429 带数小时 Retry-After）、认证/不可重试错误、用户取消一律 `ended` 不冻桶不减 cap**（规避 ZCode `mintTicket` 注释实锤的配额 429 冻结全桶事故）；无 Retry-After 的 429 只做 AIMD 降 cap 不杜撰冷却。
- **树预算（硬执行非死管道）**：按 `rootSessionID` 共享同一存活窗口（引用计数 `refs`，`refs==0` 从 map 删项，空闲零残留），支持 `MaxSteps`/`MaxTokens`/`MaxCostUSD`/`MaxWallClock` 四维；每次物理流结算时按与 `message.completed` **同一个 `r.normalizeUsage`** 入账最后一次 Usage 快照一次（账本 token/cost 完全一致，多 Usage 事件不累加）。超限时**绝不取消 `execution.ctx`**、绝不掩盖用户取消，走 `runStep` 既有 `localFailure` 分支先 `closeOpenMessage` 保住 partial 正文（账本恰好一次）再落 `execution.failed(code="budget_exceeded")` + `pauseOnError`（与 `step_limit` 同路，`sdk.RunResult.Code`、`run --json` `code`/`detail`、automation run 失败状态自动透出，**零 OpenAPI/wire/migration 变更**）。默认包络：automation 15M token（ZCode `TOTAL_TOKENS_BUDGET`）+ 30m 墙钟（3× 10m shell 默认超时）；headless 15M token（墙钟/步数交外部 harness/`harness.maxSteps`）；交互树默认无界（与此前用户拍板 `harness.maxSteps` 默认 0 一致，真实任务分布未测不武断设小 cap）。
- **统一 envelope 与 limits 全接线**：`Runtime.ResourceEnvelope()` 分开报告逻辑执行（root/subagent）、物理流（按 primary/compaction/title/generate 四类）与各 provider 桶 AIMD cap/在飞/排队/冷却/高水位与进程包络（`jobs.ProcessStats()` 前台/后台分开）；`Runtime.ActiveTreeBudgets()` 提供窗口快照。`limits.executionsProvider`（含项目级 `CachedOrResolveSettings` 缓存解析，不每次读盘解析）、`limits.inbox`、`limits.jobsSession/jobsGlobal`、`limits.ptysWorkspace/ptysGlobal` 全部接入消费者（仅填调用方未显式设置的零值字段，Go 显式正/负哨兵不覆盖）。`jobs` 前台进程计入独立计数、`finishLocked` 移到 `close(j.done)` 前使 `Block` 返回即计数已结清、finished 前台 job 纳入 `RecentFinished` 回收防 `byID`/`bySession` 无限滞留、`BackgroundAll` 重查后台 cap（满则 `ErrLimit` 前缀返回、未转前台原样不动）并原子迁移计数、`removeWhere` 立即释放计数且 `fgCounted/bgCounted` 标志保证恰好一次不重复减。
- **顺带修复 ADR-0002 真实绕过漏洞**：原 `lowerSection` 只挡 `number > baseNumber`，项目可写 `inbox: -5`（下游禁用 inbox cap）或 `subagentFanOut: 0`（回落默认 4 把全局收紧的 2 放宽回 4）。现 `normalizeLimits` 要求全部 8 个活跃 `limits` 整数 `>=1`（项目 `<1` 报 `config_project_scope_violation` 丢弃、全局 `<1` 报 `config_invalid_type` 丢弃，保留继承正值），有 6 组项目反例 + 全局非法值回退正反测试。

**非空不变量与变异反证（tests-prove-behaviour）**：

- 全部新测试在 `-race` 下多轮通过（`TestProviderCapTwoEightStrictSessionsReportSeparately` 实测分报 `activeLogicalExecutions=8, activePhysicalAttempts=2, queuedStrict=6`；`TestProviderCapProjectWorkspaceLowerLimitRespected` 实测 wsA=2/wsB=4 双阈值；`TestSubagentStreamsGovernedByStrictPoolCap` 4 个子代理并发跑在 strict pool 下 ground-truth child 峰值=2；预算 4 维度超限全部 `failed/budget_exceeded`，`MaxSteps` 拒绝第 3 步时 durable `step.started=2, step.ended=2`，树共享测试实测同窗口 `ActiveTurns=2` 且子代理 150 token 消费使父会话在子代理完成后直接以 `budget_exceeded` 终止、父第 2 次模型调用为 0；`TestTreeBudgetNeverMasksUserInterrupt` 确认用户 Interrupt 仍为 `interrupted(user)`）。
- **Overlay 非破坏性变异两次实测**：
  1. 预算死管道变异（`BudgetLimits.isZero()` 改为恒 `true`）：预算三组维度测试全部如期变红（exit 1，`Status:succeeded ... want failed budget_exceeded`）——证明抓得住 ZCode 式 `maxTurns` 接线不执行的死管道。
  2. 全局桶 cap 检查变异（`canAdmitBucketLocked` 去掉 `inFlight < b.cap` 保留 `wsStrict` 子 cap）：首次跑单工作区夹具**变异存活**（`exit 0`）——单工作区子 cap 恰好也是 2 冗余兜住了。随后新增多工作区区分测试 `TestProviderLimiterGlobalBucketCapBoundsSumOfWorkspaceSubCaps`（全局 cap=3、两个 workspace 子 cap 各为 4，第 4 个请求必须排队且用 `paWaitCond` 先等入队消除读取竞态）：干净代码 `-race` ×5 全绿，变异版本如期变红且失败现场明确为 `cap=3 ... strict=4 inFlight=4`（确因超全局硬顶而红）。

**正式基准测量（`BenchmarkRuntimeProviderEnvelope`）设计与身份**：

- 同一无 `-race` 预编译二进制，SHA-256 `407715267e386f7d41dc37d04c49305b7bf177af96a144a529cfd2b5eec1b37d`（包含最终生产代码与最终断言），Apple M4 Pro（darwin/arm64），测量时系统 CPU idle 约 78–83%。
- 全矩阵 30 格 × 5 样本（`-benchtime=3x` 固定 `b.N=3` 跳过校准轮，`-test.benchmem`）：**150 行结果、`matrix_rc=0`、`--- FAIL`/`^FAIL` 行数 = 0**（runner 硬断言零 FAIL 行与精确行数——Go `go test -c` 子基准 `b.Fatal` 存在打印 `--- FAIL` 却退出码 0 且末尾 `PASS` 的实测行为，绝不只看退出码）。
- 30 个 `/usr/bin/time -l` 独立进程（10 个代表模式 × 3 轮交错并逐轮旋转起始顺序，`-test.benchtime=3x -test.count=1` 固定 `b.N=3`，脚本断言每个进程 `b.N==3` 且零 FAIL 行、`time_all_ok=True`）。CPU µs/完成 turn 若直接拿总 CPU 除轮数会混入固定进程启动与 fixture 建库开销（288 轮时启动开销占大头），因此 CPU 对比看总 CPU-s 中位数与区间、不夸大边际 CPU/轮收益。
- 规模矩阵夹具：子会话用真实 `store.CreateChildSession`（`Depth=1, ParentID` 非空）在计时器外预建；模型流在 `Finish` 前模拟 `2ms` 生成驻留（冒烟实测 `workDur=0` 瞬时流受 SQLite 写事务串行限制，provider 内真实重叠只有 1–2 条，根本压不到 cap 4）。`(sessions, fanout)` 取 9 组 `(1/0, 8/0, 8/4, 8/16, 32/0, 32/4, 32/16, 128/0, 128/4)`（`128/16` 单轮会产生 2,176 个真实 durable turn，破坏 `make bench` 默认 200ms 冒烟固定小 op 纪律故省略，如实声明）。`queue_wait` 的 `-1.000` 表示该格 0 条「排队后获准」样本（`off` 无 limiter 或全部走无等待 fast-path），各 ratelimit 格 `queue_aborted` 中位全 0，150 个样本全部零失败、轮次完成数精确等于预期。

> 注（P2-2 沿革，见 ADR-0037）：下表为 P1-4 当时点实测记录。P2-2 将 `shell` 设为串行屏障后，基准格 `contract/toolbatch-fg16-cap2` 演进为 `contract/toolbatch-shell-barrier`（断言同 session 16 个 shell 前台进程峰值精确为 1 且无模型流在飞，shell sleep 调为 30ms），P1-4 进程包络 fixture 改为 8 个跨 session 并发前台 shell（仍实测 8 并发前台进程且模型流在飞为 0）。

**契约与工具批次格（中位值）**：

| cell | 关键契约断言（基准内硬断言通过） | 中位吞吐 / ms/turn | phys calls/turn | 排队 wait p50/p95/p99 ms | max strict / max total |
|---|---|---|---|---|---|
| `contract/cap2-strict8` | cap=2 不破，barrier 单测另证精确 2 压满与 6 排队 | 542.4 turns/s / 1.844 ms | 1.000 | 1.288 / 3.038 / 3.965 | 2 / 2 |
| `contract/observer-interactive12` | `maxStrict=0`，`maxTotal=12 > 2`（12 交互流全重叠直发） | 230.9 turns/s / 4.330 ms | 1.000 | 无排队样本（observer） | 0 / 12 |
| `contract/toolbatch-fg16-cap2` | 16 个前台 shell 并发跑时进程包络计满 16 且**模型流在飞为 0**（`fgPeak=16` 且 `fgAtZeroModel=1` 硬断言） | 5.3 turns/s / 189.4 ms（含 150ms sleep） | 2.000 | 无排队样本（需求 1<cap 2） | 1 / 1 |

**429 压力消融与 cap 扫参表**（32 个严格会话，后端容量=4 超 4 拒 429，`RetryDelay` 本地退避统一 2ms，`MaxRetries=25`）：

| cell | turns/s median (min–max) | phys calls/turn | 429 rate | queue wait p50/p95/p99 ms | max strict | 后端峰值中位 |
|---|---:|---:|---:|---|---:|---:|
| `ra5ms/off`（`ExecutionsProvider=-1`） | 752.0 (742.9–794.6) | 1.240 | 0.193 | -1 | 0（limiter 关） | 5（第 5 路开启即被拒） |
| `ra5ms/cap2-full` | 718.5 (702.5–746.3) | 1.000 | 0.000 | 2.796 / 10.370 / 12.260 | 2 | 2 |
| `ra5ms/cap4-caponly`（仅静态 cap） | 813.0 (797.6–836.4) | 1.000 | 0.000 | 1.092 / 2.537 / 2.715 | 4 | 4 |
| `ra5ms/cap4-capcool`（cap+冷却，无 AIMD） | 793.5 (771.1–857.4) | 1.000 | 0.000 | 1.126 / 2.885 / 3.017 | 4 | 4 |
| `ra5ms/cap4-full`（默认形态） | 814.4 (736.3–867.0) | 1.000 | 0.000 | 1.176 / 2.973 / 3.240 | 4 | 4 |
| `ra5ms/cap8-full`（初始 cap 超后端容量） | 730.5 (700.6–751.8) | 1.073 | 0.068 | 5.087 / 7.461 / 7.567 | 6（AIMD 从 8 压低后高水位） | 5 |
| `ra5ms/cap16-full`（初始 cap 远高于容量） | 711.6 (673.4–736.3) | 1.104 | 0.094 | 4.844 / 9.349 / 10.020 | 8（从 16 压低后高水位） | 5 |
| `ra0ms/off`（429 无 Retry-After） | 799.5 (766.8–818.2) | 1.271 | 0.213 | -1 | 0 | 5 |
| `ra0ms/cap4-full`（429 无 Retry-After） | 824.6 (760.7–879.7) | 1.000 | 0.000 | 1.125 / 2.707 / 2.996 | 4 | 4 |

每 96 个完成轮多发出的无效 HTTP 请求数（`(calls/turn - 1) × 96` 中位换算）：`ra5ms/off` **+23 个**、`ra0ms/off` **+26 个**，而所有 `cap4` 模式为 **0**（`cap4` 的 `1.000` 在每个样本成立）。初始 cap 高于后端容量（8/16）即便有 AIMD 也会产生 6.8%/9.4% 的 429 和更多无效请求（初始探针先撞墙 AIMD 才来得及降）——这是**不提高默认 cap**的直接数据依据。

**规模矩阵完整中位数表（每格 5 样本 median；`off` 下 limiter 关闭故 `max strict`/`max total` 为 0，另列真实后端并发峰值）**：

| shape (sessions/fanout) | `off` turns/s median (min–max) | `cap4` turns/s median (min–max) | `off` 后端峰值中位 (min–max) | `cap4` 后端峰值 / max strict | `cap4` queue wait p50/p95/p99 ms | `B/op` MiB `off`/`cap4` |
|---|---|---|---|---|---|---|
| `s1-f0` | 268.0 (264.9–273.8) | 270.6 (267.3–273.6) | 1 (1–1) | 1 / 1 | 无排队样本 | 0.325 / 0.326 |
| `s8-f0` | 677.9 (627.5–763.5) | 689.7 (624.5–751.8) | 7 (5–7) | 4 / 4 | 0.528 / 0.960 / 0.960 | 2.722 / 2.733 |
| `s8-f4` | 827.9 (806.8–838.8) | 799.8 (788.3–815.9) | 13 (12–15) | 4 / 4 | 1.677 / 4.964 / 5.573 | 13.658 / 13.701 |
| `s8-f16` | 799.8 (780.1–814.7) | 787.4 (782.7–816.8) | 15 (14–16) | 4 / 4 | 6.427 / 16.420 / 18.830 | 46.539 / 46.625 |
| `s32-f0` | 851.5 (830.2–868.2) | 848.0 (769.6–898.9) | 11 (10–12) | 4 / 4 | 1.302 / 2.828 / 3.378 | 10.845 / 10.885 |
| `s32-f4` | 786.4 (730.2–800.9) | 891.4 (843.0–899.1) | 15 (14–17) | 4 / 4 | 6.646 / 22.590 / 23.680 | 54.682 / 54.659 |
| `s32-f16` | 864.1 (861.1–866.9) | 857.7 (855.1–873.1) | 17 (17–18) | 4 / 4 | 23.890 / 71.490 / 77.320 | 185.844 / 185.666 |
| `s128-f0` | 897.8 (883.0–908.0) | 897.0 (863.0–937.0) | 15 (15–17) | 4 / 4 | 6.800 / 14.760 / 15.950 | 43.384 / 43.419 |
| `s128-f4` | 853.0 (838.6–858.1) | 855.1 (845.7–859.4) | 18 (17–18) | 4 / 4 | 35.650 / 91.870 / 98.880 | 218.332 / 217.946 |

**规模吞吐/CPU 结论（如实区分硬收益与噪声）**：`cap4` 把后端物理并发峰值从 `off` 的 15–18 条（32/128 会话）压到精确 **4**（全部 18 格 `max strict` 不越 4）；但在无 429 的非过载后端下，`off` 与 `cap4` 吞吐中位大多接近（如 `s32-f16` 864.1 vs 857.7、`s128-f0` 897.8 vs 897.0、`s128-f4` 853.0 vs 855.1 turns/s），个别中位差（如 `s32-f4` 786.4→891.4 或 `s8-f4` 827.9→799.8）的 5 样本区间相互重叠，属调度噪声，**不宣称限流提升非过载吞吐**。

**进程 CPU/RSS 表（每模式 3 个交错独立进程 median (min–max)，固定 `b.N=3`，含进程启动与 fixture 固定成本）**：

| cell | user s (median, min–max) | sys s (median, min–max) | 总 CPU s (median, min–max) | 峰值 RSS MiB (median, min–max) |
|---|---|---|---|---|
| `ratelimit/ra5ms/off` | 0.440 (0.440–0.470) | 0.150 (0.150–0.160) | 0.590 (0.590–0.630) | 52.1 (51.2–55.8) |
| `ratelimit/ra5ms/cap2-full` | 0.420 (0.410–0.430) | 0.140 (0.140–0.140) | 0.560 (0.550–0.570) | 54.2 (51.3–55.0) |
| `ratelimit/ra5ms/cap4-caponly` | 0.430 (0.420–0.440) | 0.150 (0.140–0.150) | 0.580 (0.560–0.590) | 55.1 (51.1–55.5) |
| `ratelimit/ra5ms/cap4-capcool` | 0.440 (0.430–0.440) | 0.150 (0.150–0.150) | 0.590 (0.580–0.590) | 55.3 (54.6–55.4) |
| `ratelimit/ra5ms/cap4-full` | 0.440 (0.410–0.450) | 0.150 (0.140–0.150) | 0.590 (0.550–0.600) | 51.5 (51.5–56.0) |
| `ratelimit/ra5ms/cap8-full` | 0.430 (0.420–0.450) | 0.140 (0.140–0.150) | 0.570 (0.560–0.600) | 51.1 (51.0–51.8) |
| `scale/s32-f4/off` | 2.040 (2.030–2.080) | 0.720 (0.710–0.720) | 2.750 (2.750–2.800) | 62.3 (61.0–68.2) |
| `scale/s32-f4/cap4` | 2.050 (2.030–2.070) | 0.710 (0.700–0.720) | 2.760 (2.730–2.790) | 68.3 (62.1–68.4) |
| `scale/s32-f16/off` | 6.990 (6.860–7.020) | 2.430 (2.410–2.440) | 9.420 (9.270–9.460) | 85.4 (84.9–91.5) |
| `scale/s32-f16/cap4` | 6.920 (6.880–6.990) | 2.430 (2.420–2.430) | 9.350 (9.300–9.420) | 85.0 (84.9–89.5) |

- CPU 对比看总 CPU-s 与区间：`ra5ms` 各格中位在 `0.56–0.59 CPU-s` 且区间重叠（如 `off` 0.59 (0.59–0.63) vs `cap4-full` 0.59 (0.55–0.60)）；`scale/s32-f4` 2.75 vs 2.76 CPU-s、`s32-f16` 9.42 vs 9.35 CPU-s、RSS 区间也基本重叠——**非过载夹具下限流器既不省 CPU 也不增 CPU/RSS（±1% 内噪声）**。

**默认 envelope 决策（用数据回答）**：保持 `executionsProvider` 默认 **4**（既有 config 默认，与 ZCode floor 4 一致）并默认启用完整形态（硬顶 + AIMD + 共享 Retry-After 冷却，`Options.ExecutionsProvider < 0` 供 Go 调用方显式关闭）：① 在匹配后端容量的 4 档下，它把 429 率从 19.3%/21.3% 降到 **0.000**、每轮物理调用从 1.240/1.271 降到 **1.000**（少发 ~23–26 个无效 HTTP 请求/96 轮），排队 p99 仅 ~3.0ms；② 比盲目调高默认 cap（8/16 反而引发 6.8%/9.4% 429 且吞吐中位更差）或压到 2（吞吐中位降到 718.5、只利用一半后端容量）都更合理；③ 不拿区间重叠的吞吐中位差或 CPU 差冒充提速收益。预算默认包络在全部正常 turn 测试与全部 150 个基准样本中零误触发且窗口无残留，交互式默认保持无界待真实任务分布证据。

**门禁与静态/跨平台检查实跑结果**（日志路径均为本机实跑日志）：

- 全部新增 Go 测试合并 `-race`：跨 `config`/`telemetry`/`jobs`/`agent` 正显式 `-run` 全量跑通 `all_new_tests_race_rc=0`（`/tmp/p3-1-all-new-tests.log`）；`daemon` 新接线测试 `-race` ×2 与单跑均 `daemon_new_tests_race_rc=0`（`/tmp/p3-1-daemon-new-tests.log`）。聚焦 `golangci-lint@v2.15.0`（同 Makefile `GOLANGCI_LINT_VERSION`）对全部改动包跑 **`0 issues.`**（`/tmp/p3-1-focused-lint2.log`）。
- `make licenses`：**`licenses_exit=0`**（零新增第三方模块，`go.mod`/`go.sum`/`scripts/license-allowlist.txt` 未改）。
- `make check-cross`：**`check_cross_exit=0`**（darwin/linux/windows 三目标 vet + 测试交叉编译全过，日志 `/tmp/p3-1-check-cross.log`）。
- 默认 `make bench` 正则实跑冒烟（不覆盖 `BENCH`，`make bench BENCHTIME=3x BENCH_COUNT=1 BENCH_PKG=./internal/agent`）：`make_bench_smoke_rc=0 lines=115 fail_lines=0`（85 + 新增 `ProviderEnvelope` 30 格 = **115 行基准**，默认正则精确覆盖，`/tmp/p3-1-make-bench-smoke.log`）。
- 全量 `make check`（CPU busy 16.44% < 30% 时启动，日志 `/tmp/artemis-p3-1-make-check.log`）：**`make_check_exit=0`**，`--- FAIL`/`^FAIL` 行数 **0**，全仓 lint **`0 issues.`**，`gen-check`/`snapshot-check`/`fmt-check`/`designlint`/`build`/i18n 全过；测试分片输出全部 `ok`：
  - `ok   __internal_ui (13s)`
  - `ok   __internal_mobileui (13s)`
  - `ok   __internal_daemon (111s)`
  - `ok   __internal_state (111s)`
  - `ok   __sdk_server (111s)`
  - `ok   __internal_agent (142s)`
  - `ok   rest (137s)`
- 完成时间（本地）：`2026-12-29T15:04:53`。
**零 schema/wire 变更核验**：P1-4 未改 `api/openapi.yaml`、`protocol/oas_*.go`、任何 `protocol/` 文件或 `internal/state` migration（`budget_exceeded` 复用既有 `execution.failed.code` 字符串字段；`go.mod`/`go.sum` 零改动）。

### 9.2 子项 2：P2-2 工具安全元数据、并发上限与串行屏障

**设计文档与契约**：ADR-0037（`docs/adr/0037-tool-safety-metadata-concurrency-cap-and-barriers.md`）；`GLOSSARY.md` 新增 **Tool scheduling barrier** 词条；ADR-0030 基准清单注记更新；P1-4 中依赖同 session 多 `shell` 并发的两处夹具（进程包络测试与 `toolbatch` 基准格）按新 shell 屏障语义演进并保留历史测量注记（见 ADR-0037 §3），未篡改 P1-4 历史数字。

**参考核查与接线取舍（直接读本地源码验证，未照搬未接线/不适用代码）**：

- **ZCode（真实接线）**：`tool/scheduler.ts:48` `DEFAULT_MAX_CONCURRENCY = 10`，`canRunInParallel`（`:85-107`：destructive → false；concurrentSafe 三态 → 值；readOnly → true；否则 `sideEffectScope == "none"`），`groupByParallel`（`:154-202`：相邻可并行合并、达 cap 先 flush、不可并行成 singleton 组且切断两侧），`batch-runner.ts:61-160` 组间串行执行，`turn-tools.ts:148-184` 与 `streaming-tool-coordinator.ts:318-334` 均真实调用 `executeSchedule`；模型侧结果按 `coreToolCalls` 重映射回 provider 顺序（`turn-tools.ts:265-278`）。内建元数据实测：`Read/Glob/Grep` 并行，`TodoWrite` `concurrentSafe=false`，`Edit/Write/ApplyPatch` 全 false（`ScopeWorkspace`），`Bash` 恒 false（其只读命令分析器**未接入调度器**），`Agent(subagent)` `concurrentSafe=true`；MCP（`mcp/index.ts:176-246`）`concurrentSafe = readOnlyHint || idempotentHint`、权限仍 `needsApproval = true`。
- **Codex**：`ToolExecutor.supports_parallel_tool_calls` 默认 false（`tool_executor.rs:106-124`），`parallel.rs:196-245` 用 `RwLock`（安全工具共享读、非安全独占写形成屏障）但**无并发上限**；`exec_command` 无条件 true（`exec_command.rs:142-144`）、`apply_patch` 默认 false。OpenCode：`step.ts:116-143` 每 call 直接 fork fiber 无 cap 无屏障，仅靠 `file-mutation.ts:59-78` 排序路径锁。
- **Artemis 适配（不破坏流内工具执行）**：Artemis 的 `stepTools.start` 在 `readStream` 流式收 `ToolCalls` 事件时即启动工具（不同于 ZCode 收集完一轮再分组），所以把 ZCode 分组规则**按 provider 发射顺序在线增量执行**，用前组 `doneCh` 链串联组依赖：组内成员上限 `maxConcurrency`、非并行工具成单例屏障组，worker 在调 `executeToolCall`（`Prepare`/权限/`Run`）前等前组 `doneCh`。数学保证：依赖严格指向更早组（DAG 无环）；任意时刻只有一组在跑且大小 ≤ cap → **最大并发按构造不超上限**；分组结果是发射顺序的纯函数（与 goroutine 调度时序无关）；`releaseGroup` defer 先于外层 recover defer 注册使 LIFO 在外层落盘/恢复后才执行，`doneCh` 仅在 `schedMu` 内 `pending` 1→0 时关闭一次（panic/取消均不丢闭合）。`ToolMaxConcurrency < 0` 走 `group == nil` 原内联立即 goroutine 路径（零 group channel 分配）。参数只放 Go `Options`（默认 10、`0` 取默认、`<0` 关闭），不进 `internal/config`（ADR-0002）。
- **取消与账本零退化**：组等待期间 `t.ctx` 取消立即放行到 `executeToolCall` 的既有「预取消 `ctx` → `aborted`」分支（绝不执行 `Tools.Execute`/`Run`），`P1-2` 的 `ToolCancelGrace` 与 `outcome_unknown` 互斥语义不动；`tool.called` 仍在 `start` 循环里按 provider 顺序落盘，`slots` 顺序不动 → 模型侧结果顺序逐位精确相等（测试断言 `prov-0..prov-19` 及对应 `result-i`）。`PathLocks` 原样保留在内层；`SafetyProvider` 与 P1-3 `ReadOnlyTool` 严格分离（16 内建里仍只有 `read` 实现 `ReadOnlyTool`，测试断言）。
- **内建表中的 Artemis 显式差异（均写明理由）**：`skill` 因 `Activate` 改会话技能激活状态设为串行（ZCode `Skill` 为 true）；`question` 为避免用户提示与权限弹窗交错设为串行（ZCode `AskUserQuestion` 为 true）；`subagent` 为 `concurrentSafe=true`（`ReadOnly` 字段如实标 false）保留子代理扇出并行。`execute.before` hook 存在时一律降级串行屏障（防 hook 改名绕过安全分类，与 P1-3 `SafeForCommittedRecovery` 同保守口径，测试做 A/B 对照）。

**测试与非空反证（全部 `-race` 通过）**：

- 元数据层（`tool`/`mcp`）：16 内建元数据表与 `ParallelSafe` 真值表、P1-3 恢复范围不变断言；MCP `readOnlyHint`/`idempotentHint`/`destructiveHint` 组合（含 destructive 否决 readOnly+idempotent）且 `Prepare` 的 `AskByDefault` 恒为 true（提示绝不放权）。
- 端到端调度（`agent` `TestToolScheduling*`，`-race` 多轮全绿）：
  - **整组 join 而非信号量**：20 个可并行调用跨 2 个 `ToolCalls` 事件、`ToolMaxConcurrency=5` → 精确按 `[5,5,5,5]` 波次推进；只放 4/5 个 token 后波次 1 **零**启动（负向窗口），放第 5 个后才整波放行；`maxPeak == 5`；下一请求结果顺序逐位等于 `prov-0..prov-19`/`result-i`。
  - **真实内建对抗**：`write(x)→read(x)` `on` 10/10 读到新值（0 陈旧）；`read→write` 反向顺序 10/10 读到写前 `"OLD"`（0 逆序）且磁盘随后确为 `"NEW"`；`edit→shell(cat)` 10/10 shell 看到 `"NEW-MARK"`、`shell→edit` 10/10 看到 `"OLD-MARK"`（文件操作前已独立新 session 隔离防单 execution drain 吸进下一 prompt 的测试干扰）。
  - **区间交织与 hook A/B**：`[A,B(par), M(bar), C,D(par)]` 实测 A-B 与 C-D 区间重叠为真（只读并行保留）、所有跨组对区间重叠计数精确为 **0**；同两个并行工具无 hook 重叠、有 `execute.before` hook 后不重叠。
  - **流内跨 3 个 `ToolCalls` 事件的增量屏障**：流未到 `Finish` 时第一组并行已启动；后续流事件里的 barrier 在第一组未完成时不启动；再后一个流事件的并行工具在 barrier 未完成时不启动；全部放闸后按序完成且 4 个结果顺序精确。
  - **取消抑制**：barrier 运行时排在其后的并行组未入队执行，`Interrupt` 后 `qRan == 0`（零副作用偷跑），3 个槽各恰好 1 条终态、1 个 `step.ended`、0 个 `outcome_unknown`，执行终态为 `interrupted(user)`。
  - **Overlay 变异反证（非破坏性 `-overlay`，未改工作树文件）**：
    - 变异 A（删掉 worker 对 `group.prevDone` 的 select 等待）：`TestToolSchedulingGroupCapWavesAndProviderOrder` 与 `TestToolSchedulingIntervalBarriersParallelOverlapAndHookGuard` 如期变红（exit 1，分别报「wave 1 started while 1 group-0 member still running」和「dangerous cross-group interval overlaps = 8, want 0」）。
    - 变异 B（`assign` 去掉 `p.curPlanned >= p.maxConcurrency` 分组上限）：`TestToolSchedulingGroupCapWavesAndProviderOrder` 如期变红（exit 1，20 个全并入一组导致喂 4 token 后远多于 1 个仍在运行）。
    - 去除 overlay 后干净工作区控制组 `-race` 立即恢复 `rc=0`；聚焦 `golangci-lint` `0 issues.`。
  - **跨包兼容回归**：`internal/tool`、`internal/mcp` 全包 `-race` 通过，`internal/agent` 全包 `-race` 通过（110.2s），`internal/daemon`（86.7s）与 `sdk/server`（46.7s）全包 `-race` 均通过。

**正式基准 `BenchmarkRuntimeToolScheduling`（§4.2 第 8 个矩阵套件至此落地）**：

- 规格格数：23 格（`readonly` `b∈{1,4,16,64}` × `{off,on}` 8 格 + cap 扫参 `readonly/b64/cap{4,8,16}` 3 格 + `mix/{read-mut,read-shell}` `b∈{4,16}` × `{off,on}` 8 格 + 真实内建 `stale/write-read` `b∈{4,16}` × `{off,on}` 4 格），默认 `make bench` 正则加入 `ToolScheduling`（默认总数从 115 变为 **138** 行，后文实跑核验）。
- 夹具口径如实说明：`readonly`/`mix` 用实现 `SafetyProvider` 的模拟 read/mut/shell 工具（权限走真 `allowAll` 门、`Prepare`/`Plan`/`Run` 全走真 `tool.Runtime.Execute`），做真实 `os.ReadFile`/`os.WriteFile` 并加固定 `2ms` 模拟 I/O 驻留使物理并发可测（避免 µs 级文件读写被 `tool.called` 串行 SQLite 写节奏掩盖）；`stale` 格直接用**真实内建 `write`/`read`** 与真文件（无驻留、未插桩内部 tracker，故这些格 `max_concurrency` 记 `-1`、区间/等待列不伪造数值），非空证明改为**精确 `verifyTotal == (batch/2)*b.N`** 和**每次 `read` 均有 durable `tool.success`**（每轮硬断言）。计时内等待通过 broker `SubscribeAll().Recv` 事件驱动完成，每 op 独立新 session 消除历史长度漂移。`tool_wait` 测量「批次 `Wake` 起点 → `Prepare` 入口」毫秒数（包含 `tool.called` 持久化与组排队，非仅 `Run` 内时间）。

**正式测量身份与纪律**：无 `-race` 预编译二进制 SHA-256 `e892c3840dd20e47b7e95b9b44fd47dd0d3dc9c8a9a935b33f9a6835e005d560`（Apple M4 Pro）；矩阵 `-benchtime=3x`（`b.N=3` 固定）`-count=5` → **115 行、`matrix_rc=0`、`matrix_fail_lines=0`、每格 5 样本（脚本正则硬断言）**；`/usr/bin/time -l` **24 个独立进程**（8 模式 × 3 轮旋转交错，每个进程 `b.N==3` 断言、rc=0、零 FAIL 行，`time_all_ok=True`）。固定 `b.N=3` 意味着 `/usr/bin/time` 表内每格每进程执行的批次与工具调用总数完全相同，可直接比较总 CPU-s 与 RSS。

### RuntimeToolScheduling 矩阵中位数表（每格 5 样本 median，固定 b.N=3，无 -race）

| cell | batches/s (min–max) | ms/batch | max concurrency | tool wait p50/p95/p99 ms | parallel overlap pairs | cross-class overlaps | stale verify rate | B/op MiB | allocs/op |
|---|---|---|---:|---|---:|---:|---:|---:|---:|
| `mix/read-mut/b16/off` | 143.0 (116.3–154.1) | 6.995 | 16 | 1.654 / 2.280 / 2.400 | 56.0 | 64.0 | n/a | 1.233 | 8603 |
| `mix/read-mut/b16/on` | 35.5 (35.0–36.0) | 28.180 | 8 | 4.364 / 23.600 / 25.170 | 28.0 | 0.0 | n/a | 1.229 | 8597 |
| `mix/read-mut/b4/off` | 186.7 (176.0–192.0) | 5.357 | 4 | 1.339 / 1.651 / 1.706 | 2.0 | 4.0 | n/a | 0.588 | 5080 |
| `mix/read-mut/b4/on` | 94.2 (89.2–96.7) | 10.620 | 2 | 3.911 / 6.779 / 7.170 | 1.0 | 0.0 | n/a | 0.586 | 5048 |
| `mix/read-shell/b16/off` | 148.7 (146.7–156.1) | 6.727 | 16 | 1.627 / 2.156 / 2.471 | 56.0 | 64.0 | n/a | 1.229 | 8621 |
| `mix/read-shell/b16/on` | 35.5 (31.4–35.8) | 28.150 | 8 | 4.272 / 23.640 / 24.770 | 28.0 | 0.0 | n/a | 1.231 | 8615 |
| `mix/read-shell/b4/off` | 191.0 (186.8–197.0) | 5.236 | 4 | 1.383 / 1.505 / 1.522 | 2.0 | 4.0 | n/a | 0.592 | 5041 |
| `mix/read-shell/b4/on` | 93.2 (92.5–95.7) | 10.730 | 2 | 3.892 / 6.839 / 7.093 | 1.0 | 0.0 | n/a | 0.589 | 5056 |
| `readonly/b1/off` | 199.4 (192.1–207.2) | 5.016 | 1 | 1.232 / 1.287 / 1.287 | 0.0 | 0.0 | n/a | 0.425 | 4131 |
| `readonly/b1/on` | 196.2 (192.3–200.7) | 5.098 | 1 | 1.348 / 1.527 / 1.527 | 0.0 | 0.0 | n/a | 0.427 | 4139 |
| `readonly/b16/off` | 150.0 (109.3–152.8) | 6.667 | 16 | 1.732 / 2.310 / 2.436 | 120.0 | 0.0 | n/a | 1.239 | 8567 |
| `readonly/b16/on` | 104.5 (101.5–113.4) | 9.568 | 10 | 1.846 / 5.205 / 5.209 | 60.0 | 0.0 | n/a | 1.235 | 8552 |
| `readonly/b4/off` | 187.2 (180.3–187.9) | 5.342 | 4 | 1.298 / 1.600 / 1.669 | 6.0 | 0.0 | n/a | 0.586 | 5019 |
| `readonly/b4/on` | 191.1 (127.7–195.0) | 5.232 | 4 | 1.353 / 1.477 / 1.532 | 6.0 | 0.0 | n/a | 0.591 | 5044 |
| `readonly/b64/cap16` | 56.8 (56.0–57.2) | 17.600 | 16 | 7.974 / 12.670 / 12.680 | 480.0 | 0.0 | n/a | 3.833 | 22563 |
| `readonly/b64/cap4` | 19.9 (18.7–20.2) | 50.220 | 4 | 24.040 / 44.350 / 46.070 | 96.0 | 0.0 | n/a | 3.792 | 22504 |
| `readonly/b64/cap8` | 34.9 (31.7–35.9) | 28.620 | 8 | 13.230 / 23.170 / 23.880 | 224.0 | 0.0 | n/a | 3.813 | 22551 |
| `readonly/b64/off` | 82.7 (81.0–87.3) | 12.100 | 44 | 2.940 / 7.995 / 8.262 | 1081.0 | 0.0 | n/a | 3.797 | 22460 |
| `readonly/b64/on` | 38.4 (37.0–38.6) | 26.080 | 10 | 10.760 / 20.850 / 21.770 | 276.0 | 0.0 | n/a | 3.832 | 22552 |
| `stale/write-read/b16/off` | 164.9 (139.9–168.9) | 6.063 | -1 | -1.000 / -1.000 / -1.000 | 0.0 | 0.0 | 0.125 | 2.523 | 13109 |
| `stale/write-read/b16/on` | 137.0 (130.2–144.1) | 7.297 | -1 | -1.000 / -1.000 / -1.000 | 0.0 | 0.0 | 0.000 | 2.489 | 13064 |
| `stale/write-read/b4/off` | 264.5 (184.2–271.8) | 3.780 | -1 | -1.000 / -1.000 / -1.000 | 0.0 | 0.0 | 0.167 | 1.252 | 7602 |
| `stale/write-read/b4/on` | 254.6 (245.2–256.1) | 3.928 | -1 | -1.000 / -1.000 / -1.000 | 0.0 | 0.0 | 0.000 | 1.243 | 7590 |

### RuntimeToolScheduling 进程 CPU/RSS 表（每模式 3 交错进程 median (min–max)，固定 b.N=3）

| cell | batches/s (median) | user s | sys s | 总 CPU s | 峰值 RSS MiB | max concurrency | cross overlaps | stale rate |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| `readonly/b64/off` | 80.1 (80.1–82.6) | 0.080 | 0.060 | 0.140 (0.140–0.150) | 29.4 (29.0–29.7) | 37 | 0 | n/a |
| `readonly/b64/on` | 38.2 (29.8–39.8) | 0.090 | 0.070 | 0.160 (0.160–0.170) | 29.9 (29.8–30.1) | 10 | 0 | n/a |
| `readonly/b64/cap4` | 20.1 (20.0–20.3) | 0.100 | 0.070 | 0.170 (0.160–0.180) | 29.5 (29.3–29.8) | 4 | 0 | n/a |
| `readonly/b64/cap16` | 55.5 (55.0–55.8) | 0.090 | 0.070 | 0.160 (0.160–0.160) | 30.7 (30.4–30.7) | 16 | 0 | n/a |
| `mix/read-shell/b16/off` | 138.5 (137.0–148.7) | 0.050 | 0.040 | 0.090 (0.090–0.090) | 28.7 (28.5–28.9) | 16 | 64 | n/a |
| `mix/read-shell/b16/on` | 32.6 (32.4–34.7) | 0.060 | 0.040 | 0.100 (0.100–0.100) | 28.2 (28.0–28.3) | 8 | 0 | n/a |
| `stale/write-read/b16/off` | 157.6 (129.0–158.9) | 0.060 | 0.040 | 0.100 (0.100–0.110) | 29.3 (29.2–29.6) | -1 | 0 | 0.042 |
| `stale/write-read/b16/on` | 134.2 (130.4–141.9) | 0.060 | 0.040 | 0.100 (0.100–0.100) | 28.5 (28.3–28.7) | -1 | 0 | 0.000 |

**读数与默认值决策**：

1. **报告验收硬不变量全部达成（全样本而非单次）**：所有 `on` 样本 `maxConcurrency` 从不越设定上限（默认 10 或显式 cap），`mix` 格跨安全类区间交织全为 **0**（`off` 在 b16 为 64 处、b4 为 4 处），`stale` 格模型侧 `write→read` 验证陈旧率全为 **0.000**（`off` 5 个样本分别为 b4 `[0, 0.1667, 0.1667, 0.3333, 0.5]`、b16 `[0, 0.0833, 0.125, 0.1667, 0.2083]`——`off` 中位 16.7%/12.5% 但存在个别 0 样本，如实报样本分布而非恒定数字）。同时只读并行真实保留：纯 `readonly/b4/on` 6=C(4,2) 对全重叠；混合格 `b16/on` 的只读簇 `parallel_overlap_pairs` 恰为 **28=C(8,2)** 且 `max_concurrency=8`（簇内 8 个只读并发同时重叠，跨组 barrier 不把它们串成 1 个）。
2. **吞吐代价如实披露**：消除危险交织和陈旧读的代价是把屏障组顺序化——混合 `read-mut`/`read-shell` `b16` 从 `off` 的 143.0/148.7 batches/s 降到 `on` 的 35.5 batches/s（`off` 下 8 个读与 8 个写/shell 两两全部并发交织才有那个吞吐）；`readonly/b16` 在默认 cap 10 下为 104.5 vs `off` 150.0 batches/s。CPU/RSS（固定相同 `b.N=3` 批次数可比）：`stale/write-read/b16` 总 CPU-s 两者都是 `0.100`（区间重叠），`mix/read-shell/b16` 为 `0.090` vs `0.100`（+0.01s 微小差），`readonly/b64` 各模式在 `0.14–0.17 CPU-s`、RSS `29–31 MiB` 区间重叠——本微基准工具工作固定 2ms，CPU 主要耗在进程启动与 SQLite 持久化上，不把 CPU 小差夸大成收益或惩罚。
3. **默认 `ToolMaxConcurrency` 保持 10 的依据**：ZCode 唯一接线默认上限即 10（Codex/OpenCode 不设 cap）。cap 扫参在 `b64` 固定 2ms 驻留模型下显示吞吐随 cap 近似线性（`cap4` 19.9、`cap8` 34.9、`cap10` 38.4、`cap16` 56.8 batches/s）：cap=4 会明显压低并行只读吞吐（19.9），而 cap=16 虽有更高的合成驻留吞吐（56.8）却让并发工具扇出峰值翻倍到 16。选 10 与 ZCode 接线默认一致、保留充分并行重叠（b64 下仍有 276 对重叠），同时把 `off` 下 ~37–45 的无界峰值压到精确 10；Go 嵌入方可用公开 `Options.ToolMaxConcurrency` 调整或 `<0` 关闭。`workDur=2ms` 模拟的是有网络/磁盘延迟的只读工具；对纯内存级 µs 操作收益/代价形状会不同，已写明夹具边界。

**门禁与跨平台检查实跑结果**：

- 聚焦 `golangci-lint@v2.15.0`（与 Makefile 同版本）覆盖 `internal/agent`/`internal/tool`/`internal/mcp`/`internal/daemon`：**`0 issues.`**（`focused_lint_rc=0`，日志 `/tmp/p2-2-lint-all.log`）。
- `make licenses`：**`licenses_exit=0`**（`go.mod`/`go.sum`/`scripts/license-allowlist.txt` 零改动、无新第三方模块）。
- `make check-cross`：**`check_cross_exit=0`**（darwin/linux/windows 三目标 vet + 测试交叉编译全过，进程包络 unix fixture 已带 `//go:build unix` 标签，日志 `/tmp/p2-2-check-cross.log`）。
- 默认 `make bench` 正则冒烟（不覆盖 `BENCH`）：`make bench BENCHTIME=3x BENCH_COUNT=1 BENCH_PKG=./internal/agent` → **`make_bench_smoke_rc=0 lines=138 fail_lines=0`**（115 + 新增 `RuntimeToolScheduling` 23 格 = **138 行**；同时实测 P2-2 调整后的 `RuntimeProviderEnvelope` 30 格在默认正则下也全部通过；日志 `/tmp/p2-2-make-bench-smoke.log`）。
- 全量 `make check`（启动时 CPU busy 14.79% < 30%，日志 `/tmp/artemis-p3-2-make-check.log`）：**`make_check_exit=0`**，`--- FAIL`/`^FAIL` 行数 **0**，全仓 lint **`0 issues.`**，`gen-check`/`snapshot-check`/`fmt-check`/`designlint`/`build`/i18n 全过；测试分片全部 `ok`：
  - `ok  	github.com/ijkzen/artemis/internal/clienttext	0.866s`
  - `ok   __internal_ui (15s)`
  - `ok   __internal_mobileui (15s)`
  - `ok   __internal_daemon (15s)`
  - `ok   __internal_state (15s)`
  - `ok   __sdk_server (18s)`
  - `ok   __internal_agent (98s)`
  - `ok   rest (93s)`
- 完成时间（本地）：`2026-12-29T16:18:14`。
- **零 wire/schema/配置变更核验**：未改 `api/openapi.yaml`、`protocol/`（含 ogen 文件与手写注释）、`internal/state` migration 或 `internal/config` 键（`ToolMaxConcurrency` 仅为 `agent.Options` 字段）；`go.mod` 零改动。§4.2 八个最小/非最小矩阵套件至此全部落地并纳入 `make bench` 默认正则。

### 9.3 子项 3：P2-1 调度循环零 SQL 化、有界资格探针与 Interrupt 契约分离

**设计决策与参考出处**：见 ADR-0038（OpenCode V2 `run-coordinator.ts` per-key fiber 与门铃/accepted-vs-settlement 分离、Codex 每会话 `submission_loop` 与异步后 `Arc::ptr_eq` 代际复核、ZCode 内存命令队列）。本小节记录实测对照数据与门禁证据：

- **前后基准同源码对照**：`before.test` 由 `git archive HEAD`（`3e1131f`，未含 P2-1 生产改动）干净导出目录 + 同一套共享测试文件编译（`-buildvcs=false`、非 `-race`、`CGO_ENABLED=0`）；`after.test` 以完全相同测试源码集合在工作树编译（均不含 post 专属内部测试文件）。两二进制 `-test.list='.*'` 排序后 **262 项零 diff**，基准函数与夹具源码逐字相同。固定 `-test.benchtime=Nx` 跳过校准、`-test.count=5`（每格 5 样本）、共 **26 格 130 行**矩阵 + 6 代表格 × 3 交错轮 = **18** 次 `/usr/bin/time -l` 进程记录。
- **对称单 victim 故障注入**：仅延迟绑定参数含 `victimID` 且命中 legacy 调度器独有探针 SQL（`HasPendingSessionCompactionControl` 全仓无 actor 调用方）或新探针 `/*schedule-elig*/` 前缀的只读查询——前后两侧都是「每次 victim 资格评估恰好延迟 1 条 SQL、actor 查询零延迟」；中断组仅延迟 `DescendantSessionIDs` 的 `WITH RECURSIVE tree(id, depth)`。注意 `beforeQuery` 在池连接检出后执行，延迟期间占用 `s.Read` 4 个连接之一（与真实慢查询物理效应一致）。
- **为何完成延迟格最大取 `3s`（`0/50/200ms/1s/3s`）+ 单独真实 5s 超时测试**：legacy `hasRunnable` 与新 `runScheduleCheck` 都带 **5s 查询 context 超时**（`stopDescendantTimeout` 也为 5s），注入恰好 `5.0s` 的 sleep 与 `5s` ctx 截止同刻竞态（真正 ≥5s 的卡查询本就应被 ctx 取消，而非等它完成；首跑 after `delay=5s` 正是撞在这个精确边界超时上失败）。故完成延迟矩阵封顶 `3s`（不修改生产 5s 超时预算），另用跨版本 `TestSchedulerFiveSecondStoreStallRecoversAfterTimeout` 让探针 hook 一直等到真实 5s `ctx.Done()` 触发，专门验证 ≥5s 卡死下的无关会话不受影响、探针被 ctx 真取消、不热重试、故障后一次显式 wake 干净恢复（基线红、修复后绿）。
- **指标口径**：无关 `wake→active` = `execution.started.CreatedMs − Wake 发起 wall ms`（只统计无关会话，不混入 victim）；`done→successor` = 后继执行 `started.CreatedMs − 前一轮 succeeded.CreatedMs`（同一 DB 时钟，第二个 prompt 只在第一个 `execution.succeeded` 落盘后投递，保证是独立后继 execution）；`Interrupt cancel delivery` = 调 `Interrupt` 到目标 provider stream 观测到 `ctx.Done()`；`ack` = 到 `Interrupt` 返回；`stop→terminal` = 到观测到目标 `execution.interrupted`；`ack→terminal` 为**有符号值**（负值表示 actor 终态事件先于 ack 完成空闲 claim 释放落盘）。基准内置硬非空洞断言：每会话 provider 调用次数精确等于预期、延迟格延迟命中数非零/零延迟格零命中、每轮树含恰好 3 个真实子会话，另配 `make check` 下 `-race` 运行的夹具契约测试。

#### 基线红绿行为矩阵（-race 二进制）

全部本地实跑（`-race` 预编译测试二进制，`GORACE=atexit_sleep_ms=0`、`GODEBUG=goindex=0`）。

**跨版本队头阻塞与恢复契约（前 vs 后）**：

- **基线（`/tmp/p2-1-before.test`：干净 `git archive HEAD` = `3e1131f` 导出目录 + 完全相同共享测试文件编译，生产代码零改动）在三个不同机制上精确红在目标断言**：
  - `TestSchedulerEligibilitySQLDoesNotBlockUnrelatedSessions`：*unrelated sessions were blocked behind one session's in-flight eligibility SQL on the scheduler*（窗口 `1.5s` 严格小于 legacy `hasRunnable` 的 5s SQL 超时，victim 探针仍卡闸门）。
  - `TestInterruptCancelsTargetBeforeDescendantTreeSQL`：*target execution cancel was not delivered while descendant tree SQL was still blocked*（`2s` 窗口内 `DescendantSessionIDs` 仍卡闸门）。
  - `TestSchedulerFiveSecondStoreStallRecoversAfterTimeout`：*unrelated sessions blocked during one victim's 5s store stall*（`3s` 窗口内 victim 探针仍卡到真实 5s `ctx.Done()` 才释放）。
  - 5 个跨版本契约/夹具测试在基线 `-test.count=5` 下全绿：**25/25** 顶层 `PASS` + **10/10** 子测试 `PASS`，0 失败、0 race。
- **修复后最终二进制（`/tmp/p2-1-after.test`）**：
  - `-test.list='.*'` 排序与基线**零 diff（262 项完全一致）**。
  - 同 8 个共享测试在修复后 `-race` 二进制上 `-test.count=3`：**24/24** 顶层 `PASS`（子测试全过），0 失败、0 race——基线 3 个红测全部转绿。

**验证过程中抓到并修复的问题（如实记录，不靠盲目重跑掩盖）**：

1. **首轮全量 `make check` 在分片并行高负载下抓出一个真实调度状态机 bug（我们修复代码的并发窗口，非基线既有问题）**：初版 `loop` 在 `dispatch` 发出探针 1 时就 `delete(recovering, sid)`，此时探针 SQL 还在飞、actor 尚未写进 `r.active`；此时到达的普通 `Wake` 使 `gen` 递增并触发陈旧结果重排，但 `recovering` 已被提前消费，重排探针带着 `recovery=false` 把 `resumeCmd` 降级成了普通非恢复准入（分片 0 中 `TestRecoverResumesClaimedTurnWithPromptAndPriorWork` 报 `restart=0`）。修法：`recovering` 粘性保留到 untracked idle 迁移才清除（`clearIdleMaps` 统一删 `stateMap`/`gen`/`lastWS`/`recovering`，只在 `gen` 匹配结果、`r.Active` 跳过或停机时触发；完成侧重排保留 `recovering`）。证据链：
   - 新增确定性回归测试 `TestSchedulerResumeIntentSurvivesMidProbeWake` 在未修代码上 **3/3 失败**且失败文案精确为 *"recovery execution did not start after stale probe requeue (resume intent lost?)"*（`/tmp/p2-1-resume-race-before-fix.log`），修复后 `-race -count=30` **30/30 全过**，`TestRecoverResumesClaimedTurnWithPromptAndPriorWork` `-race -count=15` **15/15 全过**。
   - 把「dispatch 时提前删 `recovering`」固化为变异 **M9** 重新注入最终代码，被该测试精确杀死（见下方 9 变异表）。
2. **首轮 `make check` 同时暴露 P2-2 `TestToolSchedulingIntervalBarriersParallelOverlapAndHookGuard` 磁盘文件里仍是 `time.Sleep(8ms)`**（此前的加固说明称已改闸门版但文件未落盘；高负载下 B goroutine 未在 8ms 内进入 `Run` 导致 8ms sleep 区间不相交，分片 0 报 `parallel group 0 A and B did NOT overlap`）。这次真正落盘为**每对并行簇独立关闭的 release 闸门 + `entered` 握手 + 原子在飞计数器 + hook 首调用持续停靠期间的第二调用禁入窗口**（原全部断言保留并加强：跨组零交织同时由区间相交计数 `==0` 与入口在飞计数 `==0` 双重断言；hook 串行同时由禁入窗口与全程 `maxInRun==1` 断言）。`-race -count=50` **50/50 全过**（`ok ... 91.370s`），并在 `tool_schedule.go` 上做**双向 `-overlay` 变异验证**：hook 检查改 `return true`（过度并行）被 hook 窗口杀死、强制 `parallel=false`（过度串行丢只读并行）被 group0 同时进入握手超时杀死。

**最终代码上的 post 专属与全包 `-race`**：

- 6 个 post 专属内部测试（真值表、worker 饱和合并、Shutdown 等探针退出 happens-before、`InterruptTree` 后代与无关隔离、200 并发 wake 同会话单探针、mid-probe wake 恢复意图不丢）`-race -count=20 -parallel=6` 共 **120 次执行全过**（`ok ... 31.845s`）。
- 最终代码全包 `-race`：`ok  	github.com/ijkzen/artemis/internal/agent	148.163s`、`ok  	github.com/ijkzen/artemis/internal/daemon	94.785s`、`ok  	github.com/ijkzen/artemis/sdk/server	48.704s` 全绿；`internal/state` 全包 `-race` 也早先通过且此后 `state` 生产零改动（`ok ... 95.699s`，含 `ReadScheduleEligibility` 逐字段 legacy 等价、SchemaVersion 34/35 门禁、`EXPLAIN QUERY PLAN` 索引验证）。下方 `make check` 再对全仓全分片把关。

#### 正式基准对照表

#### 既有 `BenchmarkRuntimeScheduling`（基准源码逐字不变；每格固定 `b.N`；5 样本中位数）

| cell | b.N | admit→started p50 ms（前→后） | admit→started p95 ms（前→后） | submit p95 ms（前→后） | execs/s（前→后） |
|---|---:|---:|---:|---:|---:|
| `fanout/sessions=1/telemetry=off` | 3 | 0.000 → 0.000 | 0.000 → 0.000 | 0.305 → 0.394 | 624.5 → 627.5 |
| `fanout/sessions=1/telemetry=on` | 3 | 0.000 → 0.000 | 0.000 → 0.000 | 0.306 → 0.337 | 635.2 → 607.3 |
| `fanout/sessions=128/telemetry=off` | 3 | 59.000 → 37.000 | 87.000 → 44.000 | 25.960 → 25.810 | 667.1 → 790.7 |
| `fanout/sessions=128/telemetry=on` | 3 | 59.000 → 38.000 | 88.000 → 44.000 | 25.700 → 25.960 | 664.5 → 784.9 |
| `fanout/sessions=32/telemetry=off` | 3 | 13.000 → 10.000 | 22.000 → 13.000 | 7.668 → 7.742 | 677.8 → 765.4 |
| `fanout/sessions=32/telemetry=on` | 3 | 13.000 → 10.000 | 22.000 → 13.000 | 7.844 → 7.824 | 671.0 → 747.7 |
| `fanout/sessions=8/telemetry=off` | 3 | 2.000 → 2.000 | 7.000 → 7.000 | 2.723 → 2.886 | 567.6 → 599.7 |
| `fanout/sessions=8/telemetry=on` | 3 | 2.000 → 3.000 | 6.000 → 6.000 | 2.644 → 2.686 | 581.3 → 608.9 |
| `store-fault/sessions=8/delay=0s` | 3 | 2.000 → 3.000 | 6.000 → 7.000 | 2.620 → 3.086 | 567.9 → 586.4 |
| `store-fault/sessions=8/delay=20ms` | 3 | 353.000 → 306.000 | 502.000 → 530.000 | 527.600 → 530.600 | 8.1 → 7.8 |
| `store-fault/sessions=8/delay=5ms` | 3 | 105.000 → 89.000 | 147.000 → 153.000 | 153.200 → 154.700 | 28.0 → 26.9 |
| `wake-storm/sessions=8/off` | 3 | 2.000 → 3.000 | 6.000 → 6.000 | 2.658 → 2.708 | 585.0 → 594.0 |
| `wake-storm/sessions=8/storm` | 3 | 2.000 → 3.000 | 7.000 → 7.000 | 2.778 → 3.067 | 582.4 → 560.8 |

#### `BenchmarkRuntimeSchedulingIsolation/victim-elig`（仅慢 victim 会话的资格探针延迟；无关会话延迟单列，不混入 victim）

| cell | b.N | 无关 wake→active p50 ms（前→后） | 无关 wake→active p95 ms（前→后） | 无关 done→successor p50 ms（前→后） | 无关 done→successor p95 ms（前→后） | 轮墙钟 p50 ms（前→后） | 延迟探针命中/轮（前→后） |
|---|---:|---:|---:|---:|---:|---:|---:|
| `victim-elig/sessions=32/delay=1s` | 2 | 1024.000 → 7.000 | 1040.000 → 11.000 | 1020.000 → 12.000 | 1036.000 → 14.000 | 2110.0 → 1007.0 | 2.00 → 2.00 |
| `victim-elig/sessions=32/delay=200ms` | 3 | 215.000 → 7.000 | 227.000 → 12.000 | 209.000 → 13.000 | 220.000 → 15.000 | 491.9 → 396.3 | 2.00 → 2.00 |
| `victim-elig/sessions=32/delay=50ms` | 3 | 64.000 → 6.000 | 75.000 → 10.000 | 57.000 → 13.000 | 69.000 → 15.000 | 186.3 → 96.4 | 2.00 → 2.00 |
| `victim-elig/sessions=8/delay=0ms` | 3 | 2.000 → 2.000 | 5.000 → 4.000 | 3.000 → 2.000 | 4.000 → 5.000 | 25.2 → 24.1 | 0.00 → 0.00 |
| `victim-elig/sessions=8/delay=1s` | 2 | 1007.000 → 3.000 | 1012.000 → 4.000 | 1002.000 → 3.000 | 1010.000 → 5.000 | 2040.0 → 1007.0 | 2.00 → 2.00 |
| `victim-elig/sessions=8/delay=200ms` | 3 | 205.000 → 3.000 | 209.000 → 4.000 | 6.000 → 3.000 | 205.000 → 4.000 | 425.1 → 401.8 | 2.00 → 2.00 |
| `victim-elig/sessions=8/delay=3s` | 1 | 3008.000 → 3.000 | 3011.000 → 3.000 | 3003.000 → 3.000 | 3009.000 → 4.000 | 6043.0 → 3007.0 | 2.00 → 2.00 |
| `victim-elig/sessions=8/delay=50ms` | 3 | 54.000 → 2.000 | 56.000 → 4.000 | 4.000 → 3.000 | 56.000 → 4.000 | 123.7 → 102.9 | 2.00 → 2.00 |

#### `BenchmarkRuntimeSchedulingIsolation/interrupt-tree`（后代树 SQL 延迟；1 活跃子会话 + 2 空闲子会话，target 运行中）

| cell | b.N | 目标取消送达 p50/p95 ms（前→后） | Interrupt ack p50/p95 ms（前→后） | 停止→终态 p50 ms（前→后） | ack→终态 p50 ms（前→后，有符号） | 无关唤醒→active p95 ms（前→后） | 树查询延迟/次（前→后） |
|---|---:|---:|---:|---:|---:|---:|---:|
| `interrupt-tree/children=3/delay=0ms` | 5 | 0.403/0.444 → 0.030/0.036 | 0.43/0.69 → 0.67/0.82 | 1.32 → 0.66 | 0.86 → -0.03 | 0.305 → 0.697 | 0.00 → 0.00 |
| `interrupt-tree/children=3/delay=1s` | 3 | 1004.000/1004.000 → 0.042/0.054 | 1004.00/1004.00 → 1004.00/1004.00 | 1007.00 → 1.16 | 3.60 → -1003.00 | 0.558 → 0.722 | 1.00 → 1.00 |
| `interrupt-tree/children=3/delay=200ms` | 5 | 203.300/203.700 → 0.037/0.047 | 203.40/203.90 → 203.70/204.00 | 207.10 → 1.25 | 3.45 → -202.50 | 0.770 → 1.044 | 1.00 → 1.00 |
| `interrupt-tree/children=3/delay=3s` | 1 | 3003.000/3003.000 → 0.037/0.037 | 3004.00/3004.00 → 3003.00/3003.00 | 3008.00 → 0.84 | 4.24 → -3003.00 | 0.360 → 0.532 | 1.00 → 1.00 |
| `interrupt-tree/children=3/delay=50ms` | 5 | 52.910/53.650 → 0.033/0.053 | 52.94/54.18 → 52.83/53.35 | 54.54 → 0.94 | 1.47 → -51.96 | 0.478 → 0.888 | 1.00 → 1.00 |

#### `/usr/bin/time -l` 进程级 CPU 与峰值 RSS（每格 3 次交错进程运行，中位数）

| group | b.N | real s（前→后） | 总 CPU s（user+sys，前→后） | 峰值 RSS MiB（前→后） |
|---|---:|---:|---:|---:|
| `legacy_fanout32` | 3 | 0.230 → 0.220 | 0.590 → 0.520 | 34.5 → 34.3 |
| `legacy_fault5ms` | 3 | 1.360 → 1.390 | 0.560 → 0.570 | 29.6 → 29.6 |
| `legacy_fault20ms` | 3 | 4.460 → 4.530 | 0.860 → 0.800 | 29.4 → 29.8 |
| `iso_elig8_200ms` | 3 | 1.850 → 1.320 | 0.660 → 0.420 | 31.4 → 31.3 |
| `iso_elig32_200ms` | 2 | 1.610 → 0.920 | 1.440 → 0.720 | 34.1 → 34.4 |
| `iso_interrupt200ms` | 3 | 1.140 → 1.750 | 0.180 → 0.200 | 26.7 → 26.7 |

#### 变异验证与全量门禁

**Overlay 变异验证（Go `-overlay`，不改动工作树生产文件；先跑干净 `-race` 对照组 `exit=0` 全绿；每个变异体均编译通过且失败在指定测试的断言上、`0` 条 data race 报告，不靠编译失败或无关超时充数）**：

| 变异体 | `-overlay` 变异内容 | 杀伤测试 | 实测结果 |
|---|---|---|---|
| `M1-sync-probe-on-loop` | 将探针改为在 loop goroutine 内同步执行 SQL（退化回同步 loop） | `TestSchedulerEligibilitySQLDoesNotBlockUnrelatedSessions` | 杀死（`rc=1`，精确命中「无关会话被单会话资格 SQL 阻塞」断言；日志 `p2-1-mut-M1-sync-probe-on-loop.log`） |
| `M2-ignore-edit-locks` | `scheduleItemRunnable` 忽略 `Locks.Held` 对所有 pending item 直接判可跑 | `TestSchedulerEditLocksHoldAndReleaseDelivery` + `TestScheduleItemRunnablePrecedenceAndLockTable` | 杀死（`rc=1`，编辑锁用例与真值表失败；日志 `p2-1-mut-M2-ignore-edit-locks.log`） |
| `M3-recovery-no-special-case` | 删除 `recovery`（resumeCmd）走 `!InboxPaused` 的独立分支 | `TestScheduleItemRunnablePrecedenceAndLockTable` | 杀死（`rc=1`，恢复意图空队列续跑与 move 控制差异用例失败；日志 `p2-1-mut-M3-recovery-no-special-case.log`） |
| `M4-pause-before-control` | 把 `InboxPaused` 判断挪到 move/compaction 控制检查之前（破坏优先级） | `TestScheduleItemRunnablePrecedenceAndLockTable` | 杀死（`rc=1`，move/compaction 绕过 pause 用例失败；日志 `p2-1-mut-M4-pause-before-control.log`） |
| `M5-interrupt-cancel-after-tree-sql` | 删掉 `InterruptTree` 在 descendant SQL 之前的目标内存取消块（退回先查树再取消） | `TestInterruptCancelsTargetBeforeDescendantTreeSQL` | 杀死（`rc=1`，精确命中「descendant SQL 阻塞时目标取消未送达」断言；日志 `p2-1-mut-M5-interrupt-cancel-after-tree-sql.log`） |
| `M6-shutdown-skip-loopdone` | `Shutdown` 跳过 `<-r.loopDone` 等待 | `TestShutdownWaitsForInFlightProbeExitBeforeReturning` | 杀死（`rc=1`，精确命中「探针未退出 Shutdown 即返回」断言；日志 `p2-1-mut-M6-shutdown-skip-loopdone.log`） |
| `M7-no-queued-coalescing` | 删掉 `enqueue` 的 `schedQueued` 去重早退（重复入队） | `TestSchedulerCoalescesWakesWhileWorkersSaturated` | 杀死（`rc=1`，合并探针计数/单 actor 断言失败；日志 `p2-1-mut-M7-no-queued-coalescing.log`） |
| `M8-allow-concurrent-same-session-probe` | 把 `stateMap` 的 `schedProbing` 分支标签改成不匹配值使其落入 default（允许同会话并发第二个探针） | `TestSchedulerSingleSessionAtMostOneProbeDuringStorm` | 杀死（`rc=1`，victim 在首探针仍卡闸门时探针数 >1 或发生重叠断言失败；日志 `p2-1-mut-M8-allow-concurrent-same-session-probe.log`） |
| `M9-premature-recovering-delete-at-dispatch` | 在探针 dispatch 时提前 `delete(recovering, sid)`（精确复现 `make check` 首轮暴露的真 bug） | `TestSchedulerResumeIntentSurvivesMidProbeWake` | 杀死（`rc=1`，精确命中「stale probe 重排后恢复执行未启动（resume 意图丢失）」断言；日志 `p2-1-mut-M9-premature-recovering-delete-at-dispatch.log`） |

**门禁与跨平台检查实跑结果**：

- 聚焦 `golangci-lint@v2.15.0`（与 Makefile 同版本）覆盖 `internal/agent`/`internal/state`/`internal/daemon`：**`0 issues.`**（`focused_lint_rc=0`，日志 `/tmp/p2-1-lint.log`）。
- `make licenses`：**`licenses_exit=0`**（`go.mod`/`go.sum`/`scripts/license-allowlist.txt` 零改动、零新增第三方模块）。
- `make check-cross`：**`check_cross_exit=0`**（darwin/linux/windows 三目标 vet + 测试交叉编译全过，日志 `/tmp/p2-1-check-cross.log`）。
- 默认 `make bench` 正则冒烟（不覆盖 `BENCH` 正则，仅缩 `BENCHTIME=3x`）：`make bench BENCHTIME=3x BENCH_COUNT=1 BENCH_PKG=./internal/agent` → **`make_bench_smoke_rc=0 lines=151 fail_lines=0`**（P2-2 后 138 行 + `BenchmarkRuntimeSchedulingIsolation` 新增 13 格 = **151 行**；默认未锚定 `RuntimeScheduling` 分支自动纳入新套件，同时 26 格调度相关基准在默认正则下全部实跑通过；日志 `/tmp/p2-1-make-bench-smoke.log`）。
- 全量 `make check`（启动时 CPU busy 15.20% < 30%，日志 `/tmp/artemis-p3-3-make-check.log`）：**`make_check_exit=0`**，`--- FAIL`/`^FAIL` 行数 **0**，全仓 lint **`0 issues.`**，`snapshot-check`/`gen-check`/`fmt-check`/`test-i18n`/`designlint`/`build`/vet 全过；测试分组全部 `ok`：
  - `ok   __internal_ui (11s)`
  - `ok   __internal_mobileui (11s)`
  - `ok   __internal_daemon (69s)`
  - `ok   __internal_state (69s)`
  - `ok   __sdk_server (69s)`
  - `ok   __internal_agent (108s)`
  - `ok   rest (104s)`
- 完成时间（本地）：`2026-12-29T17:47:22`。
- **零 wire/schema/配置变更核验**：未改 `api/openapi.yaml`、`protocol/`、`internal/state/migrations/` 或 `internal/config` 键（纯 runtime 调度与 `state` 只读查询方法新增）；`go.mod`/`go.sum` 零改动。P2-3 targeted Stop（`expectedExecutionId`）不在本子项范围，仍按 Phase 0 夹具待子项 4 处理。（注：P2-3 现已在子项 4 落地，见 §9.4 与 ADR-0039。）

### 9.4 子项 4：P2-3 targeted Stop（`expectedExecutionId`）

**规格与契约**：见 ADR-0039 与 `api/openapi.yaml`（`InterruptRequest`、`POST /api/v1/sessions/{id}/interrupt` 描述已写明三种结果与 202 语义；`make gen` 由 ogen v1.27.0 生成，`make gen-check` 通过）。参考对齐：ZCode `stopActiveForegroundExecution` 的 `stopped`/`idle`/`mismatch` 三态与 `guard.stopTargetChanged` noop ACK（`expectedForegroundExecutionId` 已定义时 `idle` 或 `mismatch` 都 noop）；Codex 定向先例 `interrupt_turn_if_no_pending_input` 在锁内核对 `turn_id` 后先回复再异步清理；Artemis 沿用 ADR-0038 的 cancel-dispatch / ack / terminal 分离与单次 descendant 树查询复用。SDK 遵循 ADR-0008（pre-1.0 可变但本次源码向后兼容：零选项仍走无 body legacy；`WithExpectedExecutionID` 显式传代际）。

**行为与 1000/1000 量化验收实测（全部本地 `-race`）**：

- **Phase 0 陈旧 Stop 翻转 + legacy 兼容**（`-race -count=3`，5 个 targeted/legacy 测试合计 **15/15 全绿**，整包 7.7s）：
  - 翻转后的 `TestDelayedTargetedInterruptForCompletedExecutionLeavesSuccessorRunning`：A 运行时创建带 `expectedExecutionId=A` 的 JSON POST，transport 闸门拖到 A `succeeded`、B running 后放行 → 响应 **202**，B 的 ID 不变且 `running`，SessionLog 里 `execution.interrupted` 事件数精确为 **0**，200ms 负窗口后仍 running，`models.Calls()==2`（只有 A 和 B）。
  - 未改名的 `TestLegacyHTTPInterruptWithoutExecutionGenerationStopsSuccessor`：现有 SDK 无 body `client.Interrupt(ctx, session.ID)` 经同一延迟门送达 → 202 且 B 仍按 legacy session-wide 语义变 `interrupted/user`。
- **额外 SDK/HTTP 契约测试**（同批 `-race -count=3` 全绿）：
  - `TestDelayedTargetedInterruptMatchingExecutionStopsOnlyA`：targeted 匹配在 A 仍运行时送达 → 202，A `interrupted/user`；A 的 item 退回 pending（`SessionSync.Inbox` 精确 1 个 pending）后经 `ResumeInbox` 续跑到新 execution `succeeded`；总模型调用精确 2 次（A 一次流 + 续跑一次），日志 `interrupted=1, succeeded=1`。
  - `TestTargetedInterruptWireValidationAndEmptyBodyLegacy`（真实 HTTP handler + bearer token）：缺必填 `{}`、未知字段、错 JSON 类型、坏 JSON、尾部多余 JSON 五种全部 **400**；`text/plain` 体经 Artemis 错误映射也是 **400 `invalid_body`**（与生成源码及实测一致，非 415）；未知 session **404**；以上请求执行后 A 全部保持 `running` 不受影响；wrong expected → **202 noop** A 仍 running；`Content-Type: application/json` + 空 body → **202 legacy** 把 A 停成 `interrupted/user`（同时覆盖 `clientkit` bodyless `postJSON(nil)` 路径——`clientkit` 全包 `-race` 通过含 body=="" 断言）。
  - `TestTargetedInterruptMismatchPreservesJobsAndMatchCancelsThem`（独立 `//go:build unix` 文件 `sdk/server/interrupt_target_unix_test.go`，`sleep 30` 后台任务）：turn 2 运行中 + 后台 job `running` 时发 `WithExpectedExecutionID("ex_stale_mismatch")` → 200ms 后 turn 2 仍 running、job 仍 `running`（noop 连 jobs 都不取消）；再发 `WithExpectedExecutionID(turn2.ID)` → turn 2 `interrupted/user` 且 `waitJobCompleted` 返回 `cancelled`。session 标题设非空排除 title 生成抢占 fake 脚本步进的测试竞态（测试编写期实锤过一次）。
- **运行时定向守卫与 1000/1000 压力测试**（`internal/agent/interrupt_expected_internal_test.go`）：
  - `TestInterruptExpectedMismatchThousandNoopsNeverStopB`：真实 A 跑成 `succeeded`（读 `LatestExecution` 取真 `execAID`）→ 后继 B 进入模型 hold → 连续 1000 次带 `execAID` 的 `InterruptExpected` 返回 `applied=false`（**1000/1000 不停 B**），1000 次合计 `benchSQLTap` 查询增量精确 **0 SQL**，B 的取消信号零触发且 durable 行仍 running；随后对照 legacy `Interrupt` 立即取消 B。`-race` 单次约 1.0–1.7s，`-count=5` 全过。
  - `TestInterruptExpectedMatchThousandStopsOnlyTargetA`：一个无关会话 U 全程保持模型 hold 运行，循环 1000 轮每轮起真实运行 A（独立会话防「被停 item 退回 pending」撑满 100 条收件箱上限——首轮实测 iter 100 触发默认 inbox limit 后改为此隔离方式）→ 读内存 `execID` 断言非空后发 match → **1000/1000** 取消目标 A（`holdA.cancelled` 全部收到）且 U 取消信号 **0/1000**（循环后 U 仍 active）；最后对照 legacy 停 U。`-race -count=5` 全过（每轮实测稳定在 30.8–31.0s，与分片内其他并行测试重叠执行）。
  - `TestInterruptExpectedMismatchAndIdleNoopArePureMemoryZeroSQL`：running mismatch 与「idle 但留有 durable claim」两种场景都精确 **0 SQL**；后者 claim 在 targeted noop 后仍在（`ExecutionClaim` 存在），而对照 legacy 无 body Interrupt 会释放该 claim（`ErrNotFound`）——反证测试非空洞且 legacy 清理语义未破坏。
  - `TestTargetedInterruptMatchNeverCancelsSuccessorDuringTreeWalk`：`DescendantSessionIDs` 卡测试闸门期间目标 A 已取消并完成 interrupted、后继 B 在同 session 启动并进入模型流后才放行树查询 → `InterruptExpected` 返回 `applied=true` 但 **B 不被取消、活跃 ID 仍是 B**，对照 legacy 能停 B（直接钉死报告要求的「父代际变化后不误停新子树」）。
  - `TestTargetedInterruptMatchSkipsDescendantActorStartedAfterCutoff`：真实子会话在 cutoff 时 idle，树 SQL 仍卡闸门期间于 cutoff 后在子会话上新起 actor → 该 post-cutoff 子执行不被取消且不在返回的 `treeIDs` 里；对照显式 `Interrupt` 子会话能停它。`-race -count=5` 全过。
- **跨平台与测试包兼容**：`sdk`（`1.407s`）、`sdk/server`（`44.359s`）、`internal/clientkit`（`5.107s`）三包全量 `-race` 全绿；`make check-cross` `exit=0`（含 windows/amd64 cross vet——首轮 windows cross-vet 抓到含 `sleep 30` Unix shell 的 jobs 测试引用了 `//go:build unix` 的 `job_test.go` helper，已把该测试单独移入 `interrupt_target_unix_test.go` 并复验通过）；默认 `make bench` 冒烟新增 `TargetedStop` 3 格后 **154 行、0 失败**（见下方门禁段）。

#### Overlay 变异矩阵

先跑 3 组干净 `-race` 对照：**3/3 全绿 `exit=0`**（agent mismatch 组、agent 归属守卫组、sdk jobs/noop 组）。下表 5 个致命变异全部**编译通过**（无 `[build failed]`、无未用变量错误）且只失败在指定测试的断言上、**0** 条 `DATA RACE`：

| 变异 | `-overlay` 变异内容 | 实测失败测试 | rc |
|---|---|---|---:|
| `PM1-ignore-expected-id` | Step 1 匹配条件忽略 expectedExecutionId（凡有活跃执行即视为匹配） | `TestInterruptExpectedMismatchAndIdleNoopArePureMemoryZeroSQL`、`TestInterruptExpectedMismatchThousandNoopsNeverStopB` | 1 |
| `PM2-daemon-cancels-jobs-on-noop` | daemon 在 targeted noop（applied=false）时也取消会话后台 jobs | `TestTargetedInterruptMismatchPreservesJobsAndMatchCancelsThem` | 1 |
| `PM3-composite-root-and-cutoff-bypass` | 复合绕过 Step 3 根会话排除与 startedAt<=cutoff 两层守卫（重扫根会话且不滤 cutoff） | `TestTargetedInterruptMatchNeverCancelsSuccessorDuringTreeWalk` | 1 |
| `PM4-descendant-cutoff-disabled` | 单独禁用 startedAt<=cutoff 过滤（让 cutoff 后新起的后代执行也被取消） | `TestTargetedInterruptMatchSkipsDescendantActorStartedAfterCutoff` | 1 |
| `PM5-never-publish-execid` | execute 从不把 durable execution ID 发布到 activeExecution（内存代际不可知） | `TestTargetedInterruptMatchNeverCancelsSuccessorDuringTreeWalk` | 1 |

**如实记录的冗余探针（预期存活，实测确认存活）**：只单独删除 Step 3 里的防御行 `if id == sessionID { continue }`（`PM6-only-skip-survived`，实测 `rc=0`、归属测试仍全绿）——我们如实报告这个结果而不藏。原因是：Step 3 循环本来就只遍历 `DescendantSessionIDs` 的结果（其 SQL 只查 `WHERE parent_id = ?`，结果里不含根会话），且独立的 `startedAt <= cutoff` 过滤层在复合注入中也仍会拦截后继 B；所以单独这一行是纯纵深冗余，不是唯一承重墙。它的复合删除（`PM3`，同时把根会话塞进循环并去掉 cutoff 过滤）**已被** `TestTargetedInterruptMatchNeverCancelsSuccessorDuringTreeWalk` **杀死**。其余 5 个非冗余承重守卫均有各自的独立单点变异被杀证据。


#### `BenchmarkRuntimeTargetedStop` 延迟实测

方法：非 `-race` 预编译二进制（`CGO_ENABLED=0`、`go test -buildvcs=false -c`，SHA-256 记录在 `/tmp/p2-3-bench-summary.log`），固定 `-test.benchtime`（`stop/*` 为 `50x`，`mismatch/noop` 为 `2000x`，跳过校准）、`-test.count=5`（每格 5 样本，行数、`b.N`、零 `FAIL` 行、`noop` 格 `sql_queries_per_call == 0` 全部硬断言）。`stop/legacy` 与 `stop/targeted-match` 共享完全相同的计时器外准备/清理夹具。`mismatch/noop` 在一个被 hold 的运行中后继 B 上连续测 2000 次陈旧 targeted Stop。`ack→terminal` 为 `Interrupt`/`InterruptExpected` 返回到预挂订阅读到 `execution.interrupted` 的有符号单调时间。

| cell | b.N | ack ns/op（noop 为均值） | ack p50/p95 ms | ack→terminal p50/p95 ms（有符号） | call→terminal p50/p95 ms | 吞吐（ops/s） | B/op | SQL/次 |
|---|---:|---|---|---|---|---|---:|---:|
| `stop/legacy` | 50 | 386551 | 0.0295/0.0644 | 0.3048/0.6490 | 0.3397/0.6822 | 2587 | 83764 | — |
| `stop/targeted-match` | 50 | 394799 | 0.0294/0.0493 | 0.3186/0.5978 | 0.3527/0.6213 | 2533 | 84340 | — |
| `mismatch/noop` | 2000 | 56.7 ns/次（亚时钟滴答均值） | —（低于时钟刻度） | — | — | 17.63M 次/s | 0 | 0 |

解读：targeted match 相比 legacy **没有引入新的停止卡顿**（`stop_ack→terminal` 即 `ack→terminal` p50 约 0.32ms、p95 约 0.60ms，优于或与 legacy 的 0.30/0.65ms 同水平；p95 ack 0.049ms 还略低于 legacy 0.064ms；吞吐 ~2533 vs ~2587 stops/s 在几个百分点运行波动内）。陈旧 mismatch noop 平均 **~57 ns/次**、**0 B/op 零分配**、**0 SQL**（~1760 万次/s），防误停完全没有把 Stop 变成新的慢路径。表中 `ns/op` 列对 `stop/*` 为整个 `measure` 计时均值（含订阅等待终态事件），noop 行为 2000 次调用的均值；noop 单次耗时低于本机 monotonic 时钟刻度（~42ns），故 `ms` p50 四舍五入为 0 展示为亚刻度说明，以 `ns/op` 均值与吞吐表达精确量级。

#### 门禁与全量检查

**门禁与全量检查实跑结果**：

- 测试加固补充（如实记录）：P2-2 的 `TestToolSchedulingInterruptBehindBarrierSuppressesQueuedBodies` 原先在收到 barrier `bEntered` 后就假设 3 条 `tool.called` 都已落盘并立即 Interrupt；而 `tools.go` 的 `start` 循环逐个持久化 `tool.called` 且每轮开头检查 `t.ctx.Err()`（ctx 取消即停止接收后续 slot，符合设计），满载下中断抢在第 3 条写入前导致 `called=2`（但已接收的 2 个 slot 仍各恰好 1 个终态、`qRan==0`、`endedCount==1`）。加固为 interrupt 前用预挂订阅事件驱动等齐 3 条持久 `tool.called` 并复查屏障仍持有（`qRan==0`）后再发 Interrupt；原全部断言一字未弱（`called==3`、`endedCount==1`、每槽恰好 1 终态、无 `outcome_unknown`、`qRan==0`）。加固后 `-race -count=30` **30/30 全过**，且组前驱等待旁路 `-overlay` 变异被精确杀死（实测失败于 `queued tools ran behind barrier before interrupt: qRan=2`）。

- 聚焦 `golangci-lint@v2.15.0`（`internal/agent`/`internal/daemon`/`sdk`）与全量 `make check` lint：**`0 issues.`**（`focused_lint_rc=0`，日志 `/tmp/p2-3-lint.log`）。
- `make licenses`：**`licenses_exit=0`**（零新增第三方模块，`go.mod`/`go.sum`/allowlist 零改动）；`make gen-check`：**`gen_check_exit=0`**（ogen 生成文件无手改漂移，`make gen` 只改动 interrupt 相关的 `protocol/oas_*.go`）；`make check-cross`：**`check_cross_exit=0`**（darwin/linux/windows vet + 测试交叉编译全过；含 Unix shell `sleep 30` 的 jobs 测试带 `//go:build unix` 独立在 `interrupt_target_unix_test.go`）。注意 P2-3 **有** OpenAPI 与 `protocol/oas_*.go` 生成代码改动（这是本子项需求本身），但零 migration、`internal/config` 键或 `go.mod` 改动。
- `sdk`、`sdk/server`、`internal/clientkit` 全量 `-race`（验证变参 `Interrupt` 与 bodyless `postJSON(nil)` 向后兼容）：**`sdk_clientkit_race_exit=0`**（`sdk 1.407s`、`sdk/server 44.359s`、`clientkit 5.107s`，日志 `/tmp/p2-3-sdk-clientkit-race.log`）。
- 默认 `make bench` 正则冒烟（未覆盖默认 `BENCH` 字符串本身，只改 Makefile `BENCH` 默认变量加入 `|TargetedStop`；冒烟调用不覆盖 `BENCH`）：`make bench BENCHTIME=3x BENCH_COUNT=1 BENCH_PKG=./internal/agent` → **`make_bench_smoke_rc=0 lines=154 fail_lines=0`**（151 + `BenchmarkRuntimeTargetedStop` 3 格 = **154 行**；日志 `/tmp/p2-3-make-bench-smoke.log`）。
- 全量 `make check`（启动时 CPU busy 24.78% < 30%，日志 `/tmp/artemis-p3-4-make-check.log`）：**`make_check_exit=0`**，`--- FAIL`/`^FAIL` 行数 **0**，全仓 lint **`0 issues.`**，`snapshot-check`/`gen-check`/`fmt-check`/`test-i18n`/`designlint`/`build`/vet 全过；测试分组全部 `ok`：
  - `ok   __internal_ui (15s)`
  - `ok   __internal_mobileui (15s)`
  - `ok   __internal_daemon (15s)`
  - `ok   __internal_state (15s)`
  - `ok   __sdk_server (19s)`
  - `ok   __internal_agent (107s)`
  - `ok   rest (103s)`
- 完成时间（本地）：`2026-12-29T18:33:09`。`git status` 脚本核验零 `internal/ui`/`mobileui`/`clientcore`/`clientkit` 改动、零 migration/config/go.mod 改动。

### 9.5 Phase 3 总体收尾与边界（用户拍板范围全部落地）

**完成范围与后续修正**：最初拍板 Phase 3 范围为「报告三项 + 扩展 P2-1 + 扩展 P2-3」（**不含 P2-4**），四项分别提交为 `8f28d4f`、`3e1131f`、`8721e25`、`8edfe0f`（均未 push）。随后用户复核子项 1 提出三点质疑并逐项拍板：**预算表整个删除、`executionsProvider` 限流整个拆掉恢复不限并发、删除 6 个非 OpenCode `limits` 设置键并参考 OpenCode V2 重写 jobs/shell 生命周期**（ADR-0040，在本节之后追加一笔修正提交，不改写已有历史）。下表保留四项原始提交记录，子项 1 的现行有效内容以 ADR-0040 与 §9.6 为准。

| 子项 | 对应报告/扩展项 | 本地 `main` 提交 | ADR | 核心交付与代表性实测 |
|---|---|---|---|---|
| 子项 1（**已被 ADR-0040 取代**，仅原提交记录） | 原 P1-4 + 预算（原限流/预算/6 键接线已撤回） | `8f28d4f`（修正提交见 §9.6） | ADR-0036（已被 ADR-0040 supersede） | `executionsProvider` 定为按 provider 严格委派物理 attempt 槽（默认 4，项目只降不升且 `>=1` 修复下限绕过），交互根 observer 首发直发计在飞，429 Retry-After 共享冷却（配额耗尽不冻桶），槽位在工具/退避释放；jobs 前台进程入包络；automation 默认 15M token/30m、headless 15M token 树预算超限 `failed(budget_exceeded)`，交互树默认无界保留 |
| 子项 2 | P2-2 工具安全元数据/cap/屏障 | `3e1131f` | ADR-0037 | 16 内建 `SafetyProvider`（5 并行 11 屏障）+ MCP hint 推导（权限 `AskByDefault` 不放宽、P1-3 恢复范围不扩大、hook 保守串行）；流式增量分组 + 组完成链，`ToolMaxConcurrency` 默认 10（`<0` 旧并发）；真实 `write→read` 陈旧验证率 `off` 中位 12.5%/16.7% → `on` 全样本 0.000，跨类交织 0；§4.2 八矩阵套件全部落地 |
| 子项 3 | P2-1 调度器 SQLite 队头阻塞 | `8721e25` | ADR-0038 | `loop` 零 SQL（`scheduler.go`），三态 `stateMap` 保证同会话至多 1 探针 SQL 在飞、全局至多 4 按需 goroutine，`gen` 陈旧完成侧重排 1 次且 `recovering` 粘性至 idle 才清理（修复首轮 `make check` 抓出的恢复意图降级 bug）；`ReadScheduleEligibility` 单 SQL 往返；`Shutdown` 等 `loopDone`；`InterruptTree` 目标先内存取消后查树、HTTP 复用树结果去掉二次树查询。3s victim 探针延迟下无关 `wake→active` p50 3008ms→3ms；目标取消送达 200ms/1s/3s 下 `~D`→0.037–0.042ms |
| 子项 4 | P2-3 targeted Stop | 本子项（见 git log 当前 `main`） | ADR-0039 | OpenAPI `InterruptRequest` + `make gen`、SDK 变参 `WithExpectedExecutionID`、`InterruptExpected` 原子代际匹配与零 SQL noop、Step 3 不碰根且 `startedAt<=cutoff` 过滤；翻转 Phase 0 陈旧夹具、legacy 测试原样全绿；mismatch `1000/1000` 不停 B 且 0 SQL，match `1000/1000` 只停目标；targeted match `ack→terminal` p50 ~0.32ms、noop 平均 ~57ns/次零分配 |

**Phase 3 之后仍未做或明确保留的边界（如实声明，不夸大覆盖）**：

1. **P2-4（崩溃恢复部分正文 checkpoint / 副作用不确定性重设计）**：用户本轮明确排除，未做；既有 P1-3 committed read-only 恢复与 P1-2 `outcome_unknown` 有界终态保持原样。
2. **Targeted Stop 的产品端采用边界**：本轮交付 wire/OpenAPI、server/runtime 与 SDK 可选参数；桌面/移动端 Stop 按钮和 `clientkit.Connection.Interrupt` 仍走无 body legacy session-wide Stop（用户确认的子项范围未含 UI 接线，后续若要把按钮切到 `expectedExecutionId` 只需让 `clientcore`/`clientkit` 传当前显示 execution ID）。HTTP 202 无响应体，所以 SDK `Interrupt` 返回 `error` 而不直接返回「已停/未停」布尔；需要精确区分的调用方读该执行 ID 的 durable 终态事件。`jobs.Manager` 内存索引按 session 不按 execution 代际，match 窗口内同根会话全新后台 job 的极窄归属边界已在 ADR-0039 如实写明。
3. **资源治理与并发默认值的现行边界（按 ADR-0040 更新）**：所有模型请求（交互主会话、子代理、automation、`artemisd run`）均不按 provider 设并发上限（对齐 OpenCode V2 / Codex；也与 ZCode 的 CPU 推导起点 `D=10` 可自动涨至 `2D` 治理器不同——Artemis 这里无 provider 准入闸，429 仅走既有本地 `retryDelay`/`Retry-After` 退避）；automation 与 headless 无默认 token/cost/墙钟预算（`harness.maxSteps` 默认 0 不限保留）；后台 shell job 数量不限、前台转后台无容量拦截（对齐 OpenCode V2），PTY 固定上限 8/工作区、16/全局（`pty.ErrLimit` 保留），inbox 未消费条目固定上限 100；`limits` 仅 `subagentDepth`/`subagentFanOut` 两个键；`ToolMaxConcurrency` 仅 Go `agent.Options` 字段不进配置文件（默认 10、`<0` 关闭）；P2-1 的 `5s` 资格 SQL 超时预算保留，≥5s 慢查询被 ctx 取消。
4. **队头阻塞治理的目标边界**：P2-1 消除的是**单个慢会话把无关会话按 `延迟 × session 数` 串行放大**；若存储故障同时拖慢所有会话的 `inbox_items` 查询并占满 `s.Read` 的 4 个连接（报告既有 `store-fault` 全量注入格），瓶颈在连接池/存储本身而非 loop，吞吐基本持平，已如实报告。
5. **证据层级边界**：Phase 3 全部性能微基准均用可控 fake provider/合成负载测量 runtime 机制本身（与 Phase 1/2 口径一致），未做真实模型任务通过率 A/B，也不拿微基准替代真实任务质量结论。所有 Phase 3 提交均留在本地 `main`，push 时机由用户决定。

### 9.6 子项 1 复核修正：删除预算表、provider 限流与 6 个 `limits` 键，按 OpenCode V2 重写 jobs（ADR-0040）

**用户三条质疑与拍板过程（2026-12-29）**：用户对 `8f28d4f` 提出：① “同一个 Provider 同时最多发 4 个模型请求是从哪来的？是我决定过的吗？”；② “后台 Job 的限制为什么要去限制前台的 shell？看一下其他 Agent 怎么设计，这个容量限制不对”；③ “预算表什么时候让你加的？我没让你加过预算表，不要加预算表”。经源码、git 历史、本机会话数据库问答记录、真实配置文件与三家参考实现本地源码核查后，通过 `AskUserQuestion` 两轮确认：
- 第一轮选择：`executionsProvider` 限流 = **`整个拆掉，恢复不限并发（推荐）`**；shell/job = 自定义答复 **`参考Open Code V2重新编写。与此同时，把这个设置项删掉；Open Code V2也没设这个设置项啊，乱搞。`**；对 `limits.* >=1` 反问“这个设置页是管的什么东西？你写明白呀！”；提交方式 = **`在 main 上追加一笔修正提交（推荐）`**。
- 解释清楚 `limits.*` 不在任何 UI 设置页（桌面/移动零控件，设置页里的配置页 2026-12-26 已按用户决定删除）、不能走 `PATCH /config`、只存在于 `artemis.json(c)` 配置文件 `limits` 段和 `GET /config` 的 `values.limits` 回显、且用户真实全局 `artemis.jsonc`（4 个顶层键）与项目候选配置文件里**都没有 `limits`** 之后，第二轮确认：**删掉这 6 个非 OpenCode 键**（`executionsProvider`、`jobsSession`、`jobsGlobal`、`inbox`、`ptysWorkspace`、`ptysGlobal`），**同意按 OpenCode V2 重写 jobs 生命周期的完整规格**（预算按用户已明确的“不要加预算表”直接整个删除，不再二次询问）。
- 预算从未单独问过用户：会话数据库 `part` 表里的原始 `AskUserQuestion` 显示，用户选中的选项 label 是 `报告三项 + P2-1 + P2-3`，description 只写了“再加做 P2-3 targeted Stop：…”，label/description 本身都没出现“预算”或 `executionsProvider`；只有未选的第一个选项 description 展开了它们。报告 §P1-4 原文写的是“提供**可选的** step/token/cost/wall-clock budget”，§5 Phase 3 写的是“**可选 cap**”。ADR-0036 却把“可选”做成了默认硬上限，并违背了用户此前在 `docs/research/harness-improvement.md:250` 拍板的“`maxSteps` 默认 0 不限、token 到阈值软告警不秒杀”。

**参考实现一手源码对照（本地 checkout 实测）**：
- **OpenCode V2（`b020f10`）/ v1**：模型请求无 provider 级并发闸（仅按 sessionID 的 `SessionRunCoordinator` 每会话串行 + WebSocket transport 每会话 `Semaphore(1)`）。`Job`（`packages/core/src/job.ts`）是无界 `Map`（无 `list`，按 `isBackgrounded`/`blockingSessions`/`consumed` 管理统一任务）：`start` 零数量检查；`block` 返回 `finished` 时才 `consume`（`job.ts:347,363`），`consume`（`:185-197`）按首次消费顺序排到末尾，**只淘汰 `consumed && !job.info.notificationID`** 且超出 `COMPLETED_LIMIT = 25` 的历史；`completeBackground(notificationID)` 删 KV marker 并直接删 Map 里已完成项。`backgroundAll`（`:407-430`）无条件转换所有阻塞在该 session 上的运行中任务，`markBackground` 先持久化 marker 再唤醒。`Shell`（`shell.ts`）同样无创建上限，`EXITED_LIMIT=25` 只裁 `exitOrder` 里已退出项且**先 `Deferred.succeed(done)` 唤醒等待者再裁剪**（`:364-382`）。`plugin/shell.ts:251` 在转后台后 `shell.timeout(info.id, 0)` 清前台超时。子代理仅 `experimental.subagent_depth`（默认 1）限制深度，配置 `Config.Info` **没有 `limits` 段**。
- **Codex（`1813127`）**：`client`/`model-provider`/`codex-client` 无 provider 模型并发闸；子代理限制是单会话树线程数（V2 `DEFAULT_MULTI_AGENT_V2_MAX_CONCURRENT_THREADS_PER_SESSION = 4` **含 root**，即可派生 3 个子代理线程）。`RolloutBudget` 是 `features.rollout_budget`（默认 `false`）且需显式正数 `limit_tokens` 的 opt-in 机制。`MAX_UNIFIED_EXEC_PROCESSES = 64` 限的是所有仍存活 unified exec 进程（前台过 yield 后存活进程也在同一 `process_store`），满员时 `prune_processes_if_needed` 优先清已退出再按 LRU 淘汰（保护最近 8 个）并终止被淘汰进程，**从不拒绝或排队新命令**。
- **ZCode（`82a618d`）**：后台任务 Map 无界、无数量上限；前台超时 `auto_on_timeout` 自动转后台继续跑（不是撞容量失败）。模型治理器桶键为 `providerId/modelId`，起点 `D = max(4, min(16, availableParallelism() - 2))` 且可自动涨到 `2D`（本机 12 核 `D=10, 2D=20`；用户 run `max_concurrency` 无上限），主会话走 `observer()` 直发；源码注释明确记录了曾因“把 D 当天花板导致小机器上只给两个子代理、而子代理等的是远端 provider 不是本地核”的用户反馈去掉上限语义。ZCode `TOTAL_TOKENS_BUDGET = 15M` 只是存储/软提醒常量（从不停止 turn）——ADR-0036 自己第 30 行写了这一点，第 62 行却又拿它当硬杀线；`30m` 墙钟则是自拟的 `3 × shell 最大超时 10m`。`goal.tokenBudget` 默认 `null` 不限，workflow `budgetTotal` 可选，automation 无 per-run token/墙钟预算。

**本轮代码改动清单**：
- 删除 `internal/agent/provider_admission.go`、`internal/agent/budget.go` 及全部专属测试/基准文件（含 `BenchmarkRuntimeProviderEnvelope` 30 格与 `tree_budget_test.go` 等）；共享测试 helper `countEventTypes` 移入 `runtime_tool_scheduling_fixture_test.go`（P2-2 夹具仍在用）。`agent.Options` 去掉 `ExecutionsProvider`/`ExecutionsProviderForWorkspace`/`Headless`/`Budgets` 等字段，`providerStream` 恢复只设 `HTTPHookScope` 后 `return r.opts.Provider.Stream(ctx, request)`，重试回到原 `retryDelay`。`artemisd run` 去掉 `Headless: true`。
- 遥测去掉 3 个 admission/budget 指标、`Recorder` 对应 3 个方法与 4 个 label normalizer，`error_code` 白名单去掉 `budget_exceeded`；Makefile 默认 `BENCH` 去掉 `ProviderEnvelope`（默认行数 **154 → 124**）。
- `config.Limits` 只剩 `SubagentDepth`（默认 1）/`SubagentFanOut`（默认 4）；`normalizeLimits` 对 6 个被删键与 2 个旧配额键一样发 `SeverityWarning` + `config_unknown_key` 丢弃（旧文件无报错加载、`Degraded` 不变 false、`Settings.Limits` 与 `values.limits` 都不含被删键）。`<1` 与非整数拒绝仅对 `ctx.scope == ScopeProject` 的 `subagentDepth`/`subagentFanOut` 生效；全局配置不写 `<1` 拒绝。daemon 撤掉 `jobs*`/`ptys*`/`inbox`/`executionsProvider` 接线、`applyJobsLimitSettings`/`applyPTyLimitSettings`/`applyProviderLimitWorkspaceResolver` 与 `Manager.CachedSettings`/`CachedOrResolveSettings`。`inbox` 回到固定 100、`pty` 回到固定 8/16。
- jobs 按 OpenCode V2 重写（保留 Artemis HTTP 路由、`SessionSync.Jobs`、SQLite marker 表、`Snapshot` 字段、日志文件保留、超时 `#18` 语义，**零 OpenAPI / `protocol` / migration 改动**）：去掉 `ActivePerSession`/`ActiveGlobal`/`ErrLimit` 与 shell 的 `job_limit` 错误分支；`OnComplete` 改为 `func(Completion) bool`（daemon 在通知成功落 inbox/Note 后返回 `true`，失败返回 `false`）；统一 `isBackground`（`j.mu`）与 `consumed`/`deliveryPending`（`m.mu`）状态，锁序严格 `m.mu -> j.mu`、任何外部回调不持锁；前台结果只在 `Block` 交付时标消费；后台结果只在 `OnComplete` 确认通知落 inbox（同事务删 marker）后才清 `deliveryPending` 并进 `consumedOrder`；`consumedOrder` 按首次消费/交付顺序只保留 `consumed && !deliveryPending` 的项并裁剪到 `RecentFinished=25`；`BackgroundAll` 不查容量全量转后台（先写 marker、关前台超时、再关 `backgrounded` 唤醒 `Block`）；`forgetLocked` 不删磁盘日志文件；无增量活跃计数器（`WorkspaceCount` 按 `StatusRunning` 实时算，根除删会话计数漂移）。

**修正前后同协议对照测量（预编译 `CGO_ENABLED=0 go test -c` 二进制，临时源码编译后即从工作区删除，记录 SHA-256，固定 `-benchtime=2000x`）**：

- 测量身份：before 二进制 SHA-256 `b876dbad623d29e37cdf38277c93a94b8bfcb94fa9db39ac7416fb9c9d742f5c`（`8edfe0f`）；after 二进制 SHA-256 `e0c2d1bb4acd8c26c61fb8655936f5e530f4f10ae11af7f31d02092044e8c1c0`（移除后代码 + 纯测试 helper 搬迁，生产代码与提交一致）。四份日志均零 `FAIL` 行、含 `PASS`、基准精确 5 行。

| 指标 | 修正前（`8edfe0f`） | 修正后（本提交） | 变化 |
|---|---|---|---|
| 16 个严格类并发流（15ms 桩流）provider 侧 `maxActive` | **4**（5 轮全被卡在 4） | **16**（16 路同时进 provider） | cap 移除（4 → 16） |
| 同一探针每轮墙钟（5 轮，ms） | `64.449, 63.798, 64.159, 63.587, 63.160`（中位 **63.798ms**） | `15.298, 16.062, 16.054, 15.830, 16.072`（中位 **16.054ms**） | **-74.8%** 墙钟中位（4 波 → 1 波）；两侧均 80/80 完成 |
| 单流生命周期 `providerStream`→`Next` EOF→`Close` `ns/op`（b.N=2000 × 5） | `251.5, 233.1, 250.5, 246.2, 219.4`（中位 **246.2**） | `67.42, 71.19, 71.69, 58.62, 61.75`（中位 **67.42**） | **-72.6%** 中位 |
| 同区间分配 | **464 B/op、6 allocs/op**（5 次全同） | **192 B/op、3 allocs/op**（5 次全同） | **-58.6% B/op、-50% allocs/op**（剩余 3 次为桩流自身分配，runtime 零额外包装/票分配） |

证据边界：合成桩流只证明 runtime 机制本身不再设限且热路径少包装；不代表真实 provider 429 率或任务通过率 A/B（对齐 OpenCode V2 与 Codex 本来就没有 provider 并发信号量的取舍）。

**非空验证与变异证明（全部实跑）**：

1. **8 个新测试在旧基线 `8edfe0f` 上全部按预期具体原因变红**：`git archive HEAD` 干净导出到 `mktemp` 新目录（jobs 测试仅在基线副本上适配旧 `OnComplete` 无返回值签名以便编译），预编译 4 个测试二进制运行。全部满足 `rc=1`、目标测试恰好 1 行 `--- FAIL`、0 行 `--- PASS`、无 build 失败，且命中精确原因串：
   - 17M token automation：`status=failed code=budget_exceeded ... tokens=17000000`；
   - 8 子代理流：`only 4/8 subagent model streams reached provider before deadline`；
   - limits 6 键：`Settings.Limits = {ExecutionsProvider:1 JobsSession:1 ...}`（被删键仍在）；
   - 全局 `0`：报 `config_invalid_type` 错误诊断（`global limits.<key> got error diagnostic despite user authority`）；
   - daemon 端到端：`runtime InboxLimit = 2, want built-in 100`；
   - jobs 后台启动：`job limit reached: 16 active jobs in the session`（第 17 个后台 job 被拒）；
   - 前台消费顺序：消费前 `Get` 即报 `job not found`（未消费结果在退出时已被淘汰）；
   - jobs 保留保护：`List after 30 consumed foreground jobs = 0 entries, want 5 background jobs only`（30 个前台把 5 个后台全挤没，且其中不少通知还卡在测试闸门上未交付）。
2. **7 个 `-overlay` 变异在当前代码上全部被精确杀死（7/7）**：每个变异 `rc=1`、目标测试 1 行 `--- FAIL`、**0 行 `--- PASS`**、无编译失败：
   - M1 `BackgroundAll` 到 16 个后静默 `break`（不报错但半路停转）→ `converted = 16, want all 30 (no partial handoff on capacity)`；
   - M2 `completeDeliveryLocked` 忽略 `delivered=false`（交付失败也当成功放行裁剪）→ `final List len = 3, want 6`（受保护后台 job 被裁掉）；
   - M3 `consumedOrder` 改为 LIFO 插队首 → `expected surviving last-consumed ids[1] missing or wrong: ... job not found`；
   - M4 `forgetLocked` 顺带删磁盘日志文件 → `evicted job log file ... removed from disk`；
   - M5 `providerStream` 在 `Provider.Stream` 前加容量 4 的 channel 信号量 → `only 4/8 subagent model streams reached provider before deadline`；
   - M6 关掉项目 `number < 1` 拒绝（`false && number < 1`）→ `Limits = {SubagentDepth:-2 SubagentFanOut:0}, want inherited global`；
   - M7 去掉 `ctx.scope == ScopeProject` 限制（全局也查 `<1`）→ 全局 `<1` 测试报 `config_project_scope_violation`。
3. **稳定性与聚焦门禁**：`TestOpenCode*` `-race -count=30` **30 轮全过**（`ok ... 21.905s`，期间修掉的是测试自身把已被合法淘汰的后台 job 的迟到 `Block` `ErrNotFound` 当失败、以及要求每轮竞态必须转换数非零的夹具假设，生产逻辑未改）；新 agent 测试 `-race -count=5` 10/10 PASS；新 daemon 测试 `-race -count=5` 10/10 PASS。
4. **全量 `-race -count=1` 包测试（非缓存）全绿**：`internal/config`（3.386s）、`internal/jobs`（2.325s）、`internal/telemetry`（2.324s）、`internal/tool`（14.55s/14.80s）、`internal/agent`（**139.488s**）、`internal/daemon`（98.858s）、`sdk/server`（50.166s）、`sdk`（1.692s）、`cmd/artemisd`（11.947s）、`internal/clientcore`（6.984s）。
5. **静态与基准冒烟门禁（均已实跑通过）**：
   - 聚焦 `golangci-lint@v2.15.0`（`agent/config/daemon/jobs/telemetry/tool` 与 `cmd/artemisd`）：**`0 issues.`**（`focused_lint_rc=0`）。
   - `make licenses` **`licenses_rc=0`**；`make gen-check` **`gen_check_rc=0`**（零 `api/`/`protocol/` diff，零 migration、`go.mod` 改动）；`make check-cross` **`check_cross_rc=0`**（三 OS vet + 测试交叉编译全过；含 shell 的新 jobs 测试带 `//go:build unix`）。
   - 默认 `make bench` 冒烟（不覆盖 `BENCH` 变量本身）：`make bench BENCHTIME=3x BENCH_COUNT=1 BENCH_PKG=./internal/agent` → **`make_bench_smoke_rc=0`、`bench_rows=124`、`fail_lines=0`、`ProviderEnvelope` 0 行**（`b.N=3` 样本核验，日志 `/tmp/p1-make-bench-smoke.log`）。

**全量 `make check` 实跑结果**（本修正提交代码 + 文档状态）：

- 门禁纪律：启动前 `top -l 2 -n 0 -s 2` 第二次采样 CPU busy **15.83% < 30%**（`/tmp/p1-mc-launch-cpu.txt` 记录原行）；后台直接重定向日志（无 `| tail` 吞码），脚本末尾显式写入退出码。日志 `/tmp/artemis-p1-removal-make-check.log`。
- 结果：**`make_check_exit=0`**；`--- FAIL`/`^FAIL`/`FAIL <group>` 行数 **0**；全仓 `golangci-lint` **`0 issues.`**；`snapshot-check`/`gen-check`/`fmt-check`/`test-i18n`/`designlint`/`licenses`/`build`/vet 全过。`test-fast` 7 个分组全部 `ok`：
  - `__internal_ui`（11s）
  - `__internal_mobileui`（12s）
  - `__internal_daemon`（96s）
  - `__internal_state`（96s）
  - `__sdk_server`（96s）
  - `__internal_agent`（151s）
  - `rest`（146s）
- 验证过程中如实披露的**测试夹具调整**（生产逻辑在这些调整前已定型，调整均未削弱产品不变量，并有基线红测试与变异反证）：
  - jobs 新竞态压力测试初稿曾把“已消费且按 `RecentFinished` 正常淘汰出内存”的前台 job 的 `Get ErrNotFound` 误计为“未结束”；又把“每轮随机竞态转换数必须 >0”当成非空条件（`printf` 全部先跑完的轮次转换 0 个本是合法竞态结果）。修正为：每轮固定 6 个文件闸门保护的慢进程保证在每轮 3 个并发 `BackgroundAll` 全部返回后才放行（数学上保证每轮 `len(convSet) >= 6`）+ 6 个快速进程自由竞态；`ErrNotFound` 只计为已终态；迟到 `Block` 只有在目标 ID **属于已转换集合**（必然已交付、否则不可能被裁剪）时才允许 `ErrNotFound`，未转换前台返回 `ErrNotFound` 立即判失败。随后 `-race -count=30` 30 轮全过。
  - 既有测试更新范围：6 个 jobs 测试文件的 `OnComplete` 闭包适配新的 `func(Completion) bool` 返回签名（正常路径返回 `true`，语义不变）；`TestJobLimits`/`TestJobGlobalLimit` 两个专测旧 16/64 拒绝的测试替换为 `TestBackgroundJobStartsHaveNoSessionOrGlobalCountCap`（实测 75 个并发后台 job >16 会话/>64 全局全成功、删会话后实时计数零残留）；`TestJobRetainsRecentFinished` 改为有界条件等待交付后簿记（不赌 `OnComplete` 返回到 `completeDeliveryLocked` 的微秒窗口）；删除专测已删除 `ProcessStats`/`Active*`/`ErrLimit` 的 `jobs_envelope_test.go` 与 `limits_positive_test.go`（后者由 `limits_contract_test.go` 更严格覆盖项目 `<1` 拒绝与全局自由）；`resolution_test.go` 与 daemon `runtime_config_wiring_internal_test.go` 改到 ADR-0040 契约（daemon 测试额外改成真正打 depth=1 严格子代理流验证不限并发）。
- 提交前范围脚本复核：零 `api/openapi.yaml` / `protocol/`（含所有 `oas_*.go`）改动，零 DB migration、`go.mod`/`go.sum`/license allowlist 改动，零 `internal/ui`/`mobileui`/`clientcore`/`clientkit` 改动；AD-0040 报告与 ADR 门禁占位 token 全部清零。完成时间（本地）：`2026-12-29T20:26:55`。
