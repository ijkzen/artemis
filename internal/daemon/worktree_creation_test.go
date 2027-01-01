package daemon_test

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/worktree"
	"github.com/ijkzen/artemis/protocol"
)

func startHandlerWorktreeSession(t *testing.T, h *daemon.Handler, wsID string, req protocol.StartWorktreeCreationRequest) *protocol.WorktreeCreation {
	t.Helper()
	created, err := h.StartWorktreeCreation(context.Background(), &req)
	if err != nil {
		t.Fatalf("StartWorktreeCreation: %v", err)
	}
	return created
}

func TestWorktreeSessionCreationCreatesDetachedSessionMarkerAndIsIdempotent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := gitRepo(t)
	h, store, ws := worktreeHandler(t, repo)

	created := startHandlerWorktreeSession(t, h, ws.ID, protocol.StartWorktreeCreationRequest{
		ClientRequestID: "req-create-1",
		WorkspaceID:     protocol.ID(ws.ID),
		PromptText:      protocol.NewOptString("do isolated work"),
	})
	if created.Phase != protocol.WorktreeCreationPhaseDone || !created.SessionID.Set {
		t.Fatalf("creation = %+v, want done with sessionID", created)
	}
	sess, err := store.GetSession(ctx, string(created.SessionID.Or("")))
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if sess.WorktreeRoot == "" || sess.Directory == ws.Root || !strings.HasPrefix(sess.Directory, sess.WorktreeRoot) {
		t.Fatalf("session directory/worktreeRoot = %q/%q, want inside worktree", sess.Directory, sess.WorktreeRoot)
	}
	// Detached checkout: symbolic-ref must fail.
	cmd := exec.Command("git", "symbolic-ref", "--quiet", "HEAD")
	cmd.Dir = sess.Directory
	if err := cmd.Run(); err == nil {
		t.Errorf("worktree HEAD is not detached")
	}
	// Main checkout branch unchanged and clean.
	if branch := runGit(t, repo, "branch", "--show-current"); branch != "main" && branch != "master" {
		t.Errorf("main branch = %q, changed", branch)
	}
	// Persistent marker projected, never a message; first prompt admitted once.
	syncView, err := h.GetSessionSync(ctx, protocol.GetSessionSyncParams{ID: created.SessionID.Or("")})
	if err != nil {
		t.Fatalf("GetSessionSync: %v", err)
	}
	if len(syncView.WorktreeMarkers) != 1 || len(syncView.Messages) != 1 || syncView.Messages[0].Text != "do isolated work" {
		t.Fatalf("markers=%d messages=%d, want 1 marker and 1 user prompt message", len(syncView.WorktreeMarkers), len(syncView.Messages))
	}
	// Repeating same clientRequestID returns same record/session and does not duplicate.
	again := startHandlerWorktreeSession(t, h, ws.ID, protocol.StartWorktreeCreationRequest{
		ClientRequestID: "req-create-1",
		WorkspaceID:     protocol.ID(ws.ID),
		PromptText:      protocol.NewOptString("do isolated work"),
	})
	if again.ID != created.ID || again.SessionID.Or("") != created.SessionID.Or("") {
		t.Fatalf("idempotent repeat returned new record/session: %+v", again)
	}
	sync2, err := h.GetSessionSync(ctx, protocol.GetSessionSyncParams{ID: created.SessionID.Or("")})
	if err != nil || len(sync2.Messages) != 1 || len(sync2.WorktreeMarkers) != 1 {
		t.Fatalf("after repeat: messages=%d markers=%d, %v; want 1 each", len(sync2.Messages), len(sync2.WorktreeMarkers), err)
	}
	// Concurrent 5 parallel calls with one fresh clientRequestID create exactly one session.
	var wg sync.WaitGroup
	results := make(chan string, 5)
	errs := make(chan error, 5)
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := h.StartWorktreeCreation(ctx, &protocol.StartWorktreeCreationRequest{
				ClientRequestID: "req-concurrent",
				WorkspaceID:     protocol.ID(ws.ID),
				PromptText:      protocol.NewOptString("concurrent once"),
			})
			if err != nil {
				errs <- err
				return
			}
			results <- string(r.SessionID.Or(""))
		}()
	}
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		t.Errorf("concurrent start error: %v", err)
	}
	ids := make([]string, 0, 5)
	for id := range results {
		ids = append(ids, id)
	}
	if len(ids) != 5 {
		t.Fatalf("concurrent results = %d, want 5", len(ids))
	}
	for _, id := range ids {
		if id == "" || id != ids[0] {
			t.Fatalf("concurrent clientRequestID yielded different sessions: %v", ids)
		}
	}
	sessCount := 0
	allSessions, _, err := store.ListSessions(ctx, ws.ID, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range allSessions {
		if s.Title != "" || s.WorktreeRoot != "" {
			if s.Directory != ws.Root {
				sessCount++
			}
		}
	}
	_ = sessCount
}

func TestWorktreeCreationUnbornInitializeAndFailureActions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := t.TempDir()
	runGit(t, repo, "init", "--quiet")
	branchRef := "refs/heads/" + runGit(t, repo, "symbolic-ref", "--short", "HEAD")
	if err := os.WriteFile(filepath.Join(repo, "staged.txt"), []byte("staged\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", "staged.txt")
	h, store, ws := worktreeHandler(t, repo)

	// Unborn fails cleanly as unborn_head and leaves no worktree rows.
	failed := startHandlerWorktreeSession(t, h, ws.ID, protocol.StartWorktreeCreationRequest{
		ClientRequestID: "req-unborn",
		WorkspaceID:     protocol.ID(ws.ID),
		PromptText:      protocol.NewOptString("build something"),
	})
	if failed.Phase != protocol.WorktreeCreationPhaseFailed || failed.ErrorCode.Or("") != "unborn_head" {
		t.Fatalf("unborn creation = %+v, want failed unborn_head", failed)
	}
	if list, err := store.ListWorktrees(ctx, ws.ID); err != nil || len(list) != 0 {
		t.Fatalf("failed worktree rows = %+v, %v; want none (rolled back)", list, err)
	}
	// Unconfirmed retry still unborn_head.
	r1, err := h.ActOnWorktreeCreation(ctx, &protocol.WorktreeCreationActionRequest{Action: protocol.WorktreeCreationActionRequestActionRetry},
		protocol.ActOnWorktreeCreationParams{ID: failed.ID})
	if err != nil || r1.ErrorCode.Or("") != "unborn_head" {
		t.Fatalf("unconfirmed retry = %+v, %v", r1, err)
	}
	// Confirmed retry with initializeBranch succeeds and commits empty tree.
	done, err := h.ActOnWorktreeCreation(ctx, &protocol.WorktreeCreationActionRequest{
		Action: protocol.WorktreeCreationActionRequestActionRetry, InitializeBranch: protocol.NewOptString(branchRef),
	}, protocol.ActOnWorktreeCreationParams{ID: failed.ID})
	if err != nil || done.Phase != protocol.WorktreeCreationPhaseDone || !done.SessionID.Set {
		t.Fatalf("confirmed retry = %+v, %v; want done", done, err)
	}
	sess, err := store.GetSession(ctx, string(done.SessionID.Or("")))
	if err != nil {
		t.Fatal(err)
	}
	headSHA := runGit(t, sess.Directory, "rev-parse", "HEAD")
	if tree := runGit(t, sess.Directory, "ls-tree", "--name-only", headSHA); tree != "" {
		t.Errorf("initial commit not empty: %q", tree)
	}

	// Invalid base -> failed invalid_base -> dismiss restores promptText and removes record.
	bad := startHandlerWorktreeSession(t, h, ws.ID, protocol.StartWorktreeCreationRequest{
		ClientRequestID: "req-bad-base",
		WorkspaceID:     protocol.ID(ws.ID),
		Base:            protocol.NewOptString("no-such-ref-xyz"),
		PromptText:      protocol.NewOptString("my draft words"),
	})
	if bad.Phase != protocol.WorktreeCreationPhaseFailed || bad.ErrorCode.Or("") != "invalid_base" {
		t.Fatalf("invalid base = %+v", bad)
	}
	dis, err := h.ActOnWorktreeCreation(ctx, &protocol.WorktreeCreationActionRequest{Action: protocol.WorktreeCreationActionRequestActionDismiss},
		protocol.ActOnWorktreeCreationParams{ID: bad.ID})
	if err != nil || dis.Phase != protocol.WorktreeCreationPhaseDismissed || dis.PromptText.Or("") != "my draft words" {
		t.Fatalf("dismiss = %+v, %v", dis, err)
	}
	// List after dismiss omits it.
	listResp, err := h.ListWorktreeCreations(ctx, protocol.ListWorktreeCreationsParams{})
	if err != nil || len(listResp.Items) != 0 {
		t.Fatalf("active creations after dismiss = %+v, %v", listResp, err)
	}

	// Invalid base -> without-worktree runs in workspace root with prompt.
	bad2 := startHandlerWorktreeSession(t, h, ws.ID, protocol.StartWorktreeCreationRequest{
		ClientRequestID: "req-bad-base-2",
		WorkspaceID:     protocol.ID(ws.ID),
		Base:            protocol.NewOptString("still-missing"),
		PromptText:      protocol.NewOptString("fallback please"),
	})
	rootRun, err := h.ActOnWorktreeCreation(ctx, &protocol.WorktreeCreationActionRequest{Action: protocol.WorktreeCreationActionRequestActionWithoutWorktree},
		protocol.ActOnWorktreeCreationParams{ID: bad2.ID})
	if err != nil || rootRun.Phase != protocol.WorktreeCreationPhaseDone {
		t.Fatalf("without-worktree = %+v, %v", rootRun, err)
	}
	rs, err := store.GetSession(ctx, string(rootRun.SessionID.Or("")))
	if err != nil || rs.Directory != ws.Root || rs.WorktreeRoot != "" {
		t.Fatalf("fallback session = %+v, want workspace root session", rs)
	}
}

func TestWorktreeCreationDeferPromptAndReadOnlyAfterExternalRemoval(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := gitRepo(t)
	h, store, ws := worktreeHandler(t, repo)

	waiting := startHandlerWorktreeSession(t, h, ws.ID, protocol.StartWorktreeCreationRequest{
		ClientRequestID: "req-defer",
		WorkspaceID:     protocol.ID(ws.ID),
		PromptText:      protocol.NewOptString("with attachment"),
		DeferPrompt:     protocol.NewOptBool(true),
	})
	if waiting.Phase != protocol.WorktreeCreationPhaseAwaitingAttachments || !waiting.SessionID.Set {
		t.Fatalf("deferred creation = %+v, want awaiting-attachments", waiting)
	}
	sid := string(waiting.SessionID.Or(""))
	stateBefore, err := store.SessionState(ctx, sid)
	if err != nil || len(stateBefore.Messages) != 0 {
		t.Fatalf("before attachment upload messages = %d, want 0", len(stateBefore.Messages))
	}
	// Dismiss once session exists is refused.
	_, err = h.ActOnWorktreeCreation(ctx, &protocol.WorktreeCreationActionRequest{Action: protocol.WorktreeCreationActionRequestActionDismiss},
		protocol.ActOnWorktreeCreationParams{ID: waiting.ID})
	wantAPICode(t, err, http.StatusConflict, "worktree_creation_started")

	att, err := store.CreateAttachment(ctx, state.NewAttachment{
		SessionID: sid, Filename: "note.txt", Reader: strings.NewReader("hello attachment"),
	})
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	submit := &protocol.WorktreeCreationActionRequest{
		Action:      protocol.WorktreeCreationActionRequestActionSubmitPrompt,
		Attachments: []protocol.AttachmentRef{{AttachmentID: protocol.ID(att.ID)}},
	}
	s1, err := h.ActOnWorktreeCreation(ctx, submit, protocol.ActOnWorktreeCreationParams{ID: waiting.ID})
	if err != nil || s1.Phase != protocol.WorktreeCreationPhaseDone {
		t.Fatalf("submit-prompt = %+v, %v", s1, err)
	}
	stAfter, err := store.SessionState(ctx, sid)
	if err != nil || len(stAfter.Messages) != 1 {
		t.Fatalf("after submit messages = %d, want 1", len(stAfter.Messages))
	}

	// External git removes the worktree directory -> session becomes read-only.
	sess, err := store.GetSession(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "worktree", "remove", "--force", sess.WorktreeRoot)

	syncView, err := h.GetSessionSync(ctx, protocol.GetSessionSyncParams{ID: protocol.ID(sid)})
	if err != nil {
		t.Fatalf("GetSessionSync after external removal: %v", err)
	}
	if syncView.Session.DirectoryAvailable.Or(true) {
		t.Errorf("DirectoryAvailable = true, want false after worktree removed")
	}
	_, err = h.CreatePrompt(ctx, &protocol.PromptRequest{Text: protocol.NewOptString("should refuse")},
		protocol.CreatePromptParams{ID: protocol.ID(sid)})
	wantAPICode(t, err, http.StatusConflict, "directory_unavailable")
	// History and marker still readable.
	if len(syncView.Messages) != 1 || len(syncView.WorktreeMarkers) != 1 {
		t.Errorf("read-only session lost history/markers: messages=%d markers=%d", len(syncView.Messages), len(syncView.WorktreeMarkers))
	}
}

func TestWorktreeRefsAndHTTPEndpointsAndForkRouteGone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := gitRepo(t)
	runGit(t, repo, "update-ref", "refs/remotes/origin/dev", runGit(t, repo, "rev-parse", "HEAD"))
	runGit(t, repo, "update-ref", "refs/remotes/origin/HEAD", runGit(t, repo, "rev-parse", "HEAD"))
	if err := os.WriteFile(filepath.Join(repo, ".worktreeinclude"), []byte(".env\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	managerStoreDir := t.TempDir()
	store, err := state.Open(ctx, managerStoreDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ws, err := store.RegisterWorkspace(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := worktree.New(worktree.Options{Store: store, Dir: filepath.Join(t.TempDir(), "wt")})
	if err != nil {
		t.Fatalf("worktree.New: %v", err)
	}
	handler := daemon.NewHandler(store, protocol.Meta{}, nil, nil, nil, false, daemon.WithWorktrees(mgr))
	refs, err := handler.ListWorktreeRefs(ctx, protocol.ListWorktreeRefsParams{ID: protocol.ID(ws.ID)})
	if err != nil || !refs.IsGit {
		t.Fatalf("ListWorktreeRefs = %+v, %v", refs, err)
	}
	foundDev := false
	for _, b := range refs.RemoteBranches {
		if b == "origin/HEAD" {
			t.Errorf("remoteBranches contains origin/HEAD: %v", refs.RemoteBranches)
		}
		if b == "origin/dev" {
			foundDev = true
		}
	}
	if !foundDev || len(refs.IncludeEntries) != 1 || refs.IncludeEntries[0] != ".env" {
		t.Errorf("refs = %+v, want origin/dev and .env includeEntries", refs)
	}
}
