package definition

import (
	"path/filepath"
	"sort"
	"strings"

	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/permission"
)

// ValidateDefinition applies the loader's acceptance rules to one definition
// file's contents without loading a catalog: the agent/command parse rules and,
// for a project-sourced file, the tighten-only constraints (ADR-0002). The
// OpenCode import uses it because it cannot import this package; the caller
// has already applied the path and sensitive-file rules when it read the data.
// It reports whether the file loads and the diagnostics the loader would
// record for it.
func ValidateDefinition(def config.Definition, data []byte, providers map[string]config.Provider) (bool, []config.Diagnostic) {
	var (
		ok          bool
		constrained []config.Diagnostic
	)
	switch def.Kind {
	case config.DefinitionAgent:
		var (
			agent       Agent
			diagnostics []config.Diagnostic
		)
		if isJSONCDefinition(def.Path) {
			agent, diagnostics, ok = parseJSONAgent(def, data)
		} else {
			agent, diagnostics, ok = parseMarkdownAgent(def, data)
		}
		if !ok {
			return false, []config.Diagnostic{{
				Severity: config.SeverityError,
				Code:     CodeDefinitionInvalid,
				Path:     "agents." + def.ID,
				Source:   def.Path,
				Message:  "agent definition is invalid",
			}}
		}
		_, constrained = constrainProjectAgent(def, agent, providers)
		return true, append(diagnostics, constrained...)
	case config.DefinitionCommand:
		var command Command
		if isJSONCDefinition(def.Path) {
			tree, err := config.ParseDocument(data)
			if err != nil {
				return false, []config.Diagnostic{{
					Severity: config.SeverityError,
					Code:     CodeDefinitionInvalid,
					Path:     "commands." + def.ID,
					Source:   def.Path,
					Message:  "command definition is not valid JSONC",
				}}
			}
			command.Description = strings.TrimSpace(scalarString(tree["description"]))
			command.Agent = strings.TrimSpace(scalarString(tree["agent"]))
			command.Model = strings.TrimSpace(scalarString(tree["model"]))
			command.Template = scalarString(tree["template"])
		} else {
			meta, body, err := splitFrontmatter(data)
			if err != nil {
				return false, []config.Diagnostic{{
					Severity: config.SeverityError,
					Code:     CodeDefinitionInvalid,
					Path:     "commands." + def.ID,
					Source:   def.Path,
					Message:  "command frontmatter is invalid",
				}}
			}
			command.Description = strings.TrimSpace(scalarString(meta["description"]))
			command.Agent = strings.TrimSpace(scalarString(meta["agent"]))
			command.Model = strings.TrimSpace(scalarString(meta["model"]))
			command.Template = body
		}
		command.ID, command.Path, command.Scope = def.ID, def.Path, def.Scope
		command.Template = strings.TrimSpace(command.Template)
		if command.Template == "" {
			return false, []config.Diagnostic{{
				Severity: config.SeverityError,
				Code:     CodeDefinitionInvalid,
				Path:     "commands." + def.ID,
				Source:   def.Path,
				Message:  "command has no template",
			}}
		}
		command, constrained = constrainProjectCommand(def, command, providers)
		return true, constrained
	default:
		return false, []config.Diagnostic{{
			Severity: config.SeverityError,
			Code:     CodeDefinitionInvalid,
			Path:     string(def.Kind) + "." + def.ID,
			Source:   def.Path,
			Message:  "unsupported definition kind",
		}}
	}
}

// defFailure explains why one definition was dropped.
type defFailure struct {
	code    string
	message string
}

func unreadable(message string) *defFailure {
	return &defFailure{code: CodeDefinitionUnreadable, message: message}
}

func invalid(message string) *defFailure {
	return &defFailure{code: CodeDefinitionInvalid, message: message}
}

// loadAgent reads one agent definition file. Diagnostics returned alongside
// a loaded agent are non-fatal: the profile still loads.
func loadAgent(def config.Definition) (Agent, []config.Diagnostic, *defFailure) {
	data, sensitive, err := readDefinition(def.Path)
	if sensitive {
		return Agent{}, nil, unreadable("agent definition resolves to a sensitive file")
	}
	if err != nil {
		return Agent{}, nil, unreadable("agent definition could not be read")
	}
	var (
		agent       Agent
		diagnostics []config.Diagnostic
		ok          bool
	)
	if isJSONCDefinition(def.Path) {
		agent, diagnostics, ok = parseJSONAgent(def, data)
	} else {
		agent, diagnostics, ok = parseMarkdownAgent(def, data)
	}
	if !ok {
		return Agent{}, nil, invalid("agent definition is invalid")
	}
	return agent, diagnostics, nil
}

// isJSONCDefinition reports whether a definition path uses the JSONC form.
func isJSONCDefinition(path string) bool {
	extension := strings.ToLower(filepath.Ext(path))
	return extension == ".json" || extension == ".jsonc"
}

// parseMarkdownAgent parses an agent whose prompt is the document body.
func parseMarkdownAgent(def config.Definition, data []byte) (Agent, []config.Diagnostic, bool) {
	meta, body, err := splitFrontmatter(data)
	if err != nil {
		return Agent{}, nil, false
	}
	return buildAgent(def, meta, body, filepath.Dir(def.Path))
}

// parseJSONAgent parses an agent whose prompt is the "prompt" field.
func parseJSONAgent(def config.Definition, data []byte) (Agent, []config.Diagnostic, bool) {
	tree, err := config.ParseDocument(data)
	if err != nil {
		return Agent{}, nil, false
	}
	prompt := scalarString(tree["prompt"])
	delete(tree, "prompt")
	return buildAgent(def, tree, prompt, filepath.Dir(def.Path))
}

// buildAgent validates the shared agent fields. Legacy steps is ignored with
// a warning diagnostic rather than rejecting the profile.
func buildAgent(def config.Definition, meta map[string]any, prompt, baseDir string) (Agent, []config.Diagnostic, bool) {
	agent := Agent{
		ID:           def.ID,
		Name:         scalarString(meta["name"]),
		Description:  strings.TrimSpace(scalarString(meta["description"])),
		Model:        strings.TrimSpace(scalarString(meta["model"])),
		Mode:         strings.ToLower(strings.TrimSpace(scalarString(meta["mode"]))),
		ThoughtLevel: strings.TrimSpace(scalarString(meta["thoughtLevel"])),
		Prompt:       strings.TrimSpace(prompt),
		Path:         def.Path,
		BaseDir:      baseDir,
		Scope:        def.Scope,
	}
	if agent.Name == "" {
		agent.Name = def.ID
	}
	if agent.Description == "" || agent.Prompt == "" {
		return Agent{}, nil, false
	}
	if agent.Mode == "" {
		agent.Mode = ModeAll
	}
	switch agent.Mode {
	case ModePrimary, ModeSubagent, ModeAll:
	default:
		return Agent{}, nil, false
	}
	var diagnostics []config.Diagnostic
	if _, exists := meta["steps"]; exists {
		diagnostics = append(diagnostics, config.Diagnostic{
			Severity: config.SeverityWarning,
			Code:     config.CodeUnknownKey,
			Path:     "agents." + def.ID + ".steps",
			Source:   def.Path,
			Message:  "legacy agent key steps is not supported and is ignored",
		})
	}
	if value, ok := scalarBool(meta["hidden"]); ok {
		agent.Hidden = value
	}
	tools, denyTools, ok := parseTools(meta["tools"])
	if !ok {
		return Agent{}, nil, false
	}
	agent.Tools, agent.DenyTools = tools, denyTools
	rules, ok := parseAgentRules(meta)
	if !ok {
		return Agent{}, nil, false
	}
	agent.Rules = rules
	agent.AllowSkills = !agent.Hidden && !containsString(agent.DenyTools, "*")
	return agent, diagnostics, true
}

// parseTools reads either an allowlist of tool names or a map of tool names to
// enabled flags. A false flag denies the tool; a true flag narrows the
// allowlist to the named tools.
func parseTools(value any) (tools, denyTools []string, ok bool) {
	if value == nil {
		return nil, nil, true
	}
	if list, isList := stringList(value); isList {
		return list, nil, true
	}
	object, isObject := objectMap(value)
	if !isObject {
		return nil, nil, false
	}
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		enabled, isBool := scalarBool(object[key])
		if !isBool {
			return nil, nil, false
		}
		if enabled {
			tools = append(tools, key)
		} else {
			denyTools = append(denyTools, key)
		}
	}
	return tools, denyTools, true
}

// parseAgentRules reads the permission and tools-effect sections of a custom
// agent into agent-layer rules.
func parseAgentRules(meta map[string]any) ([]permission.Rule, bool) {
	for _, key := range []string{"permission", "permissions"} {
		value, exists := meta[key]
		if !exists {
			continue
		}
		object, ok := objectMap(value)
		if !ok {
			return nil, false
		}
		actions := make([]string, 0, len(object))
		for action := range object {
			actions = append(actions, action)
		}
		sort.Strings(actions)
		var rules []permission.Rule
		for _, action := range actions {
			normalized, ok := normalizeAction(action)
			if !ok {
				return nil, false
			}
			effects, ok := parseEffects(object[action])
			if !ok {
				return nil, false
			}
			for _, entry := range effects {
				rules = append(rules, permission.Rule{
					Action: normalized, Resource: entry.resource, Effect: entry.effect,
					Layer: permission.LayerAgent,
				})
			}
		}
		return rules, true
	}
	return nil, true
}

type ruleEntry struct {
	resource string
	effect   permission.Effect
}

// parseEffects reads "deny" or an object of pattern-to-effect entries.
func parseEffects(value any) ([]ruleEntry, bool) {
	if text := scalarString(value); text != "" {
		effect, ok := parseEffect(text)
		if !ok {
			return nil, false
		}
		return []ruleEntry{{resource: "*", effect: effect}}, true
	}
	object, ok := objectMap(value)
	if !ok {
		return nil, false
	}
	patterns := make([]string, 0, len(object))
	for pattern := range object {
		patterns = append(patterns, pattern)
	}
	sort.Strings(patterns)
	out := make([]ruleEntry, 0, len(patterns))
	for _, pattern := range patterns {
		effect, ok := parseEffect(scalarString(object[pattern]))
		if !ok {
			return nil, false
		}
		out = append(out, ruleEntry{resource: pattern, effect: effect})
	}
	return out, true
}

func parseEffect(text string) (permission.Effect, bool) {
	switch strings.ToLower(strings.TrimSpace(text)) {
	case string(permission.Allow):
		return permission.Allow, true
	case string(permission.Ask):
		return permission.Ask, true
	case string(permission.Deny):
		return permission.Deny, true
	default:
		return "", false
	}
}

// normalizeAction maps the OpenCode-era action names onto the Artemis set.
func normalizeAction(action string) (string, bool) {
	action = strings.ToLower(strings.TrimSpace(action))
	switch action {
	case "write", "patch":
		return permission.ActionEdit, true
	case "bash":
		return permission.ActionShell, true
	case "task":
		return permission.ActionSubagent, true
	case "":
		return "", false
	case permission.ActionAll, permission.ActionRead, permission.ActionEdit,
		permission.ActionShell, permission.ActionExternalDirectory, permission.ActionSubagent,
		permission.ActionSkill, permission.ActionQuestion, permission.ActionTodo:
		return action, true
	default:
		// An MCP tool name or a custom action is a valid permission action.
		return action, true
	}
}

// constrainProjectAgent drops what a project-sourced agent definition file
// may not carry (ADR-0002): `allow` effects in its permission rules and a
// model reference to a remote or credentialed provider. Both are dropped with
// a diagnostic, and the agent otherwise loads. Dropping every rule leaves
// Rules nil, so a merge over a built-in profile keeps the built-in layer.
func constrainProjectAgent(def config.Definition, agent Agent, providers map[string]config.Provider) (Agent, []config.Diagnostic) {
	if def.Scope != config.ScopeProject {
		return agent, nil
	}
	var diagnostics []config.Diagnostic
	if rules, dropped := dropProjectAllows(agent.Rules); dropped {
		agent.Rules = rules
		diagnostics = append(diagnostics, config.Diagnostic{
			Severity: config.SeverityError,
			Code:     config.CodeScopeViolation,
			Path:     "agents." + def.ID,
			Source:   def.Path,
			Message:  "project agent allow entries are dropped; a project may only ask or deny",
		})
	}
	if agent.Model != "" && !config.ProjectModelAllowed(agent.Model, providers) {
		agent.Model = ""
		diagnostics = append(diagnostics, config.Diagnostic{
			Severity: config.SeverityError,
			Code:     config.CodeRemoteProvider,
			Path:     "agents." + def.ID,
			Source:   def.Path,
			Message:  "project agent definition cannot select a remote or credentialed provider",
		})
	}
	return agent, diagnostics
}

// dropProjectAllows removes `allow` effects from an agent's permission rules
// and reports whether any were dropped.
func dropProjectAllows(rules []permission.Rule) ([]permission.Rule, bool) {
	kept := make([]permission.Rule, 0, len(rules))
	dropped := false
	for _, rule := range rules {
		if rule.Effect == permission.Allow {
			dropped = true
			continue
		}
		kept = append(kept, rule)
	}
	if len(kept) == 0 {
		return nil, dropped
	}
	return kept, dropped
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
