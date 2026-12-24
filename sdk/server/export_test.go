package server_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ijkzen/artemis/protocol"
	"github.com/ijkzen/artemis/sdk"
	"github.com/ijkzen/artemis/sdk/server"
)

// waitIdle waits for the runtime to finish the execution a prompt starts. Only
// an idle session exports. An idle read alone is not enough: it can win the
// race before execution.started commits, so the terminal execution must also
// be visible.
func waitIdle(t *testing.T, ctx context.Context, client *sdk.Client, id protocol.ID) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		sync, err := client.SessionSync(ctx, id)
		// A session settles once no execution is open: idle after a
		// completed or interrupted run, failed after a failed one — this
		// test's prompt has no provider behind it, so failing is its rest.
		if err == nil && sync.Session.Status != protocol.SessionStatusBusy {
			if execution, ok := sync.Execution.Get(); ok && execution.Status != protocol.ExecutionStatusRunning {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("session %s did not settle: %v", id, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSDKExportAndImportRoundTrip(t *testing.T) {
	clearCatalogEnvironment(t)

	ctx := context.Background()
	source, err := server.Start(ctx, server.Options{StateDir: t.TempDir(), ConfigHome: t.TempDir(), Logger: quietLogger()})
	if err != nil {
		t.Fatalf("Start(source): %v", err)
	}
	t.Cleanup(func() { _ = source.Shutdown(context.Background()) })
	sourceClient, err := source.Client()
	if err != nil {
		t.Fatalf("Client(source): %v", err)
	}
	sourceWorkspace := createWorkspace(t, sourceClient)
	session := createSession(t, sourceClient, sourceWorkspace.ID, "exported")
	if _, err := sourceClient.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "hello export"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	waitIdle(t, ctx, sourceClient, session.ID)

	var archive bytes.Buffer
	if err := sourceClient.ExportSession(ctx, session.ID, true, &archive); err != nil {
		t.Fatalf("ExportSession: %v", err)
	}
	if archive.Len() == 0 {
		t.Fatal("ExportSession wrote an empty archive")
	}

	target, err := server.Start(ctx, server.Options{StateDir: t.TempDir(), ConfigHome: t.TempDir(), Logger: quietLogger()})
	if err != nil {
		t.Fatalf("Start(target): %v", err)
	}
	t.Cleanup(func() { _ = target.Shutdown(context.Background()) })
	targetClient, err := target.Client()
	if err != nil {
		t.Fatalf("Client(target): %v", err)
	}
	targetWorkspace := createWorkspace(t, targetClient)

	result, err := targetClient.ImportSessions(ctx, targetWorkspace.ID, "session.zip",
		bytes.NewReader(archive.Bytes()), int64(archive.Len()))
	if err != nil {
		t.Fatalf("ImportSessions: %v", err)
	}
	if result.RootSessionID != session.ID || result.Created != 1 || result.Skipped != 0 {
		t.Errorf("import result = %+v, want root %s created once", result, session.ID)
	}
	imported, err := targetClient.GetSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("GetSession(imported): %v", err)
	}
	if imported.WorkspaceID != targetWorkspace.ID || imported.Title != "exported" {
		t.Errorf("imported session = %+v, want the target workspace", imported)
	}
	sync, err := targetClient.SessionSync(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionSync(imported): %v", err)
	}
	found := false
	for _, message := range sync.Messages {
		if message.Role == protocol.MessageRoleUser && message.Text == "hello export" {
			found = true
		}
	}
	if !found || sync.Watermark < 2 {
		t.Errorf("imported sync = %d messages, watermark %d; want the prompt and its log",
			len(sync.Messages), sync.Watermark)
	}

	again, err := targetClient.ImportSessions(ctx, targetWorkspace.ID, "session.zip",
		bytes.NewReader(archive.Bytes()), int64(archive.Len()))
	if err != nil {
		t.Fatalf("ImportSessions(again): %v", err)
	}
	if again.Created != 0 || again.Skipped != 1 {
		t.Errorf("second import = %+v, want a no-op", again)
	}

	_, err = targetClient.ImportSessions(ctx, targetWorkspace.ID, "bad.zip", bytes.NewReader([]byte("nope")), 4)
	var api *sdk.APIError
	if !errors.As(err, &api) || api.Status != 400 || api.Code != "invalid_import" {
		t.Errorf("ImportSessions(invalid) = %v, want a 400 invalid_import APIError", err)
	}
}
