package clientcore

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"

	"github.com/ijkzen/artemis/internal/clientkit"
)

// MCPFormState is the declaration form both shells edit: env and headers
// hold optional JSON objects of strings. ProtocolVersion empty negotiates,
// "legacy" pins the older era, "2026-07-28" pins v2. Isolation asks for a
// workspace-shared process. Enabled carries a JSON draft's explicit switch.
type MCPFormState struct {
	Name            string
	Kind            string
	Command         string
	Args            string
	URL             string
	Timeout         string
	Env             string
	Headers         string
	ProtocolVersion string
	Isolation       bool
	Enabled         bool
	Tried           bool
}

var mcpNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

func MCPNameValid(name string) bool {
	return mcpNamePattern.MatchString(strings.TrimSpace(name))
}

// MCPFormValid reports whether the form draft may leave the form.
func MCPFormValid(f MCPFormState) bool {
	if !MCPNameValid(f.Name) {
		return false
	}
	if f.Kind == "stdio" {
		if strings.TrimSpace(f.Command) == "" {
			return false
		}
	} else if strings.TrimSpace(f.URL) == "" {
		return false
	}
	_, envOK := MCPStringMap(f.Env)
	_, headerOK := MCPStringMap(f.Headers)
	return envOK && headerOK
}

// MCPStringMap parses one optional JSON object of string values. Empty text
// means unset; anything else must be an object whose values are strings.
func MCPStringMap(text string) (map[string]string, bool) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil, true
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return nil, false
	}
	out := make(map[string]string, len(parsed))
	for key, value := range parsed {
		text, ok := value.(string)
		if !ok {
			return nil, false
		}
		out[key] = text
	}
	return out, true
}

// MCPInputOf renders the form as the declaration the API writes.
func MCPInputOf(f MCPFormState) clientkit.MCPServerInput {
	input := clientkit.MCPServerInput{
		Name:            strings.TrimSpace(f.Name),
		Kind:            f.Kind,
		ProtocolVersion: f.ProtocolVersion,
	}
	if f.Isolation {
		input.Isolation = "workspace"
	}
	if f.Kind == "stdio" {
		input.Command = append([]string{strings.TrimSpace(f.Command)}, strings.Fields(f.Args)...)
	} else {
		input.URL = strings.TrimSpace(f.URL)
	}
	if ms, err := strconv.ParseInt(strings.TrimSpace(f.Timeout), 10, 64); err == nil && ms > 0 {
		input.TimeoutMs = ms
	}
	if env, ok := MCPStringMap(f.Env); ok {
		input.Env = env
	}
	if headers, ok := MCPStringMap(f.Headers); ok {
		input.Headers = headers
	}
	return input
}

// MCPFormToJSON renders the form as the paste-format draft the reference's
// form mode serializes to.
func MCPFormToJSON(f MCPFormState) string {
	name := strings.TrimSpace(f.Name)
	if name == "" {
		name = "my-mcp-server"
	}
	config := map[string]any{"type": f.Kind}
	if f.Kind == "stdio" {
		config["command"] = strings.TrimSpace(f.Command)
		if args := strings.Fields(f.Args); len(args) > 0 {
			config["args"] = args
		}
	} else {
		config["url"] = strings.TrimSpace(f.URL)
	}
	if env, ok := MCPStringMap(f.Env); ok && len(env) > 0 {
		config["env"] = env
	}
	if headers, ok := MCPStringMap(f.Headers); ok && len(headers) > 0 {
		config["headers"] = headers
	}
	if ms, err := strconv.ParseInt(strings.TrimSpace(f.Timeout), 10, 64); err == nil && ms > 0 {
		config["timeoutMs"] = ms
	}
	if f.ProtocolVersion != "" {
		config["protocolVersion"] = f.ProtocolVersion
	}
	if f.Isolation {
		config["isolation"] = "workspace"
	}
	if !f.Enabled {
		config["enabled"] = false
	}
	data, err := json.MarshalIndent(map[string]any{name: config}, "", "  ")
	if err != nil {
		return "{}"
	}
	return string(data)
}

// MCPJSONToForm parses a JSON draft into the form. It accepts the three
// shapes the reference does — an mcpServers wrapper, a single-server map,
// and a bare configuration — and refuses a draft it cannot write back.
func MCPJSONToForm(text string) (MCPFormState, string, map[string]any) {
	form := MCPFormState{Kind: "stdio"}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return form, "settings.mcp.form.jsonParseError", nil
	}
	var root map[string]any
	if err := json.Unmarshal([]byte(trimmed), &root); err != nil {
		return form, "settings.mcp.form.jsonParseError", nil
	}
	if wrapped, has := root["mcpServers"]; has {
		servers, ok := wrapped.(map[string]any)
		if !ok || len(root) > 1 || len(servers) != 1 {
			return form, "settings.mcp.form.jsonMultipleServers", nil
		}
		for name, config := range servers {
			return mcpConfigToForm(name, config)
		}
	}
	configKeys := 0
	for _, key := range []string{"type", "url", "command", "args", "env", "headers", "timeoutMs",
		"enabled", "protocolVersion", "isolation"} {
		if _, has := root[key]; has {
			configKeys++
		}
	}
	if configKeys == 0 && len(root) == 1 {
		for name, config := range root {
			if _, ok := config.(map[string]any); ok {
				return mcpConfigToForm(name, config)
			}
		}
	}
	if configKeys == 0 {
		return form, "settings.mcp.form.jsonMultipleServers", nil
	}
	return mcpConfigToForm("", root)
}

func mcpConfigToForm(name string, raw any) (MCPFormState, string, map[string]any) {
	form := MCPFormState{Kind: "stdio", Enabled: true}
	config, ok := raw.(map[string]any)
	if !ok {
		return form, "settings.mcp.form.jsonInvalidServerConfig", nil
	}
	allowed := map[string]bool{
		"type": true, "url": true, "command": true, "args": true,
		"env": true, "headers": true, "timeoutMs": true, "enabled": true,
		"protocolVersion": true, "isolation": true,
	}
	for key := range config {
		if !allowed[key] {
			return form, "settings.mcp.form.jsonUnsupportedKey", map[string]any{"key": key}
		}
	}
	if name == "" {
		if text, _ := config["name"].(string); strings.TrimSpace(text) != "" {
			name = text
		}
	}
	form.Name = strings.TrimSpace(name)
	if form.Name == "" {
		return form, "settings.mcp.form.jsonMissingServerName", nil
	}
	switch kind, _ := config["type"].(string); kind {
	case "stdio":
		form.Kind = "stdio"
	case "http":
		form.Kind = "http"
	case "", "sse":
		if kind == "sse" {
			return form, "settings.mcp.form.jsonUnsupportedType", nil
		}
		if _, hasCommand := config["command"]; hasCommand {
			form.Kind = "stdio"
		} else {
			form.Kind = "http"
		}
	default:
		return form, "settings.mcp.form.jsonUnsupportedType", nil
	}
	if command, ok := config["command"].(string); ok {
		form.Command = command
	}
	if args := config["args"]; args != nil {
		list, ok := args.([]any)
		if !ok {
			return form, "settings.mcp.form.jsonInvalidServerConfig", nil
		}
		var texts []string
		for _, item := range list {
			text, ok := item.(string)
			if !ok {
				return form, "settings.mcp.form.jsonInvalidServerConfig", nil
			}
			texts = append(texts, text)
		}
		form.Args = strings.Join(texts, " ")
	}
	if url, ok := config["url"].(string); ok {
		form.URL = url
	}
	if env, ok := config["env"].(map[string]any); ok {
		form.Env = mcpMapJSON(env)
	}
	if headers, ok := config["headers"].(map[string]any); ok {
		form.Headers = mcpMapJSON(headers)
	}
	if ms, ok := config["timeoutMs"].(float64); ok && ms > 0 {
		form.Timeout = strconv.FormatInt(int64(ms), 10)
	}
	if version, ok := config["protocolVersion"].(string); ok {
		switch version {
		case "legacy", "2026-07-28":
			form.ProtocolVersion = version
		}
	}
	if isolation, ok := config["isolation"].(string); ok {
		form.Isolation = isolation == "workspace"
	}
	if enabled, ok := config["enabled"].(bool); ok {
		form.Enabled = enabled
	}
	return form, "", nil
}

func mcpMapJSON(values map[string]any) string {
	out := make(map[string]string, len(values))
	for key, value := range values {
		if text, ok := value.(string); ok {
			out[key] = text
		}
	}
	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return ""
	}
	return string(data)
}
