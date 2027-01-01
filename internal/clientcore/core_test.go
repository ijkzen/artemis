package clientcore_test

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
)

// emptySync is a sync read with no content at watermark 0.
func emptySync(session protocol.ID) *protocol.SessionSync {
	return &protocol.SessionSync{
		Session: protocol.Session{
			ID:          session,
			WorkspaceID: protocol.ID(testWorkspace),
			Directory:   "/repo",
			Status:      protocol.SessionStatusIdle,
			Created:     1,
			Updated:     1,
		},
		Messages:    []protocol.Message{},
		Watermark:   0,
		Inbox:       []protocol.InboxItem{},
		Questions:   []protocol.Question{},
		Todos:       []protocol.TodoItem{},
		Compactions: []protocol.Compaction{},
	}
}

func TestWorkspaceEventsUpdateAndDeleteClientState(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	repoRoot := filepath.FromSlash("/repo")
	newRoot := filepath.FromSlash("/new-repo")
	workspace := protocol.Workspace{ID: protocol.ID(testWorkspace), Root: repoRoot, Name: "repo", Revision: 1, Created: 1}
	fake.workspaces = []protocol.Workspace{workspace}
	sync := emptySync(protocol.ID(testSession))
	sync.Session.Directory = repoRoot
	fake.setSync(protocol.ID(testSession), sync)
	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	// Changing roots/primary via workspace.updated never rewrites a session's
	// cwd; only session.moved moves directories.
	primarySwitch := workspace
	primarySwitch.Root = newRoot
	primarySwitch.Name = "new-repo"
	primarySwitch.Revision = 2
	envelope := controlEvent(protocol.EventWorkspaceUpdated, protocol.WorkspaceUpdatedData{Workspace: primarySwitch}, "")
	envelope.WorkspaceID = protocol.NewOptID(workspace.ID)
	fake.publish(envelope)
	awaitCore(t, func() bool {
		workspaces := server.Workspaces()
		return len(workspaces) == 1 && workspaces[0].Revision == 2
	}, "the workspace roots update to arrive")
	if projection, ok := server.Session(protocol.ID(testSession)); !ok || projection.Session.Directory != repoRoot {
		t.Fatalf("workspace primary switch moved session directory to %+v (ok=%v), want %s", projection.Session.Directory, ok, repoRoot)
	}

	// Legacy relocation emits session.moved for rebased sessions, which drives
	// the client's directory change.
	movedEnv := controlEvent(protocol.EventSessionMoved, protocol.SessionMovedData{Directory: newRoot}, protocol.ID(testSession))
	movedEnv.WorkspaceID = protocol.NewOptID(workspace.ID)
	fake.publish(movedEnv)
	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		return ok && projection.Session.Directory == newRoot
	}, "the session.moved update to arrive")

	envelope = controlEvent(protocol.EventWorkspaceDeleted, protocol.WorkspaceDeletedData{WorkspaceID: testWorkspace}, "")
	envelope.WorkspaceID = protocol.NewOptID(workspace.ID)
	fake.publish(envelope)
	awaitCore(t, func() bool {
		_, ok := server.Session(protocol.ID(testSession))
		return len(server.Workspaces()) == 0 && !ok
	}, "the workspace deletion to arrive")
}

// TestCoreSyncReadBuildsTheProjection proves the sync read of a focused
// session becomes the session projection: session identity, watermark,
// messages, inbox, execution, and todos, visible through the core's read API
// with a revision bump and a subscriber notification.
func TestCoreSyncReadBuildsTheProjection(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), &protocol.SessionSync{
		Session: protocol.Session{
			ID:          protocol.ID(testSession),
			WorkspaceID: protocol.ID(testWorkspace),
			Directory:   "/repo",
			Title:       "the session",
			Status:      protocol.SessionStatusBusy,
			Created:     1,
			Updated:     5,
		},
		Watermark: 7,
		Messages: []protocol.Message{{
			ID:      protocol.ID(testMessage),
			Role:    protocol.MessageRoleUser,
			Text:    "hello",
			Status:  protocol.MessageStatusComplete,
			Created: 2,
		}},
		Inbox: []protocol.InboxItem{{
			ID:        protocol.ID(testMessage),
			MessageID: protocol.ID(testMessage),
			Delivery:  protocol.InboxDeliveryQueue,
			State:     protocol.InboxStatePending,
			Created:   2,
		}},
		Execution: protocol.NewOptExecutionState(protocol.ExecutionState{
			ID:      protocol.ID(testEvent),
			Status:  protocol.ExecutionStatusRunning,
			Started: 3,
		}),
		Streaming: protocol.NewOptActiveMessage(protocol.ActiveMessage{
			MessageID: protocol.ID(testMessage),
			Text:      "streaming text",
			Reasoning: protocol.NewOptString("streaming thought"),
		}),
		Questions:   []protocol.Question{},
		Todos:       []protocol.TodoItem{{ID: "todo_0192f3a0-7b1c-7d2e-8f3a-123456789ab", Content: "do it", Status: "pending"}},
		Compactions: []protocol.Compaction{},
	})

	core, server := newCore(t, fake, nil)
	revision := core.Revision()
	notify, stop := core.Subscribe()
	defer stop()
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	projection, ok := server.Session(protocol.ID(testSession))
	if !ok {
		t.Fatal("the focused session has no projection after its sync read")
	}
	if projection.Session.Title != "the session" || projection.Watermark != 7 {
		t.Errorf("projection session = %+v watermark = %d, want the synced session at watermark 7", projection.Session, projection.Watermark)
	}
	if len(projection.Messages) != 1 || projection.Messages[0].Text != "hello" {
		t.Errorf("messages = %+v, want the synced user message", projection.Messages)
	}
	if len(projection.Inbox) != 1 || projection.Inbox[0].Delivery != protocol.InboxDeliveryQueue {
		t.Errorf("inbox = %+v, want the synced item", projection.Inbox)
	}
	if projection.Execution == nil || projection.Execution.Status != protocol.ExecutionStatusRunning {
		t.Errorf("execution = %+v, want the running execution", projection.Execution)
	}
	if projection.Streaming == nil || projection.Streaming.Text != "streaming text" ||
		projection.Streaming.Reasoning.Or("") != "streaming thought" {
		t.Errorf("streaming = %+v, want the active message with its thought", projection.Streaming)
	}
	if len(projection.Todos) != 1 {
		t.Errorf("todos = %+v, want the synced list", projection.Todos)
	}
	if core.Revision() <= revision {
		t.Errorf("revision = %d, want a bump past %d after the sync read", core.Revision(), revision)
	}
	select {
	case <-notify:
	case <-time.After(time.Second):
		t.Error("no subscriber notification after the sync read")
	}
}

// TestCoreAppliesLedgerEvents proves a focused session's ledger reduces by
// (type, version) handlers: renames, messages, todos, executions, skills,
// and compactions land in the projection in event order.
func TestCoreAppliesLedgerEvents(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))

	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	// The ledger follows the sync read's watermark, so sequences start at 1.
	fake.publishLog(protocol.ID(testSession), durableEvent(protocol.EventSessionRenamed,
		protocol.SessionRenamedData{Title: "renamed"}, protocol.ID(testSession), 1, protocol.EventVersion1))
	fake.publishLog(protocol.ID(testSession), durableEvent(protocol.EventMessageCreated,
		protocol.MessageCreatedData{MessageID: testMessage, Role: protocol.MessageRoleUser, Text: "a prompt"},
		protocol.ID(testSession), 2, protocol.EventVersion1))
	fake.publishLog(protocol.ID(testSession), durableEvent(protocol.EventExecutionStarted,
		protocol.ExecutionStartedData{Model: "p/m"}, protocol.ID(testSession), 3, protocol.EventVersion1))
	fake.publishLog(protocol.ID(testSession), durableEvent(protocol.EventTodoUpdated,
		protocol.TodoUpdatedData{Todos: []protocol.TodoItemData{{ID: "t1", Content: "first", Status: "pending"}}},
		protocol.ID(testSession), 4, protocol.EventVersion1))
	fake.publishLog(protocol.ID(testSession), durableEvent(protocol.EventSessionSkillActivated,
		protocol.SessionSkillActivatedData{SkillID: "commit"}, protocol.ID(testSession), 5, protocol.EventVersion1))
	fake.publishLog(protocol.ID(testSession), durableEvent(protocol.EventSessionCompacted,
		protocol.SessionCompactedData{
			CompactionID: "cmp_0192f3a0-7b1c-7d2e-8f3a-123456789abc", Agent: "compaction",
			Trigger: protocol.CompactionTriggerManual, Summary: "the summary",
			FirstKeptMessageID: testMessage, SummarizedThroughMessageID: testMessage,
			BeforeTokens: 100, AfterTokens: 50,
		}, protocol.ID(testSession), 6, protocol.EventVersion1))
	fake.publishLog(protocol.ID(testSession), durableEvent(protocol.EventExecutionSucceeded,
		protocol.ExecutionSucceededData{}, protocol.ID(testSession), 7, protocol.EventVersion1))

	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		return ok &&
			projection.Session.Title == "renamed" &&
			len(projection.Messages) == 1 && projection.Messages[0].Text == "a prompt" &&
			len(projection.Todos) == 1 && projection.Todos[0].Content == "first" &&
			projection.Skill == "commit" &&
			len(projection.Compactions) == 1 &&
			projection.Execution != nil && projection.Execution.Status == protocol.ExecutionStatusSucceeded &&
			projection.Session.Status == protocol.SessionStatusIdle &&
			projection.Watermark == 7
	}, "the reduced projection")

	projection, _ := server.Session(protocol.ID(testSession))
	if projection.Execution == nil || projection.Execution.Status != protocol.ExecutionStatusSucceeded {
		t.Errorf("execution = %+v, want the succeeded execution", projection.Execution)
	}
	if projection.Session.Status != protocol.SessionStatusIdle {
		t.Errorf("session status = %s, want idle after the execution closed", projection.Session.Status)
	}
	if projection.Watermark != 7 {
		t.Errorf("watermark = %d, want the last applied durable sequence", projection.Watermark)
	}
}

// TestCoreReducesSessionAgentChanged proves an agent switch lands in the
// session projection the way a model change does, so the picker shows the
// session's live profile.
func TestCoreReducesSessionAgentChanged(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))

	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	fake.publishLog(protocol.ID(testSession), durableEvent(protocol.EventSessionAgentChanged,
		protocol.SessionAgentChangedData{Agent: "plan"}, protocol.ID(testSession), 1, protocol.EventVersion1))

	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		if !ok {
			return false
		}
		agent, set := projection.Session.AgentID.Get()
		return set && agent == "plan"
	}, "the reduced agent change")

	// An empty selection clears the session's profile: the picker's
	// session-less display is the truth then.
	fake.publishLog(protocol.ID(testSession), durableEvent(protocol.EventSessionAgentChanged,
		protocol.SessionAgentChangedData{Agent: ""}, protocol.ID(testSession), 2, protocol.EventVersion1))
	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		if !ok {
			return false
		}
		agent, _ := projection.Session.AgentID.Get()
		return agent == ""
	}, "the cleared agent")
}

// TestCoreReducesToolCallsAndReasoning proves a tool call and its terminal
// fact reduce into the assistant message they belong to, in call order, and
// that the completed message's reasoning lands on it without losing the
// calls the log already applied.
func TestCoreReducesToolCallsAndReasoning(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))

	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	// The ledger follows the sync read's watermark, so sequences start at 1.
	fake.publishLog(protocol.ID(testSession), durableEvent(protocol.EventMessageStarted,
		protocol.MessageStartedData{MessageID: testMessage, Step: 1}, protocol.ID(testSession), 1, protocol.EventVersion1))
	fake.publishLog(protocol.ID(testSession), durableEvent(protocol.EventToolCalled,
		protocol.ToolCalledData{ToolCallID: "call_a", Tool: "read", Title: "Read a.go",
			Input: json.RawMessage(`{"path":"a.go"}`), MessageID: testMessage},
		protocol.ID(testSession), 2, protocol.EventVersion1))
	fake.publishLog(protocol.ID(testSession), durableEvent(protocol.EventToolSuccess,
		protocol.ToolSuccessData{ToolCallID: "call_a", Tool: "read",
			Content:    []protocol.ToolContentPart{{Type: "text", Text: "content"}},
			DurationMs: 9,
		}, protocol.ID(testSession), 3, protocol.EventVersion1))
	fake.publishLog(protocol.ID(testSession), durableEvent(protocol.EventMessageCompleted,
		protocol.MessageCompletedData{MessageID: testMessage, Text: "done",
			Reasoning: []protocol.MessageReasoningData{{Text: "why", DurationMs: 2500}},
		}, protocol.ID(testSession), 4, protocol.EventVersion1))

	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		if !ok || len(projection.Messages) != 1 {
			return false
		}
		message := projection.Messages[0]
		return message.Text == "done" &&
			len(message.Reasoning) == 1 && message.Reasoning[0].Text == "why" &&
			len(message.ToolCalls) == 1 && message.ToolCalls[0].Status == protocol.ToolCallStatusSuccess
	}, "the reduced tool call and reasoning")

	projection, _ := server.Session(protocol.ID(testSession))
	message := projection.Messages[0]
	if len(message.ToolCalls) != 1 {
		t.Fatalf("toolCalls = %+v, want the one call", message.ToolCalls)
	}
	call := message.ToolCalls[0]
	if call.ToolCallID != "call_a" || call.Tool != "read" {
		t.Errorf("call identity = %+v, want call_a/read", call)
	}
	if !call.Title.Set || call.Title.Value != "Read a.go" {
		t.Errorf("call title = %+v, want Read a.go", call.Title)
	}
	if !call.Input.Set {
		t.Errorf("call input is not set: %+v", call)
	}
	if len(call.Content) != 1 || !call.Content[0].Text.Set || call.Content[0].Text.Value != "content" {
		t.Errorf("call content = %+v, want the text part", call.Content)
	}
	if !call.DurationMs.Set || call.DurationMs.Value != 9 {
		t.Errorf("call duration = %+v, want 9", call.DurationMs)
	}
	if len(message.Reasoning) != 1 || message.Reasoning[0].Text != "why" {
		t.Errorf("reasoning = %+v, want the reasoning text", message.Reasoning)
	}
	if got := message.Reasoning[0].DurationMs.Or(0); got != 2500 {
		t.Errorf("reasoning duration = %d, want the event's 2500 ms", got)
	}
}

// Streamed reasoning and text accumulate on the active message, so a client
// joining mid-thought renders the thought while it arrives.
func TestCoreAccumulatesStreamedReasoning(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	fake.publish(controlEvent(protocol.EventMessageReasoning,
		protocol.MessageReasoningDeltaData{MessageID: testMessage, Text: "think "}, protocol.ID(testSession)))
	fake.publish(controlEvent(protocol.EventMessageReasoning,
		protocol.MessageReasoningDeltaData{MessageID: testMessage, Text: "hard"}, protocol.ID(testSession)))
	fake.publish(controlEvent(protocol.EventMessageDelta,
		protocol.MessageDeltaData{MessageID: testMessage, Text: "answer"}, protocol.ID(testSession)))

	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		return ok && projection.Streaming != nil &&
			projection.Streaming.Reasoning.Or("") == "think hard" &&
			projection.Streaming.Text == "answer"
	}, "the streamed reasoning and text")
}

// The transient session.compacting event drives the projection's active
// compaction status, and the durable session.compacted record clears it even
// when the stop event is missed.
func TestCoreTracksActiveCompaction(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	fake.publish(controlEvent(protocol.EventSessionCompacting,
		protocol.SessionCompactingData{Active: true, Trigger: protocol.CompactionTriggerManual},
		protocol.ID(testSession)))
	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		return ok && projection.Compacting != nil &&
			projection.Compacting.Trigger == protocol.CompactionTriggerManual
	}, "the active compaction status to arrive")

	fake.publish(controlEvent(protocol.EventSessionCompacting,
		protocol.SessionCompactingData{Active: false}, protocol.ID(testSession)))
	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		return ok && projection.Compacting == nil
	}, "the active compaction status to clear")

	fake.publish(controlEvent(protocol.EventSessionCompacting,
		protocol.SessionCompactingData{Active: true, Trigger: protocol.CompactionTriggerAuto},
		protocol.ID(testSession)))
	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		return ok && projection.Compacting != nil
	}, "a second active compaction status to arrive")

	fake.publishLog(protocol.ID(testSession), durableEvent(protocol.EventSessionCompacted,
		protocol.SessionCompactedData{
			CompactionID: "cmp_0192f3a0-7b1c-7d2e-8f3a-123456789abc", Agent: "compaction",
			Trigger: protocol.CompactionTriggerManual, Summary: "the summary",
			FirstKeptMessageID: testMessage, SummarizedThroughMessageID: testMessage,
			BeforeTokens: 100, AfterTokens: 50,
		}, protocol.ID(testSession), 1, protocol.EventVersion1))
	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		return ok && projection.Compacting == nil && len(projection.Compactions) == 1
	}, "the durable compaction to clear the active status")
}

// TestCoreDeduplicatesDurableEventsAcrossFeedAndLedger proves a durable event
// delivered through both the global feed and the session ledger applies once:
// the message is not doubled and the sequence does not regress.
func TestCoreDeduplicatesDurableEventsAcrossFeedAndLedger(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))

	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	envelope := durableEvent(protocol.EventMessageCreated,
		protocol.MessageCreatedData{MessageID: testMessage, Role: protocol.MessageRoleUser, Text: "once"},
		protocol.ID(testSession), 1, protocol.EventVersion1)
	fake.publishBoth(protocol.ID(testSession), envelope)

	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		return ok && len(projection.Messages) == 1
	}, "the message to arrive")

	// A redelivery of the same durable sequence is a no-op.
	fake.publishBoth(protocol.ID(testSession), envelope)
	awaitCore(t, func() bool {
		projection, _ := server.Session(protocol.ID(testSession))
		return len(projection.Messages) == 1
	}, "the message to stay single")

	projection, _ := server.Session(protocol.ID(testSession))
	if projection.Messages[0].Text != "once" || projection.Watermark != 1 {
		t.Errorf("projection = %+v, want one message and watermark 1", projection.Messages)
	}
}

// TestCoreDeduplicatesTransientEventsAcrossFeedAndLedger proves a transient
// delta delivered through both the global feed and the session ledger applies
// once: the same chunk is not appended twice and strewn through the reply.
func TestCoreDeduplicatesTransientEventsAcrossFeedAndLedger(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))

	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	delta := controlEvent(protocol.EventMessageDelta,
		protocol.MessageDeltaData{MessageID: testMessage, Text: "once"}, protocol.ID(testSession))
	fake.publish(delta)
	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		return ok && projection.Streaming != nil && projection.Streaming.Text == "once"
	}, "the feed delta to arrive")

	// The ledger carries the same event, followed by the next chunk. Only the
	// next chunk may be appended: a duplicate turns the text into
	// "onceoncetwice" and never reaches "oncetwice".
	fake.publishLog(protocol.ID(testSession), delta)
	next := controlEvent(protocol.EventMessageDelta,
		protocol.MessageDeltaData{MessageID: testMessage, Text: "twice"}, protocol.ID(testSession))
	fake.publishLog(protocol.ID(testSession), next)
	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		return ok && projection.Streaming != nil && projection.Streaming.Text == "oncetwice"
	}, "the next chunk without the duplicated delta")

	// Reasoning deltas accumulate the same way and dedupe by the same ID.
	reasoning := controlEvent(protocol.EventMessageReasoning,
		protocol.MessageReasoningDeltaData{MessageID: testMessage, Text: "think"}, protocol.ID(testSession))
	fake.publish(reasoning)
	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		return ok && projection.Streaming != nil && projection.Streaming.Reasoning.Or("") == "think"
	}, "the feed reasoning delta to arrive")
	fake.publishLog(protocol.ID(testSession), reasoning)
	nextReasoning := controlEvent(protocol.EventMessageReasoning,
		protocol.MessageReasoningDeltaData{MessageID: testMessage, Text: " again"}, protocol.ID(testSession))
	fake.publishLog(protocol.ID(testSession), nextReasoning)
	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		return ok && projection.Streaming != nil && projection.Streaming.Reasoning.Or("") == "think again"
	}, "the next reasoning chunk without the duplicate")
}

// TestCoreIgnoresLateTransientDeltaAfterCompletion proves a delta duplicate
// that arrives after the message completed does not reopen the streaming view
// and overwrite the completed reply with a fragment, and proves the started
// event a mid-stream join's ledger replays after its feed delta keeps the
// text the client already streamed instead of wiping it.
func TestCoreIgnoresLateTransientDeltaAfterCompletion(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))

	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	// The client joins mid-stream: the feed carries the delta before the
	// session's log stream has replayed the message's started event.
	delta := controlEvent(protocol.EventMessageDelta,
		protocol.MessageDeltaData{MessageID: testMessage, Text: "half"}, protocol.ID(testSession))
	fake.publish(delta)
	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		return ok && projection.Streaming != nil && projection.Streaming.Text == "half"
	}, "the streaming delta to arrive")

	fake.publishLog(protocol.ID(testSession), durableEvent(protocol.EventMessageStarted,
		protocol.MessageStartedData{MessageID: testMessage, Step: 1}, protocol.ID(testSession), 1, protocol.EventVersion1))
	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		return ok && projection.Streaming != nil && projection.Streaming.Text == "half" &&
			len(projection.Messages) == 1 && projection.Messages[0].ID == protocol.ID(testMessage)
	}, "the late started event to leave the streamed text in place")

	fake.publishLog(protocol.ID(testSession), durableEvent(protocol.EventMessageCompleted,
		protocol.MessageCompletedData{MessageID: testMessage, Text: "the full reply"},
		protocol.ID(testSession), 2, protocol.EventVersion1))
	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		return ok && projection.Streaming == nil && len(projection.Messages) == 1 &&
			projection.Messages[0].Text == "the full reply"
	}, "the completed message to replace the streaming view")

	// The duplicate delta follows on the log. A later durable event on the
	// same stream lets the test wait until it has been processed.
	fake.publishLog(protocol.ID(testSession), delta)
	fake.publishLog(protocol.ID(testSession), durableEvent(protocol.EventSessionRenamed,
		protocol.SessionRenamedData{Title: "settled"}, protocol.ID(testSession), 3, protocol.EventVersion1))
	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		return ok && projection.Session.Title == "settled"
	}, "the late duplicate delta to be processed")

	projection, _ := server.Session(protocol.ID(testSession))
	if projection.Streaming != nil {
		t.Errorf("streaming = %+v, want nil after the message completed", projection.Streaming)
	}
	if len(projection.Messages) != 1 || projection.Messages[0].Text != "the full reply" {
		t.Errorf("messages = %+v, want the completed reply intact", projection.Messages)
	}
}

// TestCoreUnknownVersionMarksTheSessionStale proves a known event type at an
// unknown version makes the session stale instead of crashing or guessing.
func TestCoreUnknownVersionMarksTheSessionStale(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))

	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	fake.publishLog(protocol.ID(testSession), durableEvent(protocol.EventSessionRenamed,
		map[string]any{"title": "uninterpretable"}, protocol.ID(testSession), 1, 99))

	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		return ok && projection.Stale
	}, "the session to become stale")

	projection, _ := server.Session(protocol.ID(testSession))
	if projection.Session.Title != "" {
		t.Errorf("title = %q, want the uninterpretable event to not be applied", projection.Session.Title)
	}
}

// TestCoreSkipsUnknownEventTypes proves an event type this build does not
// know is skipped without crashing or stale-marking: unknown types are
// forward-compatible additions, unlike unknown versions.
func TestCoreSkipsUnknownEventTypes(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))

	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	fake.publishLog(protocol.ID(testSession), durableEvent("future.event",
		map[string]any{"anything": true}, protocol.ID(testSession), 1, protocol.EventVersion1))
	fake.publishLog(protocol.ID(testSession), durableEvent(protocol.EventSessionRenamed,
		protocol.SessionRenamedData{Title: "after"}, protocol.ID(testSession), 2, protocol.EventVersion1))

	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		return ok && projection.Session.Title == "after" && !projection.Stale
	}, "the known event to apply after the unknown one")
}

// TestCoreUnfocusedSessionsKeepSummariesOnly proves a session that is not
// focused has no projection: its feed events do not build one, while the
// summary list stays available and summary-level facts (a rename) still land.
func TestCoreUnfocusedSessionsKeepSummariesOnly(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSummaries([]protocol.Session{{
		ID:          protocol.ID(testSession2),
		WorkspaceID: protocol.ID(testWorkspace),
		Directory:   "/repo",
		Title:       "unfocused",
		Status:      protocol.SessionStatusIdle,
		Created:     1,
		Updated:     2,
	}})
	fake.setSync(protocol.ID(testSession2), emptySync(protocol.ID(testSession2)))

	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession)) // a different session is focused

	// Feed events for the unfocused session: a durable message, then a rename.
	fake.publish(durableEvent(protocol.EventMessageCreated,
		protocol.MessageCreatedData{MessageID: testMessage, Role: protocol.MessageRoleUser, Text: "background"},
		protocol.ID(testSession2), 1, protocol.EventVersion1))
	fake.publish(durableEvent(protocol.EventSessionRenamed,
		protocol.SessionRenamedData{Title: "renamed unfocused"},
		protocol.ID(testSession2), 2, protocol.EventVersion1))

	awaitCore(t, func() bool {
		for _, summary := range server.Summaries() {
			if summary.ID == protocol.ID(testSession2) && summary.Title == "renamed unfocused" {
				return true
			}
		}
		return false
	}, "the summary rename")

	if _, ok := server.Session(protocol.ID(testSession2)); ok {
		t.Error("an unfocused session built a projection from its feed events")
	}
}

// TestCoreFocusedSyncAddsItsSummary protects a session a shell creates and
// focuses before its session.created event is applied: the focused event path
// has no summary case, so the sync read must insert the row.
func TestCoreFocusedSyncAddsItsSummary(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))

	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	awaitCore(t, func() bool {
		for _, summary := range server.Summaries() {
			if summary.ID == protocol.ID(testSession) {
				return true
			}
		}
		return false
	}, "the focused session's summary row")
}

// TestCoreFocusChangeDropsUnfocusedProjections proves focusing away from a
// session drops its projection: memory goes with the focus, and the summary
// stays.
func TestCoreFocusChangeDropsUnfocusedProjections(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))

	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))
	awaitCore(t, func() bool {
		_, ok := server.Session(protocol.ID(testSession))
		return ok
	}, "the projection to build")

	if err := server.SetFocus(nil); err != nil {
		t.Fatalf("SetFocus(nil): %v", err)
	}
	awaitCore(t, func() bool {
		_, ok := server.Session(protocol.ID(testSession))
		return !ok
	}, "the projection to drop")
}

// TestCoreServersListInAttachOrder proves Servers() lists the attached
// servers in attach order: a detached server leaves the list, a re-attached
// one joins at the end, and a refused attach never takes a slot.
func TestCoreServersListInAttachOrder(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	core := clientcore.NewCore(clientcore.CoreConfig{})
	t.Cleanup(func() { _ = core.Close() })

	attach := func(id string) {
		t.Helper()
		if _, err := core.Attach(id, clientkit.ConnectionConfig{
			Endpoint:  "http://artemis.invalid",
			Pin:       testPin,
			Tokens:    clientkit.StaticToken("test-token"),
			Transport: clientkit.NewHandlerTransport(fake),
		}); err != nil {
			t.Fatalf("attach %s: %v", id, err)
		}
	}
	attach("srvA")
	attach("srvB")
	attach("srvC")
	if got, want := core.Servers(), []string{"srvA", "srvB", "srvC"}; !slices.Equal(got, want) {
		t.Fatalf("Servers() = %v, want the attach order %v", got, want)
	}

	core.Detach("srvB")
	if got, want := core.Servers(), []string{"srvA", "srvC"}; !slices.Equal(got, want) {
		t.Fatalf("Servers() after detach = %v, want %v", got, want)
	}

	attach("srvD")
	if got, want := core.Servers(), []string{"srvA", "srvC", "srvD"}; !slices.Equal(got, want) {
		t.Fatalf("Servers() after re-attach = %v, want %v", got, want)
	}

	// A duplicate attach fails and leaves the order untouched.
	if _, err := core.Attach("srvA", clientkit.ConnectionConfig{
		Endpoint:  "http://artemis.invalid",
		Pin:       testPin,
		Tokens:    clientkit.StaticToken("test-token"),
		Transport: clientkit.NewHandlerTransport(fake),
	}); err != clientcore.ErrServerAttached {
		t.Fatalf("duplicate attach error = %v, want ErrServerAttached", err)
	}
	if got, want := core.Servers(), []string{"srvA", "srvC", "srvD"}; !slices.Equal(got, want) {
		t.Fatalf("Servers() after a refused attach = %v, want %v", got, want)
	}
}

// TestCoreKeepsFeedStreamedTextAcrossTheLedgerStartedEvent proves a delta
// the feed delivered before the ledger's durable started event survives it:
// the durable event may not reset the streaming view whose ledger copy the
// transient dedupe can never replay.
func TestCoreKeepsFeedStreamedTextAcrossTheLedgerStartedEvent(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))

	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	// The feed's delta lands first: the streaming view opens with the text.
	delta := controlEvent(protocol.EventMessageDelta,
		protocol.MessageDeltaData{MessageID: testMessage, Text: "half"}, protocol.ID(testSession))
	fake.publish(delta)
	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		return ok && projection.Streaming != nil && projection.Streaming.Text == "half"
	}, "the feed delta to arrive")

	// The ledger's durable started event follows. It applies — the message
	// record goes streaming — and the text the feed already carried stays.
	fake.publishLog(protocol.ID(testSession), durableEvent(protocol.EventMessageStarted,
		protocol.MessageStartedData{MessageID: testMessage, Step: 1}, protocol.ID(testSession), 1, protocol.EventVersion1))
	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		return ok && len(projection.Messages) == 1 &&
			projection.Messages[0].Status == protocol.MessageStatusStreaming
	}, "the started event to apply")

	projection, _ := server.Session(protocol.ID(testSession))
	if projection.Streaming == nil || projection.Streaming.Text != "half" {
		t.Errorf("streaming = %+v, want the feed's text kept", projection.Streaming)
	}
}
