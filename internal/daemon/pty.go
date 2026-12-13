package daemon

import (
	"context"
	"errors"
	"net/http"
	"os"

	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/childenv"
	"github.com/ijkzen/artemis/internal/pty"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// CreatePTY implements POST /api/v1/workspaces/{id}/ptys.
func (h *Handler) CreatePTY(ctx context.Context, req *protocol.CreatePTYRequest, params protocol.CreatePTYParams) (*protocol.PTY, error) {
	workspace, err := h.store.GetWorkspace(ctx, string(params.ID))
	if err != nil {
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	}
	if h.ptys == nil {
		return nil, ptyUnsupported()
	}

	sessionID := string(req.SessionID.Or(""))
	workdir := workspace.Root
	if sessionID != "" {
		session, err := h.store.GetSession(ctx, sessionID)
		if err != nil {
			return nil, notFound(err, "session_not_found", "session not found")
		}
		if session.WorkspaceID != workspace.ID {
			return nil, apierr.New(http.StatusNotFound, apierr.TypeNotFound,
				"session_not_found", "session not found in this workspace")
		}
		workdir = session.Directory
	}

	// The terminal is the user's own shell: an explicit shell.path in the
	// layered configuration wins, else the login shell ($SHELL), else the
	// platform's usual shell — the reference terminal's order.
	shellPath := h.shellPath
	if shellPath == "" && h.config != nil {
		shellPath = h.config.Resolve(workspace.Root).Settings.Shell.Path
	}
	shell, shellErr := tool.ResolveInteractiveShell(shellPath)
	if shellErr != nil {
		return nil, apierr.New(http.StatusNotImplemented, apierr.TypeUnavailable,
			"pty_unsupported", "no shell is available for a PTY")
	}
	args := shell.InteractiveArgs()
	if command, ok := req.Command.Get(); ok && command != "" {
		args = shell.CommandArgs(command)
	}
	env := childenv.Build(os.Environ(), childenv.Options{
		BinDirs:     []string{h.searchBinDir},
		SessionID:   sessionID,
		WorkspaceID: workspace.ID,
		AgentID:     tool.DefaultAgentID,
		Terminal:    true,
	})
	snapshot, err := h.ptys.Start(pty.StartRequest{
		WorkspaceID: workspace.ID,
		SessionID:   sessionID,
		Title:       req.Title.Or(""),
		ShellPath:   shell.Path,
		ShellArgs:   args,
		Workdir:     workdir,
		Env:         env,
		Cols:        int(req.Cols.Or(80)),
		Rows:        int(req.Rows.Or(24)),
	})
	switch {
	case err == nil:
		return toPTY(snapshot), nil
	case errors.Is(err, pty.ErrLimit):
		return nil, apierr.New(http.StatusTooManyRequests, apierr.TypeTooManyRequests,
			"pty_limit", "the workspace or server PTY limit is reached")
	case errors.Is(err, pty.ErrUnsupported):
		return nil, ptyUnsupported()
	case errors.Is(err, pty.ErrClosed):
		return nil, apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
			"shutting_down", "the server is shutting down")
	default:
		return nil, err
	}
}

// ListPTYs implements GET /api/v1/workspaces/{id}/ptys.
func (h *Handler) ListPTYs(ctx context.Context, params protocol.ListPTYsParams) (*protocol.PTYList, error) {
	workspaceID := string(params.ID)
	if _, err := h.store.GetWorkspace(ctx, workspaceID); err != nil {
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	}
	list := &protocol.PTYList{Items: []protocol.PTY{}}
	if h.ptys == nil {
		return list, nil
	}
	snapshots := h.ptys.List(workspaceID, string(params.SessionID.Or("")))
	list.Items = make([]protocol.PTY, len(snapshots))
	for i := range snapshots {
		list.Items[i] = *toPTY(&snapshots[i])
	}
	return list, nil
}

// GetPTY implements GET /api/v1/workspaces/{id}/ptys/{ptyID}.
func (h *Handler) GetPTY(ctx context.Context, params protocol.GetPTYParams) (*protocol.PTY, error) {
	workspaceID := string(params.ID)
	if _, err := h.store.GetWorkspace(ctx, workspaceID); err != nil {
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	}
	if h.ptys == nil {
		return nil, ptyNotFound()
	}
	snapshot, err := h.ptys.Get(workspaceID, string(params.PtyID))
	if err != nil {
		if errors.Is(err, pty.ErrNotFound) {
			return nil, ptyNotFound()
		}
		return nil, err
	}
	return toPTY(snapshot), nil
}

// DeletePTY implements DELETE /api/v1/workspaces/{id}/ptys/{ptyID}.
func (h *Handler) DeletePTY(ctx context.Context, params protocol.DeletePTYParams) error {
	workspaceID := string(params.ID)
	if _, err := h.store.GetWorkspace(ctx, workspaceID); err != nil {
		return notFound(err, "workspace_not_found", "workspace not found")
	}
	if h.ptys == nil {
		return ptyNotFound()
	}
	if err := h.ptys.Delete(workspaceID, string(params.PtyID)); err != nil {
		if errors.Is(err, pty.ErrNotFound) {
			return ptyNotFound()
		}
		return err
	}
	return nil
}

// ResizePTY implements POST /api/v1/workspaces/{id}/ptys/{ptyID}/resize.
func (h *Handler) ResizePTY(ctx context.Context, req *protocol.ResizePTYRequest, params protocol.ResizePTYParams) error {
	workspaceID := string(params.ID)
	if _, err := h.store.GetWorkspace(ctx, workspaceID); err != nil {
		return notFound(err, "workspace_not_found", "workspace not found")
	}
	if h.ptys == nil {
		return ptyNotFound()
	}
	err := h.ptys.Resize(workspaceID, string(params.PtyID), int(req.Cols), int(req.Rows))
	switch {
	case err == nil:
		return nil
	case errors.Is(err, pty.ErrNotFound):
		return ptyNotFound()
	case errors.Is(err, pty.ErrExited):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"pty_exited", "the PTY has exited")
	default:
		return err
	}
}

// AttachPTY implements POST /api/v1/workspaces/{id}/ptys/{ptyID}/attach.
func (h *Handler) AttachPTY(ctx context.Context, params protocol.AttachPTYParams) (*protocol.PTYAttach, error) {
	workspaceID := string(params.ID)
	if _, err := h.store.GetWorkspace(ctx, workspaceID); err != nil {
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	}
	if h.ptys == nil {
		return nil, ptyNotFound()
	}
	attach, err := h.ptys.Ticket(workspaceID, string(params.PtyID))
	if err != nil {
		if errors.Is(err, pty.ErrNotFound) {
			return nil, ptyNotFound()
		}
		return nil, err
	}
	return &protocol.PTYAttach{
		Token:     attach.Token,
		ExpiresAt: attach.ExpiresAt,
		WsPath:    attach.WSPath,
	}, nil
}

// ptyNotFound is the error for a PTY this workspace does not know.
func ptyNotFound() error {
	return apierr.New(http.StatusNotFound, apierr.TypeNotFound, "pty_not_found", "PTY not found")
}

// ptyUnsupported is the error for a build that cannot allocate a PTY.
func ptyUnsupported() error {
	return apierr.New(http.StatusNotImplemented, apierr.TypeUnavailable,
		"pty_unsupported", "this build cannot allocate a PTY")
}

// toPTY converts a manager snapshot to the wire shape.
func toPTY(snapshot *pty.Snapshot) *protocol.PTY {
	out := &protocol.PTY{
		ID:          protocol.ID(snapshot.ID),
		WorkspaceID: protocol.ID(snapshot.WorkspaceID),
		Title:       snapshot.Title,
		Shell:       snapshot.Shell,
		Workdir:     snapshot.Workdir,
		Status:      protocol.PTYStatus(snapshot.Status),
		Cols:        int32(snapshot.Cols),
		Rows:        int32(snapshot.Rows),
		Created:     snapshot.CreatedMs,
	}
	if snapshot.SessionID != "" {
		out.SessionID = protocol.NewOptID(protocol.ID(snapshot.SessionID))
	}
	if snapshot.ExitedMs != 0 {
		out.Exited = protocol.NewOptInt64(snapshot.ExitedMs)
	}
	if snapshot.ExitCode != nil {
		out.ExitCode = protocol.NewOptInt64(int64(*snapshot.ExitCode))
	}
	if snapshot.Signal != "" {
		out.Signal = protocol.NewOptString(snapshot.Signal)
	}
	return out
}
