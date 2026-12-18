package definition

import (
	"path/filepath"
	"strings"

	"github.com/ijkzen/artemis/internal/config"
)

// loadCommand reads one command definition file. A Markdown command's body is
// its template; a JSONC command carries a "template" field.
func loadCommand(def config.Definition) (Command, *defFailure) {
	data, sensitive, err := readDefinition(def.Path)
	if sensitive {
		return Command{}, unreadable("command definition resolves to a sensitive file")
	}
	if err != nil {
		return Command{}, unreadable("command definition could not be read")
	}
	command := Command{
		ID:      def.ID,
		Path:    def.Path,
		BaseDir: filepath.Dir(def.Path),
		Scope:   def.Scope,
	}
	if isJSONCDefinition(def.Path) {
		tree, err := config.ParseDocument(data)
		if err != nil {
			return Command{}, invalid("command definition is not valid JSONC")
		}
		command.Description = strings.TrimSpace(scalarString(tree["description"]))
		command.ArgumentHint = strings.TrimSpace(scalarString(tree["argumentHint"]))
		command.Agent = strings.TrimSpace(scalarString(tree["agent"]))
		command.Model = strings.TrimSpace(scalarString(tree["model"]))
		command.Template = scalarString(tree["template"])
	} else {
		meta, body, err := splitFrontmatter(data)
		if err != nil {
			return Command{}, invalid("command frontmatter is invalid")
		}
		command.Description = strings.TrimSpace(scalarString(meta["description"]))
		command.ArgumentHint = strings.TrimSpace(scalarString(meta["argument-hint"]))
		command.Agent = strings.TrimSpace(scalarString(meta["agent"]))
		command.Model = strings.TrimSpace(scalarString(meta["model"]))
		command.Template = body
	}
	command.Template = strings.TrimSpace(command.Template)
	if command.Template == "" {
		return Command{}, invalid("command has no template")
	}
	return command, nil
}

// constrainProjectCommand drops a project-sourced command definition file's
// model reference to a remote or credentialed provider (ADR-0002), with a
// diagnostic; the inherited model applies.
func constrainProjectCommand(def config.Definition, command Command, providers map[string]config.Provider) (Command, []config.Diagnostic) {
	if def.Scope != config.ScopeProject || command.Model == "" ||
		config.ProjectModelAllowed(command.Model, providers) {
		return command, nil
	}
	command.Model = ""
	return command, []config.Diagnostic{{
		Severity: config.SeverityError,
		Code:     config.CodeRemoteProvider,
		Path:     "commands." + def.ID,
		Source:   def.Path,
		Message:  "project command definition cannot select a remote or credentialed provider",
	}}
}
