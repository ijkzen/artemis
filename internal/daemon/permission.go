package daemon

import (
	"context"
	"errors"
	"net/http"

	"github.com/go-faster/jx"

	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// ListPendingPermissions implements GET /api/v1/sessions/{id}/permissions.
func (h *Handler) ListPendingPermissions(ctx context.Context, params protocol.ListPendingPermissionsParams) (*protocol.PermissionRequestList, error) {
	sessionID := string(params.ID)
	if _, err := h.store.GetSession(ctx, sessionID); err != nil {
		return nil, notFound(err, "session_not_found", "session not found")
	}
	pending := h.gate.Pending(sessionID)
	list := &protocol.PermissionRequestList{Requests: make([]protocol.PermissionRequest, len(pending))}
	for i := range pending {
		list.Requests[i] = toPermissionRequest(pending[i])
	}
	return list, nil
}

// ReplyPermission implements
// POST /api/v1/sessions/{id}/permissions/{requestID}/reply.
func (h *Handler) ReplyPermission(ctx context.Context, req *protocol.PermissionReplyRequest, params protocol.ReplyPermissionParams) (*protocol.PermissionReply, error) {
	sessionID := string(params.ID)
	if _, err := h.store.GetSession(ctx, sessionID); err != nil {
		return nil, notFound(err, "session_not_found", "session not found")
	}

	reply, err := h.gate.Reply(ctx, sessionID, string(params.RequestID),
		permission.Decision(req.Decision), req.Message.Or(""), h.actorFor(ctx))
	switch {
	case err == nil:
		return toPermissionReply(*reply), nil
	case errors.Is(err, permission.ErrNotPending):
		return nil, apierr.New(http.StatusNotFound, apierr.TypeNotFound,
			"permission_not_pending", "the permission request is not pending")
	case errors.Is(err, permission.ErrPolicyDenied):
		return nil, apierr.New(http.StatusForbidden, apierr.TypeForbidden,
			"policy_denied", "blocked by configuration policy")
	}

	var already *permission.AlreadyRepliedError
	if errors.As(err, &already) {
		return nil, &apierr.Error{
			Status:  http.StatusConflict,
			Type:    apierr.TypeConflict,
			Code:    "already_replied",
			Message: "the permission request was already answered",
			Details: map[string]any{
				"requestID": already.Reply.RequestID,
				"decision":  already.Reply.Decision,
				"message":   already.Reply.Message,
				"actor":     already.Reply.Actor,
				"at":        already.Reply.At,
			},
		}
	}
	var unavailable *permission.AlwaysNotAvailableError
	if errors.As(err, &unavailable) {
		return nil, &apierr.Error{
			Status:  http.StatusConflict,
			Type:    apierr.TypeConflict,
			Code:    "always_not_available",
			Message: "always is not available for every asked resource",
			Details: map[string]any{"resources": unavailable.Resources},
		}
	}
	return nil, err
}

// ListSavedRules implements GET /api/v1/permissions/saved.
func (h *Handler) ListSavedRules(ctx context.Context, params protocol.ListSavedRulesParams) (*protocol.SavedRuleList, error) {
	workspaceID := string(params.WorkspaceID)
	if _, err := h.store.GetWorkspace(ctx, workspaceID); err != nil {
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	}
	rules, err := h.store.ListSavedRules(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	list := &protocol.SavedRuleList{Items: make([]protocol.SavedRule, len(rules))}
	for i := range rules {
		list.Items[i] = toSavedRule(&rules[i])
	}
	return list, nil
}

// UpdateSavedRule implements PATCH /api/v1/permissions/saved/{id}.
func (h *Handler) UpdateSavedRule(ctx context.Context, req *protocol.UpdateSavedRuleRequest, params protocol.UpdateSavedRuleParams) (*protocol.SavedRule, error) {
	rule, err := h.store.UpdateSavedRule(ctx, string(params.ID), req.Resource)
	switch {
	case err == nil:
	case errors.Is(err, state.ErrNotFound):
		return nil, apierr.New(http.StatusNotFound, apierr.TypeNotFound,
			"saved_rule_not_found", "saved rule not found")
	case errors.Is(err, state.ErrSavedRuleExists):
		return nil, apierr.New(http.StatusConflict, apierr.TypeConflict,
			"saved_rule_exists", "a saved rule already covers that resource")
	default:
		return nil, err
	}
	h.security("saved_rule.updated", "rule", rule.ID, "workspace", rule.WorkspaceID,
		"action", rule.Action, "resource", rule.Resource)
	updated := toSavedRule(rule)
	return &updated, nil
}

// DeleteSavedRule implements DELETE /api/v1/permissions/saved/{id}.
func (h *Handler) DeleteSavedRule(ctx context.Context, params protocol.DeleteSavedRuleParams) error {
	id := string(params.ID)
	rule, err := h.store.GetSavedRule(ctx, id)
	if err != nil {
		return notFound(err, "saved_rule_not_found", "saved rule not found")
	}
	if err := h.store.DeleteSavedRule(ctx, id); err != nil {
		return notFound(err, "saved_rule_not_found", "saved rule not found")
	}
	h.security("saved_rule.deleted", "rule", id, "workspace", rule.WorkspaceID,
		"action", rule.Action, "resource", rule.Resource)
	return nil
}

// security records a security event in the structured log.
func (h *Handler) security(event string, attrs ...any) {
	args := make([]any, 0, len(attrs)+2)
	args = append(args, "event", event)
	args = append(args, attrs...)
	h.logger.Info("security event", args...)
}

func toPermissionRequest(req protocol.PermissionRequestData) protocol.PermissionRequest {
	out := protocol.PermissionRequest{
		ID:          protocol.ID(req.ID),
		SessionID:   protocol.ID(req.SessionID),
		WorkspaceID: protocol.ID(req.WorkspaceID),
		ToolCallID:  protocol.ID(req.ToolCallID),
		Tool:        req.Tool,
		Action:      req.Action,
		Resources:   make([]protocol.PermissionResource, len(req.Resources)),
		Required:    req.Required,
		Reason:      protocol.PermissionReason(req.Reason),
		CreatedAt:   req.CreatedAt,
	}
	if req.Message != "" {
		out.Message = protocol.NewOptString(req.Message)
	}
	if len(req.Metadata) > 0 {
		out.Metadata = jx.Raw(req.Metadata)
	}
	for i, resource := range req.Resources {
		out.Resources[i] = protocol.PermissionResource{
			Action:   resource.Action,
			Resource: resource.Resource,
			Effect:   protocol.PermissionEffect(resource.Effect),
			Patterns: resource.Patterns,
		}
	}
	return out
}

func toPermissionReply(reply protocol.PermissionRepliedData) *protocol.PermissionReply {
	out := &protocol.PermissionReply{
		RequestID: protocol.ID(reply.RequestID),
		SessionID: protocol.ID(reply.SessionID),
		Decision:  protocol.PermissionDecision(reply.Decision),
		Actor:     reply.Actor,
		At:        reply.At,
	}
	if reply.Message != "" {
		out.Message = protocol.NewOptString(reply.Message)
	}
	if reply.ClientID != "" {
		out.ClientID = protocol.NewOptString(reply.ClientID)
	}
	for _, id := range reply.SavedRules {
		out.SavedRules = append(out.SavedRules, protocol.ID(id))
	}
	if reply.Batch {
		out.Batch = protocol.NewOptBool(reply.Batch)
	}
	return out
}

func toSavedRule(rule *state.SavedRule) protocol.SavedRule {
	out := protocol.SavedRule{
		ID:          protocol.ID(rule.ID),
		WorkspaceID: protocol.ID(rule.WorkspaceID),
		Action:      rule.Action,
		Resource:    rule.Resource,
		Effect:      protocol.SavedRuleEffectAllow,
		Created:     rule.CreatedMs,
	}
	if rule.CreatedByDeviceID != "" {
		out.CreatedByDeviceID = protocol.NewOptString(rule.CreatedByDeviceID)
	}
	if rule.LastUsedMs != 0 {
		out.LastUsed = protocol.NewOptInt64(rule.LastUsedMs)
	}
	return out
}
