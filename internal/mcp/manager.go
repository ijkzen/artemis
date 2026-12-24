package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"

	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/state"
)

// Workspace caps. They bound the process and network footprint of one
// workspace's integrations.
const (
	// MaxServersPerWorkspace bounds the declared servers of one workspace.
	MaxServersPerWorkspace = 16
	// MaxToolsPerTurn bounds the model-visible MCP tools of one turn; beyond
	// it tools are dropped in ascending model name order.
	MaxToolsPerTurn = 128
)

// Source names where a server declaration came from.
type Source string

// Server sources.
const (
	// SourceGlobal is the user's own configuration. A global server connects
	// automatically unless it is disabled.
	SourceGlobal Source = "global"
	// SourceProject is a repository's configuration. It starts disabled and
	// needs a recorded enable whose target hash covers its command or URL.
	SourceProject Source = "project"
)

// State is one server's connection state.
type State string

// Server states.
const (
	// StateDisabled reports a configured server that is switched off.
	StateDisabled State = "disabled"
	// StateNeedsApproval reports a project-declared server with no recorded
	// enable, or one whose command or URL changed since the enable.
	StateNeedsApproval State = "needs_approval"
	// StateConnecting reports a connection in progress.
	StateConnecting State = "connecting"
	// StateReady reports a connected server whose tools are usable.
	StateReady State = "ready"
	// StateFailed reports a server that could not connect. Its tools are
	// unavailable until a reconnect succeeds.
	StateFailed State = "failed"
)

// ManagerServer is one configured server together with its source.
type ManagerServer struct {
	Config ServerConfig
	Source Source
	// Disabled is the switch a global declaration's `enabled: false` sets. A
	// disabled server never connects and a disconnect records it until an
	// explicit connect or a restart. A project server ignores it: it waits for
	// a recorded enable instead, because its declaration is not user
	// authority.
	Disabled bool
}

// ToolStatus is one tool in a status listing.
type ToolStatus struct {
	// Name is the server's own tool name.
	Name string
	// ModelName is the provider-safe name the model sees.
	ModelName string
	// Description is the definition's description.
	Description string
	// DefinitionHash is the pinned hash.
	DefinitionHash string
	// Changed reports that the advertised definition differs from the
	// approved one.
	Changed bool
	// ReadOnly is the untrusted hint, for display only.
	ReadOnly bool
}

// ServerStatus is one server's observable state. It never carries a header
// value, an environment value, or a credential.
type ServerStatus struct {
	Name            string
	Source          Source
	State           State
	Error           string
	ProtocolVersion string
	// DeclaredProtocolVersion is the configured protocol revision, as the
	// write request carried it. Empty negotiates automatically.
	DeclaredProtocolVersion string
	// Isolation is the configured process sharing, as the write request
	// carried it. Empty keeps one process per session.
	Isolation string
	// Command is a stdio server's exact argv, element by element: what the
	// user must see before enabling a project-declared server.
	Command []string
	// URL is an HTTP server's exact endpoint.
	URL   string
	Tools []ToolStatus
	// OmittedTools counts tools dropped beyond MaxToolsPerServer.
	OmittedTools int
	// ResourcesKnown reports whether the last listing returned entries.
	ResourcesKnown bool
	// TargetHash is the hash a project server must be enabled for. It is set
	// only while the server waits for an enable, so a client can echo it back.
	TargetHash string
	// Diagnostics is the captured stderr tail. It is diagnostic only and never
	// reaches the model.
	Diagnostics string
}

// CallableTool is one ready server's tool, ready to answer a call.
type CallableTool struct {
	// Server is the configured server name.
	Server string
	// Tool is the advertised definition.
	Tool Tool
	// Changed reports that the definition changed after it was approved, so
	// the next call asks again.
	Changed bool
}

// liveServer is one managed server's connection and recorded state.
type liveServer struct {
	cfg ManagerServer
	// off is the process-local switch a disconnect recorded. It is not part
	// of the declaration: a configuration refresh must neither clear it nor
	// drop the server's trust state, and only an explicit connect or a
	// restart ends it.
	off bool
	// override records that a manual connect started a server whose own
	// declaration switches it off. Like off it lasts for this process only,
	// and a restart re-derives the declaration's switch.
	override bool
	// connecting guards one in-flight connect of this server.
	connecting bool
	state      State
	err        string
	conn       *Conn
	target     string
	// pins is the last recorded pin per server\x00tool.
	pins map[string]state.MCPToolPin
	// announced is the tool set the last live connection presented, by name
	// and definition hash; announcedResources its sorted resource URIs. A
	// replacement connection diffs against them, and a first connection
	// records without a delta. Nil means nothing announced yet.
	announced          map[string]string
	announcedResources []string
}

// Manager owns every MCP connection of one server process, keyed by
// workspace. It is safe for concurrent use.
type Manager struct {
	opts ManagerOptions
	log  *slog.Logger

	mu     sync.RWMutex
	spaces map[string]map[string]*liveServer
	closed bool
}

// StatusReport is one recorded transition's publishable facts: the shape the
// transient status event carries, without trust state or tool detail.
type StatusReport struct {
	State           State
	Err             string
	ProtocolVersion string
	ToolCount       int
}

// StatusChange is one replacement connection's tool and resource deltas
// against the connection it replaced. Added, Removed, and Changed name tools;
// any resource-list difference collapses into one flag.
type StatusChange struct {
	Added            []string
	Removed          []string
	Changed          []string
	ResourcesChanged bool
}

// ManagerOptions configures a manager.
type ManagerOptions struct {
	// Store persists tool-definition pins and project-server enables. Nil
	// keeps no trust state: every tool then reports changed.
	Store *state.Store
	// Logger receives lifecycle messages. Nil means slog.Default.
	Logger *slog.Logger
	// ConnectOptions configure every connection; ConnectOptions.Logger is
	// replaced by the manager's logger.
	ConnectOptions ConnectOptions
	// WorkspaceRoot resolves a workspace's canonical root, which is the stdio
	// working directory when the configuration names none. Nil leaves the
	// process working directory.
	WorkspaceRoot func(ctx context.Context, workspaceID string) (string, error)
	// OnStatus receives every recorded state transition, with the tool and
	// resource deltas a replacement connection presents against the one it
	// replaced. A first connection reports no delta: its status event already
	// carries the initial set. The callback runs outside the manager's locks,
	// so it must not call back into the manager. Nil disables the reports.
	OnStatus func(workspaceID, server string, report StatusReport, change StatusChange)
}

// NewManager returns a manager.
func NewManager(opts ManagerOptions) *Manager {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Manager{opts: opts, log: logger, spaces: map[string]map[string]*liveServer{}}
}

// Configure replaces one workspace's server set. A server whose declaration is
// unchanged keeps its connection and trust state; a changed or removed server
// is disconnected and its recorded trust is dropped — the pins and the saved
// rules its tools earned — because the user approved a different command or
// URL. Configure never connects; ConnectWorkspace does.
func (m *Manager) Configure(ctx context.Context, workspaceID string, globals []ServerConfig, projects []ManagerServer) error {
	if len(globals)+len(projects) > MaxServersPerWorkspace {
		return fmt.Errorf("mcp: a workspace may declare at most %d servers", MaxServersPerWorkspace)
	}
	next := make(map[string]*liveServer, len(globals)+len(projects))
	for _, cfg := range globals {
		next[cfg.Name] = &liveServer{
			cfg: ManagerServer{Config: cfg, Source: SourceGlobal, Disabled: cfg.Disabled},
		}
	}
	for _, server := range projects {
		server.Source = SourceProject
		// A project server's own `enabled` is not an authority signal: the
		// recorded enable is.
		server.Disabled = false
		next[server.Config.Name] = &liveServer{cfg: server}
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return errors.New("mcp: manager is closed")
	}
	existing := m.spaces[workspaceID]
	merged := make(map[string]*liveServer, len(next))
	var stale []*liveServer
	var switched []*liveServer
	for name, live := range next {
		previous, ok := existing[name]
		if ok && sameTarget(previous.cfg, live.cfg) {
			// The same declaration: keep the connection, the trust state, and
			// the process-local switches. The declaration itself is refreshed,
			// so an edited `enabled` flag takes effect without touching the
			// pins the user approved for this target.
			wasDisabled := previous.cfg.Disabled
			previous.cfg = live.cfg
			merged[name] = previous
			if live.cfg.Disabled && !wasDisabled {
				// The document switched the server off. That is the durable
				// user decision, so it supersedes a manual connect recorded
				// earlier in this process.
				previous.override = false
				switched = append(switched, previous)
			}
			continue
		}
		if ok {
			stale = append(stale, previous)
		}
		// A server is not connected until ConnectWorkspace runs. A global
		// server waits as disabled (it will connect automatically); a project
		// server waits for an enable.
		live.state = StateDisabled
		if live.cfg.Source == SourceProject {
			live.state = StateNeedsApproval
		}
		merged[name] = live
	}
	for name, previous := range existing {
		if _, kept := next[name]; !kept {
			stale = append(stale, previous)
		}
	}
	m.spaces[workspaceID] = merged
	m.mu.Unlock()

	for _, previous := range switched {
		m.disconnect(previous)
		m.record(workspaceID, previous, StateDisabled, "", nil)
	}
	for _, previous := range stale {
		m.disconnect(previous)
		m.dropServerTrust(ctx, workspaceID, previous.cfg.Config.Name)
	}
	return nil
}

// dropServerTrust ends one server's recorded trust: its pins, the durable
// saved rules its tools earned, and the resource-read rules scoped to it. The
// read tool's checks carry the "<server>:" resource prefix and save
// "<server>:*", so those rules name this server's resources and a kept one
// would let reads of the re-pointed server continue without asking.
func (m *Manager) dropServerTrust(ctx context.Context, workspaceID, server string) {
	if m.opts.Store == nil {
		return
	}
	actions, err := m.recordedActions(ctx, workspaceID, server)
	if err != nil {
		// Without the recorded tool names the rules cannot be matched; the
		// resource-read rules and the pins still go.
		m.log.Warn("mcp: list pins of a dropped server", "server", server, "error", err)
	}
	if err := m.opts.Store.DeleteMCPServerTrust(ctx, workspaceID, server,
		permission.ActionMCPReadResource, server+":", actions); err != nil {
		m.log.Warn("mcp: clear the trust of a dropped server", "server", server, "error", err)
	}
}

// recordedActions lists a server's recorded pins and derives the model-visible
// tool names its saved rules were written under. The names are re-derived
// through the same deterministic naming the listing used.
func (m *Manager) recordedActions(ctx context.Context, workspaceID, server string) ([]string, error) {
	pins, err := m.opts.Store.ListMCPToolPins(ctx, workspaceID, server)
	if err != nil {
		return nil, err
	}
	pairs := make([]Pair, 0, len(pins))
	for _, pin := range pins {
		pairs = append(pairs, Pair{Server: server, Tool: pin.Tool})
	}
	names := AssignNames(pairs)
	actions := make([]string, 0, len(pins))
	for _, pin := range pins {
		if name := names[Pair{Server: server, Tool: pin.Tool}]; name != "" {
			actions = append(actions, name)
		}
	}
	return actions, nil
}

// sameTarget reports whether two declarations describe the same connection and
// trust state. The Disabled flag is deliberately absent: it is the document's
// own switch and the process-local one a disconnect records, and neither
// changes what the user approved. A switch edit is applied to the running
// server by Configure; it never resets the enable or the tool pins, which
// cover the command or URL that TargetHash carries.
func sameTarget(left, right ManagerServer) bool {
	if left.Source != right.Source {
		return false
	}
	return TargetHash(left.Config) == TargetHash(right.Config)
}

// TargetHash is what a project server's enable covers: its type, command, and
// URL. It deliberately excludes the environment, headers, and timeouts, so
// rotating a credential does not re-prompt while changing what will run does.
func TargetHash(cfg ServerConfig) string {
	payload := struct {
		Type    string   `json:"type"`
		Command []string `json:"command,omitempty"`
		URL     string   `json:"url,omitempty"`
	}{
		Type:    cfg.Type,
		Command: cfg.Command,
		URL:     cfg.URL,
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		encoded = []byte(cfg.Type + "\x00" + cfg.URL)
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// ConnectWorkspace brings every server of one workspace to its resting state.
// A global server connects unless it is disabled. A project server connects
// only when a recorded enable matches its target hash; otherwise it waits.
//
// A connection failure is recorded in the server's status and never fails its
// siblings or the caller: one broken integration must not stop a workspace
// from working. Only a store failure, which is not a server's own fault, is
// returned.
func (m *Manager) ConnectWorkspace(ctx context.Context, workspaceID string) error {
	m.mu.RLock()
	servers := m.spaces[workspaceID]
	names := make([]string, 0, len(servers))
	for name := range servers {
		names = append(names, name)
	}
	m.mu.RUnlock()
	sort.Strings(names)
	var firstErr error
	for _, name := range names {
		m.mu.RLock()
		live := m.spaces[workspaceID][name]
		m.mu.RUnlock()
		if live == nil {
			continue
		}
		if err := m.connectOne(ctx, workspaceID, live); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// ConnectAll connects every configured workspace.
func (m *Manager) ConnectAll(ctx context.Context) error {
	m.mu.RLock()
	workspaces := make([]string, 0, len(m.spaces))
	for workspaceID := range m.spaces {
		workspaces = append(workspaces, workspaceID)
	}
	m.mu.RUnlock()
	sort.Strings(workspaces)
	var firstErr error
	for _, workspaceID := range workspaces {
		if err := m.ConnectWorkspace(ctx, workspaceID); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// connectOne brings one server to its resting state.
func (m *Manager) connectOne(ctx context.Context, workspaceID string, live *liveServer) error {
	m.mu.RLock()
	cfg := live.cfg
	off := live.switchedOff()
	m.mu.RUnlock()
	if off {
		m.record(workspaceID, live, StateDisabled, "", nil)
		return nil
	}
	target := TargetHash(cfg.Config)
	if cfg.Source == SourceProject {
		approved := false
		if m.opts.Store != nil {
			record, err := m.opts.Store.GetMCPServerApproval(ctx, workspaceID, cfg.Config.Name)
			switch {
			case err == nil && record.TargetHash == target:
				approved = true
			case err != nil && !errors.Is(err, state.ErrNotFound):
				return err
			}
		}
		if !approved {
			m.mu.Lock()
			live.target = target
			m.mu.Unlock()
			m.record(workspaceID, live, StateNeedsApproval,
				"This project server needs an explicit enable before it may run.", nil)
			return nil
		}
	}
	m.record(workspaceID, live, StateConnecting, "", nil)
	return m.connectLive(ctx, workspaceID, live)
}

// connectLive opens one connection, records its state, and pins its tools.
func (m *Manager) connectLive(ctx context.Context, workspaceID string, live *liveServer) error {
	m.mu.Lock()
	if live.connecting || m.closed {
		m.mu.Unlock()
		return nil
	}
	live.connecting = true
	cfg := live.cfg.Config
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		live.connecting = false
		m.mu.Unlock()
	}()

	if cfg.Workdir == "" && cfg.Type == TypeStdio {
		cfg.Workdir = m.workspaceRoot(ctx, workspaceID)
	}
	opts := m.opts.ConnectOptions
	opts.Logger = m.log
	conn, err := Connect(ctx, cfg, opts)
	if err != nil {
		// A connection failure is the server's own state, not the caller's
		// failure: it is recorded and the workspace keeps working.
		message := boundedError(err)
		m.record(workspaceID, live, StateFailed, message, nil)
		m.log.Warn("mcp: connect failed", "server", cfg.Name, "workspace", workspaceID, "error", message)
		return nil
	}

	pins := map[string]state.MCPToolPin{}
	if m.opts.Store != nil {
		definitions := make([]state.MCPToolDefinition, 0, len(conn.Tools()))
		for _, tool := range conn.Tools() {
			definitions = append(definitions, state.MCPToolDefinition{Tool: tool.Name, Hash: tool.DefinitionHash})
		}
		recorded, err := m.opts.Store.SyncMCPToolPins(ctx, workspaceID, cfg.Name, definitions)
		if err != nil {
			m.log.Warn("mcp: record tool pins", "server", cfg.Name, "error", err)
		}
		for _, pin := range recorded {
			pins[pin.Server+"\x00"+pin.Tool] = pin
		}
	}

	m.record(workspaceID, live, StateReady, "", conn)
	m.mu.Lock()
	live.pins = pins
	live.target = ""
	m.mu.Unlock()
	m.log.Info("mcp: server ready", "server", cfg.Name, "workspace", workspaceID,
		"tools", len(conn.Tools()))
	return nil
}

// Enable records the explicit enable of a project server and connects it.
// expected must be the target the client was shown; a mismatch is refused, so
// a stale page cannot approve a command the user never saw.
func (m *Manager) Enable(ctx context.Context, workspaceID, name, expected string) (*ServerStatus, error) {
	m.mu.Lock()
	live := m.spaces[workspaceID][name]
	if live == nil {
		m.mu.Unlock()
		return nil, fmt.Errorf("mcp: unknown server %s", name)
	}
	if live.cfg.Source != SourceProject {
		m.mu.Unlock()
		return nil, fmt.Errorf("mcp: %s is configured globally and needs no enable", name)
	}
	target := TargetHash(live.cfg.Config)
	if expected == "" || expected != target {
		m.mu.Unlock()
		return nil, fmt.Errorf("mcp: the server declaration changed; enable it again")
	}
	m.mu.Unlock()

	if m.opts.Store == nil {
		return nil, errors.New("mcp: no approval store is configured")
	}
	if _, err := m.opts.Store.ApproveMCPServer(ctx, workspaceID, name, target); err != nil {
		return m.Server(workspaceID, name), err
	}
	err := m.connectLive(ctx, workspaceID, live)
	return m.Server(workspaceID, name), err
}

// Disable switches a server off and disconnects it. It changes no
// configuration. A global server records the off switch as process state, and
// Connect brings it back without a restart; a configuration refresh keeps the
// switch and the server's trust state. A project server loses its recorded
// enable, so it returns to a pending state instead of reconnecting at the next
// turn.
func (m *Manager) Disable(ctx context.Context, workspaceID, name string) error {
	m.mu.Lock()
	live := m.spaces[workspaceID][name]
	if live == nil {
		m.mu.Unlock()
		return fmt.Errorf("mcp: unknown server %s", name)
	}
	project := live.cfg.Source == SourceProject
	target := TargetHash(live.cfg.Config)
	if project {
		// A project server is gated by its recorded enable, not by a switch;
		// its declaration's flag is never user authority.
	} else {
		live.off = true
	}
	live.override = false
	m.mu.Unlock()
	m.disconnect(live)
	if project && m.opts.Store != nil {
		if err := m.opts.Store.DeleteMCPServerApproval(ctx, workspaceID, name); err != nil {
			return err
		}
		m.mu.Lock()
		live.target = target
		m.mu.Unlock()
		m.record(workspaceID, live, StateNeedsApproval,
			"This project server needs an explicit enable before it may run.", nil)
		return nil
	}
	m.record(workspaceID, live, StateDisabled, "", nil)
	return nil
}

// Connect connects a server that is not waiting for an enable, clearing the
// process-local off switch a disconnect recorded. It is the manual connect for
// a global server and a reconnect for a ready one; a project server that
// needs an enable must use Enable instead.
func (m *Manager) Connect(ctx context.Context, workspaceID, name string) (*ServerStatus, error) {
	m.mu.RLock()
	live := m.spaces[workspaceID][name]
	var cfg ManagerServer
	if live != nil {
		cfg = live.cfg
	}
	m.mu.RUnlock()
	if live == nil {
		return nil, fmt.Errorf("mcp: unknown server %s", name)
	}
	if cfg.Source == SourceProject && !m.projectEnabled(ctx, workspaceID, cfg) {
		return m.Server(workspaceID, name), nil
	}
	m.mu.Lock()
	live.off = false
	// A manual connect starts a server the declaration itself switches off
	// for this process; the declaration is untouched, so a restart falls back
	// to it.
	live.override = cfg.Disabled
	m.mu.Unlock()
	m.disconnect(live)
	err := m.connectOne(ctx, workspaceID, live)
	return m.Server(workspaceID, name), err
}

// projectEnabled reports whether a project server's recorded enable still
// matches its declaration. cfg is the caller's snapshot, so the store lookup
// judges the declaration the caller saw.
func (m *Manager) projectEnabled(ctx context.Context, workspaceID string, cfg ManagerServer) bool {
	if m.opts.Store == nil {
		return false
	}
	record, err := m.opts.Store.GetMCPServerApproval(ctx, workspaceID, cfg.Config.Name)
	return err == nil && record.TargetHash == TargetHash(cfg.Config)
}

// Remove drops a project server's approval and pins, returning it to a pending
// state. A globally configured server cannot be removed here.
func (m *Manager) Remove(ctx context.Context, workspaceID, name string) error {
	m.mu.Lock()
	live := m.spaces[workspaceID][name]
	if live == nil {
		m.mu.Unlock()
		return fmt.Errorf("mcp: unknown server %s", name)
	}
	if live.cfg.Source != SourceProject {
		m.mu.Unlock()
		return fmt.Errorf("mcp: %s is managed by global configuration", name)
	}
	target := TargetHash(live.cfg.Config)
	m.mu.Unlock()
	m.disconnect(live)
	if m.opts.Store != nil {
		if err := m.opts.Store.DeleteMCPServerApproval(ctx, workspaceID, name); err != nil {
			return err
		}
		// The recorded pins go with the approval, and so do the durable saved
		// rules the tools earned and the resource reads saved under this
		// server: a re-enabled server asks for its tools and its reads again
		// instead of executing under the removed approval.
		actions, err := m.recordedActions(ctx, workspaceID, name)
		if err != nil {
			return err
		}
		if err := m.opts.Store.DeleteMCPServerTrust(ctx, workspaceID, name,
			permission.ActionMCPReadResource, name+":", actions); err != nil {
			return err
		}
	}
	m.mu.Lock()
	live.target = target
	live.pins = nil
	m.mu.Unlock()
	m.record(workspaceID, live, StateNeedsApproval,
		"This project server needs an explicit enable before it may run.", nil)
	return nil
}

// Reconnect disconnects one server and connects it again, re-listing its
// tools. It is the tool-list refresh, not the manual connect: a server that is
// switched off or waiting for an enable stays as it is.
func (m *Manager) Reconnect(ctx context.Context, workspaceID, name string) (*ServerStatus, error) {
	m.mu.RLock()
	live := m.spaces[workspaceID][name]
	off := live != nil && live.switchedOff()
	m.mu.RUnlock()
	if live == nil {
		return nil, fmt.Errorf("mcp: unknown server %s", name)
	}
	if off {
		return m.Server(workspaceID, name), nil
	}
	m.disconnect(live)
	err := m.connectOne(ctx, workspaceID, live)
	return m.Server(workspaceID, name), err
}

// switchedOff reports whether the off switches block a connect: the
// process-local disconnect a user recorded, or the declaration's own
// `enabled: false`, unless a manual connect overrode the declaration for this
// process. Callers hold the manager lock.
func (live *liveServer) switchedOff() bool {
	return live.off || (live.cfg.Disabled && !live.override)
}

// Server returns one server's status, or nil when the workspace does not
// declare it.
func (m *Manager) Server(workspaceID, name string) *ServerStatus {
	m.mu.RLock()
	live := m.spaces[workspaceID][name]
	m.mu.RUnlock()
	if live == nil {
		return nil
	}
	return m.statusOf(live)
}

// Servers returns every server status of one workspace in name order.
func (m *Manager) Servers(workspaceID string) []ServerStatus {
	m.mu.RLock()
	names := make([]string, 0, len(m.spaces[workspaceID]))
	for name := range m.spaces[workspaceID] {
		names = append(names, name)
	}
	m.mu.RUnlock()
	sort.Strings(names)
	out := make([]ServerStatus, 0, len(names))
	for _, name := range names {
		if status := m.Server(workspaceID, name); status != nil {
			out = append(out, *status)
		}
	}
	return out
}

// Tools returns every ready server's tools for one workspace in ascending
// model-name order, capped at MaxToolsPerTurn. A disabled, pending, or failed
// server contributes nothing.
func (m *Manager) Tools(workspaceID string) []CallableTool {
	m.mu.RLock()
	out := make([]CallableTool, 0, 8)
	for _, live := range m.spaces[workspaceID] {
		if live.state != StateReady || live.conn == nil {
			continue
		}
		for _, tool := range live.conn.Tools() {
			pin := live.pins[live.cfg.Config.Name+"\x00"+tool.Name]
			out = append(out, CallableTool{
				Server:  live.cfg.Config.Name,
				Tool:    tool,
				Changed: pin.ChangedMs != 0,
			})
		}
	}
	m.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Tool.ModelName != out[j].Tool.ModelName {
			return out[i].Tool.ModelName < out[j].Tool.ModelName
		}
		return out[i].Server < out[j].Server
	})
	if len(out) > MaxToolsPerTurn {
		out = out[:MaxToolsPerTurn]
	}
	return out
}

// CallTool runs one tool call against a ready server.
func (m *Manager) CallTool(ctx context.Context, workspaceID, server, tool string, arguments []byte) (*ToolResult, error) {
	m.mu.RLock()
	live := m.spaces[workspaceID][server]
	var conn *Conn
	if live != nil && live.state == StateReady {
		conn = live.conn
	}
	m.mu.RUnlock()
	if conn == nil {
		return nil, fmt.Errorf("%w: %s is not ready", ErrNotConnected, server)
	}
	if _, ok := m.toolOf(conn, tool); !ok {
		return nil, fmt.Errorf("%w: %s/%s", ErrUnknownTool, server, tool)
	}
	result, err := conn.CallTool(ctx, tool, arguments)
	if err != nil {
		if errors.Is(err, ErrServerLost) {
			m.fail(workspaceID, live, err)
		}
		return nil, err
	}
	return result, nil
}

// toolOf finds one advertised tool.
func (m *Manager) toolOf(conn *Conn, name string) (Tool, bool) {
	for _, tool := range conn.Tools() {
		if tool.Name == name {
			return tool, true
		}
	}
	return Tool{}, false
}

// Approve records the current definition of one tool as approved, which is how
// an "always" reply after a changed definition re-pins it.
func (m *Manager) Approve(ctx context.Context, workspaceID, server, tool string) error {
	m.mu.RLock()
	live := m.spaces[workspaceID][server]
	var conn *Conn
	if live != nil {
		conn = live.conn
	}
	m.mu.RUnlock()
	if live == nil || conn == nil {
		return fmt.Errorf("%w: %s", ErrNotConnected, server)
	}
	advertised, ok := m.toolOf(conn, tool)
	if !ok {
		return fmt.Errorf("%w: %s/%s", ErrUnknownTool, server, tool)
	}
	if m.opts.Store == nil {
		return nil
	}
	pin, err := m.opts.Store.ApproveMCPTool(ctx, workspaceID, server, tool, advertised.DefinitionHash)
	if err != nil {
		return err
	}
	m.mu.Lock()
	if current := m.spaces[workspaceID][server]; current != nil {
		if current.pins == nil {
			current.pins = map[string]state.MCPToolPin{}
		}
		current.pins[server+"\x00"+tool] = pin
	}
	m.mu.Unlock()
	return nil
}

// DefinitionChanged reports whether one ready tool's definition changed after
// it was approved. A tool with no pin is treated as unapproved but unchanged:
// its first call asks because it has no saved rule.
func (m *Manager) DefinitionChanged(workspaceID, server, tool string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	live := m.spaces[workspaceID][server]
	if live == nil {
		return false
	}
	pin, ok := live.pins[server+"\x00"+tool]
	return ok && pin.ChangedMs != 0
}

// ReadResource reads one resource from a ready server.
func (m *Manager) ReadResource(ctx context.Context, workspaceID, server, uri string) ([]Content, error) {
	conn, err := m.readyConn(workspaceID, server)
	if err != nil {
		return nil, err
	}
	return conn.ReadResource(ctx, uri)
}

// ListResources returns a ready server's resources and templates (templates
// projected as resources for the HTTP settings API).
func (m *Manager) ListResources(ctx context.Context, workspaceID, server string) ([]Resource, error) {
	conn, err := m.readyConn(workspaceID, server)
	if err != nil {
		return nil, err
	}
	return conn.ListResources(ctx)
}

// Resources re-lists one ready server's concrete resources and resource
// templates as separate collections (the discovery counterpart of V2's
// mcp.resources). A disconnected server returns ErrNotConnected.
func (m *Manager) Resources(ctx context.Context, workspaceID, server string) (ResourceCatalog, error) {
	conn, err := m.readyConn(workspaceID, server)
	if err != nil {
		return ResourceCatalog{}, err
	}
	if err := conn.refreshResources(ctx); err != nil {
		return ResourceCatalog{}, err
	}
	catalog := ResourceCatalog{Resources: []CatalogResource{}, Templates: []CatalogTemplate{}}
	for _, resource := range conn.ConcreteResources() {
		catalog.Resources = append(catalog.Resources, CatalogResource{
			Server: conn.cfg.Name, URI: resource.URI, Name: resource.Name,
			Description: resource.Description, MIMEType: resource.MIMEType,
		})
	}
	for _, template := range conn.Templates() {
		catalog.Templates = append(catalog.Templates, CatalogTemplate{
			Server: conn.cfg.Name, URITemplate: template.URITemplate, Name: template.Name,
			Description: template.Description, MIMEType: template.MIMEType,
		})
	}
	sortResourceCatalog(&catalog)
	return catalog, nil
}

// ResourceCatalog lists concrete resources and templates across every ready
// server. Like V2's mcp.resourceCatalog, a server that fails listing is skipped
// rather than failing the whole catalog.
func (m *Manager) ResourceCatalog(ctx context.Context, workspaceID string) ResourceCatalog {
	catalog := ResourceCatalog{Resources: []CatalogResource{}, Templates: []CatalogTemplate{}}
	for _, server := range m.ReadyServers(workspaceID) {
		part, err := m.Resources(ctx, workspaceID, server)
		if err != nil {
			continue
		}
		catalog.Resources = append(catalog.Resources, part.Resources...)
		catalog.Templates = append(catalog.Templates, part.Templates...)
	}
	sortResourceCatalog(&catalog)
	return catalog
}

// readyConn returns one ready server's connection.
func (m *Manager) readyConn(workspaceID, server string) (*Conn, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	live := m.spaces[workspaceID][server]
	if live == nil || live.state != StateReady || live.conn == nil {
		return nil, fmt.Errorf("%w: %s is not ready", ErrNotConnected, server)
	}
	return live.conn, nil
}

// Configured reports whether a workspace has been configured at least once.
// The daemon uses it to lazily resolve declarations for a workspace it has not
// seen, such as one registered before the listener started.
func (m *Manager) Configured(workspaceID string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	_, ok := m.spaces[workspaceID]
	return ok
}

// AnyReady reports whether at least one server of the workspace is ready,
// which decides whether the resource tools are advertised.
func (m *Manager) AnyReady(workspaceID string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, live := range m.spaces[workspaceID] {
		if live.state == StateReady {
			return true
		}
	}
	return false
}

// ReadyServers returns the names of the workspace's ready servers in order.
func (m *Manager) ReadyServers(workspaceID string) []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	names := make([]string, 0, len(m.spaces[workspaceID]))
	for name, live := range m.spaces[workspaceID] {
		if live.state == StateReady {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// Close ends every connection and refuses further work.
func (m *Manager) Close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	var lives []*liveServer
	for _, servers := range m.spaces {
		for _, live := range servers {
			lives = append(lives, live)
		}
	}
	m.spaces = map[string]map[string]*liveServer{}
	m.mu.Unlock()
	for _, live := range lives {
		if live.conn != nil {
			_ = live.conn.Close()
		}
	}
}

// statusOf renders one server's status. The connection's own tool list is read
// under the connection's lock.
func (m *Manager) statusOf(live *liveServer) *ServerStatus {
	m.mu.RLock()
	cfg := live.cfg
	serverState := live.state
	errText := live.err
	conn := live.conn
	// Copy the pin map under the lock: Approve mutates the live map in place,
	// so reading it after the unlock races a concurrent "always" reply.
	pins := make(map[string]state.MCPToolPin, len(live.pins))
	for key, pin := range live.pins {
		pins[key] = pin
	}
	m.mu.RUnlock()

	status := &ServerStatus{
		Name:                    cfg.Config.Name,
		Source:                  cfg.Source,
		State:                   serverState,
		Error:                   errText,
		Command:                 append([]string(nil), cfg.Config.Command...),
		URL:                     cfg.Config.URL,
		DeclaredProtocolVersion: cfg.Config.ProtocolVersion,
		Isolation:               cfg.Config.Isolation,
	}
	if serverState == StateNeedsApproval && cfg.Source == SourceProject {
		// The caller must echo this hash to enable the server. It is computed
		// from the declaration, so a fresh process answers with it before any
		// connect attempt.
		status.TargetHash = TargetHash(cfg.Config)
	}
	if conn == nil {
		return status
	}
	status.ProtocolVersion = conn.ProtocolVersion()
	status.Diagnostics = conn.Diagnostics()
	status.ResourcesKnown = len(conn.Resources()) > 0
	tools := conn.Tools()
	status.Tools = make([]ToolStatus, 0, len(tools))
	for _, tool := range tools {
		pin := pins[cfg.Config.Name+"\x00"+tool.Name]
		status.Tools = append(status.Tools, ToolStatus{
			Name:           tool.Name,
			ModelName:      tool.ModelName,
			Description:    tool.Description,
			DefinitionHash: tool.DefinitionHash,
			Changed:        pin.ChangedMs != 0,
			ReadOnly:       tool.ReadOnly,
		})
	}
	return status
}

// record stores one state transition. A non-nil conn is installed; any other
// state drops the connection reference, so a status never points at a closed
// session. A connecting server keeps its previous connection until the new one
// is ready, so a status read during a reconnect still lists the tool set.
// A configured OnStatus callback reports the transition and the replacement
// connection's tool and resource deltas after the locks release.
func (m *Manager) record(workspaceID string, live *liveServer, newState State, errText string, conn *Conn) {
	m.mu.Lock()
	report := StatusReport{State: newState, Err: errText}
	var change StatusChange
	notify := m.opts.OnStatus != nil && newState != StateConnecting
	switch {
	case newState == StateConnecting:
		// The connecting server keeps its previous connection and tool set.
	case newState == StateReady && conn != nil:
		report.ProtocolVersion = conn.ProtocolVersion()
		report.ToolCount = len(conn.Tools())
		change = m.announceLocked(live, conn)
		live.conn = conn
	default:
		live.conn = nil
	}
	live.state = newState
	live.err = errText
	m.mu.Unlock()
	if notify {
		m.opts.OnStatus(workspaceID, live.cfg.Config.Name, report, change)
	}
}

// announceLocked diffs the new connection's tool and resource lists against
// the lists the previous connection announced and records the new ones. The
// caller holds the manager lock; conn's lists are fixed since its connect.
func (m *Manager) announceLocked(live *liveServer, conn *Conn) StatusChange {
	tools := make(map[string]string, len(conn.Tools()))
	for _, tool := range conn.Tools() {
		tools[tool.Name] = tool.DefinitionHash
	}
	resources := make([]string, 0, len(conn.Resources()))
	for _, resource := range conn.Resources() {
		resources = append(resources, resource.URI)
	}
	sort.Strings(resources)

	var change StatusChange
	if live.announced != nil {
		for name, hash := range live.announced {
			next, ok := tools[name]
			switch {
			case !ok:
				change.Removed = append(change.Removed, name)
			case next != hash:
				change.Changed = append(change.Changed, name)
			}
		}
		for name := range tools {
			if _, ok := live.announced[name]; !ok {
				change.Added = append(change.Added, name)
			}
		}
		sort.Strings(change.Added)
		sort.Strings(change.Removed)
		sort.Strings(change.Changed)
		change.ResourcesChanged = !equalStrings(resources, live.announcedResources)
	}
	live.announced = tools
	live.announcedResources = resources
	return change
}

// equalStrings reports whether two sorted string slices are identical.
func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// fail records a dropped connection.
func (m *Manager) fail(workspaceID string, live *liveServer, err error) {
	if live == nil {
		return
	}
	m.disconnect(live)
	m.record(workspaceID, live, StateFailed, boundedError(err), nil)
}

// disconnect ends one connection without changing the recorded state.
func (m *Manager) disconnect(live *liveServer) {
	m.mu.Lock()
	conn := live.conn
	live.conn = nil
	m.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}

// workspaceRoot resolves the stdio working directory for a workspace.
func (m *Manager) workspaceRoot(ctx context.Context, workspaceID string) string {
	if m.opts.WorkspaceRoot == nil {
		return ""
	}
	root, err := m.opts.WorkspaceRoot(ctx, workspaceID)
	if err != nil {
		m.log.Warn("mcp: resolve the workspace root", "workspace", workspaceID, "error", err)
		return ""
	}
	return root
}
