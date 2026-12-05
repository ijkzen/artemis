package daemon_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// forkHandler opens a store, registers a workspace, creates one session, and
// returns a handler over it with no runtime.
func forkHandler(t *testing.T) (*daemon.Handler, *state.Store, *state.Session) {
	t.Helper()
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
	session, err := store.CreateSession(ctx, workspace.ID, "source")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	handler := daemon.NewHandler(store, protocol.Meta{}, nil, nil, nil, false)
	return handler, store, session
}

// wantAPICode fails unless err is a typed API error with the status and code.
func wantAPICode(t *testing.T, err error, status int, code string) {
	t.Helper()
	var api *apierr.Error
	if !errors.As(err, &api) {
		t.Fatalf("error = %v, want an *apierr.Error", err)
	}
	if api.Status != status || api.Code != code {
		t.Errorf("API error = %d %q, want %d %q", api.Status, api.Code, status, code)
	}
}

func TestForkHandlerReturnsTheForkedSession(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	handler, store, session := forkHandler(t)
	fork, err := handler.ForkSession(ctx, protocol.ForkSessionParams{ID: protocol.ID(session.ID)})
	if err != nil {
		t.Fatalf("ForkSession: %v", err)
	}
	if string(fork.ID) == session.ID || fork.WorkspaceID != protocol.ID(session.WorkspaceID) ||
		fork.Directory != session.Directory || fork.Title != session.Title || fork.Status != protocol.SessionStatusIdle {
		t.Errorf("fork = %+v, want a new idle session copying %+v", *fork, *session)
	}
	if list, _, err := store.ListSessions(ctx, session.WorkspaceID, "", 50); err != nil || len(list) != 2 {
		t.Errorf("sessions = %d, %v; want the source and its fork", len(list), err)
	}
}

func TestForkHandlerMapsItsRefusals(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	handler, store, session := forkHandler(t)
	if _, err := store.Append(ctx, session.ID, protocol.EventExecutionStarted, protocol.EventVersion1,
		[]byte(`{"model":"fake"}`)); err != nil {
		t.Fatalf("append execution.started: %v", err)
	}
	_, err := handler.ForkSession(ctx, protocol.ForkSessionParams{ID: protocol.ID(session.ID)})
	wantAPICode(t, err, http.StatusConflict, "busy")

	// A staged revert is refused on another session, because the first is busy.
	stagedSession, err := store.CreateSession(ctx, session.WorkspaceID, "staged")
	if err != nil {
		t.Fatalf("CreateSession staged: %v", err)
	}
	original := protocol.NewID(protocol.PrefixSnapshot)
	target := protocol.NewID(protocol.PrefixSnapshot)
	if err := store.StageRevert(ctx, stagedSession.ID, state.Snapshot{
		ID: original, Kind: state.SnapshotKindRevertOriginal, TreeID: strings.Repeat("5", 40),
	}, state.StagedRevert{
		SnapshotID: target, Step: 1, BoundaryEventSeq: 1, TargetTreeID: strings.Repeat("6", 40),
		OriginalSnapshotID: original, OriginalTreeID: strings.Repeat("5", 40),
	}); err != nil {
		t.Fatalf("StageRevert: %v", err)
	}
	_, err = handler.ForkSession(ctx, protocol.ForkSessionParams{ID: protocol.ID(stagedSession.ID)})
	wantAPICode(t, err, http.StatusConflict, "revert_staged")

	_, err = handler.ForkSession(ctx, protocol.ForkSessionParams{
		ID: protocol.ID(protocol.NewID(protocol.PrefixSession)),
	})
	wantAPICode(t, err, http.StatusNotFound, "session_not_found")
}
