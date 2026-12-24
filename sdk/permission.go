package sdk

import (
	"context"

	"github.com/ijkzen/artemis/protocol"
)

// PendingPermissions returns the session's pending permission requests in
// creation order. Pending requests are memory-only: a restart drops them and
// the blocked tool calls fail as server_restarted.
func (c *Client) PendingPermissions(ctx context.Context, sessionID protocol.ID) ([]protocol.PermissionRequest, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	list, err := api.ListPendingPermissions(ctx, protocol.ListPendingPermissionsParams{ID: sessionID})
	if err != nil {
		return nil, publicError(err)
	}
	return list.Requests, nil
}

// PermissionReply is one answer to a pending request.
type PermissionReply struct {
	// Decision is once, always, or reject.
	Decision protocol.PermissionDecision
	// Message is an optional reject note: with it the model receives the
	// feedback and continues; a reject without it interrupts the Step.
	Message string
}

// ReplyPermission answers a pending request. The first valid reply wins; a
// later reply returns a 409 *APIError with code "already_replied" whose
// Details carry the winning decision, actor, and timestamp. An "always" reply
// that cannot be saved returns a 409 *APIError with code
// "always_not_available"; a hard-deny policy returns 403 "policy_denied".
func (c *Client) ReplyPermission(ctx context.Context, sessionID, requestID protocol.ID, reply PermissionReply) (*protocol.PermissionReply, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	body := &protocol.PermissionReplyRequest{Decision: reply.Decision}
	if reply.Message != "" {
		body.Message = protocol.NewOptString(reply.Message)
	}
	result, err := api.ReplyPermission(ctx, body, protocol.ReplyPermissionParams{
		ID:        sessionID,
		RequestID: requestID,
	})
	return result, publicError(err)
}

// SavedRules returns a workspace's durable "always" rules in creation order.
func (c *Client) SavedRules(ctx context.Context, workspaceID protocol.ID) ([]protocol.SavedRule, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	list, err := api.ListSavedRules(ctx, protocol.ListSavedRulesParams{WorkspaceID: workspaceID})
	if err != nil {
		return nil, publicError(err)
	}
	return list.Items, nil
}

// UpdateSavedRule replaces a saved rule's resource. The workspace, action,
// and allow effect are immutable.
func (c *Client) UpdateSavedRule(ctx context.Context, id protocol.ID, resource string) (*protocol.SavedRule, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	rule, err := api.UpdateSavedRule(ctx, &protocol.UpdateSavedRuleRequest{Resource: resource},
		protocol.UpdateSavedRuleParams{ID: id})
	return rule, publicError(err)
}

// DeleteSavedRule revokes a saved rule.
func (c *Client) DeleteSavedRule(ctx context.Context, id protocol.ID) error {
	api, err := c.generated()
	if err != nil {
		return err
	}
	return publicError(api.DeleteSavedRule(ctx, protocol.DeleteSavedRuleParams{ID: id}))
}
