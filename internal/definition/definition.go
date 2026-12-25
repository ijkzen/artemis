// Package definition loads the agent, command, and skill definitions a
// session may use.
//
// Definitions come from three places: the built-in agent profiles, the inline
// agents and commands of the merged configuration, and the files the config
// resolver discovered. Files are Markdown with YAML frontmatter or JSONC.
// Invalid definitions are dropped with a diagnostic; they never prevent a
// session from starting.
package definition

import (
	"context"
	"path/filepath"
	"sort"
	"strings"

	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/pathjail"
	"github.com/ijkzen/artemis/internal/permission"
)

// Agent modes. A primary agent runs a root session; a subagent profile may be
// selected for a child session; all covers both.
const (
	ModePrimary  = "primary"
	ModeSubagent = "subagent"
	ModeAll      = "all"
)

// Diagnostic codes. They are stable strings a client may branch on.
const (
	// CodeDefinitionInvalid reports a definition that could not be parsed or
	// failed validation. It is dropped.
	CodeDefinitionInvalid = "config_definition_invalid"
	// CodeDefinitionUnreadable reports a definition file that could not be
	// read. It is dropped.
	CodeDefinitionUnreadable = "config_definition_unreadable"
	// CodeSkillUnavailable reports a configured skill path or URL that could
	// not be loaded. It is dropped.
	CodeSkillUnavailable = "config_skill_unavailable"
)

// Agent is one resolved agent profile.
type Agent struct {
	ID          string
	Name        string
	Description string
	Model       string
	Mode        string
	// ThoughtLevel is the profile's default reasoning variant on Model. It is
	// paired with Model and never applied to another model; empty selects
	// Model's default variant. Ignored whenever Model is empty.
	ThoughtLevel string
	Prompt       string
	Hidden       bool
	Builtin      bool
	AllowSkills  bool
	// Tools is an explicit allowlist. Nil means every tool; an empty
	// non-nil slice means none.
	Tools []string
	// DenyTools removes tools regardless of the allowlist. "*" denies all.
	DenyTools []string
	// Rules are the agent-layer permission rules.
	Rules []permission.Rule
	Path  string
	// BaseDir is the directory a relative reference in the prompt resolves
	// against.
	BaseDir string
	Scope   config.Scope
}

// ModelReference folds the profile's model and thought level into one coupled
// catalog reference: `provider/model#thoughtLevel` when ThoughtLevel names a
// variant, or Model itself when ThoughtLevel is empty (preserving a `#variant`
// hand-written on Model). An empty Model yields "", so a thought level never
// applies without its model.
func (a Agent) ModelReference() string {
	model := strings.TrimSpace(a.Model)
	if model == "" {
		return ""
	}
	if thought := strings.TrimSpace(a.ThoughtLevel); thought != "" {
		base, _, _ := strings.Cut(model, "#")
		return base + "#" + thought
	}
	return model
}

// Command is one resolved command template.
type Command struct {
	ID          string
	Description string
	// ArgumentHint is the frontmatter hint shown after the ID in a picker.
	ArgumentHint string
	Agent        string
	Model        string
	Template     string
	Path         string
	BaseDir      string
	Scope        config.Scope
	Builtin      bool
}

// Skill is one resolved skill.
type Skill struct {
	ID          string
	Name        string
	Description string
	// Body is the skill's instructions. It is injected into the conversation
	// only when the skill activates, never into the system prefix.
	Body string
	// BaseDir anchors a relative path named by the body.
	BaseDir string
	// Paths are the supporting files in the skill directory, relative to
	// BaseDir. A flat Markdown skill has none.
	Paths []string
	Path  string
	Scope config.Scope
	// ReadOnly marks a skill read in place from a Claude or agents
	// compatibility directory.
	ReadOnly bool
}

// Set is the resolved definition catalog.
type Set struct {
	Agents      map[string]Agent
	Commands    map[string]Command
	Skills      map[string]Skill
	Diagnostics []config.Diagnostic
}

// Options configures Load.
type Options struct {
	// Home is the user home used to expand "~" in configured skill paths.
	Home string
	// Root is the workspace root that relative skill paths resolve against.
	Root string
	// Settings supplies inline agents and commands and the configured skill
	// paths.
	Settings config.Settings
	// Definitions are the definition files the config resolver discovered, in
	// precedence order.
	Definitions []config.Definition
	// Fetch reads a configured skill URL. Nil drops URL skills with a
	// diagnostic.
	Fetch func(ctx context.Context, url string) ([]byte, error)
}

// Load resolves the catalog. It never fails: a definition problem is a
// diagnostic and the definition is dropped.
func Load(ctx context.Context, opts Options) *Set {
	set := &Set{
		Agents:   map[string]Agent{},
		Commands: map[string]Command{},
		Skills:   map[string]Skill{},
	}
	for id, agent := range builtinAgents() {
		set.Agents[id] = agent
	}
	for _, def := range opts.Definitions {
		switch def.Kind {
		case config.DefinitionAgent:
			agent, diagnostics, failure := loadAgent(def)
			if failure != nil {
				set.addFailure("agents."+def.ID, def.Path, failure)
				continue
			}
			agent, constrained := constrainProjectAgent(def, agent, opts.Settings.Providers)
			set.Diagnostics = append(set.Diagnostics, diagnostics...)
			set.Diagnostics = append(set.Diagnostics, constrained...)
			set.Agents[def.ID] = mergeAgent(set.Agents[def.ID], agent)
		case config.DefinitionCommand:
			command, failure := loadCommand(def)
			if failure != nil {
				set.addFailure("commands."+def.ID, def.Path, failure)
				continue
			}
			command, constrained := constrainProjectCommand(def, command, opts.Settings.Providers)
			set.Diagnostics = append(set.Diagnostics, constrained...)
			set.Commands[def.ID] = command
		case config.DefinitionSkill:
			skill, failure := loadSkill(def)
			if failure != nil {
				set.addFailure("skills."+def.ID, def.Path, failure)
				continue
			}
			set.Skills[def.ID] = skill
		}
	}
	// Inline configuration agents and commands are the user's explicit layer;
	// they apply after the files that share their ID.
	for _, id := range sortedKeys(opts.Settings.Agents) {
		inline := AgentFromConfig(opts.Settings.Agents[id])
		base, builtin := set.Agents[id]
		if !builtin && (inline.Description == "" || inline.Prompt == "") {
			set.invalid("agents."+id, "config", "agent has no description or prompt")
			continue
		}
		set.Agents[id] = mergeAgent(base, inline)
	}
	for _, id := range sortedKeys(opts.Settings.Commands) {
		command := opts.Settings.Commands[id]
		if strings.TrimSpace(command.Template) == "" {
			set.invalid("commands."+id, "config", "command has no template")
			continue
		}
		set.Commands[id] = Command{
			ID: id, Description: command.Description, Agent: command.Agent,
			Model: command.Model, Template: command.Template, Scope: config.ScopeGlobal,
		}
	}
	// Built-in commands reserve their names: a user or plugin definition
	// with the same ID cannot replace them.
	for id, command := range builtinCommands() {
		set.Commands[id] = command
	}
	for _, item := range opts.Settings.Skills {
		set.loadConfiguredSkill(ctx, item, opts)
	}
	// A configured skill path has no ID until it is loaded, so disabled is
	// applied to the resolved catalog as well as to the config definitions.
	disabled := make(map[string]bool, len(opts.Settings.Disabled))
	for _, id := range opts.Settings.Disabled {
		disabled[id] = true
	}
	for id := range set.Skills {
		if !disabled[id] {
			continue
		}
		delete(set.Skills, id)
		set.Diagnostics = append(set.Diagnostics, config.Diagnostic{
			Severity: config.SeverityInfo,
			Code:     config.CodeDisabled,
			Path:     "skills." + id,
			Message:  "skill removed by disabled",
		})
	}
	return set
}

// invalid appends one error diagnostic for a dropped definition.
func (s *Set) invalid(path, source, message string) {
	s.Diagnostics = append(s.Diagnostics, config.Diagnostic{
		Severity: config.SeverityError,
		Code:     CodeDefinitionInvalid,
		Path:     path,
		Source:   source,
		Message:  message,
	})
}

func (s *Set) unavailable(path, source, message string) {
	s.Diagnostics = append(s.Diagnostics, config.Diagnostic{
		Severity: config.SeverityWarning,
		Code:     CodeSkillUnavailable,
		Path:     path,
		Source:   source,
		Message:  message,
	})
}

// addFailure appends the diagnostic for a dropped definition. An unreadable
// file is an error as well: the definition the user expected is not present.
func (s *Set) addFailure(path, source string, failure *defFailure) {
	s.Diagnostics = append(s.Diagnostics, config.Diagnostic{
		Severity: config.SeverityError,
		Code:     failure.code,
		Path:     path,
		Source:   source,
		Message:  failure.message,
	})
}

// AgentFromConfig converts one inline configuration agent.
func AgentFromConfig(agent config.Agent) Agent {
	return Agent{
		ID:           agent.ID,
		Description:  agent.Description,
		Model:        agent.Model,
		ThoughtLevel: agent.ThoughtLevel,
		Prompt:       agent.Prompt,
		Mode:         ModeAll,
		AllowSkills:  true,
	}
}

// mergeAgent applies override's non-zero fields over base. Rules, tools, and
// deny tools replace the base list when the override supplies one.
func mergeAgent(base, override Agent) Agent {
	if override.ID == "" {
		override.ID = base.ID
	}
	if base.ID == "" {
		return override
	}
	merged := base
	if override.Name != "" {
		merged.Name = override.Name
	}
	if override.Description != "" {
		merged.Description = override.Description
	}
	if override.Model != "" {
		merged.Model = override.Model
	}
	if override.ThoughtLevel != "" {
		merged.ThoughtLevel = override.ThoughtLevel
	}
	if override.Mode != "" && override.Mode != ModeAll {
		merged.Mode = override.Mode
	}
	if override.Prompt != "" {
		merged.Prompt = override.Prompt
	}
	if override.Hidden {
		merged.Hidden = true
	}
	if override.Tools != nil {
		merged.Tools = override.Tools
	}
	if override.DenyTools != nil {
		merged.DenyTools = override.DenyTools
	}
	if override.Rules != nil {
		merged.Rules = override.Rules
	}
	if override.AllowSkills {
		merged.AllowSkills = true
	}
	if override.Path != "" {
		merged.Path = override.Path
	}
	if override.BaseDir != "" {
		merged.BaseDir = override.BaseDir
	}
	if override.Scope != "" {
		merged.Scope = override.Scope
	}
	return merged
}

// builtinAgents returns the server's built-in profiles. Hidden maintenance
// agents have no tools and deny every action.
func builtinAgents() map[string]Agent {
	hiddenRules := []permission.Rule{{
		Action: permission.ActionAll, Resource: "*", Effect: permission.Deny, Layer: permission.LayerAgent,
	}}
	readOnlyRules := []permission.Rule{
		{Action: permission.ActionEdit, Resource: "*", Effect: permission.Deny, Layer: permission.LayerAgent},
		{Action: permission.ActionShell, Resource: "*", Effect: permission.Deny, Layer: permission.LayerAgent},
		{Action: permission.ActionAutomationCreate, Resource: "*", Effect: permission.Deny, Layer: permission.LayerAgent},
		{Action: permission.ActionAutomationUpdate, Resource: "*", Effect: permission.Deny, Layer: permission.LayerAgent},
		{Action: permission.ActionAutomationDelete, Resource: "*", Effect: permission.Deny, Layer: permission.LayerAgent},
	}
	for _, rule := range permission.ReadOnlyShellRules() {
		rule.Layer = permission.LayerAgent
		readOnlyRules = append(readOnlyRules, rule)
	}
	exploreRules := append([]permission.Rule(nil), readOnlyRules...)
	planRules := []permission.Rule{
		{Action: permission.ActionEdit, Resource: "*", Effect: permission.Deny, Layer: permission.LayerAgent},
		// The base layer allows shell like OpenCode V2; plan keeps an explicit
		// ask because its job is to inspect and propose, not to execute.
		{Action: permission.ActionShell, Resource: "*", Effect: permission.Ask, Layer: permission.LayerAgent},
		{Action: permission.ActionAutomationCreate, Resource: "*", Effect: permission.Deny, Layer: permission.LayerAgent},
		{Action: permission.ActionAutomationUpdate, Resource: "*", Effect: permission.Deny, Layer: permission.LayerAgent},
		{Action: permission.ActionAutomationDelete, Resource: "*", Effect: permission.Deny, Layer: permission.LayerAgent},
	}
	return map[string]Agent{
		"build": {
			ID:          "build",
			Name:        "Build",
			Description: "The default coding agent with every tool.",
			Mode:        ModePrimary,
			Builtin:     true,
			Scope:       config.ScopeGlobal,
			AllowSkills: true,
			Prompt:      "You are Artemis, a coding agent. Work in the session directory, inspect before changing, and explain what you did. Use the todo tool for multi-step work.",
		},
		"plan": {
			ID:          "plan",
			Name:        "Plan",
			Description: "Read-only planning: inspect the workspace and propose a plan.",
			Mode:        ModePrimary,
			Builtin:     true,
			Scope:       config.ScopeGlobal,
			AllowSkills: true,
			Rules:       planRules,
			Prompt:      "You are in plan mode. Inspect the workspace and propose a concrete, ordered plan. Do not modify files; ask before any command that changes state.",
		},
		"general": {
			ID:          "general",
			Name:        "General",
			Description: "A subagent with every tool except spawning another subagent.",
			Mode:        ModeSubagent,
			Builtin:     true,
			Scope:       config.ScopeGlobal,
			AllowSkills: true,
			DenyTools:   []string{"subagent"},
			Prompt:      "You are a focused subagent. Complete the task in the prompt using the available tools, then report the concrete result.",
		},
		"explore": {
			ID:          "explore",
			Name:        "Explore",
			Description: "A read-only subagent for searching and reading a workspace.",
			Mode:        ModeSubagent,
			Builtin:     true,
			Scope:       config.ScopeGlobal,
			AllowSkills: true,
			Rules:       exploreRules,
			Prompt:      "You are a read-only explore agent. Search and read the workspace, then report the files and facts that answer the task. Never modify a file.",
		},
		"compaction": {
			ID:        "compaction",
			Name:      "Compaction",
			Hidden:    true,
			Builtin:   true,
			Scope:     config.ScopeGlobal,
			Mode:      ModePrimary,
			Tools:     []string{},
			DenyTools: []string{"*"},
			Rules:     hiddenRules,
			Prompt:    "Summarize the conversation with the fixed headings. Return only the summary.",
		},
		"title": {
			ID:        "title",
			Name:      "Title",
			Hidden:    true,
			Builtin:   true,
			Scope:     config.ScopeGlobal,
			Mode:      ModePrimary,
			Tools:     []string{},
			DenyTools: []string{"*"},
			Rules:     hiddenRules,
			Prompt:    "Write a short session title. Return only the title.",
		},
		"summary": {
			ID:        "summary",
			Name:      "Summary",
			Hidden:    true,
			Builtin:   true,
			Scope:     config.ScopeGlobal,
			Mode:      ModePrimary,
			Tools:     []string{},
			DenyTools: []string{"*"},
			Rules:     hiddenRules,
			Prompt:    "Summarize the provided material faithfully. Return only the summary.",
		},
	}
}

// loadConfiguredSkill resolves one configured skill path, glob, or URL.
func (s *Set) loadConfiguredSkill(ctx context.Context, item string, opts Options) {
	item = strings.TrimSpace(item)
	if item == "" {
		return
	}
	if strings.Contains(item, "://") {
		s.loadSkillURL(ctx, item, opts)
		return
	}
	pattern := item
	if strings.HasPrefix(pattern, "~") {
		pattern = filepath.Join(opts.Home, strings.TrimPrefix(pattern, "~"))
	} else if !filepath.IsAbs(pattern) {
		pattern = filepath.Join(opts.Root, pattern)
	}
	matches, err := filepath.Glob(pattern)
	if err != nil {
		s.unavailable("skills", item, "skill path is not a valid glob")
		return
	}
	if len(matches) == 0 {
		s.unavailable("skills", item, "skill path matched nothing")
		return
	}
	for _, match := range matches {
		target, err := pathjail.Document(match)
		if err != nil {
			s.unavailable("skills", match, "skill path could not be read")
			continue
		}
		// The lexical check catches a sensitive name as written; the canonical
		// check catches a symlink that resolves into one.
		if permission.SensitivePath(match) || permission.SensitivePath(target.Canonical) {
			s.unavailable("skills", match, "skill path names a sensitive file")
			continue
		}
		if !target.Exists {
			s.unavailable("skills", match, "skill path could not be read")
			continue
		}
		if target.IsDir {
			skillFile := filepath.Join(match, "SKILL.md")
			fileTarget, err := pathjail.Document(skillFile)
			if err != nil || !fileTarget.Exists || fileTarget.IsDir {
				s.unavailable("skills", match, "skill directory has no SKILL.md")
				continue
			}
			skill, failure := loadSkill(config.Definition{
				ID: filepath.Base(match), Kind: config.DefinitionSkill, Path: skillFile,
				Scope: config.ScopeProject,
			})
			if failure != nil {
				s.addFailure("skills."+filepath.Base(match), skillFile, failure)
				continue
			}
			s.Skills[skill.ID] = skill
			continue
		}
		if !strings.EqualFold(filepath.Ext(match), ".md") {
			continue
		}
		id := strings.TrimSuffix(filepath.Base(match), filepath.Ext(match))
		skill, failure := loadSkill(config.Definition{
			ID: id, Kind: config.DefinitionSkill, Path: match, Scope: config.ScopeProject,
		})
		if failure != nil {
			s.addFailure("skills."+id, match, failure)
			continue
		}
		s.Skills[skill.ID] = skill
	}
}

// loadSkillURL fetches one flat Markdown skill from a configured URL.
func (s *Set) loadSkillURL(ctx context.Context, rawURL string, opts Options) {
	if opts.Fetch == nil {
		s.unavailable("skills", rawURL, "URL skills are unavailable")
		return
	}
	data, err := opts.Fetch(ctx, rawURL)
	if err != nil {
		s.unavailable("skills", rawURL, "skill URL could not be fetched")
		return
	}
	id := urlBaseID(rawURL)
	skill, ok := parseSkill(id, rawURL, "", data)
	if !ok {
		s.invalid("skills."+id, rawURL, "skill definition is invalid")
		return
	}
	skill.Scope = config.ScopeProject
	s.Skills[id] = skill
}

// urlBaseID derives a skill ID from the last path segment of a URL.
func urlBaseID(rawURL string) string {
	trimmed := rawURL
	if index := strings.IndexByte(trimmed, '?'); index >= 0 {
		trimmed = trimmed[:index]
	}
	if index := strings.IndexByte(trimmed, '#'); index >= 0 {
		trimmed = trimmed[:index]
	}
	base := trimmed[strings.LastIndexByte(trimmed, '/')+1:]
	base = strings.TrimSuffix(base, filepath.Ext(base))
	if base == "" {
		return "skill"
	}
	return base
}

func sortedKeys[Value any](values map[string]Value) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
