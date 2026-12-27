package agent_test

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// toolOutputNamesDir reports whether tool output names dir. Git Bash on
// Windows prints MSYS drive paths (/c/Users/...) for pwd, so accept that exact
// translation alongside the native path.
func toolOutputNamesDir(output, dir string) bool {
	if strings.Contains(output, dir) {
		return true
	}
	if runtime.GOOS != "windows" {
		return false
	}
	volume := filepath.VolumeName(dir)
	if len(volume) != 2 || volume[1] != ':' {
		return false
	}
	msys := "/" + strings.ToLower(volume[:1]) + filepath.ToSlash(dir[len(volume):])
	return strings.Contains(strings.ToLower(output), strings.ToLower(msys))
}

func canonicalDir(t *testing.T, dir string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatalf("EvalSymlinks(%s): %v", dir, err)
	}
	return resolved
}

func countSessionEvents(t *testing.T, store *state.Store, sessionID, eventType string) int {
	t.Helper()
	events, err := store.ReadEvents(context.Background(), sessionID, 0, math.MaxInt64, math.MaxInt64)
	if err != nil {
		t.Fatalf("ReadEvents: %v", err)
	}
	count := 0
	for _, ev := range events {
		if ev.Type == eventType {
			count++
		}
	}
	return count
}

func countNoticeMessages(t *testing.T, store *state.Store, sessionID, notice string) int {
	t.Helper()
	events, err := store.ReadEvents(context.Background(), sessionID, 0, math.MaxInt64, math.MaxInt64)
	if err != nil {
		t.Fatalf("ReadEvents: %v", err)
	}
	count := 0
	for _, ev := range events {
		if ev.Type != protocol.EventMessageCreated {
			continue
		}
		decoded, decErr := protocol.DecodeEventData(ev.Type, ev.Version, ev.Data)
		if decErr != nil {
			t.Fatalf("decode message.created: %v", decErr)
		}
		if decoded.(*protocol.MessageCreatedData).Notice == notice {
			count++
		}
	}
	return count
}

// A blocking foreground subagent is registered for handoff: BackgroundSession
// persists its marker, unblocks the tool with state=started, keeps the child
// running, lets the parent's model continue to its next step, and delivers one
// completion notification later.
func TestForegroundSubagentHandoffKeepsChildRunningAndNotifiesOnce(t *testing.T) {
	t.Parallel()

	store, _, session := openStore(t)
	profiles := contractBuiltinProfiles(t)
	ctx := context.Background()

	childEntered := make(chan struct{})
	childRelease := make(chan struct{})
	parentStep2 := make(chan provider.Request, 8)
	var childOnce, releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(childRelease) }) })

	model := &contractProvider{fn: func(ctx context.Context, req provider.Request) ([]provider.Event, error) {
		if strings.HasPrefix(req.System, "CHILD_SYS") {
			childOnce.Do(func() { close(childEntered) })
			select {
			case <-childRelease:
				return contractTextEvents("child handoff final answer"), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		toolResults := 0
		for _, msg := range req.Messages {
			if msg.Role == provider.RoleTool {
				toolResults++
			}
		}
		if toolResults == 0 {
			return contractToolEvents(provider.ToolCall{
				ID: "call_fg_sub", Name: "subagent",
				Input: `{"agent":"general","description":"fg subagent task","prompt":"work until released"}`,
			}), nil
		}
		select {
		case parentStep2 <- req:
		default:
		}
		return contractTextEvents("parent continued without child"), nil
	}}

	runtime := startContractRuntime(t, store, model, profiles, func(opts *agent.Options) {
		opts.SystemPrompt = func(ctx context.Context, turn agent.TurnRequest) (*agent.TurnContext, error) {
			s, err := store.GetSession(ctx, turn.SessionID)
			if err != nil {
				return nil, err
			}
			system := "PARENT_SYS"
			if s.ParentID != "" {
				system = "CHILD_SYS"
			}
			return &agent.TurnContext{System: system, Model: "p/model"}, nil
		}
	})

	promptSession(t, store, runtime, session, "delegate in foreground")
	select {
	case <-childEntered:
	case <-time.After(10 * time.Second):
		t.Fatal("child provider never started")
	}
	if markers, err := store.ListBackgroundNotifications(ctx); err != nil || len(markers) != 0 {
		t.Fatalf("foreground subagent persisted marker before handoff: %+v (%v)", markers, err)
	}

	items, err := runtime.BackgroundSession(ctx, session.ID)
	if err != nil || len(items) != 1 || items[0].Type != protocol.BackgroundWorkItemTypeSubagent {
		t.Fatalf("BackgroundSession = %+v, %v; want one subagent item", items, err)
	}
	childID := items[0].ID

	var stepReq provider.Request
	select {
	case stepReq = <-parentStep2:
	case <-time.After(10 * time.Second):
		t.Fatal("parent model did not continue while child still running")
	}
	// Child provider is still blocked on childRelease, so it was never killed
	// or interrupted by the handoff.
	if !runtime.Active(childID) {
		t.Fatal("child actor not active after handoff")
	}
	foundStartedTool := false
	foundSynthetic := false
	for _, msg := range stepReq.Messages {
		if msg.Role == provider.RoleTool && strings.Contains(msg.Text, `state="started"`) {
			foundStartedTool = true
		}
		if msg.Role == provider.RoleUser && strings.Contains(msg.Text, "Backgrounded work:") {
			foundSynthetic = strings.Contains(msg.Text, "- subagent: fg subagent task") &&
				strings.Contains(msg.Text, "Do not wait, sleep, poll") &&
				strings.Contains(msg.Text, "Do not repeat")
		}
	}
	if !foundStartedTool || !foundSynthetic {
		t.Fatalf("parent step 2 missing started tool (%v) or synthetic prompt (%v): %+v",
			foundStartedTool, foundSynthetic, stepReq.Messages)
	}
	if countNoticeMessages(t, store, session.ID, protocol.MessageNoticeSynthetic) != 1 {
		t.Fatal("synthetic prompt message was not durable with synthetic notice")
	}

	// A second call finds no foreground blocker (child is already background)
	// and must be a no-op without another marker or synthetic prompt.
	again, err := runtime.BackgroundSession(ctx, session.ID)
	if err != nil || len(again) != 0 {
		t.Fatalf("second BackgroundSession = %+v, %v; want empty no-op", again, err)
	}
	if countNoticeMessages(t, store, session.ID, protocol.MessageNoticeSynthetic) != 1 {
		t.Fatal("second BackgroundSession injected another synthetic prompt")
	}

	releaseOnce.Do(func() { close(childRelease) })
	notices := waitForMessagesContaining(t, store, session.ID, "child handoff final answer", 1)
	deadline := time.Now().Add(5 * time.Second)
	for {
		markers, listErr := store.ListBackgroundNotifications(ctx)
		if listErr == nil && len(markers) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("background subagent marker not cleared after delivery: %+v", markers)
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Give any duplicate delivery a chance to appear, then assert exact once.
	time.Sleep(100 * time.Millisecond)
	messages, err := store.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	subNotes := 0
	for _, m := range messages {
		if m.Role == protocol.MessageRoleUser && strings.Contains(m.Text, `<subagent id="`+childID) {
			subNotes++
		}
	}
	if subNotes != 1 || len(notices) < 1 {
		t.Fatalf("subagent completion notes = %d (containing notes %d), want exactly 1", subNotes, len(notices))
	}
}

// With no blocking foreground work BackgroundSession is an idempotent no-op.
func TestBackgroundSessionWithoutWorkIsIdempotentNoOp(t *testing.T) {
	t.Parallel()

	store, _, session := openStore(t)
	model := contractTextProvider{}
	runtime := startRuntime(t, store, model, nil)
	for i := 0; i < 2; i++ {
		items, err := runtime.BackgroundSession(context.Background(), session.ID)
		if err != nil || len(items) != 0 {
			t.Fatalf("BackgroundSession no-op #%d = %+v, %v", i, items, err)
		}
	}
	messages, err := store.ListMessages(context.Background(), session.ID)
	if err != nil || len(messages) != 0 {
		t.Fatalf("no-op BackgroundSession wrote messages: %+v, %v", messages, err)
	}
	if markers, err := store.ListBackgroundNotifications(context.Background()); err != nil || len(markers) != 0 {
		t.Fatalf("no-op BackgroundSession left markers: %+v, %v", markers, err)
	}
}

type contractTextProvider struct{}

func (contractTextProvider) Stream(context.Context, provider.Request) (provider.Stream, error) {
	return &contractStream{events: contractTextEvents("ok")}, nil
}

type channelGateTool struct {
	started  chan struct{}
	release  chan struct{}
	once     sync.Once
	toolType string
}

func (g *channelGateTool) Name() string        { return g.toolType }
func (g *channelGateTool) Description() string { return "Blocks until released by the test." }
func (g *channelGateTool) InputSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{}}`)
}
func (g *channelGateTool) Prepare(json.RawMessage, *tool.Env) (*tool.Plan, error) {
	return &tool.Plan{
		Run: func(ctx context.Context) (*tool.Result, error) {
			g.once.Do(func() { close(g.started) })
			select {
			case <-g.release:
				return &tool.Result{Content: []protocol.ToolContentPart{{Type: "text", Text: "gate complete"}}}, nil
			case <-ctx.Done():
				return nil, &tool.Error{Type: "aborted", Message: "gate cancelled"}
			}
		},
	}, nil
}

// An active move control never executes while a Step's tool is still running;
// it commits after step.ended and before the next Step, so system prompt,
// tool jail (read), and shell default cwd all use the new directory.
func TestActiveMoveWaitsForStepBoundaryAndAppliesNewCwdEverywhere(t *testing.T) {
	t.Parallel()

	store, _, session := openStore(t)
	ctx := context.Background()
	newDir := canonicalDir(t, t.TempDir())
	if err := os.WriteFile(filepath.Join(newDir, "marker.txt"), []byte("content-in-new-dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(session.Directory, "marker.txt"), []byte("content-in-old-dir"), 0o600); err != nil {
		t.Fatal(err)
	}

	gate := &channelGateTool{started: make(chan struct{}), release: make(chan struct{}), toolType: "gateblock"}
	tools := tool.NewRuntime(tool.Options{
		Gate:  allowAll{},
		Tools: []tool.Tool{gate, &tool.Read{}, &tool.Shell{}},
	})
	var closeTransportCalls atomic.Int32
	closedTransport := make(chan string, 4)

	model := &contractProvider{fn: func(ctx context.Context, req provider.Request) ([]provider.Event, error) {
		toolResults := 0
		for _, msg := range req.Messages {
			if msg.Role == provider.RoleTool {
				toolResults++
			}
		}
		switch toolResults {
		case 0:
			return contractToolEvents(provider.ToolCall{ID: "c_gate", Name: "gateblock", Input: `{}`}), nil
		case 1:
			if !strings.Contains(req.System, newDir) {
				return nil, &provider.Error{Code: "test_assertion", Message: "step 2 system prompt lacks new directory: " + req.System}
			}
			return contractToolEvents(
				provider.ToolCall{ID: "c_read", Name: "read", Input: `{"path":"marker.txt"}`},
				provider.ToolCall{ID: "c_pwd", Name: "shell", Input: `{"command":"pwd"}`},
			), nil
		default:
			var texts []string
			for _, msg := range req.Messages {
				if msg.Role == provider.RoleTool {
					texts = append(texts, msg.Text)
				}
			}
			joined := strings.Join(texts, "\n")
			if !strings.Contains(joined, "content-in-new-dir") || !toolOutputNamesDir(joined, newDir) {
				return nil, &provider.Error{Code: "test_assertion", Message: "tool outputs did not use new cwd: " + joined}
			}
			return contractTextEvents("move verified in new directory"), nil
		}
	}}

	runtime := startRuntime(t, store, model, func(opts *agent.Options) {
		opts.Tools = tools
		opts.CloseSessionTransport = func(id string) {
			closeTransportCalls.Add(1)
			closedTransport <- id
		}
		opts.SystemPrompt = func(ctx context.Context, turn agent.TurnRequest) (*agent.TurnContext, error) {
			s, err := store.GetSession(ctx, turn.SessionID)
			if err != nil {
				return nil, err
			}
			return &agent.TurnContext{System: "Working directory: " + s.Directory, Model: "p/model"}, nil
		}
	})

	promptSession(t, store, runtime, session, "run blocking gate")
	select {
	case <-gate.started:
	case <-time.After(5 * time.Second):
		t.Fatal("gate tool never started")
	}

	if _, err := store.PutSessionMoveControl(ctx, session.ID, newDir, ""); err != nil {
		t.Fatalf("PutSessionMoveControl: %v", err)
	}
	runtime.Wake(ctx, session.ID, session.WorkspaceID)
	// While the tool is still blocked on gate.release, the move must not happen.
	timer := time.NewTimer(150 * time.Millisecond)
	<-timer.C
	if current, err := store.GetSession(ctx, session.ID); err != nil || current.Directory != session.Directory {
		t.Fatalf("move happened while blocking tool was running: %+v, %v", current, err)
	}
	if !store.HasSessionMoveControl(ctx, session.ID) {
		t.Fatal("pending move control disappeared while tool was still blocked")
	}
	if countSessionEvents(t, store, session.ID, protocol.EventSessionMoved) != 0 {
		t.Fatal("session.moved emitted before step boundary")
	}

	close(gate.release)
	select {
	case <-closedTransport:
	case <-time.After(10 * time.Second):
		t.Fatal("move control never applied after step boundary")
	}
	execution := waitTerminalExecution(t, store, session.ID)
	if execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want succeeded (model step assertions passed)", execution)
	}
	current, err := store.GetSession(ctx, session.ID)
	if err != nil || current.Directory != newDir {
		t.Fatalf("session directory after move = %+v, %v; want %q", current, err, newDir)
	}
	if countSessionEvents(t, store, session.ID, protocol.EventSessionMoved) != 1 {
		t.Fatal("expected exactly one session.moved event")
	}
	if countNoticeMessages(t, store, session.ID, protocol.MessageNoticeLocation) != 1 {
		t.Fatal("expected exactly one durable location notice message")
	}
	if closeTransportCalls.Load() != 1 {
		t.Fatalf("CloseSessionTransport calls = %d, want 1", closeTransportCalls.Load())
	}
	if store.HasSessionMoveControl(ctx, session.ID) {
		t.Fatal("move control not cleared after execution")
	}
}

// A pending move control survives restart and executes once after reopen,
// both for an idle session without a claim and for a claimed session resumed
// by ResumeSuspended.
func TestMoveControlSurvivesRestartAndNeverRepeats(t *testing.T) {
	t.Parallel()

	t.Run("idle unclaimed control", func(t *testing.T) {
		dir := t.TempDir()
		ctx := context.Background()
		store, err := state.Open(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		workspace, err := store.RegisterWorkspace(ctx, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		session, err := store.CreateSession(ctx, workspace.ID, "move on boot")
		if err != nil {
			t.Fatal(err)
		}
		newDir := canonicalDir(t, t.TempDir())
		if _, err := store.PutSessionMoveControl(ctx, session.ID, newDir, ""); err != nil {
			t.Fatal(err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}

		reopened := reopenAgentStore(t, dir)
		defer func() { _ = reopened.Close() }()
		if _, err := agent.Recover(ctx, reopened, nil); err != nil {
			t.Fatal(err)
		}
		runtime := startRuntime(t, reopened, contractTextProvider{}, nil)
		if err := runtime.ResumeSuspended(ctx); err != nil {
			t.Fatal(err)
		}
		waitForSessionDir(t, reopened, session.ID, newDir)
		if err := runtime.ResumeSuspended(ctx); err != nil {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond)
		if countSessionEvents(t, reopened, session.ID, protocol.EventSessionMoved) != 1 ||
			countNoticeMessages(t, reopened, session.ID, protocol.MessageNoticeLocation) != 1 {
			t.Fatalf("move repeated: moved=%d notices=%d", countSessionEvents(t, reopened, session.ID, protocol.EventSessionMoved),
				countNoticeMessages(t, reopened, session.ID, protocol.MessageNoticeLocation))
		}
	})

	t.Run("claimed session resumed onto new directory", func(t *testing.T) {
		dir := t.TempDir()
		ctx := context.Background()
		store, err := state.Open(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		workspace, err := store.RegisterWorkspace(ctx, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		session, err := store.CreateSession(ctx, workspace.ID, "claimed move")
		if err != nil {
			t.Fatal(err)
		}
		itemPrompt := "continue after restart"
		itemMsg, item, err := store.AdmitPrompt(ctx, session.ID,
			state.Prompt{Text: itemPrompt, Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit)
		_ = itemMsg
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.AppendClaimedBatch(ctx, session.ID,
			eventInput(t, protocol.EventExecutionStarted, &protocol.ExecutionStartedData{Model: "fake"}),
			eventInput(t, protocol.EventInboxDelivered, &protocol.InboxDeliveredData{ItemID: item.ID, ExecutionID: "old-exec"}),
		); err != nil {
			t.Fatal(err)
		}
		newDir := canonicalDir(t, t.TempDir())
		if _, err := store.PutSessionMoveControl(ctx, session.ID, newDir, ""); err != nil {
			t.Fatal(err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}

		reopened := reopenAgentStore(t, dir)
		defer func() { _ = reopened.Close() }()
		if _, err := agent.Recover(ctx, reopened, nil); err != nil {
			t.Fatal(err)
		}
		var sawNewDir atomic.Bool
		model := &contractProvider{fn: func(ctx context.Context, req provider.Request) ([]provider.Event, error) {
			if strings.Contains(req.System, newDir) {
				sawNewDir.Store(true)
			}
			return contractTextEvents("resumed in new dir"), nil
		}}
		reconciled, err := reopened.LatestExecution(ctx, session.ID)
		if err != nil {
			t.Fatal(err)
		}
		runtime := startRuntime(t, reopened, model, func(opts *agent.Options) {
			opts.SystemPrompt = func(ctx context.Context, turn agent.TurnRequest) (*agent.TurnContext, error) {
				s, err := reopened.GetSession(ctx, turn.SessionID)
				if err != nil {
					return nil, err
				}
				return &agent.TurnContext{System: "cwd=" + s.Directory, Model: "fake"}, nil
			}
		})
		if err := runtime.ResumeSuspended(ctx); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(10 * time.Second)
		var exec *state.Execution
		for time.Now().Before(deadline) {
			exec, err = reopened.LatestExecution(ctx, session.ID)
			if err == nil && exec.ID != reconciled.ID && exec.Status != protocol.ExecutionStatusRunning {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if exec == nil || exec.Status != protocol.ExecutionStatusSucceeded {
			t.Fatalf("resumed execution = %+v, want new succeeded execution", exec)
		}
		if !sawNewDir.Load() {
			t.Fatal("resumed model request did not resolve system prompt with new directory")
		}
		if countSessionEvents(t, reopened, session.ID, protocol.EventSessionMoved) != 1 ||
			countNoticeMessages(t, reopened, session.ID, protocol.MessageNoticeLocation) != 1 {
			t.Fatal("claimed move control moved more than once")
		}
	})
}

func waitForSessionDir(t *testing.T, store *state.Store, sessionID, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		s, err := store.GetSession(context.Background(), sessionID)
		if err == nil && s.Directory == want && !store.HasSessionMoveControl(context.Background(), sessionID) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	s, _ := store.GetSession(context.Background(), sessionID)
	t.Fatalf("session directory never became %q (now %+v)", want, s)
}
