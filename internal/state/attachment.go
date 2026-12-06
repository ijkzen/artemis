package state

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ijkzen/artemis/internal/media"
	"github.com/ijkzen/artemis/protocol"
)

// Attachment errors, matched with errors.Is.
var (
	// ErrAttachmentTooLarge reports an upload above the single-file limit.
	ErrAttachmentTooLarge = errors.New("state: attachment exceeds the size limit")
	// ErrTooManyAttachments reports a message naming more file parts than the
	// protocol allows.
	ErrTooManyAttachments = errors.New("state: too many attachments")
	// ErrMessageAttachmentsTooLarge reports a message whose attachment bytes
	// exceed the per-message cap.
	ErrMessageAttachmentsTooLarge = errors.New("state: message attachments exceed the size limit")
	// ErrInvalidAttachment reports an attachment that does not belong to the
	// session that names it.
	ErrInvalidAttachment = errors.New("state: attachment does not belong to the session")
	// ErrAttachmentReferenced reports a delete of an attachment that still has
	// a live reference.
	ErrAttachmentReferenced = errors.New("state: attachment is referenced")
)

// Attachment reference owners.
const (
	// AttachmentRefMessage names a user message that carries a prompt part.
	AttachmentRefMessage = "message"
	// AttachmentRefToolCall names the tool call whose result carries the
	// attachment.
	AttachmentRefToolCall = "tool_call"
)

// Attachment is one stored attachment's durable metadata. The bytes are in
// the blob store, addressed by SHA256.
type Attachment struct {
	ID          string
	SessionID   string
	WorkspaceID string
	Filename    string
	MIME        string
	Size        int64
	SHA256      string
	Kind        media.Kind
	Width       int
	Height      int
	CreatedMs   int64
}

// NewAttachment is one intake request. The bytes are classified server-side;
// Filename is display metadata only, and RefType/RefID optionally bind the
// attachment to the durable fact that owns it.
type NewAttachment struct {
	SessionID  string
	Filename   string
	Reader     io.Reader
	MaxBytes   int64
	RefType    string
	RefID      string
	RefOrdinal int
}

// CreateAttachment stores bytes and their metadata. The blob is published
// only after the whole stream is read, classified, and within the limit, so a
// refused intake leaves no partial blob.
func (s *Store) CreateAttachment(ctx context.Context, in NewAttachment) (*Attachment, error) {
	s.blobMu.RLock()
	defer s.blobMu.RUnlock()
	session, err := s.GetSession(ctx, in.SessionID)
	if err != nil {
		return nil, err
	}
	if in.Reader == nil {
		return nil, fmt.Errorf("state: create attachment: nil reader")
	}
	if in.RefType != "" && in.RefType != AttachmentRefMessage && in.RefType != AttachmentRefToolCall {
		return nil, fmt.Errorf("state: create attachment: unknown ref type %q", in.RefType)
	}
	limit := in.MaxBytes
	if limit <= 0 {
		limit = media.MaxUploadBytes
	}

	staged, size, err := stageAttachment(ctx, s.Dir, in.Reader, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = removeStaged(staged) }()

	info, err := classifyAttachment(ctx, staged, size)
	if err != nil {
		return nil, err
	}
	// A UTF-16 stream was transcoded in place, so the stored size is the
	// transcoded one, not the uploaded one.
	if stat, err := staged.File.Stat(); err == nil {
		size = stat.Size()
	}
	return s.storeStagedAttachment(ctx, session, staged, size, info, in)
}

// CreateDirectoryAttachment stores a generated directory listing. The caller
// supplies the classified form because a listing is synthesized, not
// uploaded; every byte still goes through the blob store.
func (s *Store) CreateDirectoryAttachment(ctx context.Context, sessionID, filename string, content []byte) (*Attachment, error) {
	s.blobMu.RLock()
	defer s.blobMu.RUnlock()
	session, err := s.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	staged, size, err := stageAttachment(ctx, s.Dir, bytes.NewReader(content), media.MaxListingBytes)
	if err != nil {
		return nil, err
	}
	defer func() { _ = removeStaged(staged) }()
	info := media.Info{Kind: media.KindDirectory, MIME: media.MIMEMarkdown}
	return s.storeStagedAttachment(ctx, session, staged, size, info, NewAttachment{
		SessionID: sessionID,
		Filename:  filename,
	})
}

// CreateWorkspaceAttachment stores bytes with no session owner, such as the
// larger or binary content of an MCP resource read. The row names only its
// workspace; it is served by its ID, swept with the other unreferenced
// uploads, and never exported, because no session carries it.
func (s *Store) CreateWorkspaceAttachment(ctx context.Context, workspaceID, filename string, reader io.Reader, maxBytes int64) (*Attachment, error) {
	s.blobMu.RLock()
	defer s.blobMu.RUnlock()
	if _, err := s.GetWorkspace(ctx, workspaceID); err != nil {
		return nil, err
	}
	if reader == nil {
		return nil, fmt.Errorf("state: create workspace attachment: nil reader")
	}
	limit := maxBytes
	if limit <= 0 {
		limit = media.MaxUploadBytes
	}

	staged, size, err := stageAttachment(ctx, s.Dir, reader, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = removeStaged(staged) }()

	info, err := classifyAttachment(ctx, staged, size)
	if err != nil {
		return nil, err
	}
	// A UTF-16 stream was transcoded in place, so the stored size is the
	// transcoded one, not the uploaded one.
	if stat, err := staged.File.Stat(); err == nil {
		size = stat.Size()
	}
	if _, err := staged.File.Seek(0, io.SeekStart); err != nil {
		return nil, fmt.Errorf("state: read staged attachment: %w", err)
	}
	hash, stored, err := s.Blobs.Put(ctx, staged.File)
	if err != nil {
		return nil, err
	}
	if stored != size {
		return nil, fmt.Errorf("state: create workspace attachment: stored %d of %d bytes", stored, size)
	}

	attachment := &Attachment{
		ID:          protocol.NewID(protocol.PrefixAttachment),
		WorkspaceID: workspaceID,
		Filename:    sanitizeFilename(filename),
		MIME:        info.MIME,
		Size:        size,
		SHA256:      hash.String(),
		Kind:        info.Kind,
		Width:       info.Width,
		Height:      info.Height,
		CreatedMs:   nowMs(),
	}
	err = s.write(ctx, func(ctx context.Context, w *writeTx) error {
		if _, err := w.tx.ExecContext(ctx, `
			INSERT INTO attachments (id, session_id, workspace_id, filename, mime, size, sha256,
			                         kind, width, height, created_ms)
			VALUES (?, NULL, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			attachment.ID, attachment.WorkspaceID, attachment.Filename,
			attachment.MIME, attachment.Size, attachment.SHA256, attachment.Kind,
			attachment.Width, attachment.Height, attachment.CreatedMs); err != nil {
			return fmt.Errorf("state: insert workspace attachment: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return attachment, nil
}

// storeStagedAttachment publishes a classified staged file and records its
// metadata. It owns the staged file's lifecycle.
func (s *Store) storeStagedAttachment(ctx context.Context, session *Session, staged *stagedAttachment, size int64, info media.Info, in NewAttachment) (*Attachment, error) {
	if _, err := staged.File.Seek(0, io.SeekStart); err != nil {
		return nil, fmt.Errorf("state: read staged attachment: %w", err)
	}

	hash, stored, err := s.Blobs.Put(ctx, staged.File)
	if err != nil {
		return nil, err
	}
	if stored != size {
		return nil, fmt.Errorf("state: create attachment: stored %d of %d bytes", stored, size)
	}

	attachment := &Attachment{
		ID:          protocol.NewID(protocol.PrefixAttachment),
		SessionID:   session.ID,
		WorkspaceID: session.WorkspaceID,
		Filename:    sanitizeFilename(in.Filename),
		MIME:        info.MIME,
		Size:        size,
		SHA256:      hash.String(),
		Kind:        info.Kind,
		Width:       info.Width,
		Height:      info.Height,
		CreatedMs:   nowMs(),
	}
	err = s.write(ctx, func(ctx context.Context, w *writeTx) error {
		if _, err := w.tx.ExecContext(ctx, `
			INSERT INTO attachments (id, session_id, workspace_id, filename, mime, size, sha256,
			                         kind, width, height, created_ms)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			attachment.ID, attachment.SessionID, attachment.WorkspaceID, attachment.Filename,
			attachment.MIME, attachment.Size, attachment.SHA256, attachment.Kind,
			attachment.Width, attachment.Height, attachment.CreatedMs); err != nil {
			return fmt.Errorf("state: insert attachment: %w", err)
		}
		if in.RefType != "" {
			if err := insertAttachmentRef(ctx, w.tx, attachment.ID, in.RefType, in.RefID,
				in.RefOrdinal, attachment.CreatedMs); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return attachment, nil
}

// stagedAttachment is one intake temp file.
type stagedAttachment struct {
	File *os.File
	Path string
}

// stageAttachment copies at most limit bytes to a private temp file. A larger
// stream fails with ErrAttachmentTooLarge and leaves nothing behind.
func stageAttachment(ctx context.Context, dir string, r io.Reader, limit int64) (*stagedAttachment, int64, error) {
	file, err := os.CreateTemp(dir, ".attachment-*")
	if err != nil {
		return nil, 0, fmt.Errorf("state: stage attachment: %w", err)
	}
	staged := &stagedAttachment{File: file, Path: file.Name()}
	n, err := io.Copy(file, io.LimitReader(contextReader{ctx: ctx, r: r}, limit+1))
	if err != nil {
		_ = removeStaged(staged)
		return nil, 0, fmt.Errorf("state: stage attachment: %w", err)
	}
	if n > limit {
		_ = removeStaged(staged)
		return nil, 0, fmt.Errorf("%w: limit %d bytes", ErrAttachmentTooLarge, limit)
	}
	return staged, n, nil
}

// removeStaged closes and removes a staged file. It is safe to call twice.
func removeStaged(staged *stagedAttachment) error {
	if staged == nil {
		return nil
	}
	var errs []error
	if staged.File != nil {
		errs = append(errs, staged.File.Close())
		staged.File = nil
	}
	if staged.Path != "" {
		if err := os.Remove(staged.Path); err != nil && !os.IsNotExist(err) {
			errs = append(errs, err)
		}
		staged.Path = ""
	}
	return errors.Join(errs...)
}

// classifyAttachment inspects a staged file and returns its kind, MIME, and
// image dimensions. UTF-16 text with a BOM is transcoded in place.
func classifyAttachment(ctx context.Context, staged *stagedAttachment, size int64) (media.Info, error) {
	if err := ctx.Err(); err != nil {
		return media.Info{}, err
	}
	head, err := readHead(staged.File)
	if err != nil {
		return media.Info{}, err
	}
	if info := media.Sniff(head); info.Kind != "" {
		if info.Kind == media.KindImage {
			if _, err := staged.File.Seek(0, io.SeekStart); err != nil {
				return media.Info{}, fmt.Errorf("state: classify attachment: %w", err)
			}
			info.Width, info.Height = media.ImageDimensions(staged.File)
		}
		return info, nil
	}

	switch media.DetectEncoding(head) {
	case media.EncodingUnsupported:
		return media.Info{Kind: media.KindBinary, MIME: media.MIMEOctetStream}, nil
	case media.EncodingUTF16:
		if err := transcodeStaged(staged); err != nil {
			return media.Info{}, err
		}
		if _, err := staged.File.Seek(0, io.SeekStart); err != nil {
			return media.Info{}, fmt.Errorf("state: classify attachment: %w", err)
		}
		// The transcoded stream is re-inspected below.
	}
	if _, err := staged.File.Seek(0, io.SeekStart); err != nil {
		return media.Info{}, fmt.Errorf("state: classify attachment: %w", err)
	}
	text, err := media.IsText(staged.File)
	if err != nil {
		return media.Info{}, err
	}
	if text {
		return media.Info{Kind: media.KindText, MIME: media.MIMETextPlain}, nil
	}
	return media.Info{Kind: media.KindBinary, MIME: media.MIMEOctetStream}, nil
}

// readHead returns up to one kilobyte from the start of file.
func readHead(file *os.File) ([]byte, error) {
	head := make([]byte, 1024)
	n, err := file.ReadAt(head, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("state: classify attachment: %w", err)
	}
	return head[:n], nil
}

// transcodeStaged replaces a UTF-16 staged file with its UTF-8 form.
func transcodeStaged(staged *stagedAttachment) error {
	if _, err := staged.File.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("state: transcode attachment: %w", err)
	}
	output, err := os.CreateTemp(filepath.Dir(staged.Path), ".attachment-utf8-*")
	if err != nil {
		return fmt.Errorf("state: transcode attachment: %w", err)
	}
	if err := media.TranscodeUTF16(staged.File, output); err != nil {
		_ = output.Close()
		_ = os.Remove(output.Name())
		return err
	}
	if err := output.Sync(); err != nil {
		_ = output.Close()
		_ = os.Remove(output.Name())
		return fmt.Errorf("state: transcode attachment: %w", err)
	}
	_ = staged.File.Close()
	_ = os.Remove(staged.Path)
	staged.File = output
	staged.Path = output.Name()
	return nil
}

// GetAttachment returns one attachment's metadata.
func (s *Store) GetAttachment(ctx context.Context, id string) (*Attachment, error) {
	return scanAttachment(s.Read.QueryRowContext(ctx, attachmentSelect+` WHERE id = ?`, id))
}

// ListAttachments returns a session's attachments, oldest first.
func (s *Store) ListAttachments(ctx context.Context, sessionID string) ([]Attachment, error) {
	return listAttachments(ctx, s.Read, sessionID)
}

// listAttachments reads a session's attachment rows through q. Fork uses it
// inside its write transaction.
func listAttachments(ctx context.Context, q queryContexter, sessionID string) ([]Attachment, error) {
	rows, err := q.QueryContext(ctx, attachmentSelect+`
		WHERE session_id = ? ORDER BY created_ms, id`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("state: list attachments: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return scanAttachments(rows)
}

// OpenAttachment returns the stored bytes and the metadata they belong to.
func (s *Store) OpenAttachment(ctx context.Context, id string) (io.ReadCloser, *Attachment, error) {
	s.blobMu.RLock()
	attachment, err := s.GetAttachment(ctx, id)
	if err != nil {
		s.blobMu.RUnlock()
		return nil, nil, err
	}
	hash, err := decodeDigest(attachment.SHA256)
	if err != nil {
		s.blobMu.RUnlock()
		return nil, nil, fmt.Errorf("state: attachment %s has a malformed digest", id)
	}
	file, err := s.Blobs.Open(hash)
	// The lease covers lookup and open. After that the caller holds an open
	// file descriptor: an unlink cannot break the read, and a Windows removal
	// simply fails and is retried by the next sweep.
	s.blobMu.RUnlock()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, fmt.Errorf("%w: attachment blob %s", ErrNotFound, id)
		}
		return nil, nil, err
	}
	return file, attachment, nil
}

// DeleteAttachment removes an unreferenced attachment. A referenced
// attachment fails with ErrAttachmentReferenced.
func (s *Store) DeleteAttachment(ctx context.Context, id string) error {
	return s.write(ctx, func(ctx context.Context, w *writeTx) error {
		var refs int
		err := w.tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM attachment_refs WHERE attachment_id = ?`, id).Scan(&refs)
		if err != nil {
			return fmt.Errorf("state: count attachment refs: %w", err)
		}
		if refs > 0 {
			return fmt.Errorf("%w: %d references", ErrAttachmentReferenced, refs)
		}
		result, err := w.tx.ExecContext(ctx, `DELETE FROM attachments WHERE id = ?`, id)
		if err != nil {
			return fmt.Errorf("state: delete attachment: %w", err)
		}
		if err := requireRow(result, id); err != nil {
			return fmt.Errorf("%w: attachment %s", ErrNotFound, id)
		}
		return nil
	})
}

// ReadAttachments resolves and validates the attachments one prompt names.
// It runs inside the admission transaction so the size and ownership checks
// cannot race a delete.
func readAttachments(ctx context.Context, tx *sql.Tx, sessionID string, ids []string) ([]Attachment, error) {
	if len(ids) > media.MaxFilesPerMessage {
		return nil, fmt.Errorf("%w: %d files, limit %d",
			ErrTooManyAttachments, len(ids), media.MaxFilesPerMessage)
	}
	attachments := make([]Attachment, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	var total int64
	for _, id := range ids {
		if _, duplicate := seen[id]; duplicate {
			return nil, fmt.Errorf("%w: %s is named twice", ErrInvalidAttachment, id)
		}
		seen[id] = struct{}{}
		attachment, err := scanAttachment(tx.QueryRowContext(ctx, attachmentSelect+` WHERE id = ?`, id))
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				return nil, fmt.Errorf("%w: %s", ErrInvalidAttachment, id)
			}
			return nil, err
		}
		if attachment.SessionID != sessionID {
			return nil, fmt.Errorf("%w: %s", ErrInvalidAttachment, id)
		}
		total += attachment.Size
		attachments = append(attachments, *attachment)
	}
	if total > media.MaxMessageAttachmentBytes {
		return nil, fmt.Errorf("%w: %d bytes, limit %d",
			ErrMessageAttachmentsTooLarge, total, media.MaxMessageAttachmentBytes)
	}
	return attachments, nil
}

// insertAttachmentRef records one durable reference. The attachment row must
// already exist.
func insertAttachmentRef(ctx context.Context, tx *sql.Tx, attachmentID, refType, refID string, ordinal int, createdMs int64) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO attachment_refs (attachment_id, ref_type, ref_id, ord, created_ms)
		VALUES (?, ?, ?, ?, ?)`,
		attachmentID, refType, refID, ordinal, createdMs)
	if err != nil {
		return fmt.Errorf("state: insert attachment ref: %w", err)
	}
	return nil
}

// queryContexter is satisfied by both *sql.DB and *sql.Tx.
type queryContexter interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// messageAttachments loads the attachments of every message in one session,
// keyed by message ID and in part order.
func messageAttachments(ctx context.Context, q queryContexter, sessionID string) (map[string][]Attachment, error) {
	return queryMessageAttachments(ctx, q, sessionID, "")
}

// queryMessageAttachments groups a session's message attachments by owner.
// extra is an additional WHERE predicate on the attachment_refs alias ar.
func queryMessageAttachments(ctx context.Context, q queryContexter, sessionID, extra string, args ...any) (map[string][]Attachment, error) {
	query := `
		SELECT ar.ref_id, a.id, a.session_id, a.workspace_id, a.filename, a.mime, a.size,
		       a.sha256, a.kind, a.width, a.height, a.created_ms
		FROM attachment_refs ar JOIN attachments a ON a.id = ar.attachment_id
		WHERE ar.ref_type = ? AND a.session_id = ? ` + extra + `
		ORDER BY ar.ord`
	queryArgs := append([]any{AttachmentRefMessage, sessionID}, args...)
	rows, err := q.QueryContext(ctx, query, queryArgs...)
	if err != nil {
		return nil, fmt.Errorf("state: read message attachments: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := map[string][]Attachment{}
	for rows.Next() {
		var messageID string
		var attachment Attachment
		if err := rows.Scan(&messageID, &attachment.ID, &attachment.SessionID,
			&attachment.WorkspaceID, &attachment.Filename, &attachment.MIME,
			&attachment.Size, &attachment.SHA256, &attachment.Kind,
			&attachment.Width, &attachment.Height, &attachment.CreatedMs); err != nil {
			return nil, fmt.Errorf("state: read message attachment: %w", err)
		}
		out[messageID] = append(out[messageID], attachment)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: read message attachments: %w", err)
	}
	return out, nil
}

// attachmentData renders attachment metadata for a durable message event.
// Only identity and display metadata cross the log; the bytes never do.
func attachmentData(attachments []Attachment) []protocol.MessageAttachmentData {
	if len(attachments) == 0 {
		return nil
	}
	out := make([]protocol.MessageAttachmentData, len(attachments))
	for i, attachment := range attachments {
		out[i] = protocol.MessageAttachmentData{
			AttachmentID: attachment.ID,
			Filename:     attachment.Filename,
			MIME:         attachment.MIME,
			Size:         attachment.Size,
			SHA256:       attachment.SHA256,
			Kind:         string(attachment.Kind),
			Width:        attachment.Width,
			Height:       attachment.Height,
		}
	}
	return out
}

// readMessageAttachments returns the attachments of one message in part
// order.
func readMessageAttachments(ctx context.Context, q queryContexter, sessionID, messageID string) ([]Attachment, error) {
	grouped, err := queryMessageAttachments(ctx, q, sessionID, "AND ar.ref_id = ?", messageID)
	if err != nil {
		return nil, err
	}
	return grouped[messageID], nil
}

const attachmentSelect = `
	SELECT id, COALESCE(session_id, ''), workspace_id, filename, mime, size, sha256, kind, width, height, created_ms
	FROM attachments`

func scanAttachment(row scanner) (*Attachment, error) {
	var attachment Attachment
	err := row.Scan(&attachment.ID, &attachment.SessionID, &attachment.WorkspaceID,
		&attachment.Filename, &attachment.MIME, &attachment.Size, &attachment.SHA256,
		&attachment.Kind, &attachment.Width, &attachment.Height, &attachment.CreatedMs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: attachment", ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("state: read attachment: %w", err)
	}
	return &attachment, nil
}

func scanAttachments(rows *sql.Rows) ([]Attachment, error) {
	var attachments []Attachment
	for rows.Next() {
		attachment, err := scanAttachment(rows)
		if err != nil {
			return nil, err
		}
		attachments = append(attachments, *attachment)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: read attachments: %w", err)
	}
	return attachments, nil
}

// sanitizeFilename reduces a client-supplied name to display metadata. The
// blob path never contains it, so this only prevents control characters and
// path syntax from reaching a download header or a client save dialog.
func sanitizeFilename(name string) string {
	name = strings.ReplaceAll(name, `\`, "/")
	name = filepath.Base(name)
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '/' {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." {
		return "attachment"
	}
	if len(name) > 255 {
		for len(name) > 255 {
			_, size := utf8.DecodeLastRuneInString(name)
			name = name[:len(name)-size]
		}
	}
	return name
}
