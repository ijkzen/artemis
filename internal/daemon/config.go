package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-faster/jx"

	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// WithConfig attaches the configuration manager. Without it the config
// endpoints report an empty built-in resolution.
func WithConfig(manager *config.Manager) HandlerOption {
	return func(h *Handler) { h.config = manager }
}

// Config returns the attached configuration manager, or nil.
func (h *Handler) Config() *config.Manager {
	return h.config
}

// GetConfig implements GET /api/v1/config. Secrets and provider auth values
// are never included.
func (h *Handler) GetConfig(ctx context.Context, params protocol.GetConfigParams) (*protocol.ConfigRevision, error) {
	if params.WorkspaceID.Set {
		workspace, err := h.store.GetWorkspace(ctx, string(params.WorkspaceID.Value))
		if err != nil {
			return nil, notFound(err, "workspace_not_found", "workspace not found")
		}
		resolved := h.resolveConfig(workspace.Root)
		return toProtocolConfig(resolved, workspace.ID), nil
	}
	return toProtocolConfig(h.resolveConfig(""), ""), nil
}

// PatchConfig implements PATCH /api/v1/config. Only the narrow global
// allowlist is accepted; everything that could widen authority is refused
// before any write.
func (h *Handler) PatchConfig(ctx context.Context, req *protocol.ConfigPatch) (*protocol.ConfigRevision, error) {
	if h.config == nil {
		return nil, apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
			"config_unavailable", "configuration manager unavailable")
	}
	patch := map[string]any{}
	for key := range req.AdditionalProps {
		return nil, configForbidden(key)
	}
	if req.Model.Set {
		patch["model"] = req.Model.Value
	}
	if req.DefaultAgent.Set {
		patch["defaultAgent"] = req.DefaultAgent.Value
	}
	if req.UpdateChannel.Set {
		patch["updateChannel"] = string(req.UpdateChannel.Value)
	}
	if req.PromptPrediction.Set {
		patch["promptPrediction"] = req.PromptPrediction.Value
	}
	if req.Shell.Set {
		shell := map[string]any{}
		if req.Shell.Value.Path.Set {
			shell["path"] = req.Shell.Value.Path.Value
		}
		if req.Shell.Value.DefaultTimeoutMs.Set {
			shell["defaultTimeoutMs"] = req.Shell.Value.DefaultTimeoutMs.Value
		}
		if req.Shell.Value.MaxTimeoutMs.Set {
			shell["maxTimeoutMs"] = req.Shell.Value.MaxTimeoutMs.Value
		}
		patch["shell"] = shell
	}
	resolved, err := h.config.PatchGlobal(patch)
	if err != nil {
		return nil, configError(err)
	}
	return toProtocolConfig(resolved, ""), nil
}

// ReloadConfig implements POST /api/v1/config/reload.
func (h *Handler) ReloadConfig(ctx context.Context, params protocol.ReloadConfigParams) (*protocol.ConfigRevision, error) {
	if h.config == nil {
		return nil, apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
			"config_unavailable", "configuration manager unavailable")
	}
	if params.WorkspaceID.Set {
		workspace, err := h.store.GetWorkspace(ctx, string(params.WorkspaceID.Value))
		if err != nil {
			return nil, notFound(err, "workspace_not_found", "workspace not found")
		}
		resolved := h.config.Reload(workspace.Root)
		// A reload may add, remove, or edit MCP servers. Re-resolving is
		// cheap; the connection work runs in the background so the reload
		// answer is not held behind a slow server.
		if h.mcp != nil {
			go func() {
				refreshCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
				defer cancel()
				if err := h.refreshMCP(refreshCtx, workspace); err != nil {
					h.logger.Warn("daemon: refresh MCP after a reload", "workspace", workspace.ID, "error", err)
				}
			}()
		}
		return toProtocolConfig(resolved, workspace.ID), nil
	}
	h.config.ReloadAll()
	if h.mcp != nil {
		go func() {
			refreshCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			connectMCPWorkspaces(refreshCtx, h.store, h, h.logger)
		}()
	}
	return toProtocolConfig(h.config.Global(), ""), nil
}

// resolveConfig returns the current resolution for root, falling back to the
// built-in layer when no manager is attached.
func (h *Handler) resolveConfig(root string) *config.Resolved {
	if h.config != nil {
		return h.config.Resolve(root)
	}
	return &config.Resolved{
		Scope:       config.ScopeGlobal,
		Settings:    config.DefaultSettings(),
		Diagnostics: []config.Diagnostic{},
		ResolvedAt:  time.Now(),
	}
}

// configForbidden is the error for a key outside the global patch allowlist.
func configForbidden(key string) error {
	return apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
		"config_forbidden", "configuration key "+key+" is not in the global patch allowlist")
}

// configError maps a config manager error to the wire envelope.
func configError(err error) error {
	var forbidden *config.ForbiddenKeyError
	var invalid *config.InvalidPatchError
	var conflict *config.MCPConflictError
	var managed *config.MCPManagedError
	switch {
	case errors.As(err, &forbidden):
		return configForbidden(forbidden.Key)
	case errors.As(err, &conflict):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"config_conflict", "an MCP server with this name already exists")
	case errors.As(err, &managed):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"mcp_managed", "the MCP server is managed by configuration")
	case errors.Is(err, config.ErrMCPServerNotFound):
		return apierr.New(http.StatusNotFound, apierr.TypeNotFound,
			"mcp_server_not_found", "MCP server not found")
	case errors.As(err, &invalid):
		return apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"config_invalid", invalid.Message)
	case errors.Is(err, config.ErrInvalidGlobal):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"config_invalid", "the existing global configuration cannot be parsed")
	default:
		return err
	}
}

// toProtocolConfig converts one resolution into the wire shape.
func toProtocolConfig(resolved *config.Resolved, workspaceID string) *protocol.ConfigRevision {
	scope := protocol.ConfigRevisionScopeGlobal
	if resolved.Scope == config.ScopeProject {
		scope = protocol.ConfigRevisionScopeProject
	}
	revision := &protocol.ConfigRevision{
		Revision:    resolved.Revision,
		Scope:       scope,
		Sources:     make([]protocol.ConfigSource, 0, len(resolved.Sources)),
		Diagnostics: make([]protocol.ConfigDiagnostic, 0, len(resolved.Diagnostics)),
		Values:      protocol.ConfigRevisionValues{},
		Updated:     resolved.ResolvedAt.UnixMilli(),
		Degraded:    protocol.NewOptBool(resolved.Degraded),
	}
	if workspaceID != "" {
		revision.WorkspaceID = protocol.NewOptID(protocol.ID(workspaceID))
	}
	for _, source := range resolved.Sources {
		revision.Sources = append(revision.Sources, protocol.ConfigSource{
			Path:  source.Path,
			Scope: protocol.ConfigSourceScope(source.Scope),
			Kind:  protocol.ConfigSourceKind(source.Kind),
			Hash:  protocol.NewOptString(source.Hash),
		})
	}
	for _, diagnostic := range resolved.Diagnostics {
		item := protocol.ConfigDiagnostic{
			Severity: protocol.ConfigDiagnosticSeverity(diagnostic.Severity),
			Code:     diagnostic.Code,
			Message:  diagnostic.Message,
		}
		if diagnostic.Path != "" {
			item.Path = protocol.NewOptString(diagnostic.Path)
		}
		if diagnostic.Source != "" {
			item.Source = protocol.NewOptString(diagnostic.Source)
		}
		revision.Diagnostics = append(revision.Diagnostics, item)
	}
	for key, value := range resolved.Values() {
		raw, err := json.Marshal(value)
		if err != nil {
			continue
		}
		revision.Values[key] = jx.Raw(raw)
	}
	return revision
}

// watchWorkspace tells the config manager to watch a registered root.
func (h *Handler) watchWorkspace(root string) {
	if h.config != nil {
		h.config.WatchWorkspace(root)
	}
}

// unwatchWorkspace stops watching a deleted root.
// unwatchWorkspace stops watching a root only when no other workspace still
// references it in its project roots.
func (h *Handler) unwatchWorkspace(ctx context.Context, root, exceptWorkspaceID string) {
	if root == "" || h.workspaceRootStillUsed(ctx, root, exceptWorkspaceID) {
		return
	}
	if h.config != nil {
		h.config.UnwatchWorkspace(root)
	}
}

// workspaceIDForRoot resolves a watch root to its workspace ID for a
// config.updated envelope. An unregistered root has no ID.
func workspaceIDForRoot(ctx context.Context, store *state.Store, root string) string {
	cursor := ""
	for {
		workspaces, next, err := store.ListWorkspaces(ctx, cursor, 200)
		if err != nil {
			return ""
		}
		for _, workspace := range workspaces {
			if workspace.Root == root {
				return workspace.ID
			}
			for _, r := range workspace.Roots {
				if r.Root == root {
					return workspace.ID
				}
			}
		}
		if next == "" {
			return ""
		}
		cursor = next
	}
}

// watchExistingWorkspaces registers every workspace root with the config
// manager before the listener serves.
func watchExistingWorkspaces(ctx context.Context, store *state.Store, manager *config.Manager, logger *slog.Logger) {
	cursor := ""
	for {
		workspaces, next, err := store.ListWorkspaces(ctx, cursor, 200)
		if err != nil {
			logger.Warn("daemon: list workspaces for config watch", "error", err)
			return
		}
		for _, workspace := range workspaces {
			manager.WatchWorkspace(workspace.Root)
		}
		if next == "" {
			return
		}
		cursor = next
	}
}
