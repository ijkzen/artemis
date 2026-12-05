package sdk

import (
	"context"

	"github.com/ijkzen/artemis/protocol"
)

// Providers returns the redacted provider summaries. An empty workspaceID
// reads the global configuration; a workspace reads its effective providers.
func (c *Client) Providers(ctx context.Context, workspaceID protocol.ID) ([]protocol.ProviderSummary, error) {
	generated, err := c.generated()
	if err != nil {
		return nil, err
	}
	params := protocol.ListProvidersParams{}
	if workspaceID != "" {
		params.WorkspaceID = protocol.NewOptID(workspaceID)
	}
	list, err := generated.ListProviders(ctx, params)
	if err != nil {
		return nil, err
	}
	return list.Providers, nil
}
