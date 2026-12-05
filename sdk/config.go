package sdk

import (
	"context"

	"github.com/ijkzen/artemis/protocol"
)

// Config returns the redacted resolved configuration. An empty workspaceID
// reads the global configuration; a workspace reads its effective resolution.
func (c *Client) Config(ctx context.Context, workspaceID protocol.ID) (*protocol.ConfigRevision, error) {
	generated, err := c.generated()
	if err != nil {
		return nil, err
	}
	params := protocol.GetConfigParams{}
	if workspaceID != "" {
		params.WorkspaceID = protocol.NewOptID(workspaceID)
	}
	return generated.GetConfig(ctx, params)
}

// PatchConfig applies the narrow global allowlist. The server rejects
// permissions, policies, providers, and credentials with config_forbidden.
func (c *Client) PatchConfig(ctx context.Context, patch *protocol.ConfigPatch) (*protocol.ConfigRevision, error) {
	generated, err := c.generated()
	if err != nil {
		return nil, err
	}
	return generated.PatchConfig(ctx, patch)
}

// ReloadConfig forces re-resolution. An empty workspaceID reloads the global
// configuration and every watched workspace.
func (c *Client) ReloadConfig(ctx context.Context, workspaceID protocol.ID) (*protocol.ConfigRevision, error) {
	generated, err := c.generated()
	if err != nil {
		return nil, err
	}
	params := protocol.ReloadConfigParams{}
	if workspaceID != "" {
		params.WorkspaceID = protocol.NewOptID(workspaceID)
	}
	return generated.ReloadConfig(ctx, params)
}
