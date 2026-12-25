package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/ijkzen/artemis/protocol"
)

// Fork errors, matched with errors.Is.
var (
	// ErrSessionBusy reports a fork while the session has an open execution.
	// The caller interrupts it first, so the copy never races a running turn.
	ErrSessionBusy = errors.New("state: session has an active execution")
)

// forkProjections registers session.forked, the first event of a forked
// session. Like session.created it creates its session row before the event
// row is written.
var forkProjections = map[eventKey]projection{
	{protocol.EventSessionForked, protocol.EventVersion1}: {origin: true, apply: projectSessionForked},
}

func init() {
	for key, p := range forkProjections {
		projections[key] = p
	}
}

// projectSessionForked creates the forked session's row. A fork is a root
// session: it carries no parent, starts at depth zero, and is independent of
// the session it was copied from. The row's created and updated times are the
// origin event's timestamp, which ForkSession stamps at the copy, so a fresh
// fork lists as recently active instead of inheriting the source's age.
func projectSessionForked(ctx context.Context, tx *sql.Tx, e *Event) error {
	data, err := protocol.DecodeEventData(e.Type, e.Version, e.Data)
	if err != nil {
		return err
	}
	forked := data.(*protocol.SessionForkedData)
	agentID := forked.AgentID
	if agentID == "" {
		agentID = protocol.DefaultAgentID
	}
	e.WorkspaceID = forked.WorkspaceID
	_, err = tx.ExecContext(ctx, `
		INSERT INTO sessions (id, workspace_id, directory, title, agent_id, depth,
		                      status, next_event_seq, created_ms, updated_ms)
		VALUES (?, ?, ?, ?, ?, 0, ?, ?, ?, ?)`,
		e.SessionID, forked.WorkspaceID, forked.Directory, forked.Title, agentID,
		StatusIdle, e.Seq+1, e.CreatedMs, e.CreatedMs)
	if err != nil {
		return fmt.Errorf("create forked session row: %w", err)
	}
	return nil
}

// ForkSession copies the session's durable history into a new root session and
// returns it. The copy's first event is session.forked, stamped with the copy
// time, which names the source; every copied event gets a new ID and a fresh
// sequence number while keeping the source event's timestamp, and the message,
// inbox, todo, compaction, snapshot, and attachment IDs inside the payloads are
// remapped before the events are replayed into fresh projections. The source
// log is only read. A busy session is refused; legacy sessions.revert_json is
// neither copied nor treated as a refusal.
func (s *Store) ForkSession(ctx context.Context, sourceID string) (*Session, error) {
	var fork Session
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		source, err := s.readSession(ctx, w.tx, sourceID)
		if err != nil {
			return err
		}
		if source.Status == StatusBusy {
			// A busy source is mid-run; a failed one is resting, and its
			// history forks like an idle session's.
			return fmt.Errorf("%w: session %s", ErrSessionBusy, sourceID)
		}
		events, err := readLogEvents(ctx, w.tx, sourceID)
		if err != nil {
			return err
		}
		if len(events) == 0 || events[0].Seq != 1 {
			return fmt.Errorf("state: fork: session %s has no origin event", sourceID)
		}
		switch events[0].Type {
		case protocol.EventSessionCreated, protocol.EventSessionForked:
		default:
			return fmt.Errorf("state: fork: session %s starts with %s", sourceID, events[0].Type)
		}
		forkID := protocol.NewID(protocol.PrefixSession)
		payload, err := json.Marshal(protocol.SessionForkedData{
			WorkspaceID:         source.WorkspaceID,
			Directory:           source.Directory,
			Title:               source.Title,
			AgentID:             source.AgentID,
			ForkedFromSessionID: source.ID,
		})
		if err != nil {
			return fmt.Errorf("state: encode session.forked: %w", err)
		}
		// The copy is a durable change of its own, so the fork's origin event
		// carries the copy time rather than the source's creation time. The
		// session row's created and updated times follow it.
		copiedAt := nowMs()
		origin, err := w.appendAt(ctx, forkID, protocol.EventSessionForked, protocol.EventVersion1, payload,
			projections[eventKey{protocol.EventSessionForked, protocol.EventVersion1}], copiedAt)
		if err != nil {
			return err
		}

		ids := newForkIDs()
		ids.events[events[0].ID] = origin.ID
		ids.seqs[1] = origin.Seq
		if ids.retained, err = retainedSnapshotIDs(ctx, w.tx, sourceID); err != nil {
			return err
		}
		if err := copyForkAttachments(ctx, w.tx, sourceID, forkID, ids); err != nil {
			return err
		}
		// A user message carries either the user's own words or a note the
		// server wrote on its behalf. Only the latter is generated text a fork
		// may rewrite, and the note's inbox origin is what tells them apart.
		notes, err := serverAuthoredNotes(events)
		if err != nil {
			return err
		}
		authored, err := serverAuthoredToolCalls(events)
		if err != nil {
			return err
		}

		for _, event := range events[1:] {
			eventType, data, err := remapForkEvent(event, ids, notes, authored)
			if err != nil {
				return err
			}
			p, ok := projections[eventKey{eventType, event.Version}]
			if !ok {
				return fmt.Errorf("%w: %s version %d", ErrUnknownEvent, eventType, event.Version)
			}
			stored, err := w.appendAt(ctx, forkID, eventType, event.Version, data, p, event.CreatedMs)
			if err != nil {
				return err
			}
			ids.events[event.ID] = stored.ID
			ids.seqs[event.Seq] = stored.Seq
		}

		// Copied events keep their source timestamps, and several projections
		// write that timestamp into sessions.updated_ms. The fork's last
		// durable change is the copy itself, so its row is stamped with the
		// copy time and never with the source's last event. max keeps a source
		// dated ahead of the clock from leaving updated behind the facts the
		// fork carries.
		if _, err := w.tx.ExecContext(ctx,
			`UPDATE sessions SET updated_ms = max(updated_ms, ?) WHERE id = ?`, copiedAt, forkID); err != nil {
			return fmt.Errorf("state: fork: stamp the fork's update time: %w", err)
		}

		created, err := s.readSession(ctx, w.tx, forkID)
		if err != nil {
			return err
		}
		fork = *created
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &fork, nil
}

// readLogEvents reads a session's whole durable log in sequence order. It runs
// inside the fork transaction, so the copy sees one consistent log.
func readLogEvents(ctx context.Context, q queryContexter, sessionID string) ([]Event, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT id, seq, type, version, created_ms, data_json
		FROM events WHERE session_id = ? ORDER BY seq`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("state: read session log: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var events []Event
	for rows.Next() {
		var event Event
		var data string
		if err := rows.Scan(&event.ID, &event.Seq, &event.Type, &event.Version,
			&event.CreatedMs, &data); err != nil {
			return nil, fmt.Errorf("state: read session event: %w", err)
		}
		event.SessionID = sessionID
		event.Data = []byte(data)
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: read session log: %w", err)
	}
	return events, nil
}

// retainedSnapshotIDs returns the snapshot IDs the source still has rows for.
// Snapshot rows are never removed by retention (ADR-0021), so in normal
// operation every logged snapshot row is present. A step event that names a
// snapshot row absent from the source must not have a row projected for it
// in the fork.
func retainedSnapshotIDs(ctx context.Context, q queryContexter, sessionID string) (map[string]struct{}, error) {
	rows, err := q.QueryContext(ctx, `SELECT id FROM snapshots WHERE session_id = ?`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("state: fork: read source snapshots: %w", err)
	}
	defer func() { _ = rows.Close() }()

	ids := map[string]struct{}{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("state: fork: read source snapshot: %w", err)
		}
		ids[id] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: fork: read source snapshots: %w", err)
	}
	return ids, nil
}

// forkIDs maps every identifier the copy replaces. A message ID is also its
// inbox item ID, so both share one map; event IDs are kept because
// inbox.delivered names the execution.started event that opened its turn.
// retained holds the snapshot IDs the source still has rows for. A copied
// step event must not recreate a row for a snapshot ID the source no longer
// has in its snapshots table.
type forkIDs struct {
	events      map[string]string
	messages    map[string]string
	todos       map[string]string
	attachments map[string]string
	snapshots   map[string]string
	compactions map[string]string
	seqs        map[int64]int64
	retained    map[string]struct{}
}

func newForkIDs() *forkIDs {
	return &forkIDs{
		events:      map[string]string{},
		messages:    map[string]string{},
		todos:       map[string]string{},
		attachments: map[string]string{},
		snapshots:   map[string]string{},
		compactions: map[string]string{},
		seqs:        map[int64]int64{},
		retained:    map[string]struct{}{},
	}
}

// message returns the fork's ID for a message (or inbox item) of the source,
// minting one on first reference so a message that was written down only in a
// later event still gets one.
func (f *forkIDs) compaction(id string) string {
	if id == "" {
		return ""
	}
	if mapped, ok := f.compactions[id]; ok {
		return mapped
	}
	mapped := protocol.NewID(protocol.PrefixCompaction)
	f.compactions[id] = mapped
	return mapped
}

func (f *forkIDs) message(id string) string {
	if id == "" {
		return ""
	}
	if mapped, ok := f.messages[id]; ok {
		return mapped
	}
	mapped := protocol.NewID(protocol.PrefixMessage)
	f.messages[id] = mapped
	return mapped
}

func (f *forkIDs) todo(id string) string {
	if id == "" {
		return ""
	}
	if mapped, ok := f.todos[id]; ok {
		return mapped
	}
	mapped := protocol.NewID(protocol.PrefixTodo)
	f.todos[id] = mapped
	return mapped
}

func (f *forkIDs) snapshot(id string) string {
	if id == "" {
		return ""
	}
	if mapped, ok := f.snapshots[id]; ok {
		return mapped
	}
	mapped := protocol.NewID(protocol.PrefixSnapshot)
	f.snapshots[id] = mapped
	return mapped
}

// stepSnapshot returns the fork's ID for a step snapshot only when the source
// still has its row. A row absent from source storage names a tree the fork
// must not reference; dropping historical revert event metadata avoids
// resurrecting a snapshot reference the fork does not carry.
func (f *forkIDs) stepSnapshot(id string) (string, bool) {
	if id == "" {
		return "", false
	}
	if _, ok := f.retained[id]; !ok {
		return "", false
	}
	return f.snapshot(id), true
}

// serverAuthoredNotes returns the message IDs whose text the server generated
// on the user's behalf: an inbox item delivering a job or subagent completion.
// A prompt the user wrote is copied byte for byte; only a note like this one
// can name a row the fork does not own, so only it is scrubbed.
func serverAuthoredNotes(events []Event) (map[string]struct{}, error) {
	notes := map[string]struct{}{}
	for _, event := range events {
		if event.Type != protocol.EventInboxEnqueued {
			continue
		}
		data, err := protocol.DecodeEventData(event.Type, event.Version, event.Data)
		if err != nil {
			return nil, err
		}
		enqueued := data.(*protocol.InboxEnqueuedData)
		if enqueued.SourceType == inboxSourceJob || enqueued.SourceType == inboxSourceSubagent {
			notes[enqueued.MessageID] = struct{}{}
		}
	}
	return notes, nil
}

// serverAuthoredToolCalls returns the tool calls whose result text the server
// itself wrote: a subagent call, whose result renders the child's block, and a
// background shell call, whose result is the job's start notice. A foreground
// shell call's text is the command's own stdout and stderr, so it is content
// and never scrubbed, even when it quotes a block. The call's input, not its
// tool name, decides: the shell tool writes both kinds of text.
func serverAuthoredToolCalls(events []Event) (map[string]struct{}, error) {
	calls := map[string]struct{}{}
	for _, event := range events {
		if event.Type != protocol.EventToolCalled {
			continue
		}
		data, err := protocol.DecodeEventData(event.Type, event.Version, event.Data)
		if err != nil {
			return nil, err
		}
		called := data.(*protocol.ToolCalledData)
		switch called.Tool {
		case "subagent":
			calls[called.ToolCallID] = struct{}{}
		case "shell":
			if shellCallIsBackground(called.Input) {
				calls[called.ToolCallID] = struct{}{}
			}
		}
	}
	return calls, nil
}

// shellCallIsBackground reports whether a shell call asked for a background
// job, which is what makes its result the tool's start notice rather than
// command output. Input this function cannot read counts as foreground, so a
// malformed call's text is preserved rather than rewritten.
func shellCallIsBackground(input json.RawMessage) bool {
	var parsed struct {
		Background bool `json:"background"`
	}
	if len(input) == 0 || json.Unmarshal(input, &parsed) != nil {
		return false
	}
	return parsed.Background
}

// remapForkEvent rewrites one copied event payload so it names the fork's own
// IDs. The event type and version never change: the shape is the same, only
// its references move. notes names the messages the server wrote and authored
// names the tool calls whose result text it wrote; only that text may be
// scrubbed, while a user's prompt and a command's output are copied verbatim.
func remapForkEvent(event Event, ids *forkIDs, notes, authored map[string]struct{}) (string, []byte, error) {
	data, err := protocol.DecodeEventData(event.Type, event.Version, event.Data)
	if err != nil {
		return "", nil, err
	}
	switch typed := data.(type) {
	case *protocol.SessionCreatedData, *protocol.SessionForkedData:
		return "", nil, fmt.Errorf("state: fork: source log contains %s after its origin event", event.Type)
	case *protocol.SessionDeletedData:
		return "", nil, fmt.Errorf("state: fork: source log contains session.deleted")
	case *protocol.SessionRenamedData:
	case *protocol.SessionModelChangedData:
		// The selection holds no session-local IDs, so it is copied unchanged.
	case *protocol.SessionMovedData:
		// The fork keeps the source's directory, so the moved fact is copied
		// unchanged. The worktree binding is administrative and does not follow.
	case *protocol.MessageCreatedData:
		original := typed.MessageID
		typed.MessageID = ids.message(typed.MessageID)
		// A user message is the user's own words unless the server wrote it as
		// a completion note. Rewriting a prompt would change what the user
		// said, so only a note's generated text is scrubbed.
		if _, generated := notes[original]; generated {
			typed.Text = scrubForkText(typed.Text)
		}
		for i := range typed.Attachments {
			mapped, ok := ids.attachments[typed.Attachments[i].AttachmentID]
			if !ok {
				return "", nil, fmt.Errorf("state: fork: message %s names unknown attachment %s",
					original, typed.Attachments[i].AttachmentID)
			}
			typed.Attachments[i].AttachmentID = mapped
		}
	case *protocol.MessageStartedData:
		typed.MessageID = ids.message(typed.MessageID)
	case *protocol.MessageCompletedData:
		typed.MessageID = ids.message(typed.MessageID)
		// Assistant text is generated: a subagent or shell block quoted in it
		// names the source's child or job, and the fork owns neither.
		typed.Text = scrubForkText(typed.Text)
	case *protocol.InboxEnqueuedData:
		typed.ItemID = ids.message(typed.ItemID)
		typed.MessageID = ids.message(typed.MessageID)
		// A job or subagent origin names a row the fork does not own: jobs are
		// memory-only and child sessions do not follow a fork. The type stays
		// as provenance, but the pointer is dropped so the fork's inbox never
		// names the source's child or a job that no longer exists. A command ID
		// is workspace configuration, not a session-tree row, so it survives.
		if typed.SourceType == inboxSourceJob || typed.SourceType == inboxSourceSubagent {
			typed.SourceID = ""
		}
	case *protocol.InboxDeliveredData:
		typed.ItemID = ids.message(typed.ItemID)
		if typed.ExecutionID != "" {
			mapped, ok := ids.events[typed.ExecutionID]
			if !ok {
				return "", nil, fmt.Errorf("state: fork: inbox item %s names unknown execution %s",
					typed.ItemID, typed.ExecutionID)
			}
			typed.ExecutionID = mapped
		}
	case *protocol.InboxConsumedData:
		typed.ItemID = ids.message(typed.ItemID)
	case *protocol.InboxResetData:
		typed.ItemID = ids.message(typed.ItemID)
	case *protocol.InboxRemovedData:
		typed.ItemID = ids.message(typed.ItemID)
		typed.MessageID = ids.message(typed.MessageID)
	case *protocol.InboxEditedData:
		typed.ItemID = ids.message(typed.ItemID)
		typed.MessageID = ids.message(typed.MessageID)
		for i := range typed.Attachments {
			mapped, ok := ids.attachments[typed.Attachments[i].AttachmentID]
			if !ok {
				return "", nil, fmt.Errorf("state: fork: edited message %s names unknown attachment %s",
					typed.MessageID, typed.Attachments[i].AttachmentID)
			}
			typed.Attachments[i].AttachmentID = mapped
		}
	case *protocol.InboxPromotedData:
		typed.ItemID = ids.message(typed.ItemID)
	case *protocol.InboxReorderedData:
		for i := range typed.Items {
			typed.Items[i] = ids.message(typed.Items[i])
		}
	case *protocol.InboxPausedData, *protocol.InboxResumedData:
	case *protocol.StepStartedData:
		typed.MessageID = ids.message(typed.MessageID)
		if mapped, ok := ids.stepSnapshot(typed.SnapshotID); ok {
			typed.SnapshotID = mapped
		} else {
			typed.SnapshotID, typed.SnapshotTreeID = "", ""
		}
	case *protocol.StepEndedData:
		if mapped, ok := ids.stepSnapshot(typed.SnapshotID); ok {
			typed.SnapshotID = mapped
		} else {
			typed.SnapshotID, typed.SnapshotTreeID, typed.SnapshotFiles = "", "", nil
		}
	case *protocol.ToolCalledData:
		typed.MessageID = ids.message(typed.MessageID)
	case *protocol.ToolSuccessData:
		_, generated := authored[typed.ToolCallID]
		for i := range typed.Content {
			if err := remapToolAttachment(&typed.Content[i], ids); err != nil {
				return "", nil, err
			}
			// Only a subagent result or a background shell's start notice is
			// server-written; a foreground command's output is content.
			if generated {
				typed.Content[i].Text = scrubForkText(typed.Content[i].Text)
			}
		}
		metadata, err := remapToolMetadata(typed.Metadata, ids)
		if err != nil {
			return "", nil, err
		}
		typed.Metadata = metadata
	case *protocol.ToolFailedData:
		_, generated := authored[typed.ToolCallID]
		for i := range typed.Content {
			if err := remapToolAttachment(&typed.Content[i], ids); err != nil {
				return "", nil, err
			}
			if generated {
				typed.Content[i].Text = scrubForkText(typed.Content[i].Text)
			}
		}
		metadata, err := remapToolMetadata(typed.Error.Metadata, ids)
		if err != nil {
			return "", nil, err
		}
		typed.Error.Metadata = metadata
	case *protocol.TodoUpdatedData:
		for i := range typed.Todos {
			typed.Todos[i].ID = ids.todo(typed.Todos[i].ID)
		}
	case *protocol.SessionCompactionStartedData:
		typed.CompactionID = ids.compaction(typed.CompactionID)
		typed.InputID = ids.compaction(typed.InputID)
		typed.FirstKeptMessageID = ids.message(typed.FirstKeptMessageID)
		typed.SummarizedThroughMessageID = ids.message(typed.SummarizedThroughMessageID)
		typed.Summary = scrubForkText(typed.Summary)
	case *protocol.SessionCompactedData:
		typed.CompactionID = ids.compaction(typed.CompactionID)
		typed.InputID = ids.compaction(typed.InputID)
		typed.FirstKeptMessageID = ids.message(typed.FirstKeptMessageID)
		typed.SummarizedThroughMessageID = ids.message(typed.SummarizedThroughMessageID)
		// The summary is model-generated text; a subagent or shell block it
		// quotes names the source's child or job.
		typed.Summary = scrubForkText(typed.Summary)
	case *protocol.SessionCompactionFailedData:
		typed.CompactionID = ids.compaction(typed.CompactionID)
		typed.InputID = ids.compaction(typed.InputID)
		typed.FirstKeptMessageID = ids.message(typed.FirstKeptMessageID)
		typed.SummarizedThroughMessageID = ids.message(typed.SummarizedThroughMessageID)
	case *protocol.SessionRevertCommittedData:
		if mapped, ok := ids.stepSnapshot(typed.SnapshotID); ok {
			typed.SnapshotID = mapped
		} else {
			typed.SnapshotID = ""
		}
		typed.LastMessageID = ids.message(typed.LastMessageID)
		mapped, ok := ids.seqs[typed.BoundaryEventSeq]
		if !ok {
			return "", nil, fmt.Errorf("state: fork: revert boundary %d is not in the copied log",
				typed.BoundaryEventSeq)
		}
		typed.BoundaryEventSeq = mapped
	case *protocol.SessionRevertClearedData:
		if mapped, ok := ids.stepSnapshot(typed.SnapshotID); ok {
			typed.SnapshotID = mapped
		} else {
			typed.SnapshotID = ""
		}
	case *protocol.ExecutionStartedData, *protocol.ExecutionSucceededData,
		*protocol.ExecutionFailedData, *protocol.ExecutionInterruptedData,
		*protocol.SessionSkillActivatedData:
	default:
		return "", nil, fmt.Errorf("%w: %s", ErrUnknownEvent, event.Type)
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return "", nil, fmt.Errorf("state: encode %s: %w", event.Type, err)
	}
	return event.Type, raw, nil
}

func remapToolAttachment(part *protocol.ToolContentPart, ids *forkIDs) error {
	if part.AttachmentID == "" {
		return nil
	}
	mapped, ok := ids.attachments[part.AttachmentID]
	if !ok {
		return fmt.Errorf("state: fork: tool result names unknown attachment %s", part.AttachmentID)
	}
	part.AttachmentID = mapped
	return nil
}

// Fork-copied text that names a row the fork does not own. The subagent tool
// writes `<subagent id="ses_…" state="…" description="…">` into its result
// text, and the runtime reuses that block as the body of the background
// completion note. A background shell's start text names the job in prose —
// `(job ID: job_…)` and its output file `<job_…>.log` — and the daemon's
// completion note is a `<shell id="job_…">` block. A fork copies neither child
// sessions nor jobs, so any of those pointers in copied text would name a row
// outside the fork.
//
// Only server-authored text is scrubbed: a subagent result, a background
// shell's start notice, an assistant reply, a compaction summary, or a
// completion note. A foreground shell's result is the command's own output and
// is copied verbatim, so a file the command printed that quotes a block keeps
// its bytes.
const forkDetachedID = "detached"

// forkBlockTags are the server-generated opening tags whose id attribute can
// name a child session or a job.
var forkBlockTags = []string{"<subagent ", "<shell "}

// forkJobNotice is the prose lead-in the shell tool writes before a job ID; it
// marks the text as the tool's own start-up notice rather than quoted content.
const forkJobNotice = "job ID: "

// forkJobStartNotice is the sentence that opens the shell tool's start-up text.
const forkJobStartNotice = "Command moved to the background"

// scrubForkText replaces the source pointers a server-generated block or job
// notice carries with forkDetachedID, which names no row. Only the shapes the
// server itself writes are touched — a subagent or shell opening tag's id
// attribute, and the job ID a shell start-up notice states together with its
// output file name — so a block's body, a user's prose, and a file's contents
// quoted in a tool result are preserved byte for byte.
func scrubForkText(text string) string {
	if text == "" {
		return text
	}
	for _, tag := range forkBlockTags {
		if strings.Contains(text, tag) {
			text = scrubForkBlockIDs(text, tag)
		}
	}
	if strings.Contains(text, forkJobStartNotice) {
		text = scrubForkJobNoticeIDs(text)
	}
	return text
}

// scrubForkBlockIDs rewrites the id attribute of every opening tag with the
// given prefix.
func scrubForkBlockIDs(text, tag string) string {
	var out strings.Builder
	out.Grow(len(text))
	rest := text
	for {
		start := strings.Index(rest, tag)
		if start < 0 {
			out.WriteString(rest)
			break
		}
		// The tag ends at the next '>'. An unterminated tag is left alone.
		end := strings.IndexByte(rest[start:], '>')
		if end < 0 {
			out.WriteString(rest)
			break
		}
		out.WriteString(rest[:start])
		out.WriteString(scrubForkBlockIDAttr(rest[start : start+end+1]))
		rest = rest[start+end+1:]
	}
	return out.String()
}

// scrubForkBlockIDAttr rewrites one opening tag's id attribute when its value
// names a source session or job.
func scrubForkBlockIDAttr(tag string) string {
	const attr = `id="`
	start := strings.Index(tag, attr)
	if start < 0 {
		return tag
	}
	valueStart := start + len(attr)
	end := strings.IndexByte(tag[valueStart:], '"')
	if end < 0 {
		return tag
	}
	value := tag[valueStart : valueStart+end]
	if !protocol.ValidID(value) ||
		(!strings.HasPrefix(value, protocol.PrefixSession) && !strings.HasPrefix(value, protocol.PrefixJob)) {
		return tag
	}
	return tag[:valueStart] + forkDetachedID + tag[valueStart+end:]
}

// scrubForkJobNoticeIDs rewrites the job IDs a shell start-up text names in
// prose: the value after "job ID: " and the output file's base name.
func scrubForkJobNoticeIDs(text string) string {
	var out strings.Builder
	out.Grow(len(text))
	for i := 0; i < len(text); {
		if end, ok := forkJobNoticeIDAt(text, i); ok {
			out.WriteString(forkDetachedID)
			i = end
			continue
		}
		out.WriteByte(text[i])
		i++
	}
	return out.String()
}

// forkJobNoticeIDAt reports whether a job ID starts at start in one of the two
// positions the shell tool writes: after its "job ID: " lead-in, or as the
// output file's base name. Only a complete prefixed ID counts, so a longer
// token that merely begins with the prefix is left alone.
func forkJobNoticeIDAt(text string, start int) (int, bool) {
	end, ok := forkJobIDAt(text, start)
	if !ok {
		return 0, false
	}
	if strings.HasPrefix(text[end:], ".log") {
		return end, true
	}
	if start >= len(forkJobNotice) && text[start-len(forkJobNotice):start] == forkJobNotice {
		return end, true
	}
	return 0, false
}

// forkJobIDAt reports whether a job ID starts at start and returns the index
// just past it.
func forkJobIDAt(text string, start int) (int, bool) {
	if !strings.HasPrefix(text[start:], protocol.PrefixJob) {
		return 0, false
	}
	end := start + len(protocol.PrefixJob) + forkIDShapeLen
	if end > len(text) || !protocol.ValidID(text[start:end]) {
		return 0, false
	}
	if end < len(text) && isForkIDChar(text[end]) {
		return 0, false
	}
	return end, true
}

// forkIDShapeLen is the number of characters a prefixed ID appends to its
// prefix: a hyphenated UUIDv7.
const forkIDShapeLen = 36

// isForkIDChar reports whether c would extend an ID-shaped token.
func isForkIDChar(c byte) bool {
	switch {
	case c >= '0' && c <= '9', c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
		return true
	case c == '_' || c == '-':
		return true
	}
	return false
}

// Tool-result metadata keys that name a session-scoped row. The read tool
// records the attachment it stored under attachmentID; the MCP adapter records
// the attachments it stored as an array; the subagent tool records the child
// session it spawned. A fork copies its attachments under new IDs but copies
// neither child sessions nor jobs, so the first two keys are remapped and the
// latter two are dropped: their rows do not exist in the fork.
const (
	toolMetadataAttachmentID  = "attachmentID"
	toolMetadataAttachmentIDs = "attachmentIDs"
	toolMetadataSessionID     = "sessionID"
	toolMetadataJobID         = "jobID"
)

// remapToolMetadata rewrites the identifiers a tool put in its opaque result
// metadata. Metadata is what a client renders beside a copied tool result, so
// a fork must not point it at the source's attachment, child session, or job.
// A shape this function cannot interpret is copied byte for byte: the metadata
// is tool-owned, and only the keys named above are understood.
func remapToolMetadata(metadata json.RawMessage, ids *forkIDs) (json.RawMessage, error) {
	if len(metadata) == 0 {
		return metadata, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(metadata, &fields); err != nil {
		return metadata, nil
	}
	changed := false
	if raw, ok := fields[toolMetadataAttachmentID]; ok {
		var original string
		if err := json.Unmarshal(raw, &original); err != nil {
			return nil, fmt.Errorf("state: fork: tool metadata has a malformed %s", toolMetadataAttachmentID)
		}
		if original != "" {
			mapped, ok := ids.attachments[original]
			if !ok {
				return nil, fmt.Errorf("state: fork: tool metadata names unknown attachment %s", original)
			}
			encoded, err := json.Marshal(mapped)
			if err != nil {
				return nil, fmt.Errorf("state: fork: encode %s: %w", toolMetadataAttachmentID, err)
			}
			fields[toolMetadataAttachmentID] = encoded
			changed = true
		}
	}
	if raw, ok := fields[toolMetadataAttachmentIDs]; ok {
		var originals []string
		if err := json.Unmarshal(raw, &originals); err != nil {
			return nil, fmt.Errorf("state: fork: tool metadata has a malformed %s", toolMetadataAttachmentIDs)
		}
		mappedIDs := make([]string, len(originals))
		for i, original := range originals {
			mapped, ok := ids.attachments[original]
			if !ok {
				return nil, fmt.Errorf("state: fork: tool metadata names unknown attachment %s", original)
			}
			mappedIDs[i] = mapped
		}
		encoded, err := json.Marshal(mappedIDs)
		if err != nil {
			return nil, fmt.Errorf("state: fork: encode %s: %w", toolMetadataAttachmentIDs, err)
		}
		fields[toolMetadataAttachmentIDs] = encoded
		changed = true
	}
	for _, key := range []string{toolMetadataSessionID, toolMetadataJobID} {
		raw, ok := fields[key]
		if !ok {
			continue
		}
		var original string
		if err := json.Unmarshal(raw, &original); err != nil || original == "" {
			continue
		}
		// Only a prefixed ID names a row. Anything else is the tool's own
		// vocabulary and is left alone.
		if !protocol.ValidID(original) {
			continue
		}
		delete(fields, key)
		changed = true
	}
	if !changed {
		return metadata, nil
	}
	encoded, err := json.Marshal(fields)
	if err != nil {
		return nil, fmt.Errorf("state: fork: encode tool metadata: %w", err)
	}
	return encoded, nil
}

// copyForkAttachments duplicates the source's attachment metadata under the
// fork's session, keeping the content-addressed bytes shared. A message or
// tool result in the copied log always names the fork's own row, so deleting
// the source cannot take the fork's attachments with it. Message references
// are re-created by the message.created projection; tool-call references are
// copied here.
func copyForkAttachments(ctx context.Context, tx *sql.Tx, sourceID, forkID string, ids *forkIDs) error {
	attachments, err := listAttachments(ctx, tx, sourceID)
	if err != nil {
		return err
	}
	for _, attachment := range attachments {
		newID := protocol.NewID(protocol.PrefixAttachment)
		_, err := tx.ExecContext(ctx, `
			INSERT INTO attachments (id, session_id, workspace_id, filename, mime, size, sha256,
			                         kind, width, height, created_ms)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			newID, forkID, attachment.WorkspaceID, attachment.Filename, attachment.MIME,
			attachment.Size, attachment.SHA256, attachment.Kind, attachment.Width,
			attachment.Height, attachment.CreatedMs)
		if err != nil {
			return fmt.Errorf("state: fork: copy attachment: %w", err)
		}
		ids.attachments[attachment.ID] = newID
		if err := copyForkAttachmentRefs(ctx, tx, attachment.ID, newID); err != nil {
			return err
		}
	}
	return nil
}

// copyForkAttachmentRefs copies a tool result's reference from a source
// attachment to its fork copy. Message references are left to the copied
// message.created projection, which names the same attachment under its new
// ID.
func copyForkAttachmentRefs(ctx context.Context, tx *sql.Tx, sourceAttachmentID, forkAttachmentID string) error {
	rows, err := tx.QueryContext(ctx, `
		SELECT ref_type, ref_id, ord, created_ms FROM attachment_refs
		WHERE attachment_id = ? ORDER BY ref_type, ref_id, ord`, sourceAttachmentID)
	if err != nil {
		return fmt.Errorf("state: fork: read attachment refs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	type ref struct {
		refType   string
		refID     string
		ord       int
		createdMs int64
	}
	var refs []ref
	for rows.Next() {
		var current ref
		if err := rows.Scan(&current.refType, &current.refID, &current.ord, &current.createdMs); err != nil {
			return fmt.Errorf("state: fork: read attachment ref: %w", err)
		}
		refs = append(refs, current)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("state: fork: read attachment refs: %w", err)
	}
	for _, current := range refs {
		if current.refType != AttachmentRefToolCall {
			continue
		}
		if err := insertAttachmentRef(ctx, tx, forkAttachmentID, current.refType, current.refID,
			current.ord, current.createdMs); err != nil {
			return err
		}
	}
	return nil
}
