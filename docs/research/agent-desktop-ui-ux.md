# Agent 桌面产品 UI/UX 对标

调研日期：2026-12-08。范围：Cursor、Zed、OpenCode、OpenAI Codex / ChatGPT 桌面端。以下优先记录官方资料明确描述的能力；“对 Artemis 的启示”是我们的设计决策，不是竞品事实。

## 竞品事实

### Cursor：Agent-first 的多工作区与变更审查

Cursor 的 Agents Window 把多项目、多环境、本地/云端和并行 Agent 放在同一个工作区中；用户无需离开该窗口即可审查和提交变更、管理 PR。官方同时保留传统编辑器，并支持在两者之间切换。其 Agent Review 支持任务完成后的自动审查、输入命令手动审查，以及在 Source Control 中对全部本地变更做审查。

来源：
- [Cursor Agents Window](https://cursor.com/docs/agent/agents-window)
- [Cursor Agent Review](https://cursor.com/docs/agent/agent-review)

### Zed：线程导航、可编辑排队消息、上下文与变更摘要

Zed Agent Panel 的线程侧栏按项目分组，支持多线程、历史恢复、归档和快捷键切换。正在生成时发送的消息默认排队，可编辑、删除、立即发送或在安全边界转为 steer。消息编辑器支持 @ 上下文、图片、模型/Agent 选择，并展示 token 与 compaction 状态。变更摘要直接出现在消息编辑器上方，可进入多文件审查并逐 hunk 接受或拒绝。长会话提供回到开头、最新提示和末尾的导航。

来源：
- [Zed Agent Panel](https://zed.dev/docs/ai/agent-panel.html)
- [Zed Parallel Agents](https://zed.dev/docs/ai/parallel-agents)

### OpenCode：并行会话、标签页、内嵌结果和集中搜索

OpenCode 桌面端以并行 Agent 会话、每会话标签页、diff 审查、逐行评论和内嵌浏览器为核心。其近期官方更新还包括跨服务器 Command Palette 与 session ID 跳转、可独立弹出的设置窗口、长权限列表滚动，以及连续权限请求不互相替换。官方更新说明强调时间线布局、工具输出分组、流式状态、错误卡片和主题对比度等实际可用性。

来源：
- [OpenCode Desktop](https://opencode.ai/desktop)
- [OpenCode 官方更新记录](https://opencode.ai/desktop)

### OpenAI Codex / ChatGPT 桌面端：以项目组织聊天，并直接选择工作位置

官方流程先让用户选择在哪里工作，再发送第一条消息；项目把相关聊天、文件、指令和来源放在一起，并支持从项目开始新聊天、搜索和归档。Codex 的本地环境把常用动作放在桌面顶栏，变更面板支持文件/代码块级 stage、revert、评论、提交和 PR，集成终端承担未被 UI 覆盖的操作。

来源：
- [ChatGPT desktop app](https://developers.openai.com/codex/app)
- [Projects and chats](https://developers.openai.com/codex/projects)
- [Local environments](https://developers.openai.com/codex/environments/local-environment)

## 共同模式

1. **先选择工作上下文，再写消息**：无项目、无会话时，主按钮是添加项目或新建会话，而不是显示一个无法发送的 composer。
2. **侧栏回答“在哪里、做什么、谁正在运行”**：按项目分组会话，名称、状态和最近活动同时可见；搜索与新建是显式动作。
3. **会话区以任务结果为中心**：助手正文、工具活动、排队消息、变更摘要和错误各有明确层级，不把每个元素都做成同等重量的卡片。
4. **composer 是完整控制面**：输入、附件、Agent/模型、发送/停止和队列状态集中呈现，并提供明确的键盘提示与状态反馈。
5. **变更和终端靠近当前会话**：变更摘要可直接进入审查，终端有显式新建入口；它们不是只有图标、无法理解的空区域。
6. **空状态、加载和错误必须有下一步**：每个空状态解释原因并给出主动作；长列表可搜索/滚动；破坏性操作说明影响。

## Artemis 重设计决策

### P0：主窗口与首次使用

- 无会话时不再渲染无效 composer。空状态直接解释当前缺的是工作区还是会话，并提供对应的主动作。
- 侧栏从“Artemis + 无文字 +”改为明确的“工作区/会话”层级，注册入口使用可读文字。
- 会话标题栏补充工作区上下文、运行状态，以及带文字或明确标签的“变更”“终端”入口。

### P0：Composer 与终端

- Composer 改为一个聚焦的任务卡片：输入在上，附件/Agent/模型/发送在下；保留 Enter 发送、Shift+Enter 换行和运行中的 Steer/Queue。
- 无会话时隐藏 composer；发送中有明确状态，错误不能静默。
- 终端空状态提供可见的“新建终端”按钮，不再只显示 `No terminal attached`。

### P1：会话阅读与变更

- 保持用户消息与助手正文的差异，但扩大阅读宽度、统一间距和状态文案。
- 工具调用继续使用可折叠结构，失败与运行状态必须一眼可辨。
- 后续将变更摘要提升到 composer 上方，并提供逐文件/逐块审查入口，与 Zed、Cursor 的模式一致。

### P1：反馈与可达性

- 所有主动作同时具备可读标签和辅助功能名称，图标不再独自承担关键语义。
- 保持原生键盘操作、焦点、减少动态效果和高对比度偏好。
- 视觉强调只用于当前选中、活动状态和主操作，避免所有区域使用同一背景与边框。
