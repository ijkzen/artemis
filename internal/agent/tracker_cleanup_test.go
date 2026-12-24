package agent_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
)

// trackerFileInfo is a minimal os.FileInfo for tracker identity records.
type trackerFileInfo struct {
	size  int64
	modNs time.Time
}

func (f trackerFileInfo) Name() string       { return "file" }
func (f trackerFileInfo) Size() int64        { return f.size }
func (f trackerFileInfo) Mode() os.FileMode  { return 0 }
func (f trackerFileInfo) ModTime() time.Time { return f.modNs }
func (f trackerFileInfo) IsDir() bool        { return false }
func (f trackerFileInfo) Sys() any           { return nil }

// TestForgetSessionTrackersClearsOnlyDeletedSessions proves the runtime
// cleanup hook drops the read-before-write records of a deleted session while
// leaving sibling sessions' records intact.
func TestForgetSessionTrackersClearsOnlyDeletedSessions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	workspace, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	first, err := store.CreateSession(ctx, workspace.ID, "")
	if err != nil {
		t.Fatalf("CreateSession first: %v", err)
	}
	second, err := store.CreateSession(ctx, workspace.ID, "")
	if err != nil {
		t.Fatalf("CreateSession second: %v", err)
	}

	tools := tool.NewRuntime(tool.Options{})
	info := trackerFileInfo{size: 4, modNs: time.Unix(10, 0)}
	tracker := tools.Tracker()
	tracker.Record(first.ID, "/ws/file", info)
	tracker.Record(second.ID, "/ws/file", info)

	runtime := agent.New(store, agent.Options{Tools: tools})
	runtime.ForgetSessionTrackers([]string{first.ID})

	if _, ok := tracker.Lookup(first.ID, "/ws/file"); ok {
		t.Fatal("deleted session still has a tracked read")
	}
	if _, ok := tracker.Lookup(second.ID, "/ws/file"); !ok {
		t.Fatal("cleanup for one session dropped a sibling session's tracked read")
	}
}

// TestForgetSessionTrackersToleratesMissingTools proves the cleanup is a
// no-op for a runtime without a tool runtime or for a nil receiver.
func TestForgetSessionTrackersToleratesMissingTools(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	runtime := agent.New(store, agent.Options{})
	runtime.ForgetSessionTrackers([]string{"ses_missing"})
	var nilRuntime *agent.Runtime
	nilRuntime.ForgetSessionTrackers([]string{"ses_missing"})
}
