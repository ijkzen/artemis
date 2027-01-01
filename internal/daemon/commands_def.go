// The command definition endpoints behind the settings pages: the workspace's
// command definitions, and the create, update, enable, and delete of the user
// command files. Writes only ever touch a Markdown definition file the
// resolver discovered — a built-in, a JSON or JSONC file, or an inline
// configuration command is refused — and every write is parsed back before it
// reaches the disk.

package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/definition"
	"github.com/ijkzen/artemis/protocol"
)

// WithCommandFiles attaches the global commands definition directory the
// command endpoints write into. Without it they report the feature as
// unavailable.
func WithCommandFiles(dir string) HandlerOption {
	return func(h *Handler) { h.commandFiles = dir }
}

// commandFilesUnavailable is the uniform answer when no commands directory is
// attached.
func commandFilesUnavailable() error {
	return apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
		"commands_unavailable", "command definitions unavailable")
}

// commandNotFound reports an ID naming no command definition.
func commandNotFound() error {
	return apierr.New(http.StatusNotFound, apierr.TypeNotFound,
		"command_not_found", "command not found")
}

// commandConflict reports a create, rewrite, or delete a built-in, an
// existing file, or the command's source refuses.
func commandConflict(message string) error {
	return apierr.New(http.StatusConflict, apierr.TypeConflict,
		"config_conflict", message)
}

// commandInvalid reports a request body or a value the command rules refuse.
func commandInvalid(message string) error {
	return apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
		"invalid_body", message)
}

// projectCommandsDir is a workspace's project commands directory, the one the
// resolver scans.
func projectCommandsDir(root string) string {
	return filepath.Join(root, ".artemis", "commands")
}

// isMarkdownCommandFile reports whether a definition file is a Markdown
// command the page can rewrite. A JSON or JSONC file is listed and toggleable
// but never editable or deletable.
func isMarkdownCommandFile(path string) bool {
	return strings.EqualFold(filepath.Ext(path), ".md")
}

// ListCommandDefinitions implements GET
// /api/v1/workspaces/{id}/command-definitions. It resolves the workspace's
// command definitions — the built-ins excluded — plus the disabled file
// definitions the merge dropped, so the page keeps seeing an entry the
// disabled list removed and can re-enable it.
func (h *Handler) ListCommandDefinitions(ctx context.Context, params protocol.ListCommandDefinitionsParams) (*protocol.CommandDefinitionList, error) {
	workspace, err := h.store.GetWorkspace(ctx, string(params.ID))
	if err != nil {
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	}
	root, err := h.definitionSettingsRoot(workspace, params.Root.Or(""))
	if err != nil {
		return nil, err
	}
	return &protocol.CommandDefinitionList{Items: h.commandViews(root)}, nil
}

// commandViews resolves the workspace's command definitions for the settings
// page. Built-in commands are never listed; the slash menu's catalog carries
// them.
func (h *Handler) commandViews(root string) []protocol.CommandDefinition {
	resolved := h.resolveConfig(root)
	set := definition.LoadCommands(definition.Options{
		Root:        root,
		Settings:    resolved.Settings,
		Definitions: resolved.Settings.Definitions,
	})
	disabled := disabledSet(resolved)
	ids := make([]string, 0, len(set.Commands))
	for id := range set.Commands {
		if set.Commands[id].Builtin {
			continue
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	items := make([]protocol.CommandDefinition, 0, len(ids)+len(resolved.Discovered))
	listed := make(map[string]bool, len(ids))
	for _, id := range ids {
		listed[id] = true
		items = append(items, toCommandDefinition(set.Commands[id], !disabled[id]))
	}
	// The disabled definitions the merge dropped are loaded directly, so the
	// page keeps seeing the entry the disabled list removed.
	for _, def := range resolved.Discovered {
		if def.Kind != config.DefinitionCommand || listed[def.ID] || !disabled[def.ID] {
			continue
		}
		command, err := definition.LoadCommand(def)
		if err != nil {
			continue
		}
		listed[def.ID] = true
		items = append(items, toCommandDefinition(command, false))
	}
	return items
}

// toCommandDefinition maps one resolved command onto the wire. The source is
// derived: a definition file carries a path, everything else is inline
// configuration.
func toCommandDefinition(command definition.Command, enabled bool) protocol.CommandDefinition {
	item := protocol.CommandDefinition{
		ID:      command.ID,
		Prompt:  command.Template,
		Scope:   protocol.CommandDefinitionScope(command.Scope),
		Enabled: enabled,
	}
	if command.Description != "" {
		item.Description = protocol.NewOptString(command.Description)
	}
	if command.ArgumentHint != "" {
		item.ArgumentHint = protocol.NewOptString(command.ArgumentHint)
	}
	if command.Path != "" {
		item.Path = protocol.NewOptString(command.Path)
		item.Source = protocol.CommandDefinitionSourceFile
	} else {
		item.Source = protocol.CommandDefinitionSourceConfig
	}
	return item
}

// CreateCommandDefinition implements POST
// /api/v1/workspaces/{id}/command-definitions. It validates the name, renders
// and parses back the file, and writes it into the global commands directory
// or the workspace's .artemis/commands; an existing file is refused.
func (h *Handler) CreateCommandDefinition(ctx context.Context, req *protocol.CommandDefinitionWriteRequest, params protocol.CreateCommandDefinitionParams) (*protocol.CommandDefinition, error) {
	workspace, err := h.store.GetWorkspace(ctx, string(params.ID))
	if err != nil {
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	}
	if h.commandFiles == "" {
		return nil, commandFilesUnavailable()
	}
	if req == nil {
		return nil, commandInvalid("a request body is required")
	}
	root, err := h.definitionSettingsRoot(workspace, params.Root.Or(""))
	if err != nil {
		return nil, err
	}
	if req.Scope == protocol.CommandDefinitionWriteRequestScopeProject && root == "" {
		return nil, commandInvalid("select a project root before creating a project command")
	}
	resolved := h.resolveConfig(root)
	name := strings.TrimSpace(req.GetName())
	if err := definition.CheckCommandName(name); err != nil {
		if errors.Is(err, definition.ErrCommandNameReserved) {
			return nil, commandConflict(err.Error())
		}
		return nil, commandInvalid(err.Error())
	}
	if err := h.checkCommandIDFree(resolved, name); err != nil {
		return nil, err
	}
	spec, err := h.commandBodySpec(req)
	if err != nil {
		return nil, err
	}
	dir, scope := h.commandTarget(req.Scope, root)
	target := filepath.Join(dir, definition.CommandFileName(name))
	wire := config.Definition{ID: name, Kind: config.DefinitionCommand, Scope: scope, Path: target}
	markdown, err := h.renderCommand(spec, wire, resolved)
	if err != nil {
		return nil, err
	}
	if err := definition.WriteCommand(dir, name, markdown, false); err != nil {
		if errors.Is(err, definition.ErrCommandFileExists) {
			return nil, commandConflict(fmt.Sprintf("a command file named %q already exists", definition.CommandFileName(name)))
		}
		return nil, err
	}
	h.security("command.created", "command", name, "workspace", workspace.ID)
	item := commandDefinitionItem(spec, name, target, scope, true)
	return &item, nil
}

// UpdateCommandDefinition implements PUT
// /api/v1/workspaces/{id}/command-definitions/{command}. It rewrites the
// command's Markdown definition file, carrying over the frontmatter fields
// the request does not edit. The name may not change: the composer's slash
// token and the file name are the same string, and the page never offers a
// rename.
func (h *Handler) UpdateCommandDefinition(ctx context.Context, req *protocol.CommandDefinitionWriteRequest, params protocol.UpdateCommandDefinitionParams) (*protocol.CommandDefinition, error) {
	workspace, err := h.store.GetWorkspace(ctx, string(params.ID))
	if err != nil {
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	}
	if h.commandFiles == "" {
		return nil, commandFilesUnavailable()
	}
	root, err := h.definitionSettingsRoot(workspace, params.Root.Or(""))
	if err != nil {
		return nil, err
	}
	resolved := h.resolveConfig(root)
	def, ok := commandFileDefinition(resolved, params.Command)
	if !ok {
		return nil, commandNotFound()
	}
	if !isMarkdownCommandFile(def.Path) {
		return nil, commandConflict("only a Markdown command file may be rewritten")
	}
	if req == nil {
		return nil, commandInvalid("a request body is required")
	}
	if name := strings.TrimSpace(req.GetName()); name != params.Command {
		return nil, commandConflict("a command may not be renamed")
	}
	spec, err := h.commandBodySpec(req)
	if err != nil {
		return nil, err
	}
	// The frontmatter the page does not edit is carried over from the file
	// being replaced, never dropped silently. A file that no longer parses is
	// rewritten from the request alone: it was already broken.
	if command, err := definition.LoadCommand(def); err == nil {
		spec.Agent, spec.Model = command.Agent, command.Model
	}
	dir := h.commandWriteDir(def.Scope, root)
	target := filepath.Join(dir, definition.CommandFileName(params.Command))
	wire := config.Definition{ID: params.Command, Kind: config.DefinitionCommand, Scope: def.Scope, Path: target}
	markdown, err := h.renderCommand(spec, wire, resolved)
	if err != nil {
		return nil, err
	}
	if err := definition.WriteCommand(dir, params.Command, markdown, true); err != nil {
		return nil, err
	}
	h.security("command.updated", "command", params.Command, "workspace", workspace.ID)
	item := commandDefinitionItem(spec, params.Command, target, def.Scope, !disabledSet(resolved)[params.Command])
	return &item, nil
}

// PatchCommandDefinition implements PATCH
// /api/v1/workspaces/{id}/command-definitions/{command}. It splices the
// global configuration's disabled list; every entry the page lists may toggle
// — a global or project definition file, or an inline configuration command.
// A built-in command is not the disabled list's to remove.
func (h *Handler) PatchCommandDefinition(ctx context.Context, req *protocol.CommandDefinitionPatch, params protocol.PatchCommandDefinitionParams) (*protocol.CommandDefinition, error) {
	workspace, err := h.store.GetWorkspace(ctx, string(params.ID))
	if err != nil {
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	}
	if h.commandFiles == "" {
		return nil, commandFilesUnavailable()
	}
	if h.config == nil {
		return nil, configUnavailable()
	}
	if req == nil {
		return nil, commandInvalid("a request body is required")
	}
	root, err := h.definitionSettingsRoot(workspace, params.Root.Or(""))
	if err != nil {
		return nil, err
	}
	resolved := h.resolveConfig(root)
	command, err := h.listedCommand(resolved, params.Command)
	if err != nil {
		return nil, err
	}
	if err := h.config.SetAgentDisabled(command.ID, !req.Enabled); err != nil {
		return nil, configError(err)
	}
	if req.Enabled {
		h.security("command.enabled", "command", command.ID, "workspace", workspace.ID)
	} else {
		h.security("command.disabled", "command", command.ID, "workspace", workspace.ID)
	}
	item := toCommandDefinition(command, req.Enabled)
	return &item, nil
}

// DeleteCommandDefinition implements DELETE
// /api/v1/workspaces/{id}/command-definitions/{command}. It removes the
// command's Markdown definition file — global or project — and its disabled
// entry. An inline configuration command or a JSON file is refused: the page
// cannot rewrite it.
func (h *Handler) DeleteCommandDefinition(ctx context.Context, params protocol.DeleteCommandDefinitionParams) error {
	workspace, err := h.store.GetWorkspace(ctx, string(params.ID))
	if err != nil {
		return notFound(err, "workspace_not_found", "workspace not found")
	}
	if h.commandFiles == "" {
		return commandFilesUnavailable()
	}
	if h.config == nil {
		return configUnavailable()
	}
	root, err := h.definitionSettingsRoot(workspace, params.Root.Or(""))
	if err != nil {
		return err
	}
	resolved := h.resolveConfig(root)
	def, ok := commandFileDefinition(resolved, params.Command)
	if !ok {
		if _, inline := resolved.Settings.Commands[params.Command]; inline {
			return commandConflict("only a command definition file may be deleted")
		}
		if definition.IsReservedCommandName(params.Command) {
			return commandConflict("a built-in command cannot change")
		}
		return commandNotFound()
	}
	if !isMarkdownCommandFile(def.Path) {
		return commandConflict("only a Markdown command file may be deleted")
	}
	if err := os.Remove(def.Path); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := h.config.SetAgentDisabled(def.ID, false); err != nil {
		return configError(err)
	}
	h.security("command.deleted", "command", def.ID, "workspace", workspace.ID)
	return nil
}

// listedCommand resolves an ID to the command the page lists — a discovered
// definition file, enabled or disabled, or an inline configuration command.
// A built-in command or an unknown ID is refused: the disabled list cannot
// touch it.
func (h *Handler) listedCommand(resolved *config.Resolved, id string) (definition.Command, error) {
	for _, def := range resolved.Discovered {
		if def.Kind == config.DefinitionCommand && def.ID == id {
			command, err := definition.LoadCommand(def)
			if err != nil {
				return definition.Command{}, commandNotFound()
			}
			return command, nil
		}
	}
	if command, ok := resolved.Settings.Commands[id]; ok {
		return definition.Command{
			ID: id, Description: command.Description, Agent: command.Agent,
			Model: command.Model, Template: command.Template, Scope: config.ScopeGlobal,
		}, nil
	}
	if definition.IsReservedCommandName(id) {
		return definition.Command{}, commandConflict("a built-in command cannot change")
	}
	return definition.Command{}, commandNotFound()
}

// commandFileDefinition resolves an ID to the command definition file the
// resolver discovered, by exact ID — a command's ID is case-sensitive, and a
// nested ID such as "fix/bug" is one ID. It backs the update and delete
// paths, where the ID names the file being replaced.
func commandFileDefinition(resolved *config.Resolved, id string) (config.Definition, bool) {
	for _, def := range resolved.Discovered {
		if def.Kind == config.DefinitionCommand && def.ID == id {
			return def, true
		}
	}
	return config.Definition{}, false
}

// checkCommandIDFree refuses a create whose ID would collide with a
// discovered command file or an inline configuration command, in either
// scope: the loader merges by ID, so a new file would shadow or be shadowed.
func (h *Handler) checkCommandIDFree(resolved *config.Resolved, name string) error {
	for _, def := range resolved.Discovered {
		if def.Kind == config.DefinitionCommand && def.ID == name {
			return commandConflict(fmt.Sprintf("a command named %q already exists", def.ID))
		}
	}
	if _, ok := resolved.Settings.Commands[name]; ok {
		return commandConflict(fmt.Sprintf("a command named %q already exists", name))
	}
	return nil
}

// commandBodySpec validates a write request's body fields onto a file spec.
// The name is the caller's: a create validates it against the loader's rules,
// an update pins it to the file being replaced.
func (h *Handler) commandBodySpec(req *protocol.CommandDefinitionWriteRequest) (definition.CommandFileSpec, error) {
	if req == nil {
		return definition.CommandFileSpec{}, commandInvalid("a request body is required")
	}
	spec := definition.CommandFileSpec{
		Description:  strings.TrimSpace(req.Description.Or("")),
		ArgumentHint: strings.TrimSpace(req.ArgumentHint.Or("")),
		Prompt:       strings.TrimSpace(req.Prompt),
	}
	if spec.Prompt == "" {
		return definition.CommandFileSpec{}, commandInvalid("a command needs a prompt")
	}
	switch req.Scope {
	case protocol.CommandDefinitionWriteRequestScopeGlobal, protocol.CommandDefinitionWriteRequestScopeProject:
	default:
		return definition.CommandFileSpec{}, commandInvalid("a command needs a global or project scope")
	}
	return spec, nil
}

// commandTarget resolves a create's scope onto the directory the file lands
// in and the config scope it carries.
func (h *Handler) commandTarget(scope protocol.CommandDefinitionWriteRequestScope, root string) (string, config.Scope) {
	if scope == protocol.CommandDefinitionWriteRequestScopeProject {
		return projectCommandsDir(root), config.ScopeProject
	}
	return h.commandFiles, config.ScopeGlobal
}

// commandWriteDir resolves a config scope onto the directory its command
// files live in.
func (h *Handler) commandWriteDir(scope config.Scope, root string) string {
	if scope == config.ScopeProject {
		return projectCommandsDir(root)
	}
	return h.commandFiles
}

// renderCommand renders and parses back one file's content, so a serializer
// regression cannot persist an unparseable command.
func (h *Handler) renderCommand(spec definition.CommandFileSpec, def config.Definition, resolved *config.Resolved) (string, error) {
	markdown, err := definition.RenderCommandMarkdown(spec)
	if err != nil {
		return "", commandInvalid(err.Error())
	}
	if ok, _ := definition.ValidateDefinition(def, []byte(markdown), resolved.Settings.Providers); !ok {
		return "", apierr.New(http.StatusInternalServerError, apierr.TypeInternal,
			"command_definition_invalid", "the rendered command definition does not parse")
	}
	return markdown, nil
}

// commandDefinitionItem maps a write request's spec onto the wire, as the
// command the file now carries.
func commandDefinitionItem(spec definition.CommandFileSpec, id, path string, scope config.Scope, enabled bool) protocol.CommandDefinition {
	command := definition.Command{
		ID:           id,
		Description:  spec.Description,
		ArgumentHint: spec.ArgumentHint,
		Agent:        spec.Agent,
		Model:        spec.Model,
		Template:     spec.Prompt,
		Path:         path,
		Scope:        scope,
	}
	return toCommandDefinition(command, enabled)
}
