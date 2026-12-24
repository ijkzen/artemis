package state_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// exportArchive exports a fixture session tree and returns the archive bytes.
func exportArchive(t *testing.T, store *state.Store, sessionID string, includeChildren bool) []byte {
	t.Helper()
	var archive bytes.Buffer
	if err := store.ExportSession(context.Background(), sessionID, includeChildren, &archive); err != nil {
		t.Fatalf("ExportSession: %v", err)
	}
	return archive.Bytes()
}

// assertImportedLog compares a source log with its imported copy: identity,
// order, shape, and timestamps are preserved; only the origin event's
// workspace and directory are re-bound to the target, and snapshot metadata is
// dropped because snapshot trees are not portable.
func assertImportedLog(t *testing.T, source, imported []state.Event, workspace *state.Workspace) {
	t.Helper()
	if len(imported) != len(source) {
		t.Fatalf("imported log has %d events, want %d", len(imported), len(source))
	}
	for i := range source {
		want, got := source[i], imported[i]
		if got.ID != want.ID || got.Seq != want.Seq || got.Type != want.Type ||
			got.Version != want.Version || got.CreatedMs != want.CreatedMs {
			t.Errorf("event %d = %s %s seq %d at %d, want %s %s seq %d at %d",
				i, got.ID, got.Type, got.Seq, got.CreatedMs, want.ID, want.Type, want.Seq, want.CreatedMs)
		}
		switch want.Type {
		case protocol.EventSessionCreated:
			sourceData, err := protocol.DecodeEventData(want.Type, want.Version, want.Data)
			if err != nil {
				t.Fatalf("decode source session.created: %v", err)
			}
			importedData, err := protocol.DecodeEventData(got.Type, got.Version, got.Data)
			if err != nil {
				t.Fatalf("decode imported session.created: %v", err)
			}
			sourceCreated := sourceData.(*protocol.SessionCreatedData)
			importedCreated := importedData.(*protocol.SessionCreatedData)
			if importedCreated.WorkspaceID != workspace.ID || importedCreated.Directory != workspace.Root {
				t.Errorf("imported session.created workspace/directory = %q/%q, want %q/%q",
					importedCreated.WorkspaceID, importedCreated.Directory, workspace.ID, workspace.Root)
			}
			sourceCreated.WorkspaceID, sourceCreated.Directory = "", ""
			importedCreated.WorkspaceID, importedCreated.Directory = "", ""
			if !reflect.DeepEqual(importedCreated, sourceCreated) {
				t.Errorf("imported session.created = %+v, want %+v", importedCreated, sourceCreated)
			}
		case protocol.EventSessionForked:
			decoded, err := protocol.DecodeEventData(got.Type, got.Version, got.Data)
			if err != nil {
				t.Fatalf("decode imported session.forked: %v", err)
			}
			forked := decoded.(*protocol.SessionForkedData)
			if forked.WorkspaceID != workspace.ID || forked.Directory != workspace.Root {
				t.Errorf("imported session.forked workspace/directory = %q/%q, want %q/%q",
					forked.WorkspaceID, forked.Directory, workspace.ID, workspace.Root)
			}
		case protocol.EventStepStarted:
			decoded, err := protocol.DecodeEventData(got.Type, got.Version, got.Data)
			if err != nil {
				t.Fatalf("decode imported step.started: %v", err)
			}
			started := decoded.(*protocol.StepStartedData)
			if started.SnapshotID != "" || started.SnapshotTreeID != "" {
				t.Errorf("imported step.started keeps snapshot %q/%q, want none",
					started.SnapshotID, started.SnapshotTreeID)
			}
		case protocol.EventStepEnded:
			decoded, err := protocol.DecodeEventData(got.Type, got.Version, got.Data)
			if err != nil {
				t.Fatalf("decode imported step.ended: %v", err)
			}
			ended := decoded.(*protocol.StepEndedData)
			if ended.SnapshotID != "" || ended.SnapshotTreeID != "" || len(ended.SnapshotFiles) != 0 {
				t.Errorf("imported step.ended = %+v, want no snapshot metadata", ended)
			}
		default:
			if !bytes.Equal(got.Data, want.Data) {
				t.Errorf("event %d (%s) data = %s, want %s", i, want.Type, got.Data, want.Data)
			}
		}
	}
}

func TestImportRoundTripPreservesIDsSequencesAndHistory(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	source := newStore(t)
	_, root, child, attachment := exportFixture(t, source)
	archive := exportArchive(t, source, root.ID, true)

	target := newStore(t)
	workspace := registerDir(t, target)
	result, err := target.ImportSessions(ctx, workspace.ID, bytes.NewReader(archive))
	if err != nil {
		t.Fatalf("ImportSessions: %v", err)
	}
	if result.RootSessionID != root.ID || result.Created != 2 || result.Skipped != 0 {
		t.Errorf("import result = %+v, want root %s, 2 created", *result, root.ID)
	}
	if len(result.SessionIDs) != 2 || result.SessionIDs[0] != root.ID || result.SessionIDs[1] != child.ID {
		t.Errorf("imported IDs = %v, want [%s %s]", result.SessionIDs, root.ID, child.ID)
	}

	assertImportedLog(t, readLog(t, source, root.ID, 0), readLog(t, target, root.ID, 0), workspace)
	assertImportedLog(t, readLog(t, source, child.ID, 0), readLog(t, target, child.ID, 0), workspace)

	importedRoot, err := target.GetSession(ctx, root.ID)
	if err != nil {
		t.Fatalf("GetSession(root): %v", err)
	}
	if importedRoot.WorkspaceID != workspace.ID || importedRoot.Directory != workspace.Root ||
		importedRoot.Title != "renamed root" || importedRoot.Status != state.StatusIdle ||
		importedRoot.ParentID != "" || importedRoot.Depth != 0 {
		t.Errorf("imported root = %+v, want the source's fixed fields in %s", *importedRoot, workspace.ID)
	}
	importedChild, err := target.GetSession(ctx, child.ID)
	if err != nil {
		t.Fatalf("GetSession(child): %v", err)
	}
	if importedChild.ParentID != root.ID || importedChild.Depth != 1 || importedChild.WorkspaceID != workspace.ID {
		t.Errorf("imported child = %+v, want parent %s at depth 1", *importedChild, root.ID)
	}

	sourceState, err := source.SessionState(ctx, root.ID)
	if err != nil {
		t.Fatalf("SessionState(source): %v", err)
	}
	importedState, err := target.SessionState(ctx, root.ID)
	if err != nil {
		t.Fatalf("SessionState(imported): %v", err)
	}
	if len(importedState.Messages) != len(sourceState.Messages) || len(importedState.Messages) != 3 {
		t.Fatalf("imported messages = %d, want the source's %d", len(importedState.Messages), len(sourceState.Messages))
	}
	for i := range sourceState.Messages {
		want, got := sourceState.Messages[i], importedState.Messages[i]
		if got.ID != want.ID || got.Role != want.Role || got.Text != want.Text ||
			got.Status != want.Status || got.Step != want.Step ||
			!reflect.DeepEqual(got.Usage, want.Usage) || len(got.Attachments) != len(want.Attachments) {
			t.Errorf("imported message %d = %+v, want %+v", i, got, want)
		}
	}
	if len(importedState.Todos) != 2 || importedState.Todos[0].ID != sourceState.Todos[0].ID ||
		importedState.Todos[1].Status != sourceState.Todos[1].Status {
		t.Errorf("imported todos = %+v, want %+v", importedState.Todos, sourceState.Todos)
	}
	if len(importedState.Compactions) != 1 || importedState.Compactions[0].ID != sourceState.Compactions[0].ID ||
		importedState.Compactions[0].Summary != sourceState.Compactions[0].Summary ||
		importedState.Compactions[0].FirstKeptMessageID != sourceState.Compactions[0].FirstKeptMessageID {
		t.Errorf("imported compactions = %+v, want %+v", importedState.Compactions, sourceState.Compactions)
	}
	if len(importedState.Inbox) != 1 || importedState.Inbox[0].ID != sourceState.Inbox[0].ID ||
		importedState.Inbox[0].State != protocol.InboxStatePending {
		t.Errorf("imported inbox = %+v, want the source's pending item", importedState.Inbox)
	}
	sourceSkills, err := source.ListSessionSkills(ctx, root.ID)
	if err != nil {
		t.Fatalf("ListSessionSkills(source): %v", err)
	}
	skills, err := target.ListSessionSkills(ctx, root.ID)
	if err != nil || len(skills) != len(sourceSkills) || len(skills) != 1 ||
		skills[0].SkillID != sourceSkills[0].SkillID || skills[0].EventSeq != sourceSkills[0].EventSeq {
		t.Errorf("imported skills = %+v, %v; want %+v", skills, err, sourceSkills)
	}

	// Snapshots are directory-scoped and never exported; an imported session
	// has no historical step-snapshot baselines instead of dangling rows.
	if snapshots, err := target.ListSnapshots(ctx, root.ID); err != nil || len(snapshots) != 0 {
		t.Errorf("imported snapshots = %d, %v; want none", len(snapshots), err)
	}

	// The imported attachment bytes are addressed by the manifest digest and
	// remain readable.
	content, metadata, err := target.OpenAttachment(ctx, attachment.ID)
	if err != nil {
		t.Fatalf("OpenAttachment: %v", err)
	}
	bytesRead, readErr := io.ReadAll(content)
	_ = content.Close()
	if readErr != nil || string(bytesRead) != "attached bytes" || metadata.SessionID != root.ID {
		t.Errorf("imported attachment = %q, %+v, %v; want the source bytes", bytesRead, metadata, readErr)
	}
	attachments, err := target.ListAttachments(ctx, root.ID)
	if err != nil || len(attachments) != 2 {
		t.Fatalf("ListAttachments(imported) = %d, %v; want 2", len(attachments), err)
	}
	var toolAttachment string
	for _, current := range attachments {
		if current.Filename == "tool-output.txt" {
			toolAttachment = current.ID
		}
	}
	if toolAttachment == "" {
		t.Fatal("imported tool attachment is missing")
	}
	// The tool result's attachment reference was rebuilt, so the attachment is
	// still owned by a live call.
	if err := target.DeleteAttachment(ctx, toolAttachment); !errors.Is(err, state.ErrAttachmentReferenced) {
		t.Errorf("DeleteAttachment(tool result) = %v, want ErrAttachmentReferenced", err)
	}

	// The imported session is fully watchable: sync read and log replay agree
	// on the watermark.
	synced, watermark, err := target.SessionSync(ctx, root.ID)
	if err != nil || synced.ID != root.ID {
		t.Fatalf("SessionSync(imported) = %+v, %v", synced, err)
	}
	if watermark != int64(len(readLog(t, source, root.ID, 0))) {
		t.Errorf("imported watermark = %d, want the source's %d", watermark, len(readLog(t, source, root.ID, 0)))
	}
}

func TestImportIsIdempotentAndResumesAnInterruptedImport(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	source := newStore(t)
	_, root, child, _ := exportFixture(t, source)
	archive := exportArchive(t, source, root.ID, true)

	target := newStore(t)
	workspace := registerDir(t, target)
	first, err := target.ImportSessions(ctx, workspace.ID, bytes.NewReader(archive))
	if err != nil || first.Created != 2 {
		t.Fatalf("first ImportSessions = %+v, %v", first, err)
	}

	// A second import of identical content creates nothing.
	second, err := target.ImportSessions(ctx, workspace.ID, bytes.NewReader(archive))
	if err != nil {
		t.Fatalf("second ImportSessions: %v", err)
	}
	if second.Created != 0 || second.Skipped != 2 || second.RootSessionID != root.ID {
		t.Errorf("second import = %+v, want a no-op returning root %s", *second, root.ID)
	}
	sessions, _, err := target.ListSessions(ctx, workspace.ID, "", 50)
	if err != nil || len(sessions) != 2 {
		t.Fatalf("sessions after a duplicate import = %d, %v; want 2", len(sessions), err)
	}

	// An interrupted import commits whole sessions. Deleting the child leaves
	// the root's completed import row, so a retry resumes at the missing child
	// instead of duplicating the root.
	if err := target.DeleteSession(ctx, child.ID); err != nil {
		t.Fatalf("DeleteSession(child): %v", err)
	}
	third, err := target.ImportSessions(ctx, workspace.ID, bytes.NewReader(archive))
	if err != nil {
		t.Fatalf("resumed ImportSessions: %v", err)
	}
	if third.Created != 1 || third.Skipped != 1 || third.RootSessionID != root.ID {
		t.Errorf("resumed import = %+v, want the child recreated and the root skipped", *third)
	}
	if _, err := target.GetSession(ctx, child.ID); err != nil {
		t.Errorf("child after resume: %v", err)
	}
	sessions, _, err = target.ListSessions(ctx, workspace.ID, "", 50)
	if err != nil || len(sessions) != 2 {
		t.Errorf("sessions after resume = %d, %v; want 2", len(sessions), err)
	}
}

func TestImportRefusesDifferingContentUnderAnExistingSessionID(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	source := newStore(t)
	_, root, _, _ := exportFixture(t, source)
	original := exportArchive(t, source, root.ID, true)

	target := newStore(t)
	workspace := registerDir(t, target)
	if _, err := target.ImportSessions(ctx, workspace.ID, bytes.NewReader(original)); err != nil {
		t.Fatalf("first ImportSessions: %v", err)
	}

	// The source moved on: the same session ID now names more history. The
	// server refuses to guess which copy wins.
	if _, err := source.RenameSession(ctx, root.ID, "moved on"); err != nil {
		t.Fatalf("RenameSession: %v", err)
	}
	changed := exportArchive(t, source, root.ID, true)
	if _, err := target.ImportSessions(ctx, workspace.ID, bytes.NewReader(changed)); !errors.Is(err, state.ErrIDConflict) {
		t.Errorf("ImportSessions(differing) = %v, want ErrIDConflict", err)
	}
}

// mutateEntries returns a copy of entries with one entry replaced.
func mutateEntries(entries []archiveEntry, name string, data []byte) []archiveEntry {
	out := make([]archiveEntry, len(entries))
	copy(out, entries)
	for i := range out {
		if out[i].name == name {
			out[i].data = data
			return out
		}
	}
	return append(out, archiveEntry{name: name, data: data})
}

// mutateManifest decodes the archive manifest, lets mutate change it, and
// replaces the entry with the re-encoded result.
func mutateManifest(t *testing.T, entries []archiveEntry, mutate func(*state.ExportManifest)) []archiveEntry {
	t.Helper()
	manifest := manifestOf(t, entries)
	mutate(&manifest)
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("encode manifest: %v", err)
	}
	return mutateEntries(entries, "manifest.json", raw)
}

func TestImportRejectsUnsafeOrUnknownArchiveEntries(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	source := newStore(t)
	_, root, _, _ := exportFixture(t, source)
	base := readArchiveEntries(t, exportArchive(t, source, root.ID, true))
	manifest := manifestOf(t, base)

	cases := map[string][]archiveEntry{
		"parent traversal": append(base, archiveEntry{name: "../evil", data: []byte("x")}),
		"absolute entry":   append(base, archiveEntry{name: "/tmp/evil", data: []byte("x")}),
		"backslash entry":  append(base, archiveEntry{name: `sessions\..\evil`, data: []byte("x")}),
		"unknown entry":    append(base, archiveEntry{name: "secrets.txt", data: []byte("x")}),
		"duplicate entry":  append(base, base[0]),
		"attachment child": append(base, archiveEntry{
			name: "attachments/" + manifest.Attachments[0].ID + "/extra", data: []byte("x"),
		}),
	}
	for name, entries := range cases {
		target := newStore(t)
		workspace := registerDir(t, target)
		_, err := target.ImportSessions(ctx, workspace.ID, bytes.NewReader(writeArchive(t, entries)))
		if !errors.Is(err, state.ErrImportInvalid) {
			t.Errorf("%s: ImportSessions = %v, want ErrImportInvalid", name, err)
		}
	}
}

func TestImportRejectsMalformedManifestMetadata(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	source := newStore(t)
	_, root, _, _ := exportFixture(t, source)
	base := readArchiveEntries(t, exportArchive(t, source, root.ID, true))

	cases := map[string]func(*testing.T, []archiveEntry) []archiveEntry{
		"newer format": func(t *testing.T, entries []archiveEntry) []archiveEntry {
			return mutateManifest(t, entries, func(manifest *state.ExportManifest) {
				manifest.FormatVersion = state.ExportFormatVersion + 1
			})
		},
		"wrong format": func(t *testing.T, entries []archiveEntry) []archiveEntry {
			return mutateManifest(t, entries, func(manifest *state.ExportManifest) {
				manifest.Format = "something.else"
			})
		},
		"absolute directory": func(t *testing.T, entries []archiveEntry) []archiveEntry {
			return mutateManifest(t, entries, func(manifest *state.ExportManifest) {
				manifest.Sessions[1].DirectoryMode = state.ExportDirectoryRelative
				manifest.Sessions[1].Directory = "/etc"
			})
		},
		"missing manifest": func(t *testing.T, entries []archiveEntry) []archiveEntry {
			var out []archiveEntry
			for _, entry := range entries {
				if entry.name != "manifest.json" {
					out = append(out, entry)
				}
			}
			return out
		},
	}
	for name, build := range cases {
		target := newStore(t)
		workspace := registerDir(t, target)
		entries := build(t, base)
		_, err := target.ImportSessions(ctx, workspace.ID, bytes.NewReader(writeArchive(t, entries)))
		if !errors.Is(err, state.ErrImportInvalid) {
			t.Errorf("%s: ImportSessions = %v, want ErrImportInvalid", name, err)
		}
	}
}

func TestImportRejectsHashTopologyAndCountMismatches(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	source := newStore(t)
	_, root, child, _ := exportFixture(t, source)
	base := readArchiveEntries(t, exportArchive(t, source, root.ID, true))

	findAttachmentEntry := func(entries []archiveEntry) (string, []byte) {
		for _, entry := range entries {
			if strings.HasPrefix(entry.name, "attachments/") {
				return entry.name, entry.data
			}
		}
		t.Fatal("archive has no attachment entry")
		return "", nil
	}

	attachmentName, attachmentBytes := findAttachmentEntry(base)
	tampered := append([]byte(nil), attachmentBytes...)
	tampered[0] ^= 0xff

	cases := map[string][]archiveEntry{
		"attachment digest": mutateEntries(base, attachmentName, tampered),
		"event count": mutateManifest(t, base, func(manifest *state.ExportManifest) {
			manifest.Counts.Events++
		}),
		"session event hash": mutateManifest(t, base, func(manifest *state.ExportManifest) {
			manifest.Sessions[0].EventsSHA256 = strings.Repeat("0", 64)
		}),
		"session message hash": mutateManifest(t, base, func(manifest *state.ExportManifest) {
			manifest.Sessions[0].MessagesSHA256 = strings.Repeat("0", 64)
		}),
		"session state hash": mutateManifest(t, base, func(manifest *state.ExportManifest) {
			manifest.Sessions[0].StateSHA256 = strings.Repeat("0", 64)
		}),
		"session attachment count": mutateManifest(t, base, func(manifest *state.ExportManifest) {
			manifest.Sessions[0].AttachmentCount++
		}),
		"unknown parent": mutateManifest(t, base, func(manifest *state.ExportManifest) {
			manifest.Sessions[1].ParentID = protocol.NewID(protocol.PrefixSession)
		}),
		"child first": mutateManifest(t, base, func(manifest *state.ExportManifest) {
			manifest.Sessions[0], manifest.Sessions[1] = manifest.Sessions[1], manifest.Sessions[0]
		}),
		"root renamed": mutateManifest(t, base, func(manifest *state.ExportManifest) {
			manifest.RootSessionID = child.ID
		}),
		"duplicate session": mutateManifest(t, base, func(manifest *state.ExportManifest) {
			manifest.Sessions[1].ID = manifest.Sessions[0].ID
		}),
		"missing attachment": mutateManifest(t, base, func(manifest *state.ExportManifest) {
			manifest.Attachments = manifest.Attachments[1:]
			manifest.Counts.Attachments--
		}),
	}
	for name, entries := range cases {
		target := newStore(t)
		workspace := registerDir(t, target)
		_, err := target.ImportSessions(ctx, workspace.ID, bytes.NewReader(writeArchive(t, entries)))
		if !errors.Is(err, state.ErrImportInvalid) {
			t.Errorf("%s: ImportSessions = %v, want ErrImportInvalid", name, err)
		}
	}
}

func TestReimportingOwnExportIsANoOp(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace, root, child, _ := exportFixture(t, store)
	archive := exportArchive(t, store, root.ID, true)

	// The source carries step snapshots; import strips them. Comparing the
	// stored events in the same canonical form makes the source's own export a
	// no-op instead of an id_conflict.
	result, err := store.ImportSessions(ctx, workspace.ID, bytes.NewReader(archive))
	if err != nil {
		t.Fatalf("ImportSessions(own export): %v", err)
	}
	if result.Created != 0 || result.Skipped != 2 || result.RootSessionID != root.ID {
		t.Errorf("own export import = %+v, want a no-op returning root %s", *result, root.ID)
	}
	sessions, _, err := store.ListSessions(ctx, workspace.ID, "", 50)
	if err != nil || len(sessions) != 2 {
		t.Errorf("sessions after own export import = %d, %v; want the source and child", len(sessions), err)
	}
	if _, err := store.GetSession(ctx, child.ID); err != nil {
		t.Errorf("GetSession(child): %v", err)
	}
}

func TestImportIntoAnotherWorkspaceConflictsInsteadOfSkipping(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace, root, child, _ := exportFixture(t, store)
	other := registerDir(t, store)
	archive := exportArchive(t, store, root.ID, true)

	// Record completed import rows in the source workspace first, so the same
	// archive hash is already known to this server.
	first, err := store.ImportSessions(ctx, workspace.ID, bytes.NewReader(archive))
	if err != nil || first.Created != 0 || first.Skipped != 2 {
		t.Fatalf("own export import = %+v, %v; want a no-op", first, err)
	}

	// Session IDs are global. Importing the same archive into another
	// workspace cannot preserve them there, so it is a conflict, never a
	// silent no-op.
	if _, err := store.ImportSessions(ctx, other.ID, bytes.NewReader(archive)); !errors.Is(err, state.ErrIDConflict) {
		t.Errorf("ImportSessions(other workspace) = %v, want ErrIDConflict", err)
	}
	if sessions, _, err := store.ListSessions(ctx, other.ID, "", 50); err != nil || len(sessions) != 0 {
		t.Errorf("other workspace sessions = %d, %v; want 0", len(sessions), err)
	}

	// A partial resume in the other workspace must not create a child whose
	// parent lives in the source workspace.
	if err := store.DeleteSession(ctx, child.ID); err != nil {
		t.Fatalf("DeleteSession(child): %v", err)
	}
	if _, err := store.ImportSessions(ctx, other.ID, bytes.NewReader(archive)); !errors.Is(err, state.ErrIDConflict) {
		t.Errorf("resume into other workspace = %v, want ErrIDConflict", err)
	}
	if sessions, _, err := store.ListSessions(ctx, other.ID, "", 50); err != nil || len(sessions) != 0 {
		t.Errorf("other workspace sessions after resume = %d, %v; want 0", len(sessions), err)
	}

	// Resuming in the original workspace still recreates only the missing
	// child.
	resumed, err := store.ImportSessions(ctx, workspace.ID, bytes.NewReader(archive))
	if err != nil {
		t.Fatalf("ImportSessions(resume): %v", err)
	}
	if resumed.Created != 1 || resumed.Skipped != 1 {
		t.Errorf("resume = %+v, want the child recreated and the root skipped", *resumed)
	}
}
