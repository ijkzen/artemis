package server_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/catalog"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/protocol"
	"github.com/ijkzen/artemis/sdk"
)

// runtimeServerWithCatalog starts a daemon whose catalog has no configuration
// sources, so a model reference pins as written instead of resolving through
// the catalog. The definition layer still applies the project model policy,
// which is why the test declares the loopback provider it references.
func runtimeServerWithCatalog(t *testing.T, dir string, opts agent.Options) (*daemon.Server, *sdk.Client) {
	t.Helper()
	catalogService, err := catalog.New(catalog.Options{Dir: t.TempDir(), DisableRefresh: true})
	if err != nil {
		t.Fatalf("catalog.New: %v", err)
	}
	d, err := daemon.Start(context.Background(), daemon.Options{
		StateDir:   dir,
		ConfigHome: t.TempDir(),
		Logger:     quietLogger(),
		Agent:      opts,
		Catalog:    catalogService,
	})
	if err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	transport := clientkit.NewHandlerTransport(d.Handler())
	client, err := sdk.NewClient(sdk.Config{
		Transport: transport,
		Token:     sdk.StaticToken(d.LocalToken()),
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if err := client.Connect(context.Background()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() {
		_ = client.Close()
		_ = transport.Close()
		_ = d.Shutdown(context.Background())
	})
	return d, client
}

// writeDefinition writes one definition file under the workspace's .artemis
// directory tree.
func writeDefinition(t *testing.T, root, kind, name, body string) {
	t.Helper()
	dir := filepath.Join(root, ".artemis", kind)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatalf("write definition %s: %v", name, err)
	}
}

// reloadDefinitions makes definition files just written to disk visible to
// prompt admission deterministically, rather than waiting on async config
// refresh to notice the new catalog entries (prompt expansion reads the
// config's discovered definition list).
func reloadDefinitions(t *testing.T, ctx context.Context, client *sdk.Client, workspaceID protocol.ID) {
	t.Helper()
	if _, err := client.ReloadConfig(ctx, workspaceID); err != nil {
		t.Fatalf("reload config after writing definitions: %v", err)
	}
}

// lastUserText returns the tail user message of a provider request.
// waitForTurns waits until the provider has served count requests and the
// session is idle again.
func waitForTurns(t *testing.T, models *fake.Provider, client *sdk.Client, sessionID protocol.ID, count int) {
	t.Helper()
	waitFor(t, "the provider requests", func() bool { return len(models.Requests()) >= count })
	waitFor(t, "the session to go idle", func() bool {
		synced, err := client.SessionSync(context.Background(), sessionID)
		return err == nil && synced.Session.Status == protocol.SessionStatusIdle
	})
}

func lastUserText(t *testing.T, request fake.Request) string {
	t.Helper()
	for index := len(request.Messages) - 1; index >= 0; index-- {
		if request.Messages[index].Role == provider.RoleUser {
			return request.Messages[index].Text
		}
	}
	t.Fatalf("request has no user message: %+v", request.Messages)
	return ""
}

func TestSlashCommandExpandsEveryArgumentFormAtTheTail(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	models := fake.New(
		fake.Step{Deltas: []string{"positional"}},
		fake.Step{Deltas: []string{"appended"}},
	)
	_, client := runtimeServer(t, t.TempDir(), agent.Options{Provider: models, SuppressMemoryExtraction: true})
	workspace, session := workspaceAndSession(t, client)
	writeDefinition(t, workspace.Root, "commands", "fix.md",
		"---\ndescription: Fix a bug\n---\nFix $1 and $2 for $ARGUMENTS\n")
	writeDefinition(t, workspace.Root, "commands", "note.md",
		"---\ndescription: Take a note\n---\nTake a note.\n")
	reloadDefinitions(t, ctx, client, workspace.ID)

	prompt, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: `/fix one "two words"`})
	if err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	want := `Fix one and two words for one "two words"`
	if prompt.Message.Text != want {
		t.Errorf("admitted text = %q, want the expansion %q", prompt.Message.Text, want)
	}
	source, ok := prompt.Inbox.Source.Get()
	if !ok || source.Type != "command" {
		t.Fatalf("inbox source = %+v, want a command source", source)
	}
	if commandID, ok := source.CommandID.Get(); !ok || commandID != "fix" {
		t.Errorf("source commandID = %v, want fix", source.CommandID)
	}
	waitForTurns(t, models, client, session.ID, 1)
	requests := models.Requests()
	if len(requests) != 1 {
		t.Fatalf("provider requests = %d, want one", len(requests))
	}
	if got := lastUserText(t, requests[0]); got != want {
		t.Errorf("tail user message = %q, want the expansion %q", got, want)
	}
	if strings.Count(requests[0].System, want) != 0 {
		t.Error("the expansion entered the system prefix, want the tail only")
	}

	// A template with no placeholder puts the arguments after it as their own
	// paragraph.
	prompt, err = client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "/note keep this"})
	if err != nil {
		t.Fatalf("Prompt note: %v", err)
	}
	if got, want := prompt.Message.Text, "Take a note.\n\nkeep this"; got != want {
		t.Errorf("appended expansion = %q, want %q", got, want)
	}
	waitForTurns(t, models, client, session.ID, 2)
	if requests := models.Requests(); len(requests) != 2 || lastUserText(t, requests[1]) != "Take a note.\n\nkeep this" {
		t.Errorf("second request = %+v, want the appended expansion", requests)
	}
}

func TestAnUnknownSlashTextIsAnOrdinaryPrompt(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	models := fake.New(fake.Step{Deltas: []string{"ok"}})
	_, client := runtimeServer(t, t.TempDir(), agent.Options{Provider: models})
	_, session := workspaceAndSession(t, client)

	prompt, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "/notacommand keep this"})
	if err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	if got, want := prompt.Message.Text, "/notacommand keep this"; got != want {
		t.Errorf("admitted text = %q, want the prompt verbatim", got)
	}
	if prompt.Inbox.Source.IsSet() {
		t.Errorf("inbox source = %+v, want none for a plain prompt", prompt.Inbox.Source)
	}
}

func TestSlashCommandShellBlockRunsThroughTheGate(t *testing.T) {
	t.Parallel()
	requireAnalyzableShell(t)

	ctx := context.Background()
	models := fake.New(fake.Step{Deltas: []string{"ok"}})
	_, client := runtimeServerWith(t, agent.Options{Provider: models}, shellAllowed())
	workspace, session := workspaceAndSession(t, client)
	writeDefinition(t, workspace.Root, "commands", "state.md",
		"---\ndescription: Show state\n---\nState: !`printf clean`\n")
	reloadDefinitions(t, ctx, client, workspace.ID)

	prompt, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "/state"})
	if err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	if got, want := prompt.Message.Text, "State: clean"; got != want {
		t.Errorf("shell block expansion = %q, want %q", got, want)
	}
	waitForTurns(t, models, client, session.ID, 1)
	if got := lastUserText(t, models.Requests()[0]); got != "State: clean" {
		t.Errorf("tail user message = %q, want the shell block output", got)
	}
}

func TestADeniedCommandShellBlockAdmitsNothing(t *testing.T) {
	t.Parallel()
	requireAnalyzableShell(t)

	ctx := context.Background()
	models := fake.New(fake.Step{Deltas: []string{"ok"}})
	deny := permission.Config{Global: []permission.Rule{{
		Action: permission.ActionShell, Resource: "*", Effect: permission.Deny, Layer: permission.LayerGlobal,
	}}}
	_, client := runtimeServerWith(t, agent.Options{Provider: models}, deny)
	workspace, session := workspaceAndSession(t, client)
	writeDefinition(t, workspace.Root, "commands", "state.md",
		"---\ndescription: Show state\n---\nState: !`printf clean`\n")
	reloadDefinitions(t, ctx, client, workspace.ID)

	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "/state"}); err == nil {
		t.Fatal("Prompt succeeded, want the denied shell block to fail")
	}
	synced, err := client.SessionSync(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionSync: %v", err)
	}
	if len(synced.Messages) != 0 || len(synced.Inbox) != 0 {
		t.Errorf("messages = %+v inbox = %+v, want nothing admitted", synced.Messages, synced.Inbox)
	}
}

// commandPromptResult carries a prompt admitted in the background.
type commandPromptResult struct {
	prompt *protocol.Prompt
	err    error
}

// promptInBackground starts a prompt that may block on a permission ask.
func promptInBackground(ctx context.Context, client *sdk.Client, sessionID protocol.ID, text string) <-chan commandPromptResult {
	done := make(chan commandPromptResult, 1)
	go func() {
		prompt, err := client.Prompt(ctx, sessionID, sdk.PromptRequest{Text: text})
		done <- commandPromptResult{prompt: prompt, err: err}
	}()
	return done
}

// waitPendingPermission polls the session's pending asks, which is the read
// that fails when an ask carries a malformed ID.
func waitPendingPermission(t *testing.T, client *sdk.Client, sessionID protocol.ID) protocol.PermissionRequest {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		pending, err := client.PendingPermissions(context.Background(), sessionID)
		if err != nil {
			t.Fatalf("PendingPermissions: %v", err)
		}
		if len(pending) > 0 {
			return pending[0]
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for a pending permission request")
	return protocol.PermissionRequest{}
}

func TestACommandShellBlockAskIsListableAndApprovable(t *testing.T) {
	t.Parallel()
	requireAnalyzableShell(t)

	ctx := context.Background()
	models := fake.New(fake.Step{Deltas: []string{"ok"}})
	// The base policy allows shell like OpenCode V2, so these tests configure an
	// ask to exercise a command block's list-and-approve (or reject) path.
	_, client := runtimeServerWith(t, agent.Options{Provider: models}, shellAsks())
	workspace, session := workspaceAndSession(t, client)
	writeDefinition(t, workspace.Root, "commands", "state.md",
		"---\ndescription: Show state\n---\nState: !`printf clean`\n")
	reloadDefinitions(t, ctx, client, workspace.ID)

	done := promptInBackground(ctx, client, session.ID, "/state")
	request := waitPendingPermission(t, client, session.ID)
	if got := string(request.ToolCallID); !protocol.ValidID(got) || !strings.HasPrefix(got, protocol.PrefixToolCall) {
		t.Fatalf("toolCallID = %q, want a valid call_ ID", got)
	}
	if request.Tool != "command" || request.Action != permission.ActionShell {
		t.Errorf("ask tool = %q action = %q, want command and shell", request.Tool, request.Action)
	}
	if len(request.Resources) != 1 || request.Resources[0].Resource != "printf clean" {
		t.Errorf("resources = %+v, want the block command", request.Resources)
	}
	if _, err := client.ReplyPermission(ctx, session.ID, request.ID,
		sdk.PermissionReply{Decision: protocol.PermissionDecisionOnce}); err != nil {
		t.Fatalf("ReplyPermission: %v", err)
	}
	select {
	case result := <-done:
		if result.err != nil {
			t.Fatalf("Prompt after approval: %v", result.err)
		}
		if got, want := result.prompt.Message.Text, "State: clean"; got != want {
			t.Errorf("admitted text = %q, want %q", got, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Prompt did not return after the approval")
	}
	waitForTurns(t, models, client, session.ID, 1)
}

func TestARejectedCommandShellBlockRejectsThePrompt(t *testing.T) {
	t.Parallel()
	requireAnalyzableShell(t)

	ctx := context.Background()
	models := fake.New(fake.Step{Deltas: []string{"ok"}})
	_, client := runtimeServerWith(t, agent.Options{Provider: models}, shellAsks())
	workspace, session := workspaceAndSession(t, client)
	writeDefinition(t, workspace.Root, "commands", "state.md",
		"---\ndescription: Show state\n---\nState: !`printf clean`\n")
	reloadDefinitions(t, ctx, client, workspace.ID)

	done := promptInBackground(ctx, client, session.ID, "/state")
	request := waitPendingPermission(t, client, session.ID)
	if !protocol.ValidID(string(request.ToolCallID)) {
		t.Fatalf("toolCallID = %q, want a valid ID", request.ToolCallID)
	}
	if _, err := client.ReplyPermission(ctx, session.ID, request.ID,
		sdk.PermissionReply{Decision: protocol.PermissionDecisionReject}); err != nil {
		t.Fatalf("ReplyPermission: %v", err)
	}
	select {
	case result := <-done:
		if result.err == nil {
			t.Fatal("Prompt succeeded, want the rejected block to fail")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Prompt did not return after the rejection")
	}
	synced, err := client.SessionSync(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionSync: %v", err)
	}
	if len(synced.Messages) != 0 || len(synced.Inbox) != 0 {
		t.Errorf("messages = %+v inbox = %+v, want nothing admitted", synced.Messages, synced.Inbox)
	}
}

func TestSlashCommandPinsItsAgentAndModelForOneTurn(t *testing.T) {
	clearCatalogEnvironment(t)

	ctx := context.Background()
	models := fake.New(
		fake.Step{Deltas: []string{"reviewed"}},
		fake.Step{Deltas: []string{"plain"}},
	)
	_, client := runtimeServerWithCatalog(t, t.TempDir(), agent.Options{Provider: models})
	workspace, session := workspaceAndSession(t, client)
	// A loopback provider, so the project definitions' local model references
	// satisfy the project model policy.
	if err := os.MkdirAll(filepath.Join(workspace.Root, ".artemis"), 0o755); err != nil {
		t.Fatalf("mkdir .artemis: %v", err)
	}
	if err := os.WriteFile(filepath.Join(workspace.Root, ".artemis", "artemis.json"),
		[]byte(`{"providers":{"local":{"baseURL":"http://127.0.0.1:11434"}}}`), 0o600); err != nil {
		t.Fatalf("write provider config: %v", err)
	}
	writeDefinition(t, workspace.Root, "agents", "reviewer.md",
		"---\ndescription: Reviews a diff\nmodel: local/review\n---\nREVIEW PROMPT\n")
	writeDefinition(t, workspace.Root, "commands", "review.md",
		"---\ndescription: Review a change\nagent: reviewer\nmodel: local/command\n---\nReview $ARGUMENTS\n")
	reloadDefinitions(t, ctx, client, workspace.ID)

	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "/review this"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	waitForTurns(t, models, client, session.ID, 1)
	requests := models.Requests()
	if len(requests) != 1 {
		t.Fatalf("provider requests = %d, want one", len(requests))
	}
	if got, want := requests[0].Model, "local/command"; got != want {
		t.Errorf("model = %q, want the command's %q", got, want)
	}
	if !strings.Contains(requests[0].System, "REVIEW PROMPT") {
		t.Errorf("system = %q, want the command's agent prompt", requests[0].System)
	}

	// The override belongs to the command's turn; a later plain prompt runs
	// under the session's own selection again.
	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "plain"}); err != nil {
		t.Fatalf("Prompt plain: %v", err)
	}
	waitForTurns(t, models, client, session.ID, 2)
	requests = models.Requests()
	if len(requests) != 2 {
		t.Fatalf("provider requests = %d, want two", len(requests))
	}
	if got, want := requests[1].Model, "default"; got != want {
		t.Errorf("plain model = %q, want %q", got, want)
	}
	if strings.Contains(requests[1].System, "REVIEW PROMPT") {
		t.Errorf("plain system = %q, want the session's profile", requests[1].System)
	}
	// The command source is durable on the inbox item projection.
	synced, err := client.SessionSync(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionSync: %v", err)
	}
	if len(synced.Messages) != 4 {
		t.Fatalf("messages = %+v, want two exchanges", synced.Messages)
	}
	for _, message := range synced.Messages {
		if message.Text == "Review this" {
			return
		}
	}
	t.Errorf("messages = %+v, want the command expansion durable", synced.Messages)
}
