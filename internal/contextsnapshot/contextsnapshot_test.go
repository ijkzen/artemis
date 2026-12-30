package contextsnapshot_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/command"
	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/contextsnapshot"
	"github.com/ijkzen/artemis/internal/state"
)

type fixture struct {
	home       string
	configHome string
	root       string
	store      *state.Store
	workspace  *state.Workspace
	session    *state.Session
	config     *config.Manager
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	base := t.TempDir()
	f := &fixture{
		home:       filepath.Join(base, "home"),
		configHome: filepath.Join(base, "config"),
		root:       filepath.Join(base, "workspace"),
	}
	for _, dir := range []string{f.home, f.configHome, f.root} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	// A loopback provider, so the project definitions' local model references
	// select it.
	f.write(t, filepath.Join(f.root, ".artemis", "artemis.json"),
		`{"providers":{"local":{"baseURL":"http://127.0.0.1:11434"}}}`)
	store, err := state.Open(ctx, filepath.Join(base, "state"))
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	workspace, err := store.RegisterWorkspace(ctx, f.root)
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, workspace.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	manager := config.New(config.Options{
		Home:         f.home,
		ConfigHome:   f.configHome,
		ScanInterval: 200 * time.Millisecond,
		Debounce:     30 * time.Millisecond,
	})
	t.Cleanup(manager.Close)
	f.store, f.workspace, f.session, f.config = store, workspace, session, manager
	return f
}

func (f *fixture) write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir for %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func (f *fixture) manager() *contextsnapshot.Manager {
	return contextsnapshot.New(contextsnapshot.Options{
		Store:      f.store,
		Config:     f.config,
		Home:       f.home,
		ConfigHome: f.configHome,
	})
}

func TestResolveBuildsTheAgentPrefixCatalogAndCommands(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.write(t, filepath.Join(f.configHome, "AGENTS.md"), "GLOBAL RULES")
	f.write(t, filepath.Join(f.root, "AGENTS.md"), "ROOT RULES")
	f.write(t, filepath.Join(f.root, ".artemis", "agents", "reviewer.md"), `---
description: Reviews a diff
mode: subagent
model: local/review
---
REVIEW PROMPT
`)
	f.write(t, filepath.Join(f.root, ".artemis", "commands", "fix.md"), `---
description: Fix a bug
---
Fix the bug: $ARGUMENTS
`)
	f.write(t, filepath.Join(f.root, ".artemis", "skills", "pdf", "SKILL.md"), `---
description: Read PDFs
---
PDF BODY
`)
	ctx := context.Background()
	child, err := f.store.CreateChildSession(ctx, f.session.ID, "review", "reviewer")
	if err != nil {
		t.Fatalf("CreateChildSession: %v", err)
	}
	snapshot, err := f.manager().Resolve(ctx, contextsnapshot.ResolveRequest{SessionID: child.ID, WorkspaceID: f.workspace.ID})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if snapshot.Agent.ID != "reviewer" {
		t.Errorf("agent = %q, want reviewer", snapshot.Agent.ID)
	}
	if snapshot.Model != "local/review" {
		t.Errorf("model = %q, want local/review", snapshot.Model)
	}
	for _, want := range []string{"REVIEW PROMPT", "GLOBAL RULES", "ROOT RULES", "pdf"} {
		if !strings.Contains(snapshot.Prefix.Text, want) {
			t.Errorf("prefix is missing %q:\n%s", want, snapshot.Prefix.Text)
		}
	}
	if strings.Contains(snapshot.Prefix.Text, "PDF BODY") {
		t.Error("the prefix contains the skill body, want the catalog only")
	}
	skill, ok := snapshot.Skills.Lookup("pdf")
	if !ok || skill.Description != "Read PDFs" || skill.Body != "PDF BODY" {
		t.Errorf("skill = %+v, want the loaded body", skill)
	}
	if store := snapshot.ToolSkills(); store == nil {
		t.Error("ToolSkills = nil, want an adapter")
	} else if info, ok := store.Lookup("pdf"); !ok || info.Name != "pdf" {
		t.Errorf("tool skill = %+v, want pdf", info)
	}
	if command, ok := snapshot.Commands["fix"]; !ok || !strings.Contains(command.Template, "$ARGUMENTS") {
		t.Errorf("commands = %+v, want the fix command", snapshot.Commands)
	}
}

func TestDeniedSkillIsNotAdvertisedOrActivated(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.write(t, filepath.Join(f.root, ".artemis", "agents", "strict.md"), `---
description: Refuses the PDF skill
mode: subagent
permission:
  edit: deny
  skill:
    pdf: deny
---
STRICT PROMPT
`)
	f.write(t, filepath.Join(f.root, ".artemis", "skills", "pdf", "SKILL.md"), `---
description: Read PDFs
---
PDF BODY
`)
	ctx := context.Background()
	child, err := f.store.CreateChildSession(ctx, f.session.ID, "strict", "strict")
	if err != nil {
		t.Fatalf("CreateChildSession: %v", err)
	}
	snapshot, err := f.manager().Resolve(ctx, contextsnapshot.ResolveRequest{SessionID: child.ID, WorkspaceID: f.workspace.ID})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if _, ok := snapshot.Skills.Lookup("pdf"); ok {
		t.Error("the denied skill is activatable, want it dropped")
	}
	if strings.Contains(snapshot.Prefix.Text, "- pdf:") {
		t.Errorf("prefix = %q, want the denied skill out of the catalog", snapshot.Prefix.Text)
	}
	denied := strings.Join(snapshot.DenyTools, ",")
	if !strings.Contains(denied, "write") || !strings.Contains(denied, "edit") {
		t.Errorf("deny tools = %v, want the wholly denied edit tools removed", snapshot.DenyTools)
	}
}

func TestMissingAgentFallsBackToBuildWithADiagnostic(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := context.Background()
	child, err := f.store.CreateChildSession(ctx, f.session.ID, "ghost", "does-not-exist")
	if err != nil {
		t.Fatalf("CreateChildSession: %v", err)
	}
	snapshot, err := f.manager().Resolve(ctx, contextsnapshot.ResolveRequest{SessionID: child.ID, WorkspaceID: f.workspace.ID})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if snapshot.Agent.ID != "build" {
		t.Errorf("agent = %q, want the build fallback", snapshot.Agent.ID)
	}
	found := false
	for _, diagnostic := range snapshot.Diagnostics {
		if diagnostic.Code == "config_definition_invalid" {
			found = true
		}
	}
	if !found {
		t.Errorf("diagnostics = %+v, want a missing-profile diagnostic", snapshot.Diagnostics)
	}
}

func TestOnlyEnabledMCPServersAppearInGuidance(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.write(t, filepath.Join(f.configHome, "artemis.json"), `{
		"mcp": {
			"docs": {"type": "http", "url": "https://example.com/mcp", "enabled": true},
			"disabledmcp": {"type": "http", "url": "https://example.com/disabled", "enabled": false}
		}
	}`)
	snapshot, err := f.manager().Resolve(context.Background(), contextsnapshot.ResolveRequest{SessionID: f.session.ID, WorkspaceID: f.workspace.ID})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if !strings.Contains(snapshot.Prefix.Text, "docs") {
		t.Errorf("prefix = %q, want the enabled MCP server", snapshot.Prefix.Text)
	}
	if strings.Contains(snapshot.Prefix.Text, "disabledmcp") {
		t.Errorf("prefix = %q, want the disabled MCP server omitted", snapshot.Prefix.Text)
	}
}

func TestDefinitionsLoadFromBothScopesWithNestedIDs(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.write(t, filepath.Join(f.configHome, "agents", "reviewer.md"), `---
description: Global reviewer
---
GLOBAL AGENT PROMPT
`)
	f.write(t, filepath.Join(f.root, ".artemis", "agents", "team", "planner.md"), `---
description: Project planner
---
PROJECT AGENT PROMPT
`)
	f.write(t, filepath.Join(f.configHome, "commands", "ops", "deploy.md"), "Deploy $ARGUMENTS")
	f.write(t, filepath.Join(f.root, ".artemis", "commands", "ops", "fix.md"), "Fix $ARGUMENTS")
	ctx := context.Background()
	planner, err := f.store.CreateChildSession(ctx, f.session.ID, "planner", "team/planner")
	if err != nil {
		t.Fatalf("CreateChildSession: %v", err)
	}
	snapshot, err := f.manager().Resolve(ctx, contextsnapshot.ResolveRequest{SessionID: planner.ID, WorkspaceID: f.workspace.ID})
	if err != nil {
		t.Fatalf("Resolve planner: %v", err)
	}
	if snapshot.Agent.ID != "team/planner" || !strings.Contains(snapshot.Prefix.Text, "PROJECT AGENT PROMPT") {
		t.Errorf("agent = %+v prefix = %q, want the nested project profile", snapshot.Agent, snapshot.Prefix.Text)
	}
	for _, id := range []string{"ops/deploy", "ops/fix"} {
		if _, ok := snapshot.Commands[id]; !ok {
			t.Errorf("commands = %v, want %q", snapshot.Commands, id)
		}
	}

	reviewer, err := f.store.CreateChildSession(ctx, f.session.ID, "reviewer", "reviewer")
	if err != nil {
		t.Fatalf("CreateChildSession: %v", err)
	}
	snapshot, err = f.manager().Resolve(ctx, contextsnapshot.ResolveRequest{SessionID: reviewer.ID, WorkspaceID: f.workspace.ID})
	if err != nil {
		t.Fatalf("Resolve reviewer: %v", err)
	}
	if snapshot.Agent.ID != "reviewer" || !strings.Contains(snapshot.Prefix.Text, "GLOBAL AGENT PROMPT") {
		t.Errorf("agent = %+v prefix = %q, want the global profile", snapshot.Agent, snapshot.Prefix.Text)
	}
}

func TestExpandCommandProducesATailPromptNotPrefixContent(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.write(t, filepath.Join(f.root, ".artemis", "commands", "fix.md"), `---
description: Fix a bug
agent: reviewer
model: local/fix
---
Fix $1 and $2.
`)
	snapshot, err := f.manager().Resolve(context.Background(), contextsnapshot.ResolveRequest{SessionID: f.session.ID, WorkspaceID: f.workspace.ID})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	before := snapshot.Prefix.Text
	expansion, err := snapshot.ExpandCommand(context.Background(), "fix", `one "two words"`, command.Options{})
	if err != nil {
		t.Fatalf("ExpandCommand: %v", err)
	}
	if got, want := expansion.Prompt, "Fix one and two words."; got != want {
		t.Errorf("expansion = %q, want %q", got, want)
	}
	if got, want := expansion.Command.Agent, "reviewer"; got != want {
		t.Errorf("expansion agent = %q, want %q; the definition must reach the caller", got, want)
	}
	if got, want := expansion.Command.Model, "local/fix"; got != want {
		t.Errorf("expansion model = %q, want %q; the definition must reach the caller", got, want)
	}
	if snapshot.Prefix.Text != before {
		t.Error("command expansion changed the system prefix, want it at the tail only")
	}
	if _, err := snapshot.ExpandCommand(context.Background(), "missing", "", command.Options{}); !errors.Is(err, contextsnapshot.ErrUnknownCommand) {
		t.Errorf("unknown command error = %v, want ErrUnknownCommand", err)
	}
}

func TestCommandAgentAndModelOverrideTheTurn(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.write(t, filepath.Join(f.root, ".artemis", "agents", "reviewer.md"), `---
description: Reviews a diff
model: local/review
---
REVIEW PROMPT
`)
	f.write(t, filepath.Join(f.root, ".artemis", "commands", "review.md"), `---
description: Review a change
agent: reviewer
model: local/command
---
Review $ARGUMENTS
`)
	ctx := context.Background()
	plain, err := f.manager().Resolve(ctx, contextsnapshot.ResolveRequest{SessionID: f.session.ID, WorkspaceID: f.workspace.ID})
	if err != nil {
		t.Fatalf("Resolve plain: %v", err)
	}
	if plain.Agent.ID != "build" {
		t.Errorf("agent = %q, want the session's build profile", plain.Agent.ID)
	}

	// The command's agent and model apply to its turn only; the session
	// selection is untouched.
	pinned, err := f.manager().Resolve(ctx, contextsnapshot.ResolveRequest{
		SessionID: f.session.ID, WorkspaceID: f.workspace.ID, CommandID: "review",
	})
	if err != nil {
		t.Fatalf("Resolve command: %v", err)
	}
	if got, want := pinned.Agent.ID, "reviewer"; got != want {
		t.Errorf("agent = %q, want the command's %q", got, want)
	}
	if got, want := pinned.Model, "local/command"; got != want {
		t.Errorf("model = %q, want the command's %q", got, want)
	}
	for _, want := range []string{"REVIEW PROMPT", "The exact model ID is local/command", "Working directory:"} {
		if !strings.Contains(pinned.Prefix.Text, want) {
			t.Errorf("prefix = %q, want %q", pinned.Prefix.Text, want)
		}
	}
	if _, err := f.manager().Resolve(ctx, contextsnapshot.ResolveRequest{
		SessionID: f.session.ID, WorkspaceID: f.workspace.ID, CommandID: "missing",
	}); err != nil {
		t.Errorf("Resolve with an unknown command: %v", err)
	}
}

// TestModelResolverAppliesSelectionAndPinsLimits proves the turn asks the
// catalog with the session and config inputs and pins the returned limits.
func TestModelResolverAppliesSelectionAndPinsLimits(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.write(t, filepath.Join(f.configHome, "artemis.json"), `{"model":"p/default"}`)
	if _, err := f.store.SetSessionModel(context.Background(), f.session.ID, "p/session#fast"); err != nil {
		t.Fatalf("SetSessionModel: %v", err)
	}
	var requested contextsnapshot.ModelRequest
	manager := contextsnapshot.New(contextsnapshot.Options{
		Store:      f.store,
		Config:     f.config,
		Home:       f.home,
		ConfigHome: f.configHome,
		ModelResolver: func(_ context.Context, req contextsnapshot.ModelRequest) (contextsnapshot.ModelSelection, error) {
			requested = req
			return contextsnapshot.ModelSelection{Model: "p/resolved#fast", ContextWindow: 1234, OutputLimit: 321}, nil
		},
	})
	snapshot, err := manager.Resolve(context.Background(), contextsnapshot.ResolveRequest{
		SessionID: f.session.ID, WorkspaceID: f.workspace.ID,
	})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if requested.SessionModel != "p/session#fast" || requested.DefaultModel != "p/default" {
		t.Errorf("model request = %+v, want the session and config inputs", requested)
	}
	if snapshot.Model != "p/resolved#fast" || snapshot.ContextWindow != 1234 || snapshot.OutputLimit != 321 {
		t.Errorf("snapshot = %+v, want the resolved selection and limits", snapshot)
	}
}

// TestSubagentModelOverrideOutranksTheAgentProfile proves a subagent's
// override reaches the resolver's highest-precedence slot.
func TestSubagentModelOverrideOutranksTheAgentProfile(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	if _, err := f.store.SetSessionOverrideModel(context.Background(), f.session.ID, "p/child#fast"); err != nil {
		t.Fatalf("SetSessionOverrideModel: %v", err)
	}
	var requested contextsnapshot.ModelRequest
	manager := contextsnapshot.New(contextsnapshot.Options{
		Store:      f.store,
		Config:     f.config,
		Home:       f.home,
		ConfigHome: f.configHome,
		ModelResolver: func(_ context.Context, req contextsnapshot.ModelRequest) (contextsnapshot.ModelSelection, error) {
			requested = req
			return contextsnapshot.ModelSelection{Model: req.Override}, nil
		},
	})
	snapshot, err := manager.Resolve(context.Background(), contextsnapshot.ResolveRequest{
		SessionID: f.session.ID, WorkspaceID: f.workspace.ID,
	})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if requested.Override != "p/child#fast" {
		t.Errorf("override = %q, want the subagent selection", requested.Override)
	}
	if snapshot.Model != "p/child#fast" {
		t.Errorf("snapshot model = %q, want the override", snapshot.Model)
	}
}

// TestConfiguredDefaultAgentIgnoredAndExplicitSwitchAndFallback verifies that
// config defaultAgent is ignored, an explicit session agent selection sticks,
// and a historical session agent pointing at a removed profile ("plan") falls
// back to build with a warning diagnostic instead of failing.
func TestConfiguredDefaultAgentIgnoredAndExplicitSwitchAndFallback(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.write(t, filepath.Join(f.configHome, "artemis.json"), `{"defaultAgent":"explore"}`)
	f.config.ReloadAll()
	ctx := context.Background()

	emptyAgent, err := f.store.SetSessionAgent(ctx, f.session.ID, "")
	if err != nil {
		t.Fatalf("SetSessionAgent empty: %v", err)
	}
	snapshot, err := f.manager().Resolve(ctx, contextsnapshot.ResolveRequest{SessionID: emptyAgent.ID, WorkspaceID: f.workspace.ID})
	if err != nil {
		t.Fatalf("Resolve empty agent: %v", err)
	}
	if snapshot.Agent.ID != "build" {
		t.Errorf("empty session agent resolved to %q, want build (defaultAgent ignored)", snapshot.Agent.ID)
	}
	for _, d := range snapshot.Diagnostics {
		if d.Code == "config_definition_invalid" {
			t.Errorf("empty agent should fall back cleanly without diagnostic, got %+v", d)
		}
	}

	if _, err := f.store.SetSessionAgent(ctx, f.session.ID, "explore"); err != nil {
		t.Fatalf("SetSessionAgent explore: %v", err)
	}
	explicitSnap, err := f.manager().Resolve(ctx, contextsnapshot.ResolveRequest{SessionID: f.session.ID, WorkspaceID: f.workspace.ID})
	if err != nil {
		t.Fatalf("Resolve explore session: %v", err)
	}
	if explicitSnap.Agent.ID != "explore" {
		t.Errorf("explicit explore session resolved to %q, want sticky explore", explicitSnap.Agent.ID)
	}

	if _, err := f.store.SetSessionAgent(ctx, f.session.ID, "plan"); err != nil {
		t.Fatalf("SetSessionAgent plan: %v", err)
	}
	legacySnap, err := f.manager().Resolve(ctx, contextsnapshot.ResolveRequest{SessionID: f.session.ID, WorkspaceID: f.workspace.ID})
	if err != nil {
		t.Fatalf("Resolve legacy plan session: %v", err)
	}
	if legacySnap.Agent.ID != "build" {
		t.Errorf("removed plan session resolved to %q, want fallback build", legacySnap.Agent.ID)
	}
	foundDiag := false
	for _, d := range legacySnap.Diagnostics {
		if d.Code == "config_definition_invalid" && d.Path == "agents.plan" {
			foundDiag = true
		}
	}
	if !foundDiag {
		t.Errorf("legacy plan session diagnostics = %+v, want config_definition_invalid for agents.plan", legacySnap.Diagnostics)
	}
}
