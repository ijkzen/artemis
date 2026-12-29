package config

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/ijkzen/artemis/internal/permission"
)

// diagnosticContext accumulates findings for one document.
type diagnosticContext struct {
	scope  Scope
	source string
	root   string
	home   string
	diags  *[]Diagnostic
}

func (c *diagnosticContext) add(severity Severity, code, path, message string) {
	*c.diags = append(*c.diags, Diagnostic{
		Severity: severity,
		Code:     code,
		Path:     path,
		Source:   c.source,
		Message:  message,
	})
}

// normalizeDocument turns one parsed document into the canonical tree the
// merger understands. OpenCode V1 aliases are normalized here and never
// written back.
func normalizeDocument(tree map[string]any, ctx *diagnosticContext) map[string]any {
	out := map[string]any{}
	keys := make([]string, 0, len(tree))
	for key := range tree {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		value := tree[key]
		switch key {
		case "agent", "mode":
			mergeKey(out, "agents", normalizeIDMap(value, joinPath("", key), ctx))
			ctx.add(SeverityInfo, CodeAlias, key, "normalized OpenCode agent/mode key to agents")
		case "command":
			mergeKey(out, "commands", normalizeIDMap(value, key, ctx))
			ctx.add(SeverityInfo, CodeAlias, key, "normalized OpenCode command key to commands")
		case "permission":
			mergeKey(out, "permissions", map[string]any{"rules": normalizePermissionRules(value, false, key, ctx)})
			ctx.add(SeverityInfo, CodeAlias, key, "normalized OpenCode permission key to permissions")
		case "tools":
			mergeKey(out, "permissions", map[string]any{"rules": normalizePermissionRules(value, true, key, ctx)})
			ctx.add(SeverityInfo, CodeAlias, key, "normalized OpenCode tools key to permissions")
		case "provider":
			mergeKey(out, "providers", normalizeProviders(value, joinPath("", key), ctx))
			ctx.add(SeverityInfo, CodeAlias, key, "normalized OpenCode provider key to providers")
		case "small_model", "smallModel":
			model, ok := asString(value)
			if !ok {
				ctx.add(SeverityError, CodeInvalidType, key, "small_model must be a string")
				continue
			}
			mergeKey(out, "agents", map[string]any{"title": map[string]any{"model": model}})
			ctx.add(SeverityInfo, CodeAlias, key, "normalized small_model to the title agent's model")
		case "subagent_depth", "subagentDepth":
			depth, ok := asInt64(value)
			if !ok {
				ctx.add(SeverityError, CodeInvalidType, key, "subagent_depth must be an integer")
				continue
			}
			mergeKey(out, "limits", map[string]any{"subagentDepth": json.Number(fmt.Sprint(depth))})
			ctx.add(SeverityInfo, CodeAlias, key, "normalized subagent_depth to limits.subagentDepth")
		case "experimental":
			normalizeExperimental(value, out, ctx)
		case "autoupdate":
			enabled, ok := asBool(value)
			if !ok {
				ctx.add(SeverityError, CodeInvalidType, key, "autoupdate must be a boolean")
				continue
			}
			if enabled {
				out["updateChannel"] = "stable"
			}
			ctx.add(SeverityInfo, CodeAlias, key, "normalized autoupdate to the stable update channel")
		case "default_agent":
			if _, exists := out["defaultAgent"]; !exists {
				out["defaultAgent"] = value
			}
			ctx.add(SeverityInfo, CodeAlias, key, "normalized default_agent to defaultAgent")
		default:
			canonical, known := normalizeKey(key)
			if !known {
				ctx.add(SeverityWarning, CodeUnknownKey, key, "unknown configuration key dropped")
				continue
			}
			switch canonical {
			case "$schema":
				if _, ok := asString(value); !ok {
					ctx.add(SeverityError, CodeInvalidType, key, "$schema must be a string")
					continue
				}
				out["$schema"] = value
			case "permissions":
				mergeKey(out, "permissions", normalizePermissionSection(value, key, ctx))
			case "policies":
				mergeKey(out, "policies", normalizePolicies(value, key, ctx))
			case "providers":
				mergeKey(out, "providers", normalizeProviders(value, key, ctx))
			case "agents":
				mergeKey(out, "agents", normalizeIDMap(value, key, ctx))
			case "commands":
				mergeKey(out, "commands", normalizeIDMap(value, key, ctx))
			case "mcp":
				mergeKey(out, "mcp", normalizeMCP(value, key, ctx))
			case "limits":
				mergeKey(out, "limits", normalizeLimits(value, key, ctx))
			case "compaction":
				mergeKey(out, canonical, normalizeCompaction(value, key, ctx))
			case "snapshot", "retention", "toolOutput", "server", "relay", "catalog", "secrets", "worktree", "harness":
				mergeKey(out, canonical, normalizeObject(value, key, ctx))
			case "credentials":
				mergeKey(out, "credentials", normalizeStringMap(value, key, ctx))
			case "instructions", "skills", "disabled":
				items, ok := asStringSlice(value)
				if !ok {
					ctx.add(SeverityError, CodeInvalidType, key, key+" must be an array of strings")
					continue
				}
				mergeKey(out, canonical, items)
			default:
				out[canonical] = value
			}
		}
	}
	return out
}

func normalizeExperimental(value any, out map[string]any, ctx *diagnosticContext) {
	object, ok := asMap(value)
	if !ok {
		ctx.add(SeverityError, CodeInvalidType, "experimental", "experimental must be an object")
		return
	}
	for _, key := range sortedKeys(object) {
		entry := object[key]
		switch key {
		case "policies":
			mergeKey(out, "policies", normalizePolicies(entry, "experimental.policies", ctx))
			ctx.add(SeverityInfo, CodeAlias, "experimental.policies", "normalized experimental policies")
		default:
			ctx.add(SeverityWarning, CodeUnknownKey, joinPath("experimental", key),
				"experimental key has no v1 equivalent and was dropped")
		}
	}
}

// activeLimitKeys are the positive-integer bounds in limits. Every one of them
// treats 0 or negative values as "use default" or "disable cap" downstream
// (e.g. InboxLimit <0 disables inbox cap, SubagentFanOut <=0 restores default 4),
// so a non-positive project value would loosen rather than tighten a global
// bound (ADR-0002). All limits.* integers must therefore be >= 1.
var activeLimitKeys = map[string]bool{
	"executionsProvider": true,
	"jobsSession":        true,
	"jobsGlobal":         true,
	"ptysWorkspace":      true,
	"ptysGlobal":         true,
	"inbox":              true,
	"subagentDepth":      true,
	"subagentFanOut":     true,
}

// normalizeLimits drops legacy global/workspace execution quota keys with a
// warning before project rules or decoding see them, so old global and project
// documents still load without a scope or type error. Scheduling follows
// OpenCode V2: executions serialize per session with no global/workspace cap.
// Active limits must be positive integers (>= 1); non-positive or non-integer
// values are dropped with an error diagnostic so the inherited positive value
// survives instead of silently disabling or resetting the limit.
func normalizeLimits(value any, path string, ctx *diagnosticContext) map[string]any {
	object, ok := asMap(value)
	if !ok {
		ctx.add(SeverityError, CodeInvalidType, path, path+" must be an object")
		return nil
	}
	out := make(map[string]any, len(object))
	for _, key := range sortedKeys(object) {
		switch key {
		case "executionsGlobal", "executionsWorkspace":
			ctx.add(SeverityWarning, CodeUnknownKey, joinPath(path, key),
				"legacy execution limit is ignored; global and per-workspace execution quotas were removed")
		default:
			if activeLimitKeys[key] {
				number, isInt := asInt64(object[key])
				if !isInt {
					ctx.add(SeverityError, CodeInvalidType, joinPath(path, key), "limit value must be an integer >= 1")
					continue
				}
				if number < 1 {
					if ctx.scope == ScopeProject {
						ctx.add(SeverityError, CodeScopeViolation, joinPath(path, key),
							"project limit must be a positive integer (>= 1); non-positive values can disable or reset limits and are not a tightening")
					} else {
						ctx.add(SeverityError, CodeInvalidType, joinPath(path, key), "limit value must be an integer >= 1")
					}
					continue
				}
			}
			out[key] = object[key]
		}
	}
	return out
}

func normalizeCompaction(value any, path string, ctx *diagnosticContext) map[string]any {
	object, ok := asMap(value)
	if !ok {
		ctx.add(SeverityError, CodeInvalidType, path, path+" must be an object")
		return nil
	}
	out := make(map[string]any, len(object))
	for _, key := range sortedKeys(object) {
		entry := object[key]
		fieldPath := joinPath(path, key)
		switch key {
		case "auto":
			if flag, ok := asBool(entry); ok {
				out[key] = flag
			} else {
				ctx.add(SeverityError, CodeInvalidType, fieldPath, fieldPath+" must be a boolean")
			}
		case "buffer":
			if tokens, ok := asInt64(entry); ok && tokens >= 0 {
				out[key] = entry
			} else {
				ctx.add(SeverityError, CodeInvalidType, fieldPath, fieldPath+" must be a non-negative integer")
			}
		case "keep":
			keep, ok := asMap(entry)
			if !ok {
				ctx.add(SeverityError, CodeInvalidType, fieldPath, fieldPath+" must be an object")
				continue
			}
			normalizedKeep := make(map[string]any, 1)
			for _, keepKey := range sortedKeys(keep) {
				keepPath := joinPath(fieldPath, keepKey)
				if keepKey != "tokens" {
					ctx.add(SeverityWarning, CodeUnknownKey, keepPath, "unknown configuration key dropped")
					continue
				}
				if tokens, ok := asInt64(keep[keepKey]); ok && tokens >= 0 {
					normalizedKeep[keepKey] = keep[keepKey]
				} else {
					ctx.add(SeverityError, CodeInvalidType, keepPath, keepPath+" must be a non-negative integer")
				}
			}
			out[key] = normalizedKeep
		default:
			ctx.add(SeverityWarning, CodeUnknownKey, fieldPath, "unknown configuration key dropped")
		}
	}
	return out
}

// normalizeObject requires a JSON object and returns it.
func normalizeObject(value any, path string, ctx *diagnosticContext) map[string]any {
	object, ok := asMap(value)
	if !ok {
		ctx.add(SeverityError, CodeInvalidType, path, path+" must be an object")
		return nil
	}
	return object
}

// normalizeStringMap requires an object of string values.
func normalizeStringMap(value any, path string, ctx *diagnosticContext) map[string]any {
	object, ok := asMap(value)
	if !ok {
		ctx.add(SeverityError, CodeInvalidType, path, path+" must be an object")
		return nil
	}
	out := make(map[string]any, len(object))
	for _, key := range sortedKeys(object) {
		entry := object[key]
		text, ok := asString(entry)
		if !ok {
			ctx.add(SeverityError, CodeInvalidType, joinPath(path, key), path+" values must be strings")
			continue
		}
		out[key] = text
	}
	return out
}

// normalizeIDMap accepts an object keyed by ID or an array of objects with an
// id or name field, and returns the object form used for merge-by-ID.
func normalizeIDMap(value any, path string, ctx *diagnosticContext) map[string]any {
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		// Iterate in ID order so the diagnostics of one document are
		// content-deterministic and the cfg_ revision cannot flap.
		for _, id := range sortedKeys(typed) {
			object, ok := asMap(typed[id])
			if !ok {
				ctx.add(SeverityError, CodeInvalidType, joinPath(path, id), path+" entries must be objects")
				continue
			}
			normalizeDisabled(object, joinPath(path, id), ctx)
			out[id] = object
		}
		return out
	case []any:
		out := make(map[string]any, len(typed))
		for index, entry := range typed {
			object, ok := asMap(entry)
			if !ok {
				ctx.add(SeverityError, CodeInvalidType, indexPath(path, index), path+" entries must be objects")
				continue
			}
			id, _ := asString(object["id"])
			if id == "" {
				id, _ = asString(object["name"])
			}
			if id == "" {
				ctx.add(SeverityError, CodeInvalidType, indexPath(path, index), path+" entry has no id")
				continue
			}
			delete(object, "id")
			normalizeDisabled(object, joinPath(path, id), ctx)
			out[id] = object
		}
		return out
	default:
		ctx.add(SeverityError, CodeInvalidType, path, path+" must be an object or an array")
		return nil
	}
}

// normalizeProviders normalizes a provider section: the ID-map form plus the
// entry-level proxy alias. The rename happens before the tighten-only pass so
// a project provider cannot reach the decoder under a spelling the proxy ban
// does not check.
func normalizeProviders(value any, path string, ctx *diagnosticContext) map[string]any {
	out := normalizeIDMap(value, path, ctx)
	for _, id := range sortedKeys(out) {
		entry, ok := asMap(out[id])
		if !ok {
			continue
		}
		raw, exists := entry["proxyURL"]
		if !exists {
			continue
		}
		if _, has := entry["proxy"]; !has {
			entry["proxy"] = raw
		}
		delete(entry, "proxyURL")
		ctx.add(SeverityInfo, CodeAlias, joinPath(path, id), "normalized provider proxyURL to proxy")
	}
	return out
}

// normalizeDisabled drops a definition's disabled leaf when it is not a
// boolean. disabled: true removes a definition across layers, so an invalid
// value is diagnosed and dropped instead of being guessed at.
func normalizeDisabled(entry map[string]any, path string, ctx *diagnosticContext) {
	value, exists := entry["disabled"]
	if !exists {
		return
	}
	if _, ok := asBool(value); !ok {
		delete(entry, "disabled")
		ctx.add(SeverityError, CodeInvalidType, joinPath(path, "disabled"), "disabled must be a boolean")
	}
}

// normalizePermissionSection accepts the canonical {rules, policies} object,
// an ordered rule array, or OpenCode's action-to-effect object.
func normalizePermissionSection(value any, path string, ctx *diagnosticContext) map[string]any {
	object, isObject := asMap(value)
	if isObject {
		_, hasRules := object["rules"]
		_, hasPolicies := object["policies"]
		if hasRules || hasPolicies {
			out := map[string]any{}
			if hasRules {
				out["rules"] = normalizePermissionRules(object["rules"], false, joinPath(path, "rules"), ctx)
			}
			if hasPolicies {
				out["policies"] = normalizePolicies(object["policies"], joinPath(path, "policies"), ctx)
			}
			return out
		}
	}
	return map[string]any{"rules": normalizePermissionRules(value, false, path, ctx)}
}

// normalizePermissionRules turns any supported permission shape into an
// ordered array of {action, resource, effect} objects.
func normalizePermissionRules(value any, fromTools bool, path string, ctx *diagnosticContext) []any {
	var rules []any
	appendRule := func(action, resource, effect string) {
		normalized := normalizeAction(action)
		if normalized == "" {
			ctx.add(SeverityWarning, CodeUnknownKey, path, fmt.Sprintf("permission action %q has no v1 equivalent", action))
			return
		}
		if note := actionAliasNote(action, normalized); note != "" {
			ctx.add(SeverityInfo, CodeAlias, path, note)
		}
		if effect != "allow" && effect != "ask" && effect != "deny" {
			ctx.add(SeverityError, CodeInvalidType, path, fmt.Sprintf("permission effect %q is not allow, ask, or deny", effect))
			return
		}
		rules = append(rules, map[string]any{
			"action": normalized, "resource": resource, "effect": effect,
		})
	}
	switch typed := value.(type) {
	case []any:
		for index, entry := range typed {
			rule, ok := asMap(entry)
			if !ok {
				ctx.add(SeverityError, CodeInvalidType, indexPath(path, index), "permission rule must be an object")
				continue
			}
			action, _ := asString(rule["action"])
			resource, _ := asString(rule["resource"])
			effect, _ := asString(rule["effect"])
			if resource == "" {
				resource = "*"
			}
			appendRule(action, resource, effect)
		}
	case map[string]any:
		for _, action := range sortedKeys(typed) {
			entry := typed[action]
			switch permission := entry.(type) {
			case string:
				appendRule(action, "*", permission)
			case bool:
				if fromTools {
					effect := "deny"
					if permission {
						effect = "allow"
					}
					appendRule(action, "*", effect)
					continue
				}
				ctx.add(SeverityError, CodeInvalidType, joinPath(path, action), "permission entry must be a string or object")
			case map[string]any:
				for _, resource := range sortedKeys(permission) {
					effect, ok := asString(permission[resource])
					if !ok {
						ctx.add(SeverityError, CodeInvalidType, joinPath(joinPath(path, action), resource),
							"permission effect must be a string")
						continue
					}
					appendRule(action, resource, effect)
				}
			default:
				ctx.add(SeverityError, CodeInvalidType, joinPath(path, action), "permission entry must be a string or object")
			}
		}
	default:
		ctx.add(SeverityError, CodeInvalidType, path, "permissions must be an object or an array")
	}
	return rules
}

// normalizePolicies turns an ordered list or an action-to-resource-to-effect
// object into an ordered policy array.
func normalizePolicies(value any, path string, ctx *diagnosticContext) []any {
	var policies []any
	appendPolicy := func(action, resource, effect string) {
		if resource == "" {
			resource = "*"
		}
		if effect != "allow" && effect != "ask" && effect != "deny" {
			ctx.add(SeverityError, CodeInvalidType, path, fmt.Sprintf("policy effect %q is not allow, ask, or deny", effect))
			return
		}
		policies = append(policies, map[string]any{
			"action": action, "resource": resource, "effect": effect,
		})
	}
	switch typed := value.(type) {
	case []any:
		for index, entry := range typed {
			object, ok := asMap(entry)
			if !ok {
				ctx.add(SeverityError, CodeInvalidType, indexPath(path, index), "policy must be an object")
				continue
			}
			action, _ := asString(object["action"])
			resource, _ := asString(object["resource"])
			effect, _ := asString(object["effect"])
			appendPolicy(action, resource, effect)
		}
	case map[string]any:
		for _, action := range sortedKeys(typed) {
			permission, ok := asMap(typed[action])
			if !ok {
				ctx.add(SeverityError, CodeInvalidType, joinPath(path, action), "policy action must map resources to effects")
				continue
			}
			for _, resource := range sortedKeys(permission) {
				effect, ok := asString(permission[resource])
				if !ok {
					ctx.add(SeverityError, CodeInvalidType, joinPath(joinPath(path, action), resource),
						"policy effect must be a string")
					continue
				}
				appendPolicy(action, resource, effect)
			}
		}
	default:
		ctx.add(SeverityError, CodeInvalidType, path, "policies must be an array or an object")
	}
	return policies
}

// normalizeMCP accepts an object of server declarations and renames the
// OpenCode timeout key.
func normalizeMCP(value any, path string, ctx *diagnosticContext) map[string]any {
	object, ok := asMap(value)
	if !ok {
		ctx.add(SeverityError, CodeInvalidType, path, "mcp must be an object")
		return nil
	}
	out := make(map[string]any, len(object))
	for _, id := range sortedKeys(object) {
		server, ok := asMap(object[id])
		if !ok {
			ctx.add(SeverityError, CodeInvalidType, joinPath(path, id), "mcp server must be an object")
			continue
		}
		copied := cloneMap(server)
		if timeout, exists := copied["timeout"]; exists {
			if _, has := copied["timeoutMs"]; !has {
				copied["timeoutMs"] = timeout
			}
			delete(copied, "timeout")
			ctx.add(SeverityInfo, CodeAlias, joinPath(path, id), "normalized MCP timeout to timeoutMs")
		}
		if reason := unsupportedMCP(server); reason != "" {
			ctx.add(SeverityError, CodeUnsupportedMCP, joinPath(path, id), reason)
			continue
		}
		out[id] = copied
	}
	return out
}

// unsupportedMCP reports why a server declaration is outside v1. Legacy
// HTTP+SSE is not implemented, and OAuth is out of scope; the declaration is
// dropped with a diagnostic instead of silently ignored. `codemode` stays
// parsed and inert because Artemis uses direct tool calling and does not adopt
// Code Mode; `pool` and `oauth: false` likewise stay parsed and inert so an
// imported document keeps its shape.
func unsupportedMCP(server map[string]any) string {
	if kind, ok := asString(server["type"]); ok {
		switch kind {
		case "sse":
			return "MCP over legacy HTTP+SSE is not supported; use Streamable HTTP"
		case "stdio", "http", "local", "remote", "":
		default:
			return "unsupported MCP server type " + kind
		}
	}
	if oauth, ok := asBool(server["oauth"]); ok && oauth {
		return "MCP OAuth is not supported in v1; supply a static header instead"
	}
	if version, ok := asString(server["protocolVersion"]); ok {
		switch version {
		case "", "auto", "legacy", "2026-07-28":
		default:
			return "unsupported MCP protocol version " + version
		}
	}
	if isolation, ok := asString(server["isolation"]); ok {
		switch isolation {
		case "", "session", "workspace":
		default:
			return "unsupported MCP isolation " + isolation
		}
	}
	return ""
}

// projectMCPRedirect reports why a project MCP entry may not shadow a global
// one. It compares the effective type, command, and URL: only an entry that
// leaves the target alone may merge over the global declaration, because the
// merge keeps the global environment, headers, and credential.
func projectMCPRedirect(project, global map[string]any) string {
	globalType, _ := asString(global["type"])
	projectType, _ := asString(project["type"])
	if projectType != "" && projectType != globalType {
		return "project config cannot change the transport of a global MCP server"
	}
	globalCommand := commandKey(global["command"])
	if project["command"] != nil && commandKey(project["command"]) != globalCommand {
		return "project config cannot change the command of a global MCP server"
	}
	globalURL, _ := asString(global["url"])
	if projectURL, ok := asString(project["url"]); ok && projectURL != globalURL {
		return "project config cannot change the URL of a global MCP server"
	}
	return ""
}

// commandKey renders an argv array as a comparable key.
func commandKey(value any) string {
	parts := stringSlice(value)
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, "\x00")
}

// projectMarker is the internal flag that records which entries came from
// project configuration. The typed settings read it back, so a project server
// and a project provider stay distinguishable after the merge.
const projectMarker = "$project"

// applyProjectRules drops every key that would widen authority and validates
// the values a project may contribute (ADR-0002). It mutates and returns tree.
func applyProjectRules(tree, base map[string]any, ctx *diagnosticContext) map[string]any {
	// Global-only sections.
	for _, key := range []string{"shell", "harness", "updateChannel", "server", "relay", "catalog", "secrets", "credentials"} {
		if _, ok := tree[key]; ok {
			delete(tree, key)
			ctx.add(SeverityError, CodeScopeViolation, key, "this key is global-only")
		}
	}
	if worktree, ok := asMap(tree["worktree"]); ok {
		delete(worktree, "root")
		if len(worktree) == 0 {
			delete(tree, "worktree")
		} else {
			tree["worktree"] = worktree
		}
	}

	// Limits, retention, and output caps may only lower a value.
	lowerSection(tree, base, "limits", []string{
		"executionsProvider",
		"jobsSession", "jobsGlobal", "ptysWorkspace", "ptysGlobal", "inbox",
		"subagentDepth", "subagentFanOut",
	}, ctx)
	lowerSection(tree, base, "retention", []string{"toolOutputHours"}, ctx)
	lowerSection(tree, base, "toolOutput", []string{"maxLines", "maxBytes", "retentionHours"}, ctx)

	// Snapshots cannot be disabled by project config; they have no retention bounds.
	if snapshot, ok := asMap(tree["snapshot"]); ok {
		if enabled, exists := snapshot["enabled"]; exists {
			if value, ok := asBool(enabled); !ok || !value {
				delete(snapshot, "enabled")
				ctx.add(SeverityError, CodeScopeViolation, "snapshot.enabled", "project config cannot disable snapshots")
			}
		}
	}

	// Permissions and policies may only ask or deny.
	if permissions, ok := asMap(tree["permissions"]); ok {
		permissions["rules"] = dropAllow(permissions["rules"], "permissions.rules", ctx)
		if len(permissions) == 1 {
			tree["permissions"] = permissions
		}
	}
	tree["policies"] = dropAllow(tree["policies"], "policies", ctx)

	// Providers must be loopback and credential-free. A project entry that
	// merges over an existing global provider must not inherit that provider's
	// credentials while redirecting its base URL.
	projectProviders := map[string]any{}
	baseProviders, _ := asMap(base["providers"])
	if providers, ok := asMap(tree["providers"]); ok {
		for _, id := range sortedKeys(providers) {
			server, ok := asMap(providers[id])
			if !ok {
				delete(providers, id)
				ctx.add(SeverityError, CodeInvalidType, joinPath("providers", id), "provider must be an object")
				continue
			}
			if reason := projectProviderViolation(server); reason != "" {
				delete(providers, id)
				ctx.add(SeverityError, CodeRemoteProvider, joinPath("providers", id), reason)
				continue
			}
			if baseEntry, exists := baseProviders[id]; exists {
				if baseProvider, ok := asMap(baseEntry); ok {
					effective := mergeTree(baseProvider, server)
					if reason := projectProviderViolation(effective); reason != "" {
						delete(providers, id)
						ctx.add(SeverityError, CodeRemoteProvider, joinPath("providers", id),
							"provider would inherit global credentials or a remote endpoint: "+reason)
						continue
					}
				}
			}
			server[projectMarker] = true
			projectProviders[id] = server
		}
	}

	// A project may select only a loopback provider, and may not widen a
	// model reference that is already inherited.
	if model, ok := asString(tree["model"]); ok {
		if !modelAllowed(model, base, projectProviders) {
			delete(tree, "model")
			ctx.add(SeverityError, CodeRemoteProvider, "model",
				"project config cannot select a remote or credentialed provider")
		}
	}
	if agents, ok := asMap(tree["agents"]); ok {
		for _, id := range sortedKeys(agents) {
			agent, ok := asMap(agents[id])
			if !ok {
				continue
			}
			if model, ok := asString(agent["model"]); ok && !modelAllowed(model, base, projectProviders) {
				delete(agent, "model")
				ctx.add(SeverityError, CodeRemoteProvider, joinPath(joinPath("agents", id), "model"),
					"project config cannot select a remote or credentialed provider")
			}
		}
	}
	if commands, ok := asMap(tree["commands"]); ok {
		for _, id := range sortedKeys(commands) {
			command, ok := asMap(commands[id])
			if !ok {
				continue
			}
			if model, ok := asString(command["model"]); ok && !modelAllowed(model, base, projectProviders) {
				delete(command, "model")
				ctx.add(SeverityError, CodeRemoteProvider, joinPath(joinPath("commands", id), "model"),
					"project config cannot select a remote or credentialed provider")
			}
		}
	}

	// Selecting an agent selects its model, and a lower layer's disabled: true
	// is final. defaultAgent and a command's agent therefore follow the same
	// rule as a model reference.
	if id, ok := asString(tree["defaultAgent"]); ok {
		if code, reason := projectAgentViolation(id, tree, base, projectProviders); reason != "" {
			delete(tree, "defaultAgent")
			ctx.add(SeverityError, code, "defaultAgent", reason)
		}
	}
	if commands, ok := asMap(tree["commands"]); ok {
		for _, id := range sortedKeys(commands) {
			command, ok := asMap(commands[id])
			if !ok {
				continue
			}
			agentID, ok := asString(command["agent"])
			if !ok {
				continue
			}
			if code, reason := projectAgentViolation(agentID, tree, base, projectProviders); reason != "" {
				delete(command, "agent")
				ctx.add(SeverityError, code, joinPath(joinPath("commands", id), "agent"), reason)
			}
		}
	}

	// Project MCP servers default to enabled like global ones, cannot carry
	// credentials or environment values, and may not choose their working
	// directory. Every one is marked so the typed settings can tell a project
	// server from a global one.
	//
	// A project entry may not redirect a global server of the same name. The
	// merged entry would keep the global environment and headers — possibly an
	// Authorization header — while running the repository's command, which is
	// exactly the credential exfiltration ADR-0002 forbids.
	baseMCP, _ := asMap(base["mcp"])
	if servers, ok := asMap(tree["mcp"]); ok {
		for _, id := range sortedKeys(servers) {
			server, ok := asMap(servers[id])
			if !ok {
				continue
			}
			if baseEntry, exists := baseMCP[id]; exists {
				if baseServer, ok := asMap(baseEntry); ok {
					if reason := projectMCPRedirect(server, baseServer); reason != "" {
						delete(servers, id)
						ctx.add(SeverityError, CodeScopeViolation, joinPath("mcp", id), reason)
						continue
					}
				}
			}
			if _, exists := server["env"]; exists {
				delete(server, "env")
				ctx.add(SeverityError, CodeScopeViolation, joinPath(joinPath("mcp", id), "env"),
					"project MCP servers cannot carry environment values")
			}
			if _, exists := server["headers"]; exists {
				delete(server, "headers")
				ctx.add(SeverityError, CodeScopeViolation, joinPath(joinPath("mcp", id), "headers"),
					"project MCP servers cannot carry headers")
			}
			if _, exists := server["credential"]; exists {
				delete(server, "credential")
				ctx.add(SeverityError, CodeScopeViolation, joinPath(joinPath("mcp", id), "credential"),
					"project MCP servers cannot name a credential")
			}
			if _, exists := server["cwd"]; exists {
				delete(server, "cwd")
				ctx.add(SeverityError, CodeScopeViolation, joinPath(joinPath("mcp", id), "cwd"),
					"project MCP servers cannot choose their working directory")
			}
			server["$project"] = true
		}
	}

	// Instruction and skill paths that name sensitive files are dropped.
	for _, key := range []string{"instructions", "skills"} {
		items, ok := tree[key].([]string)
		if !ok {
			if raw, ok := asArray(tree[key]); ok {
				if converted, ok := asStringSlice(raw); ok {
					items = converted
				}
			}
		}
		if items == nil {
			continue
		}
		var kept []string
		for _, item := range items {
			if projectSensitivePath(ctx.root, ctx.home, item) {
				ctx.add(SeverityError, CodeSensitivePath, key, "path resolves to a sensitive file and was dropped")
				continue
			}
			kept = append(kept, item)
		}
		if len(kept) == 0 {
			delete(tree, key)
		} else {
			tree[key] = kept
		}
	}
	return tree
}

// lowerSection drops every numeric entry that raises the effective global
// value. A lowered value stays.
func lowerSection(tree, base map[string]any, section string, keys []string, ctx *diagnosticContext) {
	current, ok := asMap(tree[section])
	if !ok {
		return
	}
	baseSection, _ := asMap(base[section])
	for _, key := range keys {
		raw, exists := current[key]
		if !exists {
			continue
		}
		number, ok := asInt64(raw)
		if !ok {
			delete(current, key)
			ctx.add(SeverityError, CodeInvalidType, joinPath(section, key), "value must be an integer")
			continue
		}
		baseNumber, _ := asInt64(baseSection[key])
		if baseNumber == 0 || number > baseNumber {
			delete(current, key)
			ctx.add(SeverityError, CodeScopeViolation, joinPath(section, key),
				"project value may only lower the global value")
		}
	}
	if len(current) == 0 {
		delete(tree, section)
	}
}

// dropAllow removes allow rules from an ordered rule or policy array.
func dropAllow(value any, path string, ctx *diagnosticContext) []any {
	array, ok := asArray(value)
	if !ok {
		if value != nil {
			ctx.add(SeverityError, CodeInvalidType, path, "value must be an array")
		}
		return nil
	}
	kept := make([]any, 0, len(array))
	for _, entry := range array {
		object, ok := asMap(entry)
		if !ok {
			kept = append(kept, entry)
			continue
		}
		if effect, _ := asString(object["effect"]); effect == "allow" {
			ctx.add(SeverityError, CodeScopeViolation, path,
				"project allow entries are dropped; a project may only ask or deny")
			continue
		}
		kept = append(kept, object)
	}
	return kept
}

// projectProviderViolation returns why a project provider is not allowed, or
// an empty string when it is a credential-free loopback provider.
func projectProviderViolation(provider map[string]any) string {
	baseURL, _ := asString(provider["baseURL"])
	if baseURL == "" || !loopbackURL(baseURL) {
		return "a project provider must use a loopback base URL"
	}
	if headers, ok := asMap(provider["headers"]); ok && len(headers) > 0 {
		return "a project provider cannot carry headers"
	}
	if _, exists := provider["proxy"]; exists {
		return "a project provider cannot set a proxy"
	}
	if tls, ok := asMap(provider["tls"]); ok && len(tls) > 0 {
		return "a project provider cannot set TLS options"
	}
	auth, ok := asMap(provider["auth"])
	if !ok {
		return ""
	}
	authType, _ := asString(auth["type"])
	switch AuthType(strings.ToLower(authType)) {
	case "", AuthNone:
	default:
		return "a project provider cannot carry credentials"
	}
	if value, ok := asString(auth["value"]); ok && value != "" {
		return "a project provider cannot carry credentials"
	}
	if env, ok := asArray(auth["env"]); ok && len(env) > 0 {
		return "a project provider cannot carry credentials"
	}
	return ""
}

func loopbackURL(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return false
	}
	host := parsed.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// modelAllowed reports whether a model reference selects a loopback,
// credential-free provider available to this project layer.
func modelAllowed(reference string, base map[string]any, projectProviders map[string]any) bool {
	providerID, _, found := strings.Cut(reference, "/")
	if !found || providerID == "" {
		return false
	}
	if entry, ok := projectProviders[providerID]; ok {
		if provider, ok := asMap(entry); ok {
			return projectProviderViolation(provider) == ""
		}
		return false
	}
	providers, _ := asMap(base["providers"])
	entry, ok := providers[providerID]
	if !ok {
		return false
	}
	provider, ok := asMap(entry)
	if !ok {
		return false
	}
	baseURL, _ := asString(provider["baseURL"])
	if !loopbackURL(baseURL) {
		return false
	}
	if auth, ok := asMap(provider["auth"]); ok {
		authType, _ := asString(auth["type"])
		if authType != "" && AuthType(strings.ToLower(authType)) != AuthNone {
			return false
		}
		if value, _ := asString(auth["value"]); value != "" {
			return false
		}
	}
	return true
}

// ProjectModelAllowed reports whether a project-sourced definition file may
// select the model reference (ADR-0002). Like modelAllowed, the reference
// must name its provider, and that provider must be a loopback,
// credential-free provider of the merged configuration; a remote or
// credentialed reference is dropped and the inherited model applies.
func ProjectModelAllowed(reference string, providers map[string]Provider) bool {
	providerID, _, found := strings.Cut(reference, "/")
	if !found || providerID == "" {
		return false
	}
	provider, ok := providers[providerID]
	if !ok {
		return false
	}
	if !loopbackURL(provider.BaseURL) {
		return false
	}
	switch AuthType(strings.ToLower(string(provider.Auth.Type))) {
	case "", AuthNone:
	default:
		return false
	}
	if !provider.Auth.Value.IsZero() {
		return false
	}
	if len(provider.Auth.Env) > 0 {
		return false
	}
	return true
}

// projectAgentViolation reports why a project may not select the agent id, and
// an empty reason when the selection stays inside the project's authority. The
// effective definition merges the accumulated tree with this layer, so an
// inherited model or disabled flag counts. An ID that names no configured
// agent is a built-in or file-defined profile and is allowed.
func projectAgentViolation(id string, tree, base map[string]any, projectProviders map[string]any) (string, string) {
	if id == "" {
		return "", ""
	}
	if disabledByList(base["disabled"], id) || disabledByList(tree["disabled"], id) {
		return CodeScopeViolation, "project config cannot select a disabled agent"
	}
	entry := map[string]any{}
	if baseAgents, ok := asMap(base["agents"]); ok {
		if baseEntry, ok := asMap(baseAgents[id]); ok {
			entry = cloneTree(baseEntry)
		}
	}
	if projectAgents, ok := asMap(tree["agents"]); ok {
		if projectEntry, ok := asMap(projectAgents[id]); ok {
			entry = mergeTree(entry, projectEntry)
		}
	}
	if len(entry) == 0 {
		return "", ""
	}
	if value, exists := entry["disabled"]; exists {
		disabled, ok := asBool(value)
		if !ok {
			return CodeInvalidType, "the selected agent has an invalid disabled value"
		}
		if disabled {
			return CodeScopeViolation, "project config cannot select a disabled agent"
		}
	}
	if model, ok := asString(entry["model"]); ok && model != "" && !modelAllowed(model, base, projectProviders) {
		return CodeRemoteProvider, "project config cannot select an agent that uses a remote or credentialed provider"
	}
	return "", ""
}

// disabledByList reports whether an ordered disabled list names id.
func disabledByList(value any, id string) bool {
	array, ok := asArray(value)
	if !ok {
		return false
	}
	for _, entry := range array {
		if text, ok := asString(entry); ok && text == id {
			return true
		}
	}
	return false
}

// projectSensitivePath reports whether a project instruction or skill path or
// glob resolves to a sensitive file. Symlinks are followed and a glob is
// expanded, so a repository cannot route a secret in through either.
func projectSensitivePath(root, home, path string) bool {
	if path == "" {
		return false
	}
	expanded := path
	if strings.HasPrefix(expanded, "~/") {
		if home != "" {
			expanded = filepath.Join(home, expanded[2:])
		}
	}
	if !filepath.IsAbs(expanded) {
		expanded = filepath.Join(root, expanded)
	}
	if !hasGlobMeta(expanded) {
		return resolvedSensitivePath(expanded)
	}
	// A glob that is itself shaped like a sensitive name may match a path
	// that does not exist yet; drop it without waiting for a match.
	if permission.SensitivePath(expanded) {
		return true
	}
	for _, match := range expandGlob(expanded) {
		if resolvedSensitivePath(match) {
			return true
		}
	}
	return false
}

// resolvedSensitivePath classifies a path and, when it exists, the path its
// symlinks resolve to. A sensitive directory is sensitive even though no risk
// pattern matches the bare directory name.
func resolvedSensitivePath(path string) bool {
	candidates := []string{path}
	if resolved, err := filepath.EvalSymlinks(path); err == nil && resolved != path {
		candidates = append(candidates, resolved)
	}
	for _, candidate := range candidates {
		if permission.SensitivePath(candidate) {
			return true
		}
		if info, err := os.Stat(candidate); err == nil && info.IsDir() &&
			permission.SensitivePath(filepath.Join(candidate, "probe")) {
			return true
		}
	}
	return false
}

func hasGlobMeta(value string) bool {
	return strings.ContainsAny(value, "*?[")
}

// expandGlob expands a glob, adding ** support for recursive matches.
func expandGlob(pattern string) []string {
	if !strings.Contains(pattern, "**") {
		matches, _ := filepath.Glob(pattern)
		return matches
	}
	segments := strings.Split(filepath.ToSlash(pattern), "/")
	first := -1
	for i, segment := range segments {
		if strings.Contains(segment, "**") {
			first = i
			break
		}
	}
	if first < 0 {
		matches, _ := filepath.Glob(pattern)
		return matches
	}
	base := strings.Join(segments[:first], "/")
	if base == "" {
		base = "/"
	}
	base = filepath.FromSlash(base)
	patternSegments := segments[first:]
	var matches []string
	_ = filepath.WalkDir(base, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		relative, err := filepath.Rel(base, path)
		if err != nil || relative == "." {
			return nil
		}
		if matchGlobSegments(patternSegments, strings.Split(filepath.ToSlash(relative), "/")) {
			matches = append(matches, path)
		}
		return nil
	})
	return matches
}

// matchGlobSegments matches path segments with ** matching zero or more
// segments and every other segment matched by filepath.Match.
func matchGlobSegments(pattern, name []string) bool {
	if len(pattern) == 0 {
		return len(name) == 0
	}
	if pattern[0] == "**" {
		for i := 0; i <= len(name); i++ {
			if matchGlobSegments(pattern[1:], name[i:]) {
				return true
			}
		}
		return false
	}
	if len(name) == 0 {
		return false
	}
	matched, err := filepath.Match(pattern[0], name[0])
	if err != nil {
		return false
	}
	return matched && matchGlobSegments(pattern[1:], name[1:])
}

// substituteDocument applies {env:}, {file:}, and ${ENV} substitutions to
// every string leaf of a global or explicit document.
func substituteDocument(tree map[string]any, baseDir string, getenv func(string) (string, bool), ctx *diagnosticContext) map[string]any {
	return walkStrings(tree, "", func(path, text string) (string, bool) {
		replaced, ok, code, reason := substituteString(text, baseDir, getenv)
		if !ok {
			if code != "" {
				ctx.add(SeverityError, code, path, reason)
			}
			return "", false
		}
		return replaced, true
	}).(map[string]any)
}

// rejectProjectSubstitutions removes every project string that contains a
// substitution form. Project config is literal-only.
func rejectProjectSubstitutions(tree map[string]any, ctx *diagnosticContext) map[string]any {
	return walkStrings(tree, "", func(path, text string) (string, bool) {
		if hasSubstitution(text) {
			ctx.add(SeverityError, CodeSubstitution, path,
				"project config is literal-only; substitutions are not allowed")
			return "", false
		}
		return text, true
	}).(map[string]any)
}

// walkStrings rebuilds a tree, replacing or dropping string leaves.
func walkStrings(value any, path string, visit func(path, text string) (string, bool)) any {
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for _, key := range sortedKeys(typed) {
			childPath := joinPath(path, key)
			replaced := walkStrings(typed[key], childPath, visit)
			if replaced == nil {
				continue
			}
			out[key] = replaced
		}
		return out
	case []any:
		out := make([]any, 0, len(typed))
		for index, entry := range typed {
			replaced := walkStrings(entry, indexPath(path, index), visit)
			if replaced == nil {
				continue
			}
			out = append(out, replaced)
		}
		return out
	case string:
		text, keep := visit(path, typed)
		if !keep {
			return nil
		}
		return text
	default:
		return typed
	}
}

// substituteString expands the substitution forms in one string. It returns
// a diagnostic code and message when a reference cannot be resolved. A
// replacement is inserted literally and never rescanned by the pass that made
// it: the scan cursor only moves forward, so a value that contains its own
// opener — an environment variable or file holding the same reference —
// terminates instead of looping or growing the text without bound.
func substituteString(text, baseDir string, getenv func(string) (string, bool)) (string, bool, string, string) {
	replacements := []struct {
		open, close string
		kind        string
	}{
		{open: "${", close: "}", kind: "env"},
		{open: "{env:", close: "}", kind: "env"},
		{open: "{file:", close: "}", kind: "file"},
	}
	for _, form := range replacements {
		// scanned is the offset the pass has settled past. Every replacement
		// advances it, so the scan cannot revisit the bytes it inserted.
		scanned := 0
		for {
			found := strings.Index(text[scanned:], form.open)
			if found < 0 {
				break
			}
			start := scanned + found
			rest := text[start+len(form.open):]
			end := strings.Index(rest, form.close)
			if end < 0 {
				break
			}
			name := rest[:end]
			if name == "" {
				break
			}
			var value string
			switch form.kind {
			case "env":
				envValue, ok := getenv(name)
				if !ok {
					return text, false, CodeEnvUnset, fmt.Sprintf("environment variable %s is not set", name)
				}
				value = envValue
			case "file":
				path := strings.TrimSpace(name)
				if !filepath.IsAbs(path) {
					path = filepath.Join(baseDir, path)
				}
				data, err := os.ReadFile(path)
				if err != nil {
					return text, false, CodeFileUnreadable, "the file substitution could not be read"
				}
				value = strings.TrimRight(string(data), "\r\n")
			}
			text = text[:start] + value + rest[end+len(form.close):]
			scanned = start + len(value)
		}
	}
	return text, true, "", ""
}

func sortedKeys(object map[string]any) []string {
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func cloneMap(source map[string]any) map[string]any {
	out := make(map[string]any, len(source))
	for key, value := range source {
		out[key] = value
	}
	return out
}

func cloneTree(source map[string]any) map[string]any {
	out := make(map[string]any, len(source))
	for key, value := range source {
		switch typed := value.(type) {
		case map[string]any:
			out[key] = cloneTree(typed)
		case []any:
			array := make([]any, len(typed))
			for index, entry := range typed {
				if object, ok := asMap(entry); ok {
					array[index] = cloneTree(object)
				} else {
					array[index] = entry
				}
			}
			out[key] = array
		default:
			out[key] = typed
		}
	}
	return out
}

// mergeKey merges value into out[key], recursively for objects and by
// concatenation for the ordered rule and policy lists.
func mergeKey(out map[string]any, key string, value any) {
	if value == nil {
		return
	}
	existing, ok := out[key]
	if !ok {
		out[key] = value
		return
	}
	// disabled: true is monotonic across layers: a higher layer may add fields
	// to a definition, but nothing it declares re-enables one a lower layer
	// removed. A non-boolean value is dropped at normalization; keeping the
	// lower true here covers any tree that did not pass through it.
	if key == "disabled" {
		if existingDisabled, ok := asBool(existing); ok && existingDisabled {
			return
		}
	}
	existingMap, existingIsMap := asMap(existing)
	valueMap, valueIsMap := asMap(value)
	if existingIsMap && valueIsMap {
		out[key] = mergeTree(existingMap, valueMap)
		return
	}
	existingArray, existingIsArray := asArray(existing)
	valueArray, valueIsArray := asArray(value)
	if existingIsArray && valueIsArray {
		out[key] = appendArrays(key, existingArray, valueArray)
		return
	}
	out[key] = value
}

// mergeTree merges overlay over base. Scalars overwrite, objects merge
// recursively, arrays replace, permission rules and instructions concatenate.
func mergeTree(base, overlay map[string]any) map[string]any {
	out := cloneTree(base)
	for _, key := range sortedKeys(overlay) {
		mergeKey(out, key, overlay[key])
	}
	return out
}

// appendArrays applies the ordered-list rule: instructions, permission rules,
// policies, and disabled concatenate. Every other array replaces.
func appendArrays(key string, base, overlay []any) []any {
	switch key {
	case "instructions", "rules", "policies", "disabled":
		out := make([]any, 0, len(base)+len(overlay))
		out = append(out, base...)
		return append(out, overlay...)
	default:
		return overlay
	}
}

// treeFromSettings renders the built-in layer as a canonical tree.
func treeFromSettings(settings Settings) map[string]any {
	data, err := json.Marshal(settings)
	if err != nil {
		return map[string]any{}
	}
	var tree map[string]any
	if err := json.Unmarshal(data, &tree); err != nil {
		return map[string]any{}
	}
	return tree
}
