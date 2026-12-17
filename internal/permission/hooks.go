package permission

import (
	"encoding/json"
	"strings"

	"github.com/ijkzen/artemis/internal/hook"
)

// HookDeniedError reports a permission.evaluate hook that changed the
// decision to deny. Message is the hook's denial reason, when it supplied one.
type HookDeniedError struct {
	Action  string
	Message string
}

func (e *HookDeniedError) Error() string {
	if e.Message != "" {
		return "permission: denied by hook: " + e.Message
	}
	return "permission: denied by hook: " + e.Action
}

// hookDecision is one check's evaluated outcome before the evaluate hook.
type hookDecision struct {
	check    Check
	effect   Effect
	reason   Reason
	patterns []string
	message  string
}

// applyEvaluateHooks runs permission.evaluate once per action group, matching
// OpenCode's one event per action with its resources. An explicit configured
// deny never reaches here: decide returned before it. A hook may change the
// group effect to allow, ask, or deny; an unrecognized effect fails closed as
// deny. Message from the hook rides escalated requests or the denial reason.
func (g *Gate) applyEvaluateHooks(req Request, decisions []hookDecision) ([]hookDecision, error) {
	if g.opts.Hooks == nil || !g.opts.Hooks.Has(hook.DomainPermission, hook.HookEvaluate, "") {
		return decisions, nil
	}
	order := make([]string, 0)
	groups := make(map[string][]int)
	for i := range decisions {
		action := decisions[i].check.Action
		if _, ok := groups[action]; !ok {
			order = append(order, action)
		}
		groups[action] = append(groups[action], i)
	}
	metadata := permissionMetadata(req.Metadata)
	var source *hook.PermissionSource
	if req.ToolCallID != "" || req.MessageID != "" {
		source = &hook.PermissionSource{Type: "tool", MessageID: req.MessageID, ID: req.ToolCallID}
	}
	out := append([]hookDecision(nil), decisions...)
	for _, action := range order {
		indexes := groups[action]
		resources := make([]string, len(indexes))
		aggregate := hook.PermissionEffectAllow
		for i, index := range indexes {
			resources[i] = decisions[index].check.Resource
			if decisions[index].effect == Ask {
				aggregate = hook.PermissionEffectAsk
			}
		}
		event := &hook.PermissionEvaluation{
			SessionID: req.SessionID,
			Agent:     req.AgentID,
			Action:    action,
			Resources: resources,
			Metadata:  metadata,
			Source:    source,
			Effect:    aggregate,
		}
		g.opts.Hooks.TriggerPermissionEvaluate(event)
		switch event.Effect {
		case hook.PermissionEffectAllow:
			for _, index := range indexes {
				out[index].effect = Allow
				out[index].message = event.Message
			}
		case hook.PermissionEffectAsk:
			if aggregate == hook.PermissionEffectAllow {
				for _, index := range indexes {
					out[index].effect = Ask
				}
			}
			for _, index := range indexes {
				out[index].message = event.Message
			}
		case hook.PermissionEffectDeny:
			g.log.Info("security event",
				"event", "permission.denied",
				"session", req.SessionID,
				"workspace", req.WorkspaceID,
				"tool_call", req.ToolCallID,
				"tool", req.Tool,
				"action", action,
				"resource", strings.Join(resources, ","),
				"source", "hook",
			)
			return nil, &HookDeniedError{Action: action, Message: event.Message}
		default:
			// A hook that leaves an unknown effect must not widen authority:
			// fail closed.
			g.log.Warn("permission: invalid effect from evaluate hook",
				"session", req.SessionID, "action", action, "effect", event.Effect)
			return nil, &HookDeniedError{Action: action, Message: event.Message}
		}
	}
	return out, nil
}

func permissionMetadata(raw json.RawMessage) map[string]any {
	if len(raw) == 0 {
		return nil
	}
	var value map[string]any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil
	}
	return value
}
