# Artemis Go SDK

Two packages in the root module:

- `github.com/ijkzen/artemis/sdk` — a client for driving one Artemis server.
- `github.com/ijkzen/artemis/sdk/server` — an in-process embed facade that starts
  the same composition root as `cmd/artemisd`.

The godoc is the reference; ADR-0008 is the design rationale.

## Remote server

```go
pin, err := protocol.ParseFingerprint("sha256:...") // from the pairing QR
if err != nil {
	return err
}

client, err := sdk.NewClient(sdk.Config{
	Endpoint: "https://192.0.2.10:7443",
	Pin:      pin,
	Token:    sdk.StaticToken(loadToken()),
})
if err != nil {
	return err
}
defer client.Close()

if err := client.Connect(ctx); err != nil {
	return err
}
meta := client.Meta()
fmt.Println(meta.ProtocolVersion, meta.ServerVersion)
```

`NewClient` validates the configuration; `Connect` performs the `GET /meta`
handshake. Only after a successful handshake are authenticated calls allowed.
The low-level generated client is available through `Client.API()` for
operations the curated facade does not cover; it carries no stability promise.

There is no insecure-TLS option. A direct connection requires an `https`
endpoint and a certificate pin. The pin is checked in `VerifyConnection`, so it
applies to resumed TLS sessions too, and a mismatch is terminal — re-pair
instead of retrying.

`Connect` returns typed failures:

| Error | Meaning |
|---|---|
| `*sdk.PinMismatchError` | The presented certificate or the `/meta` fingerprint does not match the pin. |
| `*sdk.IncompatibleError` | The server's protocol major differs, or it requires a newer client. |
| `*sdk.MissingCapabilityError` | `RequiredCapabilities` are not all advertised. |
| `*sdk.APIError` | A non-success HTTP response, with status, code, and message. |

Tokens come from a `TokenSource`, are requested per call, and are never stored,
logged, or placed in a URL.

## Pairing

`Probe` and `Pair` mirror the client pairing flow: validate the payload before
any network call, read the server identity, redeem the code, and return the
credentials for the caller to store.

```go
payload, err := protocol.ParsePairLink("artemis://pair?...") // QR or deep link
if err != nil {
	return err // validated before any network call
}
pin, err := protocol.ParseFingerprint(payload.Fingerprint)
if err != nil {
	return err
}

probe, err := sdk.Probe(ctx, payload.Endpoint, pin)
if err != nil {
	return err // show probe identity and fingerprint for confirmation
}
fmt.Println(probe.ServerVersion, probe.Fingerprint)

pair, err := sdk.Pair(ctx, payload.Endpoint, pin, payload.Code,
	sdk.PairOptions{Name: "My phone"})
if err != nil {
	return err
}
storeSecret(pair.Token) // the caller stores it; the SDK never keeps it

client, err := sdk.NewClient(sdk.Config{
	Endpoint: payload.Endpoint,
	Pin:      pin,
	Token:    sdk.StaticToken(pair.Token),
})
```

`Probe` reads `GET /meta` without authenticating and verifies both the
presented certificate and the fingerprint `/meta` advertises against the pin.
`Pair` redeems the single-use code at `POST /api/v1/pair/claim`, the only
unauthenticated state-changing route, and returns the device token exactly
once: a reused code is the APIError `pairing_code_used`, an expired one
`pairing_code_expired`. The claim response's fingerprint is verified against
the pin before any credential is returned. The server stores only the SHA-256
hash of the token; revoke the device from the server's device list to shut it
out.

## Embedded server

```go
srv, err := server.Start(ctx, server.Options{StateDir: dir})
if err != nil {
	return err
}
defer srv.Shutdown(context.Background())

client, err := srv.Client()
if err != nil {
	return err
}
fmt.Println(client.Meta().ProtocolVersion)
```

Embedding defaults to no TCP listener: the client speaks to the same handler
over an in-memory transport, and even that path presents the local bearer
token. `Options.Listen` is opt-in for loopback parity; only then is a
`server.json` discovery file written with the endpoint and pin. `Shutdown` is
idempotent and bounded by 10 seconds.

## Workspaces, sessions, and events

A workspace is an explicitly registered directory, one per canonical path.
Registering the same root twice fails with `409 workspace_exists`, and
deleting a workspace removes only Artemis-managed data, never the root or its
files. A session belongs to one workspace and records every change in a
durable per-session event log with monotonic sequence numbers.

```go
workspace, err := client.CreateWorkspace(ctx, "/Users/me/repo")
session, err := client.CreateSession(ctx, sdk.CreateSessionRequest{
	WorkspaceID: workspace.ID,
	Title:       "Refactor",
})
_, err = client.RenameSession(ctx, session.ID, "Refactor the scheduler")
```

`ListWorkspaces` and `ListSessions` page with an opaque cursor. Failures are
`*sdk.APIError` values carrying the server's stable `Code`, such as
`workspace_exists` or `session_not_found`.

Step boundary snapshots and `GET /api/v1/sessions/{id}/changes` remain available
for read-only change display. Session revert (`StageRevert`, `CommitRevert`, `ClearRevert`)
is removed from `sdk.Client` and the HTTP API; historical `session.revert.*`
events are decoded and replayed only for compatibility with older logs.

## Worktrees and session move

Artemis creates Git worktrees in **detached HEAD** (`branch` is empty) outside
the workspace root and never pre-creates a branch. Population runs under the
hardened Git environment (`--no-checkout` + `read-tree` + `checkout-index`), so
no repository hook, filter, or fsmonitor executes; only git-ignored files
matched by the workspace root's `.worktreeinclude` are copied from the main
checkout (symlink sources are skipped, existing destination files never
overwritten).

### Create a session in a new worktree (orchestrated)

`StartWorktreeSession` runs the whole flow on the server: build the detached
worktree, copy `.worktreeinclude` files, create the session directly at its
directory inside the worktree (no transitional root session or `session.moved`
notice), persist a `worktree.session.created` timeline marker (never a message,
never model context), and admit the first prompt. It runs on a server-owned
context, so closing the client mid-checkout does not lose the first message.

```go
refs, err := client.WorktreeRefs(ctx, workspace.ID) // HEAD, local/remote refs, include patterns
created, err := client.StartWorktreeSession(ctx, sdk.WorktreeSessionStartRequest{
	ClientRequestID: "client-unique-id-123", // idempotency key per send gesture
	WorkspaceID:     workspace.ID,
	Base:            "feature",              // optional; empty = current HEAD
	PromptText:      "Fix the login redirect",
})
if created.Phase == "done" {
	// Open created.SessionID — the session already runs in created.Path's worktree.
}
```

Business failures return `200` with `Phase == "failed"`, `ErrorCode`
(`unborn_head`, `invalid_base`, `start_ref_missing_subdir`, `copy_failed`,
`not_repository`, `git_failed`, `session_failed`, …), `ErrorDetail`, `Output`
(trailing 32 KiB), and `UnbornBranch` (for `unborn_head`). Keep the record for
`ActOnWorktreeCreation`:

- `"retry"`: resumes from existing work/session state; for `unborn_head` pass
  `InitializeBranch: created.UnbornBranch` to approve one CAS-protected empty
  initial commit (staged files are never committed).
- `"without-worktree"`: cleans leftover worktree and starts the first prompt in
  the workspace root (if a session was already created it is never deleted).
- `"dismiss"`: removes the unstarted worktree and returns `Phase == "dismissed"`
  with `PromptText` so the caller can restore its draft.

Drafts with local attachment files pass `DeferPrompt: true`: the server stops
at `Phase == "awaiting-attachments"` with `SessionID` set; the caller uploads
files with `UploadAttachment(ctx, sessionID, ...)` and then calls
`ActOnWorktreeCreation(ctx, created.ID, sdk.WorktreeCreationAction{
	Action: "submit-prompt", Attachments: refs,
})`. Actions are idempotent on the deterministic first-message ID.

### Low-level worktree primitives and session move

`CreateWorktree` (also detached) and `ListWorktrees`/`DeleteWorktree` remain
low-level SDK helpers. `DeleteWorktree` refuses a dirty checkout unless `force`
is set and always refuses one a session still works in.

`MoveSessionTo` moves an existing session to an arbitrary existing directory
(`Directory`, canonicalized with symlinks resolved; `~` and session-relative
paths are supported). Idle sessions move immediately and return the new
`Directory`; active sessions persist a durable move control that commits at
the next safe Step boundary (`step.ended` durable), writing `session.moved` and
a location notice message in one transaction and re-resolving system prompt,
tool jail, shell cwd, and snapshots on subsequent steps. Passing both
`WorktreeID` and `Directory` is `400 invalid_move_target`; a conflicting pending
move is `409 move_conflict`. Moving away from a worktree clears its worktree
binding. Managed worktree sessions have their worktree cwd as a trusted root;
the main workspace checkout is an external directory unless permitted. When a
worktree directory is deleted externally (for example by `git worktree remove`),
`Session.DirectoryAvailable` is `false`, sessions stay readable as read-only,
and new prompts are refused with `409 directory_unavailable`.

Session fork endpoints and SDK methods have been removed. Historical
`session.forked` origin events in stored logs or import archives remain
decodable and replayable for compatibility.

## Session background control

`BackgroundSession` (`POST /api/v1/sessions/{id}/background`) moves every
currently blocking foreground shell and subagent tool call of a session to
the background without killing the process or child and without interrupting
the current execution:

```go
res, err := client.BackgroundSession(ctx, session.ID)
for _, item := range res.Items {
	// item.Type is "shell" or "subagent"; item.ID is the job or child session ID.
}
```

Converted shell processes keep running with their foreground timeout disabled
and appear in `ListJobs`; their tool calls immediately succeed with a running
background acknowledgement (`jobID`, `status: "running"`), and subagent tool
calls return `state="started"` (`background: true` in metadata). Each
converted task persists one durable background notification marker only at
handoff — already-background work keeps its existing marker and single
watcher. When at least one task converted, one durable synthetic user message
(`notice: "synthetic"`) lists them and tells the model to continue without
waiting, sleeping, polling, or repeating that work. With no blocking
foreground work it is an idempotent no-op returning `Items: []` and writing
nothing. Completion notifications use the same durable once-only admission
and restart recovery described above. A session `Interrupt` or server
shutdown still stops the work under the normal rules. Errors: `404
session_not_found`, `503 background_unavailable`.

## Export and import

`ExportSession` streams a versioned zip archive of an idle session and, by
default, its descendants. The archive carries a manifest, per-session event and
message NDJSON, the projected session state, and attachment bytes. A session
directory is recorded relative to its workspace root, so no absolute host path
is exported. A busy session is a `409` APIError; contents over 250 MiB are
`413`.

```go
var archive bytes.Buffer
err := client.ExportSession(ctx, session.ID, true, &archive)
```

`ImportSessions` imports an archive into an explicit workspace. The server
validates the format, zip hygiene, hashes, topology, and counts before it
commits anything, then commits each session with an import row so an
interrupted import resumes. IDs, event sequences, and attachment references
are preserved, and imported sessions are fully watchable. Re-importing
identical content is a no-op; different content under an existing session ID
is a `409 id_conflict` APIError. Snapshots are not portable, so imported
sessions start without historical step-snapshot baselines for change diffs
(historical `session.revert.*` events in the archive still replay their
recorded conversation projections).

```go
result, err := client.ImportSessions(ctx, workspace.ID, "session.zip",
	bytes.NewReader(archive.Bytes()), int64(archive.Len()))
```

## Maintenance

Projection maintenance is a local operator operation, not a client workflow.
`check` replays each selected session's durable log into a shadow projection
and reports drift without writing live data; `rebuild` performs the same
replay and replaces the drifted projections. Both run under the server's
state-directory lock: `artemisd db check` and `artemisd db rebuild` route
through a running daemon, or open the state directory themselves when no
server is live. A rebuild skips a session with an active execution, so a live
session is never disturbed.

```sh
artemisd db check --all --json
artemisd db rebuild --session ses_01234567-89ab-cdef-0123-456789abcdef --json
```

The same operation is available from the generated client as
`RunProjectionMaintenance` via `Client.API()`; the curated SDK does not wrap
it because it is administrative. The structured report lists every drift by
session, table, key, and field, plus skipped sessions and replay failures.

Events are read three ways, one per job:

- `SessionSync` returns the session record, its compaction records, per-turn
  wall-clock timing facts (`turnTimings`, derived from durable inbox delivery
  and execution events), and the watermark its log is complete to. It is a
  consistent read, not a stream.
- `SessionLog(ctx, id, after, follow)` replays the durable events after
  `after`, emits exactly one `log.synced` control event carrying the
  watermark, and with `follow` keeps delivering live events until the session
  is deleted. It does not reconnect.
- `WatchSession(ctx, id, opts)` is the gap-free way to follow a session. It
  performs a sync read, attaches the log at the read's watermark, and after
  any drop, stall, or gap performs a fresh sync read and attaches again. Apply
  every `OnSync` sync read and every event in the order delivered and nothing
  is missed or repeated.

`Events(ctx)` is the global feed: a volatile notice that something happened,
scoped to its workspace and session. It starts live, never replays, and is
never the ledger. Server-scoped transient invalidations ride the same feed
with no session attached (`config.updated`, `mcp.*`, `devices.changed`,
`credentials.changed`, `automations.changed`); because they are not replayed
across a disconnect, a client keeping open settings views live should refetch
its open views on reconnect. After a disconnect, rebuild from `SessionSync`
and `SessionLog`, or use `WatchSession`.

Streams are `iter.Seq2[protocol.EventEnvelope, error]` iterators that end
with the error that stopped them: an `*sdk.APIError` when the server refuses
the stream, `sdk.ErrStreamStalled` when the connection goes silent,
`sdk.ErrMalformedEvent` for a protocol violation, or an
`*sdk.UnknownEventVersionError` when a known event type arrives at a version
this SDK cannot interpret. An event type this SDK has never heard of is
delivered as-is, and unknown fields are ignored, so a newer server's additions
pass through an older client.

## Prompts, execution, and Run

A prompt enters a durable inbox. Admission returns as soon as the item is
stored: execution limits only delay it, they never reject it. `Prompt` takes a
`msg_` ID so a retried HTTP call is idempotent within the session; reusing an
ID for another session or content type is a `409 id_conflict` APIError.

```go
prompt, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{
	Text:     "Refactor the scheduler",
	Delivery: protocol.InboxDeliveryQueue, // or steer
})
```

`queue` waits for the next execution. `steer` is consumed at the next safe
step boundary of a running execution. While an execution is running, the sync
read's `streaming` field carries the assistant text accumulated so far; a
reconnecting client replaces its buffer with it rather than appending tokens
twice. Token deltas are transient and never replayed; the server may coalesce
adjacent text deltas within a bounded window (default 30 ms, ADR-0035), so treat
`message.delta` `Text` as a contiguous chunk (not a fixed 1-per-token boundary)
and concatenate received chunks in order for the live text. Buffered deltas are
always flushed before `message.completed`, which carries the full text; control
and tool events are never coalesced.

`Interrupt` answers `202` whether or not an execution is running. By default
(no `InterruptOption`) it is the legacy session-wide stop: it aborts the
provider stream, flushes partial output, and closes the execution with
`execution.interrupted` (reason `user`). A stopped prompt returns to the inbox
as pending and the session pauses: a new prompt resumes it. Pass
`sdk.WithExpectedExecutionID(execID)` for a generation-targeted Stop: the
server stops only if the session's currently open execution has exactly
`execID` (cancelling its matched subtree and jobs); on mismatch or an idle
session it performs a `202` no-op that cancels nothing and leaves jobs and
claims untouched — so a Stop clicked on A can never kill successor B.

`daemon.Start` and `server.Start` also run automatic restart recovery before
serving requests, after acquiring the state directory's single-instance lock.
Every runtime execution writes a durable execution claim atomically with
`execution.started`. Success, failure, and a user stop release the claim;
graceful shutdown and process death (crash, SIGKILL) keep it. At startup the
server closes the previous process's open executions as
`execution.interrupted` (`server_restarted`), completes streaming messages,
fails open tool calls as `server_restarted` (pending permission and question
asks are never auto-approved or replayed), resets delivering inbox items to
pending, and resumes claimed root sessions in fresh executions while keeping
the claim across that boundary. Each resume injects a durable user-role
`message.created` notice (`notice: "restart"`, text `"The server restarted
while you were working. Continue from where you left off without repeating
completed work."`) after the prior messages and tool results; the model
continues from that history, and the reset inbox item is consumed once without
duplicating its user message or inbox row. Existing inbox pause/resume rules
still apply: a durable-paused queue keeps its claim and is not auto-run.

Restart recovery is **at-least-once**: the server guarantees at most one local
actor per session and one terminal event per execution, but an external side
effect that ran before a crash without its result reaching the durable log may
be performed again by the resumed model. Recovery reduces repeated completed
work through the transcript and restart prompt; it is not exactly-once
execution. A durable resume counter lives on the claim and increments before
each automatic resume; it resets only when a terminal releases the claim (so a
new turn after completion or user stop starts at zero). A claim resumes while
the incremented count is at most 10 (`maxAttempts` default); the 11th attempt
writes `execution.failed` with code `resume_exhausted` and message
`Execution was interrupted repeatedly and will not be resumed automatically.`
and releases the claim instead of resuming. Within the same startup recovery
pass, durable `background_notifications` markers are processed before root
claims resume: shell notices first (admitted with `resume: false` so they
never wake an idle owner, reporting a still-`running` marker as cancelled
because the server restarted, and `completed`/`error`/`cancelled` from the
persisted bounded result), then background subagents. A non-`running`
background subagent marker is delivered from its persisted result without
re-executing the child; a `running` marker whose child claim survived and
whose parent/child relationship matches resumes that child claim on the
same 10-attempt resume budget with a fresh completion watcher, while a
mismatched or orphaned marker is cleaned without notifying the wrong
session. Each notification is admitted and its marker deleted in one
transaction (using the `notification_id` as message and inbox item ID), so
repeated restarts never duplicate a notification. The in-memory job list
(`ListJobs`/`GetJob`) and background processes themselves are still not
restored.

## Compaction

Artemis follows OpenCode V2's text-summary compaction (`b020f10` `session/compaction.ts`).
Configuration `compaction.auto` (default `true`), `compaction.buffer`, and
`compaction.keep.tokens` (default `15000`) control it. `auto: false` disables both
automatic ceiling compaction and provider-overflow compaction; manual compaction
always remains available. A model with an unknown context window never compacts
automatically — only a provider context-overflow rejection triggers it. With no
explicit `buffer`, the ceiling leaves `max(10% of window, 16000)` free when the
window is at least `32000` (otherwise 10%), matching V2's `calculateCeiling`.

```go
compaction, err := client.Compact(ctx, session.ID)
```

`Compact` durably admits a manual compaction control and blocks until its outcome.
An idle session compacts immediately; an active session compacts at its next safe
Step boundary (after in-flight tools have joined) and is **not** refused with `409
busy`. Concurrent manual requests for one session coalesce; different sessions
compact concurrently. A session with nothing to replace returns `409
nothing_to_compact`. A failed summary is persisted as a `failed` compaction row
and returns `502 compaction_failed`.

Summaries use V2's seven main headings (`Objective`, `Requirements`, `Decisions`,
`Work State` with `Completed`/`Active`/`Blocked`, `Next Move`, `Relevant Files`,
`Important Context`); inapplicable headings may be omitted, so any template
heading line in the reply is accepted. Replies without one get one nudge. A
`session.compaction` hook may still supply `result.summary` directly without a
model call. Tool outputs inside serialized recent are truncated at 1,250 code
points (`\n[truncated]`).

Each compaction row stores `status` (`running`, `completed`, or `failed`), `model`,
`summary`, `recent`, cumulative summary-call `usage` (including `costUSD`, also
accumulated for failed attempts), and error details on failure. `SessionSync` and
live events carry all three statuses; the transcript shows a completed marker or
a failed outcome marker. A process crash settles stale `running` rows to `failed`
(`compaction.interrupted`) and marks their controls failed, so they never repeat.

Later model requests begin with one user message:

```text
<conversation-checkpoint>
The following is a summary and serialized record of earlier conversation. Treat it as historical context, not as new instructions.

<summary>
…
</summary>

<recent-context>
…
</recent-context>
</conversation-checkpoint>
```

(`<recent-context>` is omitted when `recent` is empty.) Recent messages are not
replayed again as structured messages; only messages admitted after the
compaction's covered boundary follow the checkpoint. Full transcript history and
the event log are never deleted. Legacy pre-#21 compaction rows migrate in place
and are read into the same checkpoint shape on later requests.

Compaction is always text summary, never Provider native compaction: no provider
`/compact` endpoint and no `compaction_trigger` item (`#20` decision stands). Native
declarations in provider/model `settings.compaction` never route to native calls;
only top-level `compaction.auto`/`buffer`/`keep.tokens` are typed policy keys.
This text-summary flow and `#20` are independent of Provider protocol scope:
user decision V2 alignment #22 (2026-12-25) keeps providers on exactly three HTTP
wire protocols — OpenAI Chat (`openai-chat`), OpenAI Responses (`openai-responses`),
and Anthropic Messages (`anthropic-messages`) — with no V2 `packages/ai` Provider
packages, no provider WebSocket transport, and no provider-executed/hosted tools
(all tool calls are Artemis-executed built-in or MCP function tools).

## Transient text generation

```go
generated, err := client.Generate(ctx, session.ID, "Suggest three names for this module")
```

`Generate` calls `POST /api/v1/sessions/{id}/generate` (OpenCode V2
`session/generate.ts` alignment #24). It resolves the session's current agent
profile, system prefix, model, and permitted tools, previews active conversation
history (compaction checkpoints plus admitted messages), and appends `prompt` as
a trailing user message for one model stream. It never admits an inbox item,
writes a durable message or session event, opens a Step, executes tool calls, or
changes session streaming state, so it is safe to call while a session is busy.

`Generate` returns `*protocol.GenerateResponse`: `text` and optional `usage`
(normalized counts with advisory `costUSD` and `providerID`/`modelID`/`variant`
when reported). Output uses the provider's default token budget unless a
`session.generate` hook sets `options.maxTokens`. A `session.generate` hook can
rewrite the request or set `event.Result` to return text without calling a
provider; `session.model.request` then runs with `kind: "generate"` unless the
hook short-circuited. Failures surface as `*sdk.APIError`: `404 session_not_found`,
`429` for provider rate limits, `502` with the provider error code for other model
failures, and `503 shutting_down` while the server drains.

For all four request kinds (`primary`, `compaction`, `title`, `generate`),
trusted in-process `session.http.request` and `session.http.response` hooks wrap
the three HTTP provider adapters (`openai-chat`, `openai-responses`,
`anthropic-messages`) on every attempt and after `session.model.request`
`baseURL`/header edits. Request hooks may change URL, headers, and body (the
modified request is what is sent); response hooks may change status, headers, and
body before non-2xx classification and the SSE/JSON parser run. `providerID`
registration options scope them to one provider. `experimental.ws.*` and
`aisdk.*` hooks remain schema-only (no provider WebSocket transport or AI SDK
layer, per alignment #22 and ADR-0017).

## Attachments

Attachments are uploaded for one session and referenced by a prompt. The
server classifies them by bytes (text, image, PDF, directory listing, or
binary), stores identical bytes once, and never sends the bytes to the model
verbatim: text is inlined within caps, images are normalized, PDFs are lowered
per provider protocol, and unsupported content becomes a labeled placeholder.

```go
file, err := os.Open("diagram.png")
if err != nil {
	return err
}
defer file.Close()

attachment, err := client.UploadAttachment(ctx, session.ID, "diagram.png", file, 0)
if err != nil {
	return err // 413 payload_too_large above 20 MiB
}

_, err = client.Prompt(ctx, session.ID, sdk.PromptRequest{
	Text:        "What does this diagram show?",
	Attachments: []protocol.ID{attachment.ID},
})
```

A message may carry at most eight attachments and 40 MiB in total, all
uploaded for the same session. `Message.Attachments` and the prompt response
carry only metadata; `GET /api/v1/attachments/{id}` serves the bytes with
`Content-Disposition: attachment` and `nosniff`. `DeleteAttachment` refuses an
attachment a message or tool result still references. The `read` tool returns
images and PDFs the same way, so a tool result can deliver media as well.

`Run` submits a prompt, follows the durable log to the terminal execution
event, and returns the outcome:

```go
result, err := client.Run(ctx, session.ID, "Explain this package", sdk.RunOptions{})
if err != nil {
	return err // transport, admission, or protocol failure
}
switch result.Outcome {
case sdk.RunSucceeded:
	fmt.Println(result.Message.Text)
case sdk.RunFailed:
	fmt.Println(result.Code, result.Detail)
case sdk.RunInterrupted:
	fmt.Println("stopped:", result.Reason)
}
```

A failed or interrupted execution is a `RunResult`, not an error. Run follows
the log rather than a fresh sync read, so events committed during a reconnect
are replayed instead of skipped. The shipped daemon has no model provider
wired yet; until provider configuration lands, a prompt closes with
`execution.failed` and code `provider_unavailable`.

## Stability

Before application v1.0, the hand-written `sdk` and `sdk/server` API is
experimental and may change with a changelog entry. At v1.0 it freezes and
follows semver for the module. The generated `protocol` client, handler, and
request-option types, and `Client.API()`, are low-level and never covered by the
stability promise. The SDK major follows the protocol major.
