package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/instruction"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

func writeInstructionFile(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir for %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("resolve %s: %v", path, err)
	}
	return resolved
}

func canonicalLazyDir(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatalf("resolve dir %s: %v", dir, err)
	}
	return resolved
}

func openInstructionStore(t *testing.T) (*state.Store, *state.Workspace, *state.Session, string) {
	t.Helper()
	base := t.TempDir()
	store, err := state.Open(context.Background(), filepath.Join(base, "state"))
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	wsRoot := canonicalLazyDir(t, filepath.Join(base, "ws"))
	workspace, err := store.RegisterWorkspace(context.Background(), wsRoot)
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(context.Background(), workspace.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	return store, workspace, session, base
}

func instructionMessages(t *testing.T, store *state.Store, sessionID string) []protocol.MessageCreatedData {
	t.Helper()
	out := []protocol.MessageCreatedData{}
	for _, e := range readSessionEvents(t, store, sessionID) {
		if e.Type != protocol.EventMessageCreated {
			continue
		}
		decoded, err := protocol.DecodeEventData(e.Type, e.Version, e.Data)
		if err != nil {
			t.Fatalf("decode message.created: %v", err)
		}
		created := decoded.(*protocol.MessageCreatedData)
		if created.Notice != protocol.MessageNoticeSynthetic || len(created.Metadata) == 0 {
			continue
		}
		var meta lazyTestMetadata
		if json.Unmarshal(created.Metadata, &meta) == nil && len(meta.Instruction.Paths) > 0 {
			out = append(out, *created)
		}
	}
	return out
}

type lazyTestMetadata struct {
	Instruction struct {
		Paths []string `json:"paths"`
	} `json:"instruction"`
}

func readSessionEvents(t *testing.T, store *state.Store, sessionID string) []state.Event {
	t.Helper()
	watermark, err := store.Watermark(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("Watermark: %v", err)
	}
	var all []state.Event
	for after := int64(0); after < watermark; {
		page, err := store.ReadEvents(context.Background(), sessionID, after, watermark, 500)
		if err != nil {
			t.Fatalf("ReadEvents: %v", err)
		}
		if len(page) == 0 {
			break
		}
		all = append(all, page...)
		after = page[len(page)-1].Seq
	}
	return all
}

func countLazyEventType(events []state.Event, typ string) int {
	count := 0
	for _, e := range events {
		if e.Type == typ {
			count++
		}
	}
	return count
}

// A successful nested read injects durable synthetic instructions that the
// very next provider request of the same execution rebuilds from the log,
// while the system prefix carries only baseline root instructions and no new
// inbox item or execution is created.
func TestReadLazyInstructionsReachNextRequestWithoutNewExecution(t *testing.T) {
	t.Parallel()

	store, ws, session, base := openInstructionStore(t)
	writeInstructionFile(t, filepath.Join(ws.Root, "AGENTS.md"), "ROOT BASELINE RULES")
	pkgAgents := writeInstructionFile(t, filepath.Join(ws.Root, "pkg", "AGENTS.md"), "PKG LAZY RULES")
	subAgents := writeInstructionFile(t, filepath.Join(ws.Root, "pkg", "sub", "AGENTS.md"), "SUB LAZY RULES")
	writeInstructionFile(t, filepath.Join(ws.Root, "pkg", "sub", "file.txt"), "file body")

	model := fake.New(
		fake.Step{ToolCalls: []provider.ToolCall{{ID: "c1", Name: "read", Input: `{"path":"pkg/sub/file.txt"}`}}},
		fake.Step{Deltas: []string{"done"}},
	)
	runtime := startRuntime(t, store, model, func(opts *agent.Options) {
		opts.SystemPrompt = func(ctx context.Context, turn agent.TurnRequest) (*agent.TurnContext, error) {
			prefix := instruction.Build(ctx, instruction.Options{
				Root: ws.Root, SessionDir: session.Directory,
				ConfigHome: filepath.Join(base, "no-config"),
			})
			return &agent.TurnContext{System: prefix.Text, Model: "test/model"}, nil
		}
	})
	promptSession(t, store, runtime, session, "inspect nested file")
	if exec := waitTerminalExecution(t, store, session.ID); exec.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution status = %s, want succeeded", exec.Status)
	}

	requests := model.Requests()
	if len(requests) != 2 {
		t.Fatalf("provider requests = %d, want 2", len(requests))
	}
	if !strings.Contains(requests[0].System, "ROOT BASELINE RULES") ||
		strings.Contains(requests[0].System, "PKG LAZY RULES") || strings.Contains(requests[0].System, "SUB LAZY RULES") {
		t.Errorf("baseline system prefix should preload root only:\n%s", requests[0].System)
	}
	for _, m := range requests[0].Messages {
		if strings.Contains(m.Text, "SUB LAZY RULES") {
			t.Error("first provider request already contained lazy instructions")
		}
	}
	last := requests[1].Messages[len(requests[1].Messages)-1]
	if last.Role != provider.RoleUser || !strings.Contains(last.Text, "PKG LAZY RULES") || !strings.Contains(last.Text, "SUB LAZY RULES") {
		t.Errorf("next request tail = %+v, want synthetic lazy instruction user message", last)
	}
	if !strings.Contains(last.Text, "untrusted-") {
		t.Errorf("lazy instruction body not wrapped as untrusted: %q", last.Text)
	}

	synthetics := instructionMessages(t, store, session.ID)
	if len(synthetics) != 1 {
		t.Fatalf("instruction synthetics = %d, want 1", len(synthetics))
	}
	syn := synthetics[0]
	if syn.Description != "Loaded pkg/sub/AGENTS.md, pkg/AGENTS.md" {
		t.Errorf("description = %q, want workspace-relative paths", syn.Description)
	}
	var meta lazyTestMetadata
	if err := json.Unmarshal(syn.Metadata, &meta); err != nil {
		t.Fatalf("decode synthetic metadata: %v", err)
	}
	if len(meta.Instruction.Paths) != 2 || meta.Instruction.Paths[0] != subAgents || meta.Instruction.Paths[1] != pkgAgents {
		t.Errorf("metadata paths = %v, want [%s %s]", meta.Instruction.Paths, subAgents, pkgAgents)
	}
	if _, err := store.GetInboxItem(context.Background(), syn.MessageID); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("synthetic message entered inbox: GetInboxItem err = %v", err)
	}
	events := readSessionEvents(t, store, session.ID)
	if n := countLazyEventType(events, protocol.EventExecutionStarted); n != 1 {
		t.Errorf("execution.started count = %d, want 1", n)
	}
	if n := countLazyEventType(events, protocol.EventInboxEnqueued); n != 1 {
		t.Errorf("inbox.enqueued count = %d, want only the user prompt", n)
	}
}

// Parallel reads in one Step and concurrent direct loads share per-path
// claims, publishing each instruction path once.
func TestParallelReadsAndConcurrentLoadsInjectOnce(t *testing.T) {
	t.Parallel()

	store, ws, session, _ := openInstructionStore(t)
	writeInstructionFile(t, filepath.Join(ws.Root, "pkg", "AGENTS.md"), "SHARED PKG RULES")
	writeInstructionFile(t, filepath.Join(ws.Root, "pkg", "a.txt"), "a")
	writeInstructionFile(t, filepath.Join(ws.Root, "pkg", "b.txt"), "b")

	model := fake.New(
		fake.Step{ToolCalls: []provider.ToolCall{
			{ID: "c1", Name: "read", Input: `{"path":"pkg/a.txt"}`},
			{ID: "c2", Name: "read", Input: `{"path":"pkg/b.txt"}`},
		}},
		fake.Step{Deltas: []string{"done"}},
	)
	runtime := startRuntime(t, store, model, nil)
	promptSession(t, store, runtime, session, "read both concurrently")
	if exec := waitTerminalExecution(t, store, session.ID); exec.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution status = %s, want succeeded", exec.Status)
	}
	if got := instructionMessages(t, store, session.ID); len(got) != 1 {
		t.Fatalf("synthetics after parallel reads = %d, want 1 (%+v)", len(got), got)
	}

	other := writeInstructionFile(t, filepath.Join(ws.Root, "other", "AGENTS.md"), "OTHER RULES")
	const workers = 16
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs <- runtime.LoadInstructions(context.Background(), session.ID, []string{other})
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent LoadInstructions: %v", err)
		}
	}

	all := instructionMessages(t, store, session.ID)
	otherCount := 0
	for _, m := range all {
		var meta lazyTestMetadata
		if json.Unmarshal(m.Metadata, &meta) == nil {
			for _, p := range meta.Instruction.Paths {
				if p == other {
					otherCount++
				}
			}
		}
	}
	if otherCount != 1 {
		t.Errorf("other AGENTS.md injections = %d, want 1", otherCount)
	}
}

// Durable metadata is the lasting dedup ledger across a store/runtime restart
// once the in-flight map is gone.
func TestLazyInstructionsDeduplicateAcrossRestart(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	base := t.TempDir()
	stateDir := filepath.Join(base, "state")
	wsRoot := canonicalLazyDir(t, filepath.Join(base, "ws"))
	agents := writeInstructionFile(t, filepath.Join(wsRoot, "pkg", "AGENTS.md"), "PERSISTENT RULES")

	store1, err := state.Open(ctx, stateDir)
	if err != nil {
		t.Fatalf("open store1: %v", err)
	}
	workspace, err := store1.RegisterWorkspace(ctx, wsRoot)
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store1.CreateSession(ctx, workspace.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	r1 := agent.New(store1, agent.Options{})
	if err := r1.LoadInstructions(ctx, session.ID, []string{agents}); err != nil {
		t.Fatalf("first LoadInstructions: %v", err)
	}
	if err := store1.Close(); err != nil {
		t.Fatalf("close store1: %v", err)
	}

	store2, err := state.Open(ctx, stateDir)
	if err != nil {
		t.Fatalf("open store2: %v", err)
	}
	t.Cleanup(func() { _ = store2.Close() })
	r2 := agent.New(store2, agent.Options{})
	if err := r2.LoadInstructions(ctx, session.ID, []string{agents}); err != nil {
		t.Fatalf("second LoadInstructions after restart: %v", err)
	}
	if got := instructionMessages(t, store2, session.ID); len(got) != 1 {
		t.Errorf("instruction messages after restart dedup = %d, want 1", len(got))
	}
}

// A path whose synthetic leaves active model history after compaction is
// discovered and injected again; a subsequent read dedups the fresh copy.
func TestLazyInstructionsReinjectedAfterCompaction(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, ws, session, _ := openInstructionStore(t)
	agents := writeInstructionFile(t, filepath.Join(ws.Root, "pkg", "AGENTS.md"), "RELOADABLE RULES")
	runtime := agent.New(store, agent.Options{})

	if err := runtime.LoadInstructions(ctx, session.ID, []string{agents}); err != nil {
		t.Fatalf("initial LoadInstructions: %v", err)
	}
	first := instructionMessages(t, store, session.ID)
	if len(first) != 1 {
		t.Fatalf("initial synthetics = %d, want 1", len(first))
	}
	keptUser, _ := seedCompactionTurn(t, store, session.ID, "later turn after instructions", "ack")
	if _, err := store.AppendCompaction(ctx, session.ID, state.CompactionInput{
		Agent: "compaction", Trigger: protocol.CompactionTriggerManual, Summary: "compacted summary",
		FirstKeptMessageID: keptUser, SummarizedThroughMessageID: first[0].MessageID,
	}); err != nil {
		t.Fatalf("AppendCompaction: %v", err)
	}

	if err := runtime.LoadInstructions(ctx, session.ID, []string{agents}); err != nil {
		t.Fatalf("post-compaction LoadInstructions: %v", err)
	}
	if err := runtime.LoadInstructions(ctx, session.ID, []string{agents}); err != nil {
		t.Fatalf("repeat LoadInstructions: %v", err)
	}
	all := instructionMessages(t, store, session.ID)
	if len(all) != 2 {
		t.Errorf("synthetics after compaction and repeat load = %d, want 2", len(all))
	}
}

// External reads are skipped, discovery stops at the current Session root,
// and after a Session move the new root bounds discovery without false dedup
// from paths injected under the old root.
func TestLazyInstructionsExternalAndMovedSessionBoundaries(t *testing.T) {
	t.Parallel()

	store, ws, session, base := openInstructionStore(t)
	writeInstructionFile(t, filepath.Join(ws.Root, "AGENTS.md"), "WORKSPACE ROOT RULES")
	oldSubAgents := writeInstructionFile(t, filepath.Join(ws.Root, "sub", "AGENTS.md"), "OLD SUB RULES")
	writeInstructionFile(t, filepath.Join(ws.Root, "sub", "old.txt"), "old body")

	external := canonicalLazyDir(t, filepath.Join(base, "external"))
	writeInstructionFile(t, filepath.Join(external, "AGENTS.md"), "EXTERNAL AGENTS RULES")
	writeInstructionFile(t, filepath.Join(external, "note.txt"), "external body")

	movedParent := canonicalLazyDir(t, filepath.Join(base, "moved-parent"))
	movedDir := canonicalLazyDir(t, filepath.Join(movedParent, "session"))
	writeInstructionFile(t, filepath.Join(movedParent, "AGENTS.md"), "PARENT OF MOVED ROOT")
	writeInstructionFile(t, filepath.Join(movedDir, "AGENTS.md"), "MOVED SESSION ROOT RULES")
	newSubAgents := writeInstructionFile(t, filepath.Join(movedDir, "sub", "AGENTS.md"), "NEW SUB RULES")
	writeInstructionFile(t, filepath.Join(movedDir, "sub", "new.txt"), "new body")

	externalInput := fmt.Sprintf(`{"path":%q}`, filepath.Join(external, "note.txt"))
	model := fake.New(
		fake.Step{ToolCalls: []provider.ToolCall{
			{ID: "c_old", Name: "read", Input: `{"path":"sub/old.txt"}`},
			{ID: "c_ext", Name: "read", Input: externalInput},
		}},
		fake.Step{Deltas: []string{"turn one done"}},
		fake.Step{ToolCalls: []provider.ToolCall{{ID: "c_new", Name: "read", Input: `{"path":"sub/new.txt"}`}}},
		fake.Step{Deltas: []string{"turn two done"}},
	)
	runtime := startRuntime(t, store, model, func(opts *agent.Options) {
		opts.SystemPrompt = func(ctx context.Context, turn agent.TurnRequest) (*agent.TurnContext, error) {
			current, err := store.GetSession(ctx, turn.SessionID)
			if err != nil {
				return nil, err
			}
			prefix := instruction.Build(ctx, instruction.Options{
				Root: ws.Root, SessionDir: current.Directory, ConfigHome: filepath.Join(base, "no-config"),
			})
			return &agent.TurnContext{System: prefix.Text}, nil
		}
	})
	promptSession(t, store, runtime, session, "turn one")
	firstExec := waitTerminalExecution(t, store, session.ID)
	if firstExec.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("turn one status = %s", firstExec.Status)
	}
	first := instructionMessages(t, store, session.ID)
	if len(first) != 1 {
		t.Fatalf("turn one synthetics = %d, want only old sub (external skipped)", len(first))
	}

	if _, err := store.MoveSessionDirectory(context.Background(), session.ID, movedDir); err != nil {
		t.Fatalf("MoveSessionDirectory: %v", err)
	}
	promptSession(t, store, runtime, session, "turn two")
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		exec, err := store.LatestExecution(context.Background(), session.ID)
		if err == nil && exec.ID != firstExec.ID && exec.Status != protocol.ExecutionStatusRunning {
			if exec.Status != protocol.ExecutionStatusSucceeded {
				t.Fatalf("turn two status = %s, want succeeded", exec.Status)
			}
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	all := instructionMessages(t, store, session.ID)
	if len(all) != 2 {
		t.Fatalf("total instruction synthetics after move = %d, want 2 (%+v)", len(all), all)
	}
	var meta lazyTestMetadata
	if err := json.Unmarshal(all[1].Metadata, &meta); err != nil {
		t.Fatalf("decode second metadata: %v", err)
	}
	if len(meta.Instruction.Paths) != 1 || meta.Instruction.Paths[0] != newSubAgents {
		t.Errorf("post-move paths = %v, want only %s (old %s must not dedup it)", meta.Instruction.Paths, newSubAgents, oldSubAgents)
	}
	if strings.Contains(all[1].Description, "..") || !strings.Contains(all[1].Description, "sub/AGENTS.md") {
		t.Errorf("post-move description = %q, want relative path without .. chains", all[1].Description)
	}
	reqs := model.Requests()
	lastReq := reqs[len(reqs)-1]
	foundNew := false
	for _, m := range lastReq.Messages {
		if strings.Contains(m.Text, "PARENT OF MOVED ROOT") && m.Role == provider.RoleUser {
			t.Errorf("scanned above moved session root: %q", m.Text)
		}
		if strings.Contains(m.Text, "NEW SUB RULES") {
			foundNew = true
		}
	}
	if !foundNew {
		t.Error("next provider request after move did not see new lazy instructions")
	}
	if !strings.Contains(lastReq.System, "MOVED SESSION ROOT RULES") {
		t.Errorf("moved baseline missing session root rule:\n%s", lastReq.System)
	}
	if strings.Contains(lastReq.System, "PARENT OF MOVED ROOT") {
		t.Errorf("moved baseline included parent of session root:\n%s", lastReq.System)
	}
}

// Fork copies instruction synthetic events under fresh message IDs with
// their metadata intact, so the fork inherits the same dedup behavior.
func TestForkKeepsInstructionMetadataLedger(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, ws, session, _ := openInstructionStore(t)
	agents := writeInstructionFile(t, filepath.Join(ws.Root, "pkg", "AGENTS.md"), "FORKED RULES")
	runtime := agent.New(store, agent.Options{})
	if err := runtime.LoadInstructions(ctx, session.ID, []string{agents}); err != nil {
		t.Fatalf("LoadInstructions: %v", err)
	}
	source := instructionMessages(t, store, session.ID)
	if len(source) != 1 {
		t.Fatalf("source synthetics = %d, want 1", len(source))
	}
	fork, err := store.ForkSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("ForkSession: %v", err)
	}
	if err := runtime.LoadInstructions(ctx, fork.ID, []string{agents}); err != nil {
		t.Fatalf("LoadInstructions in fork: %v", err)
	}
	forked := instructionMessages(t, store, fork.ID)
	if len(forked) != 1 {
		t.Fatalf("fork synthetics = %d, want copied message only", len(forked))
	}
	if forked[0].MessageID == source[0].MessageID {
		t.Errorf("fork kept source message ID %s, want remapped ID", forked[0].MessageID)
	}
	if forked[0].Description != source[0].Description || string(forked[0].Metadata) != string(source[0].Metadata) {
		t.Errorf("fork metadata = %s / %q, want copied %s / %q",
			forked[0].Metadata, forked[0].Description, source[0].Metadata, source[0].Description)
	}
}
