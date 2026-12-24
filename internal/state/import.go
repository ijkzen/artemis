package state

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/ijkzen/artemis/internal/media"
	"github.com/ijkzen/artemis/protocol"
)

// Archive validation limits. Declared sizes bound what the importer reads; the
// ratio and entry limits stop a compression bomb before any entry expands.
const (
	importMaxEntries    = 200000
	importMaxLineBytes  = 8 << 20
	importMaxManifest   = 8 << 20
	importMaxState      = 64 << 20
	importMaxRatio      = 100
	importMinRatioBytes = 1 << 16
)

// ImportResult reports what one import committed.
type ImportResult struct {
	// RootSessionID is the archive's topmost session, imported or already
	// present.
	RootSessionID string
	// SessionIDs lists every session the archive names, parents first.
	SessionIDs []string
	// Created is how many sessions this call added.
	Created int
	// Skipped is how many sessions were already present: completed import rows
	// or byte-identical content.
	Skipped int
}

// importArchive is a validated archive staged on disk. Attachment bytes are
// already in the blob store; nothing in SQLite has changed yet.
type importArchive struct {
	manifest    ExportManifest
	contentHash string
	workspace   *Workspace
	sessions    []*importSession
	byID        map[string]*importSession
	attachments map[string]ExportAttachment
}

type importSession struct {
	manifest       ExportSessionManifest
	directory      string
	events         *zip.File
	messages       *zip.File
	state          *zip.File
	eventCount     int64
	lastEventSeq   int64
	messageCount   int64
	attachmentList []ExportAttachment
}

// importTarget is where one imported session lands.
type importTarget struct {
	workspaceID string
	directory   string
}

// archiveEnvelope is the NDJSON event shape the importer accepts. It is the
// stored wire envelope without a workspace identity.
type archiveEnvelope struct {
	ID        string          `json:"id"`
	Created   int64           `json:"created"`
	Type      string          `json:"type"`
	Data      json.RawMessage `json:"data"`
	SessionID string          `json:"sessionID"`
	Durable   *archiveDurable `json:"durable"`
}

type archiveDurable struct {
	AggregateID string `json:"aggregateID"`
	Seq         int64  `json:"seq"`
	Version     int64  `json:"version"`
}

// importEvent is one canonicalized event ready for projection replay.
type importEvent struct {
	ID        string
	Seq       int64
	Type      string
	Version   int64
	CreatedMs int64
	Data      []byte
}

// ImportSessions stages, validates, and imports a session archive into the
// explicit workspace. The whole archive is validated before the first session
// commits; each session then commits in its own transaction together with an
// import row, so an interrupted import resumes at the first missing session.
func (s *Store) ImportSessions(ctx context.Context, workspaceID string, r io.Reader) (*ImportResult, error) {
	workspace, err := s.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, fmt.Errorf("%w: empty archive", ErrImportInvalid)
	}

	staged, size, contentHash, err := stageImportArchive(ctx, s.Dir, r)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = staged.Close()
		_ = os.Remove(staged.Name())
	}()

	archive, err := zip.NewReader(staged, size)
	if err != nil {
		return nil, fmt.Errorf("%w: not a zip archive: %v", ErrImportInvalid, err)
	}
	parsed, err := s.parseImportArchive(ctx, archive, workspace, contentHash)
	if err != nil {
		return nil, err
	}

	result := &ImportResult{RootSessionID: parsed.manifest.RootSessionID}
	for _, session := range parsed.sessions {
		result.SessionIDs = append(result.SessionIDs, session.manifest.ID)
	}

	// Preflight every session before committing anything. A conflict anywhere
	// leaves the store untouched.
	skip := make([]bool, len(parsed.sessions))
	needsRow := make([]bool, len(parsed.sessions))
	for i, session := range parsed.sessions {
		existing, err := s.GetSession(ctx, session.manifest.ID)
		switch {
		case errors.Is(err, ErrNotFound):
		case err != nil:
			return nil, err
		default:
			if imported, err := s.importRowComplete(ctx, parsed.contentHash, session.manifest.ID, workspace.ID); err != nil {
				return nil, err
			} else if imported {
				skip[i] = true
				continue
			}
			matches, err := s.sessionMatchesArchive(ctx, s.Read, existing, session, parsed)
			if err != nil {
				return nil, err
			}
			if !matches {
				return nil, fmt.Errorf("%w: session %s", ErrIDConflict, session.manifest.ID)
			}
			skip[i] = true
			needsRow[i] = true
		}
	}

	for i, session := range parsed.sessions {
		if skip[i] && !needsRow[i] {
			result.Skipped++
			continue
		}
		created, err := s.commitImportSession(ctx, parsed, session, skip[i])
		if err != nil {
			return nil, err
		}
		if created {
			result.Created++
		} else {
			result.Skipped++
		}
	}
	return result, nil
}

// importRowComplete reports whether this archive hash already committed this
// session in the target workspace. The workspace join matters: an identical
// session ID imported elsewhere is a global ID collision, not a no-op, so a
// row from another workspace never short-circuits the import.
func (s *Store) importRowComplete(ctx context.Context, contentHash, sessionID, workspaceID string) (bool, error) {
	var state string
	err := s.Read.QueryRowContext(ctx, `
		SELECT i.state FROM imports i JOIN sessions s ON s.id = i.session_id
		WHERE i.content_hash = ? AND i.session_id = ? AND s.workspace_id = ?`,
		contentHash, sessionID, workspaceID).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("state: read import row: %w", err)
	}
	return state == "complete", nil
}

// stageImportArchive copies the upload to a private file while hashing it.
// The actual-byte cap is enforced on the copy, so a declared size cannot
// overrun it.
func stageImportArchive(ctx context.Context, dir string, r io.Reader) (*os.File, int64, string, error) {
	file, err := os.CreateTemp(dir, ".import-*")
	if err != nil {
		return nil, 0, "", fmt.Errorf("state: stage import archive: %w", err)
	}
	cleanup := func() {
		_ = file.Close()
		_ = os.Remove(file.Name())
	}
	hasher := sha256.New()
	n, err := io.Copy(io.MultiWriter(file, hasher), io.LimitReader(contextReader{ctx: ctx, r: r}, MaxImportBytes+1))
	if err != nil {
		cleanup()
		return nil, 0, "", fmt.Errorf("state: stage import archive: %w", err)
	}
	if n > MaxImportBytes {
		cleanup()
		return nil, 0, "", fmt.Errorf("%w: limit %d bytes", ErrImportTooLarge, MaxImportBytes)
	}
	if n == 0 {
		cleanup()
		return nil, 0, "", fmt.Errorf("%w: empty archive", ErrImportInvalid)
	}
	if err := file.Sync(); err != nil {
		cleanup()
		return nil, 0, "", fmt.Errorf("state: stage import archive: %w", err)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		cleanup()
		return nil, 0, "", fmt.Errorf("state: stage import archive: %w", err)
	}
	return file, n, hex.EncodeToString(hasher.Sum(nil)), nil
}

// parseImportArchive validates the whole archive and stages its attachment
// blobs. No session or metadata row is written.
func (s *Store) parseImportArchive(ctx context.Context, archive *zip.Reader, workspace *Workspace, contentHash string) (*importArchive, error) {
	entries, total, err := validateArchiveEntries(archive)
	if err != nil {
		return nil, err
	}
	manifestFile, ok := entries["manifest.json"]
	if !ok {
		return nil, fmt.Errorf("%w: manifest.json is missing", ErrImportInvalid)
	}
	manifestRaw, err := readArchiveFile(manifestFile, importMaxManifest)
	if err != nil {
		return nil, err
	}
	var manifest ExportManifest
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil {
		return nil, fmt.Errorf("%w: decode manifest: %v", ErrImportInvalid, err)
	}
	if err := validateManifestHeader(manifest); err != nil {
		return nil, err
	}
	if int64(len(manifest.Sessions)) > int64(importMaxEntries) || total > MaxImportBytes {
		return nil, fmt.Errorf("%w: archive exceeds its limits", ErrImportInvalid)
	}

	parsed := &importArchive{
		manifest:    manifest,
		contentHash: contentHash,
		workspace:   workspace,
		byID:        make(map[string]*importSession, len(manifest.Sessions)),
		attachments: make(map[string]ExportAttachment, len(manifest.Attachments)),
	}

	// Session topology first: parents must precede children and every parent
	// must be inside the archive, so the imported tree is self-contained.
	for i, session := range manifest.Sessions {
		if err := validateSessionManifest(session, workspace); err != nil {
			return nil, err
		}
		if _, duplicate := parsed.byID[session.ID]; duplicate {
			return nil, fmt.Errorf("%w: session %s appears twice", ErrImportInvalid, session.ID)
		}
		if session.ParentID != "" {
			parent, ok := parsed.byID[session.ParentID]
			if !ok {
				return nil, fmt.Errorf("%w: session %s names parent %s, which is not in the archive",
					ErrImportInvalid, session.ID, session.ParentID)
			}
			if session.Depth != parent.manifest.Depth+1 {
				return nil, fmt.Errorf("%w: session %s depth %d, want %d",
					ErrImportInvalid, session.ID, session.Depth, parent.manifest.Depth+1)
			}
		} else if i != 0 {
			return nil, fmt.Errorf("%w: session %s is a second root", ErrImportInvalid, session.ID)
		}
		if i == 0 && session.ID != manifest.RootSessionID {
			return nil, fmt.Errorf("%w: rootSessionID %s does not name the first session %s",
				ErrImportInvalid, manifest.RootSessionID, session.ID)
		}
		spec := &importSession{manifest: session, directory: sessionDirectory(workspace, session)}
		var ok bool
		if spec.events, ok = entries["sessions/"+session.ID+"/events.ndjson"]; !ok {
			return nil, fmt.Errorf("%w: session %s has no events.ndjson", ErrImportInvalid, session.ID)
		}
		if spec.messages, ok = entries["sessions/"+session.ID+"/messages.ndjson"]; !ok {
			return nil, fmt.Errorf("%w: session %s has no messages.ndjson", ErrImportInvalid, session.ID)
		}
		if spec.state, ok = entries["sessions/"+session.ID+"/state.json"]; !ok {
			return nil, fmt.Errorf("%w: session %s has no state.json", ErrImportInvalid, session.ID)
		}
		parsed.sessions = append(parsed.sessions, spec)
		parsed.byID[session.ID] = spec
	}

	for _, attachment := range manifest.Attachments {
		if err := validateAttachmentManifest(attachment, parsed); err != nil {
			return nil, err
		}
		if _, duplicate := parsed.attachments[attachment.ID]; duplicate {
			return nil, fmt.Errorf("%w: attachment %s appears twice", ErrImportInvalid, attachment.ID)
		}
		if _, ok := entries["attachments/"+attachment.ID]; !ok {
			return nil, fmt.Errorf("%w: attachment %s has no bytes", ErrImportInvalid, attachment.ID)
		}
		parsed.attachments[attachment.ID] = attachment
		parsed.byID[attachment.SessionID].attachmentList = append(parsed.byID[attachment.SessionID].attachmentList, attachment)
	}
	if len(manifest.Attachments) != manifest.Counts.Attachments ||
		len(manifest.Sessions) != manifest.Counts.Sessions {
		return nil, fmt.Errorf("%w: manifest counts do not match its lists", ErrImportInvalid)
	}
	for _, session := range parsed.sessions {
		if int64(len(session.attachmentList)) != session.manifest.AttachmentCount {
			return nil, fmt.Errorf("%w: session %s attachment count does not match its manifest",
				ErrImportInvalid, session.manifest.ID)
		}
	}
	expectedEntries := 1 + 3*len(parsed.sessions) + len(manifest.Attachments)
	if len(entries) != expectedEntries {
		return nil, fmt.Errorf("%w: archive has %d entries, want %d", ErrImportInvalid, len(entries), expectedEntries)
	}

	// Validate each session's files and cross-check the manifest counts.
	var totalEvents, totalMessages int64
	seenEvents := make(map[string]string, manifest.Counts.Events)
	for _, session := range parsed.sessions {
		events, lastSeq, hash, err := s.validateSessionEvents(session, parsed, seenEvents)
		if err != nil {
			return nil, err
		}
		if events != session.manifest.EventCount || lastSeq != session.manifest.LastEventSeq ||
			hash != session.manifest.EventsSHA256 {
			return nil, fmt.Errorf("%w: session %s event count or hash does not match its manifest",
				ErrImportInvalid, session.manifest.ID)
		}
		messages, messageHash, err := validateSessionMessages(session)
		if err != nil {
			return nil, err
		}
		if messages != session.manifest.MessageCount || messageHash != session.manifest.MessagesSHA256 {
			return nil, fmt.Errorf("%w: session %s message count or hash does not match its manifest",
				ErrImportInvalid, session.manifest.ID)
		}
		stateHash, err := validateSessionState(session)
		if err != nil {
			return nil, err
		}
		if stateHash != session.manifest.StateSHA256 {
			return nil, fmt.Errorf("%w: session %s state hash does not match its manifest",
				ErrImportInvalid, session.manifest.ID)
		}
		session.eventCount = events
		session.lastEventSeq = lastSeq
		session.messageCount = messages
		totalEvents += events
		totalMessages += messages
	}
	if totalEvents != manifest.Counts.Events || totalMessages != manifest.Counts.Messages {
		return nil, fmt.Errorf("%w: manifest counts do not match the archive contents", ErrImportInvalid)
	}

	// Hashes, sizes, and blobs are verified last: a bad byte anywhere fails the
	// import before any database row is written.
	for _, attachment := range manifest.Attachments {
		if err := s.stageImportAttachment(ctx, entries["attachments/"+attachment.ID], attachment); err != nil {
			return nil, err
		}
	}
	return parsed, nil
}

// validateArchiveEntries enforces zip path hygiene, entry limits, and the
// declared sizes the rest of the importer relies on. It returns the entries by
// name and their total declared uncompressed size.
func validateArchiveEntries(archive *zip.Reader) (map[string]*zip.File, int64, error) {
	if len(archive.File) > importMaxEntries {
		return nil, 0, fmt.Errorf("%w: %d entries, limit %d", ErrImportInvalid, len(archive.File), importMaxEntries)
	}
	entries := make(map[string]*zip.File, len(archive.File))
	var total int64
	for _, file := range archive.File {
		if err := validateArchiveName(file.Name); err != nil {
			return nil, 0, err
		}
		if _, duplicate := entries[file.Name]; duplicate {
			return nil, 0, fmt.Errorf("%w: duplicate entry %q", ErrImportInvalid, file.Name)
		}
		declared := int64(file.UncompressedSize64)
		if declared < 0 {
			return nil, 0, fmt.Errorf("%w: entry %q has an invalid size", ErrImportInvalid, file.Name)
		}
		if declared > MaxImportBytes {
			return nil, 0, fmt.Errorf("%w: entry %q is too large", ErrImportInvalid, file.Name)
		}
		if declared >= importMinRatioBytes {
			if file.CompressedSize64 == 0 || declared/int64(file.CompressedSize64) > importMaxRatio {
				return nil, 0, fmt.Errorf("%w: entry %q has an unsafe compression ratio", ErrImportInvalid, file.Name)
			}
		}
		total += declared
		if total > MaxImportBytes {
			return nil, 0, fmt.Errorf("%w: uncompressed contents exceed %d bytes", ErrImportInvalid, MaxImportBytes)
		}
		entries[file.Name] = file
	}
	return entries, total, nil
}

// validateArchiveName accepts only the format's own relative entry names. No
// importer ever turns one of these names into a filesystem path; the check
// still rejects absolute, parent-climbing, and Windows forms.
func validateArchiveName(name string) error {
	if name == "" || strings.Contains(name, `\`) || strings.HasPrefix(name, "/") ||
		strings.Contains(name, ":") || path.Clean(name) != name || name == "." || name == ".." {
		return fmt.Errorf("%w: unsafe entry name %q", ErrImportInvalid, name)
	}
	for _, segment := range strings.Split(name, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return fmt.Errorf("%w: unsafe entry name %q", ErrImportInvalid, name)
		}
	}
	switch {
	case name == "manifest.json":
		return nil
	case strings.HasPrefix(name, "sessions/"):
		parts := strings.Split(name, "/")
		if len(parts) != 3 || !validSessionID(parts[1]) ||
			(parts[2] != "events.ndjson" && parts[2] != "messages.ndjson" && parts[2] != "state.json") {
			return fmt.Errorf("%w: unknown entry %q", ErrImportInvalid, name)
		}
		return nil
	case strings.HasPrefix(name, "attachments/"):
		parts := strings.Split(name, "/")
		if len(parts) != 2 || !validAttachmentID(parts[1]) {
			return fmt.Errorf("%w: unknown entry %q", ErrImportInvalid, name)
		}
		return nil
	default:
		return fmt.Errorf("%w: unknown entry %q", ErrImportInvalid, name)
	}
}

func validSessionID(id string) bool {
	return strings.HasPrefix(id, protocol.PrefixSession) && protocol.ValidID(id)
}

func validAttachmentID(id string) bool {
	return strings.HasPrefix(id, protocol.PrefixAttachment) && protocol.ValidID(id)
}

func validateManifestHeader(manifest ExportManifest) error {
	if manifest.Format != ExportFormat {
		return fmt.Errorf("%w: format %q", ErrImportInvalid, manifest.Format)
	}
	if manifest.FormatVersion != ExportFormatVersion {
		return fmt.Errorf("%w: format version %d", ErrImportInvalid, manifest.FormatVersion)
	}
	if majorProtocol(manifest.ProtocolVersion) != majorProtocol(protocol.ProtocolVersion) {
		return fmt.Errorf("%w: protocol version %q", ErrImportInvalid, manifest.ProtocolVersion)
	}
	if manifest.EventSchemaVersion < protocol.EventVersion1 ||
		manifest.EventSchemaVersion > protocol.EventSchemaVersion {
		return fmt.Errorf("%w: event schema version %d", ErrImportInvalid, manifest.EventSchemaVersion)
	}
	if !validSessionID(manifest.RootSessionID) {
		return fmt.Errorf("%w: invalid rootSessionID %q", ErrImportInvalid, manifest.RootSessionID)
	}
	if len(manifest.Sessions) == 0 {
		return fmt.Errorf("%w: archive has no sessions", ErrImportInvalid)
	}
	if manifest.ExportedAt <= 0 || manifest.Counts.Sessions < 0 ||
		manifest.Counts.Events < 0 || manifest.Counts.Messages < 0 || manifest.Counts.Attachments < 0 {
		return fmt.Errorf("%w: manifest counts are invalid", ErrImportInvalid)
	}
	return nil
}

// majorProtocol returns the numeric major of a dotted protocol version.
func majorProtocol(v string) int {
	major, _, _ := strings.Cut(v, ".")
	n := 0
	for _, r := range major {
		if r < '0' || r > '9' {
			return -1
		}
		n = n*10 + int(r-'0')
	}
	return n
}

func validateSessionManifest(session ExportSessionManifest, workspace *Workspace) error {
	if !validSessionID(session.ID) {
		return fmt.Errorf("%w: invalid session ID %q", ErrImportInvalid, session.ID)
	}
	if session.ParentID != "" && !validSessionID(session.ParentID) {
		return fmt.Errorf("%w: invalid parentID %q", ErrImportInvalid, session.ParentID)
	}
	if session.Depth < 0 || session.CreatedMs <= 0 {
		return fmt.Errorf("%w: session %s has invalid metadata", ErrImportInvalid, session.ID)
	}
	if session.EventCount <= 0 || session.LastEventSeq != session.EventCount ||
		session.MessageCount < 0 || session.AttachmentCount < 0 {
		return fmt.Errorf("%w: session %s has invalid counts", ErrImportInvalid, session.ID)
	}
	if !validArchiveHash(session.EventsSHA256) || !validArchiveHash(session.MessagesSHA256) ||
		!validArchiveHash(session.StateSHA256) {
		return fmt.Errorf("%w: session %s has an invalid file hash", ErrImportInvalid, session.ID)
	}
	switch session.DirectoryMode {
	case ExportDirectoryWorkspaceRoot:
		if session.Directory != "" {
			return fmt.Errorf("%w: session %s exports a path for the workspace root", ErrImportInvalid, session.ID)
		}
	case ExportDirectoryRelative:
		if !validRelativeDirectory(session.Directory) {
			return fmt.Errorf("%w: session %s has an unsafe relative directory", ErrImportInvalid, session.ID)
		}
		target := filepath.Join(workspace.Root, filepath.FromSlash(session.Directory))
		if !withinDirectory(workspace.Root, target) {
			return fmt.Errorf("%w: session %s directory escapes the workspace root", ErrImportInvalid, session.ID)
		}
		info, err := os.Stat(target)
		if err != nil || !info.IsDir() {
			return fmt.Errorf("%w: session %s directory does not exist in the target workspace",
				ErrImportInvalid, session.ID)
		}
	default:
		return fmt.Errorf("%w: session %s has an unknown directory mode %q",
			ErrImportInvalid, session.ID, session.DirectoryMode)
	}
	return nil
}

func validArchiveHash(value string) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == sha256.Size && value == strings.ToLower(value)
}

func validRelativeDirectory(directory string) bool {
	if directory == "" || strings.Contains(directory, `\`) || strings.HasPrefix(directory, "/") ||
		strings.Contains(directory, ":") || path.Clean(directory) != directory {
		return false
	}
	for _, segment := range strings.Split(directory, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

// withinDirectory reports whether target is root or below it.
func withinDirectory(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel == "." || rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func sessionDirectory(workspace *Workspace, session ExportSessionManifest) string {
	if session.DirectoryMode == ExportDirectoryWorkspaceRoot {
		return workspace.Root
	}
	return filepath.Join(workspace.Root, filepath.FromSlash(session.Directory))
}

func validateAttachmentManifest(attachment ExportAttachment, archive *importArchive) error {
	if !validAttachmentID(attachment.ID) {
		return fmt.Errorf("%w: invalid attachment ID %q", ErrImportInvalid, attachment.ID)
	}
	if _, ok := archive.byID[attachment.SessionID]; !ok {
		return fmt.Errorf("%w: attachment %s names an unknown session", ErrImportInvalid, attachment.ID)
	}
	if attachment.Size < 0 || attachment.Size > media.MaxUploadBytes {
		return fmt.Errorf("%w: attachment %s is too large", ErrImportInvalid, attachment.ID)
	}
	if !media.ValidKind(media.Kind(attachment.Kind)) {
		return fmt.Errorf("%w: attachment %s has an unknown kind", ErrImportInvalid, attachment.ID)
	}
	if !validArchiveHash(attachment.SHA256) || attachment.CreatedMs <= 0 {
		return fmt.Errorf("%w: attachment %s has invalid metadata", ErrImportInvalid, attachment.ID)
	}
	return nil
}

// readArchiveFile reads a small entry and insists on its declared size.
func readArchiveFile(file *zip.File, limit int64) ([]byte, error) {
	if int64(file.UncompressedSize64) > limit {
		return nil, fmt.Errorf("%w: entry %q is too large", ErrImportInvalid, file.Name)
	}
	reader, err := file.Open()
	if err != nil {
		return nil, fmt.Errorf("%w: open %q: %v", ErrImportInvalid, file.Name, err)
	}
	defer func() { _ = reader.Close() }()
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, fmt.Errorf("%w: read %q: %v", ErrImportInvalid, file.Name, err)
	}
	if int64(len(data)) != int64(file.UncompressedSize64) || int64(len(data)) > limit {
		return nil, fmt.Errorf("%w: entry %q size does not match its header", ErrImportInvalid, file.Name)
	}
	return data, nil
}

// validateSessionEvents parses a session's event NDJSON, canonicalizes every
// payload for the target workspace, and checks its references. It returns the
// event count, the last sequence, and the SHA-256 of the exact file bytes.
func (s *Store) validateSessionEvents(session *importSession, archive *importArchive, seen map[string]string) (int64, int64, string, error) {
	target := importTarget{workspaceID: archive.workspace.ID, directory: session.directory}
	var count, lastSeq int64
	var first bool
	err := walkSessionEvents(session, target, func(event importEvent) error {
		if event.Seq != count+1 {
			return fmt.Errorf("%w: session %s event sequence %d, want %d",
				ErrImportInvalid, session.manifest.ID, event.Seq, count+1)
		}
		if owner, ok := seen[event.ID]; ok {
			return fmt.Errorf("%w: event %s appears in both %s and %s",
				ErrImportInvalid, event.ID, owner, session.manifest.ID)
		}
		seen[event.ID] = session.manifest.ID
		if count == 0 {
			if event.Type != protocol.EventSessionCreated && event.Type != protocol.EventSessionForked {
				return fmt.Errorf("%w: session %s starts with %s", ErrImportInvalid, session.manifest.ID, event.Type)
			}
			if err := validateOriginEvent(session, target, event); err != nil {
				return err
			}
			first = true
		} else if !first || event.Type == protocol.EventSessionCreated || event.Type == protocol.EventSessionForked {
			return fmt.Errorf("%w: session %s repeats an origin event", ErrImportInvalid, session.manifest.ID)
		}
		if err := validateEventReferences(event, session, archive); err != nil {
			return err
		}
		count++
		lastSeq = event.Seq
		return nil
	})
	if err != nil {
		return 0, 0, "", err
	}
	hash, err := sessionEventsHash(session)
	if err != nil {
		return 0, 0, "", err
	}
	return count, lastSeq, hash, nil
}

func validateOriginEvent(session *importSession, target importTarget, event importEvent) error {
	var parentID string
	var depth int64
	var agentID string
	switch event.Type {
	case protocol.EventSessionCreated:
		decoded, err := protocol.DecodeEventData(event.Type, event.Version, event.Data)
		if err != nil {
			return fmt.Errorf("%w: session %s origin: %v", ErrImportInvalid, session.manifest.ID, err)
		}
		created := decoded.(*protocol.SessionCreatedData)
		if created.WorkspaceID != target.workspaceID || created.Directory != target.directory {
			return fmt.Errorf("%w: session %s origin names another workspace or directory",
				ErrImportInvalid, session.manifest.ID)
		}
		parentID, depth, agentID = created.ParentID, created.Depth, created.AgentID
	case protocol.EventSessionForked:
		decoded, err := protocol.DecodeEventData(event.Type, event.Version, event.Data)
		if err != nil {
			return fmt.Errorf("%w: session %s origin: %v", ErrImportInvalid, session.manifest.ID, err)
		}
		forked := decoded.(*protocol.SessionForkedData)
		if forked.WorkspaceID != target.workspaceID || forked.Directory != target.directory {
			return fmt.Errorf("%w: session %s origin names another workspace or directory",
				ErrImportInvalid, session.manifest.ID)
		}
		agentID = forked.AgentID
	}
	if agentID == "" {
		agentID = protocol.DefaultAgentID
	}
	if parentID != session.manifest.ParentID || depth != session.manifest.Depth ||
		agentID != session.manifest.AgentID {
		return fmt.Errorf("%w: session %s origin does not match its manifest", ErrImportInvalid, session.manifest.ID)
	}
	return nil
}

// validateEventReferences checks attachment references inside one event
// against the archive's manifest. Message references must repeat the manifest
// metadata; tool references must belong to the same session.
func validateEventReferences(event importEvent, session *importSession, archive *importArchive) error {
	decoded, err := protocol.DecodeEventData(event.Type, event.Version, event.Data)
	if err != nil {
		return fmt.Errorf("%w: session %s event %s: %v", ErrImportInvalid, session.manifest.ID, event.Type, err)
	}
	switch typed := decoded.(type) {
	case *protocol.MessageCreatedData:
		for _, part := range typed.Attachments {
			stored, ok := archive.attachments[part.AttachmentID]
			if !ok || stored.SessionID != session.manifest.ID {
				return fmt.Errorf("%w: event %s names attachment %s outside its session",
					ErrImportInvalid, event.Type, part.AttachmentID)
			}
			if stored.Filename != part.Filename || stored.MIME != part.MIME || stored.Size != part.Size ||
				stored.SHA256 != part.SHA256 || stored.Kind != part.Kind ||
				stored.Width != part.Width || stored.Height != part.Height {
				return fmt.Errorf("%w: event %s attachment %s does not match the manifest",
					ErrImportInvalid, event.Type, part.AttachmentID)
			}
		}
	case *protocol.ToolSuccessData:
		for _, part := range typed.Content {
			if part.AttachmentID == "" {
				continue
			}
			stored, ok := archive.attachments[part.AttachmentID]
			if !ok || stored.SessionID != session.manifest.ID {
				return fmt.Errorf("%w: event %s names attachment %s outside its session",
					ErrImportInvalid, event.Type, part.AttachmentID)
			}
		}
	case *protocol.ToolFailedData:
		for _, part := range typed.Content {
			if part.AttachmentID == "" {
				continue
			}
			stored, ok := archive.attachments[part.AttachmentID]
			if !ok || stored.SessionID != session.manifest.ID {
				return fmt.Errorf("%w: event %s names attachment %s outside its session",
					ErrImportInvalid, event.Type, part.AttachmentID)
			}
		}
	}
	return nil
}

// walkSessionEvents streams one session's event entry, validates each envelope,
// canonicalizes its payload for the target, and calls fn. It rejects transient
// and deletion events because an archive carries a replayable durable log.
func walkSessionEvents(session *importSession, target importTarget, fn func(importEvent) error) error {
	reader, err := session.events.Open()
	if err != nil {
		return fmt.Errorf("%w: open events: %v", ErrImportInvalid, err)
	}
	defer func() { _ = reader.Close() }()
	counter := &byteCounter{r: io.LimitReader(reader, int64(session.events.UncompressedSize64)+1)}
	scanner := bufio.NewScanner(counter)
	scanner.Buffer(make([]byte, 64*1024), importMaxLineBytes)

	var index int64
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			return fmt.Errorf("%w: empty event line", ErrImportInvalid)
		}
		if len(line) > importMaxLineBytes {
			return fmt.Errorf("%w: event line is too long", ErrImportInvalid)
		}
		var envelope archiveEnvelope
		if err := json.Unmarshal(line, &envelope); err != nil {
			return fmt.Errorf("%w: decode event envelope: %v", ErrImportInvalid, err)
		}
		if !validEventID(envelope.ID) || envelope.Type == "" || envelope.Created <= 0 ||
			len(envelope.Data) == 0 || envelope.SessionID != session.manifest.ID ||
			envelope.Durable == nil || envelope.Durable.AggregateID != session.manifest.ID ||
			envelope.Durable.Seq <= 0 || envelope.Durable.Version <= 0 ||
			envelope.Durable.Seq != index+1 {
			return fmt.Errorf("%w: session %s has a malformed event envelope", ErrImportInvalid, session.manifest.ID)
		}
		eventType, eventVersion := envelope.Type, envelope.Durable.Version
		if eventType == protocol.EventSessionDeleted {
			return fmt.Errorf("%w: archive carries session.deleted", ErrImportInvalid)
		}
		if _, ok := projections[eventKey{eventType, eventVersion}]; !ok {
			return fmt.Errorf("%w: event %s version %d cannot be replayed", ErrImportInvalid, eventType, eventVersion)
		}
		data, err := importEventData(eventType, eventVersion, envelope.Data, target)
		if err != nil {
			return err
		}
		index = envelope.Durable.Seq
		if err := fn(importEvent{
			ID:        envelope.ID,
			Seq:       envelope.Durable.Seq,
			Type:      eventType,
			Version:   eventVersion,
			CreatedMs: envelope.Created,
			Data:      data,
		}); err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("%w: read events: %v", ErrImportInvalid, err)
	}
	if counter.n != int64(session.events.UncompressedSize64) {
		return fmt.Errorf("%w: events entry size does not match its header", ErrImportInvalid)
	}
	return nil
}

func validEventID(id string) bool {
	return strings.HasPrefix(id, protocol.PrefixEvent) && protocol.ValidID(id)
}

// importEventData rewrites the payloads whose host paths or snapshot
// references cannot cross servers. All other payloads are preserved byte for
// byte.
func importEventData(eventType string, eventVersion int64, data []byte, target importTarget) ([]byte, error) {
	switch eventType {
	case protocol.EventSessionCreated:
		decoded, err := protocol.DecodeEventData(eventType, eventVersion, data)
		if err != nil {
			return nil, fmt.Errorf("%w: decode %s: %v", ErrImportInvalid, eventType, err)
		}
		created := decoded.(*protocol.SessionCreatedData)
		created.WorkspaceID = target.workspaceID
		created.Directory = target.directory
		raw, err := json.Marshal(created)
		if err != nil {
			return nil, fmt.Errorf("state: encode %s: %w", eventType, err)
		}
		return raw, nil
	case protocol.EventSessionForked:
		decoded, err := protocol.DecodeEventData(eventType, eventVersion, data)
		if err != nil {
			return nil, fmt.Errorf("%w: decode %s: %v", ErrImportInvalid, eventType, err)
		}
		forked := decoded.(*protocol.SessionForkedData)
		forked.WorkspaceID = target.workspaceID
		forked.Directory = target.directory
		raw, err := json.Marshal(forked)
		if err != nil {
			return nil, fmt.Errorf("state: encode %s: %w", eventType, err)
		}
		return raw, nil
	case protocol.EventSessionMoved:
		decoded, err := protocol.DecodeEventData(eventType, eventVersion, data)
		if err != nil {
			return nil, fmt.Errorf("%w: decode %s: %v", ErrImportInvalid, eventType, err)
		}
		moved := decoded.(*protocol.SessionMovedData)
		moved.Directory = target.directory
		raw, err := json.Marshal(moved)
		if err != nil {
			return nil, fmt.Errorf("state: encode %s: %w", eventType, err)
		}
		return raw, nil
	case protocol.EventStepStarted:
		decoded, err := protocol.DecodeEventData(eventType, eventVersion, data)
		if err != nil {
			return nil, fmt.Errorf("%w: decode %s: %v", ErrImportInvalid, eventType, err)
		}
		started := decoded.(*protocol.StepStartedData)
		started.SnapshotID, started.SnapshotTreeID = "", ""
		raw, err := json.Marshal(started)
		if err != nil {
			return nil, fmt.Errorf("state: encode %s: %w", eventType, err)
		}
		return raw, nil
	case protocol.EventStepEnded:
		decoded, err := protocol.DecodeEventData(eventType, eventVersion, data)
		if err != nil {
			return nil, fmt.Errorf("%w: decode %s: %v", ErrImportInvalid, eventType, err)
		}
		ended := decoded.(*protocol.StepEndedData)
		ended.SnapshotID, ended.SnapshotTreeID, ended.SnapshotFiles = "", "", nil
		raw, err := json.Marshal(ended)
		if err != nil {
			return nil, fmt.Errorf("state: encode %s: %w", eventType, err)
		}
		return raw, nil
	// Historical revert events from older exports still carry conversation
	// boundaries, but imported sessions carry no portable snapshot rows, so
	// their snapshot IDs are blanked before the events replay.
	case protocol.EventSessionRevertCommitted:
		decoded, err := protocol.DecodeEventData(eventType, eventVersion, data)
		if err != nil {
			return nil, fmt.Errorf("%w: decode %s: %v", ErrImportInvalid, eventType, err)
		}
		committed := decoded.(*protocol.SessionRevertCommittedData)
		committed.SnapshotID = ""
		raw, err := json.Marshal(committed)
		if err != nil {
			return nil, fmt.Errorf("state: encode %s: %w", eventType, err)
		}
		return raw, nil
	case protocol.EventSessionRevertCleared:
		decoded, err := protocol.DecodeEventData(eventType, eventVersion, data)
		if err != nil {
			return nil, fmt.Errorf("%w: decode %s: %v", ErrImportInvalid, eventType, err)
		}
		cleared := decoded.(*protocol.SessionRevertClearedData)
		cleared.SnapshotID = ""
		raw, err := json.Marshal(cleared)
		if err != nil {
			return nil, fmt.Errorf("state: encode %s: %w", eventType, err)
		}
		return raw, nil
	default:
		return data, nil
	}
}

// sessionEventsHash returns the SHA-256 of the exact event file bytes.
func sessionEventsHash(session *importSession) (string, error) {
	return hashArchiveEntry(session.events)
}

func hashArchiveEntry(file *zip.File) (string, error) {
	reader, err := file.Open()
	if err != nil {
		return "", fmt.Errorf("%w: open %q: %v", ErrImportInvalid, file.Name, err)
	}
	defer func() { _ = reader.Close() }()
	hasher := sha256.New()
	n, err := io.Copy(hasher, io.LimitReader(reader, int64(file.UncompressedSize64)+1))
	if err != nil {
		return "", fmt.Errorf("%w: read %q: %v", ErrImportInvalid, file.Name, err)
	}
	if n != int64(file.UncompressedSize64) {
		return "", fmt.Errorf("%w: entry %q size does not match its header", ErrImportInvalid, file.Name)
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

// validateSessionMessages checks the message NDJSON syntax and count.
func validateSessionMessages(session *importSession) (int64, string, error) {
	reader, err := session.messages.Open()
	if err != nil {
		return 0, "", fmt.Errorf("%w: open messages: %v", ErrImportInvalid, err)
	}
	defer func() { _ = reader.Close() }()
	hasher := sha256.New()
	counter := &byteCounter{r: io.LimitReader(reader, int64(session.messages.UncompressedSize64)+1)}
	scanner := bufio.NewScanner(io.TeeReader(counter, hasher))
	scanner.Buffer(make([]byte, 64*1024), importMaxLineBytes)

	var count int64
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			return 0, "", fmt.Errorf("%w: empty message line", ErrImportInvalid)
		}
		var message exportMessage
		if err := json.Unmarshal(line, &message); err != nil {
			return 0, "", fmt.Errorf("%w: decode message: %v", ErrImportInvalid, err)
		}
		if !strings.HasPrefix(message.ID, protocol.PrefixMessage) || !protocol.ValidID(message.ID) ||
			message.Role == "" || message.Status == "" || message.Created <= 0 {
			return 0, "", fmt.Errorf("%w: session %s has a malformed message", ErrImportInvalid, session.manifest.ID)
		}
		count++
	}
	if err := scanner.Err(); err != nil {
		return 0, "", fmt.Errorf("%w: read messages: %v", ErrImportInvalid, err)
	}
	if counter.n != int64(session.messages.UncompressedSize64) {
		return 0, "", fmt.Errorf("%w: messages entry size does not match its header", ErrImportInvalid)
	}
	return count, hex.EncodeToString(hasher.Sum(nil)), nil
}

// validateSessionState checks the state file syntax and identity, and returns
// the SHA-256 of its exact bytes.
func validateSessionState(session *importSession) (string, error) {
	raw, err := readArchiveFile(session.state, importMaxState)
	if err != nil {
		return "", err
	}
	var state exportState
	if err := json.Unmarshal(raw, &state); err != nil {
		return "", fmt.Errorf("%w: decode session state: %v", ErrImportInvalid, err)
	}
	if state.SessionID != session.manifest.ID || state.SnapshotsExported {
		return "", fmt.Errorf("%w: session %s has an inconsistent state file", ErrImportInvalid, session.manifest.ID)
	}
	for _, item := range state.Todos {
		if !strings.HasPrefix(item.ID, protocol.PrefixTodo) || !protocol.ValidID(item.ID) {
			return "", fmt.Errorf("%w: session %s has an invalid todo", ErrImportInvalid, session.manifest.ID)
		}
	}
	for _, item := range state.Inbox {
		if !strings.HasPrefix(item.ID, protocol.PrefixMessage) || !protocol.ValidID(item.ID) {
			return "", fmt.Errorf("%w: session %s has an invalid inbox item", ErrImportInvalid, session.manifest.ID)
		}
	}
	for _, record := range state.Compactions {
		if !strings.HasPrefix(record.ID, protocol.PrefixCompaction) || !protocol.ValidID(record.ID) {
			return "", fmt.Errorf("%w: session %s has an invalid compaction", ErrImportInvalid, session.manifest.ID)
		}
	}
	return sha256Hex(raw), nil
}

// stageImportAttachment verifies one attachment entry's size and digest and
// publishes its bytes through the content-addressed blob store. Publishing is
// idempotent and never writes a caller-named path.
func (s *Store) stageImportAttachment(ctx context.Context, file *zip.File, attachment ExportAttachment) error {
	if file == nil {
		return fmt.Errorf("%w: attachment %s has no bytes", ErrImportInvalid, attachment.ID)
	}
	if int64(file.UncompressedSize64) != attachment.Size || attachment.Size > media.MaxUploadBytes {
		return fmt.Errorf("%w: attachment %s size does not match the manifest", ErrImportInvalid, attachment.ID)
	}
	reader, err := file.Open()
	if err != nil {
		return fmt.Errorf("%w: open attachment %s: %v", ErrImportInvalid, attachment.ID, err)
	}
	defer func() { _ = reader.Close() }()
	hash, size, err := s.Blobs.Put(ctx, io.LimitReader(reader, attachment.Size+1))
	if err != nil {
		return err
	}
	if size != attachment.Size || hash.String() != attachment.SHA256 {
		return fmt.Errorf("%w: attachment %s does not match its digest", ErrImportInvalid, attachment.ID)
	}
	return nil
}

// sessionMatchesArchive reports whether an existing session is byte-for-byte
// the session the archive carries, after canonicalization for the target
// workspace. It is the check that turns a re-import into a no-op instead of a
// conflict.
func (s *Store) sessionMatchesArchive(ctx context.Context, q interface {
	queryRower
	queryContexter
}, existing *Session, spec *importSession, archive *importArchive) (bool, error) {
	manifest := spec.manifest
	if existing.WorkspaceID != archive.workspace.ID || existing.ParentID != manifest.ParentID ||
		existing.Directory != spec.directory || existing.AgentID != manifest.AgentID ||
		existing.Depth != manifest.Depth || existing.Title != manifest.Title ||
		!StatusSettled(existing.Status) {
		return false, nil
	}

	var messageCount int64
	if err := q.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM messages WHERE session_id = ?`, existing.ID).Scan(&messageCount); err != nil {
		return false, fmt.Errorf("state: count imported messages: %w", err)
	}
	if messageCount != manifest.MessageCount {
		return false, nil
	}

	rows, err := q.QueryContext(ctx, `
		SELECT id, seq, type, version, created_ms, data_json
		FROM events WHERE session_id = ? ORDER BY seq`, existing.ID)
	if err != nil {
		return false, fmt.Errorf("state: read imported events: %w", err)
	}
	defer func() { _ = rows.Close() }()

	target := importTarget{workspaceID: archive.workspace.ID, directory: spec.directory}
	index := 0
	walkErr := walkSessionEvents(spec, target, func(event importEvent) error {
		if !rows.Next() {
			return fmt.Errorf("%w: session %s has fewer stored events", ErrIDConflict, existing.ID)
		}
		var id, eventType, raw string
		var seq, version, created int64
		if err := rows.Scan(&id, &seq, &eventType, &version, &created, &raw); err != nil {
			return fmt.Errorf("state: read stored event: %w", err)
		}
		// Stored events are compared in the same canonical form an import
		// writes, so a session's own export matches its source even though
		// snapshot metadata is stripped on import.
		storedData, err := importEventData(eventType, version, []byte(raw), target)
		if err != nil {
			return fmt.Errorf("state: canonicalize stored event: %w", err)
		}
		if id != event.ID || seq != event.Seq || eventType != event.Type || version != event.Version ||
			created != event.CreatedMs || string(storedData) != string(event.Data) {
			return fmt.Errorf("%w: session %s event %d differs", ErrIDConflict, existing.ID, index)
		}
		index++
		return nil
	})
	if walkErr != nil {
		if errors.Is(walkErr, ErrIDConflict) {
			return false, nil
		}
		return false, walkErr
	}
	if rows.Next() {
		return false, nil
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("state: read imported events: %w", err)
	}

	attachments, err := listAttachments(ctx, q, existing.ID)
	if err != nil {
		return false, err
	}
	if len(attachments) != len(spec.attachmentList) {
		return false, nil
	}
	stored := make(map[string]Attachment, len(attachments))
	for _, attachment := range attachments {
		stored[attachment.ID] = attachment
	}
	for _, want := range spec.attachmentList {
		got, ok := stored[want.ID]
		if !ok || got.SessionID != existing.ID || got.Filename != want.Filename ||
			got.MIME != want.MIME || got.Size != want.Size || got.SHA256 != want.SHA256 ||
			string(got.Kind) != want.Kind || got.Width != want.Width || got.Height != want.Height ||
			got.CreatedMs != want.CreatedMs {
			return false, nil
		}
		var hash Hash
		decoded, err := hex.DecodeString(want.SHA256)
		if err != nil || len(decoded) != len(hash) {
			return false, fmt.Errorf("%w: attachment %s has a malformed digest", ErrImportInvalid, want.ID)
		}
		copy(hash[:], decoded)
		if !s.Blobs.Has(hash) {
			return false, nil
		}
	}
	return true, nil
}

// commitImportSession commits one session in its own transaction. skipped
// means the session already existed and matched; only its import row is
// written.
func (s *Store) commitImportSession(ctx context.Context, archive *importArchive, spec *importSession, skipped bool) (bool, error) {
	created := false
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		existing, err := s.readSession(ctx, w.tx, spec.manifest.ID)
		switch {
		case errors.Is(err, ErrNotFound):
			if skipped {
				return fmt.Errorf("%w: session %s disappeared", ErrIDConflict, spec.manifest.ID)
			}
			if err := s.insertImportedSession(ctx, w, archive, spec); err != nil {
				return err
			}
			created = true
			return insertImportRow(ctx, w.tx, archive.contentHash, spec.manifest, nowMs())
		case err != nil:
			return err
		}
		if !skipped {
			matches, err := s.sessionMatchesArchive(ctx, w.tx, existing, spec, archive)
			if err != nil {
				return err
			}
			if !matches {
				return fmt.Errorf("%w: session %s", ErrIDConflict, spec.manifest.ID)
			}
		}
		return insertImportRow(ctx, w.tx, archive.contentHash, spec.manifest, nowMs())
	})
	if err != nil {
		return false, err
	}
	return created, nil
}

// insertImportedSession creates the session row, its attachments, and every
// event at its original ID and sequence. Projections are replayed event by
// event, so the imported log is the same source of truth as the original.
func (s *Store) insertImportedSession(ctx context.Context, w *writeTx, archive *importArchive, spec *importSession) error {
	target := importTarget{workspaceID: archive.workspace.ID, directory: spec.directory}
	var index int64
	err := walkSessionEvents(spec, target, func(event importEvent) error {
		index++
		if event.Seq != index {
			return fmt.Errorf("%w: session %s event sequence %d", ErrImportInvalid, spec.manifest.ID, event.Seq)
		}
		projection, ok := projections[eventKey{event.Type, event.Version}]
		if !ok {
			return fmt.Errorf("%w: event %s cannot be replayed", ErrImportInvalid, event.Type)
		}
		stored := Event{
			ID:          event.ID,
			SessionID:   spec.manifest.ID,
			WorkspaceID: archive.workspace.ID,
			Seq:         event.Seq,
			Type:        event.Type,
			Version:     event.Version,
			CreatedMs:   event.CreatedMs,
			Data:        event.Data,
		}
		var exists int
		err := w.tx.QueryRowContext(ctx, `SELECT 1 FROM events WHERE id = ?`, event.ID).Scan(&exists)
		switch {
		case err == nil:
			return fmt.Errorf("%w: event %s already exists", ErrIDConflict, event.ID)
		case !errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("state: check imported event: %w", err)
		}

		if index == 1 {
			if !projection.origin {
				return fmt.Errorf("%w: session %s does not start with an origin event",
					ErrImportInvalid, spec.manifest.ID)
			}
			if err := projection.apply(ctx, w.tx, &stored); err != nil {
				return err
			}
			if err := insertImportedEvent(ctx, w.tx, stored); err != nil {
				return err
			}
			if err := insertImportedAttachments(ctx, w.tx, archive, spec); err != nil {
				return err
			}
			return nil
		}
		if projection.origin {
			return fmt.Errorf("%w: session %s repeats its origin event", ErrImportInvalid, spec.manifest.ID)
		}
		if err := insertImportedEvent(ctx, w.tx, stored); err != nil {
			return err
		}
		if err := projection.apply(ctx, w.tx, &stored); err != nil {
			return fmt.Errorf("state: project imported %s: %w", event.Type, err)
		}
		if err := insertImportedToolRefs(ctx, w.tx, stored); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	if index != spec.eventCount {
		return fmt.Errorf("%w: session %s has %d events, want %d",
			ErrImportInvalid, spec.manifest.ID, index, spec.eventCount)
	}
	if _, err := w.tx.ExecContext(ctx,
		`UPDATE sessions SET next_event_seq = ? WHERE id = ?`, index+1, spec.manifest.ID); err != nil {
		return fmt.Errorf("state: set imported session sequence: %w", err)
	}
	var status string
	if err := w.tx.QueryRowContext(ctx,
		`SELECT status FROM sessions WHERE id = ?`, spec.manifest.ID).Scan(&status); err != nil {
		return fmt.Errorf("state: read imported status: %w", err)
	}
	if !StatusSettled(status) {
		return fmt.Errorf("%w: session %s does not end settled", ErrImportInvalid, spec.manifest.ID)
	}
	return nil
}

func insertImportedEvent(ctx context.Context, tx *sql.Tx, event Event) error {
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO events (id, session_id, seq, type, version, created_ms, data_json)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		event.ID, event.SessionID, event.Seq, event.Type, event.Version,
		event.CreatedMs, string(event.Data)); err != nil {
		return fmt.Errorf("state: insert imported event: %w", err)
	}
	return nil
}

// insertImportedAttachments writes the session's attachment metadata. Bytes
// are already in the blob store from validation.
func insertImportedAttachments(ctx context.Context, tx *sql.Tx, archive *importArchive, spec *importSession) error {
	for _, attachment := range spec.attachmentList {
		var existingID string
		err := tx.QueryRowContext(ctx, `
			SELECT session_id FROM attachments WHERE id = ?`, attachment.ID).Scan(&existingID)
		switch {
		case err == nil:
			if existingID != spec.manifest.ID {
				return fmt.Errorf("%w: attachment %s already belongs to %s", ErrIDConflict, attachment.ID, existingID)
			}
			continue
		case !errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("state: check imported attachment: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO attachments (id, session_id, workspace_id, filename, mime, size, sha256,
			                         kind, width, height, created_ms)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			attachment.ID, spec.manifest.ID, archive.workspace.ID, attachment.Filename,
			attachment.MIME, attachment.Size, attachment.SHA256, attachment.Kind,
			attachment.Width, attachment.Height, attachment.CreatedMs); err != nil {
			return fmt.Errorf("state: insert imported attachment: %w", err)
		}
	}
	return nil
}

// insertImportedToolRefs recreates the refs a tool result's attachments had on
// the source. Message refs are rebuilt by the message.created projection.
func insertImportedToolRefs(ctx context.Context, tx *sql.Tx, event Event) error {
	decoded, err := protocol.DecodeEventData(event.Type, event.Version, event.Data)
	if err != nil {
		return err
	}
	var content []protocol.ToolContentPart
	var callID string
	switch typed := decoded.(type) {
	case *protocol.ToolSuccessData:
		content, callID = typed.Content, typed.ToolCallID
	case *protocol.ToolFailedData:
		content, callID = typed.Content, typed.ToolCallID
	default:
		return nil
	}
	for ordinal, part := range content {
		if part.AttachmentID == "" {
			continue
		}
		if err := insertAttachmentRef(ctx, tx, part.AttachmentID, AttachmentRefToolCall,
			callID, ordinal, event.CreatedMs); err != nil {
			return err
		}
	}
	return nil
}

func insertImportRow(ctx context.Context, tx *sql.Tx, contentHash string, session ExportSessionManifest, now int64) error {
	isRoot := 0
	if session.ParentID == "" {
		isRoot = 1
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO imports (content_hash, session_id, is_root, state, created_ms, updated_ms)
		VALUES (?, ?, ?, 'complete', ?, ?)
		ON CONFLICT (content_hash, session_id) DO UPDATE SET
			state = 'complete', updated_ms = excluded.updated_ms`,
		contentHash, session.ID, isRoot, now, now); err != nil {
		return fmt.Errorf("state: record import: %w", err)
	}
	return nil
}

// byteCounter counts the bytes a reader delivers, so the importer can prove an
// entry matches its declared size before trusting its contents.
type byteCounter struct {
	r io.Reader
	n int64
}

func (c *byteCounter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}
