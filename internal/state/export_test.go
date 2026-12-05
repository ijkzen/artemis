package state_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/todo"
	"github.com/ijkzen/artemis/protocol"
)

// exportFixture builds a small session tree with a completed turn, a tool
// attachment, a compaction, a todo list, an active skill, a rename, and a
// child session. Everything an export has to carry is present.
func exportFixture(t *testing.T, store *state.Store) (*state.Workspace, *state.Session, *state.Session, *state.Attachment) {
	t.Helper()
	ctx := context.Background()
	workspace := registerDir(t, store)
	root := createSession(t, store, workspace.ID, "exported root")

	messageAttachment, err := store.CreateAttachment(ctx, state.NewAttachment{
		SessionID: root.ID,
		Filename:  "note.txt",
		Reader:    strings.NewReader("attached bytes"),
	})
	if err != nil {
		t.Fatalf("CreateAttachment(message): %v", err)
	}
	first, _, err := store.AdmitPrompt(ctx, root.ID, state.Prompt{
		Text:          "first question",
		Delivery:      protocol.InboxDeliveryQueue,
		AttachmentIDs: []string{messageAttachment.ID},
	}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt(first): %v", err)
	}

	execution, err := store.Append(ctx, root.ID, protocol.EventExecutionStarted, protocol.EventVersion1,
		[]byte(`{"model":"fake"}`))
	if err != nil {
		t.Fatalf("append execution.started: %v", err)
	}
	toolCallID := protocol.NewID(protocol.PrefixToolCall)
	toolAttachment, err := store.CreateAttachment(ctx, state.NewAttachment{
		SessionID: root.ID,
		Filename:  "tool-output.txt",
		Reader:    strings.NewReader("tool bytes"),
		RefType:   state.AttachmentRefToolCall,
		RefID:     toolCallID,
	})
	if err != nil {
		t.Fatalf("CreateAttachment(tool): %v", err)
	}
	assistantID := protocol.NewID(protocol.PrefixMessage)
	startSnapshot := protocol.NewID(protocol.PrefixSnapshot)
	endSnapshot := protocol.NewID(protocol.PrefixSnapshot)
	if _, err := store.AppendBatch(ctx, root.ID,
		eventInput(t, protocol.EventInboxDelivered, &protocol.InboxDeliveredData{
			ItemID: first.ID, ExecutionID: execution.ID,
		}),
		eventInput(t, protocol.EventStepStarted, &protocol.StepStartedData{
			Step: 1, MessageID: assistantID,
			SnapshotID: startSnapshot, SnapshotTreeID: strings.Repeat("1", 40),
		}),
		eventInput(t, protocol.EventMessageStarted, &protocol.MessageStartedData{
			MessageID: assistantID, Step: 1,
		}),
		eventInput(t, protocol.EventToolCalled, &protocol.ToolCalledData{
			ToolCallID: toolCallID, Tool: "read", Title: "read note.txt",
			Input: []byte(`{"path":"note.txt"}`), MessageID: assistantID,
		}),
		eventInput(t, protocol.EventToolSuccess, &protocol.ToolSuccessData{
			ToolCallID: toolCallID, Tool: "read", DurationMs: 3,
			Content: []protocol.ToolContentPart{
				{Type: "text", Text: "read 12 bytes"},
				{Type: "file", AttachmentID: toolAttachment.ID, Name: "tool-output.txt", MIME: "text/plain"},
			},
		}),
		eventInput(t, protocol.EventMessageCompleted, &protocol.MessageCompletedData{
			MessageID: assistantID, Text: "first answer",
			Usage: &protocol.UsageData{InputTokens: 7, OutputTokens: 2},
		}),
		eventInput(t, protocol.EventStepEnded, &protocol.StepEndedData{
			Step: 1, SnapshotID: endSnapshot, SnapshotTreeID: strings.Repeat("2", 40),
			SnapshotFiles: []protocol.SnapshotFileData{{Path: "note.txt", Status: "modified"}},
		}),
		eventInput(t, protocol.EventInboxConsumed, &protocol.InboxConsumedData{ItemID: first.ID}),
		eventInput(t, protocol.EventExecutionSucceeded, &protocol.ExecutionSucceededData{}),
	); err != nil {
		t.Fatalf("append completed turn: %v", err)
	}

	second, _, err := store.AdmitPrompt(ctx, root.ID, state.Prompt{
		Text: "second question", Delivery: protocol.InboxDeliveryQueue,
	}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt(second): %v", err)
	}
	if _, err := store.AppendCompaction(ctx, root.ID, state.CompactionInput{
		Agent:                      "compaction",
		Trigger:                    protocol.CompactionTriggerManual,
		Summary:                    "## Objective\nkeep the history",
		FirstKeptMessageID:         second.ID,
		SummarizedThroughMessageID: first.ID,
		BeforeTokens:               100,
		AfterTokens:                40,
	}); err != nil {
		t.Fatalf("AppendCompaction: %v", err)
	}
	if _, _, err := store.ReplaceTodos(ctx, root.ID, []todo.Input{
		{Content: "write the code", Status: todo.Completed},
		{Content: "review the code", Status: todo.InProgress},
	}); err != nil {
		t.Fatalf("ReplaceTodos: %v", err)
	}
	if _, err := store.Append(ctx, root.ID, protocol.EventSessionSkillActivated, protocol.EventVersion1,
		[]byte(`{"skillID":"go-testing"}`)); err != nil {
		t.Fatalf("append session.skill.activated: %v", err)
	}
	if _, err := store.RenameSession(ctx, root.ID, "renamed root"); err != nil {
		t.Fatalf("RenameSession: %v", err)
	}

	child, err := store.CreateChildSession(ctx, root.ID, "child", "")
	if err != nil {
		t.Fatalf("CreateChildSession: %v", err)
	}
	if _, _, err := store.AdmitPrompt(ctx, child.ID, state.Prompt{
		Text: "child question", Delivery: protocol.InboxDeliveryQueue,
	}, state.DefaultInboxLimit); err != nil {
		t.Fatalf("AdmitPrompt(child): %v", err)
	}
	return workspace, root, child, messageAttachment
}

type archiveEntry struct {
	name string
	data []byte
}

// readArchiveEntries returns every entry of a zip in stored order.
func readArchiveEntries(t *testing.T, archive []byte) []archiveEntry {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatalf("zip.NewReader: %v", err)
	}
	var entries []archiveEntry
	for _, file := range reader.File {
		opened, err := file.Open()
		if err != nil {
			t.Fatalf("open %s: %v", file.Name, err)
		}
		data, err := io.ReadAll(opened)
		_ = opened.Close()
		if err != nil {
			t.Fatalf("read %s: %v", file.Name, err)
		}
		entries = append(entries, archiveEntry{name: file.Name, data: data})
	}
	return entries
}

// writeArchive builds a zip from entries in the given order.
func writeArchive(t *testing.T, entries []archiveEntry) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for _, entry := range entries {
		file, err := writer.Create(entry.name)
		if err != nil {
			t.Fatalf("create %s: %v", entry.name, err)
		}
		if _, err := file.Write(entry.data); err != nil {
			t.Fatalf("write %s: %v", entry.name, err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buffer.Bytes()
}

// entryMap indexes archive entries by name.
func entryMap(entries []archiveEntry) map[string][]byte {
	out := make(map[string][]byte, len(entries))
	for _, entry := range entries {
		out[entry.name] = entry.data
	}
	return out
}

// manifestOf decodes the archive's manifest.
func manifestOf(t *testing.T, entries []archiveEntry) state.ExportManifest {
	t.Helper()
	raw, ok := entryMap(entries)["manifest.json"]
	if !ok {
		t.Fatal("archive has no manifest.json")
	}
	var manifest state.ExportManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	return manifest
}

func TestExportWritesAVersionedZipWithoutAbsolutePaths(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace, root, child, attachment := exportFixture(t, store)

	var archive bytes.Buffer
	if err := store.ExportSession(ctx, root.ID, true, &archive); err != nil {
		t.Fatalf("ExportSession: %v", err)
	}
	entries := readArchiveEntries(t, archive.Bytes())
	byName := entryMap(entries)

	manifest := manifestOf(t, entries)
	if manifest.Format != state.ExportFormat || manifest.FormatVersion != state.ExportFormatVersion {
		t.Errorf("manifest format = %q v%d, want %q v%d",
			manifest.Format, manifest.FormatVersion, state.ExportFormat, state.ExportFormatVersion)
	}
	if manifest.RootSessionID != root.ID {
		t.Errorf("rootSessionID = %q, want %q", manifest.RootSessionID, root.ID)
	}
	if manifest.ProtocolVersion != protocol.ProtocolVersion ||
		manifest.EventSchemaVersion != protocol.EventSchemaVersion {
		t.Errorf("manifest versions = %q/%d, want %q/%d",
			manifest.ProtocolVersion, manifest.EventSchemaVersion,
			protocol.ProtocolVersion, protocol.EventSchemaVersion)
	}
	if len(manifest.Sessions) != 2 || manifest.Sessions[0].ID != root.ID || manifest.Sessions[1].ID != child.ID {
		t.Fatalf("manifest sessions = %+v, want the root then the child", manifest.Sessions)
	}
	if manifest.Sessions[1].ParentID != root.ID {
		t.Errorf("child parentID = %q, want %q", manifest.Sessions[1].ParentID, root.ID)
	}
	for _, session := range manifest.Sessions {
		if session.DirectoryMode != state.ExportDirectoryWorkspaceRoot || session.Directory != "" {
			t.Errorf("session %s directory = %q/%q, want workspace_root", session.ID,
				session.DirectoryMode, session.Directory)
		}
		for name, hash := range map[string]string{
			"events": session.EventsSHA256, "messages": session.MessagesSHA256, "state": session.StateSHA256,
		} {
			if decoded, err := hex.DecodeString(hash); err != nil || len(decoded) != 32 {
				t.Errorf("session %s %s hash = %q, want a SHA-256 digest", session.ID, name, hash)
			}
		}
		if _, ok := byName["sessions/"+session.ID+"/events.ndjson"]; !ok {
			t.Errorf("archive has no events.ndjson for %s", session.ID)
		}
		if _, ok := byName["sessions/"+session.ID+"/messages.ndjson"]; !ok {
			t.Errorf("archive has no messages.ndjson for %s", session.ID)
		}
		if _, ok := byName["sessions/"+session.ID+"/state.json"]; !ok {
			t.Errorf("archive has no state.json for %s", session.ID)
		}
	}
	if manifest.Counts.Sessions != 2 {
		t.Errorf("counts.sessions = %d, want 2", manifest.Counts.Sessions)
	}
	if manifest.Counts.Attachments != 2 || len(manifest.Attachments) != 2 {
		t.Fatalf("manifest attachments = %d/%d, want 2", manifest.Counts.Attachments, len(manifest.Attachments))
	}
	rootAttachment := ""
	for _, entry := range manifest.Attachments {
		if _, ok := byName["attachments/"+entry.ID]; !ok {
			t.Errorf("archive has no bytes for attachment %s", entry.ID)
		}
		if entry.SessionID == root.ID && entry.ID == attachment.ID {
			rootAttachment = entry.ID
		}
	}
	if rootAttachment == "" {
		t.Errorf("manifest does not list the message attachment %s", attachment.ID)
	}

	// No entry name and no entry byte may carry the absolute workspace root.
	for _, entry := range entries {
		if strings.HasPrefix(entry.name, "/") || strings.Contains(entry.name, "..") {
			t.Errorf("archive entry name %q is not relative and clean", entry.name)
		}
		if bytes.Contains(entry.data, []byte(workspace.Root)) {
			t.Errorf("archive entry %s leaks the absolute workspace root", entry.name)
		}
	}
}

func TestExportRefusesABusySession(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")
	if _, err := store.Append(ctx, session.ID, protocol.EventExecutionStarted, protocol.EventVersion1,
		[]byte(`{"model":"fake"}`)); err != nil {
		t.Fatalf("append execution.started: %v", err)
	}

	var archive bytes.Buffer
	if err := store.ExportSession(ctx, session.ID, true, &archive); !errors.Is(err, state.ErrSessionBusy) {
		t.Fatalf("ExportSession(busy) = %v, want ErrSessionBusy", err)
	}
	if archive.Len() != 0 {
		t.Errorf("busy export wrote %d bytes, want none", archive.Len())
	}
	if err := store.ExportSession(ctx, protocol.NewID(protocol.PrefixSession), true, &archive); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("ExportSession(unknown) = %v, want ErrNotFound", err)
	}
}

func TestExportIncludesAncestorsSoTopologyStaysResolvable(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	_, root, child, _ := exportFixture(t, store)

	// Exporting a child keeps the parent chain: the imported archive must never
	// name a parent it does not carry.
	entries := readArchiveEntries(t, exportArchive(t, store, child.ID, true))
	manifest := manifestOf(t, entries)
	if manifest.RootSessionID != root.ID || len(manifest.Sessions) != 2 ||
		manifest.Sessions[0].ID != root.ID || manifest.Sessions[1].ID != child.ID {
		t.Errorf("child export sessions = %+v, root %s; want the parent chain root then child",
			manifest.Sessions, manifest.RootSessionID)
	}

	// Without children, a root export carries only the root.
	entries = readArchiveEntries(t, exportArchive(t, store, root.ID, false))
	manifest = manifestOf(t, entries)
	if len(manifest.Sessions) != 1 || manifest.Sessions[0].ID != root.ID {
		t.Errorf("root export without children sessions = %+v, want only the root", manifest.Sessions)
	}

	// The child-only archive imports into a fresh server and keeps the link.
	target := newStore(t)
	workspace := registerDir(t, target)
	if _, err := target.ImportSessions(ctx, workspace.ID, bytes.NewReader(exportArchive(t, store, child.ID, true))); err != nil {
		t.Fatalf("ImportSessions(child export): %v", err)
	}
	imported, err := target.GetSession(ctx, child.ID)
	if err != nil || imported.ParentID != root.ID || imported.Depth != 1 {
		t.Errorf("imported child = %+v, %v; want parent %s at depth 1", imported, err, root.ID)
	}
}
