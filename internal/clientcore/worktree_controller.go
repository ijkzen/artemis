package clientcore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"sync"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
)

// WorktreeDraftFile is one draft attachment from the client's point of view:
// either a local Path still to upload after session creation, or an already
// uploaded server Ref.
type WorktreeDraftFile struct {
	Path string
	Name string
	Ref  AttachmentRef
}

// WorktreeJobView is an immutable UI snapshot of one workspace's worktree
// session creation. Empty view (ok=false) means composer shows normally.
type WorktreeJobView struct {
	WorkspaceID     string
	ClientRequestID string
	CreationID      string
	Phase           WorktreeCreationPhase
	PromptText      string
	Model           string
	Ref             string
	Output          string
	ErrorCode       string
	ErrorDetail     string
	UnbornBranch    string
	SessionID       string
	Running         bool
}

// WorktreeControllerHooks bridge the platform-independent controller to the
// shell's main thread, attachment uploader, and navigation.
type WorktreeControllerHooks struct {
	// OnMain schedules fn on the UI thread and repaints the window (win.Update).
	OnMain func(fn func())
	// RestoreDraft puts text/files/model back into the workspace draft and
	// clears its worktree toggle. Runs inside OnMain.
	RestoreDraft func(workspace, text string, files []WorktreeDraftFile, model string)
	// OpenSession navigates to and focuses the newly created session. Runs in OnMain.
	OpenSession func(server *ServerCore, workspace string, sessionID ID, promptText string)
}

type worktreeJobEntry struct {
	view  WorktreeJobView
	files []WorktreeDraftFile
}

// WorktreeController drives "new session in a worktree" client flows for both
// shells. It is safe for concurrent use from goroutines and the UI thread.
type WorktreeController struct {
	hooks WorktreeControllerHooks
	mu    sync.Mutex
	jobs  map[string]*worktreeJobEntry
}

// NewWorktreeController builds a controller with shell hooks.
func NewWorktreeController(hooks WorktreeControllerHooks) *WorktreeController {
	return &WorktreeController{hooks: hooks, jobs: make(map[string]*worktreeJobEntry)}
}

func randomClientRequestID() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "cr-fallback"
	}
	return "cr-" + hex.EncodeToString(raw[:])
}

// View returns one workspace's job snapshot. While the job is running, live
// git output pushed over SSE (`WorktreeCreations`) is merged in without
// polling.
func (c *WorktreeController) View(server *ServerCore, workspaceID string) (WorktreeJobView, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.jobs[workspaceID]
	if !ok {
		return WorktreeJobView{}, false
	}
	out := entry.view
	if server != nil && (entry.view.Phase == WorktreePhaseCreating || entry.view.Phase == WorktreePhaseStartingSession) {
		for _, rec := range server.WorktreeCreations(workspaceID) {
			if rec.ClientRequestID != entry.view.ClientRequestID {
				continue
			}
			if resOutput := rec.Output.Or(""); resOutput != "" {
				out.Output = resOutput
			}
			if rec.Phase != WorktreePhaseFailed {
				out.Phase = rec.Phase
			}
			break
		}
	}
	return out, true
}

// Start begins a worktree session creation for a draft. Local files trigger
// deferPrompt and automatic upload once sessionID exists. Duplicate calls
// while running are ignored.
func (c *WorktreeController) Start(server *ServerCore, workspaceID, base, model, promptText string, files []WorktreeDraftFile) {
	c.mu.Lock()
	if existing, ok := c.jobs[workspaceID]; ok && existing.view.Running {
		c.mu.Unlock()
		return
	}
	job := &worktreeJobEntry{
		view: WorktreeJobView{
			WorkspaceID:     workspaceID,
			ClientRequestID: randomClientRequestID(),
			Phase:           WorktreePhaseCreating,
			PromptText:      promptText,
			Model:           model,
			Ref:             base,
			Running:         true,
		},
		files: append([]WorktreeDraftFile(nil), files...),
	}
	c.jobs[workspaceID] = job
	c.mu.Unlock()
	go c.runStart(server, workspaceID, job.view.ClientRequestID)
}

func (c *WorktreeController) runStart(server *ServerCore, workspaceID, clientReqID string) {
	ctx := context.Background()
	conn := server.Connection()
	if conn == nil {
		c.failLocal(workspaceID, clientReqID, "transport", "no active server connection")
		return
	}
	c.mu.Lock()
	entry, ok := c.jobs[workspaceID]
	if !ok || entry.view.ClientRequestID != clientReqID {
		c.mu.Unlock()
		return
	}
	base, model, promptText := entry.view.Ref, entry.view.Model, entry.view.PromptText
	deferPrompt := len(entry.files) > 0
	c.mu.Unlock()

	res, err := conn.StartWorktreeCreation(ctx, &protocol.StartWorktreeCreationRequest{
		ClientRequestID: clientReqID,
		WorkspaceID:     protocol.ID(workspaceID),
		Base:            optNonEmpty(base),
		Model:           optNonEmpty(model),
		PromptText:      protocol.NewOptString(promptText),
		DeferPrompt:     optBoolTrue(deferPrompt),
	})
	c.handleResult(server, workspaceID, clientReqID, res, err)
}

func (c *WorktreeController) handleResult(server *ServerCore, workspaceID, clientReqID string, res *protocol.WorktreeCreation, httpErr error) {
	c.mu.Lock()
	entry, ok := c.jobs[workspaceID]
	if !ok || entry.view.ClientRequestID != clientReqID {
		c.mu.Unlock()
		return
	}
	if httpErr != nil {
		entry.view.Running = false
		entry.view.Phase = WorktreePhaseFailed
		entry.view.ErrorCode = "transport"
		entry.view.ErrorDetail = httpErr.Error()
		c.mu.Unlock()
		c.repaint()
		return
	}
	entry.view.Running = false
	if res == nil {
		entry.view.Phase = WorktreePhaseFailed
		entry.view.ErrorCode = "transport"
		entry.view.ErrorDetail = "empty response from server"
		c.mu.Unlock()
		c.repaint()
		return
	}
	entry.view.CreationID = res.ID
	entry.view.Phase = res.Phase
	entry.view.ErrorCode = res.ErrorCode.Or("")
	entry.view.ErrorDetail = res.ErrorDetail.Or("")
	entry.view.UnbornBranch = res.UnbornBranch.Or("")
	if out := res.Output.Or(""); out != "" {
		entry.view.Output = out
	}
	if sid := res.SessionID.Or(""); sid != "" {
		entry.view.SessionID = string(sid)
	}

	phase := entry.view.Phase
	sessionID := entry.view.SessionID
	files := append([]WorktreeDraftFile(nil), entry.files...)
	deferPrompt := entry.phaseDeferPrompt()
	c.mu.Unlock()

	if phase == WorktreePhaseAwaitingAttachments && deferPrompt && len(files) > 0 {
		c.runAttachmentUpload(server, workspaceID, clientReqID, protocol.ID(sessionID), files)
		return
	}
	if phase == WorktreePhaseDone && sessionID != "" {
		c.complete(server, workspaceID, clientReqID, protocol.ID(sessionID))
		return
	}
	c.repaint()
}

func (c *WorktreeController) runAttachmentUpload(server *ServerCore, workspaceID, clientReqID string, sessionID protocol.ID, files []WorktreeDraftFile) {
	ctx := context.Background()
	conn := server.Connection()
	if conn == nil {
		c.failLocal(workspaceID, clientReqID, "transport", "no active server connection")
		return
	}
	refs, err := uploadWorktreeDraftFiles(ctx, conn, sessionID, files)
	if err != nil {
		c.mu.Lock()
		if entry, ok := c.jobs[workspaceID]; ok && entry.view.ClientRequestID == clientReqID {
			entry.view.Running = false
			entry.view.Phase = WorktreePhaseFailed
			entry.view.ErrorCode = "upload_failed"
			entry.view.ErrorDetail = err.Error()
		}
		c.mu.Unlock()
		c.repaint()
		return
	}
	c.mu.Lock()
	creationID := ""
	if entry, ok := c.jobs[workspaceID]; ok && entry.view.ClientRequestID == clientReqID {
		creationID = entry.view.CreationID
	}
	c.mu.Unlock()
	if creationID == "" {
		return
	}
	res, callErr := conn.ActOnWorktreeCreation(ctx, creationID, &protocol.WorktreeCreationActionRequest{
		Action:      protocol.WorktreeCreationActionRequestActionSubmitPrompt,
		Attachments: refs,
	})
	c.handleResult(server, workspaceID, clientReqID, res, callErr)
}

// Action runs retry / without-worktree / dismiss. When the server record is
// already known, actions go to its action endpoint; dismiss after a pure
// local transport failure restores the draft directly.
func (c *WorktreeController) Action(server *ServerCore, workspaceID string, action WorktreeCreationActionKind, initializeBranch string) {
	c.mu.Lock()
	entry, ok := c.jobs[workspaceID]
	if !ok || entry.view.Running {
		c.mu.Unlock()
		return
	}
	clientReqID := entry.view.ClientRequestID
	creationID := entry.view.CreationID
	text, model := entry.view.PromptText, entry.view.Model
	files := append([]WorktreeDraftFile(nil), entry.files...)

	// Pure local transport failure before server returned an id: retry with the
	// same idempotency key; dismiss restores locally; without-worktree restores
	// draft with worktree off so the user can send directly.
	if creationID == "" {
		switch action {
		case WorktreeActionDismiss, WorktreeActionWithoutWorktree:
			delete(c.jobs, workspaceID)
			c.mu.Unlock()
			c.hooks.OnMain(func() {
				c.hooks.RestoreDraft(workspaceID, text, files, model)
			})
			return
		default:
			entry.view.Running = true
			entry.view.Phase = WorktreePhaseCreating
			entry.view.ErrorCode = ""
			entry.view.ErrorDetail = ""
			c.mu.Unlock()
			go c.runStart(server, workspaceID, clientReqID)
			return
		}
	}

	entry.view.Running = true
	c.mu.Unlock()

	go func() {
		conn := server.Connection()
		if conn == nil {
			c.failLocal(workspaceID, clientReqID, "transport", "no active server connection")
			return
		}
		req := &protocol.WorktreeCreationActionRequest{Action: protocol.WorktreeCreationActionRequestAction(action)}
		if initializeBranch != "" {
			req.InitializeBranch = protocol.NewOptString(initializeBranch)
		}
		res, err := conn.ActOnWorktreeCreation(context.Background(), creationID, req)
		if err == nil && res != nil && res.Phase == WorktreePhaseDismissed {
			c.mu.Lock()
			if current, ok := c.jobs[workspaceID]; ok && current.view.ClientRequestID == clientReqID {
				delete(c.jobs, workspaceID)
			}
			c.mu.Unlock()
			c.hooks.OnMain(func() {
				c.hooks.RestoreDraft(workspaceID, text, files, model)
			})
			return
		}
		c.handleResult(server, workspaceID, clientReqID, res, err)
	}()
}

func (c *WorktreeController) complete(server *ServerCore, workspaceID, clientReqID string, sessionID protocol.ID) {
	c.mu.Lock()
	var text string
	if entry, ok := c.jobs[workspaceID]; ok && entry.view.ClientRequestID == clientReqID {
		text = entry.view.PromptText
		delete(c.jobs, workspaceID)
	}
	c.mu.Unlock()
	c.hooks.OnMain(func() {
		c.hooks.OpenSession(server, workspaceID, ID(sessionID), text)
	})
}

func (c *WorktreeController) failLocal(workspaceID, clientReqID, code, detail string) {
	c.mu.Lock()
	if entry, ok := c.jobs[workspaceID]; ok && entry.view.ClientRequestID == clientReqID {
		entry.view.Running = false
		entry.view.Phase = WorktreePhaseFailed
		entry.view.ErrorCode = code
		entry.view.ErrorDetail = detail
	}
	c.mu.Unlock()
	c.repaint()
}

func (c *WorktreeController) repaint() {
	c.hooks.OnMain(func() {})
}

func (e *worktreeJobEntry) phaseDeferPrompt() bool { return len(e.files) > 0 }

func optNonEmpty(s string) protocol.OptString {
	if s == "" {
		return protocol.OptString{}
	}
	return protocol.NewOptString(s)
}

func optBoolTrue(b bool) protocol.OptBool {
	if !b {
		return protocol.OptBool{}
	}
	return protocol.NewOptBool(true)
}

func uploadWorktreeDraftFiles(ctx context.Context, conn *clientkit.Connection, sessionID protocol.ID, files []WorktreeDraftFile) ([]AttachmentRef, error) {
	refs := make([]AttachmentRef, 0, len(files))
	for _, file := range files {
		if file.Path == "" {
			refs = append(refs, file.Ref)
			continue
		}
		source, err := os.Open(file.Path)
		if err != nil {
			return nil, err
		}
		attachment, upErr := conn.UploadAttachment(ctx, sessionID, filepath.Base(file.Path), "", source)
		_ = source.Close()
		if upErr != nil {
			return nil, upErr
		}
		refs = append(refs, AttachmentRef{AttachmentID: attachment.ID})
	}
	return refs, nil
}
