package sdk

import (
	"context"

	"github.com/ijkzen/artemis/protocol"
)

// Models returns the merged model catalog. An empty workspaceID reads the
// global configuration; includeUnavailable adds disabled and uncredentialed
// entries with their reasons. Configuration validation findings come back
// with the list.
func (c *Client) Models(ctx context.Context, workspaceID protocol.ID, includeUnavailable bool) ([]protocol.ModelSummary, []protocol.ModelDiagnostic, error) {
	generated, err := c.generated()
	if err != nil {
		return nil, nil, err
	}
	params := protocol.ListModelsParams{IncludeUnavailable: protocol.NewOptBool(includeUnavailable)}
	if workspaceID != "" {
		params.WorkspaceID = protocol.NewOptID(workspaceID)
	}
	list, err := generated.ListModels(ctx, params)
	if err != nil {
		return nil, nil, publicError(err)
	}
	return list.Models, list.Diagnostics, nil
}

// SetSessionModel appends session.model.changed and returns the updated
// session. The model and its #variant thought level form one pair validated
// against the merged catalog; setting a non-empty model on a root session also
// remembers it as the project's last manual pair for future sessions. Other
// existing sessions are never modified.
func (c *Client) SetSessionModel(ctx context.Context, id protocol.ID, model string) (*protocol.Session, error) {
	generated, err := c.generated()
	if err != nil {
		return nil, err
	}
	session, err := generated.UpdateSession(ctx, &protocol.UpdateSessionRequest{Model: protocol.NewOptString(model)},
		protocol.UpdateSessionParams{ID: id})
	return session, publicError(err)
}

// SetWorkspaceModel records the project's last manual model + thought-level
// pair for future sessions without touching existing sessions. An empty
// string clears the remembered pair.
func (c *Client) SetWorkspaceModel(ctx context.Context, workspaceID protocol.ID, model string) (*protocol.Workspace, error) {
	generated, err := c.generated()
	if err != nil {
		return nil, err
	}
	workspace, err := generated.SetWorkspaceModel(ctx, &protocol.SetWorkspaceModelRequest{Model: model},
		protocol.SetWorkspaceModelParams{ID: workspaceID})
	return workspace, publicError(err)
}
