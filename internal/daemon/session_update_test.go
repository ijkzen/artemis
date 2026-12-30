package daemon_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/contextsnapshot"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// agentEnv is a handler with the workspace's definition catalog attached, so
// UpdateSession validates an agent against what the workspace really offers.
type agentEnv struct {
	store     *state.Store
	handler   *daemon.Handler
	workspace *state.Workspace
	session   *state.Session
}

func newAgentEnv(t *testing.T) *agentEnv {
	t.Helper()
	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	// The definitions resolver reads the workspace's .artemis sources like
	// the server's own turn contexts do.
	configManager := newTestConfigManager(t, config.Options{
		Home:         filepath.Join(t.TempDir(), "home"),
		ConfigHome:   filepath.Join(t.TempDir(), "config"),
		ScanInterval: 20 * time.Millisecond,
		Debounce:     40 * time.Millisecond,
	})
	workspace, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, workspace.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	handler := daemon.NewHandler(store, protocol.Meta{}, nil, nil, nil, false,
		daemon.WithCommands(daemon.CommandOptions{Contexts: contextsnapshot.New(contextsnapshot.Options{
			Store:  store,
			Config: configManager,
		})}))
	return &agentEnv{store: store, handler: handler, workspace: workspace, session: session}
}

// A picker choice switches the session's agent: the durable selection lands
// in the session row and in the sync read, and the event names it.
func TestUpdateSessionAppliesTheAgent(t *testing.T) {
	env := newAgentEnv(t)
	updated, err := env.handler.UpdateSession(context.Background(),
		&protocol.UpdateSessionRequest{Agent: protocol.NewOptString("explore")},
		protocol.UpdateSessionParams{ID: protocol.ID(env.session.ID)})
	if err != nil {
		t.Fatalf("UpdateSession: %v", err)
	}
	if !updated.AgentID.Set || updated.AgentID.Value != "explore" {
		t.Fatalf("session = %+v, want agent explore", updated)
	}
	stored, err := env.store.GetSession(context.Background(), env.session.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if stored.AgentID != "explore" {
		t.Errorf("durable agent = %q, want explore", stored.AgentID)
	}
	sync, err := env.handler.GetSessionSync(context.Background(),
		protocol.GetSessionSyncParams{ID: protocol.ID(env.session.ID)})
	if err != nil {
		t.Fatalf("GetSessionSync: %v", err)
	}
	if !sync.Session.AgentID.Set || sync.Session.AgentID.Value != "explore" {
		t.Errorf("sync agent = %+v, want explore", sync.Session.AgentID)
	}
}

// An unknown profile is refused, and the session keeps its running agent.
func TestUpdateSessionRefusesAnUnknownAgent(t *testing.T) {
	env := newAgentEnv(t)
	_, err := env.handler.UpdateSession(context.Background(),
		&protocol.UpdateSessionRequest{Agent: protocol.NewOptString("nonexistent")},
		protocol.UpdateSessionParams{ID: protocol.ID(env.session.ID)})
	wantAPICode(t, err, 400, "agent_unavailable")
	stored, err := env.store.GetSession(context.Background(), env.session.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if stored.AgentID != protocol.DefaultAgentID {
		t.Errorf("durable agent = %q, want the unchanged default", stored.AgentID)
	}
}

// An empty selection resets the session to the configured default profile.
func TestUpdateSessionResetsTheAgent(t *testing.T) {
	env := newAgentEnv(t)
	if _, err := env.handler.UpdateSession(context.Background(),
		&protocol.UpdateSessionRequest{Agent: protocol.NewOptString("explore")},
		protocol.UpdateSessionParams{ID: protocol.ID(env.session.ID)}); err != nil {
		t.Fatalf("UpdateSession: %v", err)
	}
	updated, err := env.handler.UpdateSession(context.Background(),
		&protocol.UpdateSessionRequest{Agent: protocol.NewOptString("")},
		protocol.UpdateSessionParams{ID: protocol.ID(env.session.ID)})
	if err != nil {
		t.Fatalf("UpdateSession(reset): %v", err)
	}
	if updated.AgentID.Set && updated.AgentID.Value != "" {
		t.Errorf("session = %+v, want the default profile", updated)
	}
}

// A body with none of the three fields is still invalid.
func TestUpdateSessionStillRequiresAField(t *testing.T) {
	env := newAgentEnv(t)
	_, err := env.handler.UpdateSession(context.Background(),
		&protocol.UpdateSessionRequest{},
		protocol.UpdateSessionParams{ID: protocol.ID(env.session.ID)})
	wantAPICode(t, err, 400, "invalid_body")
}

// The workspace's own definitions count: a profile defined in the
// workspace's .artemis/agents applies, not just the built-ins.
func TestUpdateSessionAcceptsAWorkspaceAgent(t *testing.T) {
	env := newAgentEnv(t)
	dir := filepath.Join(env.workspace.Root, ".artemis", "agents")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir agents: %v", err)
	}
	body := "---\nname: Reviewer\ndescription: reads the diff\n---\n\nYou review changes.\n"
	if err := os.WriteFile(filepath.Join(dir, "reviewer.md"), []byte(body), 0o644); err != nil {
		t.Fatalf("write agent: %v", err)
	}
	if _, err := env.handler.UpdateSession(context.Background(),
		&protocol.UpdateSessionRequest{Agent: protocol.NewOptString("reviewer")},
		protocol.UpdateSessionParams{ID: protocol.ID(env.session.ID)}); err != nil {
		t.Fatalf("UpdateSession: %v", err)
	}
	stored, err := env.store.GetSession(context.Background(), env.session.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if stored.AgentID != "reviewer" {
		t.Errorf("durable agent = %q, want reviewer", stored.AgentID)
	}
}
