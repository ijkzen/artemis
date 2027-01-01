package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"iter"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/protocol"
	"github.com/ijkzen/artemis/sdk"
	"github.com/ijkzen/artemis/sdk/server"
)

// createWorkspace registers a new temporary directory and returns it.
func createWorkspace(t *testing.T, client *sdk.Client) *protocol.Workspace {
	t.Helper()
	workspace, err := client.CreateWorkspace(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	return workspace
}

// createSession creates a session in workspace and returns it.
func createSession(t *testing.T, client *sdk.Client, workspaceID protocol.ID, title string) *protocol.Session {
	t.Helper()
	session, err := client.CreateSession(context.Background(), sdk.CreateSessionRequest{WorkspaceID: workspaceID, Title: title})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	return session
}

// readLog reads a session's log after seq without following, and returns
// what the stream delivered. A stream that fails ends the test.
func readLog(t *testing.T, ctx context.Context, client *sdk.Client, id protocol.ID, after int64) []protocol.EventEnvelope {
	t.Helper()
	var events []protocol.EventEnvelope
	for envelope, err := range client.SessionLog(ctx, id, after, false) {
		if err != nil {
			t.Fatalf("SessionLog stream failed: %v", err)
		}
		events = append(events, envelope)
	}
	return events
}

// describe renders a delivered event for order assertions.
func describe(e protocol.EventEnvelope) string {
	if e.Type == protocol.EventLogSynced {
		var data protocol.LogSyncedData
		_ = json.Unmarshal(e.Data, &data)
		return "log.synced:" + strconv.FormatInt(data.Watermark, 10)
	}
	if meta, ok := e.Durable.Get(); ok {
		return e.Type + ":" + strconv.FormatInt(meta.Seq, 10)
	}
	return e.Type
}

// durableEvents keeps only the events recorded in the log.
func durableEvents(events []protocol.EventEnvelope) []protocol.EventEnvelope {
	var durable []protocol.EventEnvelope
	for _, e := range events {
		if e.Type != protocol.EventLogSynced {
			durable = append(durable, e)
		}
	}
	return durable
}

func described(events []protocol.EventEnvelope) []string {
	out := make([]string, len(events))
	for i, e := range events {
		out[i] = describe(e)
	}
	return out
}

func TestSessionLifecycleAppendsDurableEvents(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	_, client := embedded(t)
	workspace := createWorkspace(t, client)
	session := createSession(t, client, workspace.ID, "First")

	if !protocol.ValidID(string(session.ID)) || !strings.HasPrefix(string(session.ID), protocol.PrefixSession) {
		t.Errorf("ID = %q, want a ses_ prefixed UUIDv7", session.ID)
	}
	if session.WorkspaceID != workspace.ID || session.Directory != workspace.Root || session.Status != "idle" {
		t.Errorf("session = %+v, want it bound to the workspace root and idle", *session)
	}

	want := []string{"session.created:1", "log.synced:1"}
	if got := described(readLog(t, ctx, client, session.ID, 0)); !reflect.DeepEqual(got, want) {
		t.Errorf("log = %v, want %v", got, want)
	}

	renamed, err := client.RenameSession(ctx, session.ID, "Second")
	if err != nil {
		t.Fatalf("RenameSession: %v", err)
	}
	if renamed.Title != "Second" || renamed.ID != session.ID || renamed.Updated < session.Created {
		t.Errorf("renamed = %+v, want the same session titled Second", *renamed)
	}

	log := readLog(t, ctx, client, session.ID, 0)
	if got := described(log); !reflect.DeepEqual(got, []string{"session.created:1", "session.renamed:2", "log.synced:2"}) {
		t.Fatalf("log = %v, want created, renamed, one watermark", got)
	}
	// Each event is a complete envelope: durable, scoped, and versioned.
	created, renamedEvent := log[0], log[1]
	if meta := created.Durable.Value; meta.AggregateID != session.ID || meta.Version != protocol.EventVersion1 {
		t.Errorf("session.created durable = %+v, want aggregate %s version 1", meta, session.ID)
	}
	if created.WorkspaceID.Value != workspace.ID || created.SessionID.Value != session.ID || created.ID == renamedEvent.ID {
		t.Errorf("envelopes are not scoped and uniquely identified: %+v %+v", created, renamedEvent)
	}
	if !protocol.ValidID(string(created.ID)) {
		t.Errorf("event ID = %q, want an evt_ prefixed UUIDv7", created.ID)
	}
	var title protocol.SessionRenamedData
	if err := json.Unmarshal(renamedEvent.Data, &title); err != nil || title.Title != "Second" {
		t.Errorf("session.renamed payload = %s (%v), want title Second", renamedEvent.Data, err)
	}

	sync, err := client.SessionSync(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionSync: %v", err)
	}
	if sync.Watermark != 2 || sync.Session.Title != "Second" {
		t.Errorf("sync = watermark %d, title %q; want watermark 2 and Second", sync.Watermark, sync.Session.Title)
	}
}

func TestSessionStateSurvivesAServerRestart(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	srv, client := embeddedAt(t, dir)
	workspace := createWorkspace(t, client)
	session := createSession(t, client, workspace.ID, "First")
	if _, err := client.RenameSession(ctx, session.ID, "Second"); err != nil {
		t.Fatalf("RenameSession: %v", err)
	}
	before := readLog(t, ctx, client, session.ID, 0)
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	_, restarted := embeddedAt(t, dir)
	stored, err := restarted.GetSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("GetSession after restart: %v", err)
	}
	if stored.Title != "Second" || stored.WorkspaceID != workspace.ID || stored.Directory != workspace.Root {
		t.Errorf("session after restart = %+v, want the renamed session in its workspace", *stored)
	}
	// The durable log comes back byte for byte. The watermark is a control
	// event minted per stream, so only its position is compared.
	if got, want := durableEvents(readLog(t, ctx, restarted, session.ID, 0)), durableEvents(before); !reflect.DeepEqual(got, want) {
		t.Errorf("durable log after restart = %v, want the same events %v", described(got), described(want))
	}

	// The sequence counter is durable too: numbering continues after a restart.
	if _, err := restarted.RenameSession(ctx, session.ID, "Third"); err != nil {
		t.Fatalf("RenameSession after restart: %v", err)
	}
	want := []string{"session.created:1", "session.renamed:2", "session.renamed:3", "log.synced:3"}
	if got := described(readLog(t, ctx, restarted, session.ID, 0)); !reflect.DeepEqual(got, want) {
		t.Errorf("log after renaming post-restart = %v, want %v", got, want)
	}
	if list, err := restarted.ListWorkspaces(ctx, sdk.ListWorkspacesRequest{}); err != nil || len(list.Items) != 1 || list.Items[0].ID != workspace.ID {
		t.Errorf("ListWorkspaces after restart = %+v, %v; want the registered workspace", list, err)
	}
}

func TestSessionLogReplaysExactlyTheMissingEvents(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	_, client := embedded(t)
	workspace := createWorkspace(t, client)
	session := createSession(t, client, workspace.ID, "")
	for _, title := range []string{"Two", "Three", "Four"} {
		if _, err := client.RenameSession(ctx, session.ID, title); err != nil {
			t.Fatalf("RenameSession: %v", err)
		}
	}

	tests := []struct {
		after int64
		want  []string
	}{
		{after: 0, want: []string{"session.created:1", "session.renamed:2", "session.renamed:3", "session.renamed:4", "log.synced:4"}},
		{after: 2, want: []string{"session.renamed:3", "session.renamed:4", "log.synced:4"}},
		{after: 4, want: []string{"log.synced:4"}},
	}
	for _, tc := range tests {
		if got := described(readLog(t, ctx, client, session.ID, tc.after)); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("after=%d: log = %v, want exactly %v", tc.after, got, tc.want)
		}
	}
}

func TestSessionLogReportsAnUnknownSession(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	_, client := embedded(t)
	id := protocol.ID(protocol.NewID(protocol.PrefixSession))

	_, err := client.GetSession(ctx, id)
	wantAPIError(t, err, http.StatusNotFound, "session_not_found")
	_, err = client.SessionSync(ctx, id)
	wantAPIError(t, err, http.StatusNotFound, "session_not_found")
	_, err = client.RenameSession(ctx, id, "x")
	wantAPIError(t, err, http.StatusNotFound, "session_not_found")
	wantAPIError(t, client.DeleteSession(ctx, id), http.StatusNotFound, "session_not_found")

	for _, err := range client.SessionLog(ctx, id, 0, false) {
		wantAPIError(t, err, http.StatusNotFound, "session_not_found")
	}
}

func TestSessionRequestsAreValidated(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	_, client := embedded(t)
	workspace := createWorkspace(t, client)
	session := createSession(t, client, workspace.ID, "")

	_, err := client.CreateSession(ctx, sdk.CreateSessionRequest{
		WorkspaceID: protocol.ID(protocol.NewID(protocol.PrefixWorkspace)),
	})
	wantAPIError(t, err, http.StatusNotFound, "workspace_not_found")

	_, err = client.RenameSession(ctx, session.ID, strings.Repeat("x", 257))
	wantAPIError(t, err, http.StatusBadRequest, "invalid_body")

	// A malformed identifier never reaches storage.
	_, err = client.GetSession(ctx, "ses_not-a-uuid")
	wantAPIError(t, err, http.StatusBadRequest, "invalid_params")

	// A rejected request changes nothing.
	if got := described(readLog(t, ctx, client, session.ID, 0)); !reflect.DeepEqual(got, []string{"session.created:1", "log.synced:1"}) {
		t.Errorf("log after rejected requests = %v, want only session.created", got)
	}
}

func TestDeletingASessionRemovesItAndItsLog(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	_, client := embedded(t)
	workspace := createWorkspace(t, client)
	session := createSession(t, client, workspace.ID, "gone")
	kept := createSession(t, client, workspace.ID, "kept")
	if err := client.DeleteSession(ctx, session.ID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}

	_, err := client.GetSession(ctx, session.ID)
	wantAPIError(t, err, http.StatusNotFound, "session_not_found")
	wantAPIError(t, client.DeleteSession(ctx, session.ID), http.StatusNotFound, "session_not_found")

	// Another session in the same workspace is untouched, and so is the root.
	if _, err := client.GetSession(ctx, kept.ID); err != nil {
		t.Errorf("GetSession(kept) after deleting another session: %v", err)
	}
	if _, err := os.Stat(workspace.Root); err != nil {
		t.Errorf("workspace root after a session delete: %v", err)
	}
}

func TestSessionListIsNewestActivityFirst(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	_, client := embedded(t)
	workspace := createWorkspace(t, client)
	first := createSession(t, client, workspace.ID, "first")
	second := createSession(t, client, workspace.ID, "second")
	elsewhere := createSession(t, client, createWorkspace(t, client).ID, "elsewhere")

	// Make activity order the reverse of creation order.
	time.Sleep(2 * time.Millisecond)
	if _, err := client.RenameSession(ctx, second.ID, "second, renamed"); err != nil {
		t.Fatalf("RenameSession: %v", err)
	}
	time.Sleep(2 * time.Millisecond)
	if _, err := client.RenameSession(ctx, first.ID, "first, renamed"); err != nil {
		t.Fatalf("RenameSession: %v", err)
	}

	wantAll := []protocol.ID{first.ID, second.ID, elsewhere.ID}
	all, err := client.ListSessions(ctx, sdk.ListSessionsRequest{})
	if err != nil || len(all.Items) != len(wantAll) || all.NextCursor.IsSet() {
		t.Fatalf("ListSessions = %+v, %v; want one page of three", all, err)
	}
	for i, id := range wantAll {
		if all.Items[i].ID != id {
			t.Errorf("session %d = %s, want %s: newest activity first", i, all.Items[i].ID, id)
		}
	}

	scoped, err := client.ListSessions(ctx, sdk.ListSessionsRequest{WorkspaceID: workspace.ID})
	if err != nil || len(scoped.Items) != 2 || scoped.Items[0].ID != first.ID || scoped.Items[1].ID != second.ID {
		t.Errorf("ListSessions(workspace) = %+v, %v; want first then second", scoped, err)
	}

	// A one-item page hands back a cursor that continues the listing.
	page, err := client.ListSessions(ctx, sdk.ListSessionsRequest{Limit: 1})
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != first.ID || !page.NextCursor.IsSet() {
		t.Fatalf("ListSessions(limit 1) = %+v, %v; want first and a cursor", page, err)
	}
	rest, err := client.ListSessions(ctx, sdk.ListSessionsRequest{Limit: 1, Cursor: page.NextCursor.Value})
	if err != nil || len(rest.Items) != 1 || rest.Items[0].ID != second.ID || !rest.NextCursor.IsSet() {
		t.Errorf("second page = %+v, %v; want second and another cursor", rest, err)
	}
	_, err = client.ListSessions(ctx, sdk.ListSessionsRequest{Cursor: "not-a-cursor"})
	wantAPIError(t, err, http.StatusBadRequest, "invalid_params")
	_, err = client.ListSessions(ctx, sdk.ListSessionsRequest{Limit: 201})
	wantAPIError(t, err, http.StatusBadRequest, "invalid_params")
}

func TestWorkspaceDeletionCascadesOverSessions(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	_, client := embedded(t)
	workspace := createWorkspace(t, client)
	session := createSession(t, client, workspace.ID, "")
	survivor := createSession(t, client, createWorkspace(t, client).ID, "survivor")

	if err := client.DeleteWorkspace(ctx, workspace.ID); err != nil {
		t.Fatalf("DeleteWorkspace: %v", err)
	}
	_, err := client.GetSession(ctx, session.ID)
	wantAPIError(t, err, http.StatusNotFound, "session_not_found")
	for _, err := range client.SessionLog(ctx, session.ID, 0, false) {
		wantAPIError(t, err, http.StatusNotFound, "session_not_found")
	}
	if _, err := client.GetSession(ctx, survivor.ID); err != nil {
		t.Errorf("GetSession in another workspace after the delete: %v", err)
	}
	if _, err := os.Stat(filepath.Join(workspace.Root)); err != nil {
		t.Errorf("root after workspace delete: %v", err)
	}
}

func TestOversizedRequestBodyIsRefused(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	srv, err := server.Start(ctx, server.Options{StateDir: t.TempDir(), ConfigHome: t.TempDir(), Logger: quietLogger()})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = srv.Shutdown(ctx) })
	client, err := srv.Client()
	if err != nil {
		t.Fatalf("Client: %v", err)
	}

	// The facade builds typed requests, so exceed the 1 MiB limit directly.
	oversized, err := client.API().CreateWorkspace(ctx, &protocol.CreateWorkspaceRequest{
		Root: protocol.NewOptString("/" + strings.Repeat("x", 1<<20)),
	})
	var status *protocol.ErrorStatusCode
	if oversized != nil || !errors.As(err, &status) {
		t.Fatalf("oversized request = %+v, %v; want a typed refusal", oversized, err)
	}
	if status.StatusCode != http.StatusRequestEntityTooLarge || status.Response.Error.Code != "payload_too_large" {
		t.Errorf("refusal = %d %q, want 413 payload_too_large", status.StatusCode, status.Response.Error.Code)
	}
}

// A client that asks for a sequence beyond the log is not told the log is
// complete to that sequence: log.synced reports where the log really ends,
// and live events continue from there.
func TestSessionLogReportsTheLogsOwnWatermark(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	_, client := embedded(t)
	workspace := createWorkspace(t, client)
	session := createSession(t, client, workspace.ID, "")

	if got := described(readLog(t, ctx, client, session.ID, 50)); !reflect.DeepEqual(got, []string{"log.synced:1"}) {
		t.Errorf("log after 50 = %v, want no durable events and log.synced:1", got)
	}

	out, stop := pump(t, func(ctx context.Context) iter.Seq2[protocol.EventEnvelope, error] {
		return client.SessionLog(ctx, session.ID, 50, true)
	})
	synced := expectStream(t, out, "log.synced:1")
	data, err := protocol.DecodeEventData(protocol.EventLogSynced, protocol.EventVersion1, synced.Data)
	if err != nil {
		t.Fatalf("decode log.synced: %v", err)
	}
	if watermark := data.(*protocol.LogSyncedData).Watermark; watermark != 1 {
		t.Errorf("log.synced watermark = %d, want the log's own last sequence 1", watermark)
	}
	if _, err := client.RenameSession(ctx, session.ID, "still in order"); err != nil {
		t.Fatalf("RenameSession: %v", err)
	}
	expectStream(t, out, "session.renamed:2")
	stop()
}
