package config

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"strings"

	"github.com/ijkzen/artemis/internal/secret"
	relayproto "github.com/ijkzen/artemis/protocol/relay"
)

// decodeSettings turns the merged canonical tree into typed settings. Invalid
// leaves are dropped with a diagnostic; they never fail the resolution.
func decodeSettings(tree map[string]any, definitions []Definition, ctx *diagnosticContext) Settings {
	var settings Settings
	if value, ok := asString(tree["model"]); ok {
		settings.Model = value
	} else if tree["model"] != nil {
		ctx.add(SeverityError, CodeInvalidType, "model", "model must be a string")
	}
	if value, ok := asString(tree["defaultAgent"]); ok {
		settings.DefaultAgent = value
	} else if tree["defaultAgent"] != nil {
		ctx.add(SeverityError, CodeInvalidType, "defaultAgent", "defaultAgent must be a string")
	}
	if value, ok := asString(tree["updateChannel"]); ok {
		settings.UpdateChannel = value
	} else if tree["updateChannel"] != nil {
		ctx.add(SeverityError, CodeInvalidType, "updateChannel", "updateChannel must be a string")
	}

	if shell, ok := asMap(tree["shell"]); ok {
		if value, ok := asString(shell["path"]); ok {
			settings.Shell.Path = value
		}
		settings.Shell.DefaultTimeoutMs = integerField(shell, "defaultTimeoutMs", settings.Shell.DefaultTimeoutMs, "shell", ctx)
		settings.Shell.MaxTimeoutMs = integerField(shell, "maxTimeoutMs", settings.Shell.MaxTimeoutMs, "shell", ctx)
	}

	settings.Permissions = decodeRules(tree["permissions"], ctx)
	settings.Policies = decodePolicies(tree["policies"], ctx)
	settings.Providers = decodeProviders(tree["providers"], ctx)
	settings.Agents = decodeAgents(tree["agents"], ctx)
	settings.Commands = decodeCommands(tree["commands"], ctx)
	settings.Instructions = stringSliceField(tree, "instructions", ctx)
	settings.Skills = stringSliceField(tree, "skills", ctx)

	if limits, ok := asMap(tree["limits"]); ok {
		settings.Limits.ExecutionsProvider = intField(limits, "executionsProvider", "limits", ctx)
		settings.Limits.JobsSession = intField(limits, "jobsSession", "limits", ctx)
		settings.Limits.JobsGlobal = intField(limits, "jobsGlobal", "limits", ctx)
		settings.Limits.PTYsWorkspace = intField(limits, "ptysWorkspace", "limits", ctx)
		settings.Limits.PTYsGlobal = intField(limits, "ptysGlobal", "limits", ctx)
		settings.Limits.Inbox = intField(limits, "inbox", "limits", ctx)
		settings.Limits.SubagentDepth = integerField(limits, "subagentDepth", 0, "limits", ctx)
		settings.Limits.SubagentFanOut = intField(limits, "subagentFanOut", "limits", ctx)
	}

	if compaction, ok := asMap(tree["compaction"]); ok {
		if auto, ok := asBool(compaction["auto"]); ok {
			settings.Compaction.Auto = &auto
		}
		if rawBuffer, exists := compaction["buffer"]; exists {
			if buffer, ok := asInt64(rawBuffer); ok && buffer >= 0 {
				settings.Compaction.Buffer = &buffer
			}
		}
		if keep, ok := asMap(compaction["keep"]); ok {
			if rawTokens, exists := keep["tokens"]; exists {
				if tokens, ok := asInt64(rawTokens); ok && tokens >= 0 {
					settings.Compaction.Keep.Tokens = &tokens
				}
			}
		}
	}
	if snapshot, ok := asMap(tree["snapshot"]); ok {
		if enabled, ok := asBool(snapshot["enabled"]); ok {
			settings.Snapshot.Enabled = &enabled
		}
	}
	if retention, ok := asMap(tree["retention"]); ok {
		settings.Retention.ToolOutputHours = integerField(retention, "toolOutputHours", 0, "retention", ctx)
	}
	settings.Harness = decodeHarness(tree["harness"], ctx)
	if output, ok := asMap(tree["toolOutput"]); ok {
		settings.ToolOutput.MaxLines = integerField(output, "maxLines", 0, "toolOutput", ctx)
		settings.ToolOutput.MaxBytes = integerField(output, "maxBytes", 0, "toolOutput", ctx)
		settings.ToolOutput.RetentionHours = integerField(output, "retentionHours", 0, "toolOutput", ctx)
	}

	settings.Server = genericMap(tree["server"], "server", ctx)
	settings.Relay = decodeRelay(tree["relay"], ctx)
	settings.Catalog = genericMap(tree["catalog"], "catalog", ctx)
	settings.Secrets = genericMap(tree["secrets"], "secrets", ctx)
	settings.Worktree = genericMap(tree["worktree"], "worktree", ctx)
	settings.MCP = decodeMCP(tree["mcp"], ctx)
	settings.Credentials = decodeCredentials(tree["credentials"], ctx)
	settings.Disabled = stringSliceField(tree, "disabled", ctx)

	disabled := map[string]bool{}
	for _, id := range settings.Disabled {
		disabled[id] = true
	}
	for id := range settings.Agents {
		if disabled[id] {
			delete(settings.Agents, id)
		}
	}
	for id := range settings.Commands {
		if disabled[id] {
			delete(settings.Commands, id)
		}
	}
	for id, provider := range settings.Providers {
		if disabled[id] || provider.Disabled {
			delete(settings.Providers, id)
		}
	}
	for id := range settings.MCP {
		if disabled[id] {
			delete(settings.MCP, id)
		}
	}
	for _, definition := range definitions {
		if disabled[definition.ID] {
			ctx.add(SeverityInfo, CodeDisabled, definition.ID,
				"definition removed by disabled")
			continue
		}
		settings.Definitions = append(settings.Definitions, definition)
	}
	if len(settings.Agents) == 0 {
		settings.Agents = nil
	}
	if len(settings.Commands) == 0 {
		settings.Commands = nil
	}
	if len(settings.Providers) == 0 {
		settings.Providers = nil
	}
	if len(settings.MCP) == 0 {
		settings.MCP = nil
	}
	return settings
}

func decodeRules(value any, ctx *diagnosticContext) []Rule {
	object, ok := asMap(value)
	if !ok {
		return nil
	}
	array, ok := asArray(object["rules"])
	if !ok {
		return nil
	}
	rules := make([]Rule, 0, len(array))
	for index, entry := range array {
		rule, ok := asMap(entry)
		if !ok {
			ctx.add(SeverityError, CodeInvalidType, indexPath("permissions.rules", index), "rule must be an object")
			continue
		}
		action, _ := asString(rule["action"])
		resource, _ := asString(rule["resource"])
		effect, _ := asString(rule["effect"])
		if resource == "" {
			resource = "*"
		}
		rules = append(rules, Rule{Action: action, Resource: resource, Effect: effect})
	}
	return rules
}

func decodePolicies(value any, ctx *diagnosticContext) []Policy {
	array, ok := asArray(value)
	if !ok {
		return nil
	}
	policies := make([]Policy, 0, len(array))
	for index, entry := range array {
		policy, ok := asMap(entry)
		if !ok {
			ctx.add(SeverityError, CodeInvalidType, indexPath("policies", index), "policy must be an object")
			continue
		}
		action, _ := asString(policy["action"])
		resource, _ := asString(policy["resource"])
		effect, _ := asString(policy["effect"])
		if resource == "" {
			resource = "*"
		}
		policies = append(policies, Policy{Action: action, Resource: resource, Effect: effect})
	}
	return policies
}

func decodeProviders(value any, ctx *diagnosticContext) map[string]Provider {
	object, ok := asMap(value)
	if !ok {
		return nil
	}
	out := make(map[string]Provider, len(object))
	for _, id := range sortedKeys(object) {
		entry, ok := asMap(object[id])
		if !ok {
			ctx.add(SeverityError, CodeInvalidType, joinPath("providers", id), "provider must be an object")
			continue
		}
		provider := Provider{ID: id}
		provider.Name, _ = asString(entry["name"])
		provider.Protocol, _ = asString(entry["protocol"])
		provider.BaseURL, _ = asString(entry["baseURL"])
		provider.Body = cloneMapOrNil(entry["body"])
		provider.Proxy, _ = asString(entry["proxy"])
		provider.Disabled = decodeDisabled(entry, joinPath("providers", id), ctx)
		if raw, exists := entry["reasoningField"]; exists && raw != nil {
			text, ok := asString(raw)
			if !ok {
				ctx.add(SeverityError, CodeInvalidType, joinPath(joinPath("providers", id), "reasoningField"), "reasoningField must be a string")
			} else {
				provider.ReasoningField = &text
			}
		}
		if auth, ok := asMap(entry["auth"]); ok {
			authType, _ := asString(auth["type"])
			provider.Auth.Type = AuthType(strings.ToLower(authType))
			if value, ok := asString(auth["value"]); ok {
				provider.Auth.Value = secret.New(value)
			}
			provider.Auth.Env = stringSlice(auth["env"])
		}
		provider.Headers = stringMap(entry["headers"])
		provider.TLS = cloneMapOrNil(entry["tls"])
		provider.Models = cloneMapOrNil(entry["models"])
		provider.Project, _ = entry["$project"].(bool)
		out[id] = provider
	}
	return out
}

func decodeAgents(value any, ctx *diagnosticContext) map[string]Agent {
	object, ok := asMap(value)
	if !ok {
		return nil
	}
	out := make(map[string]Agent, len(object))
	for _, id := range sortedKeys(object) {
		entry, ok := asMap(object[id])
		if !ok {
			ctx.add(SeverityError, CodeInvalidType, joinPath("agents", id), "agent must be an object")
			continue
		}
		if _, exists := entry["steps"]; exists {
			ctx.add(SeverityWarning, CodeUnknownKey, joinPath(joinPath("agents", id), "steps"),
				"legacy agent key steps is not supported and is ignored")
		}
		agent := Agent{ID: id}
		agent.Model, _ = asString(entry["model"])
		agent.ThoughtLevel, _ = asString(entry["thoughtLevel"])
		agent.Prompt, _ = asString(entry["prompt"])
		agent.Description, _ = asString(entry["description"])
		agent.Disabled = decodeDisabled(entry, joinPath("agents", id), ctx)
		if agent.Disabled {
			continue
		}
		out[id] = agent
	}
	return out
}

func decodeCommands(value any, ctx *diagnosticContext) map[string]Command {
	object, ok := asMap(value)
	if !ok {
		return nil
	}
	out := make(map[string]Command, len(object))
	for _, id := range sortedKeys(object) {
		entry, ok := asMap(object[id])
		if !ok {
			ctx.add(SeverityError, CodeInvalidType, joinPath("commands", id), "command must be an object")
			continue
		}
		command := Command{ID: id}
		command.Model, _ = asString(entry["model"])
		command.Description, _ = asString(entry["description"])
		command.Template, _ = asString(entry["template"])
		command.Agent, _ = asString(entry["agent"])
		command.Disabled = decodeDisabled(entry, joinPath("commands", id), ctx)
		if command.Disabled {
			continue
		}
		out[id] = command
	}
	return out
}

func decodeMCP(value any, ctx *diagnosticContext) map[string]MCPServer {
	object, ok := asMap(value)
	if !ok {
		return nil
	}
	out := make(map[string]MCPServer, len(object))
	for _, id := range sortedKeys(object) {
		entry, ok := asMap(object[id])
		if !ok {
			ctx.add(SeverityError, CodeInvalidType, joinPath("mcp", id), "MCP server must be an object")
			continue
		}
		server := MCPServer{ID: id}
		server.Type, _ = asString(entry["type"])
		server.URL, _ = asString(entry["url"])
		server.Cwd, _ = asString(entry["cwd"])
		server.Command = stringSlice(entry["command"])
		server.Headers = stringMap(entry["headers"])
		server.Env = stringMap(entry["env"])
		server.Credential, _ = asString(entry["credential"])
		if enabled, ok := asBool(entry["enabled"]); ok {
			server.Enabled, server.EnabledSet = enabled, true
		}
		if decodeDisabled(entry, joinPath("mcp", id), ctx) {
			server.Enabled, server.EnabledSet = false, true
		}
		server.Project, _ = entry[projectMarker].(bool)
		server.TimeoutMs = integerField(entry, "timeoutMs", 0, joinPath("mcp", id), ctx)
		server.ProtocolVersion, _ = asString(entry["protocolVersion"])
		switch server.ProtocolVersion {
		case "", "auto":
			server.ProtocolVersion = ""
		case "legacy", "2026-07-28":
		default:
			ctx.add(SeverityError, CodeInvalidType, joinPath(joinPath("mcp", id), "protocolVersion"),
				"protocolVersion must be auto, legacy, or 2026-07-28")
			server.ProtocolVersion = ""
		}
		server.Isolation, _ = asString(entry["isolation"])
		switch server.Isolation {
		case "", "session":
			server.Isolation = ""
		case "workspace":
		default:
			ctx.add(SeverityError, CodeInvalidType, joinPath(joinPath("mcp", id), "isolation"),
				"isolation must be session or workspace")
			server.Isolation = ""
		}
		out[id] = server
	}
	return out
}

func decodeCredentials(value any, ctx *diagnosticContext) map[string]secret.Secret {
	object, ok := asMap(value)
	if !ok {
		return nil
	}
	out := make(map[string]secret.Secret, len(object))
	for _, key := range sortedKeys(object) {
		text, ok := asString(object[key])
		if !ok {
			ctx.add(SeverityError, CodeInvalidType, joinPath("credentials", key), "credential value must be a string")
			continue
		}
		out[key] = secret.New(text)
	}
	return out
}

// decodeDisabled reads a definition's or MCP server's disabled flag. The
// normalizer drops a non-boolean leaf, so this is the second line of defense:
// an invalid value is diagnosed and never treated as an explicit enable.
func decodeDisabled(entry map[string]any, path string, ctx *diagnosticContext) bool {
	value, exists := entry["disabled"]
	if !exists {
		return false
	}
	disabled, ok := asBool(value)
	if !ok {
		ctx.add(SeverityError, CodeInvalidType, joinPath(path, "disabled"), "disabled must be a boolean")
		return false
	}
	return disabled
}

func stringSliceField(tree map[string]any, key string, ctx *diagnosticContext) []string {
	value, exists := tree[key]
	if !exists {
		return nil
	}
	items, ok := asStringSlice(value)
	if !ok {
		ctx.add(SeverityError, CodeInvalidType, key, key+" must be an array of strings")
		return nil
	}
	return items
}

func stringSlice(value any) []string {
	items, _ := asStringSlice(value)
	return items
}

func stringMap(value any) map[string]string {
	object, ok := asMap(value)
	if !ok {
		return nil
	}
	out := make(map[string]string, len(object))
	for key, entry := range object {
		if text, ok := asString(entry); ok {
			out[key] = text
		}
	}
	return out
}

func genericMap(value any, path string, ctx *diagnosticContext) map[string]any {
	if value == nil {
		return nil
	}
	object, ok := asMap(value)
	if !ok {
		ctx.add(SeverityError, CodeInvalidType, path, path+" must be an object")
		return nil
	}
	return object
}

// relayStanzaKeys are the stanza's logical fields with their documented
// snake_case key and the config file's camelCase alias.
var relayStanzaKeys = []struct {
	snake string
	camel string
}{
	{"url", "url"},
	{"relay_id", "relayId"},
	{"token", "token"},
	{"name", "name"},
	{"pair_link", "pairLink"},
}

// decodeRelay reads the server's one relay stanza. Both the documented
// snake_case keys and the config file's camelCase spelling are accepted.
// A stanza that is incomplete or malformed contributes nothing and reports an
// error diagnostic: half a relay configuration must never start a leg that
// registers under a relay ID the operator did not intend.
func decodeRelay(value any, ctx *diagnosticContext) RelaySettings {
	if value == nil {
		return RelaySettings{}
	}
	object, ok := asMap(value)
	if !ok {
		ctx.add(SeverityError, CodeInvalidType, "relay", "relay must be an object")
		return RelaySettings{}
	}
	if len(object) == 0 {
		// The built-in layer and a project rule that stripped the section both
		// leave an empty object; that is an absent stanza, not a broken one.
		return RelaySettings{}
	}
	fields := make(map[string]string, len(relayStanzaKeys))
	present := map[string]bool{}
	for _, key := range relayStanzaKeys {
		raw, ok := object[key.snake]
		if !ok {
			raw, ok = object[key.camel]
		}
		if !ok {
			continue
		}
		present[key.snake] = true
		text, isString := asString(raw)
		if !isString {
			ctx.add(SeverityError, CodeInvalidType, joinPath("relay", key.snake),
				"value must be a string")
			return RelaySettings{}
		}
		fields[key.snake] = text
	}
	for key := range object {
		known := false
		for _, stanzaKey := range relayStanzaKeys {
			if key == stanzaKey.snake || key == stanzaKey.camel {
				known = true
				break
			}
		}
		if !known {
			ctx.add(SeverityWarning, CodeUnknownKey, joinPath("relay", key),
				"unknown relay stanza key dropped")
		}
	}

	relay := RelaySettings{
		URL:         fields["url"],
		RelayID:     fields["relay_id"],
		Token:       fields["token"],
		Name:        fields["name"],
		PairLink:    fields["pair_link"],
		PairLinkSet: present["pair_link"],
	}
	if err := validateRelay(relay); err != nil {
		ctx.add(SeverityError, CodeInvalidType, "relay", err.Error())
		return RelaySettings{}
	}
	if !relay.PairLinkSet {
		relay.PairLink = PairLinkAuto
	}
	return relay
}

// validateRelay refuses a stanza the relay leg could not use: the URL must be
// a ws:// or wss:// base with a host, the relay ID must be an rly_ ID, the
// token must be 32 base64url bytes, the pair-link selection must name a
// documented value, and the three credential fields arrive together.
func validateRelay(relay RelaySettings) error {
	configured := relay.URL != "" || relay.RelayID != "" || relay.Token != ""
	if relay.URL != "" {
		parsed, err := url.Parse(relay.URL)
		if err != nil || parsed.Hostname() == "" ||
			(parsed.Scheme != "ws" && parsed.Scheme != "wss") {
			return errors.New("relay: url must be a ws:// or wss:// URL with a host")
		}
	}
	if relay.RelayID != "" && !relayproto.ValidRelayID(relay.RelayID) {
		return errors.New("relay: relay_id must be rly_ plus 22 base64url characters")
	}
	if relay.Token != "" {
		raw, err := base64.RawURLEncoding.DecodeString(relay.Token)
		if err != nil || len(raw) != 32 {
			return errors.New("relay: token must be 32 base64url bytes")
		}
	}
	if configured && (relay.URL == "" || relay.RelayID == "" || relay.Token == "") {
		return errors.New("relay: url, relay_id, and token arrive together")
	}
	switch relay.PairLink {
	case "", PairLinkAuto, PairLinkRelay, PairLinkDirect:
	default:
		return errors.New("relay: pair_link must be auto, relay, or direct")
	}
	return nil
}

func cloneMapOrNil(value any) map[string]any {
	object, ok := asMap(value)
	if !ok || len(object) == 0 {
		return nil
	}
	return object
}

func decodeHarness(value any, ctx *diagnosticContext) HarnessSettings {
	var h HarnessSettings
	if value == nil {
		return h
	}
	object, ok := asMap(value)
	if !ok {
		ctx.add(SeverityError, CodeInvalidType, "harness", "value must be an object")
		return h
	}
	const section = "harness"
	h.RepeatGuard = optBoolField(object, "repeatGuard", section, ctx)
	h.NoActionGuard = optBoolField(object, "noActionGuard", section, ctx)
	h.StreamLoopGuard = optBoolField(object, "streamLoopGuard", section, ctx)
	h.VerifyEditGuard = optBoolField(object, "verifyEditGuard", section, ctx)
	h.EditPrefixStrip = optBoolField(object, "editPrefixStrip", section, ctx)
	h.EditLineTrimmed = optBoolField(object, "editLineTrimmed", section, ctx)

	h.AnomalyWarningBudget = nonNegativeIntField(object, "anomalyWarningBudget", section, ctx)
	h.MaxSteps = nonNegativeIntField(object, "maxSteps", section, ctx)
	h.MaxVerifyNudges = nonNegativeIntField(object, "maxVerifyNudges", section, ctx)
	h.MaxStopHookContinuations = nonNegativeIntField(object, "maxStopHookContinuations", section, ctx)

	if raw, exists := object["maxRetries"]; exists {
		if n, ok := asInt64(raw); ok && n >= 0 {
			v := int(n)
			h.MaxRetries = &v
		} else {
			ctx.add(SeverityError, CodeInvalidType, joinPath(section, "maxRetries"), "value must be a non-negative integer")
		}
	}

	if raw, exists := object["stopHooks"]; exists {
		items, ok := asArray(raw)
		if !ok {
			ctx.add(SeverityError, CodeInvalidType, joinPath(section, "stopHooks"), "value must be an array")
		} else {
			for _, item := range items {
				m, ok := asMap(item)
				if !ok {
					ctx.add(SeverityError, CodeInvalidType, joinPath(section, "stopHooks"), "each stop hook must be an object")
					continue
				}
				cmd, ok := asStringSlice(m["command"])
				if !ok || len(cmd) == 0 {
					ctx.add(SeverityError, CodeInvalidType, joinPath(section, "stopHooks"), "stop hook command must be a non-empty string array")
					continue
				}
				timeoutMs := integerField(m, "timeoutMs", 0, "harness.stopHooks", ctx)
				if timeoutMs < 0 {
					ctx.add(SeverityError, CodeInvalidType, joinPath("harness.stopHooks", "timeoutMs"), "value must be non-negative")
					timeoutMs = 0
				}
				h.StopHooks = append(h.StopHooks, StopHookSetting{Command: cmd, TimeoutMs: timeoutMs})
			}
		}
	}
	return h
}

func optBoolField(object map[string]any, key, section string, ctx *diagnosticContext) *bool {
	raw, exists := object[key]
	if !exists {
		return nil
	}
	b, ok := asBool(raw)
	if !ok {
		ctx.add(SeverityError, CodeInvalidType, joinPath(section, key), "value must be a boolean")
		return nil
	}
	return &b
}

func nonNegativeIntField(object map[string]any, key, section string, ctx *diagnosticContext) int {
	raw, exists := object[key]
	if !exists {
		return 0
	}
	n, ok := asInt64(raw)
	if !ok || n < 0 || n > int64(^uint(0)>>1) {
		ctx.add(SeverityError, CodeInvalidType, joinPath(section, key), "value must be a non-negative integer")
		return 0
	}
	return int(n)
}

func intField(object map[string]any, key, section string, ctx *diagnosticContext) int {
	value, exists := object[key]
	if !exists {
		return 0
	}
	number, ok := asInt64(value)
	if !ok {
		ctx.add(SeverityError, CodeInvalidType, joinPath(section, key), "value must be an integer")
		return 0
	}
	return int(number)
}

func integerField(object map[string]any, key string, fallback int64, section string, ctx *diagnosticContext) int64 {
	value, exists := object[key]
	if !exists {
		return fallback
	}
	number, ok := asInt64(value)
	if !ok {
		ctx.add(SeverityError, CodeInvalidType, joinPath(section, key), "value must be an integer")
		return fallback
	}
	return number
}

// Values returns the redacted resolved settings for the config API. Credential
// values, provider auth values, and secret headers are never included.
func (r *Resolved) Values() map[string]any {
	data, err := json.Marshal(r.Settings)
	if err != nil {
		return map[string]any{}
	}
	var values map[string]any
	if err := json.Unmarshal(data, &values); err != nil {
		return map[string]any{}
	}
	redactValues(values, nil)
	return values
}

// redactValues removes secret material and strengthens URL redaction. The
// path is the key chain to the current value, so provider and MCP header
// values can be redacted as a group even when their names are opaque.
func redactValues(value any, path []string) any {
	switch typed := value.(type) {
	case map[string]any:
		for key, entry := range typed {
			lower := strings.ToLower(key)
			child := append(append([]string(nil), path...), lower)
			underProviders := len(path) >= 1 && path[0] == "providers"
			underMCP := len(path) >= 1 && path[0] == "mcp"
			switch lower {
			case "headers":
				headers, ok := asMap(entry)
				if !ok {
					continue
				}
				for header := range headers {
					if underProviders || underMCP || isSecretKey(strings.ToLower(header)) {
						headers[header] = secret.Redacted
					}
				}
				continue
			case "env":
				if underMCP {
					env, ok := asMap(entry)
					if !ok {
						continue
					}
					for name := range env {
						env[name] = secret.Redacted
					}
					continue
				}
			case "proxy":
				if text, ok := asString(entry); ok {
					typed[key] = redactBaseURL(text)
					continue
				}
			case "url":
				if underMCP {
					if text, ok := asString(entry); ok {
						typed[key] = redactBaseURL(text)
						continue
					}
				}
			case "baseurl":
				if text, ok := asString(entry); ok {
					typed[key] = redactBaseURL(text)
					continue
				}
			}
			if isSecretKey(lower) {
				typed[key] = secret.Redacted
				continue
			}
			redactValues(entry, child)
		}
	case []any:
		for _, entry := range typed {
			redactValues(entry, path)
		}
	}
	return value
}

func isSecretKey(key string) bool {
	switch key {
	case "value", "token", "secret", "password", "apikey", "api_key", "authorization", "cookie":
		return true
	}
	return strings.Contains(key, "token") || strings.Contains(key, "secret") ||
		strings.Contains(key, "password") || strings.Contains(key, "api-key") ||
		strings.Contains(key, "apikey") || strings.Contains(key, "authorization") ||
		strings.Contains(key, "cookie")
}

func redactBaseURL(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	parsed.User = nil
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return parsed.String()
}
