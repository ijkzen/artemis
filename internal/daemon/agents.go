// The agent definition endpoints behind the settings pages: the workspace's
// resolved agent profiles, and the create, update, enable, and delete of the
// user agent files. Writes only ever touch a global definition file the
// resolver discovered — a built-in, project, or inline configuration profile
// is refused — and every write is parsed back before it reaches the disk.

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

	agentruntime "github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/contextsnapshot"
	"github.com/ijkzen/artemis/internal/definition"
	"github.com/ijkzen/artemis/protocol"
)

// WithAgentFiles attaches the global agents definition directory the agent
// endpoints write into. Without it they report the feature as unavailable.
func WithAgentFiles(dir string) HandlerOption {
	return func(h *Handler) { h.agentFiles = dir }
}

// agentFilesUnavailable is the uniform answer when no agents directory is
// attached.
func agentFilesUnavailable() error {
	return apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
		"agents_unavailable", "agent definitions unavailable")
}

// agentNotFound reports an ID naming no agent profile.
func agentNotFound() error {
	return apierr.New(http.StatusNotFound, apierr.TypeNotFound,
		"agent_not_found", "agent not found")
}

// configUnavailable reports a handler built without the configuration
// manager, which the enable and rename paths splice into.
func configUnavailable() error {
	return apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
		"config_unavailable", "configuration manager unavailable")
}

// agentConflict reports a create or rename a built-in, an existing file, or
// another profile refuses.
func agentConflict(message string) error {
	return apierr.New(http.StatusConflict, apierr.TypeConflict,
		"config_conflict", message)
}

// agentInvalid reports a request body or a value the agent rules refuse.
func agentInvalid(message string) error {
	return apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
		"invalid_body", message)
}

// ListAgentDefinitions implements GET /api/v1/workspaces/{id}/agents. It
// resolves the same set a turn's context snapshot resolves through, plus the
// disabled file definitions the merge dropped, so the page can show a
// disabled profile and re-enable it.
func (h *Handler) ListAgentDefinitions(ctx context.Context, params protocol.ListAgentDefinitionsParams) (*protocol.AgentDefinitionList, error) {
	workspace, err := h.store.GetWorkspace(ctx, string(params.ID))
	if err != nil {
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	}
	root, err := h.definitionSettingsRoot(workspace, params.Root.Or(""))
	if err != nil {
		return nil, err
	}
	return &protocol.AgentDefinitionList{Items: h.agentViews(workspace.ID, root)}, nil
}

// agentViews resolves the workspace's agent profiles for the settings page.
// Hidden maintenance profiles are never listed.
func (h *Handler) agentViews(workspaceID, root string) []protocol.AgentDefinition {
	resolved := h.resolveConfig(root)
	home := ""
	if h.contexts != nil {
		home = h.contexts.HomeDir()
	}
	set := definition.LoadAgents(definition.Options{
		Home:        home,
		Root:        root,
		Settings:    resolved.Settings,
		Definitions: resolved.Settings.Definitions,
	})
	disabled := disabledSet(resolved)
	ids := make([]string, 0, len(set.Agents))
	for id := range set.Agents {
		if set.Agents[id].Hidden {
			continue
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	items := make([]protocol.AgentDefinition, 0, len(ids)+len(resolved.Discovered))
	listed := make(map[string]bool, len(ids))
	for _, id := range ids {
		listed[id] = true
		agent := set.Agents[id]
		items = append(items, h.withAgentTools(workspaceID, resolved.Settings, agent,
			toAgentDefinition(agent, !disabled[id])))
	}
	// The disabled definitions the merge dropped are loaded directly, so the
	// page keeps seeing the entry the disabled list removed.
	for _, def := range resolved.Discovered {
		if def.Kind != config.DefinitionAgent || listed[def.ID] || !disabled[def.ID] {
			continue
		}
		agent, err := definition.LoadAgent(def)
		if err != nil {
			continue
		}
		listed[def.ID] = true
		items = append(items, h.withAgentTools(workspaceID, resolved.Settings, agent,
			toAgentDefinition(agent, false)))
	}
	return items
}

// disabledSet indexes the resolution's disabled list.
func disabledSet(resolved *config.Resolved) map[string]bool {
	set := make(map[string]bool, len(resolved.Settings.Disabled))
	for _, id := range resolved.Settings.Disabled {
		set[id] = true
	}
	return set
}

// toAgentDefinition maps one resolved profile onto the wire. The source is
// derived: a definition file carries a path, a pathless built-in is the
// built-in layer, and everything else is inline configuration.
func toAgentDefinition(agent definition.Agent, enabled bool) protocol.AgentDefinition {
	item := protocol.AgentDefinition{
		ID:          agent.ID,
		Name:        agent.Name,
		Description: agent.Description,
		Prompt:      agent.Prompt,
		Builtin:     agent.Builtin,
		Scope:       protocol.AgentDefinitionScope(agent.Scope),
		Enabled:     enabled,
	}
	if agent.Model != "" {
		item.Model = protocol.NewOptString(agent.Model)
	}
	if agent.ThoughtLevel != "" {
		item.ThoughtLevel = protocol.NewOptString(agent.ThoughtLevel)
	}
	if agent.Mode != "" {
		item.Mode = protocol.NewOptAgentDefinitionMode(protocol.AgentDefinitionMode(agent.Mode))
	}
	if agent.Tools != nil {
		// Preserve a non-nil empty allowlist as [] rather than nil (absent).
		item.Tools = append([]string{}, agent.Tools...)
	}
	if len(agent.DenyTools) > 0 {
		item.DenyTools = append([]string(nil), agent.DenyTools...)
	}
	if agent.Hidden {
		item.Hidden = protocol.NewOptBool(true)
	}
	if agent.Path != "" {
		item.Path = protocol.NewOptString(agent.Path)
		item.Source = protocol.AgentDefinitionSourceFile
	} else if agent.Builtin {
		item.Source = protocol.AgentDefinitionSourceBuiltin
	} else {
		item.Source = protocol.AgentDefinitionSourceConfig
	}
	return item
}

// withAgentTools attaches the exact non-automation advertised tool names and
// per-tool access summary that the runtime's own filter and permission
// evaluator produce for this profile, so settings display equals runtime.
func (h *Handler) withAgentTools(workspaceID string, settings config.Settings, agent definition.Agent, item protocol.AgentDefinition) protocol.AgentDefinition {
	denyTools, evaluator := contextsnapshot.ToolProfileFilter(settings, agent)
	names := h.advertisedToolNames(workspaceID, agent.Tools, denyTools)
	if names == nil {
		names = []string{}
	}
	allNames := h.advertisedToolNames(workspaceID, nil, nil)
	item.EffectiveTools = names
	item.AllTools = protocol.NewOptBool(len(allNames) > 0 && len(names) == len(allNames))
	access := make(protocol.AgentDefinitionToolAccess, len(names))
	for _, name := range names {
		if action, ok := contextsnapshot.ToolPermissionAction(name); ok {
			access[name] = protocol.AgentDefinitionToolAccessItem(evaluator.AccessSummary(action))
		}
	}
	item.ToolAccess = protocol.NewOptAgentDefinitionToolAccess(access)
	return item
}

func (h *Handler) advertisedToolNames(workspaceID string, allow, deny []string) []string {
	if h.runtime != nil {
		return h.runtime.AdvertisedToolNames(workspaceID, allow, deny)
	}
	return agentruntime.StaticBuiltinToolNames(allow, deny)
}

// CreateAgentDefinition implements POST /api/v1/workspaces/{id}/agents. It
// validates the name, renders and parses back the file, and writes it into
// the global agents directory; an existing file is refused.
func (h *Handler) CreateAgentDefinition(ctx context.Context, req *protocol.AgentDefinitionWriteRequest, params protocol.CreateAgentDefinitionParams) (*protocol.AgentDefinition, error) {
	workspace, err := h.store.GetWorkspace(ctx, string(params.ID))
	if err != nil {
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	}
	if h.agentFiles == "" {
		return nil, agentFilesUnavailable()
	}
	spec, err := h.agentWriteSpec(ctx, req, workspace.ID)
	if err != nil {
		return nil, err
	}
	root, err := h.definitionSettingsRoot(workspace, params.Root.Or(""))
	if err != nil {
		return nil, err
	}
	dir := h.agentFiles
	scope := config.ScopeGlobal
	if req != nil && req.Scope.Or(protocol.AgentDefinitionWriteRequestScopeGlobal) == protocol.AgentDefinitionWriteRequestScopeProject {
		if root == "" {
			return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
				"invalid_root", "select a project root before creating a project agent")
		}
		scope = config.ScopeProject
		dir = filepath.Join(root, ".artemis", "agents")
	}
	resolved := h.resolveConfig(root)
	if err := h.checkAgentIDFree(resolved, spec.Name); err != nil {
		return nil, err
	}
	markdown, target, err := h.renderAgent(spec, dir, scope, resolved)
	if err != nil {
		return nil, err
	}
	if err := definition.WriteAgent(dir, spec.Name, markdown, false); err != nil {
		if errors.Is(err, definition.ErrAgentFileExists) {
			return nil, agentConflict(fmt.Sprintf("an agent file named %q already exists", definition.AgentFileName(spec.Name)))
		}
		return nil, err
	}
	id := strings.ToLower(spec.Name)
	h.security("agent.created", "agent", id, "workspace", workspace.ID)
	profile := agentSpecProfile(spec, id, target)
	profile.Scope = scope
	item := h.withAgentTools(workspace.ID, resolved.Settings, profile,
		toAgentDefinition(profile, !disabledSet(resolved)[id]))
	return &item, nil
}

// UpdateAgentDefinition implements PUT /api/v1/workspaces/{id}/agents/{agent}.
// It rewrites the profile's global definition file, carrying over the fields
// the request does not edit. A rename moves the file and migrates the
// profile's disabled entry.
func (h *Handler) UpdateAgentDefinition(ctx context.Context, req *protocol.AgentDefinitionWriteRequest, params protocol.UpdateAgentDefinitionParams) (*protocol.AgentDefinition, error) {
	workspace, err := h.store.GetWorkspace(ctx, string(params.ID))
	if err != nil {
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	}
	if h.agentFiles == "" {
		return nil, agentFilesUnavailable()
	}
	if h.config == nil {
		return nil, configUnavailable()
	}
	spec, err := h.agentWriteSpec(ctx, req, workspace.ID)
	if err != nil {
		return nil, err
	}
	root, err := h.definitionSettingsRoot(workspace, params.Root.Or(""))
	if err != nil {
		return nil, err
	}
	resolved := h.resolveConfig(root)
	old, ok := agentFileDefinition(resolved, params.Agent, root, h.agentFiles)
	if !ok {
		return nil, agentNotFound()
	}
	oldID := old.ID
	newID := strings.ToLower(spec.Name)
	if newID != oldID {
		if err := h.checkAgentIDFree(resolved, spec.Name); err != nil {
			return nil, err
		}
	}
	carry, err := definition.LoadAgent(old)
	if err == nil {
		spec.DenyTools, spec.Hidden, spec.Rules =
			carry.DenyTools, carry.Hidden, carry.Rules
	}
	dir := filepath.Dir(old.Path)
	markdown, target, err := h.renderAgent(spec, dir, old.Scope, resolved)
	if err != nil {
		return nil, err
	}
	if err := definition.WriteAgent(dir, spec.Name, markdown, newID == oldID); err != nil {
		if errors.Is(err, definition.ErrAgentFileExists) {
			return nil, agentConflict(fmt.Sprintf("an agent file named %q already exists", definition.AgentFileName(spec.Name)))
		}
		return nil, err
	}
	if newID != oldID {
		if err := os.Remove(old.Path); err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		disabled := disabledSet(resolved)
		if disabled[oldID] || disabled[newID] {
			if err := h.config.SetAgentDisabled(oldID, false); err != nil {
				return nil, configError(err)
			}
			if disabled[oldID] {
				if err := h.config.SetAgentDisabled(newID, true); err != nil {
					return nil, configError(err)
				}
			}
		}
	}
	h.security("agent.updated", "agent", newID, "workspace", workspace.ID)
	profile := agentSpecProfile(spec, newID, target)
	profile.Scope = old.Scope
	item := h.withAgentTools(workspace.ID, resolved.Settings, profile,
		toAgentDefinition(profile, !disabledSet(resolved)[newID]))
	return &item, nil
}

// PatchAgentDefinition implements PATCH /api/v1/workspaces/{id}/agents/{agent}.
// It splices the global configuration: the enabled flag joins or lifts the
// profile's disabled entry, and the model and thought level write the
// profile's inline override. A definition file's values are edited through
// its write request, not here.
func (h *Handler) PatchAgentDefinition(ctx context.Context, req *protocol.AgentDefinitionPatch, params protocol.PatchAgentDefinitionParams) (*protocol.AgentDefinition, error) {
	workspace, err := h.store.GetWorkspace(ctx, string(params.ID))
	if err != nil {
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	}
	if h.agentFiles == "" {
		return nil, agentFilesUnavailable()
	}
	if h.config == nil {
		return nil, configUnavailable()
	}
	if req == nil {
		return nil, agentInvalid("a request body is required")
	}
	root, err := h.definitionSettingsRoot(workspace, params.Root.Or(""))
	if err != nil {
		return nil, err
	}
	resolved := h.resolveConfig(root)
	pre := resolved
	id := params.Agent
	kind := agentKind(resolved, id, root)
	switch kind {
	case agentKindProject:
		return nil, agentConflict("only a managed agent file in this root may be toggled")
	case agentKindMissing:
		return nil, agentNotFound()
	}
	file := kind == agentKindFile
	if file && (req.Model.Set || req.ThoughtLevel.Set) {
		return nil, agentConflict("a definition file's model and thought level are edited through its write request")
	}
	if req.Enabled.Set && kind == agentKindBuiltin {
		return nil, agentConflict("a built-in agent cannot be disabled")
	}
	ovModel, ovThought := "", ""
	if (req.Model.Set || req.ThoughtLevel.Set) && !file {
		if current, ok := mergedAgent(pre, root, id); ok {
			ovModel, ovThought = current.Model, current.ThoughtLevel
		} else if inline, has := pre.Settings.Agents[id]; has {
			ovModel, ovThought = inline.Model, inline.ThoughtLevel
		}
		if req.Model.Set {
			ovModel = req.Model.Value
		}
		if req.ThoughtLevel.Set {
			ovThought = req.ThoughtLevel.Value
		}
		ovModel, ovThought, err = h.validateModelPair(ctx, workspace.ID, ovModel, ovThought)
		if err != nil {
			return nil, err
		}
	}
	if req.Enabled.Set && (file || kind == agentKindInline) {
		if err := h.config.SetAgentDisabled(id, !req.Enabled.Value); err != nil {
			return nil, configError(err)
		}
		if req.Enabled.Value {
			h.security("agent.enabled", "agent", id, "workspace", workspace.ID)
		} else {
			h.security("agent.disabled", "agent", id, "workspace", workspace.ID)
		}
	}
	if (req.Model.Set || req.ThoughtLevel.Set) && !file {
		if err := h.config.SetAgentOverride(id, ovModel, ovThought); err != nil {
			return nil, configError(err)
		}
		if req.Model.Set {
			h.security("agent.model_overridden", "agent", id, "workspace", workspace.ID)
		}
		if req.ThoughtLevel.Set {
			h.security("agent.thought_overridden", "agent", id, "workspace", workspace.ID)
		}
	}
	resolved = h.resolveConfig(root)
	disabled := disabledSet(resolved)
	agent, ok := mergedAgent(resolved, root, id)
	if !ok {
		inline, has := pre.Settings.Agents[id]
		if !has {
			return nil, agentNotFound()
		}
		agent = definition.AgentFromConfig(inline)
	}
	item := h.withAgentTools(workspace.ID, resolved.Settings, agent,
		toAgentDefinition(agent, !disabled[id]))
	return &item, nil
}

// mergedAgent resolves one profile from the workspace's merged set, falling
// back to a disabled definition file the merge dropped.
func mergedAgent(resolved *config.Resolved, root, id string) (definition.Agent, bool) {
	set := definition.LoadAgents(definition.Options{
		Root:        root,
		Settings:    resolved.Settings,
		Definitions: resolved.Settings.Definitions,
	})
	if agent, ok := set.Agents[id]; ok {
		return agent, true
	}
	for _, def := range resolved.Discovered {
		if def.Kind != config.DefinitionAgent || (def.Scope != config.ScopeGlobal && def.Scope != config.ScopeProject) || def.ID != id {
			continue
		}
		agent, err := definition.LoadAgent(def)
		if err != nil {
			return definition.Agent{}, false
		}
		return agent, true
	}
	return definition.Agent{}, false
}

// The kinds of profile a patch may name.
const (
	agentKindFile = iota
	agentKindBuiltin
	agentKindInline
	agentKindProject
	agentKindMissing
)

// agentKind classifies an ID against the resolution: a global definition
// file, a built-in profile, an inline configuration agent, a project file,
// or nothing.
func agentKind(resolved *config.Resolved, id, projectRoot string) int {
	for _, def := range resolved.Discovered {
		if def.Kind != config.DefinitionAgent || !strings.EqualFold(def.ID, id) {
			continue
		}
		if def.Scope == config.ScopeGlobal {
			if def.ID == id {
				return agentKindFile
			}
			// A case-insensitive match of a different spelling: the file's
			// ID keeps its own case, so this spelling names nothing yet.
			continue
		}
		if def.ID == id && filepath.Dir(def.Path) == filepath.Join(projectRoot, ".artemis", "agents") {
			return agentKindFile
		}
		return agentKindProject
	}
	if definition.IsBuiltinAgentID(id) {
		return agentKindBuiltin
	}
	if _, ok := resolved.Settings.Agents[id]; ok {
		return agentKindInline
	}
	return agentKindMissing
}

// DeleteAgentDefinition implements DELETE /api/v1/workspaces/{id}/agents/{agent}.
// It removes the profile's global definition file and its disabled entry.
func (h *Handler) DeleteAgentDefinition(ctx context.Context, params protocol.DeleteAgentDefinitionParams) error {
	workspace, err := h.store.GetWorkspace(ctx, string(params.ID))
	if err != nil {
		return notFound(err, "workspace_not_found", "workspace not found")
	}
	if h.agentFiles == "" {
		return agentFilesUnavailable()
	}
	if h.config == nil {
		return configUnavailable()
	}
	root, err := h.definitionSettingsRoot(workspace, params.Root.Or(""))
	if err != nil {
		return err
	}
	resolved := h.resolveConfig(root)
	def, err := h.userAgentFile(resolved, params.Agent, root, h.agentFiles)
	if err != nil {
		return err
	}
	if err := os.Remove(def.Path); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := h.config.SetAgentDisabled(def.ID, false); err != nil {
		return configError(err)
	}
	h.security("agent.deleted", "agent", def.ID, "workspace", workspace.ID)
	return nil
}

// userAgentFile resolves an ID to the global agent definition file the
// resolver discovered, enabled or disabled. A built-in, project, or inline
// configuration profile is refused as managed; an unknown ID is not found.
func (h *Handler) userAgentFile(resolved *config.Resolved, id, projectRoot, globalDir string) (config.Definition, error) {
	var foreign, inline, unknown bool
	for _, def := range resolved.Discovered {
		if def.Kind != config.DefinitionAgent || !strings.EqualFold(def.ID, id) {
			continue
		}
		dir := filepath.Dir(def.Path)
		if def.ID == id && (def.Scope == config.ScopeGlobal && dir == globalDir ||
			def.Scope == config.ScopeProject && dir == filepath.Join(projectRoot, ".artemis", "agents")) {
			return def, nil
		}
		foreign = true
	}
	if _, ok := resolved.Settings.Agents[id]; ok {
		inline = true
	}
	if definition.IsReservedAgentName(id) {
		unknown = true
	}
	switch {
	case foreign || inline || unknown:
		return config.Definition{}, agentConflict("only a managed agent definition file in this root may be deleted")
	default:
		return config.Definition{}, agentNotFound()
	}
}

// agentFileDefinition resolves an ID to the managed agent definition file
// (global or directly inside the selected project's .artemis/agents) by ID.
func agentFileDefinition(resolved *config.Resolved, id, projectRoot, globalDir string) (config.Definition, bool) {
	for _, def := range resolved.Discovered {
		if def.Kind != config.DefinitionAgent || def.ID != id {
			continue
		}
		dir := filepath.Dir(def.Path)
		if def.Scope == config.ScopeGlobal && dir == globalDir ||
			def.Scope == config.ScopeProject && dir == filepath.Join(projectRoot, ".artemis", "agents") {
			return def, true
		}
	}
	return config.Definition{}, false
}

// checkAgentIDFree refuses a create or rename whose lowercased ID would
// collide with a discovered agent profile, case-insensitively: the file name
// lowercases the name, so two spellings would be one profile.
func (h *Handler) checkAgentIDFree(resolved *config.Resolved, name string) error {
	proposed := strings.ToLower(strings.TrimSpace(name))
	for _, def := range resolved.Discovered {
		if def.Kind != config.DefinitionAgent {
			continue
		}
		if strings.EqualFold(def.ID, proposed) {
			return agentConflict(fmt.Sprintf("an agent named %q already exists", def.ID))
		}
	}
	return nil
}

// agentWriteSpec validates a write request onto a file spec. The name rules
// are the loader's; a reserved name is a conflict, not a malformed body.
func (h *Handler) agentWriteSpec(ctx context.Context, req *protocol.AgentDefinitionWriteRequest, workspaceID string) (definition.AgentFileSpec, error) {
	if req == nil {
		return definition.AgentFileSpec{}, agentInvalid("a request body is required")
	}
	spec := definition.AgentFileSpec{
		Name:        strings.TrimSpace(req.Name),
		Description: strings.TrimSpace(req.Description),
		Prompt:      strings.TrimSpace(req.Prompt),
	}
	if req.Mode.Set {
		spec.Mode = string(req.Mode.Value)
	}
	if req.Tools != nil {
		// An explicit empty array is the no-tools allowlist; a nil field is
		// every tool.
		spec.Tools = make([]string, 0, len(req.Tools))
		for _, tool := range req.Tools {
			tool = strings.TrimSpace(tool)
			if tool == "" {
				return definition.AgentFileSpec{}, agentInvalid("a tool entry is empty")
			}
			spec.Tools = append(spec.Tools, tool)
		}
	}
	if err := definition.CheckAgentName(spec.Name); err != nil {
		if errors.Is(err, definition.ErrAgentNameReserved) {
			return definition.AgentFileSpec{}, agentConflict(err.Error())
		}
		return definition.AgentFileSpec{}, agentInvalid(err.Error())
	}
	if spec.Description == "" {
		return definition.AgentFileSpec{}, agentInvalid("an agent needs a description")
	}
	if spec.Prompt == "" {
		return definition.AgentFileSpec{}, agentInvalid("an agent needs a prompt")
	}
	model, thought, err := h.validateModelPair(ctx, workspaceID, req.Model.Or(""), req.ThoughtLevel.Or(""))
	if err != nil {
		return definition.AgentFileSpec{}, err
	}
	spec.Model, spec.ThoughtLevel = model, thought
	return spec, nil
}

// renderAgent renders and parses back one file's content, so a serializer
// regression cannot persist an unparseable profile.
func (h *Handler) renderAgent(spec definition.AgentFileSpec, dir string, scope config.Scope, resolved *config.Resolved) (string, string, error) {
	markdown, err := definition.RenderAgentMarkdown(spec)
	if err != nil {
		return "", "", agentInvalid(err.Error())
	}
	target := filepath.Join(dir, definition.AgentFileName(spec.Name))
	def := config.Definition{
		ID:    strings.ToLower(spec.Name),
		Kind:  config.DefinitionAgent,
		Scope: scope,
		Path:  target,
	}
	if ok, _ := definition.ValidateDefinition(def, []byte(markdown), resolved.Settings.Providers); !ok {
		return "", "", apierr.New(http.StatusInternalServerError, apierr.TypeInternal,
			"agent_definition_invalid", "the rendered agent definition does not parse")
	}
	return markdown, target, nil
}

// agentSpecProfile maps a write request's spec onto the profile the file now
// carries.
func agentSpecProfile(spec definition.AgentFileSpec, id, path string) definition.Agent {
	mode := strings.ToLower(strings.TrimSpace(spec.Mode))
	if mode == "" {
		mode = definition.ModeAll
	}
	return definition.Agent{
		ID:           id,
		Name:         spec.Name,
		Description:  spec.Description,
		Model:        spec.Model,
		ThoughtLevel: spec.ThoughtLevel,
		Mode:         mode,
		Prompt:       spec.Prompt,
		Tools:        spec.Tools,
		DenyTools:    spec.DenyTools,
		Hidden:       spec.Hidden,
		Rules:        spec.Rules,
		Path:         path,
		Scope:        config.ScopeGlobal,
	}
}
