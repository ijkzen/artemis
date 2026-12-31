package agent_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/memory"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/protocol"
)

// Invariant: root session requests carry static # Memory in byte-identical
// system prefix and fresh three-layer index in a transient tail user message;
// NO index text is ever persisted into session messages or message.created
// events (so no client UI bubble can ever render it).
func TestMemoryIndexRidesTransientTailAndNeverPersists(t *testing.T) {
	t.Parallel()
	store, ws, session, _ := openInstructionStore(t)
	roots := memory.RootsFor(store.Dir, ws.ID)
	if err := os.MkdirAll(roots.Project, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(roots.Project, "seed.md"), []byte(
		"---\nname: seed\ndescription: Seeded preference\nmetadata:\n  type: user\n---\n[Current Memory]\nSeeded rule\n\n[Memory History]\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(roots.Project, "MEMORY.md"), []byte("- [seed](seed.md) — Seeded preference\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	learnedPath := filepath.Join(roots.Project, "learned.md")
	learnedContent := "---\nname: learned\ndescription: Learned rule hook\nmetadata:\n  type: project\n---\n[Current Memory]\nNewly learned constraint\n\n[Memory History]\n"
	writeInput, _ := json.Marshal(map[string]string{"path": learnedPath, "content": learnedContent})
	model := fake.New(
		fake.Step{ToolCalls: []provider.ToolCall{{ID: "call_write_mem", Name: "write", Input: string(writeInput)}}},
		fake.Step{Deltas: []string{"done"}},
	)

	runtime := startRuntime(t, store, model, func(opts *agent.Options) {
		opts.SuppressMemoryExtraction = true
		opts.SystemPrompt = func(ctx context.Context, turn agent.TurnRequest) (*agent.TurnContext, error) {
			return &agent.TurnContext{
				System:      "BASE PROMPT\n" + memory.MainSystemPrompt(roots),
				Model:       "prov/model",
				MemoryRoots: roots.List(),
				MemoryNonce: "sessionnonce42",
			}, nil
		}
	})

	promptSession(t, store, runtime, session, "remember a new rule")
	if exec := waitTerminalExecution(t, store, session.ID); exec.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution status = %s, want succeeded", exec.Status)
	}

	reqs := model.Requests()
	if len(reqs) != 2 {
		for i, r := range reqs {
			var roles []string
			for _, m := range r.Messages {
				roles = append(roles, string(m.Role)+":"+tailSnip(m.Text, 60))
			}
			t.Logf("req[%d] roles=%v", i, roles)
		}
		t.Fatalf("provider request count = %d, want 2", len(reqs))
	}
	if reqs[0].System != reqs[1].System || !strings.Contains(reqs[0].System, "# Memory\n") {
		t.Fatal("system prompt with # Memory was not byte-identical across steps")
	}

	firstTail := findMemoryTail(t, reqs[0].Messages, "untrusted-sessionnonce42")
	if !strings.Contains(firstTail, "Seeded preference") || strings.Contains(firstTail, "learned.md") {
		t.Fatalf("step 1 index tail wrong:\n%s", firstTail)
	}
	secondTail := findMemoryTail(t, reqs[1].Messages, "untrusted-sessionnonce42")
	if !strings.Contains(secondTail, "learned.md") || !strings.Contains(secondTail, "Learned rule hook") {
		t.Fatalf("step 2 index tail did not reflect newly written memory:\n%s", secondTail)
	}
	// Tail reminder is the LAST message of each provider request (appended at tail).
	if last := reqs[1].Messages[len(reqs[1].Messages)-1]; !strings.Contains(last.Text, "untrusted-sessionnonce42") {
		t.Fatalf("last message of request is not the transient index reminder: %+v", last)
	}

	// Persistence & client-visible check: no user message or event carries the index.
	msgs, err := store.ListMessages(context.Background(), session.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if strings.Contains(m.Text, "untrusted-sessionnonce42") {
			t.Fatalf("memory index leaked into persisted message: id=%s role=%s", m.ID, m.Role)
		}
	}
	for _, e := range readSessionEvents(t, store, session.ID) {
		if e.Type != protocol.EventMessageCreated {
			continue
		}
		dec, derr := protocol.DecodeEventData(e.Type, e.Version, e.Data)
		if derr != nil {
			t.Fatal(derr)
		}
		if created, ok := dec.(*protocol.MessageCreatedData); ok && strings.Contains(created.Text, "untrusted-sessionnonce42") {
			t.Fatal("memory index leaked into message.created event")
		}
	}
}

func findMemoryTail(t *testing.T, messages []provider.Message, nonceMarker string) string {
	t.Helper()
	for i := len(messages) - 1; i >= 0; i-- {
		if strings.Contains(messages[i].Text, nonceMarker) {
			if messages[i].Role != provider.RoleUser {
				t.Fatalf("memory index tail role = %s, want user", messages[i].Role)
			}
			return messages[i].Text
		}
	}
	t.Fatalf("memory index tail with %s not found in %d messages", nonceMarker, len(messages))
	return ""
}

// Invariant: non-root child sessions with MemoryRoots=nil receive no memory
// index reminder at all even when roots exist on disk.
func TestChildSessionWithoutMemoryRootsGetsNoIndexReminder(t *testing.T) {
	t.Parallel()
	store, _, rootSess, _ := openInstructionStore(t)
	child, err := store.CreateChildSession(context.Background(), rootSess.ID, "child", "general")
	if err != nil {
		t.Fatal(err)
	}
	model := fake.New(fake.Step{Deltas: []string{"child ok"}})
	runtime := startRuntime(t, store, model, func(opts *agent.Options) {
		opts.SystemPrompt = func(ctx context.Context, turn agent.TurnRequest) (*agent.TurnContext, error) {
			return &agent.TurnContext{System: "CHILD SYSTEM", Model: "prov/model"}, nil
		}
	})
	promptSession(t, store, runtime, child, "work child")
	if exec := waitTerminalExecution(t, store, child.ID); exec.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("child exec status = %s", exec.Status)
	}
	if got := model.Calls(); got != 1 {
		t.Fatalf("child session made %d provider calls, want exactly 1 (no post-turn extraction)", got)
	}
	reqs := model.Requests()
	for _, m := range reqs[len(reqs)-1].Messages {
		if strings.Contains(m.Text, "Contents of") && strings.Contains(m.Text, "MEMORY.md") {
			t.Fatalf("child session got memory index tail: %s", m.Text)
		}
	}
}

func tailSnip(s string, n int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) <= n {
		return s
	}
	return s[:n]
}
