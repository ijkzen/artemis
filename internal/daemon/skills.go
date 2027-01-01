// The skill definition endpoints behind the Skills settings page: the
// workspace's resolved skill catalog, and the create, enable, and delete of
// the skills the server owns. Writes only ever touch a definition file the
// resolver discovered in a skills root it manages — a compatibility skill
// read in place or a configuration-listed skill is refused — and the create
// is parsed back before it reaches the disk.

package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"sort"
	"strings"

	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/definition"
	"github.com/ijkzen/artemis/protocol"
)

// WithSkillFiles attaches the global skills definition directory the skill
// endpoints write into. Without it they report the feature as unavailable.
func WithSkillFiles(dir string) HandlerOption {
	return func(h *Handler) { h.skillFiles = dir }
}

// skillFilesUnavailable is the uniform answer when no skills directory is
// attached.
func skillFilesUnavailable() error {
	return apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
		"skills_unavailable", "skill definitions unavailable")
}

// skillNotFound reports an ID naming no skill.
func skillNotFound() error {
	return apierr.New(http.StatusNotFound, apierr.TypeNotFound,
		"skill_not_found", "skill not found")
}

// skillConflict reports a create or a write a managed boundary refuses.
func skillConflict(message string) error {
	return apierr.New(http.StatusConflict, apierr.TypeConflict,
		"config_conflict", message)
}

// skillInvalid reports a request body or a value the skill rules refuse.
func skillInvalid(message string) error {
	return apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
		"invalid_body", message)
}

// ListSkillDefinitions implements GET
// /api/v1/workspaces/{id}/skill-definitions. It resolves the same catalog a
// turn's context snapshot resolves through, plus the disabled file
// definitions the disabled list dropped, so the page can show a disabled
// skill and re-enable it.
func (h *Handler) ListSkillDefinitions(ctx context.Context, params protocol.ListSkillDefinitionsParams) (*protocol.SkillDefinitionList, error) {
	workspace, err := h.store.GetWorkspace(ctx, string(params.ID))
	if err != nil {
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	}
	root, err := h.definitionSettingsRoot(workspace, params.Root.Or(""))
	if err != nil {
		return nil, err
	}
	resolved := h.resolveConfig(root)
	set := h.loadDefinitionsForRoot(ctx, root, resolved)
	list := &protocol.SkillDefinitionList{Items: h.skillViews(resolved, set)}
	for _, diagnostic := range set.Diagnostics {
		// The banner carries the findings a scan or load produced, not the
		// disabled entries' informational notes.
		if diagnostic.Severity == config.SeverityInfo || !strings.HasPrefix(diagnostic.Path, "skills.") {
			continue
		}
		list.Diagnostics = append(list.Diagnostics, protocol.ConfigDiagnostic{
			Severity: protocol.ConfigDiagnosticSeverity(diagnostic.Severity),
			Code:     diagnostic.Code,
			Path:     protocol.NewOptString(diagnostic.Path),
			Source:   protocol.NewOptString(diagnostic.Source),
			Message:  diagnostic.Message,
		})
	}
	return list, nil
}

// loadDefinitions resolves the catalog the settings page lists. The context
// snapshot manager's set is the same one a turn pins; a handler without it
// loads directly, dropping URL skills with a diagnostic.
func (h *Handler) loadDefinitionsForRoot(ctx context.Context, root string, resolved *config.Resolved) *definition.Set {
	home := ""
	if h.contexts != nil {
		home = h.contexts.HomeDir()
	}
	return definition.Load(ctx, definition.Options{
		Home:        home,
		Root:        root,
		Settings:    resolved.Settings,
		Definitions: resolved.Settings.Definitions,
	})
}

// skillViews maps the catalog onto the wire. A disabled skill the merge
// dropped is loaded directly from its discovered definition, so the page
// keeps seeing the entry the disabled list removed.
func (h *Handler) skillViews(resolved *config.Resolved, set *definition.Set) []protocol.SkillDefinition {
	disabled := disabledSet(resolved)
	ids := make([]string, 0, len(set.Skills))
	for id := range set.Skills {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	items := make([]protocol.SkillDefinition, 0, len(ids)+len(resolved.Discovered))
	listed := make(map[string]bool, len(ids))
	for _, id := range ids {
		listed[id] = true
		items = append(items, toSkillDefinition(set.Skills[id], skillSource(resolved, id), !disabled[id]))
	}
	for _, def := range resolved.Discovered {
		if def.Kind != config.DefinitionSkill || listed[def.ID] || !disabled[def.ID] {
			continue
		}
		skill, err := definition.LoadSkill(def)
		if err != nil {
			continue
		}
		listed[def.ID] = true
		items = append(items, toSkillDefinition(skill, skillSource(resolved, def.ID), false))
	}
	return items
}

// skillSource derives a skill's wire source: a definition file is `file`, a
// compatibility directory is `compat`, and everything else — the
// configuration's `skills` list — is `config`.
func skillSource(resolved *config.Resolved, id string) protocol.SkillDefinitionSource {
	for _, def := range resolved.Discovered {
		if def.Kind == config.DefinitionSkill && def.ID == id {
			switch def.Source {
			case config.SourceCompat:
				return protocol.SkillDefinitionSourceCompat
			case config.SourceDefinitions:
				return protocol.SkillDefinitionSourceFile
			}
		}
	}
	return protocol.SkillDefinitionSourceConfig
}

// toSkillDefinition maps one resolved skill onto the wire.
func toSkillDefinition(skill definition.Skill, source protocol.SkillDefinitionSource, enabled bool) protocol.SkillDefinition {
	item := protocol.SkillDefinition{
		ID:          skill.ID,
		Name:        skill.Name,
		Description: skill.Description,
		Scope:       protocol.SkillDefinitionScope(skill.Scope),
		Source:      source,
		Enabled:     enabled,
	}
	if item.Scope == "" {
		item.Scope = protocol.SkillDefinitionScopeGlobal
	}
	if skill.Path != "" {
		item.Path = protocol.NewOptString(skill.Path)
	}
	return item
}

// CreateSkillDefinition implements POST
// /api/v1/workspaces/{id}/skill-definitions. It validates the name, renders
// and parses back the file, and writes it into the global skills directory;
// an existing file or directory is refused.
func (h *Handler) CreateSkillDefinition(ctx context.Context, req *protocol.SkillDefinitionWriteRequest, params protocol.CreateSkillDefinitionParams) (*protocol.SkillDefinition, error) {
	workspace, err := h.store.GetWorkspace(ctx, string(params.ID))
	if err != nil {
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	}
	if h.skillFiles == "" {
		return nil, skillFilesUnavailable()
	}
	spec, err := skillWriteSpec(req)
	if err != nil {
		return nil, err
	}
	root, err := h.definitionSettingsRoot(workspace, params.Root.Or(""))
	if err != nil {
		return nil, err
	}
	skillsDir := h.skillFiles
	scope := protocol.SkillDefinitionScopeGlobal
	cfgScope := config.ScopeGlobal
	if req != nil && req.Scope.Or(protocol.SkillDefinitionWriteRequestScopeGlobal) == protocol.SkillDefinitionWriteRequestScopeProject {
		if root == "" {
			return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
				"invalid_root", "select a project root before creating a project skill")
		}
		scope = protocol.SkillDefinitionScopeProject
		cfgScope = config.ScopeProject
		skillsDir = filepath.Join(root, ".artemis", "skills")
	}
	resolved := h.resolveConfig(root)
	if err := checkSkillIDFree(resolved, spec.Name); err != nil {
		return nil, err
	}
	markdown, target, id, err := renderSkill(spec, skillsDir, cfgScope)
	if err != nil {
		return nil, err
	}
	if err := definition.WriteSkill(skillsDir, spec.Name, markdown); err != nil {
		if errors.Is(err, definition.ErrSkillFileExists) {
			return nil, skillConflict(fmt.Sprintf("a skill named %q already exists", definition.SkillDirName(spec.Name)))
		}
		return nil, err
	}
	h.security("skill.created", "skill", id, "workspace", workspace.ID)
	item := protocol.SkillDefinition{
		ID:          id,
		Name:        spec.Name,
		Description: spec.Description,
		Scope:       scope,
		Source:      protocol.SkillDefinitionSourceFile,
		Path:        protocol.NewOptString(target),
		Enabled:     !disabledSet(resolved)[id],
	}
	return &item, nil
}

// PatchSkillDefinition implements PATCH
// /api/v1/workspaces/{id}/skill-definitions/{skill}. It splices the global
// configuration's disabled list; only a skill file in a managed root may
// toggle.
func (h *Handler) PatchSkillDefinition(ctx context.Context, req *protocol.SkillDefinitionPatch, params protocol.PatchSkillDefinitionParams) (*protocol.SkillDefinition, error) {
	workspace, err := h.store.GetWorkspace(ctx, string(params.ID))
	if err != nil {
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	}
	if h.skillFiles == "" {
		return nil, skillFilesUnavailable()
	}
	if h.config == nil {
		return nil, configUnavailable()
	}
	if req == nil {
		return nil, skillInvalid("a request body is required")
	}
	root, err := h.definitionSettingsRoot(workspace, params.Root.Or(""))
	if err != nil {
		return nil, err
	}
	resolved := h.resolveConfig(root)
	def, err := managedSkillFile(resolved, params.Skill, h.skillFiles, root)
	if err != nil {
		return nil, err
	}
	skill, err := definition.LoadSkill(def)
	if err != nil {
		return nil, skillNotFound()
	}
	if err := h.config.SetAgentDisabled(def.ID, !req.Enabled); err != nil {
		return nil, configError(err)
	}
	if req.Enabled {
		h.security("skill.enabled", "skill", def.ID, "workspace", workspace.ID)
	} else {
		h.security("skill.disabled", "skill", def.ID, "workspace", workspace.ID)
	}
	item := toSkillDefinition(skill, protocol.SkillDefinitionSourceFile, req.Enabled)
	return &item, nil
}

// DeleteSkillDefinition implements DELETE
// /api/v1/workspaces/{id}/skill-definitions/{skill}. It removes the skill's
// definition — the whole directory when it is a SKILL.md directory — and its
// disabled entry.
func (h *Handler) DeleteSkillDefinition(ctx context.Context, params protocol.DeleteSkillDefinitionParams) error {
	workspace, err := h.store.GetWorkspace(ctx, string(params.ID))
	if err != nil {
		return notFound(err, "workspace_not_found", "workspace not found")
	}
	if h.skillFiles == "" {
		return skillFilesUnavailable()
	}
	if h.config == nil {
		return configUnavailable()
	}
	root, err := h.definitionSettingsRoot(workspace, params.Root.Or(""))
	if err != nil {
		return err
	}
	resolved := h.resolveConfig(root)
	def, err := managedSkillFile(resolved, params.Skill, h.skillFiles, root)
	if err != nil {
		return err
	}
	if err := definition.RemoveSkill(def.Path); err != nil {
		return err
	}
	if err := h.config.SetAgentDisabled(def.ID, false); err != nil {
		return configError(err)
	}
	h.security("skill.deleted", "skill", def.ID, "workspace", workspace.ID)
	return nil
}

// managedSkillFile resolves an ID to the skill definition file the resolver
// discovered in a skills root the server manages, enabled or disabled. A
// compatibility or configuration-listed skill is refused as managed; an
// unknown ID is not found. The path is never built from request input: it is
// the discovered path, and it must sit directly under the root.
func managedSkillFile(resolved *config.Resolved, id string, globalSkills, root string) (config.Definition, error) {
	var foreign bool
	for _, def := range resolved.Discovered {
		if def.Kind != config.DefinitionSkill || def.ID != id {
			continue
		}
		if def.Source != config.SourceDefinitions {
			foreign = true
			continue
		}
		// A SKILL.md directory skill's file sits inside its owning directory;
		// the managed root check compares the root the directory lives in.
		dir := filepath.Dir(def.Path)
		if filepath.Base(def.Path) == definition.SkillFileName {
			dir = filepath.Dir(dir)
		}
		if def.Scope == config.ScopeGlobal && dir == globalSkills ||
			def.Scope == config.ScopeProject && dir == filepath.Join(root, ".artemis", "skills") {
			return def, nil
		}
		foreign = true
	}
	for _, listed := range resolved.Settings.Skills {
		if listed == id {
			foreign = true
			break
		}
	}
	if foreign {
		return config.Definition{}, skillConflict("only a managed skill file may be changed")
	}
	return config.Definition{}, skillNotFound()
}

// checkSkillIDFree refuses a create whose lowercased ID would collide with a
// discovered skill, case-insensitively: the directory name lowercases the
// name, so two spellings would be one skill.
func checkSkillIDFree(resolved *config.Resolved, name string) error {
	proposed := strings.ToLower(strings.TrimSpace(name))
	for _, def := range resolved.Discovered {
		if def.Kind != config.DefinitionSkill {
			continue
		}
		if strings.EqualFold(def.ID, proposed) {
			return skillConflict(fmt.Sprintf("a skill named %q already exists", def.ID))
		}
	}
	return nil
}

// skillWriteSpec validates a write request onto a file spec.
func skillWriteSpec(req *protocol.SkillDefinitionWriteRequest) (definition.SkillFileSpec, error) {
	if req == nil {
		return definition.SkillFileSpec{}, skillInvalid("a request body is required")
	}
	spec := definition.SkillFileSpec{
		Name:        strings.TrimSpace(req.Name),
		Description: strings.TrimSpace(req.Description),
		Body:        strings.TrimSpace(req.Body),
	}
	if err := definition.CheckSkillName(spec.Name); err != nil {
		return definition.SkillFileSpec{}, skillInvalid(err.Error())
	}
	if spec.Description == "" {
		return definition.SkillFileSpec{}, skillInvalid("a skill needs a description")
	}
	if spec.Body == "" {
		return definition.SkillFileSpec{}, skillInvalid("a skill needs a body")
	}
	return spec, nil
}

// renderSkill renders and parses back one file's content, so a renderer
// regression cannot persist an unparseable skill.
func renderSkill(spec definition.SkillFileSpec, skillsDir string, scope config.Scope) (string, string, string, error) {
	markdown, err := definition.RenderSkillMarkdown(spec)
	if err != nil {
		return "", "", "", skillInvalid(err.Error())
	}
	id := definition.SkillDirName(spec.Name)
	target := filepath.Join(skillsDir, id, definition.SkillFileName)
	def := config.Definition{
		ID:    id,
		Kind:  config.DefinitionSkill,
		Scope: scope,
		Path:  target,
	}
	if !definition.ValidateSkill(def, []byte(markdown)) {
		return "", "", "", apierr.New(http.StatusInternalServerError, apierr.TypeInternal,
			"skill_definition_invalid", "the rendered skill definition does not parse")
	}
	return markdown, target, id, nil
}
