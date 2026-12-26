package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
	"github.com/ijkzen/artemis/sdk"
)

// captureStdout runs fn with stdout redirected and returns its exit code and
// output. Tests using it must not run in parallel.
func captureStdout(t *testing.T, fn func() int) (int, string) {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	original := os.Stdout
	os.Stdout = writer
	code := fn()
	_ = writer.Close()
	os.Stdout = original
	raw, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read stdout: %v", err)
	}
	_ = reader.Close()
	return code, string(raw)
}

func TestDBCommandChecksAndRebuildsOffline(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	workspace, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, workspace.ID, "TODO")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	message, _, err := store.AdmitPrompt(ctx, session.ID, state.Prompt{
		Text: "hello", Delivery: protocol.InboxDeliveryQueue,
	}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	if _, err := store.DB.ExecContext(ctx,
		`UPDATE messages SET text = 'tampered' WHERE id = ?`, message.ID); err != nil {
		t.Fatalf("tamper message: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	code, output := captureStdout(t, func() int {
		return run([]string{"db", "check", "--state-dir", dir, "--session", session.ID, "--json"})
	})
	if code != 1 {
		t.Fatalf("check exit = %d, want 1 for drift; output:\n%s", code, output)
	}
	var check state.ProjectionReport
	if err := json.Unmarshal([]byte(output), &check); err != nil {
		t.Fatalf("decode check report: %v\n%s", err, output)
	}
	if check.Mode != state.ProjectionModeCheck || check.Clean || len(check.Drift) == 0 {
		t.Errorf("check report = %+v, want drift", check)
	}

	code, output = captureStdout(t, func() int {
		return run([]string{"db", "rebuild", "--state-dir", dir, "--all", "--json"})
	})
	if code != 0 {
		t.Fatalf("rebuild exit = %d, want 0; output:\n%s", code, output)
	}
	var rebuilt state.ProjectionReport
	if err := json.Unmarshal([]byte(output), &rebuilt); err != nil {
		t.Fatalf("decode rebuild report: %v\n%s", err, output)
	}
	if rebuilt.Mode != state.ProjectionModeRebuild || rebuilt.Repaired != 1 || !rebuilt.Clean {
		t.Errorf("rebuild report = %+v, want one clean repair", rebuilt)
	}

	reopened, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() { _ = reopened.Close() }()
	var text string
	if err := reopened.Read.QueryRowContext(ctx,
		`SELECT text FROM messages WHERE id = ?`, message.ID).Scan(&text); err != nil {
		t.Fatalf("read message: %v", err)
	}
	if text != "hello" {
		t.Errorf("rebuilt message = %q, want hello", text)
	}
}

func TestDBCommandRequiresExactlyOneScope(t *testing.T) {
	code, _ := captureStdout(t, func() int {
		return run([]string{"db", "check", "--state-dir", t.TempDir()})
	})
	if code != 2 {
		t.Errorf("missing scope exit = %d, want 2", code)
	}
}

func TestLiveProjectionMaintenanceRoutesThroughTheDaemon(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	srv, err := daemon.Start(ctx, daemon.Options{
		StateDir:   dir,
		ConfigHome: t.TempDir(),
		Listen:     "127.0.0.1:0",
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	t.Cleanup(func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	})

	pin, err := protocol.ParseFingerprint(srv.Fingerprint())
	if err != nil {
		t.Fatalf("parse fingerprint: %v", err)
	}
	client, err := sdk.NewClient(sdk.Config{
		Endpoint: srv.Endpoint(),
		Pin:      pin,
		Token:    sdk.StaticToken(srv.LocalToken()),
	})
	if err != nil {
		t.Fatalf("sdk.NewClient: %v", err)
	}
	defer func() { _ = client.Close() }()
	if err := client.Connect(ctx); err != nil {
		t.Fatalf("connect: %v", err)
	}
	workspace, err := client.CreateWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	if _, err := client.CreateSession(ctx, sdk.CreateSessionRequest{
		WorkspaceID: workspace.ID, Title: "live",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	report, err := liveProjectionMaintenance(ctx, dir, state.ProjectionModeCheck,
		state.ProjectionTarget{All: true})
	if err != nil {
		t.Fatalf("liveProjectionMaintenance: %v", err)
	}
	if report.Sessions != 1 || !report.Clean {
		t.Errorf("live report = %+v, want one clean session", report)
	}
	if report.Drift == nil {
		t.Error("live report Drift is nil; the structured output must use an empty array")
	}
}

// TestDBCommandFallsBackWhenTheDiscoveryFileIsStale ensures a crash-left
// discovery file does not block the offline path.
func TestDBCommandFallsBackWhenTheDiscoveryFileIsStale(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	stale := `{"endpoint":"https://127.0.0.1:1","fingerprint":"sha256:` +
		strings.Repeat("ab", 32) + `"}`
	if err := os.WriteFile(filepath.Join(dir, "server.json"), []byte(stale), 0o600); err != nil {
		t.Fatalf("write stale discovery: %v", err)
	}
	code, output := captureStdout(t, func() int {
		return run([]string{"db", "check", "--state-dir", dir, "--all", "--json"})
	})
	if code != 0 {
		t.Fatalf("check exit = %d, want 0; output:\n%s", code, output)
	}
	if !strings.Contains(output, `"clean": true`) {
		t.Errorf("offline fallback output = %s", output)
	}
}
