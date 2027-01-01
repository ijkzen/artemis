package state

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/ijkzen/artemis/internal/version"
	"github.com/ijkzen/artemis/protocol"
)

// Session export format constants. The manifest is the archive's
// self-description: a reader checks the format and version before it trusts
// any other entry.
const (
	// ExportFormat names the archive format in its manifest.
	ExportFormat = "artemis.session.export"
	// ExportFormatVersion is the current archive layout version. A reader
	// accepts this major version and refuses anything newer.
	ExportFormatVersion = 1
	// ExportDirectoryWorkspaceRoot marks a session whose directory is its
	// workspace root. No path is exported for it.
	ExportDirectoryWorkspaceRoot = "workspace_root"
	// ExportDirectoryRelative marks a session directory relative to its
	// workspace root, written slash-separated.
	ExportDirectoryRelative = "relative"
	// MaxExportBytes bounds one archive. A larger export aborts instead of
	// truncating.
	MaxExportBytes int64 = 250 << 20 // 250 MiB
	// MaxImportBytes bounds one uploaded archive.
	MaxImportBytes int64 = 250 << 20 // 250 MiB
)

// Session export errors, matched with errors.Is.
var (
	// ErrExportTooLarge reports an export whose archive would exceed
	// MaxExportBytes.
	ErrExportTooLarge = errors.New("state: session export exceeds the size limit")
	// ErrImportInvalid reports an archive that is malformed, unsafe, or
	// inconsistent. The detail never contains archive content outside the
	// archive's own identifiers.
	ErrImportInvalid = errors.New("state: invalid session archive")
	// ErrImportTooLarge reports an archive above MaxImportBytes.
	ErrImportTooLarge = errors.New("state: session archive exceeds the size limit")
)

// ExportManifest is the self-describing header of a session archive.
type ExportManifest struct {
	Format             string                  `json:"format"`
	FormatVersion      int                     `json:"formatVersion"`
	ProtocolVersion    string                  `json:"protocolVersion"`
	EventSchemaVersion int64                   `json:"eventSchemaVersion"`
	ServerVersion      string                  `json:"serverVersion"`
	ExportedAt         int64                   `json:"exportedAt"`
	RootSessionID      string                  `json:"rootSessionID"`
	Sessions           []ExportSessionManifest `json:"sessions"`
	Attachments        []ExportAttachment      `json:"attachments"`
	Counts             ExportCounts            `json:"counts"`
	Notes              []string                `json:"notes,omitempty"`
}

// ExportSessionManifest describes one session in an archive.
type ExportSessionManifest struct {
	ID              string `json:"id"`
	ParentID        string `json:"parentID,omitempty"`
	DirectoryMode   string `json:"directoryMode"`
	Directory       string `json:"directory"`
	AgentID         string `json:"agentID"`
	Title           string `json:"title"`
	Depth           int64  `json:"depth"`
	CreatedMs       int64  `json:"createdMs"`
	EventCount      int64  `json:"eventCount"`
	LastEventSeq    int64  `json:"lastEventSeq"`
	MessageCount    int64  `json:"messageCount"`
	AttachmentCount int64  `json:"attachmentCount"`
	EventsSHA256    string `json:"eventsSha256"`
	MessagesSHA256  string `json:"messagesSha256"`
	StateSHA256     string `json:"stateSha256"`
}

// ExportAttachment describes one attachment whose bytes the archive carries.
type ExportAttachment struct {
	ID        string `json:"id"`
	SessionID string `json:"sessionID"`
	Filename  string `json:"filename"`
	MIME      string `json:"mime"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256"`
	Kind      string `json:"kind"`
	Width     int    `json:"width,omitempty"`
	Height    int    `json:"height,omitempty"`
	CreatedMs int64  `json:"createdMs"`
}

// ExportCounts totals an archive's contents.
type ExportCounts struct {
	Sessions    int   `json:"sessions"`
	Events      int64 `json:"events"`
	Messages    int64 `json:"messages"`
	Attachments int   `json:"attachments"`
}

// exportEnvelope is one event as the archive stores it: the wire envelope
// without a stale workspace identity. The importing server binds every event
// to its target workspace.
type exportEnvelope struct {
	ID        string             `json:"id"`
	Created   int64              `json:"created"`
	Type      string             `json:"type"`
	Data      json.RawMessage    `json:"data"`
	SessionID string             `json:"sessionID"`
	Durable   exportDurableEvent `json:"durable"`
}

type exportDurableEvent struct {
	AggregateID string `json:"aggregateID"`
	Seq         int64  `json:"seq"`
	Version     int64  `json:"version"`
}

// exportMessage is one projected message as the archive stores it.
type exportMessage struct {
	ID          string                           `json:"id"`
	Role        protocol.MessageRole             `json:"role"`
	Text        string                           `json:"text"`
	Status      protocol.MessageStatus           `json:"status"`
	Step        int64                            `json:"step"`
	Usage       *protocol.UsageData              `json:"usage,omitempty"`
	Reasoning   []protocol.MessageReasoningData  `json:"reasoning,omitempty"`
	Attachments []protocol.MessageAttachmentData `json:"attachments,omitempty"`
	Created     int64                            `json:"created"`
	Updated     int64                            `json:"updated"`
}

// exportState is a session's projected state besides its messages. The event
// log remains the source of truth; the state file makes the archive readable
// without replaying it.
type exportState struct {
	SessionID         string             `json:"sessionID"`
	Todos             []exportTodo       `json:"todos"`
	Skills            []exportSkill      `json:"skills"`
	Compactions       []exportCompaction `json:"compactions"`
	Inbox             []exportInbox      `json:"inbox"`
	Executions        []exportExecution  `json:"executions"`
	SnapshotsExported bool               `json:"snapshotsExported"`
}

type exportTodo struct {
	ID      string `json:"id"`
	Content string `json:"content"`
	Status  string `json:"status"`
}

type exportSkill struct {
	SkillID     string `json:"skillID"`
	EventSeq    int64  `json:"eventSeq"`
	ActivatedMs int64  `json:"activatedMs"`
}

type exportCompaction struct {
	ID                         string `json:"id"`
	Agent                      string `json:"agent"`
	Trigger                    string `json:"trigger"`
	Status                     string `json:"status,omitempty"`
	Summary                    string `json:"summary"`
	Recent                     string `json:"recent,omitempty"`
	Model                      string `json:"model,omitempty"`
	Mode                       string `json:"mode,omitempty"`
	InputID                    string `json:"inputID,omitempty"`
	ErrorCode                  string `json:"errorCode,omitempty"`
	ErrorMessage               string `json:"errorMessage,omitempty"`
	UsageJSON                  string `json:"usageJSON,omitempty"`
	StartSeq                   int64  `json:"startSeq,omitempty"`
	ThroughSeq                 int64  `json:"throughSeq,omitempty"`
	FirstKeptMessageID         string `json:"firstKeptMessageID"`
	SummarizedThroughMessageID string `json:"summarizedThroughMessageID"`
	BeforeTokens               int64  `json:"beforeTokens"`
	AfterTokens                int64  `json:"afterTokens"`
	CreatedMs                  int64  `json:"createdMs"`
}

type exportInbox struct {
	ID          string `json:"id"`
	MessageID   string `json:"messageID"`
	Delivery    string `json:"delivery"`
	State       string `json:"state"`
	ExecutionID string `json:"executionID,omitempty"`
	SourceType  string `json:"sourceType,omitempty"`
	SourceID    string `json:"sourceID,omitempty"`
	CreatedMs   int64  `json:"createdMs"`
}

type exportExecution struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	Reason    string `json:"reason,omitempty"`
	Code      string `json:"code,omitempty"`
	Message   string `json:"message,omitempty"`
	StartedMs int64  `json:"startedMs"`
	EndedMs   int64  `json:"endedMs,omitempty"`
}

// exportSessionPlan is one session selected for export.
type exportSessionPlan struct {
	session         Session
	directoryMode   string
	directory       string
	eventCount      int64
	lastEventSeq    int64
	messageCount    int64
	attachmentCount int64
}

// ExportPlan is a consistent snapshot of a session tree prepared for
// streaming. PrepareExport performs every check that can fail before the
// response starts; WriteTo then streams the archive inside the same read
// transaction. Close releases the transaction.
type ExportPlan struct {
	store       *Store
	tx          *sql.Tx
	manifest    ExportManifest
	sessions    []exportSessionPlan
	attachments []ExportAttachment
	exportedAt  int64
	releaseOnce sync.Once
	release     func()
}

// PrepareExport checks that the session tree is idle and builds the archive
// plan. A missing session returns ErrNotFound, a busy one ErrSessionBusy, and
// a tree whose raw contents already exceed MaxExportBytes ErrExportTooLarge.
func (s *Store) PrepareExport(ctx context.Context, sessionID string, includeChildren bool) (*ExportPlan, error) {
	// Hold the blob lease for the whole archive: retention may not remove an
	// attachment or blob while an export is reading it.
	s.blobMu.RLock()
	tx, err := s.Read.BeginTx(ctx, nil)
	if err != nil {
		s.blobMu.RUnlock()
		return nil, fmt.Errorf("state: begin export: %w", err)
	}
	plan, err := s.prepareExport(ctx, tx, sessionID, includeChildren)
	if err != nil {
		_ = tx.Rollback()
		s.blobMu.RUnlock()
		return nil, err
	}
	plan.release = s.blobMu.RUnlock
	return plan, nil
}

func (s *Store) prepareExport(ctx context.Context, tx *sql.Tx, sessionID string, includeChildren bool) (*ExportPlan, error) {
	root, err := s.readSession(ctx, tx, sessionID)
	if err != nil {
		return nil, err
	}

	selected, err := exportTree(ctx, tx, root, includeChildren)
	if err != nil {
		return nil, err
	}
	workspace, err := s.readWorkspace(ctx, tx, root.WorkspaceID)
	if err != nil {
		return nil, err
	}

	plan := &ExportPlan{store: s, tx: tx, exportedAt: nowMs()}
	plan.manifest = ExportManifest{
		Format:             ExportFormat,
		FormatVersion:      ExportFormatVersion,
		ProtocolVersion:    protocol.ProtocolVersion,
		EventSchemaVersion: protocol.EventSchemaVersion,
		ServerVersion:      version.Version,
		ExportedAt:         plan.exportedAt,
		RootSessionID:      selected[0].ID,
	}
	var rawBytes int64
	for _, session := range selected {
		if session.WorkspaceID != root.WorkspaceID {
			return nil, fmt.Errorf("%w: session %s belongs to another workspace", ErrImportInvalid, session.ID)
		}
		if session.Status == StatusBusy {
			return nil, fmt.Errorf("%w: session %s", ErrSessionBusy, session.ID)
		}
		mode, directory := exportDirectory(workspace.Root, session.Directory)
		if mode == ExportDirectoryWorkspaceRoot && directory == "" && session.Directory != workspace.Root {
			plan.manifest.Notes = append(plan.manifest.Notes,
				"session "+session.ID+" has a directory outside its workspace root; it exports as the workspace root")
		}
		entry := ExportSessionManifest{
			ID:            session.ID,
			ParentID:      session.ParentID,
			DirectoryMode: mode,
			Directory:     directory,
			AgentID:       session.AgentID,
			Title:         session.Title,
			Depth:         session.Depth,
			CreatedMs:     session.CreatedMs,
		}
		var eventBytes, messageBytes, attachmentBytes int64
		if err := tx.QueryRowContext(ctx, `
			SELECT COUNT(*), COALESCE(MAX(seq), 0), COALESCE(SUM(LENGTH(data_json)), 0)
			FROM events WHERE session_id = ?`, session.ID,
		).Scan(&entry.EventCount, &entry.LastEventSeq, &eventBytes); err != nil {
			return nil, fmt.Errorf("state: export events: %w", err)
		}
		if entry.EventCount == 0 || entry.LastEventSeq == 0 {
			return nil, fmt.Errorf("%w: session %s has no event log", ErrImportInvalid, session.ID)
		}
		if err := tx.QueryRowContext(ctx, `
			SELECT COUNT(*), COALESCE(SUM(LENGTH(text)), 0)
			FROM messages WHERE session_id = ?`, session.ID,
		).Scan(&entry.MessageCount, &messageBytes); err != nil {
			return nil, fmt.Errorf("state: export messages: %w", err)
		}
		if err := tx.QueryRowContext(ctx, `
			SELECT COUNT(*), COALESCE(SUM(size), 0)
			FROM attachments WHERE session_id = ?`, session.ID,
		).Scan(&entry.AttachmentCount, &attachmentBytes); err != nil {
			return nil, fmt.Errorf("state: export attachments: %w", err)
		}
		rawBytes += eventBytes + messageBytes + attachmentBytes
		plan.sessions = append(plan.sessions, exportSessionPlan{
			session:         *session,
			directoryMode:   mode,
			directory:       directory,
			eventCount:      entry.EventCount,
			lastEventSeq:    entry.LastEventSeq,
			messageCount:    entry.MessageCount,
			attachmentCount: entry.AttachmentCount,
		})
		plan.manifest.Sessions = append(plan.manifest.Sessions, entry)
		plan.manifest.Counts.Events += entry.EventCount
		plan.manifest.Counts.Messages += entry.MessageCount
		attachments, err := listAttachments(ctx, tx, session.ID)
		if err != nil {
			return nil, err
		}
		for _, attachment := range attachments {
			plan.attachments = append(plan.attachments, exportAttachment(attachment))
		}
	}
	if rawBytes > MaxExportBytes {
		return nil, fmt.Errorf("%w: %d raw bytes, limit %d", ErrExportTooLarge, rawBytes, MaxExportBytes)
	}
	plan.manifest.Counts.Sessions = len(plan.sessions)
	plan.manifest.Counts.Attachments = len(plan.attachments)
	plan.manifest.Attachments = plan.attachments
	return plan, nil
}

// exportTree returns the sessions an export carries, parents before children.
// It includes the requested session's ancestors so parent links stay
// resolvable, and, when includeChildren is set, the requested session's
// descendants. Session records are read inside the export transaction.
func exportTree(ctx context.Context, tx *sql.Tx, session *Session, includeChildren bool) ([]*Session, error) {
	var ancestors []*Session
	current := session
	for current.ParentID != "" {
		parent, err := readSessionTx(ctx, tx, current.ParentID)
		if err != nil {
			return nil, err
		}
		ancestors = append(ancestors, parent)
		if len(ancestors) > 1000 {
			return nil, fmt.Errorf("%w: session ancestry is cyclic", ErrImportInvalid)
		}
		current = parent
	}
	selected := make([]*Session, 0, len(ancestors)+1)
	for i := len(ancestors) - 1; i >= 0; i-- {
		selected = append(selected, ancestors[i])
	}
	selected = append(selected, session)

	if includeChildren {
		rows, err := tx.QueryContext(ctx, `
			WITH RECURSIVE tree(id) AS (
				SELECT id FROM sessions WHERE parent_id = ?
				UNION ALL
				SELECT child.id FROM sessions child JOIN tree ON child.parent_id = tree.id
			)
			SELECT id FROM tree`, session.ID)
		if err != nil {
			return nil, fmt.Errorf("state: export descendants: %w", err)
		}
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("state: export descendant: %w", err)
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("state: export descendants: %w", err)
		}
		_ = rows.Close()
		for _, id := range ids {
			child, err := readSessionTx(ctx, tx, id)
			if err != nil {
				return nil, err
			}
			selected = append(selected, child)
		}
	}
	// A recursive walk returns siblings in query order. Sorting by depth keeps
	// parents before children without depending on it.
	sortSessionsParentsFirst(selected)
	return selected, nil
}

func readSessionTx(ctx context.Context, tx *sql.Tx, id string) (*Session, error) {
	var session Session
	err := tx.QueryRowContext(ctx, `
		SELECT id, workspace_id, COALESCE(parent_id, ''), directory, title, agent_id, depth,
		       status, created_ms, updated_ms, model, model_override
		FROM sessions WHERE id = ?`, id,
	).Scan(&session.ID, &session.WorkspaceID, &session.ParentID, &session.Directory,
		&session.Title, &session.AgentID, &session.Depth, &session.Status,
		&session.CreatedMs, &session.UpdatedMs, &session.Model, &session.ModelOverride)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: session %s", ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("state: read session: %w", err)
	}
	return &session, nil
}

// sortSessionsParentsFirst orders a tree by depth, then creation order. The
// slice is already rooted at the topmost ancestor.
func sortSessionsParentsFirst(sessions []*Session) {
	sort.SliceStable(sessions, func(i, j int) bool {
		return sessionBefore(sessions[i], sessions[j])
	})
}

func sessionBefore(a, b *Session) bool {
	if a.Depth != b.Depth {
		return a.Depth < b.Depth
	}
	if a.CreatedMs != b.CreatedMs {
		return a.CreatedMs < b.CreatedMs
	}
	return a.ID < b.ID
}

// exportDirectory renders a session's directory relative to its workspace
// root. An absolute host path is never returned.
func exportDirectory(workspaceRoot, directory string) (mode, relative string) {
	if directory == workspaceRoot {
		return ExportDirectoryWorkspaceRoot, ""
	}
	rel, err := filepath.Rel(workspaceRoot, directory)
	if err != nil || rel == ".." || len(rel) >= 3 && rel[:3] == ".."+string(filepath.Separator) {
		return ExportDirectoryWorkspaceRoot, ""
	}
	return ExportDirectoryRelative, filepath.ToSlash(rel)
}

func exportAttachment(attachment Attachment) ExportAttachment {
	return ExportAttachment{
		ID:        attachment.ID,
		SessionID: attachment.SessionID,
		Filename:  attachment.Filename,
		MIME:      attachment.MIME,
		Size:      attachment.Size,
		SHA256:    attachment.SHA256,
		Kind:      string(attachment.Kind),
		Width:     attachment.Width,
		Height:    attachment.Height,
		CreatedMs: attachment.CreatedMs,
	}
}

// Close releases the export read transaction.
func (p *ExportPlan) Close() error {
	if p == nil {
		return nil
	}
	p.releaseOnce.Do(func() {
		if p.release != nil {
			p.release()
			p.release = nil
		}
	})
	if p.tx == nil {
		return nil
	}
	err := p.tx.Rollback()
	p.tx = nil
	if errors.Is(err, sql.ErrTxDone) {
		return nil
	}
	return err
}

// WriteTo streams the prepared archive to w. All entries are written from the
// plan's read transaction, so the archive is one consistent snapshot.
func (p *ExportPlan) WriteTo(ctx context.Context, w io.Writer) error {
	if p == nil || p.tx == nil {
		return fmt.Errorf("state: export plan is closed")
	}
	capped := &cappedWriter{w: w, limit: MaxExportBytes}
	archive := zip.NewWriter(capped)
	manifest := p.manifest
	manifest.Sessions = make([]ExportSessionManifest, len(p.sessions))
	copy(manifest.Sessions, p.manifest.Sessions)

	for i := range p.sessions {
		entry := &manifest.Sessions[i]
		planned := p.sessions[i]
		if err := p.writeEvents(ctx, archive, planned, entry); err != nil {
			return err
		}
		if err := p.writeMessages(ctx, archive, planned, entry); err != nil {
			return err
		}
		if err := p.writeState(ctx, archive, planned, entry); err != nil {
			return err
		}
	}
	for _, attachment := range p.attachments {
		if err := p.writeAttachment(archive, attachment); err != nil {
			return err
		}
	}
	raw, err := json.Marshal(manifest)
	if err != nil {
		return fmt.Errorf("state: encode export manifest: %w", err)
	}
	if err := writeZipEntry(archive, "manifest.json", raw); err != nil {
		return err
	}
	if err := archive.Close(); err != nil {
		if errors.Is(err, ErrExportTooLarge) {
			return err
		}
		return fmt.Errorf("state: finish export archive: %w", err)
	}
	return nil
}

func (p *ExportPlan) writeEvents(ctx context.Context, archive *zip.Writer, planned exportSessionPlan, entry *ExportSessionManifest) error {
	file, err := archive.CreateHeader(&zip.FileHeader{
		Name:     "sessions/" + planned.session.ID + "/events.ndjson",
		Method:   zip.Deflate,
		Modified: time.UnixMilli(p.exportedAt),
	})
	if err != nil {
		return fmt.Errorf("state: create events entry: %w", err)
	}
	hasher := sha256.New()
	sink := io.MultiWriter(file, hasher)
	rows, err := p.tx.QueryContext(ctx, `
		SELECT id, seq, type, version, created_ms, data_json
		FROM events WHERE session_id = ? ORDER BY seq`, planned.session.ID)
	if err != nil {
		return fmt.Errorf("state: export events: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var count int64
	var lastSeq int64
	for rows.Next() {
		var id, eventType, raw string
		var seq, eventVersion, created int64
		if err := rows.Scan(&id, &seq, &eventType, &eventVersion, &created, &raw); err != nil {
			return fmt.Errorf("state: read export event: %w", err)
		}
		data, err := exportEventData(eventType, eventVersion, []byte(raw), planned.directory)
		if err != nil {
			return err
		}
		line, err := json.Marshal(exportEnvelope{
			ID:        id,
			Created:   created,
			Type:      eventType,
			Data:      data,
			SessionID: planned.session.ID,
			Durable: exportDurableEvent{
				AggregateID: planned.session.ID,
				Seq:         seq,
				Version:     eventVersion,
			},
		})
		if err != nil {
			return fmt.Errorf("state: encode export event: %w", err)
		}
		if _, err := sink.Write(append(line, '\n')); err != nil {
			return exportWriteError(err)
		}
		count++
		lastSeq = seq
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("state: export events: %w", err)
	}
	if count != planned.eventCount || lastSeq != planned.lastEventSeq {
		return fmt.Errorf("state: export events changed while reading: %d/%d events", count, planned.eventCount)
	}
	entry.EventsSHA256 = hex.EncodeToString(hasher.Sum(nil))
	return nil
}

func (p *ExportPlan) writeMessages(ctx context.Context, archive *zip.Writer, planned exportSessionPlan, entry *ExportSessionManifest) error {
	file, err := archive.CreateHeader(&zip.FileHeader{
		Name:     "sessions/" + planned.session.ID + "/messages.ndjson",
		Method:   zip.Deflate,
		Modified: time.UnixMilli(p.exportedAt),
	})
	if err != nil {
		return fmt.Errorf("state: create messages entry: %w", err)
	}
	hasher := sha256.New()
	sink := io.MultiWriter(file, hasher)

	rows, err := p.tx.QueryContext(ctx, messageSelect+`
		WHERE session_id = ? ORDER BY created_ms, id`, planned.session.ID)
	if err != nil {
		return fmt.Errorf("state: export messages: %w", err)
	}
	messages, err := scanMessages(rows)
	_ = rows.Close()
	if err != nil {
		return err
	}
	attachments, err := messageAttachments(ctx, p.tx, planned.session.ID)
	if err != nil {
		return err
	}
	attachMessages(messages, attachments)
	if int64(len(messages)) != planned.messageCount {
		return fmt.Errorf("state: export messages changed while reading: %d/%d", len(messages), planned.messageCount)
	}
	for _, message := range messages {
		line, err := json.Marshal(exportMessage{
			ID:          message.ID,
			Role:        message.Role,
			Text:        message.Text,
			Status:      message.Status,
			Step:        message.Step,
			Usage:       message.Usage,
			Reasoning:   message.Reasoning,
			Attachments: attachmentData(message.Attachments),
			Created:     message.CreatedMs,
			Updated:     message.UpdatedMs,
		})
		if err != nil {
			return fmt.Errorf("state: encode export message: %w", err)
		}
		if _, err := sink.Write(append(line, '\n')); err != nil {
			return exportWriteError(err)
		}
	}
	entry.MessagesSHA256 = hex.EncodeToString(hasher.Sum(nil))
	return nil
}

func (p *ExportPlan) writeState(ctx context.Context, archive *zip.Writer, planned exportSessionPlan, entry *ExportSessionManifest) error {
	sessionID := planned.session.ID
	state := exportState{SessionID: sessionID, SnapshotsExported: false}

	todos, err := listTodos(ctx, p.tx, sessionID)
	if err != nil {
		return err
	}
	state.Todos = make([]exportTodo, len(todos))
	for i, item := range todos {
		state.Todos[i] = exportTodo{ID: item.ID, Content: item.Content, Status: string(item.Status)}
	}
	skills, err := listSessionSkills(ctx, p.tx, sessionID)
	if err != nil {
		return err
	}
	state.Skills = make([]exportSkill, len(skills))
	for i, skill := range skills {
		state.Skills[i] = exportSkill{SkillID: skill.SkillID, EventSeq: skill.EventSeq, ActivatedMs: skill.ActivatedMs}
	}
	compactions, err := listCompactions(ctx, p.tx, sessionID)
	if err != nil {
		return err
	}
	state.Compactions = make([]exportCompaction, len(compactions))
	for i, record := range compactions {
		state.Compactions[i] = exportCompaction{
			ID: record.ID, Agent: record.Agent, Trigger: string(record.Trigger), Status: string(record.Status),
			Summary: record.Summary, Recent: record.Recent, Model: record.Model, Mode: record.Mode,
			InputID: record.InputID, ErrorCode: record.ErrorCode, ErrorMessage: record.ErrorMessage,
			UsageJSON: encodeUsageJSON(record.Usage), StartSeq: record.StartSeq, ThroughSeq: record.ThroughSeq,
			FirstKeptMessageID: record.FirstKeptMessageID, SummarizedThroughMessageID: record.SummarizedThroughMessageID,
			BeforeTokens: record.BeforeTokens, AfterTokens: record.AfterTokens, CreatedMs: record.CreatedMs,
		}
	}
	inbox, err := listAllInboxItems(ctx, p.tx, sessionID)
	if err != nil {
		return err
	}
	state.Inbox = make([]exportInbox, len(inbox))
	for i, item := range inbox {
		state.Inbox[i] = exportInbox{
			ID: item.ID, MessageID: item.MessageID, Delivery: string(item.Delivery), State: string(item.State),
			ExecutionID: item.ExecutionID, SourceType: item.SourceType, SourceID: item.SourceID, CreatedMs: item.CreatedMs,
		}
	}
	executions, err := listExecutions(ctx, p.tx, sessionID)
	if err != nil {
		return err
	}
	state.Executions = make([]exportExecution, len(executions))
	for i, execution := range executions {
		state.Executions[i] = exportExecution{
			ID: execution.ID, Status: string(execution.Status), Reason: string(execution.Reason),
			Code: execution.Code, Message: execution.Message, StartedMs: execution.StartedMs, EndedMs: execution.EndedMs,
		}
	}
	raw, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("state: encode export state: %w", err)
	}
	if err := writeZipEntry(archive, "sessions/"+sessionID+"/state.json", raw); err != nil {
		return err
	}
	entry.StateSHA256 = sha256Hex(raw)
	return nil
}

func (p *ExportPlan) writeAttachment(archive *zip.Writer, attachment ExportAttachment) error {
	var hash Hash
	decoded, err := hex.DecodeString(attachment.SHA256)
	if err != nil || len(decoded) != len(hash) {
		return fmt.Errorf("state: attachment %s has a malformed digest", attachment.ID)
	}
	copy(hash[:], decoded)
	file, err := p.store.Blobs.Open(hash)
	if err != nil {
		return fmt.Errorf("state: export attachment %s: %w", attachment.ID, err)
	}
	defer func() { _ = file.Close() }()

	entry, err := archive.CreateHeader(&zip.FileHeader{
		Name:     "attachments/" + attachment.ID,
		Method:   zip.Deflate,
		Modified: time.UnixMilli(p.exportedAt),
	})
	if err != nil {
		return fmt.Errorf("state: create attachment entry: %w", err)
	}
	written, err := io.Copy(entry, file)
	if err != nil {
		return exportWriteError(err)
	}
	if written != attachment.Size {
		return fmt.Errorf("state: export attachment %s: %d of %d bytes", attachment.ID, written, attachment.Size)
	}
	return nil
}

// exportEventData rewrites the only event payloads that carry a host path.
// Every other payload is exported byte for byte.
func exportEventData(eventType string, eventVersion int64, data []byte, relativeDirectory string) ([]byte, error) {
	switch eventType {
	case protocol.EventSessionCreated:
		decoded, err := protocol.DecodeEventData(eventType, eventVersion, data)
		if err != nil {
			return nil, err
		}
		created := decoded.(*protocol.SessionCreatedData)
		created.WorkspaceID = ""
		created.WorktreeRoot = ""
		created.Directory = relativeDirectory
		raw, err := json.Marshal(created)
		if err != nil {
			return nil, fmt.Errorf("state: encode %s: %w", eventType, err)
		}
		return raw, nil
	case protocol.EventSessionForked:
		decoded, err := protocol.DecodeEventData(eventType, eventVersion, data)
		if err != nil {
			return nil, err
		}
		forked := decoded.(*protocol.SessionForkedData)
		forked.WorkspaceID = ""
		forked.Directory = relativeDirectory
		raw, err := json.Marshal(forked)
		if err != nil {
			return nil, fmt.Errorf("state: encode %s: %w", eventType, err)
		}
		return raw, nil
	case protocol.EventSessionMoved:
		decoded, err := protocol.DecodeEventData(eventType, eventVersion, data)
		if err != nil {
			return nil, err
		}
		moved := decoded.(*protocol.SessionMovedData)
		moved.Directory = relativeDirectory
		raw, err := json.Marshal(moved)
		if err != nil {
			return nil, fmt.Errorf("state: encode %s: %w", eventType, err)
		}
		return raw, nil
	case protocol.EventWorktreeSessionCreated:
		decoded, err := protocol.DecodeEventData(eventType, eventVersion, data)
		if err != nil {
			return nil, err
		}
		marker := decoded.(*protocol.WorktreeSessionCreatedData)
		marker.WorktreePath = ""
		return json.Marshal(marker)
	default:
		return data, nil
	}
}

// listAllInboxItems reads every inbox row, consumed included, so the archive
// and the projection agree.
func listAllInboxItems(ctx context.Context, q queryContexter, sessionID string) ([]InboxItem, error) {
	rows, err := q.QueryContext(ctx, inboxSelect+`
		WHERE session_id = ? ORDER BY created_ms, id`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("state: export inbox: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return scanInboxItems(rows)
}

func listExecutions(ctx context.Context, q queryContexter, sessionID string) ([]Execution, error) {
	rows, err := q.QueryContext(ctx, executionSelect+`
		WHERE session_id = ? ORDER BY started_ms, id`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("state: export executions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return scanExecutions(rows)
}

func listSessionSkills(ctx context.Context, q queryContexter, sessionID string) ([]SessionSkill, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT session_id, skill_id, event_seq, activated_ms
		FROM session_skills WHERE session_id = ?
		ORDER BY event_seq, skill_id`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("state: export skills: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var skills []SessionSkill
	for rows.Next() {
		var skill SessionSkill
		if err := rows.Scan(&skill.SessionID, &skill.SkillID, &skill.EventSeq, &skill.ActivatedMs); err != nil {
			return nil, fmt.Errorf("state: read session skill: %w", err)
		}
		skills = append(skills, skill)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: export skills: %w", err)
	}
	return skills, nil
}

// writeZipEntry adds one uncompressed-or-deflated archive entry.
func writeZipEntry(archive *zip.Writer, name string, data []byte) error {
	file, err := archive.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate})
	if err != nil {
		return fmt.Errorf("state: create archive entry %s: %w", name, err)
	}
	if _, err := file.Write(data); err != nil {
		return exportWriteError(err)
	}
	return nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// exportWriteError passes a size-cap error through unchanged and wraps other
// write failures.
func exportWriteError(err error) error {
	if errors.Is(err, ErrExportTooLarge) {
		return err
	}
	return fmt.Errorf("state: write export archive: %w", err)
}

// cappedWriter fails once the archive exceeds its limit instead of truncating.
type cappedWriter struct {
	w     io.Writer
	limit int64
	n     int64
}

func (c *cappedWriter) Write(p []byte) (int, error) {
	if c.n+int64(len(p)) > c.limit {
		return 0, fmt.Errorf("%w: limit %d bytes", ErrExportTooLarge, c.limit)
	}
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// ExportSession prepares and streams the archive of one session tree.
func (s *Store) ExportSession(ctx context.Context, sessionID string, includeChildren bool, w io.Writer) error {
	plan, err := s.PrepareExport(ctx, sessionID, includeChildren)
	if err != nil {
		return err
	}
	defer func() { _ = plan.Close() }()
	return plan.WriteTo(ctx, w)
}
