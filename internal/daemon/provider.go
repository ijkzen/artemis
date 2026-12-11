package daemon

import (
	"context"

	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/protocol"
)

// ListProviders implements GET /api/v1/providers. Credentials, header
// values, request overlays, TLS material, and proxies are never returned.
func (h *Handler) ListProviders(ctx context.Context, params protocol.ListProvidersParams) (*protocol.ProviderList, error) {
	workspaceID := ""
	if params.WorkspaceID.Set {
		workspace, err := h.store.GetWorkspace(ctx, string(params.WorkspaceID.Value))
		if err != nil {
			return nil, notFound(err, "workspace_not_found", "workspace not found")
		}
		workspaceID = workspace.ID
	}
	if h.providers == nil {
		return &protocol.ProviderList{Providers: []protocol.ProviderSummary{}}, nil
	}
	list := h.providers.List
	if params.IncludeCatalog.Or(false) {
		list = h.providers.ListWithCatalog
	}
	views, err := list(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	summaries := make([]protocol.ProviderSummary, 0, len(views))
	for _, view := range views {
		summary := protocol.ProviderSummary{
			ID:        view.ID,
			Name:      view.Name,
			Protocol:  view.Protocol,
			BaseURL:   provider.RedactedBaseURL(view.BaseURL),
			Available: view.Available,
			Source:    protocol.NewOptProviderSummarySource(protocol.ProviderSummarySource(view.Source)),
			Auth: protocol.ProviderAuth{
				Type:       view.Auth.Type,
				Configured: view.Auth.Configured,
				Env:        append([]string(nil), view.Auth.Env...),
			},
		}
		if view.Reason != "" {
			summary.Reason = protocol.NewOptString(view.Reason)
		}
		if view.Auth.Source != "" {
			summary.Auth.Source = protocol.NewOptString(view.Auth.Source)
		}
		summaries = append(summaries, summary)
	}
	return &protocol.ProviderList{Providers: summaries}, nil
}
