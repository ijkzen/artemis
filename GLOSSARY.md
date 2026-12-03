# Glossary

The canonical vocabulary for Artemis. Definitions describe concepts, not implementation.

- **Agent**: A configured behavior profile — model, instructions, tools, permissions, and step budget — that drives a session. Built-in profiles are `build`, `plan`, `general`, and `explore`; hidden `compaction`, `title`, and `summary` agents support the runtime.
- **Workspace**: An explicitly registered root directory that owns its configuration, sessions, worktrees, PTYs, and permission rules. A workspace is identified by its canonical root path; one root has at most one workspace.
- **Session**: A durable unit of conversation and work bound to one workspace and one directory. A session owns messages, an inbox, permission requests, and child sessions. At most one execution is active at a time.
- **Child session (subagent)**: A session whose `parentID` names another session. It has its own execution and delivers its result back to the parent session.
- **Subagent result**: The bounded outcome a child session reports to its parent — the tool result when foreground, or an inbox item when background.
- **Execution**: One busy period of a session. It opens with `execution.started` and closes with exactly one terminal event. An execution may consume several inbox items.
- **Turn**: The work triggered by one admitted prompt or steer item, ending when that item has been fully handled. Several turns may run inside one execution when items were queued.
- **Step**: One model request together with the tool calls it produces, ending when all tool calls reach a terminal state.
- **Step budget**: An optional per-agent cap on the number of steps in one turn. When reached, tools are disabled and the model is asked to summarize; new admitted input resets the allowance.
- **Inbox**: The durable queue of admitted prompts and steer items for a session, ordered by admission and consumed at safe step boundaries.
- **Steer**: An inbox item delivered before the next model call, adjusting the work in progress.
- **Queue**: An inbox item that waits until the current execution ends.
- **Todo list**: A per-session ordered list of work items, visible to both the model and the user, updated only through the `todo` tool.
- **Job**: A host process started by the shell tool in background mode and owned by a session. A job is ephemeral and is not a session.
- **Worktree**: An isolated git checkout of a workspace repository, created for a session, with its own branch and a defined set of copied ignored files. A worktree lives outside the workspace root.
- **PTY**: An interactive pseudo-terminal owned by a workspace and optionally associated with a session, with replayable output.
- **Workspace context snapshot**: The config, instructions, skills, commands, agents, permission rules, and MCP clients resolved and pinned for one turn.
- **Permission request**: A pending tool decision answered `once`, `always`, or `reject`. The first valid reply wins.
- **Saved rule**: A durable project-scoped allow rule created by an `always` reply. Saved rules never override a configured deny.
- **Compaction**: Replacement of earlier conversation with a durable summary message so the model context stays within budget.
- **Compaction summary**: The durable summary message that replaces earlier conversation after compaction; later model requests start from it.
- **Skill activation**: Loading a skill's instructions into a session. Activation is explicit and durable; the content persists in the session history until compaction or revert removes it.
- **Session snapshot**: An internal, opaque checkpoint of conversation and files at a step boundary, used by revert operations.
- **Server**: `artemisd`, the resident process that owns workspaces, sessions, the agent runtime, storage, and local tool execution.
- **Client**: `artemis`, the MyGo desktop or mobile application that attaches to one or more servers.
- **Relay**: `artemis-relay`, the self-hosted forwarding service that carries opaque TLS streams between clients and servers.
- **Device**: A paired client identity with its own token and revocation state.
