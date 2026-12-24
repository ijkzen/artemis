package clientkit_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
)

// The session lifecycle commands: fork, delete, move, export, the staged
// revert, the workspace's worktree list, and the background jobs. Each posts
// or reads the documented endpoint and decodes the documented reply; a
// scripted failure surfaces as the typed APIError.

// queryHits returns the raw queries recorded for a path suffix.
func (f *cmdServer) queryHits(suffix string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.queries[suffix]...)
}

// TestConnectionForkSessionPostsAndDecodesTheFork proves the fork command
// posts to the fork endpoint with no body and decodes the new session.
func TestConnectionForkSessionPostsAndDecodesTheFork(t *testing.T) {
	t.Parallel()

	fake := newCmdServer()
	fake.answer("/fork", http.StatusCreated,
		`{"id":"ses_0192f3a1-7b1c-7d2e-8f3a-123456789abc","workspaceID":"`+watchWorkspace+`",`+
			`"directory":"/repo","title":"Forked","status":"idle","depth":0,"created":9,"updated":9}`)
	conn := newCmdConn(t, fake)

	forked, err := conn.ForkSession(context.Background(), protocol.ID(watchSession))
	if err != nil {
		t.Fatalf("ForkSession: %v", err)
	}
	if forked.ID != protocol.ID("ses_0192f3a1-7b1c-7d2e-8f3a-123456789abc") || forked.Title != "Forked" {
		t.Fatalf("fork = %+v, want the decoded forked session", forked)
	}
	if got := fake.hits("/fork"); got != 1 {
		t.Fatalf("fork posted %d times, want 1", got)
	}
	if body := fake.lastPost("/fork"); body != "" {
		t.Errorf("fork body = %q, want empty", body)
	}
}

// TestConnectionDeleteSessionSendsTheDelete proves the delete command issues
// DELETE on the session endpoint and accepts the empty 204.
func TestConnectionDeleteSessionSendsTheDelete(t *testing.T) {
	t.Parallel()

	fake := newCmdServer()
	fake.answer("/"+watchSession, http.StatusNoContent, "")
	conn := newCmdConn(t, fake)

	if err := conn.DeleteSession(context.Background(), protocol.ID(watchSession)); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
}

// TestConnectionMoveSessionPostsTheWorktree proves the move command posts the
// worktree selection and decodes the moved session; an unset worktree moves
// the session back to the root.
func TestConnectionMoveSessionPostsTheWorktree(t *testing.T) {
	t.Parallel()

	const worktree = "wkt_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	fake := newCmdServer()
	fake.answer("/move", http.StatusOK,
		`{"id":"`+watchSession+`","workspaceID":"`+watchWorkspace+`","directory":"/worktrees/review",`+
			`"title":"Wire test","status":"idle","depth":0,"created":5,"updated":11}`)
	conn := newCmdConn(t, fake)

	moved, err := conn.MoveSession(context.Background(), protocol.ID(watchSession),
		&protocol.MoveSessionRequest{WorktreeID: protocol.NewOptID(protocol.ID(worktree))})
	if err != nil {
		t.Fatalf("MoveSession: %v", err)
	}
	if moved.Directory != "/worktrees/review" {
		t.Fatalf("moved session directory = %q, want the worktree path", moved.Directory)
	}
	var sent protocol.MoveSessionRequest
	if err := json.Unmarshal([]byte(fake.lastPost("/move")), &sent); err != nil {
		t.Fatalf("decode sent move: %v", err)
	}
	if sent.WorktreeID.Or("") != worktree {
		t.Errorf("sent worktree = %q, want %q", sent.WorktreeID.Or(""), worktree)
	}

	// Back to the root: the request carries no worktree.
	fake.answer("/move", http.StatusOK,
		`{"id":"`+watchSession+`","workspaceID":"`+watchWorkspace+`","directory":"/repo",`+
			`"title":"Wire test","status":"idle","depth":0,"created":5,"updated":12}`)
	if _, err := conn.MoveSession(context.Background(), protocol.ID(watchSession),
		&protocol.MoveSessionRequest{}); err != nil {
		t.Fatalf("MoveSession back to the root: %v", err)
	}
	body := fake.lastPost("/move")
	if strings.Contains(body, "worktreeID") {
		t.Errorf("a root move carries a worktree: %s", body)
	}
}

// Directory moves send the canonical target path and background handoff posts
// to /background, decoding the converted task list.
func TestConnectionMoveDirectoryAndBackgroundSession(t *testing.T) {
	t.Parallel()

	fake := newCmdServer()
	fake.answer("/move", http.StatusOK,
		`{"id":"`+watchSession+`","workspaceID":"`+watchWorkspace+`","directory":"/new-dir",`+
			`"title":"Wire test","status":"busy","depth":0,"created":5,"updated":11}`)
	conn := newCmdConn(t, fake)
	_, err := conn.MoveSession(context.Background(), protocol.ID(watchSession),
		&protocol.MoveSessionRequest{Directory: protocol.NewOptString("/new-dir")})
	if err != nil {
		t.Fatalf("MoveSession directory: %v", err)
	}
	var sent protocol.MoveSessionRequest
	if err := json.Unmarshal([]byte(fake.lastPost("/move")), &sent); err != nil {
		t.Fatalf("decode sent move: %v", err)
	}
	if sent.Directory.Or("") != "/new-dir" || sent.WorktreeID.Or("") != "" {
		t.Errorf("sent move body = %+v", sent)
	}

	fake.answer("/background", http.StatusOK,
		`{"items":[{"id":"job_1","type":"shell","title":"make test"}]}`)
	result, err := conn.BackgroundSession(context.Background(), protocol.ID(watchSession))
	if err != nil {
		t.Fatalf("BackgroundSession: %v", err)
	}
	if len(result.Items) != 1 || result.Items[0].ID != "job_1" || result.Items[0].Type != protocol.BackgroundWorkItemTypeShell {
		t.Fatalf("BackgroundSession result = %+v", result)
	}
	if got := fake.hits("/background"); got != 1 {
		t.Fatalf("background hits = %d, want 1", got)
	}
}

// exportServer serves one scripted export response with its headers.
type exportServer struct {
	status      int
	body        string
	disposition string
	queries     []string
}

func (f *exportServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/meta" {
		writeJSON(w, http.StatusOK, fakeMeta{
			protocolVersion: protocol.ProtocolVersion,
			fingerprint:     protocol.FormatFingerprint(connPin),
			minClient:       protocol.MinClientVersion,
		})
		return
	}
	if strings.HasSuffix(r.URL.Path, "/export") {
		f.queries = append(f.queries, r.URL.RawQuery)
		if f.disposition != "" {
			w.Header().Set("Content-Disposition", f.disposition)
		}
		w.WriteHeader(f.status)
		_, _ = io.WriteString(w, f.body)
		return
	}
	http.NotFound(w, r)
}

// TestConnectionExportSessionReadsTheArchive proves the export command reads
// the streamed zip and the Content-Disposition filename.
func TestConnectionExportSessionReadsTheArchive(t *testing.T) {
	t.Parallel()

	fake := &exportServer{
		status:      http.StatusOK,
		body:        "ZIPBYTES",
		disposition: "attachment; filename=" + watchSession + ".artemis-session.zip",
	}
	conn, err := clientkit.NewConnection(clientkit.ConnectionConfig{
		Endpoint:  "http://artemis.invalid",
		Pin:       connPin,
		Tokens:    clientkit.StaticToken("test-token"),
		Transport: clientkit.NewHandlerTransport(fake),
	})
	if err != nil {
		t.Fatalf("NewConnection: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	data, filename, err := conn.ExportSession(context.Background(), protocol.ID(watchSession), true)
	if err != nil {
		t.Fatalf("ExportSession: %v", err)
	}
	if string(data) != "ZIPBYTES" {
		t.Fatalf("export body = %q, want the archive bytes", data)
	}
	if filename != watchSession+".artemis-session.zip" {
		t.Fatalf("export filename = %q, want the disposition name", filename)
	}
	if len(fake.queries) != 1 || fake.queries[0] != "includeChildren=true" {
		t.Fatalf("export queries = %v, want includeChildren=true", fake.queries)
	}
}

// TestConnectionListWorktreesReadsTheList proves the worktree listing reads
// the workspace-restricted endpoint and decodes the items.
func TestConnectionListWorktreesReadsTheList(t *testing.T) {
	t.Parallel()

	fake := newCmdServer()
	fake.answer("/worktrees", http.StatusOK,
		`{"items":[{"id":"wkt_0192f3a0-7b1c-7d2e-8f3a-123456789abc","workspaceID":"`+watchWorkspace+`",`+
			`"name":"review","path":"/worktrees/review","branch":"artemis/review","state":"ready","created":5}]}`)
	conn := newCmdConn(t, fake)

	list, err := conn.ListWorktrees(context.Background(), protocol.ID(watchWorkspace))
	if err != nil {
		t.Fatalf("ListWorktrees: %v", err)
	}
	if len(list.Items) != 1 || list.Items[0].Name != "review" || list.Items[0].State != protocol.WorktreeStateReady {
		t.Fatalf("worktrees = %+v, want the decoded item", list.Items)
	}
	if got := fake.queryHits("/worktrees"); len(got) != 1 || got[0] != "workspaceID="+watchWorkspace {
		t.Fatalf("worktrees queries = %v, want the workspace restriction", got)
	}
}

// TestConnectionStageRevertPostsTheSnapshot proves the stage command posts
// the snapshot selection and decodes the staged plan.
func TestConnectionStageRevertPostsTheSnapshot(t *testing.T) {
	t.Parallel()

	const snapshot = "stp_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	fake := newCmdServer()
	fake.answer("/stage", http.StatusOK,
		`{"sessionID":"`+watchSession+`","snapshotID":"`+snapshot+`","step":7,`+
			`"files":[{"path":"a.go","status":"restored"}],"diff":"diff","created":11}`)
	conn := newCmdConn(t, fake)

	staged, err := conn.StageRevert(context.Background(), protocol.ID(watchSession), protocol.ID(snapshot))
	if err != nil {
		t.Fatalf("StageRevert: %v", err)
	}
	if staged.SnapshotID != protocol.ID(snapshot) {
		t.Fatalf("staged revert = %+v, want the snapshot named", staged)
	}
	var sent protocol.RevertRequest
	if err := json.Unmarshal([]byte(fake.lastPost("/stage")), &sent); err != nil {
		t.Fatalf("decode sent revert: %v", err)
	}
	if sent.SnapshotID != protocol.ID(snapshot) {
		t.Errorf("sent snapshot = %q, want %q", sent.SnapshotID, snapshot)
	}
}

// TestConnectionJobsReadsTheListAndDetail proves the jobs commands read the
// list, the bounded detail, and post the cancellation.
func TestConnectionJobsReadsTheListAndDetail(t *testing.T) {
	t.Parallel()

	const job = "job_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	fake := newCmdServer()
	fake.answer("/jobs", http.StatusOK,
		`{"items":[{"id":"`+job+`","sessionID":"`+watchSession+`","workspaceID":"`+watchWorkspace+`",`+
			`"toolCallID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc","command":"npm run dev",`+
			`"workdir":"/repo","shell":"/bin/zsh","status":"running","started":5,"outputBytes":3,"truncated":false,"timedOut":false}]}`)
	fake.answer("/"+job, http.StatusOK,
		`{"id":"`+job+`","sessionID":"`+watchSession+`","workspaceID":"`+watchWorkspace+`",`+
			`"toolCallID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc","command":"npm run dev",`+
			`"workdir":"/repo","shell":"/bin/zsh","status":"running","started":5,"outputBytes":3,`+
			`"truncated":false,"timedOut":false,"output":"..."}`)
	fake.answer("/cancel", http.StatusAccepted, "")
	conn := newCmdConn(t, fake)

	list, err := conn.ListJobs(context.Background(), protocol.ID(watchSession))
	if err != nil {
		t.Fatalf("ListJobs: %v", err)
	}
	if len(list.Items) != 1 || list.Items[0].Command != "npm run dev" {
		t.Fatalf("jobs = %+v, want the decoded item", list.Items)
	}

	detail, err := conn.GetJob(context.Background(), protocol.ID(watchSession), protocol.ID(job))
	if err != nil {
		t.Fatalf("GetJob: %v", err)
	}
	if detail.ID != protocol.ID(job) || detail.Output != "..." {
		t.Fatalf("job detail = %+v, want the decoded detail", detail)
	}
	if err := conn.CancelJob(context.Background(), protocol.ID(watchSession), protocol.ID(job)); err != nil {
		t.Fatalf("CancelJob: %v", err)
	}
	if got := fake.hits("/cancel"); got != 1 {
		t.Fatalf("cancel posted %d times, want 1", got)
	}
}

// TestConnectionSessionCommandErrorIsTyped proves a scripted failure surfaces
// as the typed APIError carrying the server's code.
func TestConnectionSessionCommandErrorIsTyped(t *testing.T) {
	t.Parallel()

	fake := newCmdServer()
	fake.answer("/fork", http.StatusConflict, errorBody(409, "api", "busy", "an execution is open"))
	conn := newCmdConn(t, fake)

	_, err := conn.ForkSession(context.Background(), protocol.ID(watchSession))
	apiErr, ok := err.(*clientkit.APIError)
	if !ok {
		t.Fatalf("fork error = %v, want the typed APIError", err)
	}
	if apiErr.Status != 409 || apiErr.Code != "busy" {
		t.Fatalf("api error = %+v, want 409 busy", apiErr)
	}
}
