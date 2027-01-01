package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/worktree"
	"github.com/ijkzen/artemis/protocol"
)

// maxCreationOutputBytes matches the reference's trailing 32 KiB output cap.
const (
	maxCreationOutputBytes = 32 << 10
	recentDoneCreationsCap = 128
	creationRunTimeout     = 15 * time.Minute
)

// worktreeCreationRecord is a server-memory creation orchestration record.
// Rec.mu serializes the whole start/action lifecycle so retries never race.
type worktreeCreationRecord struct {
	mu sync.Mutex

	id              string
	clientRequestID string
	workspaceID     string
	base            string
	name            string
	model           string
	promptText      string
	deferPrompt     bool
	messageID       string
	initialize      string

	phase        protocol.WorktreeCreationPhase
	worktreeID   string
	worktreePath string
	sessionID    string
	output       string
	copiedFiles  int64
	errorCode    string
	unbornBranch string
	errorDetail  string
	createdMs    int64
	lastPublish  time.Time
}

func (r *worktreeCreationRecord) appendOutput(text string) {
	if text == "" {
		return
	}
	r.output += text
	if len(r.output) > maxCreationOutputBytes {
		r.output = r.output[len(r.output)-maxCreationOutputBytes:]
	}
}

func (r *worktreeCreationRecord) clearError() {
	r.errorCode = ""
	r.errorDetail = ""
	r.unbornBranch = ""
}

func (r *worktreeCreationRecord) refLabel() string {
	if strings.TrimSpace(r.base) == "" {
		return "HEAD"
	}
	return strings.TrimSpace(r.base)
}

func (r *worktreeCreationRecord) toWire(forList bool) protocol.WorktreeCreation {
	out := protocol.WorktreeCreation{
		ID:              r.id,
		ClientRequestID: r.clientRequestID,
		WorkspaceID:     protocol.ID(r.workspaceID),
		Phase:           r.phase,
		Created:         r.createdMs,
	}
	if ref := r.refLabel(); ref != "" {
		out.Ref = protocol.NewOptString(ref)
	}
	if r.worktreeID != "" {
		out.WorktreeID = protocol.NewOptID(protocol.ID(r.worktreeID))
	}
	if r.worktreePath != "" {
		out.WorktreePath = protocol.NewOptString(r.worktreePath)
	}
	if r.sessionID != "" {
		out.SessionID = protocol.NewOptID(protocol.ID(r.sessionID))
	}
	if r.output != "" {
		out.Output = protocol.NewOptString(r.output)
	}
	if r.copiedFiles != 0 {
		out.CopiedFiles = protocol.NewOptInt64(r.copiedFiles)
	}
	if r.errorCode != "" {
		out.ErrorCode = protocol.NewOptString(r.errorCode)
	}
	if r.errorDetail != "" {
		out.ErrorDetail = protocol.NewOptString(r.errorDetail)
	}
	if r.unbornBranch != "" {
		out.UnbornBranch = protocol.NewOptString(r.unbornBranch)
	}
	summary := promptSummary(r.promptText)
	if summary != "" {
		out.PromptSummary = protocol.NewOptString(summary)
	}
	if !forList && r.promptText != "" {
		out.PromptText = protocol.NewOptString(r.promptText)
	}
	return out
}

func promptSummary(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	runes := []rune(text)
	if len(runes) > 80 {
		runes = runes[:80]
	}
	return string(runes)
}

func (h *Handler) ensureWorktreeMapsLocked() {
	if h.worktreeCreations == nil {
		h.worktreeCreations = make(map[string]*worktreeCreationRecord)
	}
	if h.worktreeCreationsRecent == nil {
		h.worktreeCreationsRecent = make(map[string]*worktreeCreationRecord)
	}
}

func (h *Handler) putRecentWorktreeLocked(rec *worktreeCreationRecord) {
	h.ensureWorktreeMapsLocked()
	h.worktreeCreationsRecent[rec.id] = rec
	h.worktreeRecentOrder = append(h.worktreeRecentOrder, rec.id)
	for len(h.worktreeRecentOrder) > recentDoneCreationsCap {
		oldest := h.worktreeRecentOrder[0]
		h.worktreeRecentOrder = h.worktreeRecentOrder[1:]
		delete(h.worktreeCreationsRecent, oldest)
	}
}

func (h *Handler) finishWorktreeRecord(rec *worktreeCreationRecord) {
	h.worktreeCreationsMu.Lock()
	h.ensureWorktreeMapsLocked()
	delete(h.worktreeCreations, rec.id)
	h.putRecentWorktreeLocked(rec)
	h.worktreeCreationsMu.Unlock()
}

func (h *Handler) lookupWorktreeRecord(id string) *worktreeCreationRecord {
	h.worktreeCreationsMu.Lock()
	defer h.worktreeCreationsMu.Unlock()
	if rec, ok := h.worktreeCreations[id]; ok {
		return rec
	}
	return h.worktreeCreationsRecent[id]
}

func (h *Handler) lookupWorktreeByClientLocked(clientID, workspaceID string) *worktreeCreationRecord {
	for _, rec := range h.worktreeCreations {
		if rec.clientRequestID == clientID && rec.workspaceID == workspaceID {
			return rec
		}
	}
	for _, rec := range h.worktreeCreationsRecent {
		if rec.clientRequestID == clientID && rec.workspaceID == workspaceID {
			return rec
		}
	}
	return nil
}

func (h *Handler) publishWorktreeCreation(rec *worktreeCreationRecord, force bool) {
	if !force && (rec.phase == protocol.WorktreeCreationPhaseCreating || rec.phase == protocol.WorktreeCreationPhaseStartingSession) {
		if time.Since(rec.lastPublish) < 120*time.Millisecond {
			return
		}
	}
	rec.lastPublish = time.Now()
	data := &protocol.WorktreeCreationUpdatedData{Creation: rec.toWire(false)}
	h.publishWorktreeEvent(protocol.EventWorktreeCreationUpdated, rec.workspaceID, data)
}

func (h *Handler) publishWorktreeEvent(eventType, workspaceID string, data protocol.EventData) {
	if h.publish != nil {
		h.publish(eventType, "", workspaceID, data)
		return
	}
	if h.store != nil {
		raw, err := json.Marshal(data)
		if err == nil {
			h.store.PublishTransient(state.NewTransientEvent(eventType, "", workspaceID, protocol.EventVersion1, raw))
		}
	}
}

// ListWorktreeRefs implements GET /api/v1/workspaces/{id}/worktree-refs.
func (h *Handler) ListWorktreeRefs(ctx context.Context, params protocol.ListWorktreeRefsParams) (*protocol.WorktreeRefs, error) {
	if h.worktrees == nil {
		return nil, worktreesUnavailable()
	}
	if ws, err := h.store.GetWorkspace(ctx, string(params.ID)); err == nil &&
		(ws.Root == "" || primaryRootPathStatus(ws.Root) != protocol.WorkspacePrimaryRootStatusAvailable) {
		return &protocol.WorktreeRefs{
			LocalBranches:  []string{},
			RemoteBranches: []string{},
			IncludeEntries: []string{},
		}, nil
	}
	refs, err := h.worktrees.StartRefs(ctx, string(params.ID))
	if err != nil {
		if errors.Is(err, state.ErrNotFound) {
			return nil, notFound(err, "workspace_not_found", "workspace not found")
		}
		return nil, err
	}
	out := &protocol.WorktreeRefs{
		IsGit:          refs.IsGit,
		LocalBranches:  refs.LocalBranches,
		RemoteBranches: refs.RemoteBranches,
		IncludeEntries: refs.IncludeEntries,
	}
	if out.LocalBranches == nil {
		out.LocalBranches = []string{}
	}
	if out.RemoteBranches == nil {
		out.RemoteBranches = []string{}
	}
	if out.IncludeEntries == nil {
		out.IncludeEntries = []string{}
	}
	if refs.SHA != "" {
		head := protocol.WorktreeHead{Sha: refs.SHA}
		if refs.Branch != "" {
			head.Branch = protocol.NewOptString(refs.Branch)
		}
		out.Head = protocol.NewOptWorktreeHead(head)
	}
	return out, nil
}

// StartWorktreeCreation implements POST /api/v1/worktree-creations.
func (h *Handler) StartWorktreeCreation(ctx context.Context, req *protocol.StartWorktreeCreationRequest) (*protocol.WorktreeCreation, error) {
	if h.worktrees == nil {
		return nil, worktreesUnavailable()
	}
	clientReqID := strings.TrimSpace(req.ClientRequestID)
	if clientReqID == "" || len(clientReqID) > 128 {
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest, "invalid_client_request_id", "clientRequestID must be 1..128 bytes")
	}
	workspaceID := strings.TrimSpace(string(req.WorkspaceID))
	if workspaceID == "" {
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest, "invalid_body", "workspaceID is required")
	}
	ws, err := h.store.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	}
	if ws.Root == "" || primaryRootPathStatus(ws.Root) != protocol.WorkspacePrimaryRootStatusAvailable {
		return nil, apierr.New(http.StatusConflict, apierr.TypeConflict,
			"worktree_unavailable", "the project's primary folder must be available to create a worktree")
	}

	h.worktreeCreationsMu.Lock()
	h.ensureWorktreeMapsLocked()
	if existing := h.lookupWorktreeByClientLocked(clientReqID, workspaceID); existing != nil {
		h.worktreeCreationsMu.Unlock()
		// Another request may own execution: serialize on the record mutex and
		// return the settled snapshot so every duplicate caller gets the result
		// without reading record fields without a lock.
		existing.mu.Lock()
		defer existing.mu.Unlock()
		snap := existing.toWire(false)
		return &snap, nil
	}
	rec := &worktreeCreationRecord{
		id:              "wtc_" + protocol.NewID(protocol.PrefixWorktree)[3:],
		clientRequestID: clientReqID,
		workspaceID:     workspaceID,
		base:            req.Base.Or(""),
		name:            req.Name.Or(""),
		model:           req.Model.Or(""),
		promptText:      req.PromptText.Or(""),
		deferPrompt:     req.DeferPrompt.Or(false),
		messageID:       protocol.NewID(protocol.PrefixMessage),
		phase:           protocol.WorktreeCreationPhaseCreating,
		createdMs:       time.Now().UnixMilli(),
	}
	rec.mu.Lock() // own execution before releasing map lock
	h.worktreeCreations[rec.id] = rec
	h.worktreeCreationsMu.Unlock()
	defer rec.mu.Unlock()

	// Duplicate-start idempotency: reuse a ready worktree row only if this record
	// is resuming; a fresh record runs the worktree stage from scratch.
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), creationRunTimeout)
	defer cancel()
	snap := h.runWorktreeCreation(sctx, rec)
	return &snap, nil
}

// ListWorktreeCreations implements GET /api/v1/worktree-creations.
func (h *Handler) ListWorktreeCreations(ctx context.Context, params protocol.ListWorktreeCreationsParams) (*protocol.WorktreeCreationList, error) {
	wsFilter := string(params.WorkspaceID.Or(""))
	h.worktreeCreationsMu.Lock()
	h.ensureWorktreeMapsLocked()
	recs := make([]*worktreeCreationRecord, 0, len(h.worktreeCreations))
	for _, rec := range h.worktreeCreations {
		if wsFilter != "" && rec.workspaceID != wsFilter {
			continue
		}
		recs = append(recs, rec)
	}
	h.worktreeCreationsMu.Unlock()

	items := make([]protocol.WorktreeCreation, 0, len(recs))
	for _, rec := range recs {
		rec.mu.Lock()
		items = append(items, rec.toWire(true))
		rec.mu.Unlock()
	}
	return &protocol.WorktreeCreationList{Items: items}, nil
}

// ActOnWorktreeCreation implements POST /api/v1/worktree-creations/{id}/action.
func (h *Handler) ActOnWorktreeCreation(ctx context.Context, req *protocol.WorktreeCreationActionRequest, params protocol.ActOnWorktreeCreationParams) (*protocol.WorktreeCreation, error) {
	rec := h.lookupWorktreeRecord(params.ID)
	if rec == nil {
		return nil, notFound(state.ErrNotFound, "worktree_creation_not_found", "worktree creation not found")
	}
	if !rec.mu.TryLock() {
		return nil, apierr.New(http.StatusConflict, apierr.TypeConflict, "worktree_creation_running", "this worktree creation is already running")
	}
	defer rec.mu.Unlock()

	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), creationRunTimeout)
	defer cancel()

	switch req.Action {
	case protocol.WorktreeCreationActionRequestActionRetry:
		if rec.phase == protocol.WorktreeCreationPhaseDone || rec.phase == protocol.WorktreeCreationPhaseDismissed {
			snap := rec.toWire(false)
			return &snap, nil
		}
		if init := strings.TrimSpace(req.InitializeBranch.Or("")); init != "" {
			rec.initialize = init
		}
		snap := h.retryWorktreeCreation(sctx, rec, req.Attachments)
		return &snap, nil
	case protocol.WorktreeCreationActionRequestActionWithoutWorktree:
		if rec.sessionID != "" {
			// Session already started: never delete its directory underneath it.
			if rec.phase != protocol.WorktreeCreationPhaseDone {
				snap := h.resumePrompt(sctx, rec, req.Attachments)
				return &snap, nil
			}
			snap := rec.toWire(false)
			return &snap, nil
		}
		h.cleanupRecordWorktree(sctx, rec)
		workspace, err := h.prepareProjectDirectory(sctx, rec.workspaceID)
		if err != nil {
			rec.fail("session_failed", err)
			snap := rec.toWire(false)
			return &snap, nil
		}
		rec.phase = protocol.WorktreeCreationPhaseStartingSession
		h.publishWorktreeCreation(rec, true)
		session, err := h.store.CreateSessionAt(sctx, rec.workspaceID, workspace.Root, "", "")
		if err != nil {
			rec.fail("session_failed", err)
			snap := rec.toWire(false)
			return &snap, nil
		}
		rec.sessionID = session.ID
		rec.clearError()
		if err := h.applyCreationModel(sctx, session.ID, rec.model); err != nil {
			rec.fail("session_failed", err)
			snap := rec.toWire(false)
			return &snap, nil
		}
		if rec.deferPrompt && len(req.Attachments) == 0 {
			rec.phase = protocol.WorktreeCreationPhaseAwaitingAttachments
			h.publishWorktreeCreation(rec, true)
			snap := rec.toWire(false)
			return &snap, nil
		}
		snap := h.submitFirstPrompt(sctx, rec, req.Attachments)
		return &snap, nil
	case protocol.WorktreeCreationActionRequestActionDismiss:
		if rec.sessionID != "" {
			return nil, apierr.New(http.StatusConflict, apierr.TypeConflict, "worktree_creation_started", "a session has already been created for this record; open it instead of dismissing")
		}
		h.cleanupRecordWorktree(sctx, rec)
		rec.phase = protocol.WorktreeCreationPhaseDismissed
		h.publishWorktreeCreation(rec, true)
		snap := rec.toWire(false)
		h.finishWorktreeRecord(rec)
		return &snap, nil
	case protocol.WorktreeCreationActionRequestActionSubmitPrompt:
		if rec.sessionID == "" {
			return nil, apierr.New(http.StatusConflict, apierr.TypeConflict, "worktree_creation_no_session", "no session exists yet for submit-prompt")
		}
		snap := h.resumePrompt(sctx, rec, req.Attachments)
		return &snap, nil
	default:
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest, "invalid_action", "unknown worktree creation action")
	}
}

// runWorktreeCreation runs the full new-worktree phase for a fresh record.
func (h *Handler) runWorktreeCreation(ctx context.Context, rec *worktreeCreationRecord) protocol.WorktreeCreation {
	rec.phase = protocol.WorktreeCreationPhaseCreating
	rec.clearError()
	h.publishWorktreeCreation(rec, true)

	created, err := h.worktrees.Create(ctx, rec.workspaceID, worktree.CreateOptions{
		Name:             rec.name,
		Base:             rec.base,
		InitializeBranch: rec.initialize,
		OnOutput: func(text string) {
			rec.appendOutput(text)
			h.publishWorktreeCreation(rec, false)
		},
	})
	if err != nil {
		rec.worktreeID = ""
		rec.worktreePath = ""
		rec.fail(worktreeErrorCode(err), err)
		h.publishWorktreeCreation(rec, true)
		return rec.toWire(false)
	}
	rec.worktreeID = created.ID
	rec.worktreePath = created.Path
	rec.copiedFiles = int64(created.CopiedFiles)

	return h.startSessionAndPrompt(ctx, rec, created.Worktree, rec.deferPrompt, nil)
}

// retryWorktreeCreation resumes from wherever the record already reached.
func (h *Handler) retryWorktreeCreation(ctx context.Context, rec *worktreeCreationRecord, attachments []protocol.AttachmentRef) protocol.WorktreeCreation {
	if rec.sessionID != "" {
		if rec.deferPrompt && len(attachments) == 0 {
			rec.phase = protocol.WorktreeCreationPhaseAwaitingAttachments
			h.publishWorktreeCreation(rec, true)
			return rec.toWire(false)
		}
		return h.resumePrompt(ctx, rec, attachments)
	}
	if rec.worktreeID != "" {
		wt, err := h.store.GetWorktree(ctx, rec.worktreeID)
		if err == nil && wt.State == state.WorktreeStateReady {
			if info, statErr := os.Stat(wt.Path); statErr == nil && info.IsDir() {
				// Worktree is already ready: only retry session creation + prompt.
				return h.startSessionAndPrompt(ctx, rec, wt, rec.deferPrompt && len(attachments) == 0, nil)
			}
		}
	}
	// Worktree stage failed or worktree vanished: rebuild it.
	rec.worktreeID = ""
	rec.worktreePath = ""
	rec.initialize = strings.TrimSpace(rec.initialize)
	return h.runWorktreeCreationWithInit(ctx, rec)
}

func (h *Handler) runWorktreeCreationWithInit(ctx context.Context, rec *worktreeCreationRecord) protocol.WorktreeCreation {
	rec.phase = protocol.WorktreeCreationPhaseCreating
	rec.clearError()
	h.publishWorktreeCreation(rec, true)
	created, err := h.worktrees.Create(ctx, rec.workspaceID, worktree.CreateOptions{
		Name:             rec.name,
		Base:             rec.base,
		InitializeBranch: rec.initialize,
		OnOutput: func(text string) {
			rec.appendOutput(text)
			h.publishWorktreeCreation(rec, false)
		},
	})
	if err != nil {
		rec.worktreeID = ""
		rec.worktreePath = ""
		rec.fail(worktreeErrorCode(err), err)
		h.publishWorktreeCreation(rec, true)
		return rec.toWire(false)
	}
	rec.worktreeID = created.ID
	rec.worktreePath = created.Path
	rec.copiedFiles = int64(created.CopiedFiles)
	return h.startSessionAndPrompt(ctx, rec, created.Worktree, false, nil)
}

func (h *Handler) startSessionAndPrompt(ctx context.Context, rec *worktreeCreationRecord, wt *state.Worktree, deferPrompt bool, attachments []protocol.AttachmentRef) protocol.WorktreeCreation {
	rec.phase = protocol.WorktreeCreationPhaseStartingSession
	h.publishWorktreeCreation(rec, true)

	cwd := wt.Path
	if wt.RelCwd != "" {
		cwd = filepath.Join(wt.Path, filepath.FromSlash(wt.RelCwd))
	}
	session, err := h.store.CreateSessionAt(ctx, rec.workspaceID, cwd, wt.Path, "")
	if err != nil {
		rec.fail("session_failed", err)
		h.publishWorktreeCreation(rec, true)
		return rec.toWire(false)
	}
	rec.sessionID = session.ID
	if err := h.store.BindWorktreeSession(ctx, wt.ID, session.ID); err != nil {
		h.logger.Warn("daemon: bind worktree session", "worktree", wt.ID, "session", session.ID, "error", err)
	}

	if err := h.applyCreationModel(ctx, session.ID, rec.model); err != nil {
		rec.fail("session_failed", err)
		h.publishWorktreeCreation(rec, true)
		return rec.toWire(false)
	}

	// Persistent timeline marker event: never a message, never model context.
	existingMarkers, merr := h.store.WorktreeMarkers(ctx, session.ID)
	if merr == nil && len(existingMarkers) == 0 {
		markerJSON, _ := json.Marshal(protocol.WorktreeSessionCreatedData{
			WorktreePath: wt.Path,
			SHA:          wt.BaseRef,
			Ref:          rec.refLabel(),
			Output:       tailString(rec.output, maxCreationOutputBytes),
			CopiedFiles:  rec.copiedFiles,
		})
		if _, err := h.store.Append(ctx, session.ID, protocol.EventWorktreeSessionCreated, protocol.EventVersion1, markerJSON); err != nil {
			rec.fail("session_failed", err)
			h.publishWorktreeCreation(rec, true)
			return rec.toWire(false)
		}
	}
	rec.clearError()

	if deferPrompt {
		rec.phase = protocol.WorktreeCreationPhaseAwaitingAttachments
		h.publishWorktreeCreation(rec, true)
		return rec.toWire(false)
	}
	return h.submitFirstPrompt(ctx, rec, attachments)
}

func (h *Handler) resumePrompt(ctx context.Context, rec *worktreeCreationRecord, attachments []protocol.AttachmentRef) protocol.WorktreeCreation {
	return h.submitFirstPrompt(ctx, rec, attachments)
}

func (h *Handler) submitFirstPrompt(ctx context.Context, rec *worktreeCreationRecord, attachments []protocol.AttachmentRef) protocol.WorktreeCreation {
	// Deterministic message ID + DB existence check guarantees exact-once even
	// if the first attempt committed and consumed before timing out.
	if existing, err := h.store.GetMessage(ctx, rec.messageID); err == nil && existing != nil && existing.SessionID == rec.sessionID {
		rec.phase = protocol.WorktreeCreationPhaseDone
		rec.clearError()
		h.publishWorktreeCreation(rec, true)
		snap := rec.toWire(false)
		h.finishWorktreeRecord(rec)
		return snap
	}
	_, err := h.CreatePrompt(ctx, &protocol.PromptRequest{
		ID:          protocol.NewOptID(protocol.ID(rec.messageID)),
		Text:        protocol.NewOptString(rec.promptText),
		Attachments: attachments,
	}, protocol.CreatePromptParams{ID: protocol.ID(rec.sessionID)})
	if err != nil {
		rec.fail("session_failed", err)
		h.publishWorktreeCreation(rec, true)
		return rec.toWire(false)
	}
	rec.phase = protocol.WorktreeCreationPhaseDone
	rec.clearError()
	h.publishWorktreeCreation(rec, true)
	snap := rec.toWire(false)
	h.finishWorktreeRecord(rec)
	return snap
}

func (h *Handler) applyCreationModel(ctx context.Context, sessionID, model string) error {
	if strings.TrimSpace(model) == "" {
		return nil
	}
	_, err := h.UpdateSession(ctx, &protocol.UpdateSessionRequest{
		Model: protocol.NewOptString(model),
	}, protocol.UpdateSessionParams{ID: protocol.ID(sessionID)})
	return err
}

func (h *Handler) cleanupRecordWorktree(ctx context.Context, rec *worktreeCreationRecord) {
	if rec.worktreeID == "" {
		return
	}
	wt, err := h.store.GetWorktree(ctx, rec.worktreeID)
	if err != nil {
		rec.worktreeID = ""
		rec.worktreePath = ""
		return
	}
	if err := h.worktrees.DeleteCheckout(context.WithoutCancel(ctx), wt, true); err != nil {
		h.logger.Warn("daemon: cleanup worktree creation leftover failed", "worktree", wt.ID, "error", err)
		return
	}
	rec.worktreeID = ""
	rec.worktreePath = ""
}

func (r *worktreeCreationRecord) fail(code string, err error) {
	r.phase = protocol.WorktreeCreationPhaseFailed
	r.errorCode = code
	if err != nil {
		r.errorDetail = err.Error()
	}
	var ube *worktree.UnbornHeadError
	if errors.As(err, &ube) {
		r.unbornBranch = ube.Ref
	}
}

func worktreeErrorCode(err error) string {
	switch {
	case errors.Is(err, worktree.ErrUnbornHead):
		return "unborn_head"
	case errors.Is(err, worktree.ErrInvalidBase):
		return "invalid_base"
	case errors.Is(err, worktree.ErrInvalidName):
		return "invalid_name"
	case errors.Is(err, worktree.ErrStartRefMissingSubdir):
		return "start_ref_missing_subdir"
	case errors.Is(err, worktree.ErrCopyFailed), errors.Is(err, worktree.ErrUnsafeInclude):
		return "copy_failed"
	case errors.Is(err, worktree.ErrNotGit):
		return "not_repository"
	case errors.Is(err, worktree.ErrRootInsideWorkspace):
		return "worktree_root_inside_workspace"
	case errors.Is(err, worktree.ErrNameExhausted):
		return "name_exhausted"
	default:
		return "git_failed"
	}
}

func tailString(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[len(s)-max:]
}

// toWorktreeMarker converts a state marker row to the wire DTO.
func toWorktreeMarker(m *state.WorktreeMarker) protocol.WorktreeMarker {
	out := protocol.WorktreeMarker{
		Seq:          m.Seq,
		WorktreePath: m.WorktreePath,
		Sha:          m.SHA,
		Created:      m.CreatedMs,
	}
	if m.Ref != "" {
		out.Ref = protocol.NewOptString(m.Ref)
	}
	if m.Output != "" {
		out.Output = protocol.NewOptString(m.Output)
	}
	if m.CopiedFiles != 0 {
		out.CopiedFiles = protocol.NewOptInt64(m.CopiedFiles)
	}
	return out
}
