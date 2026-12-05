package daemon_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

func newMaintenanceClient(t *testing.T) (*protocol.Client, *state.Store) {
	t.Helper()
	store, err := state.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	srv, err := protocol.NewServer(daemon.NewHandler(store, testMeta(), nil,
		agent.New(store, agent.Options{}), nil, false))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	client, err := protocol.NewClient(ts.URL)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	return client, store
}

func TestProjectionMaintenanceCheckAndRebuildOverHTTP(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	client, store := newMaintenanceClient(t)
	workspace, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, workspace.ID, "Original")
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

	check, err := client.RunProjectionMaintenance(ctx, &protocol.ProjectionMaintenanceRequest{
		Mode:      protocol.ProjectionMaintenanceRequestModeCheck,
		SessionID: protocol.NewOptID(protocol.ID(session.ID)),
	})
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if check.Mode != protocol.ProjectionMaintenanceReportModeCheck || check.Sessions != 1 || check.Clean {
		t.Errorf("check report = %+v, want one uncleaned checked session", check)
	}
	found := false
	for _, drift := range check.Drift {
		if drift.Table == "messages" && drift.Kind == protocol.ProjectionDriftKindChanged {
			found = true
		}
	}
	if !found {
		t.Errorf("check drift = %+v, want a changed message", check.Drift)
	}
	var text string
	if err := store.Read.QueryRowContext(ctx,
		`SELECT text FROM messages WHERE id = ?`, message.ID).Scan(&text); err != nil {
		t.Fatalf("read message: %v", err)
	}
	if text != "tampered" {
		t.Errorf("check mutated live data: %q", text)
	}

	rebuild, err := client.RunProjectionMaintenance(ctx, &protocol.ProjectionMaintenanceRequest{
		Mode:      protocol.ProjectionMaintenanceRequestModeRebuild,
		SessionID: protocol.NewOptID(protocol.ID(session.ID)),
	})
	if err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	if rebuild.Repaired != 1 || !rebuild.Clean {
		t.Errorf("rebuild report = %+v, want one clean repair", rebuild)
	}
	if err := store.Read.QueryRowContext(ctx,
		`SELECT text FROM messages WHERE id = ?`, message.ID).Scan(&text); err != nil {
		t.Fatalf("read rebuilt message: %v", err)
	}
	if text != "hello" {
		t.Errorf("rebuilt text = %q, want hello", text)
	}
}

func TestProjectionMaintenanceValidatesItsTarget(t *testing.T) {
	t.Parallel()

	client, _ := newMaintenanceClient(t)
	ctx := context.Background()

	targets := []*protocol.ProjectionMaintenanceRequest{
		{Mode: protocol.ProjectionMaintenanceRequestModeCheck},
		{
			Mode:      protocol.ProjectionMaintenanceRequestModeCheck,
			SessionID: protocol.NewOptID("ses_01a246d8-fd7f-7744-85dd-34acae6b4850"),
			All:       protocol.NewOptBool(true),
		},
	}
	for _, req := range targets {
		_, err := client.RunProjectionMaintenance(ctx, req)
		if err == nil {
			t.Fatalf("request %+v succeeded, want 400", req)
		}
		var status *protocol.ErrorStatusCode
		if !errors.As(err, &status) || status.StatusCode != http.StatusBadRequest {
			t.Errorf("request %+v error = %v, want 400", req, err)
		}
	}

	_, err := client.RunProjectionMaintenance(ctx, &protocol.ProjectionMaintenanceRequest{
		Mode:      protocol.ProjectionMaintenanceRequestModeCheck,
		SessionID: protocol.NewOptID("ses_01a246d8-fd7f-7744-85dd-34acae6b4850"),
	})
	var status *protocol.ErrorStatusCode
	if !errors.As(err, &status) || status.StatusCode != http.StatusNotFound {
		t.Errorf("unknown session error = %v, want 404", err)
	}
}

func TestStartRunsTheRetentionSweepBeforeServing(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	oldOutput := filepath.Join(dir, "tool-output", "call_old")
	recentOutput := filepath.Join(dir, "tool-output", "call_new")
	writeFileAt(t, oldOutput, "old", time.Now().Add(-8*24*time.Hour))
	writeFileAt(t, recentOutput, "new", time.Now())
	staleTemp := filepath.Join(dir, ".attachment-stale")
	writeFileAt(t, staleTemp, "temp", time.Now().Add(-2*time.Hour))
	backupDir := state.BackupDir(dir)
	for i := 0; i < 5; i++ {
		writeFileAt(t, filepath.Join(backupDir, "pre-migrate-1-"+string(rune('a'+i))+".db"),
			"backup", time.Now().Add(time.Duration(i-5)*time.Minute))
	}

	startTestServer(t, daemon.Options{StateDir: dir})

	if _, err := os.Stat(oldOutput); !os.IsNotExist(err) {
		t.Errorf("expired tool output survived startup: %v", err)
	}
	if _, err := os.Stat(staleTemp); !os.IsNotExist(err) {
		t.Errorf("stale temp file survived startup: %v", err)
	}
	if _, err := os.Stat(recentOutput); err != nil {
		t.Errorf("recent tool output was removed: %v", err)
	}
	backups, err := state.ListBackups(backupDir)
	if err != nil {
		t.Fatalf("ListBackups: %v", err)
	}
	if len(backups) != 3 {
		t.Errorf("backups = %d, want 3 after startup retention", len(backups))
	}
}

func writeFileAt(t *testing.T, path, content string, when time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("create directory: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatalf("set mtime: %v", err)
	}
}
