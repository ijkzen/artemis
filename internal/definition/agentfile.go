// Agent definition files: the naming rules, the renderer, and the atomic
// writes behind the settings pages' user-agent CRUD. The renderer writes the
// same document shape the loader reads — YAML frontmatter plus a body that is
// the prompt — so a file the page saves parses back into the profile it
// edited, and supported fields the page does not edit survive a save.

package definition

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/permission"
)

// Agent file naming. The lowercased name is both the file name and the
// runtime ID, so "My-Agent" and "my-agent" are one profile.
var agentNamePattern = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

// The bounds a user agent's name must fit.
const (
	AgentNameMinLength = 3
	AgentNameMaxLength = 50
)

// Agent file write failures.
var (
	// ErrAgentFileExists reports a create that would overwrite a definition
	// file.
	ErrAgentFileExists = errors.New("definition: agent file already exists")
	// ErrAgentFileNotFound reports a write that names no definition file.
	ErrAgentFileNotFound = errors.New("definition: agent file not found")
	// ErrAgentNameReserved reports a name a built-in profile already owns.
	ErrAgentNameReserved = errors.New("definition: agent name is reserved")
)

// AgentFileName maps a user agent's name to its definition file name.
func AgentFileName(name string) string {
	return strings.ToLower(strings.TrimSpace(name)) + ".md"
}

// CheckAgentName validates a user agent's name. A name is reserved when it
// matches a built-in profile's ID case-insensitively: the file name lowercases
// the name, so the runtime ID would collide with the built-in's. A reserved
// name fails with ErrAgentNameReserved.
func CheckAgentName(name string) error {
	trimmed := strings.TrimSpace(name)
	length := utf8.RuneCountInString(trimmed)
	if length < AgentNameMinLength || length > AgentNameMaxLength {
		return fmt.Errorf("an agent name must be %d to %d characters", AgentNameMinLength, AgentNameMaxLength)
	}
	if !agentNamePattern.MatchString(trimmed) {
		return errors.New("an agent name may only contain letters, digits, and hyphens")
	}
	if IsReservedAgentName(trimmed) {
		return fmt.Errorf("%w: %q is a built-in agent", ErrAgentNameReserved, trimmed)
	}
	return nil
}

// IsReservedAgentName reports whether a name matches a built-in profile's ID
// case-insensitively.
func IsReservedAgentName(name string) bool {
	for id := range builtinAgents() {
		if strings.EqualFold(strings.TrimSpace(name), id) {
			return true
		}
	}
	return false
}

// IsBuiltinAgentID reports whether the ID is exactly a built-in profile's ID.
// Overrides key the profile by its exact ID: a different spelling would be a
// separate inline entry, not the built-in's.
func IsBuiltinAgentID(id string) bool {
	_, ok := builtinAgents()[id]
	return ok
}

// LoadAgent reads one agent definition file for the settings pages. The error
// carries the loader's rejection reason.
func LoadAgent(def config.Definition) (Agent, error) {
	agent, _, failure := loadAgent(def)
	if failure != nil {
		return Agent{}, errors.New(failure.message)
	}
	return agent, nil
}

// LoadAgents resolves only the agent profiles: the built-in profiles, then the
// discovered files merged by ID, then the inline configuration agents. It
// skips the command and skill loading a full Load performs, so a settings
// page's listing never triggers a configured skill's fetch.
func LoadAgents(opts Options) *Set {
	set := &Set{Agents: map[string]Agent{}}
	for id, agent := range builtinAgentsWithHome(opts.Home) {
		set.Agents[id] = agent
	}
	for _, def := range opts.Definitions {
		if def.Kind != config.DefinitionAgent {
			continue
		}
		agent, diagnostics, failure := loadAgent(def)
		if failure != nil {
			set.addFailure("agents."+def.ID, def.Path, failure)
			continue
		}
		agent, constrained := constrainProjectAgent(def, agent, opts.Settings.Providers)
		set.Diagnostics = append(set.Diagnostics, diagnostics...)
		set.Diagnostics = append(set.Diagnostics, constrained...)
		set.Agents[def.ID] = mergeAgent(set.Agents[def.ID], agent)
	}
	// Inline configuration agents are the user's explicit layer; they apply
	// after the files that share their ID.
	for _, id := range sortedKeys(opts.Settings.Agents) {
		inline := AgentFromConfig(opts.Settings.Agents[id])
		base, builtin := set.Agents[id]
		if !builtin && (inline.Description == "" || inline.Prompt == "") {
			set.invalid("agents."+id, "config", "agent has no description or prompt")
			continue
		}
		set.Agents[id] = mergeAgent(base, inline)
	}
	return set
}

// AgentFileSpec is one agent definition file's content, editable or carried
// over from the file a save rewrites.
type AgentFileSpec struct {
	Name        string
	Description string
	Model       string
	Mode        string
	// ThoughtLevel is the profile's default reasoning effort. Empty follows
	// the session's own choice.
	ThoughtLevel string
	// Tools is the allowlist. Nil means every tool; an empty non-nil slice
	// means none.
	Tools     []string
	DenyTools []string
	Hidden    bool
	Rules     []permission.Rule
	Prompt    string
}

// RenderAgentMarkdown renders one agent definition file: YAML frontmatter for
// the structured fields and the prompt as the body. It renders every field the
// loader reads, in a fixed order, so a saved file is stable under a save.
func RenderAgentMarkdown(spec AgentFileSpec) (string, error) {
	name := strings.TrimSpace(spec.Name)
	description := strings.TrimSpace(spec.Description)
	prompt := strings.TrimSpace(spec.Prompt)
	if name == "" {
		return "", errors.New("an agent needs a name")
	}
	if description == "" {
		return "", errors.New("an agent needs a description")
	}
	if prompt == "" {
		return "", errors.New("an agent needs a prompt")
	}
	mode := strings.ToLower(strings.TrimSpace(spec.Mode))
	if mode == "" {
		mode = ModeAll
	}
	switch mode {
	case ModePrimary, ModeSubagent, ModeAll:
	default:
		return "", fmt.Errorf("agent mode %q is not primary, subagent, or all", spec.Mode)
	}

	lines := []string{
		"---",
		"name: " + yamlScalar(name),
		"description: " + yamlScalar(description),
	}
	if model := strings.TrimSpace(spec.Model); model != "" {
		lines = append(lines, "model: "+yamlScalar(model))
	}
	if thought := strings.TrimSpace(spec.ThoughtLevel); thought != "" {
		lines = append(lines, "thoughtLevel: "+yamlScalar(thought))
	}
	if mode != ModeAll {
		lines = append(lines, "mode: "+yamlScalar(mode))
	}
	if spec.Hidden {
		lines = append(lines, "hidden: true")
	}
	if spec.Tools != nil || len(spec.DenyTools) > 0 {
		lines = append(lines, renderTools(spec.Tools, spec.DenyTools)...)
	}
	if len(spec.Rules) > 0 {
		lines = append(lines, renderRules(spec.Rules)...)
	}
	lines = append(lines, "---", "", prompt, "")
	return strings.Join(lines, "\n"), nil
}

// renderTools writes the tools section: a list when only the allowlist is
// set, and a name-to-flag map when a deny entry exists, because the map form
// is the only one that carries both.
func renderTools(allow, deny []string) []string {
	if len(deny) == 0 {
		if allow == nil {
			return nil
		}
		if len(allow) == 0 {
			return []string{"tools: []"}
		}
		sorted := append([]string(nil), allow...)
		sort.Strings(sorted)
		lines := []string{"tools:"}
		for _, tool := range sorted {
			lines = append(lines, "  - "+yamlScalar(tool))
		}
		return lines
	}
	flags := map[string]bool{}
	for _, tool := range allow {
		flags[tool] = true
	}
	for _, tool := range deny {
		// A tool in both lists is denied by the loader; the map form says so
		// directly.
		flags[tool] = false
	}
	names := make([]string, 0, len(flags))
	for tool := range flags {
		names = append(names, tool)
	}
	sort.Strings(names)
	lines := []string{"tools:"}
	for _, tool := range names {
		lines = append(lines, "  "+yamlScalar(tool)+": "+boolScalar(flags[tool]))
	}
	return lines
}

// renderRules writes the permission section: one action per line, a bare
// effect when the rule covers every resource, and a pattern map otherwise.
// The action names are the loader's normalized set; a file written with an
// alias such as `write` is saved back as `edit`, the same rule.
func renderRules(rules []permission.Rule) []string {
	byAction := map[string][]permission.Rule{}
	for _, rule := range rules {
		byAction[rule.Action] = append(byAction[rule.Action], rule)
	}
	actions := make([]string, 0, len(byAction))
	for action := range byAction {
		actions = append(actions, action)
	}
	sort.Strings(actions)
	lines := []string{"permission:"}
	for _, action := range actions {
		entries := append([]permission.Rule(nil), byAction[action]...)
		sort.Slice(entries, func(i, j int) bool { return entries[i].Resource < entries[j].Resource })
		if len(entries) == 1 && entries[0].Resource == "*" {
			lines = append(lines, "  "+yamlScalar(action)+": "+yamlScalar(string(entries[0].Effect)))
			continue
		}
		lines = append(lines, "  "+yamlScalar(action)+":")
		for _, entry := range entries {
			lines = append(lines, "    "+yamlScalar(entry.Resource)+": "+yamlScalar(string(entry.Effect)))
		}
	}
	return lines
}

// yamlScalar renders one scalar as YAML: plain when safe, double-quoted
// otherwise, so the frontmatter parses back through the same parser the
// loader uses.
func yamlScalar(value string) string {
	if isSafePlainYamlScalar(value) {
		return value
	}
	return `"` + escapeYamlString(value) + `"`
}

// escapeYamlString renders a double-quoted YAML scalar's body. Newlines and
// tabs become escapes, so one quoted line never spans several.
func escapeYamlString(value string) string {
	return strings.NewReplacer(
		`\`, `\\`,
		`"`, `\"`,
		"\n", `\n`,
		"\r", `\r`,
		"\t", `\t`,
	).Replace(value)
}

// isSafePlainYamlScalar reports whether a scalar renders safely unquoted: it
// must not read as a number, boolean, or null, start with a YAML indicator,
// or contain a comment or mapping marker.
func isSafePlainYamlScalar(value string) bool {
	if value == "" || strings.TrimSpace(value) != value || strings.ContainsAny(value, "\n\r\t") {
		return false
	}
	switch strings.ToLower(value) {
	case "false", "true", "null", "~":
		return false
	}
	if regexp.MustCompile(`^[-+]?(?:\d+|\d*\.\d+)(?:e[-+]?\d+)?$`).MatchString(strings.ToLower(value)) {
		return false
	}
	if regexp.MustCompile(`^[*?:,[\]{}&!|>'"%@` + "`" + `-]`).MatchString(value) {
		return false
	}
	if strings.Contains(value, "#") || regexp.MustCompile(`:\s`).MatchString(value) {
		return false
	}
	return regexp.MustCompile(`^[A-Za-z0-9_./@][A-Za-z0-9_./@\s()-]*$`).MatchString(value)
}

// boolScalar renders a YAML boolean.
func boolScalar(value bool) string {
	if value {
		return "true"
	}
	return "false"
}

// WriteAgent writes one agent definition file atomically. With replace false,
// an existing file is refused, so a create never overwrites a concurrent edit.
func WriteAgent(dir, name, markdown string, replace bool) error {
	target := filepath.Join(dir, AgentFileName(name))
	if !replace {
		if _, err := os.Stat(target); err == nil {
			return fmt.Errorf("%w: %s", ErrAgentFileExists, filepath.Base(target))
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("definition: create agent directory: %w", err)
	}
	return writeAgentFile(target, []byte(markdown))
}

// RemoveAgent deletes one agent definition file. A file that is already gone
// is not an error: the caller's delete is idempotent.
func RemoveAgent(dir, name string) error {
	target := filepath.Join(dir, AgentFileName(name))
	if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// writeAgentFile writes one file atomically: a temporary sibling is synced,
// closed, and renamed over the target, so a crash never leaves a half file.
func writeAgentFile(target string, data []byte) error {
	temp, err := os.CreateTemp(filepath.Dir(target), ".agent-*.md")
	if err != nil {
		return fmt.Errorf("definition: create temporary file: %w", err)
	}
	defer func() { _ = os.Remove(temp.Name()) }()
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return fmt.Errorf("definition: chmod temporary file: %w", err)
	}
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return fmt.Errorf("definition: write temporary file: %w", err)
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return fmt.Errorf("definition: sync temporary file: %w", err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("definition: close temporary file: %w", err)
	}
	if err := os.Rename(temp.Name(), target); err != nil {
		return fmt.Errorf("definition: move agent file into place: %w", err)
	}
	return nil
}
