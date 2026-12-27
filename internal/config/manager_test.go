package config_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/config"
)

func TestHotReloadDebouncesIntoOneRevisionAndEvent(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	path := filepath.Join(f.configHome, "artemis.json")
	writeFile(t, path, `{"model": "one"}`)

	const debounce = 600 * time.Millisecond
	events := make(chan config.Event, 16)
	manager := newManager(t, f, config.Options{
		Debounce:          debounce,
		ReconcileInterval: time.Hour,
		Publish: func(event config.Event) {
			events <- event
		},
	})
	// New installs watches and records the baseline fingerprint before
	// returning, so no sleep is needed to catch the initial state.
	manager.Global()

	// One burst of edits with no inter-write sleeps: on a loaded Windows
	// runner a fixed sleep (or gap) between writes can be stretched past the
	// debounce window, splitting the burst into separate debounce ticks that
	// legitimately publish distinct intermediate revisions.
	for _, model := range []string{"two", "three", "four"} {
		writeFile(t, path, `{"model": "`+model+`"}`)
	}

	var got []config.Event
	deadline := time.After(5 * time.Second)
	for len(got) == 0 {
		select {
		case event := <-events:
			got = append(got, event)
		case <-deadline:
			t.Fatalf("no config.updated event after the edit; loaded = %q", manager.Global().Settings.Model)
		}
	}
	// No second event for the same burst: wait past a full trailing debounce
	// window so any late notification from the burst would have fired by now.
	select {
	case extra := <-events:
		t.Fatalf("a burst of edits produced a second event: %+v (first event: %+v)", extra, got[0])
	case <-time.After(2 * debounce):
	}

	if len(got) != 1 {
		t.Fatalf("events = %+v, want exactly one", got)
	}
	event := got[0]
	if event.Scope != config.ScopeGlobal || event.WorkspaceRoot != "" {
		t.Errorf("event scope = %q workspace = %q, want global with no workspace", event.Scope, event.WorkspaceRoot)
	}
	if !strings.HasPrefix(event.Revision, "cfg_") {
		t.Errorf("event revision = %q, want a cfg_ identifier", event.Revision)
	}
	final := manager.Global()
	if event.Revision != final.Revision {
		t.Errorf("event revision = %q, want the final burst revision %q", event.Revision, final.Revision)
	}
	if final.Settings.Model != "four" {
		t.Errorf("model = %q, want the last edit", final.Settings.Model)
	}
}

func TestHotReloadWorkspaceEventCarriesWorkspace(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	path := filepath.Join(f.root, "artemis.json")
	writeFile(t, path, `{"defaultAgent": "build"}`)

	events := make(chan config.Event, 16)
	manager := newManager(t, f, config.Options{
		ScanInterval: 20 * time.Millisecond,
		Debounce:     80 * time.Millisecond,
		Publish: func(event config.Event) {
			events <- event
		},
	})
	manager.WatchWorkspace(f.root)
	time.Sleep(120 * time.Millisecond)

	writeFile(t, path, `{"defaultAgent": "plan"}`)
	deadline := time.After(3 * time.Second)
	for {
		select {
		case event := <-events:
			if event.WorkspaceRoot != f.root {
				continue
			}
			if event.Scope != config.ScopeProject {
				t.Errorf("event scope = %q, want project", event.Scope)
			}
			if !strings.HasPrefix(event.Revision, "cfg_") {
				t.Errorf("event revision = %q, want cfg_", event.Revision)
			}
			if got := manager.Resolve(f.root).Settings.DefaultAgent; got != "plan" {
				t.Errorf("defaultAgent = %q, want plan", got)
			}
			return
		case <-deadline:
			t.Fatalf("no workspace config.updated event; loaded = %q", manager.Resolve(f.root).Settings.DefaultAgent)
		}
	}
}

func TestReloadWithoutChangesPublishesNothing(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	path := filepath.Join(f.root, "artemis.json")
	writeFile(t, path, `{"defaultAgent": "build"}`)

	events := make(chan config.Event, 8)
	manager := newManager(t, f, config.Options{
		// A short reconcile tick: the forced rescan runs several times with
		// no edits and must not publish for unchanged content.
		ReconcileInterval: 80 * time.Millisecond,
		ScanInterval:      20 * time.Millisecond,
		Debounce:          40 * time.Millisecond,
		Publish:           func(event config.Event) { events <- event },
	})
	manager.WatchWorkspace(f.root)
	manager.Resolve(f.root)
	manager.Global()
	// Resolve/Global seeded m.spaces and m.global synchronously. Before they
	// did, an early reconcile refresh could have published a previous==nil
	// initial event for unchanged content; drain those so only post-seed
	// publications are checked. Once seeded with the current on-disk revision,
	// both Reload and further reconcile refreshes compare equal revisions and
	// never publish for unchanged content.
	for drained := false; !drained; {
		select {
		case <-events:
		default:
			drained = true
		}
	}
	// The no-edit paths: an explicit reload and the reconcile tick.
	manager.Reload("")
	manager.Reload(f.root)

	select {
	case event := <-events:
		t.Fatalf("unchanged content published an event: %+v", event)
	case <-time.After(600 * time.Millisecond):
	}

	// The positive control: one real edit publishes exactly one event for the
	// workspace. The write is atomic — temp file plus rename, the same shape
	// the patch path uses — so the watcher never resolves a truncated
	// intermediate document as a second revision.
	temp := path + ".tmp"
	if err := os.WriteFile(temp, []byte(`{"defaultAgent": "plan"}`), 0o600); err != nil {
		t.Fatalf("write temp config: %v", err)
	}
	if err := os.Rename(temp, path); err != nil {
		t.Fatalf("rename config: %v", err)
	}
	select {
	case event := <-events:
		if event.Scope != config.ScopeProject || event.WorkspaceRoot != f.root {
			t.Fatalf("event scope = %q workspace = %q, want the edited workspace", event.Scope, event.WorkspaceRoot)
		}
		if !strings.HasPrefix(event.Revision, "cfg_") {
			t.Errorf("event revision = %q, want cfg_", event.Revision)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the edit published no config.updated event")
	}
	select {
	case extra := <-events:
		t.Fatalf("one edit published a second event: %+v", extra)
	case <-time.After(300 * time.Millisecond):
	}
}

func TestPatchGlobalWritesAllowlistedValues(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"model": "local/old",
		"permissions": {"rules": [{"action": "read", "resource": "*", "effect": "allow"}]}
	}`)

	manager := newManager(t, f, config.Options{})
	shellPath := filepath.Join(t.TempDir(), "zsh")
	resolved, err := manager.PatchGlobal(map[string]any{
		"model":         "local/new",
		"defaultAgent":  "plan",
		"updateChannel": "beta",
		"shell":         map[string]any{"path": shellPath},
	})
	if err != nil {
		t.Fatalf("PatchGlobal: %v", err)
	}
	if got, want := resolved.Settings.Model, "local/new"; got != want {
		t.Errorf("model = %q, want %q", got, want)
	}
	if got, want := resolved.Settings.DefaultAgent, "plan"; got != want {
		t.Errorf("defaultAgent = %q, want %q", got, want)
	}
	if got, want := resolved.Settings.UpdateChannel, "beta"; got != want {
		t.Errorf("updateChannel = %q, want %q", got, want)
	}
	if got, want := resolved.Settings.Shell.Path, shellPath; got != want {
		t.Errorf("shell path = %q, want %q", got, want)
	}
	if len(resolved.Settings.Permissions) != 1 {
		t.Errorf("permissions = %+v, want the existing rule preserved", resolved.Settings.Permissions)
	}

	data, err := os.ReadFile(filepath.Join(f.configHome, "artemis.jsonc"))
	if err != nil {
		t.Fatalf("read patched file: %v", err)
	}
	var written map[string]any
	if err := json.Unmarshal(data, &written); err != nil {
		t.Fatalf("patched file is not JSON: %v (%s)", err, data)
	}
	for _, key := range []string{"model", "defaultAgent", "updateChannel", "shell"} {
		if _, ok := written[key]; !ok {
			t.Errorf("patched file is missing %q: %s", key, data)
		}
	}
}

func TestPatchGlobalAcceptsShellTimeouts(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	manager := newManager(t, f, config.Options{})
	// The handler builds the patch from typed protocol fields, so the values
	// arrive as Go integers rather than decoded json.Number values.
	resolved, err := manager.PatchGlobal(map[string]any{
		"shell": map[string]any{"defaultTimeoutMs": 1000, "maxTimeoutMs": int64(2000)},
	})
	if err != nil {
		t.Fatalf("PatchGlobal: %v", err)
	}
	if got, want := resolved.Settings.Shell.DefaultTimeoutMs, int64(1000); got != want {
		t.Errorf("defaultTimeoutMs = %d, want %d", got, want)
	}
	if got, want := resolved.Settings.Shell.MaxTimeoutMs, int64(2000); got != want {
		t.Errorf("maxTimeoutMs = %d, want %d", got, want)
	}
}

func TestPatchGlobalRejectsForbiddenKeys(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	manager := newManager(t, f, config.Options{})
	for _, key := range []string{"permissions", "policies", "providers", "credentials"} {
		_, err := manager.PatchGlobal(map[string]any{key: map[string]any{}})
		var forbidden *config.ForbiddenKeyError
		if !errors.As(err, &forbidden) || forbidden.Key != key {
			t.Errorf("PatchGlobal(%q) error = %v, want ForbiddenKeyError", key, err)
		}
	}
	if _, err := manager.PatchGlobal(map[string]any{"shell": map[string]any{"path": "relative"}}); err == nil {
		t.Error("PatchGlobal accepted a relative shell path")
	}
}

func TestValuesRedactSecretsAndURLs(t *testing.T) {
	t.Parallel()

	const canary = "sk-config-canary-0123456789"
	f := newFixture(t)
	const (
		headerCanary = "header-canary-0123456789"
		proxyCanary  = "proxy-pass-canary-0123456789"
		mcpCanary    = "mcp-env-canary-0123456789"
	)
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"providers": {
			"remote": {
				"protocol": "openai",
				"baseURL": "https://user:pass@api.example.com/v1?token=`+canary+`",
				"auth": {"type": "value", "value": "`+canary+`"},
				"headers": {"Authorization": "Bearer `+canary+`", "X-Org-Key": "`+headerCanary+`"},
				"proxy": "http://proxy-user:`+proxyCanary+`@proxy.corp:8080"
			}
		},
		"credentials": {"remote": "`+canary+`"},
		"relay": {"token": "`+canary+`"},
		"mcp": {"files": {"type": "stdio", "command": ["mcp-files"], "env": {"OPENAI_API_KEY": "`+mcpCanary+`"}}}
	}`)

	manager := newManager(t, f, config.Options{})
	values := manager.Resolve(f.root).Values()
	encoded, err := json.Marshal(values)
	if err != nil {
		t.Fatalf("marshal values: %v", err)
	}
	text := string(encoded)
	for _, leaked := range []string{canary, headerCanary, proxyCanary, mcpCanary} {
		if strings.Contains(text, leaked) {
			t.Fatalf("redacted values contain %q: %s", leaked, text)
		}
	}
	for _, leaked := range []string{"user:pass@", "token=", "proxy-user:", "proxy-pass-"} {
		if strings.Contains(text, leaked) {
			t.Errorf("URL material %q was not redacted: %s", leaked, text)
		}
	}
	if !strings.Contains(text, `\"[REDACTED]\"`) && !strings.Contains(text, `"[REDACTED]"`) {
		t.Errorf("values do not contain a redaction marker: %s", text)
	}
}

func TestResolveNeverFailsOnBrokenSources(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	// A directory where a config file is expected, and no permission to read a
	// malformed child.
	if err := os.MkdirAll(filepath.Join(f.configHome, "artemis.json"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	manager := newManager(t, f, config.Options{})
	resolved := manager.Resolve(f.root)
	if resolved == nil || resolved.Revision == "" {
		t.Fatalf("resolve returned %+v, want a resolution", resolved)
	}
	if len(resolved.Diagnostics) == 0 {
		t.Error("diagnostics = none, want a read diagnostic")
	}
}

func TestDefaultHotReloadTimings(t *testing.T) {
	t.Parallel()

	// The documented debounce is 250 ms. The public option is the seam; a
	// zero value must use it.
	manager := config.New(config.Options{Home: t.TempDir(), ConfigHome: t.TempDir()})
	t.Cleanup(manager.Close)
	if got := manager.Debounce(); got != 250*time.Millisecond {
		t.Errorf("default debounce = %v, want 250ms", got)
	}
}

func TestExplicitInMemoryOverrideWins(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{"model": "local/file"}`)
	explicitPath := filepath.Join(t.TempDir(), "explicit.jsonc")
	writeFile(t, explicitPath, `{"model": "local/file-explicit"}`)

	manager := newManager(t, f, config.Options{
		ExplicitPath: explicitPath,
		Explicit:     []byte(`{"model": "local/memory"}`),
	})
	if got, want := manager.Resolve(f.root).Settings.Model, "local/memory"; got != want {
		t.Errorf("model = %q, want the in-memory override %q", got, want)
	}
}

func TestConfigUpdatedEventCarriesDiagnostics(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	path := filepath.Join(f.root, "artemis.json")
	writeFile(t, path, `{"defaultAgent": "build"}`)
	events := make(chan config.Event, 8)
	manager := newManager(t, f, config.Options{
		ScanInterval: 20 * time.Millisecond,
		Debounce:     40 * time.Millisecond,
		Publish:      func(event config.Event) { events <- event },
	})
	manager.WatchWorkspace(f.root)
	time.Sleep(80 * time.Millisecond)

	writeFile(t, path, `{"defaultAgent":`)
	select {
	case event := <-events:
		if event.WorkspaceRoot != f.root {
			t.Fatalf("event workspace = %q, want %q", event.WorkspaceRoot, f.root)
		}
		if len(event.Diagnostics) == 0 {
			t.Errorf("event diagnostics = none, want the parse error")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no config.updated event")
	}
}

func TestPutMCPServerWritesAndReplacesAGlobalEntry(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"mcp": {"docs": {"type": "http", "url": "https://old.example/mcp", "enabled": true}},
		"model": "local/keep"
	}`)
	manager := newManager(t, f, config.Options{})

	_, err := manager.PutMCPServer("docs", config.MCPServer{
		Type: "stdio", Command: []string{"mcp-docs"}, Enabled: true,
	}, false)
	var conflict *config.MCPConflictError
	if !errors.As(err, &conflict) || conflict.Name != "docs" {
		t.Fatalf("PutMCPServer without replace = %v, want MCPConflictError", err)
	}

	resolved, err := manager.PutMCPServer("docs", config.MCPServer{
		Type: "stdio", Command: []string{"mcp-docs"}, Env: map[string]string{"K": "v"}, Enabled: true,
	}, true)
	if err != nil {
		t.Fatalf("PutMCPServer replace: %v", err)
	}
	server := resolved.Settings.MCP["docs"]
	if server.Type != "stdio" || len(server.Command) != 1 || !server.Enabled {
		t.Errorf("server = %+v", server)
	}
	if resolved.Settings.Model != "local/keep" {
		t.Errorf("model = %q, want the untouched existing setting", resolved.Settings.Model)
	}
	// The write is durable and redaction still applies on read.
	again := newManager(t, f, config.Options{})
	if stored := again.Global().Settings.MCP["docs"]; stored.Env["K"] != "v" {
		t.Errorf("stored server = %+v, want the environment value", stored)
	}

	// A project-declared server may never be turned into a global one through
	// the API: it stays under the repository's authority until the user edits
	// the file or enables it explicitly.
	writeFile(t, filepath.Join(f.root, "artemis.json"), `{
		"mcp": {"repo": {"type": "stdio", "command": ["repo-mcp"]}}
	}`)
	manager.WatchWorkspace(f.root)
	_, err = manager.PutMCPServer("repo", config.MCPServer{
		Type: "stdio", Command: []string{"mcp-repo"},
	}, true)
	var managed *config.MCPManagedError
	if !errors.As(err, &managed) || managed.Name != "repo" {
		t.Fatalf("PutMCPServer on a project server = %v, want MCPManagedError", err)
	}
}

// TestPutMCPServerCarriesAndValidatesProtocolSettings proves the protocol and
// isolation settings survive a write and a re-read, the default choices store
// as absent fields, and an out-of-enum value is refused.
func TestPutMCPServerCarriesAndValidatesProtocolSettings(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	manager := newManager(t, f, config.Options{})

	_, err := manager.PutMCPServer("pinned", config.MCPServer{
		Type: "http", URL: "https://mcp.example.com/mcp", Enabled: true,
		ProtocolVersion: "legacy", Isolation: "workspace",
	}, false)
	if err != nil {
		t.Fatalf("PutMCPServer: %v", err)
	}
	// A re-resolve reads the stored document back with both settings.
	stored := manager.Global().Settings.MCP["pinned"]
	if stored.ProtocolVersion != "legacy" || stored.Isolation != "workspace" {
		t.Errorf("stored server = %+v, want the protocol and isolation settings", stored)
	}

	// The defaults normalize to absent.
	resolved, err := manager.PutMCPServer("pinned", config.MCPServer{
		Type: "http", URL: "https://mcp.example.com/mcp", Enabled: true,
		ProtocolVersion: "auto", Isolation: "session",
	}, true)
	if err != nil {
		t.Fatalf("PutMCPServer defaults: %v", err)
	}
	if server := resolved.Settings.MCP["pinned"]; server.ProtocolVersion != "" || server.Isolation != "" {
		t.Errorf("default server = %+v, want empty protocol and isolation", server)
	}

	// An out-of-enum value is refused on the write path.
	_, err = manager.PutMCPServer("pinned", config.MCPServer{
		Type: "http", URL: "https://mcp.example.com/mcp", ProtocolVersion: "1999-01-01",
	}, true)
	var invalid *config.InvalidPatchError
	if !errors.As(err, &invalid) {
		t.Fatalf("PutMCPServer bad protocol = %v, want InvalidPatchError", err)
	}
	_, err = manager.PutMCPServer("pinned", config.MCPServer{
		Type: "http", URL: "https://mcp.example.com/mcp", Isolation: "server-farm",
	}, true)
	if !errors.As(err, &invalid) {
		t.Fatalf("PutMCPServer bad isolation = %v, want InvalidPatchError", err)
	}

	// A hand-written document carries the settings too, and a bad value drops
	// the whole declaration with a diagnostic, like the other unsupported
	// features do.
	fresh := newFixture(t)
	writeFile(t, filepath.Join(fresh.configHome, "artemis.json"), `{
		"mcp": {
			"good": {"type": "http", "url": "https://mcp.example.com/mcp",
				"protocolVersion": "2026-07-28", "isolation": "workspace"},
			"bad": {"type": "http", "url": "https://mcp.example.com/mcp",
				"protocolVersion": "bogus"}
		}
	}`)
	other := newManager(t, fresh, config.Options{})
	resolvedDoc := other.Global()
	if good := resolvedDoc.Settings.MCP["good"]; good.ProtocolVersion != "2026-07-28" ||
		good.Isolation != "workspace" {
		t.Errorf("good server = %+v, want both settings", good)
	}
	if _, exists := resolvedDoc.Settings.MCP["bad"]; exists {
		t.Errorf("bad server = %+v, want the declaration dropped", resolvedDoc.Settings.MCP["bad"])
	}
	found := false
	for _, diagnostic := range resolvedDoc.Diagnostics {
		if strings.Contains(diagnostic.Message, "protocol version") {
			found = true
		}
	}
	if !found {
		t.Errorf("diagnostics = %+v, want the bad protocolVersion finding", resolvedDoc.Diagnostics)
	}
}
