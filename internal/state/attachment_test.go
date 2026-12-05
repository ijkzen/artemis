package state_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// upload stores one attachment for session and returns its metadata.
func upload(t *testing.T, store *state.Store, sessionID, name string, content []byte) *state.Attachment {
	t.Helper()
	attachment, err := store.CreateAttachment(context.Background(), state.NewAttachment{
		SessionID: sessionID,
		Filename:  name,
		Reader:    bytes.NewReader(content),
	})
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	return attachment
}

// blobFiles counts the published blobs under the store.
func blobFiles(t *testing.T, store *state.Store) int {
	t.Helper()
	count := 0
	err := filepath.WalkDir(store.Blobs.Root(), func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		count++
		return nil
	})
	if err != nil {
		t.Fatalf("walk blob store: %v", err)
	}
	return count
}

// stagingFiles counts leftover intake temp files in the state directory.
func stagingFiles(t *testing.T, store *state.Store) int {
	t.Helper()
	entries, err := os.ReadDir(store.Dir)
	if err != nil {
		t.Fatalf("read state directory: %v", err)
	}
	count := 0
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".attachment-") {
			count++
		}
	}
	return count
}

func TestCreateAttachmentClassifiesAndDeduplicates(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")
	ctx := context.Background()

	first := upload(t, store, session.ID, "one.txt", []byte("hello\n"))
	second := upload(t, store, session.ID, "two.txt", []byte("hello\n"))
	if first.Kind != "text" || first.MIME != "text/plain" || first.Size != 6 {
		t.Errorf("first = %+v, want text/plain of 6 bytes", *first)
	}
	if first.SHA256 != second.SHA256 {
		t.Errorf("identical bytes hashed differently: %s vs %s", first.SHA256, second.SHA256)
	}
	if first.ID == second.ID {
		t.Errorf("distinct uploads share an attachment ID %s", first.ID)
	}
	if got := blobFiles(t, store); got != 1 {
		t.Errorf("blob files = %d, want one content-addressed copy", got)
	}

	file, attachment, err := store.OpenAttachment(ctx, first.ID)
	if err != nil {
		t.Fatalf("OpenAttachment: %v", err)
	}
	defer func() { _ = file.Close() }()
	content, err := io.ReadAll(file)
	if err != nil {
		t.Fatalf("read attachment: %v", err)
	}
	if string(content) != "hello\n" || attachment.SHA256 != first.SHA256 {
		t.Errorf("stored bytes = %q, metadata = %+v", content, *attachment)
	}
	if got := stagingFiles(t, store); got != 0 {
		t.Errorf("left %d staged intake files", got)
	}
}

func TestCreateAttachmentTranscodesUTF16(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")

	// UTF-16 LE with a BOM: "hi".
	attachment, err := store.CreateAttachment(context.Background(), state.NewAttachment{
		SessionID: session.ID,
		Filename:  "utf16.txt",
		Reader:    bytes.NewReader([]byte{0xff, 0xfe, 'h', 0, 'i', 0}),
	})
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	if attachment.Kind != "text" || attachment.MIME != "text/plain" {
		t.Errorf("classification = %+v, want text/plain", *attachment)
	}
	file, _, err := store.OpenAttachment(context.Background(), attachment.ID)
	if err != nil {
		t.Fatalf("OpenAttachment: %v", err)
	}
	defer func() { _ = file.Close() }()
	content, _ := io.ReadAll(file)
	if string(content) != "hi" {
		t.Errorf("stored bytes = %q, want transcoded UTF-8 %q", content, "hi")
	}
}

func TestCreateAttachmentRejectsOversizeWithoutBlobOrRow(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")

	_, err := store.CreateAttachment(context.Background(), state.NewAttachment{
		SessionID: session.ID,
		Filename:  "big.bin",
		Reader:    bytes.NewReader(bytes.Repeat([]byte{0xAB}, 17)),
		MaxBytes:  16,
	})
	if !errors.Is(err, state.ErrAttachmentTooLarge) {
		t.Fatalf("oversize intake = %v, want ErrAttachmentTooLarge", err)
	}
	attachments, err := store.ListAttachments(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("ListAttachments: %v", err)
	}
	if len(attachments) != 0 {
		t.Errorf("attachments = %d after a refused upload", len(attachments))
	}
	if got := blobFiles(t, store); got != 0 {
		t.Errorf("blob files = %d after a refused upload", got)
	}
	if got := stagingFiles(t, store); got != 0 {
		t.Errorf("staged files = %d after a refused upload", got)
	}
}

func TestAttachmentReferencesBlockDeletion(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")
	ctx := context.Background()

	referenced, err := store.CreateAttachment(ctx, state.NewAttachment{
		SessionID: session.ID,
		Filename:  "image.png",
		Reader:    bytes.NewReader(pngHeader()),
		RefType:   state.AttachmentRefToolCall,
		RefID:     protocol.NewID(protocol.PrefixToolCall),
	})
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	if err := store.DeleteAttachment(ctx, referenced.ID); !errors.Is(err, state.ErrAttachmentReferenced) {
		t.Errorf("delete referenced = %v, want ErrAttachmentReferenced", err)
	}

	unreferenced := upload(t, store, session.ID, "notes.txt", []byte("notes"))
	if err := store.DeleteAttachment(ctx, unreferenced.ID); err != nil {
		t.Errorf("delete unreferenced = %v, want nil", err)
	}
	if _, err := store.GetAttachment(ctx, unreferenced.ID); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("get deleted = %v, want ErrNotFound", err)
	}
}

func TestPromptAttachmentsAreDurableAndRedacted(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")
	ctx := context.Background()

	const canary = "CANARY-7f3a-attachment-bytes"
	attachment := upload(t, store, session.ID, "notes.txt", []byte(canary))

	message, _, err := store.AdmitPrompt(ctx, session.ID, state.Prompt{
		Text:          "look at this",
		Delivery:      protocol.InboxDeliveryQueue,
		AttachmentIDs: []string{attachment.ID},
	}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	if len(message.Attachments) != 1 || message.Attachments[0].ID != attachment.ID {
		t.Fatalf("message attachments = %+v, want %s", message.Attachments, attachment.ID)
	}
	if got := message.Attachments[0].Filename; got != "notes.txt" {
		t.Errorf("attachment filename = %q", got)
	}

	syncState, err := store.SessionState(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionState: %v", err)
	}
	if len(syncState.Messages) != 1 || len(syncState.Messages[0].Attachments) != 1 {
		t.Fatalf("sync messages = %+v, want one with one attachment", syncState.Messages)
	}

	// The durable log carries identity and metadata, never the bytes.
	events := readLog(t, store, session.ID, 0)
	var created string
	for _, event := range events {
		if event.Type == protocol.EventMessageCreated {
			created = string(event.Data)
		}
	}
	if created == "" {
		t.Fatal("message.created missing from the log")
	}
	if strings.Contains(created, canary) {
		t.Errorf("message.created carries attachment bytes: %s", created)
	}
	for _, want := range []string{attachment.ID, attachment.SHA256, "notes.txt"} {
		if !strings.Contains(created, want) {
			t.Errorf("message.created missing %q: %s", want, created)
		}
	}

	// The reference is a GC root.
	if err := store.DeleteAttachment(ctx, attachment.ID); !errors.Is(err, state.ErrAttachmentReferenced) {
		t.Errorf("delete referenced = %v, want ErrAttachmentReferenced", err)
	}

	// Idempotent re-admission returns the same attachment metadata.
	clientID := protocol.NewID(protocol.PrefixMessage)
	first, _, err := store.AdmitPrompt(ctx, session.ID, state.Prompt{
		ClientID: clientID, Text: "again", Delivery: protocol.InboxDeliveryQueue,
		AttachmentIDs: []string{attachment.ID},
	}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("first AdmitPrompt: %v", err)
	}
	second, _, err := store.AdmitPrompt(ctx, session.ID, state.Prompt{
		ClientID: clientID, Text: "again", Delivery: protocol.InboxDeliveryQueue,
	}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("repeat AdmitPrompt: %v", err)
	}
	if len(second.Attachments) != 1 || second.Attachments[0].ID != first.Attachments[0].ID {
		t.Errorf("repeat admission attachments = %+v", second.Attachments)
	}
}

func TestPromptAttachmentLimits(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")
	elsewhere := createSession(t, store, workspace.ID, "")
	ctx := context.Background()

	ids := make([]string, 9)
	for i := range ids {
		ids[i] = upload(t, store, session.ID, "file.txt", []byte("x")).ID
	}
	_, _, err := store.AdmitPrompt(ctx, session.ID, state.Prompt{
		Text: "too many", Delivery: protocol.InboxDeliveryQueue, AttachmentIDs: ids,
	}, state.DefaultInboxLimit)
	if !errors.Is(err, state.ErrTooManyAttachments) {
		t.Errorf("nine attachments = %v, want ErrTooManyAttachments", err)
	}
	if got := len(readLog(t, store, session.ID, 0)); got != 1 {
		t.Errorf("log grew to %d events after a refused prompt", got)
	}

	foreign := upload(t, store, elsewhere.ID, "other.txt", []byte("y"))
	_, _, err = store.AdmitPrompt(ctx, session.ID, state.Prompt{
		Text: "foreign", Delivery: protocol.InboxDeliveryQueue, AttachmentIDs: []string{foreign.ID},
	}, state.DefaultInboxLimit)
	if !errors.Is(err, state.ErrInvalidAttachment) {
		t.Errorf("foreign attachment = %v, want ErrInvalidAttachment", err)
	}

	_, _, err = store.AdmitPrompt(ctx, session.ID, state.Prompt{
		Text: "missing", Delivery: protocol.InboxDeliveryQueue,
		AttachmentIDs: []string{protocol.NewID(protocol.PrefixAttachment)},
	}, state.DefaultInboxLimit)
	if !errors.Is(err, state.ErrInvalidAttachment) {
		t.Errorf("missing attachment = %v, want ErrInvalidAttachment", err)
	}
}

func TestDirectoryListingAttachment(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")

	attachment, err := store.CreateDirectoryAttachment(context.Background(), session.ID,
		"repo.listing.md", []byte("# listing\n"))
	if err != nil {
		t.Fatalf("CreateDirectoryAttachment: %v", err)
	}
	if attachment.Kind != "directory" || attachment.MIME != "text/markdown" {
		t.Errorf("listing = %+v, want directory/text/markdown", *attachment)
	}

	if _, err := store.CreateDirectoryAttachment(context.Background(), session.ID,
		"big.listing.md", bytes.Repeat([]byte("x"), 64*1024+1)); !errors.Is(err, state.ErrAttachmentTooLarge) {
		t.Errorf("oversize listing = %v, want ErrAttachmentTooLarge", err)
	}
}

// pngHeader is enough bytes for the classifier to call the content an image;
// dimensions are best-effort and may stay zero for this fixture.
func pngHeader() []byte {
	return append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, make([]byte, 16)...)
}

// The event payload is JSON; this guard makes an accidental raw-byte field in
// the attachment metadata fail loudly.
func TestMessageCreatedAttachmentMetadataIsJSONClean(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")

	attachment := upload(t, store, session.ID, "bin.dat", []byte{0x00, 0xff, 0x10})
	message, _, err := store.AdmitPrompt(context.Background(), session.ID, state.Prompt{
		Text: "binary", Delivery: protocol.InboxDeliveryQueue,
		AttachmentIDs: []string{attachment.ID},
	}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	if message.Attachments[0].Kind != "binary" {
		t.Errorf("kind = %q, want binary", message.Attachments[0].Kind)
	}
	raw, err := json.Marshal(message.Attachments[0])
	if err != nil {
		t.Fatalf("marshal metadata: %v", err)
	}
	if bytes.Contains(raw, []byte{0x00, 0xff}) {
		t.Errorf("metadata carries raw bytes: %s", raw)
	}
}

func TestPromptAttachmentDuplicatesAreRefused(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")
	ctx := context.Background()

	attachment := upload(t, store, session.ID, "one.txt", []byte("x"))
	_, _, err := store.AdmitPrompt(ctx, session.ID, state.Prompt{
		Text: "twice", Delivery: protocol.InboxDeliveryQueue,
		AttachmentIDs: []string{attachment.ID, attachment.ID},
	}, state.DefaultInboxLimit)
	if !errors.Is(err, state.ErrInvalidAttachment) {
		t.Errorf("duplicate attachment = %v, want ErrInvalidAttachment", err)
	}
}

func TestPromptAttachmentTotalSizeIsCapped(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")
	ctx := context.Background()

	const each = 14 << 20 // three files exceed the 40 MiB message cap
	ids := make([]string, 3)
	for i := range ids {
		attachment, err := store.CreateAttachment(ctx, state.NewAttachment{
			SessionID: session.ID,
			Filename:  "chunk.bin",
			Reader:    bytes.NewReader(bytes.Repeat([]byte{byte(i)}, each)),
		})
		if err != nil {
			t.Fatalf("CreateAttachment: %v", err)
		}
		ids[i] = attachment.ID
	}
	_, _, err := store.AdmitPrompt(ctx, session.ID, state.Prompt{
		Text: "too big", Delivery: protocol.InboxDeliveryQueue, AttachmentIDs: ids,
	}, state.DefaultInboxLimit)
	if !errors.Is(err, state.ErrMessageAttachmentsTooLarge) {
		t.Errorf("42 MiB of attachments = %v, want ErrMessageAttachmentsTooLarge", err)
	}
	if got := len(readLog(t, store, session.ID, 0)); got != 1 {
		t.Errorf("log grew to %d events after a refused prompt", got)
	}
}
