// Package contextsnapshot resolves the workspace context a step runs under:
// the selected agent profile, the system prefix, the permitted skill catalog,
// and the command definitions.
//
// It is the composition point between configuration resolution and the agent
// runtime. The runtime asks for one snapshot per step (with the turn's command
// ID on every step of a command-expanded item); a configuration, session
// agent/model, instruction, skill, or permission edit therefore applies to the
// next step, never to a step or retry attempt already in progress.
package contextsnapshot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"sync"

	commandpkg "github.com/ijkzen/artemis/internal/command"
	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/definition"
	"github.com/ijkzen/artemis/internal/instruction"
	"github.com/ijkzen/artemis/internal/memory"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/skill"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
)

// Options configures a Manager.
type Options struct {
	Store *state.Store
	// Config resolves the workspace's merged configuration. Nil uses the
	// built-in defaults.
	Config interface {
		Resolve(root string) *config.Resolved
	}
	// Home and ConfigHome are the global instruction and definition roots.
	Home       string
	ConfigHome string
	// Fetch reads configured instruction and skill URLs. Nil disables URL
	// sources with a diagnostic.
	Fetch func(ctx context.Context, url string) ([]byte, error)
	// ModelResolver applies catalog selection precedence and returns the
	// exact model plus its limits. Nil leaves the configured reference as-is.
	ModelResolver func(ctx context.Context, req ModelRequest) (ModelSelection, error)
	// Logger receives diagnostic events. Nil means slog.Default.
	Logger *slog.Logger
}

// ModelRequest names the selection inputs a step resolution provides. Slots
// map onto catalog.Resolve's precedence (Override, AgentModel, SessionModel,
// ConfigDefault); this package places the session's own non-empty pair (or a
// turn command's model override) in Override so a manual session pair always
// outranks the profile's default pair, while the profile's model and thought
// level arrive already fused as one variant reference in AgentModel.
// HighestDefaultEffort asks for the fallback model's highest reasoning variant
// only when every reference slot above is empty (pure catalog fallback); it is
// never set for auxiliary profiles such as title generation.
type ModelRequest struct {
	WorkspaceID          string
	Override             string
	AgentModel           string
	SessionModel         string
	DefaultModel         string
	HighestDefaultEffort bool
}

// ModelSelection is the exact model a step pins and the limits its context
// budget uses.
type ModelSelection struct {
	Model         string
	ContextWindow int64
	OutputLimit   int64
}

// Manager resolves turn contexts.
type Manager struct {
	opts Options
	// sessionNonces caches one random untrusted-tag nonce per session ID so the
	// system prefix stays byte-identical across steps of a live session (prompt
	// cache friendly). Nonces are never exposed in child environments.
	sessionNonces sync.Map
}

// New returns a manager.
func New(opts Options) *Manager {
	if opts.Home == "" {
		opts.Home, _ = os.UserHomeDir()
	}
	if opts.ConfigHome == "" {
		if dir, err := os.UserConfigDir(); err == nil {
			opts.ConfigHome = filepath.Join(dir, "artemis")
		}
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &Manager{opts: opts}
}

// Snapshot is one resolved workspace context.
type Snapshot struct {
	Agent definition.Agent
	Model string
	// ContextWindow and OutputLimit are the selected model's limits.
	ContextWindow int64
	OutputLimit   int64
	Prefix        *instruction.Prefix
	// MemoryRoots lists the [user, host, project] memory roots for root
	// sessions (nil for child sessions). Injected into tool environments
	// and the request-only memory tail reminder.
	MemoryRoots []string
	MemoryNonce string
	// AdditionalDirectories are the project roots other than the session's
	// cwd (worktree-mapped for worktree sessions) that this snapshot loaded
	// definitions from and that tool jails trust as writable roots.
	AdditionalDirectories []string
	Skills                *skill.Manager
	// DenyTools is the profile's deny list plus every tool whose permission
	// action is wholly denied.
	DenyTools []string
	Commands  map[string]definition.Command
	// Diagnostics are the definition and instruction findings. Configuration
	// diagnostics stay on the config revision.
	Diagnostics []config.Diagnostic
}

// ErrUnknownCommand reports a command ID outside the resolved set.
var ErrUnknownCommand = errors.New("contextsnapshot: unknown command")

// Expansion is one expanded command. The prompt is admitted at the inbox
// tail; the definition supplies the agent and model override the turn pins.
type Expansion struct {
	Prompt  string
	Command definition.Command
}

// ExpandCommand expands one command template into a prompt. The caller admits
// the result to the inbox tail; it never changes the pinned prefix. The
// returned command carries the agent and model override the caller applies to
// the turn.
func (s *Snapshot) ExpandCommand(ctx context.Context, id, arguments string, opts commandpkg.Options) (*Expansion, error) {
	command, ok := s.Commands[id]
	if !ok {
		return nil, ErrUnknownCommand
	}
	opts.Arguments = arguments
	prompt, err := commandpkg.Expand(ctx, command.Template, opts)
	if err != nil {
		return nil, err
	}
	return &Expansion{Prompt: prompt, Command: command}, nil
}

// ToolSkills adapts the pinned skill catalog to the skill tool.
func (s *Snapshot) ToolSkills() tool.SkillStore {
	if s.Skills == nil {
		return nil
	}
	return &toolSkills{manager: s.Skills}
}

type toolSkills struct {
	manager *skill.Manager
}

func (t *toolSkills) Lookup(id string) (tool.SkillInfo, bool) {
	found, ok := t.manager.Lookup(id)
	if !ok {
		return tool.SkillInfo{}, false
	}
	return tool.SkillInfo{ID: found.ID, Name: found.Name, Description: found.Description}, true
}

func (t *toolSkills) Activate(ctx context.Context, sessionID, id string) (*tool.SkillActivation, error) {
	activation, err := t.manager.Activate(ctx, sessionID, id)
	if err != nil {
		return nil, err
	}
	return &tool.SkillActivation{
		ID:            activation.Skill.ID,
		Name:          activation.Skill.Name,
		Body:          activation.Skill.Body,
		BaseDir:       activation.Skill.BaseDir,
		Paths:         activation.Skill.Paths,
		AlreadyActive: activation.AlreadyActive,
	}, nil
}

// ResolveRequest names the session work a snapshot is resolved for. CommandID
// is the command whose expansion produced the turn's prompt; its agent and
// model override the session's selection for every step of this turn only.
// An ordinary
// prompt leaves it empty. AgentID selects an auxiliary profile such as title
// instead of the session or command profile.
type ResolveRequest struct {
	SessionID   string
	WorkspaceID string
	CommandID   string
	AgentID     string
}

// Resolve builds the snapshot for one session step.
func (m *Manager) Resolve(ctx context.Context, req ResolveRequest) (*Snapshot, error) {
	session, err := m.opts.Store.GetSession(ctx, req.SessionID)
	if err != nil {
		return nil, err
	}
	workspace, err := m.opts.Store.GetWorkspace(ctx, req.WorkspaceID)
	if err != nil {
		return nil, err
	}
	additional, err := m.opts.Store.SessionAdditionalDirectories(ctx, workspace, session)
	if err != nil {
		return nil, err
	}
	resolved, set := m.loadDefinitionsWithAdditional(ctx, workspace.Root, additional)
	settings := resolved.Settings
	// A command may name the profile and model its turn runs under; the
	// override applies to this turn only, never to the session.
	command, hasCommand := set.Commands[req.CommandID]
	agentID := session.AgentID
	if req.AgentID != "" {
		agentID = req.AgentID
	} else if hasCommand && command.Agent != "" {
		agentID = command.Agent
	}
	agent, agentDiagnostics := selectAgent(set, agentID)
	mr := modelRequestFor(session, agent, settings, commandModel(command, hasCommand), req.AgentID != "")
	mr.WorkspaceID = req.WorkspaceID
	model := firstNonEmpty(mr.Override, mr.AgentModel, mr.SessionModel, mr.DefaultModel)
	if model == "" {
		model = "default"
	}
	var contextWindow, outputLimit int64
	if m.opts.ModelResolver != nil {
		selection, err := m.opts.ModelResolver(ctx, mr)
		if err != nil {
			return nil, err
		}
		model = selection.Model
		contextWindow = selection.ContextWindow
		outputLimit = selection.OutputLimit
	}
	evaluator := evaluatorFor(settings, agent)
	permitted := permittedSkills(set, evaluator, agent)
	catalog := make([]instruction.SkillCatalog, 0, len(permitted))
	for _, item := range permitted {
		catalog = append(catalog, instruction.SkillCatalog{
			ID: item.ID, Name: item.Name, Description: item.Description,
		})
	}
	nonce := m.sessionNonce(req.SessionID)
	var envAdditional []string
	if session.ParentID == "" && session.Depth == 0 {
		envAdditional = additional
	}
	prefix := instruction.Build(ctx, instruction.Options{
		Home:                         m.opts.Home,
		ConfigHome:                   m.opts.ConfigHome,
		Root:                         workspace.Root,
		SessionDir:                   session.Directory,
		AdditionalWorkingDirectories: envAdditional,
		AgentPrompt:                  agent.Prompt,
		Instructions:                 settings.Instructions,
		Fetch:                        m.opts.Fetch,
		MCPServers:                   enabledMCPNames(settings),
		Skills:                       catalog,
		AgentID:                      agent.ID,
		Model:                        model,
		Nonce:                        nonce,
	})
	var memoryRoots []string
	if session.ParentID == "" && session.Depth == 0 {
		raw := memory.RootsFor(m.opts.Store.Dir, workspace.ID)
		for _, r := range raw.List() {
			if err := memory.EnsureRoot(r); err != nil {
				m.opts.Logger.Debug("contextsnapshot: memory root create failed", "root", r, "error", err)
			}
		}
		sr := memory.CanonicalScopeRoots(raw)
		prefix.Text += "\n" + memory.MainSystemPrompt(sr)
		memoryRoots = sr.List()
	}
	diagnostics := append([]config.Diagnostic(nil), set.Diagnostics...)
	diagnostics = append(diagnostics, prefix.Diagnostics...)
	diagnostics = append(diagnostics, agentDiagnostics...)
	return &Snapshot{
		Agent:                 agent,
		Model:                 model,
		ContextWindow:         contextWindow,
		OutputLimit:           outputLimit,
		Prefix:                prefix,
		MemoryRoots:           memoryRoots,
		MemoryNonce:           nonce,
		AdditionalDirectories: additional,
		Skills:                skill.New(m.opts.Store, permitted),
		DenyTools:             deniedTools(agent, evaluator),
		Commands:              set.Commands,
		Diagnostics:           diagnostics,
	}, nil
}

// loadDefinitions resolves a workspace's configuration and loads its
// definition catalog: the agents, commands, and skills the session's steps
// resolve and the API lists read.
func (m *Manager) loadDefinitions(ctx context.Context, root string) (*config.Resolved, *definition.Set) {
	return m.loadDefinitionsWithAdditional(ctx, root, nil)
}

// loadDefinitionsWithAdditional merges namespaced skill/agent/command
// definitions from additional working directories on top of the primary
// workspace root's catalog. Project settings (permissions, MCP, hooks,
// providers, instructions, inline agents/commands) still come only from root.
func (m *Manager) loadDefinitionsWithAdditional(ctx context.Context, root string, additional []string) (*config.Resolved, *definition.Set) {
	resolved := m.resolveConfig(root)
	settings := resolved.Settings
	defs := make([]config.Definition, 0, len(settings.Definitions))
	defs = append(defs, settings.Definitions...)
	if len(additional) > 0 {
		defs = append(defs, config.AdditionalProjectDefinitions(additional)...)
	}
	set := definition.Load(ctx, definition.Options{
		Home:        m.opts.Home,
		Root:        root,
		Settings:    settings,
		Definitions: defs,
		Fetch:       m.opts.Fetch,
	})
	return resolved, set
}

// SessionAdditionalDirectories resolves one session's additional working
// directories against its current workspace roots (never against roots of a
// different session with the same cwd in another project).
func (m *Manager) SessionAdditionalDirectories(ctx context.Context, workspaceID, sessionID string) ([]string, error) {
	workspace, err := m.opts.Store.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	if sessionID == "" {
		primary := workspace.Root
		return state.AdditionalDirectories(state.WorkspaceRootPaths(workspace), primary, "", ""), nil
	}
	session, err := m.opts.Store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if session.WorkspaceID != workspace.ID {
		return nil, fmt.Errorf("contextsnapshot: session %s does not belong to workspace %s", sessionID, workspaceID)
	}
	return m.opts.Store.SessionAdditionalDirectories(ctx, workspace, session)
}

// DefinitionsForSession loads the definition catalog visible to one session
// (or a draft at the project's primary root when sessionID is empty).
func (m *Manager) DefinitionsForSession(ctx context.Context, workspaceID, sessionID string) (*definition.Set, error) {
	workspace, err := m.opts.Store.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	additional, err := m.SessionAdditionalDirectories(ctx, workspaceID, sessionID)
	if err != nil {
		return nil, err
	}
	_, set := m.loadDefinitionsWithAdditional(ctx, workspace.Root, additional)
	return set, nil
}

// Definitions loads a workspace's definition catalog: the agents, commands,
// and skills the server's session work runs against, without the turn
// machinery a full Resolve pins. A workspace the store does not know is an
// error.
func (m *Manager) Definitions(ctx context.Context, workspaceID string) (*definition.Set, error) {
	workspace, err := m.opts.Store.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	_, set := m.loadDefinitions(ctx, workspace.Root)
	return set, nil
}

// commandModel returns a command's model override, or an empty string.
func commandModel(command definition.Command, ok bool) string {
	if !ok {
		return ""
	}
	return command.Model
}

func (m *Manager) resolveConfig(root string) *config.Resolved {
	if m.opts.Config != nil {
		return m.opts.Config.Resolve(root)
	}
	return &config.Resolved{Scope: config.ScopeGlobal, Settings: config.DefaultSettings()}
}

// selectAgent resolves the session's profile. A missing profile falls back
// to the built-in build profile (never the configured defaultAgent, which is
// ignored), with a diagnostic when a named profile was not found.
func selectAgent(set *definition.Set, sessionAgent string) (definition.Agent, []config.Diagnostic) {
	if agent, ok := set.Agents[sessionAgent]; ok {
		return agent, nil
	}
	fallback := set.Agents["build"]
	if sessionAgent == "" {
		return fallback, nil
	}
	return fallback, []config.Diagnostic{{
		Severity: config.SeverityWarning,
		Code:     definition.CodeDefinitionInvalid,
		Path:     "agents." + sessionAgent,
		Message:  "agent profile not found; the build profile applies",
	}}
}

// permittedSkills filters the catalog through the agent-layer and configured
// permission rules. A denied skill is never advertised or activatable.
func evaluatorFor(settings config.Settings, agent definition.Agent) *permission.Evaluator {
	return permission.NewEvaluator(permission.Config{
		Global:   rules(settings.Permissions),
		Agent:    agent.Rules,
		Policies: policies(settings.Policies),
	})
}

func permittedSkills(set *definition.Set, evaluator *permission.Evaluator, agent definition.Agent) []definition.Skill {
	if !agent.AllowSkills {
		return nil
	}
	ids := make([]string, 0, len(set.Skills))
	for id := range set.Skills {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]definition.Skill, 0, len(ids))
	for _, id := range ids {
		evaluation := evaluator.Evaluate(permission.ActionSkill, []string{id}, false)
		if evaluation.Effect == permission.Deny {
			continue
		}
		out = append(out, set.Skills[id])
	}
	return out
}

func rules(configured []config.Rule) []permission.Rule {
	out := make([]permission.Rule, 0, len(configured))
	for _, rule := range configured {
		out = append(out, permission.Rule{
			Action:   rule.Action,
			Resource: rule.Resource,
			Effect:   permission.Effect(rule.Effect),
			Layer:    permission.LayerGlobal,
		})
	}
	return out
}

// toolActions maps a built-in tool to the permission action it consults.
var toolActions = map[string]string{
	"read":          permission.ActionRead,
	"write":         permission.ActionEdit,
	"edit":          permission.ActionEdit,
	"patch":         permission.ActionEdit,
	"glob":          permission.ActionGlob,
	"grep":          permission.ActionGrep,
	"bash":          permission.ActionShell,
	"question":      permission.ActionQuestion,
	"todo":          permission.ActionTodo,
	"task":          permission.ActionSubagent,
	"skill":         permission.ActionSkill,
	"CronCreate":    permission.ActionAutomationCreate,
	"CronUpdate":    permission.ActionAutomationUpdate,
	"CronList":      permission.ActionAutomationRead,
	"CronDelete":    permission.ActionAutomationDelete,
	"CronPauseSelf": permission.ActionAutomationPause,
}

// deniedTools returns the profile's deny list plus every tool whose action is
// denied for every resource. A resource-specific rule does not hide the tool;
// the gate still asks per call.
func deniedTools(agent definition.Agent, evaluator *permission.Evaluator) []string {
	denied := append([]string(nil), agent.DenyTools...)
	for _, name := range denied {
		if name == "*" {
			return denied
		}
	}
	readDenied := evaluator.WhollyDenied(permission.ActionRead)
	for name, action := range toolActions {
		if evaluator.WhollyDenied(action) || (readDenied && (name == "glob" || name == "grep")) {
			denied = append(denied, name)
		}
	}
	sort.Strings(denied)
	return denied
}

// ToolPermissionAction maps a built-in tool name to the permission action it
// consults. The second return is false for tools outside that fixed mapping
// (such as workspace MCP tools).
func ToolPermissionAction(name string) (string, bool) {
	action, ok := toolActions[name]
	return action, ok
}

// ToolProfileFilter returns the derived deny list and permission evaluator a
// normal turn of this profile resolves through — the exact derivation Resolve
// applies before handing tools to the runtime's profile filter.
func ToolProfileFilter(settings config.Settings, agent definition.Agent) ([]string, *permission.Evaluator) {
	evaluator := evaluatorFor(settings, agent)
	return deniedTools(agent, evaluator), evaluator
}

// HomeDir returns the resolved user home directory turn contexts use.
func (m *Manager) HomeDir() string {
	if m == nil {
		return ""
	}
	return m.opts.Home
}

func policies(configured []config.Policy) []permission.Policy {
	out := make([]permission.Policy, 0, len(configured))
	for _, policy := range configured {
		out = append(out, permission.Policy{
			Action:   policy.Action,
			Resource: policy.Resource,
			Effect:   permission.Effect(policy.Effect),
		})
	}
	return out
}

// modelRequestFor maps the session's model inputs onto the ModelRequest slots
// without mixing pairs. A non-auxiliary session with a non-empty session.Model
// (a manual pick, the project pair seeded at creation, or a subagent pin) puts
// it in Override so catalog.Resolve and the legacy fallback both choose that
// pair's own variant and never reach the profile's AgentModel/thoughtLevel.
// A session with an empty session.Model (never manually selected) falls to the
// profile's default pair and then config default.
func modelRequestFor(session *state.Session, agent definition.Agent, settings config.Settings, command string, aux bool) ModelRequest {
	if aux {
		return ModelRequest{
			AgentModel:   agent.ModelReference(),
			SessionModel: session.Model,
			DefaultModel: settings.Model,
		}
	}
	return ModelRequest{
		Override:             firstNonEmpty(command, session.Model),
		AgentModel:           agent.ModelReference(),
		SessionModel:         session.Model,
		DefaultModel:         settings.Model,
		HighestDefaultEffort: true,
	}
}

// SessionModelRequest builds the model request for work outside a turn
// context, such as manual compaction, context-window lookup, or the parent
// model fallback for a subagent. It uses the same pair and precedence rules as
// Resolve so those callers and the turn never disagree.
func (m *Manager) SessionModelRequest(ctx context.Context, sessionID, workspaceID string) (ModelRequest, error) {
	session, err := m.opts.Store.GetSession(ctx, sessionID)
	if err != nil {
		return ModelRequest{}, err
	}
	workspace, err := m.opts.Store.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return ModelRequest{}, err
	}
	additional, err := m.opts.Store.SessionAdditionalDirectories(ctx, workspace, session)
	if err != nil {
		return ModelRequest{}, err
	}
	resolved, set := m.loadDefinitionsWithAdditional(ctx, workspace.Root, additional)
	settings := resolved.Settings
	agent, _ := selectAgent(set, session.AgentID)
	mr := modelRequestFor(session, agent, settings, "", false)
	mr.WorkspaceID = workspaceID
	return mr, nil
}

// EffectiveModel resolves the exact model + thought-level pair reference
// (`provider/model` or `provider/model#variant`) a non-command turn would run:
// for an existing sessionID it uses that session's own agent and session.model
// rules; for an empty sessionID it resolves a new draft whose model is unset
// and whose profile is draftAgent. It shares modelRequestFor and ModelResolver
// with Resolve so the composer chip reading this never diverges from the turn.
func (m *Manager) EffectiveModel(ctx context.Context, sessionID, workspaceID, draftAgent string) (string, error) {
	var session *state.Session
	if sessionID != "" {
		s, err := m.opts.Store.GetSession(ctx, sessionID)
		if err != nil {
			return "", err
		}
		session = s
	} else {
		session = &state.Session{WorkspaceID: workspaceID}
	}
	workspace, err := m.opts.Store.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return "", err
	}
	additional, err := m.opts.Store.SessionAdditionalDirectories(ctx, workspace, session)
	if err != nil {
		return "", err
	}
	resolved, set := m.loadDefinitionsWithAdditional(ctx, workspace.Root, additional)
	settings := resolved.Settings
	agentID := draftAgent
	if sessionID != "" {
		agentID = session.AgentID
	}
	agent, _ := selectAgent(set, agentID)
	mr := modelRequestFor(session, agent, settings, "", false)
	mr.WorkspaceID = workspaceID
	if m.opts.ModelResolver != nil {
		selection, err := m.opts.ModelResolver(ctx, mr)
		if err != nil {
			return "", err
		}
		return selection.Model, nil
	}
	model := firstNonEmpty(mr.Override, mr.AgentModel, mr.SessionModel, mr.DefaultModel)
	if model == "" {
		model = "default"
	}
	return model, nil
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// enabledMCPNames returns the MCP servers that may run, in name order. A
// server is off only when its declaration explicitly says so; an absent
// `enabled` key leaves both global and project servers on, which is the
// auto-connect default.
func enabledMCPNames(settings config.Settings) []string {
	names := make([]string, 0, len(settings.MCP))
	for name, server := range settings.MCP {
		if !server.EnabledSet || server.Enabled {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func (m *Manager) sessionNonce(sessionID string) string {
	candidate := instruction.NewNonce()
	actual, _ := m.sessionNonces.LoadOrStore(sessionID, candidate)
	return actual.(string)
}

// SessionNonce returns the stable per-session untrusted-tag nonce.
func (m *Manager) SessionNonce(sessionID string) string { return m.sessionNonce(sessionID) }
