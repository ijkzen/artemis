# 添加项目：术语与目录选择 UX 调研

调研日期：2026-12-08。本文只讨论面向用户的“添加项目/选择文件夹”体验；`Workspace` 仍是 Artemis 内部协议和领域术语。

## 官方资料与实际界面

### OpenAI Codex / ChatGPT 桌面端

官方快速开始把流程表述为“选择在哪里工作”，可打开文件夹；项目用于组织相关聊天、文件、指令和来源。用户从项目开始新聊天，而不是执行“注册”这一技术动作。官方项目页使用 `Projects`、`New Project`、`Open folder`、`Add folder` 等用户语言。

来源：
- [ChatGPT desktop app](https://developers.openai.com/codex/app)
- [Projects and chats](https://developers.openai.com/codex/projects)

### Cursor

Cursor 的 Agents Window 把多个项目和 Agent 放在同一工作区。其 Projects 创建流程是 `New Project → 命名/图标 → 选择 Workspace（仓库）→ Create Project`，主操作描述结果，不向用户暴露“注册”概念。

来源：
- [Cursor Agents Window](https://cursor.com/docs/agent/agents-window)
- [Cursor Projects](https://cursor.com/docs/agent/projects)

### OpenCode

OpenCode 使用 `project`、`Open project`、`New session` 等术语。其官方更新记录包括项目图标、目录路径自动补全、目录不存在时重新选择、在任意目录深度添加项目，以及项目重命名等能力。这说明路径输入应作为浏览的辅助能力，而不是要求用户手填一个“注册根路径”。

来源：
- [OpenCode Desktop](https://opencode.ai/desktop)
- [OpenCode Desktop Changelog](https://opencode.ai/changelog)

### Zed

Zed 官方 Agent Panel 以项目组织线程，并提供按项目分组的线程侧栏。2026-12-08 本机 Zed 的空项目界面实际显示 `Open Project` 和 `Clone Repository`，Agent Panel 在没有项目时不可用；用户先打开项目，再创建 Agent 线程。

来源：
- [Zed Agent Panel](https://zed.dev/docs/ai/agent-panel.html)
- [Zed Parallel Agents](https://zed.dev/docs/ai/parallel-agents)
- 本机 Zed 空项目窗口的实际 UI 审查（2026-12-08）。

## 结论

### 用户术语

- 内部继续使用 **Workspace**，因为协议、存储和权限模型已经如此命名。
- 面向用户使用 **Project / 项目**。
- 主动作使用 **Add project / 添加项目**。
- 选择窗口标题使用 **Choose a project folder / 选择项目文件夹**。
- 不使用“注册”“根目录”“Server directory path”等实现术语；路径字段标为“项目文件夹”。
- 当前服务器写成 `On Local server` 或中文 `位置：Local server`，明确操作发生在哪里。

### 交互结构

1. 本地和远程 Server 使用同一个应用内目录浏览器，避免平台原生面板与远程路径模型冲突。
2. 窗口顶部是返回上级、主目录、当前路径输入和跳转；下面是目录列表，而不是每个目录带两个同权重按钮。
3. 目录行只承担“选中”和“打开”的明确操作；当前选中的路径在底部可见。
4. 底部使用 `Cancel` 和 `Add project`，主按钮始终位于固定位置，不随列表滚动。
5. 默认隐藏点开头目录，提供 `Show hidden`；提供目录过滤，避免主目录被无关配置目录淹没。
6. 加载、空目录、权限错误和重复项目都有就地反馈；取消不改变状态。
7. 重复添加已有项目时直接打开该项目，不显示技术错误。

### 视觉原则

- 标题、说明、工具栏、列表和底部操作形成四层清晰结构。
- 列表行全宽、紧凑、单一边框分隔；选中背景是唯一强调。
- 不让主按钮撑满整行；不用大面积卡片包裹每组普通按钮。
- 只使用现有主题色，不新增装饰渐变或强烈阴影。
- 保持键盘焦点、可读标签、中文/英文文案及减少动态效果偏好。
