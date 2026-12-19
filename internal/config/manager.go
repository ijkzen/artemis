package config

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

// ErrInvalidGlobal reports a global config file that could not be parsed, so
// a patch would destroy settings it cannot see.
var ErrInvalidGlobal = errors.New("config: global configuration is not valid JSONC")

// ErrMCPServerNotFound reports a management call naming no declared server.
var ErrMCPServerNotFound = errors.New("config: MCP server not found")

// MCPConflictError reports a server name that already exists and was not
// replaced.
type MCPConflictError struct {
	Name string
}

func (e *MCPConflictError) Error() string {
	return "config: MCP server " + e.Name + " already exists"
}

// MCPManagedError reports a management call that would edit a project-declared
// server. Those are file-authored, never written through the API.
type MCPManagedError struct {
	Name string
	// Source names where the server came from.
	Source string
}

func (e *MCPManagedError) Error() string {
	return "config: MCP server " + e.Name + " is managed by " + e.Source + " configuration"
}

// ForbiddenKeyError reports a PATCH key outside the global allowlist.
type ForbiddenKeyError struct {
	Key string
}

func (e *ForbiddenKeyError) Error() string {
	return "config: key " + e.Key + " is not in the global patch allowlist"
}

// InvalidPatchError reports a patch value with the wrong shape or range.
type InvalidPatchError struct {
	Message string
}

func (e *InvalidPatchError) Error() string {
	return "config: " + e.Message
}

// patchAllowlist is the narrow set of global settings PATCH /config accepts.
// Permissions, policies, providers, and credentials are never here.
var patchAllowlist = map[string]bool{
	"model":         true,
	"defaultAgent":  true,
	"shell":         true,
	"updateChannel": true,
}

// mcpServerNamePattern is the accepted MCP server name shape. It matches the
// credential-store ID shape, so every server can name an mcp/<server> object.
var mcpServerNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// Manager owns the resolved global configuration and one resolution per
// watched workspace. It watches sources recursively, debounces edits, and
// resolves single-flight per root.
type Manager struct {
	opts Options
	ctx  context.Context
	stop context.CancelFunc
	wg   sync.WaitGroup
	sf   singleflight.Group

	mu     sync.Mutex
	global *Resolved
	spaces map[string]*Resolved
	// watched is the set of workspace roots the manager resolves and watches.
	watched map[string]bool
	// fingerprints is the watcher's last-seen input fingerprint per key. The
	// empty key is the global resolution.
	fingerprints map[string]string

	patchMu sync.Mutex
	// onResolve observes one resolution. Tests use it to prove single-flight.
	onResolve func()
}

// New returns a manager, resolves the global configuration, and starts the
// watcher. Construction never fails on a configuration problem.
func New(opts Options) *Manager {
	opts = opts.withDefaults()
	ctx, cancel := context.WithCancel(context.Background())
	manager := &Manager{
		opts:         opts,
		ctx:          ctx,
		stop:         cancel,
		spaces:       map[string]*Resolved{},
		watched:      map[string]bool{},
		fingerprints: map[string]string{},
	}
	manager.global = manager.resolve(ScopeGlobal, "")
	manager.rememberFingerprint("")
	manager.logStartup()
	manager.wg.Add(1)
	go manager.watchLoop()
	return manager
}

// Debounce is the configured coalescing window for a burst of edits.
func (m *Manager) Debounce() time.Duration {
	return m.opts.Debounce
}

// Close stops the watcher. A resolved configuration remains valid.
func (m *Manager) Close() {
	m.stop()
	m.wg.Wait()
}

// Global returns the current global resolution, re-resolving on demand.
func (m *Manager) Global() *Resolved {
	return m.Resolve("")
}

// Resolve returns the resolution for a workspace root, or the global
// resolution for an empty root. A workspace is watched from its first
// resolution.
func (m *Manager) Resolve(root string) *Resolved {
	if root == "" {
		value, _, _ := m.sf.Do("global", func() (any, error) {
			return m.resolve(ScopeGlobal, ""), nil
		})
		resolved := value.(*Resolved)
		m.mu.Lock()
		m.global = resolved
		m.mu.Unlock()
		return resolved
	}
	m.mu.Lock()
	m.watched[root] = true
	m.mu.Unlock()
	m.rememberFingerprint(root)
	value, _, _ := m.sf.Do(root, func() (any, error) {
		return m.resolve(ScopeProject, root), nil
	})
	resolved := value.(*Resolved)
	m.mu.Lock()
	m.spaces[root] = resolved
	m.mu.Unlock()
	return resolved
}

// Revision returns the revision a turn should pin for the workspace root.
func (m *Manager) Revision(root string) string {
	return m.Resolve(root).Revision
}

// WatchWorkspace starts watching a workspace root. The next Resolve or a
// source edit resolves it.
func (m *Manager) WatchWorkspace(root string) {
	if root == "" {
		return
	}
	m.mu.Lock()
	m.watched[root] = true
	m.mu.Unlock()
	m.rememberFingerprint(root)
}

// UnwatchWorkspace stops watching a deleted workspace.
func (m *Manager) UnwatchWorkspace(root string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.watched, root)
	delete(m.spaces, root)
	delete(m.fingerprints, root)
}

// WatchedRoots returns the workspace roots being watched, sorted.
func (m *Manager) WatchedRoots() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	roots := make([]string, 0, len(m.watched))
	for root := range m.watched {
		roots = append(roots, root)
	}
	sort.Strings(roots)
	return roots
}

// Reload forces re-resolution of one root and publishes a config.updated
// event when its revision changed. An empty root reloads the global
// configuration and every watched workspace.
func (m *Manager) Reload(root string) *Resolved {
	if root == "" {
		resolved := m.refresh("", ScopeGlobal, "", false)
		for _, watched := range m.WatchedRoots() {
			m.refresh(watched, ScopeProject, watched, false)
		}
		return resolved
	}
	return m.refresh(root, ScopeProject, root, false)
}

// ReloadAll forces a full re-resolution and publishes every changed revision.
func (m *Manager) ReloadAll() {
	m.Reload("")
}

// refresh resolves one key, stores it, and publishes an event when force is
// set or the revision changed.
func (m *Manager) refresh(key string, scope Scope, root string, force bool) *Resolved {
	value, _, _ := m.sf.Do(key, func() (any, error) {
		return m.resolve(scope, root), nil
	})
	resolved := value.(*Resolved)
	m.mu.Lock()
	var previous *Resolved
	if key == "" {
		previous = m.global
		m.global = resolved
	} else {
		previous = m.spaces[root]
		m.spaces[root] = resolved
	}
	changed := force || previous == nil || previous.Revision != resolved.Revision
	m.mu.Unlock()
	if changed {
		m.publish(Event{
			Revision:      resolved.Revision,
			Scope:         scope,
			WorkspaceRoot: root,
			Diagnostics:   resolved.Diagnostics,
			At:            m.opts.Now(),
		})
	}
	return resolved
}

func (m *Manager) publish(event Event) {
	if m.opts.Publish == nil {
		return
	}
	m.opts.Publish(event)
}

func (m *Manager) cached(key string) *Resolved {
	m.mu.Lock()
	defer m.mu.Unlock()
	if key == "" {
		return m.global
	}
	return m.spaces[key]
}

// watchLoop is the recursive watcher. It stat-scans every source, marks a
// change, and applies one debounce window to a burst of edits.
func (m *Manager) watchLoop() {
	defer m.wg.Done()
	ticker := time.NewTicker(m.opts.ScanInterval)
	defer ticker.Stop()
	reconcile := time.NewTicker(m.opts.ReconcileInterval)
	defer reconcile.Stop()

	dirty := map[string]bool{}
	var deadline time.Time
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-reconcile.C:
			// A missed notification or an overflow still converges.
			m.refresh("", ScopeGlobal, "", false)
			for _, root := range m.WatchedRoots() {
				m.refresh(root, ScopeProject, root, false)
			}
		case <-ticker.C:
			now := m.opts.Now()
			changed := false
			for _, key := range append([]string{""}, m.WatchedRoots()...) {
				fingerprint := fingerprintSpecs(m.watchSpecs(key))
				m.mu.Lock()
				previous, seen := m.fingerprints[key]
				m.fingerprints[key] = fingerprint
				m.mu.Unlock()
				if seen && previous != fingerprint {
					dirty[key] = true
					changed = true
				}
			}
			if changed {
				deadline = now.Add(m.opts.Debounce)
			}
			if len(dirty) == 0 || now.Before(deadline) {
				continue
			}
			globalDirty := dirty[""]
			keys := make([]string, 0, len(dirty))
			for key := range dirty {
				keys = append(keys, key)
			}
			dirty = map[string]bool{}
			sort.Strings(keys)
			if globalDirty {
				// A global edit changes every workspace resolution. Resolve
				// each workspace once here; its own dirty mark is redundant.
				//
				// The refresh publishes on a new revision by itself. Forcing
				// the event would re-publish a revision the reconcile tick
				// already delivered when it caught the same edit inside this
				// debounce window.
				m.refresh("", ScopeGlobal, "", false)
				for _, root := range m.WatchedRoots() {
					m.refresh(root, ScopeProject, root, false)
				}
				continue
			}
			for _, key := range keys {
				m.refresh(key, ScopeProject, key, false)
			}
		}
	}
}

// watchSpecs returns the sources whose edits belong to one wake key. A
// workspace key excludes the global sources because a global edit wakes the
// global key and refreshes every workspace from there.
func (m *Manager) watchSpecs(key string) []sourceSpec {
	if key == "" {
		return append(m.globalSpecs(), m.explicitSpecs()...)
	}
	return append(m.projectSpecs(key), m.explicitSpecs()...)
}

// resetFingerprint records the current input state unconditionally, so a
// write the caller already published is not published again by the watcher.
func (m *Manager) resetFingerprint(key string) {
	fingerprint := fingerprintSpecs(m.watchSpecs(key))
	m.mu.Lock()
	m.fingerprints[key] = fingerprint
	m.mu.Unlock()
}

// rememberFingerprint records the current input state for a key the first
// time it is seen, so an edit after registration is detected even before the
// first scan tick.
func (m *Manager) rememberFingerprint(key string) {
	fingerprint := fingerprintSpecs(m.watchSpecs(key))
	m.mu.Lock()
	if _, seen := m.fingerprints[key]; !seen {
		m.fingerprints[key] = fingerprint
	}
	m.mu.Unlock()
}

// fingerprintSpecs is the watcher's cheap input fingerprint. It uses size and
// modification time; resolution itself hashes content.
func fingerprintSpecs(specs []sourceSpec) string {
	hash := sha256.New()
	for _, spec := range specs {
		hash.Write([]byte(spec.path))
		hash.Write([]byte{0})
		if spec.inMemory != nil {
			sum := sha256.Sum256(spec.inMemory)
			hash.Write(sum[:])
			continue
		}
		info, err := os.Stat(spec.path)
		if err != nil {
			hash.Write([]byte("absent"))
			hash.Write([]byte{0})
			continue
		}
		if !info.IsDir() {
			_, _ = fmt.Fprintf(hash, "%d:%d", info.Size(), info.ModTime().UnixNano())
			hash.Write([]byte{0})
			continue
		}
		var files []string
		_ = filepath.WalkDir(spec.path, func(path string, entry os.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return nil
			}
			files = append(files, path)
			return nil
		})
		sort.Strings(files)
		for _, path := range files {
			stat, err := os.Stat(path)
			if err != nil {
				continue
			}
			hash.Write([]byte(path))
			hash.Write([]byte{0})
			_, _ = fmt.Fprintf(hash, "%d:%d", stat.Size(), stat.ModTime().UnixNano())
			hash.Write([]byte{0})
		}
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// PatchGlobal applies the global allowlist and writes the highest-precedence
// global config document atomically. It never accepts a key that can widen
// authority.
func (m *Manager) PatchGlobal(patch map[string]any) (*Resolved, error) {
	m.patchMu.Lock()
	defer m.patchMu.Unlock()

	for key := range patch {
		if !patchAllowlist[key] {
			return nil, &ForbiddenKeyError{Key: key}
		}
	}
	if err := validatePatch(patch); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(m.opts.ConfigHome, 0o700); err != nil {
		return nil, fmt.Errorf("config: create config directory: %w", err)
	}
	target := filepath.Join(m.opts.ConfigHome, "artemis.jsonc")
	tree := map[string]any{}
	if data, err := os.ReadFile(target); err == nil {
		parsed, parseErr := parseDocument(data)
		if parseErr != nil {
			return nil, ErrInvalidGlobal
		}
		tree = parsed
	}
	for key, value := range patch {
		if key == "shell" {
			existing, _ := asMap(tree["shell"])
			merged := mergeTree(existing, value.(map[string]any))
			tree[key] = merged
			continue
		}
		tree[key] = value
	}
	data, err := json.MarshalIndent(tree, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("config: encode global configuration: %w", err)
	}
	data = append(data, '\n')
	if err := writeFileAtomic(target, data, 0o600); err != nil {
		return nil, err
	}
	resolved := m.refresh("", ScopeGlobal, "", true)
	for _, root := range m.WatchedRoots() {
		m.refresh(root, ScopeProject, root, false)
	}
	// The patch published its own event; rebaseline the watcher so the same
	// write does not publish a second one.
	m.resetFingerprint("")
	for _, root := range m.WatchedRoots() {
		m.resetFingerprint(root)
	}
	return resolved, nil
}

// PutMCPServer creates or replaces one global MCP server declaration. A
// project-declared server is refused: it is file-authored, and the API may not
// turn a repository's entry into a trusted one. replace must be true to
// overwrite an existing declaration, so a concurrent edit is not lost
// silently.
func (m *Manager) PutMCPServer(name string, server MCPServer, replace bool) (*Resolved, error) {
	if !mcpServerNamePattern.MatchString(name) {
		return nil, &InvalidPatchError{Message: "an MCP server name must match ^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$"}
	}
	if server.Type != "stdio" && server.Type != "http" && server.Type != "sse" {
		if server.Type == "" {
			server.Type = "stdio"
		} else {
			return nil, &InvalidPatchError{Message: "an MCP server type must be stdio or http"}
		}
	}
	if server.Type == "stdio" && len(server.Command) == 0 {
		return nil, &InvalidPatchError{Message: "a stdio MCP server needs a command"}
	}
	if server.Type == "http" && server.URL == "" {
		return nil, &InvalidPatchError{Message: "an HTTP MCP server needs a URL"}
	}
	switch server.ProtocolVersion {
	case "", "auto":
		server.ProtocolVersion = ""
	case "legacy", "2026-07-28":
	default:
		return nil, &InvalidPatchError{Message: "an MCP protocol version must be auto, legacy, or 2026-07-28"}
	}
	switch server.Isolation {
	case "", "session":
		server.Isolation = ""
	case "workspace":
	default:
		return nil, &InvalidPatchError{Message: "an MCP isolation must be session or workspace"}
	}

	m.patchMu.Lock()
	defer m.patchMu.Unlock()

	// A repository that already declares the name keeps its own entry in that
	// workspace; writing a global server under the same name would be
	// shadowed there and confusing everywhere else. Refuse it rather than
	// create two authorities for one name.
	for _, root := range m.WatchedRoots() {
		if existing, ok := m.Resolve(root).Settings.MCP[name]; ok && existing.Project {
			return nil, &MCPManagedError{Name: name, Source: "project"}
		}
	}
	entry, err := mcpServerTree(server)
	if err != nil {
		return nil, err
	}
	return m.writeGlobalMCPLocked(name, entry, replace)
}

// DeleteMCPServer removes one global MCP server declaration. A server declared
// only by a project is refused with ErrMCPManaged: the API never edits
// repository-owned configuration.
func (m *Manager) DeleteMCPServer(name string) error {
	m.patchMu.Lock()
	defer m.patchMu.Unlock()

	resolved := m.Global()
	server, ok := resolved.Settings.MCP[name]
	if !ok {
		return fmt.Errorf("%w: %s", ErrMCPServerNotFound, name)
	}
	if server.Project {
		return &MCPManagedError{Name: name, Source: "project"}
	}
	_, err := m.writeGlobalMCPLocked(name, nil, true)
	return err
}

// AgentsDir returns the global definition directory user agents are written
// to. The directory may not exist yet; the writers create it.
func (m *Manager) AgentsDir() string {
	return filepath.Join(m.opts.ConfigHome, "agents")
}

// SkillsDir returns the global definition directory user skills are written
// to. The directory may not exist yet; the writers create it.
func (m *Manager) SkillsDir() string {
	return filepath.Join(m.opts.ConfigHome, "skills")
}

// SetAgentOverride writes one profile's model and thought-level override into
// the global configuration's inline agents map, merging over any entry the
// user hand-wrote there. An empty value removes that key; an entry with no
// keys left disappears. Built-in profiles have no inline entry, so the write
// creates one — the resolution merges it over the built-in layer by ID. The
// override is a bare ID: path separators would name a file, not a profile.
func (m *Manager) SetAgentOverride(id, model, thoughtLevel string) error {
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 128 || strings.ContainsAny(id, "/\\") || strings.Contains(id, "..") ||
		strings.ContainsFunc(id, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return &InvalidPatchError{Message: "an agent override must name a bare profile ID"}
	}
	model = strings.TrimSpace(model)
	thoughtLevel = strings.TrimSpace(thoughtLevel)

	m.patchMu.Lock()
	defer m.patchMu.Unlock()

	if err := os.MkdirAll(m.opts.ConfigHome, 0o700); err != nil {
		return fmt.Errorf("config: create config directory: %w", err)
	}
	target := filepath.Join(m.opts.ConfigHome, "artemis.jsonc")
	tree := map[string]any{}
	if data, err := os.ReadFile(target); err == nil {
		parsed, parseErr := parseDocument(data)
		if parseErr != nil {
			return ErrInvalidGlobal
		}
		tree = parsed
	}
	agents, _ := asMap(tree["agents"])
	if agents == nil {
		agents = map[string]any{}
	}
	entry, _ := asMap(agents[id])
	if entry == nil {
		entry = map[string]any{}
	}
	if model != "" {
		entry["model"] = model
	} else {
		delete(entry, "model")
	}
	if thoughtLevel != "" {
		entry["thoughtLevel"] = thoughtLevel
	} else {
		delete(entry, "thoughtLevel")
	}
	if len(entry) == 0 {
		delete(agents, id)
	} else {
		agents[id] = entry
	}
	if len(agents) == 0 {
		delete(tree, "agents")
	} else {
		tree["agents"] = agents
	}
	data, err := json.MarshalIndent(tree, "", "  ")
	if err != nil {
		return fmt.Errorf("config: encode global configuration: %w", err)
	}
	data = append(data, '\n')
	if err := writeFileAtomic(target, data, 0o600); err != nil {
		return err
	}
	m.refresh("", ScopeGlobal, "", true)
	for _, root := range m.WatchedRoots() {
		m.refresh(root, ScopeProject, root, false)
	}
	m.resetFingerprint("")
	for _, root := range m.WatchedRoots() {
		m.resetFingerprint(root)
	}
	return nil
}

// CommandsDir returns the global definition directory user commands are
// written to, the same directory the resolver scans. The directory may not
// exist yet; the writers create it.
func (m *Manager) CommandsDir() string {
	return filepath.Join(m.opts.ConfigHome, "commands")
}

// SetAgentDisabled adds or removes one ID from the global configuration's
// disabled list, the monotonic switch that removes definitions before they
// resolve. Every definition kind keys the list by ID, so the settings pages'
// command endpoints splice it through this call too. A lower layer's entry
// cannot be lifted this way — the list only grows across layers — so a
// profile a project disables stays disabled. Adding an ID that is already
// listed and removing one that is not change nothing, and a changeless call
// writes no document.
func (m *Manager) SetAgentDisabled(id string, disabled bool) error {
	id = strings.TrimSpace(id)
	// A disabled entry is a bare definition ID. Command IDs are path-like —
	// a file's relative path without its extension, such as "fix/bug" — so a
	// slash is a segment separator; every other path escape stays out.
	if id == "" || len(id) > 128 || strings.ContainsAny(id, "\\.") ||
		strings.HasPrefix(id, "/") || strings.HasSuffix(id, "/") || strings.Contains(id, "//") ||
		strings.ContainsFunc(id, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return &InvalidPatchError{Message: "a disabled entry must be a bare definition ID"}
	}

	m.patchMu.Lock()
	defer m.patchMu.Unlock()

	if err := os.MkdirAll(m.opts.ConfigHome, 0o700); err != nil {
		return fmt.Errorf("config: create config directory: %w", err)
	}
	target := filepath.Join(m.opts.ConfigHome, "artemis.jsonc")
	tree := map[string]any{}
	if data, err := os.ReadFile(target); err == nil {
		parsed, parseErr := parseDocument(data)
		if parseErr != nil {
			return ErrInvalidGlobal
		}
		tree = parsed
	}
	set := make(map[string]bool)
	for _, entry := range disabledEntries(tree["disabled"]) {
		set[entry] = true
	}
	if set[id] == disabled {
		return nil
	}
	if disabled {
		set[id] = true
	} else {
		delete(set, id)
	}
	list := make([]string, 0, len(set))
	for entry := range set {
		list = append(list, entry)
	}
	sort.Strings(list)
	if len(list) == 0 {
		delete(tree, "disabled")
	} else {
		tree["disabled"] = list
	}
	data, err := json.MarshalIndent(tree, "", "  ")
	if err != nil {
		return fmt.Errorf("config: encode global configuration: %w", err)
	}
	data = append(data, '\n')
	if err := writeFileAtomic(target, data, 0o600); err != nil {
		return err
	}
	m.refresh("", ScopeGlobal, "", true)
	for _, root := range m.WatchedRoots() {
		m.refresh(root, ScopeProject, root, false)
	}
	m.resetFingerprint("")
	for _, root := range m.WatchedRoots() {
		m.resetFingerprint(root)
	}
	return nil
}

// disabledEntries reads the disabled list as it may appear in a hand-written
// document: an array of strings, a bare string, or anything else, which is
// treated as empty.
func disabledEntries(value any) []string {
	switch typed := value.(type) {
	case []string:
		return typed
	case []any:
		out := make([]string, 0, len(typed))
		for _, entry := range typed {
			if text, ok := entry.(string); ok {
				out = append(out, text)
			}
		}
		return out
	case string:
		if text := strings.TrimSpace(typed); text != "" {
			return []string{text}
		}
	}
	return nil
}

// writeGlobalMCPLocked writes one server entry into the highest-precedence
// global document. A nil entry removes it. The caller holds patchMu.
func (m *Manager) writeGlobalMCPLocked(name string, entry map[string]any, replace bool) (*Resolved, error) {
	if err := os.MkdirAll(m.opts.ConfigHome, 0o700); err != nil {
		return nil, fmt.Errorf("config: create config directory: %w", err)
	}
	target := filepath.Join(m.opts.ConfigHome, "artemis.jsonc")
	tree := map[string]any{}
	if data, err := os.ReadFile(target); err == nil {
		parsed, parseErr := parseDocument(data)
		if parseErr != nil {
			return nil, ErrInvalidGlobal
		}
		tree = parsed
	}
	servers, _ := asMap(tree["mcp"])
	if servers == nil {
		servers = map[string]any{}
	}
	// The conflict is decided on the effective settings, not only this
	// document: an existing entry in a lower-precedence global file is still
	// an entry the caller must replace explicitly.
	_, exists := m.Global().Settings.MCP[name]
	if _, inDocument := servers[name]; inDocument {
		exists = true
	}
	if exists && !replace {
		return nil, &MCPConflictError{Name: name}
	}
	if entry == nil {
		delete(servers, name)
	} else {
		servers[name] = entry
	}
	if len(servers) == 0 {
		delete(tree, "mcp")
	} else {
		tree["mcp"] = servers
	}
	data, err := json.MarshalIndent(tree, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("config: encode global configuration: %w", err)
	}
	data = append(data, '\n')
	if err := writeFileAtomic(target, data, 0o600); err != nil {
		return nil, err
	}
	resolved := m.refresh("", ScopeGlobal, "", true)
	for _, root := range m.WatchedRoots() {
		m.refresh(root, ScopeProject, root, false)
	}
	m.resetFingerprint("")
	for _, root := range m.WatchedRoots() {
		m.resetFingerprint(root)
	}
	return resolved, nil
}

// mcpServerTree renders one typed declaration as the tree a config document
// stores. Only fields the operator can manage through the API appear; a
// credential value is never written here.
func mcpServerTree(server MCPServer) (map[string]any, error) {
	entry := map[string]any{}
	if server.Type != "" {
		entry["type"] = server.Type
	}
	if len(server.Command) > 0 {
		command := make([]any, len(server.Command))
		for i, part := range server.Command {
			command[i] = part
		}
		entry["command"] = command
	}
	if server.URL != "" {
		entry["url"] = server.URL
	}
	if server.Cwd != "" {
		entry["cwd"] = server.Cwd
	}
	if len(server.Env) > 0 {
		env := make(map[string]any, len(server.Env))
		for key, value := range server.Env {
			env[key] = value
		}
		entry["env"] = env
	}
	if len(server.Headers) > 0 {
		headers := make(map[string]any, len(server.Headers))
		for key, value := range server.Headers {
			headers[key] = value
		}
		entry["headers"] = headers
	}
	if server.Credential != "" {
		entry["credential"] = server.Credential
	}
	if server.TimeoutMs > 0 {
		entry["timeoutMs"] = server.TimeoutMs
	}
	if server.ProtocolVersion != "" {
		entry["protocolVersion"] = server.ProtocolVersion
	}
	if server.Isolation != "" {
		entry["isolation"] = server.Isolation
	}
	entry["enabled"] = server.Enabled
	return entry, nil
}

// validatePatch checks the small shape PATCH /config accepts.
func validatePatch(patch map[string]any) error {
	for key, value := range patch {
		switch key {
		case "model", "defaultAgent":
			if _, ok := asString(value); !ok {
				return &InvalidPatchError{Message: key + " must be a string"}
			}
		case "updateChannel":
			channel, ok := asString(value)
			if !ok || (channel != "stable" && channel != "beta") {
				return &InvalidPatchError{Message: "updateChannel must be stable or beta"}
			}
		case "shell":
			shell, ok := asMap(value)
			if !ok {
				return &InvalidPatchError{Message: "shell must be an object"}
			}
			for field, entry := range shell {
				switch field {
				case "path":
					path, ok := asString(entry)
					if !ok || !filepath.IsAbs(path) {
						return &InvalidPatchError{Message: "shell.path must be an absolute path"}
					}
				case "defaultTimeoutMs", "maxTimeoutMs":
					if _, ok := asInt64(entry); !ok {
						return &InvalidPatchError{Message: "shell." + field + " must be an integer"}
					}
				default:
					return &InvalidPatchError{Message: "shell." + field + " is not patchable"}
				}
			}
		default:
			return &ForbiddenKeyError{Key: key}
		}
	}
	return nil
}

// writeFileAtomic writes data next to path and renames it into place. The
// temp file is 0600 and fsynced before the rename.
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, ".artemis-config-*")
	if err != nil {
		return fmt.Errorf("config: create temporary file: %w", err)
	}
	tempName := temp.Name()
	defer func() { _ = os.Remove(tempName) }()
	if err := temp.Chmod(mode); err != nil {
		_ = temp.Close()
		return fmt.Errorf("config: set config file mode: %w", err)
	}
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return fmt.Errorf("config: write config file: %w", err)
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return fmt.Errorf("config: sync config file: %w", err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("config: close config file: %w", err)
	}
	if err := os.Rename(tempName, path); err != nil {
		return fmt.Errorf("config: replace config file: %w", err)
	}
	return nil
}

// logStartup records the resolved global revision and its diagnostics once.
func (m *Manager) logStartup() {
	resolved := m.cached("")
	if resolved == nil {
		return
	}
	m.opts.Logger.Info("config: resolved", "revision", resolved.Revision,
		"scope", resolved.Scope, "diagnostics", len(resolved.Diagnostics))
	for _, diagnostic := range resolved.Diagnostics {
		m.opts.Logger.Warn("config: diagnostic", "severity", diagnostic.Severity,
			"code", diagnostic.Code, "source", diagnostic.Source, "message", diagnostic.Message)
	}
}

// ValidateRelaySettings checks one relay stanza against the same rules the
// document decoder applies: the URL must be a ws:// or wss:// base with a
// host, the relay ID must be an rly_ ID, the token must be 32 base64url
// bytes, the three credential fields arrive together, and the pair-link
// selection must name a documented value.
func ValidateRelaySettings(relay RelaySettings) error {
	return validateRelay(relay)
}

// SetRelay writes the server's relay stanza into the highest-precedence
// global document, replacing whatever stanza was there, and re-resolves. A
// nil stanza removes the configured one. The stanza's token is a credential:
// it lives in the file the server reads, and the config API never echoes it.
func (m *Manager) SetRelay(stanza *RelaySettings) (*Resolved, error) {
	m.patchMu.Lock()
	defer m.patchMu.Unlock()

	var value map[string]any
	if stanza != nil {
		if err := validateRelay(*stanza); err != nil {
			return nil, &InvalidPatchError{Message: err.Error()}
		}
		value = map[string]any{}
		if stanza.URL != "" {
			value["url"] = stanza.URL
		}
		if stanza.RelayID != "" {
			value["relay_id"] = stanza.RelayID
		}
		if stanza.Token != "" {
			value["token"] = stanza.Token
		}
		if stanza.Name != "" {
			value["name"] = stanza.Name
		}
		if stanza.PairLink != "" {
			value["pair_link"] = stanza.PairLink
		}
	}
	if err := os.MkdirAll(m.opts.ConfigHome, 0o700); err != nil {
		return nil, fmt.Errorf("config: create config directory: %w", err)
	}
	target := filepath.Join(m.opts.ConfigHome, "artemis.jsonc")
	tree := map[string]any{}
	if data, err := os.ReadFile(target); err == nil {
		parsed, parseErr := parseDocument(data)
		if parseErr != nil {
			return nil, ErrInvalidGlobal
		}
		tree = parsed
	}
	if value == nil {
		delete(tree, "relay")
	} else {
		tree["relay"] = value
	}
	data, err := json.MarshalIndent(tree, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("config: encode global configuration: %w", err)
	}
	data = append(data, '\n')
	if err := writeFileAtomic(target, data, 0o600); err != nil {
		return nil, err
	}
	resolved := m.refresh("", ScopeGlobal, "", true)
	for _, root := range m.WatchedRoots() {
		m.refresh(root, ScopeProject, root, false)
	}
	m.resetFingerprint("")
	for _, root := range m.WatchedRoots() {
		m.resetFingerprint(root)
	}
	return resolved, nil
}
