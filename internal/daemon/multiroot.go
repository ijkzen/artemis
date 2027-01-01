package daemon

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"strings"

	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// primaryRootStatusOf derives a workspace's primaryRootStatus from the live
// filesystem. A 0-root project is available; a deleted, moved, or non-directory
// primary root is missing; other stat failures are unavailable.
func primaryRootStatusOf(w *state.Workspace) protocol.WorkspacePrimaryRootStatus {
	if w.Root == "" {
		return protocol.WorkspacePrimaryRootStatusAvailable
	}
	return primaryRootPathStatus(w.Root)
}

func primaryRootPathStatus(root string) protocol.WorkspacePrimaryRootStatus {
	info, err := os.Stat(root)
	if err == nil {
		if info.IsDir() {
			return protocol.WorkspacePrimaryRootStatusAvailable
		}
		return protocol.WorkspacePrimaryRootStatusMissing
	}
	if errors.Is(err, fs.ErrNotExist) {
		return protocol.WorkspacePrimaryRootStatusMissing
	}
	return protocol.WorkspacePrimaryRootStatusUnavailable
}

// primaryRootError maps a non-available primary root to its 409 API error.
func primaryRootError(root string) error {
	switch primaryRootPathStatus(root) {
	case protocol.WorkspacePrimaryRootStatusAvailable:
		return nil
	case protocol.WorkspacePrimaryRootStatusMissing:
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"primary_root_missing", "the project's primary folder was deleted or moved")
	default:
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"primary_root_unavailable", "the project's primary folder is unavailable")
	}
}

// prepareProjectDirectory resolves and re-checks the primary directory a new
// session in this project starts in. A 0-root project lazily gets its managed
// default directory; a missing configured primary root is never recreated and
// never falls back to an additional root.
func (h *Handler) prepareProjectDirectory(ctx context.Context, workspaceID string) (*state.Workspace, error) {
	if protocol.IsLooseWorkspace(workspaceID) {
		return nil, managedWorkspaceError()
	}
	ws, created, err := h.store.EnsureProjectPrimaryRoot(ctx, workspaceID)
	if err != nil {
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	}
	if created {
		if ws.Root != "" {
			h.watchWorkspace(ws.Root)
		}
		wire := toWorkspace(ws)
		h.publishWorkspace(protocol.EventWorkspaceUpdated, "", ws.ID, &protocol.WorkspaceUpdatedData{Workspace: *wire})
	}
	if ws.Root == "" {
		return nil, apierr.New(http.StatusConflict, apierr.TypeConflict,
			"primary_root_missing", "the project's primary folder is missing")
	}
	if err := primaryRootError(ws.Root); err != nil {
		return nil, err
	}
	return ws, nil
}

// workspaceRootStillUsed reports whether any workspace other than exceptID
// still lists root among its project roots (or as the loose root).
func (h *Handler) workspaceRootStillUsed(ctx context.Context, root, exceptID string) bool {
	if root == "" {
		return false
	}
	cursor := ""
	for {
		workspaces, next, err := h.store.ListWorkspaces(ctx, cursor, 200)
		if err != nil {
			return true
		}
		for _, w := range workspaces {
			if w.ID == exceptID {
				continue
			}
			for _, r := range w.Roots {
				if r.Root == root {
					return true
				}
			}
		}
		if next == "" {
			break
		}
		cursor = next
	}
	if exceptID != protocol.LooseWorkspaceID {
		if loose, err := h.store.GetWorkspace(ctx, protocol.LooseWorkspaceID); err == nil && loose.Root == root {
			return true
		}
	}
	return false
}

// definitionSettingsRoot resolves the optional `root` query parameter for
// definition settings endpoints onto one of the workspace's canonical roots
// (default: primary root; a 0-root project yields "" which lists globals).
func (h *Handler) definitionSettingsRoot(workspace *state.Workspace, rootParam string) (string, error) {
	if strings.TrimSpace(rootParam) == "" {
		return workspace.Root, nil
	}
	matched := state.MatchWorkspaceRoot(workspace, rootParam)
	if matched == "" {
		return "", apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_root", "root must be one of the project's roots")
	}
	return matched, nil
}
