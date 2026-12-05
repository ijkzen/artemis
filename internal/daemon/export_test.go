package daemon_test

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	ht "github.com/ogen-go/ogen/http"

	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// exportHandler opens a store with one prompt-carrying session.
func exportHandler(t *testing.T) (*daemon.Handler, *state.Store, *state.Session) {
	t.Helper()
	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	workspace, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, workspace.ID, "exported")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	attachment, err := store.CreateAttachment(ctx, state.NewAttachment{
		SessionID: session.ID,
		Filename:  "note.txt",
		Reader:    strings.NewReader("daemon export bytes"),
	})
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	if _, _, err := store.AdmitPrompt(ctx, session.ID, state.Prompt{
		Text:          "question",
		Delivery:      protocol.InboxDeliveryQueue,
		AttachmentIDs: []string{attachment.ID},
	}, state.DefaultInboxLimit); err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	handler := daemon.NewHandler(store, protocol.Meta{}, nil, nil, nil, false)
	return handler, store, session
}

func TestExportHandlerStreamsANamedZip(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	handler, _, session := exportHandler(t)
	response, err := handler.ExportSession(ctx, protocol.ExportSessionParams{
		ID:              protocol.ID(session.ID),
		IncludeChildren: protocol.NewOptBool(true),
	})
	if err != nil {
		t.Fatalf("ExportSession: %v", err)
	}
	disposition := response.ContentDisposition.Or("")
	if !strings.Contains(disposition, session.ID) || !strings.Contains(disposition, "artemis-session.zip") {
		t.Errorf("Content-Disposition = %q, want the archive filename", disposition)
	}
	archive, err := io.ReadAll(response.Response.Data)
	if err != nil {
		t.Fatalf("read export: %v", err)
	}
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatalf("zip.NewReader: %v", err)
	}
	names := map[string]bool{}
	for _, file := range reader.File {
		names[file.Name] = true
	}
	for _, want := range []string{
		"manifest.json",
		"sessions/" + session.ID + "/events.ndjson",
		"sessions/" + session.ID + "/messages.ndjson",
		"sessions/" + session.ID + "/state.json",
	} {
		if !names[want] {
			t.Errorf("archive has no %s", want)
		}
	}
}

func TestExportHandlerMapsItsRefusals(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	handler, store, session := exportHandler(t)
	_, err := handler.ExportSession(ctx, protocol.ExportSessionParams{
		ID: protocol.ID(protocol.NewID(protocol.PrefixSession)),
	})
	wantAPICode(t, err, 404, "session_not_found")

	if _, err := store.Append(ctx, session.ID, protocol.EventExecutionStarted, protocol.EventVersion1,
		[]byte(`{"model":"fake"}`)); err != nil {
		t.Fatalf("append execution.started: %v", err)
	}
	_, err = handler.ExportSession(ctx, protocol.ExportSessionParams{ID: protocol.ID(session.ID)})
	wantAPICode(t, err, 409, "busy")
}

func TestImportHandlerImportsAndMapsItsRefusals(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	sourceHandler, sourceStore, source := exportHandler(t)
	exported, err := sourceHandler.ExportSession(ctx, protocol.ExportSessionParams{
		ID: protocol.ID(source.ID),
	})
	if err != nil {
		t.Fatalf("ExportSession: %v", err)
	}
	archive, err := io.ReadAll(exported.Response.Data)
	if err != nil {
		t.Fatalf("read export: %v", err)
	}

	targetStore, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open(target): %v", err)
	}
	t.Cleanup(func() { _ = targetStore.Close() })
	workspace, err := targetStore.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace(target): %v", err)
	}
	handler := daemon.NewHandler(targetStore, protocol.Meta{}, nil, nil, nil, false)

	request := func(data []byte) *protocol.ImportSessionsReq {
		return &protocol.ImportSessionsReq{
			File: []ht.MultipartFile{{
				Name: "session.zip", File: bytes.NewReader(data), Size: int64(len(data)),
			}},
			WorkspaceID: protocol.ID(workspace.ID),
		}
	}
	result, err := handler.ImportSessions(ctx, request(archive))
	if err != nil {
		t.Fatalf("ImportSessions: %v", err)
	}
	if string(result.RootSessionID) != source.ID || result.Created != 1 || result.Skipped != 0 {
		t.Errorf("import result = %+v, want root %s created once", result, source.ID)
	}
	if _, err := targetStore.GetSession(ctx, source.ID); err != nil {
		t.Errorf("GetSession(imported): %v", err)
	}

	again, err := handler.ImportSessions(ctx, request(archive))
	if err != nil {
		t.Fatalf("ImportSessions(again): %v", err)
	}
	if again.Created != 0 || again.Skipped != 1 {
		t.Errorf("second import = %+v, want a no-op", again)
	}

	_, err = handler.ImportSessions(ctx, request([]byte("not a zip")))
	wantAPICode(t, err, 400, "invalid_import")

	_, err = handler.ImportSessions(ctx, &protocol.ImportSessionsReq{WorkspaceID: protocol.ID(workspace.ID)})
	wantAPICode(t, err, 400, "invalid_body")

	// The source moved on, so the same session ID carries different content.
	if _, err := sourceStore.RenameSession(ctx, source.ID, "moved on"); err != nil {
		t.Fatalf("RenameSession: %v", err)
	}
	changed, err := sourceHandler.ExportSession(ctx, protocol.ExportSessionParams{ID: protocol.ID(source.ID)})
	if err != nil {
		t.Fatalf("ExportSession(changed): %v", err)
	}
	changedArchive, err := io.ReadAll(changed.Response.Data)
	if err != nil {
		t.Fatalf("read changed export: %v", err)
	}
	_, err = handler.ImportSessions(ctx, request(changedArchive))
	wantAPICode(t, err, 409, "id_conflict")
}
