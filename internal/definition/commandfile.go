// Command definition files: the naming rules, the renderer, and the atomic
// writes behind the settings pages' command CRUD. The renderer writes the
// same document shape the loader reads — YAML frontmatter with description,
// argument hint, agent, and model, plus a body that is the template — so a
// file the page saves parses back into the command it edited, and the
// frontmatter fields the page does not edit survive a save through the
// spec's carried-over agent and model.

package definition

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/ijkzen/artemis/internal/config"
)

// Command file naming. Unlike an agent, a command's name is case-sensitive:
// the file name and the runtime ID are the name as written, so "Fix" and
// "fix" are two commands.
var commandNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// The bounds a user command's name must fit.
const (
	CommandNameMinLength = 1
	CommandNameMaxLength = 50
)

// Command file write failures.
var (
	// ErrCommandFileExists reports a create that would overwrite a definition
	// file.
	ErrCommandFileExists = errors.New("definition: command file already exists")
	// ErrCommandNameReserved reports a name a built-in command already owns.
	ErrCommandNameReserved = errors.New("definition: command name is reserved")
)

// CommandFileName maps a user command's name to its definition file name.
func CommandFileName(name string) string {
	return strings.TrimSpace(name) + ".md"
}

// CheckCommandName validates a user command's name. The rules are the
// reference's: letters, digits, hyphens, and underscores, one to fifty
// characters — no slash, so a nested ID can only come from a file already on
// disk. A name is reserved when it matches a built-in command's ID
// case-insensitively; the composer's token match is case-sensitive, but the
// two spellings would read as one command.
func CheckCommandName(name string) error {
	trimmed := strings.TrimSpace(name)
	length := utf8.RuneCountInString(trimmed)
	if length < CommandNameMinLength || length > CommandNameMaxLength {
		return fmt.Errorf("a command name must be %d to %d characters", CommandNameMinLength, CommandNameMaxLength)
	}
	if !commandNamePattern.MatchString(trimmed) {
		return errors.New("a command name may only contain letters, digits, hyphens, and underscores")
	}
	if IsReservedCommandName(trimmed) {
		return fmt.Errorf("%w: %q is a built-in command", ErrCommandNameReserved, trimmed)
	}
	return nil
}

// IsReservedCommandName reports whether a name matches a built-in command's
// ID case-insensitively.
func IsReservedCommandName(name string) bool {
	for id := range builtinCommands() {
		if strings.EqualFold(strings.TrimSpace(name), id) {
			return true
		}
	}
	return false
}

// LoadCommand reads one command definition file for the settings pages. The
// error carries the loader's rejection reason.
func LoadCommand(def config.Definition) (Command, error) {
	command, failure := loadCommand(def)
	if failure != nil {
		return Command{}, errors.New(failure.message)
	}
	return command, nil
}

// LoadCommands resolves only the command definitions: the built-in commands,
// then the discovered files merged by ID, then the inline configuration
// commands. It skips the agent and skill loading a full Load performs, so a
// settings page's listing never triggers a configured skill's fetch.
func LoadCommands(opts Options) *Set {
	set := &Set{Commands: map[string]Command{}}
	for _, def := range opts.Definitions {
		if def.Kind != config.DefinitionCommand {
			continue
		}
		command, failure := loadCommand(def)
		if failure != nil {
			set.addFailure("commands."+def.ID, def.Path, failure)
			continue
		}
		command, constrained := constrainProjectCommand(def, command, opts.Settings.Providers)
		set.Diagnostics = append(set.Diagnostics, constrained...)
		set.Commands[def.ID] = command
	}
	// Inline configuration commands are the user's explicit layer; they apply
	// after the files that share their ID.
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
	// Built-in commands reserve their names: a definition with the same ID
	// cannot replace them.
	for id, command := range builtinCommands() {
		set.Commands[id] = command
	}
	return set
}

// CommandFileSpec is one command definition file's content, editable or
// carried over from the file a save rewrites.
type CommandFileSpec struct {
	Description  string
	ArgumentHint string
	// Agent and Model are the frontmatter the page does not edit; an update
	// carries them over from the file being replaced so a save never drops
	// them silently.
	Agent  string
	Model  string
	Prompt string
}

// RenderCommandMarkdown renders one command definition file: YAML frontmatter
// for the structured fields and the template as the body. A command without
// frontmatter renders as the bare template, the shape a hand-written command
// file most often has.
func RenderCommandMarkdown(spec CommandFileSpec) (string, error) {
	description := strings.TrimSpace(spec.Description)
	hint := strings.TrimSpace(spec.ArgumentHint)
	agent := strings.TrimSpace(spec.Agent)
	model := strings.TrimSpace(spec.Model)
	prompt := strings.TrimSpace(spec.Prompt)
	if prompt == "" {
		return "", errors.New("a command needs a prompt")
	}
	var lines []string
	if description != "" || hint != "" || agent != "" || model != "" {
		lines = append(lines, "---")
		if description != "" {
			lines = append(lines, "description: "+yamlScalar(description))
		}
		if hint != "" {
			lines = append(lines, "argument-hint: "+yamlScalar(hint))
		}
		if agent != "" {
			lines = append(lines, "agent: "+yamlScalar(agent))
		}
		if model != "" {
			lines = append(lines, "model: "+yamlScalar(model))
		}
		lines = append(lines, "---", "")
	}
	lines = append(lines, prompt, "")
	return strings.Join(lines, "\n"), nil
}

// WriteCommand writes one command definition file atomically. With replace
// false, an existing file is refused, so a create never overwrites a
// concurrent edit.
func WriteCommand(dir, name, markdown string, replace bool) error {
	target := filepath.Join(dir, CommandFileName(name))
	if !replace {
		if _, err := os.Stat(target); err == nil {
			return fmt.Errorf("%w: %s", ErrCommandFileExists, filepath.Base(target))
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return fmt.Errorf("definition: create command directory: %w", err)
	}
	return writeAgentFile(target, []byte(markdown))
}

// RemoveCommand deletes one command definition file. A file that is already
// gone is not an error: the caller's delete is idempotent.
func RemoveCommand(dir, name string) error {
	target := filepath.Join(dir, CommandFileName(name))
	if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
