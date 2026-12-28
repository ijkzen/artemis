# Artemis Agent Runtime 缺陷与量化改进调研

- 日期：2026-12-28
- Artemis 基线：`75b4ab6aa6c8d39efc778b02745ca19908fcab5f`（本次审查起点；P0-1 修复提交为 `34e54ba`）
- 范围：`internal/agent` 的准入、turn/step 循环、取消、工具并发、compaction、崩溃恢复、后台任务，以及支撑它们的 `internal/state`、provider stream、`jobs` 和 headless 观测出口。
- 边界：初始审查是只读产品源码审查 + 一个隔离的最小 bug 复现 + 现有 runtime 测试；随后完成的 P0-1 产品修复和 Phase 0 故障注入夹具已纳入本文。除 P0-1 外，Phase 0 没有改变 P1/P2 产品行为；**没有跑多会话压力测试，也没有测得延迟/吞吐提升数字**。文中“目标”均是后续验收建议，不是已取得的收益。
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
| P1（先导） | 没有 turn 阶段耗时分解、按 attempt 指标和 runtime 性能基准 | 源码确定 | 无法可靠回答“慢在模型、SQLite、工具、审批还是重试”，也无法证明优化收益 |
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

**状态：源码确定；性能差距需基准量化。**

普通 auto-compaction step 的实际路径：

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

**状态：Phase 0 不合作工具夹具已建立并复现“cancel 后终态等待 Run 返回”；产品行为尚未修改。**

- `stepTools.stop()` 只有 `cancel()` + `wg.Wait()`，没有 deadline：`internal/agent/tools.go:324-331`。
- 通用 `tool.Runtime.Execute` 最终直接 `plan.Run(ctx)`：`internal/tool/tool.go:660-678`；接口没有强制“必须响应 ctx”或独立的执行超时。
- actor 必须等 runStep 中所有工具 joined 后才写终态；`Runtime.Shutdown` 虽会等 actor，但自身可被调用方 ctx 打断（`internal/agent/agent.go:855-887`）。daemon 又把优雅关闭封顶为约 10s（`internal/daemon/daemon.go:1171-1208`），所以真实后果不是 Shutdown 调用永久阻塞，而是**到时返回错误、执行/工具终态未落盘，残留 actor/工具继续与后续 DB 关闭竞争**。

内置 shell 和 MCP 各自有超时/进程清理，这是优点；但它们不能证明未来内置工具、hook、文件 IO 或异常分支都会及时响应 context。一个不合作的 `Run` 就足以让 session 永远 active，并让终态不落盘。

`TestInterruptUncooperativeToolWaitsForRunReturn` 通过公共 `Runtime.Interrupt` 和 durable projection 建立了可重复闸门：工具进入 Run、收到 `ctx.Done()` 后仍被测试扣住满 **500ms**，此时 execution 保持 running 且 open tool call 为 1；测试释放 Run 后，execution 才进入 interrupted/user，并最终各有一个 tool.failed 和 execution.interrupted，同时没有 tool.success、execution.succeeded/failed。250ms 是参考 Codex 100ms 与 ZCode 250ms 后选定的**初始夹具目标**，500ms 观察窗为目标保留定时器/调度余量，二者都不是已修改的生产默认值；Phase 1 仍需测量并确认最终预算。目标实现若承诺在该 grace 内进入 terminal/unknown，会在当前现状断言上变红；测试清理闸门保证失败时不会永久挂住，也没有把不合作 goroutine 误报为已回收。

**建议**：

- 给工具执行建立统一的 timeout/cancellation contract；shell/process/MCP 继续负责真正杀死外部资源，通用层不能把“ctx 已 cancel”误当成“副作用已停止”。
- 将三个时点分开度量：API 收到 Stop、execution 终态落盘、工具/子进程实际回收。
- 超过 cleanup grace 后进入显式 `outcome_unknown`/degraded 状态并保留追踪，不能 detach 后忘记仍在运行的 goroutine，也不能伪造普通成功。
- Go 没有安全的通用 goroutine kill；不要照搬 Codex 的 `JoinHandle.abort` 文案而不实现工具协作、进程组清理和有界收尾。

参考：Codex 100ms 后硬取消 task（`core/src/tasks/mod.rs:911-977`）；ZCode 的 250ms abandon 常量、`unknown_execution_state` 与有界等待见 `apps/zcode-cli/packages/core/src/runtime/methods/streaming-tool-coordinator.ts:45,168-187,438-453` 和 `streaming-tool-synthetic-result.ts:21`。

**量化验收**：对可合作、忽略 ctx、卡在权限、卡在进程清理四类工具分别测 `interrupt_ack_ms`、`execution_terminal_ms`、`tool_settled_ms` 的 P50/P95/P99/max。grace 只约束 Stop/execution 进入文档化终态或 unknown 的速度；实际 tool settle 和 goroutine 回收单独计时，永久不配合的 goroutine 只能保持可追踪，不能承诺回基线。对可合作工具和外部进程，残留进程/goroutine 最终回到基线；对不合作工具，unknown 不被误报为 aborted-and-stopped，残留数量必须持续可见。另断言 daemon 在既定 shutdown 预算内超时返回，而不是无限挂起。

### P1-3：工具开始后断流即失败，缺少“从已提交结果继续”的恢复层

**状态：Phase 0 已补“committed tool success 后 retryable 断流”夹具；当前 execution 失败，committed-result 续跑尚未实现。**

Artemis 会在 provider stream 尚未 Finish 时启动工具（`internal/agent/execution.go:1269-1349`）。一旦任何 call 开始，错误路径明确禁止 retry/compaction（`execution.go:911-962`），目的是避免原请求重放导致工具重复执行。这是正确的风险意识，但当前实现把所有可恢复断流也直接变成 terminal failure。

`internal/agent/tool_concurrency_test.go:597-677` 更把“工具开始后，即使 rate-limit retryable 也只调用 provider 一次、execution failed”锁成现有行为。

Artemis 当前出错路径已经会停止并 join 工具、让每个 call 写入 success/failed，再关闭 assistant message（`internal/agent/execution.go:876-920,1062-1071`）；因此**首次结果配对落盘已经存在，缺的是在同一 turn/claim 内利用这些已配对结果发后续 provider 请求**。下一轮用户输入本就能重建这些结果。

新增 `TestRetryableStreamFailureAfterCommittedToolResultStopsExecution` 等到实时订阅观察到 durable `tool.success` 后才注入 retryable rate-limit 断流，避免把“Run 已返回”误当成“结果已提交”。工具使用真实内建 `read`，测试 wrapper 只增加 Run 计数并保留具体 Read 类型；第二个 provider call 只有在请求保留原 user 消息、尾部 assistant call 的 ID/name/input 正确、RoleTool 的 call ID 配对且正文包含已提交读取结果时才返回成功，否则返回错误。另有 `TestCommittedReadContinuationRejectsUnpairedRecoveryRequest` 反例自测，防止这个恢复校验器空转。当前实测只调用 provider 一次、read 只运行一次、execution 为 failed/rate_limited，tool.called/tool.success 各一次且没有 orphan call。未来 P1-3 的验收应把同一夹具翻转为两次 provider 调用和 execution succeeded，同时继续保持旧工具运行次数为 1；丢弃或错配 committed result 的错误续跑无法得到恢复成功响应。

ZCode 的参考路径不是简单重放原请求：先收齐/合成已接受工具的 result，提交配对历史，再从最新已提交 tool result 开新流（`apps/zcode-cli/packages/core/src/runtime/methods/streaming-tool-coordinator.ts:78-126,213-255,438-453`、`turn-tools.ts:88-119`）。但它的流中执行只准安全只读工具，且对超时未落定者保留 `unknown_execution_state`；不能把这套机制直接外推成“mutation/shell 恢复也必然无重复副作用”。

**建议**：

- 增加 turn 级恢复：复用当前已落盘的 message/tool 配对，从 durable conversation 构造后续请求，而不是重新执行旧 batch。
- 第一批只覆盖已安全 settle 的只读/幂等工具；对 mutation/shell、尚未公告的 call、不完整 tool arguments、已执行但结果未知者分别定义“可恢复、需人工、不可恢复”，不能用 `aborted/unknown` 把它们洗成安全。
- 若短期无法证明安全，至少把错误码和用户提示区分为“断流发生在已有工具之后”，不要与不可重试 provider 失败混在一起。

**量化验收**：在 `ToolCalled 后 / tool success 后 / 部分 sibling 完成后 / Finish 前` 注入网络错误；统计恢复成功率、每个 provider call ID 的实际工具执行次数、orphan call/result 数、unknown outcome 数和恢复额外 token。只对明确声明可恢复的只读/幂等且已 settle 场景要求恢复率 100%、runtime 主动重复调用旧工具 = 0、provider 历史配对错误 = 0；对 mutation/unknown 场景，验收目标是策略被遵守且 unknown 可观测，**不能保证模型之后绝不重做副作用**。不能只断言最终 execution 变成 succeeded。

### P1-4：provider 限流配置未接线，常驻 Server 也缺统一资源包络

**状态：死配置和资源边界由源码确定，严重度必须通过压测定级；不是建议立刻任意设一个小上限。**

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

**状态：源码确定。**

- 全仓没有 Go `BenchmarkXxx`；现有 `bench/frontierharness` 是任务质量/端到端评测，不是 runtime 性能基准。
- `artemisd run --json` 的 `headlessReport` 只有 outcome/reason/error/text/session/model/duration：`cmd/artemisd/run.go:51-61`。
- runtime 有 durable events、tool duration 和 message usage，但缺统一的 logical model call vs physical attempt、queue wait、TTFT、stream idle、compaction wait、permission wait、tool cleanup 等维度。
- 有 pprof，但 pprof 回答的是采样时的 CPU/heap/goroutine，不等价于每个 turn 的因果耗时分解。

Codex 的 `TurnProfile` 将时间拆为 sampling、compaction、between-sampling overhead、tool blocking 等（`core/src/turn_timing.rs:59-79,299-343`）；ZCode 的 `agent-metrics.ts:44-185` 进一步区分 model call 与 attempt、首 provider event/首内容/首 text、stream stall 和 tool/compaction 时长。这些比只看总 duration 更适合定位 Artemis 当前问题。

**建议的最小观测模型**：

```text
invoke_agent / execution
  ├─ inbox.wait
  ├─ context.build
  │    └─ compaction（含 summary attempts）
  ├─ model.call（逻辑调用）
  │    └─ model.attempt（每次物理请求，含 retry backoff）
  ├─ tool.call（permission wait / run / cleanup 分段）
  └─ snapshot.capture / event.append
```

- 指标命名可采用 `artemis.agent.turn.duration`、`artemis.agent.context_build.duration`、`artemis.model.attempt.ttft`、`artemis.tool.execution.duration` 等内部稳定名称。
- 对齐 OpenTelemetry GenAI 的 `invoke_agent`、`chat`、`execute_tool` 因果结构，以及 `gen_ai.client.operation.duration`、`gen_ai.client.token.usage`；参考官方说明：[GenAI observability](https://opentelemetry.io/blog/2026/genai-observability/)、[GenAI attributes](https://opentelemetry.io/docs/specs/semconv/registry/attributes/gen-ai/)。
- metric label 只用低基数枚举/模型类别；sessionID、toolCallID 放 span，不进 Prometheus label。默认不采集 prompt、工具参数、结果、凭证或正文；正文采集必须是明确 opt-in。
- `artemisd run --json` 至少增加 steps、logical model calls、physical attempts、tool calls/failures、retry/continuation 次数、usage/cost、context-build/model/tool/compaction/queue 的耗时分解。

**量化验收**：所有 terminal execution 都能关联到唯一 root trace；每个 provider attempt 和 tool call 都有终态且耗时守恒到可解释的 unaccounted 桶；telemetry exporter 故障不改变执行结果，队列/span writer 有容量保护；对比观测开启前后的固定 fake-provider benchmark，报告额外 CPU/RSS/事件量，而不是声称零开销。

### P2-1：调度器的同步 SQLite I/O 造成跨会话队头阻塞

**状态：源码确定；需故障注入测尾延迟。**

`Runtime.loop` 在同一个 goroutine 中接收所有 wake/resume/done，然后同步执行 `hasRunnable`/`canRecover`：`internal/agent/agent.go:943-1054`。一次 `hasRunnable` 可顺序查询 move control、compaction control、pause 和 pending items；这些检查共享一个 5s context，而 `firstRunnable` 内部另建自己的 5s context（`:954-984`），不是“每项各 5s”，但慢查询仍串行占用唯一调度循环。`startReady` 又逐 session 执行这些查询。

因此，一个慢 SQLite 调用不只影响自己的 session，还阻止 loop 处理其他 session 的 done/wake；1024 容量的 `cmds` 只会把问题后移成生产者等待。`Interrupt` 也在返回前同步查 descendant tree（`agent.go:595-634`）；daemon 在 jobs manager 非空时会再查一次（`internal/daemon/session.go:488-507`）。

**建议**：调度循环只处理内存状态和命令；把带 I/O 的 eligibility 解析移出全局串行点，或用单次批量/物化查询替代每 session 多查。合并 Interrupt 的 descendant 查询，明确“快速 ack”和“终态完成”两个契约。

**量化验收**：对一个 store 操作注入 50/200ms/5s 延迟，同时持续提交其他 session 的 wake/done；记录 scheduler command wait、wake→active、done→successor、interrupt ack 的分位数。目标不是“永不等待存储”，而是单个慢 session 不把无关命令按 `延迟 × session 数` 串行放大。

### P2-2：工具并发缺能力声明与并发上限

**状态：现有并发行为是明确的；是否构成用户 bug 取决于工具组合，需对抗 fixture。**

`stepTools.start` 对同批 calls 全部启动 goroutine（`internal/agent/tools.go:218-296`），现有测试还明确证明并发 overlap 和按 provider 顺序回传结果（`tool_concurrency_test.go:370-490`）。结果顺序问题已经处理得好。

剩余问题是**副作用之间没有通用调度语义**：PathLocks 可保护同一路径的 read/edit/write，但不能阻止 shell verification 与同批 mutation 交错，也不能限制一次模型响应的工具扇出。

参考实现并不一致：OpenCode 同样激进并发；Codex 默认非并行、仅声明安全者并行；ZCode 默认 cap=10，并将不可并行工具作为串行屏障。合理方向是引入 `readOnly/concurrentSafe/destructive` 等元数据和组间屏障，而不是退回全部串行。

**量化验收**：

- 对 `edit(x)+shell(test x)`、`write(x)+read(x)`、多个独立 read、多个独立 path edit 建立对抗测试，验证安全组合仍并行、危险组合不错位。
- 报告每批最大并发、工具等待时间、verification 读到旧版本的比例、危险组合交织次数和独立只读 batch 的吞吐。
- 目标：危险组合交织为 0，独立只读并行收益保留，maxConcurrency 永不突破；不要仅以总耗时变短证明正确。

### P2-3：Stop 没有目标代际，可能误停新 execution

**状态：Phase 0 已建立确定性的 A→B 陈旧 Stop 夹具并复现误停 B；API 与产品行为尚未修改。**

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

**状态：源码确定，单次占用小，但常驻 Server 下会单调累积。**

- `Runtime.compactLocks` 只 `LoadOrStore`，全仓没有对应 `Delete`：`internal/agent/agent.go:379-382`、`internal/agent/compaction.go:243-246`。
- `snapshotDisabled` 对非 Git session 记录标记，只在以后 capture 成功时删除：`internal/agent/snapshot.go:14-41`；session 删除没有对应清理。
- snapshot Manager 的 `repos` 也按 canonical directory 常驻：`internal/snapshot/snapshot.go:564-607`。

这与 ADR-0021 明确接受“snapshot rows/objects 不自动 prune”的磁盘取舍不同；这里讲的是 Runtime 内存索引生命周期，不应借 ADR 豁免。

**建议**：在 session/workspace 删除与 idle eviction 路径回收无引用的 lock/marker/repository；若 lock 删除与正在等待者存在竞态，使用带引用计数/代际的 entry，而不是简单 `sync.Map.Delete`。

**量化验收**：连续创建→执行/压缩→删除 `N=1k/10k` 个短会话，强制 GC 后比较 entry 数、goroutine 数、heap inuse/RSS；删除稳定后 entry 数回到基线，不能随 N 线性残留。对“删除时另一个 compaction 正在等锁”做 `-race` 对抗测试。

### P2-6：流式事件逐 delta 发布，缺少合批与速率治理

**状态：源码确定；需用高速 fake provider 测收益。**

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

- 建 execution/model call/model attempt/tool/compaction trace 与低基数 metrics。
- 落地 `RuntimeContextBuild`、`RuntimeScheduling`、`RuntimeCancellation`、`RuntimeCrashMatrix` 四个最小套件。
- 扩充 `artemisd run --json`，让后续每次修改都能产出机器可读对照。

### Phase 2：确定性强、可独立验收的优化

- P1-1 先将“auto 开启且未压缩”路径的两次读取降为一次，实际压缩路径通过复用已重建 request 从三次降为两次；再做带 legacy 兼容分支的 active-boundary 查询，两步分开 benchmark。
- P1-2 建立统一工具取消/deadline/unknown-outcome 契约。
- P1-3 只对明确安全且已 settle 的工具实现 committed-result 恢复；runtime 主动重复调用旧工具保持 0，mutation/unknown 走单独策略。
- P2-5 补缓存生命周期；P2-6 以 fake-provider 数据选择合批参数。

### Phase 3：用数据定资源治理与工具调度默认值

- 先明确并文档化 `executionsProvider` 的槽位/attempt 语义，再上计数和可选 cap；根据 32/128 session、429、公平性和成本数据决定默认 envelope。
- 引入工具安全元数据、并发 cap 和串行屏障；保留只读并行与现有 provider-order 结果语义。
- 对 automation/headless/agent-tree 优先启用预算；交互式长任务的默认值由真实任务分布决定。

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
- **Phase 0 绿色回归**：agent 侧对不合作工具、committed-result 断流、continuation validator 反例、execute panic、既有 provider failure 执行 `GODEBUG=goindex=0 go test -race -shuffle=on -count=10 ./internal/agent -run '^(TestCommittedReadContinuationRejectsUnpairedRecoveryRequest|TestInterruptUncooperativeToolWaitsForRunReturn|TestRetryableStreamFailureAfterCommittedToolResultStopsExecution|TestExecutionPanicFlushesPartialAndSettlesLedgerExactlyOnce|TestProviderFailureCancelsToolsWithoutRetry)$'`，通过（16.684s）；SDK 侧执行 `GODEBUG=goindex=0 go test -race -shuffle=on -count=10 ./sdk/server -run '^(TestDelayedInterruptForCompletedExecutionStopsSuccessor|TestLegacyHTTPInterruptWithoutExecutionGenerationStopsSuccessor|TestInterruptFlushesPartialOutputAndClosesTheExecution)$'`，通过（14.261s）。这些是当前行为 characterization，后续目标行为落地时只翻转各段指定的 targeted/bounded/continuation 断言，legacy 兼容断言保持不变。
- `GODEBUG=goindex=0 go test -race -count=1 ./internal/agent -run '^TestSchedulerRunsBeyondRetiredGlobalAndWorkspaceQuotas$'`：通过（2.826s），确认当前 scheduler 允许 12 个 session 同时进入 fake provider。
- `GODEBUG=goindex=0 go test -race -count=1 ./internal/agent`：通过（60.374s）。说明上述缺口未被当前 agent 包回归测试捕获，不代表已验证修复。
- `GODEBUG=goindex=0 GORACE=atexit_sleep_ms=0 go test -race -count=1 ./sdk/server -run '^TestDaemonSIGKILLCrashRestartAutoResumes$'`：通过（2.372s）。该测试证明恢复主路径可用，但不断言崩溃前 partial text 保留。
- 独立只读复核已检查核心调用链，并据此修正取消验收、恢复副作用承诺、ZCode 引用、compaction 次数、provider 限流语义和 Shutdown 超时口径。
- P0 修复后的内部 panic/stream/tool 聚焦套件通过（3.352s），SDK streaming/interrupt/reconnect 套件通过（2.088s）；完整 `make check` 最终退出码为 0。
- 新文档通过 whitespace/link-target 检查。
