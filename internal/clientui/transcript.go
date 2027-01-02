package clientui

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/protocol"
)

// The transcript model follows ZCode's conversation: a turn starts at the
// user's prompt, the assistant's work (reasoning and tool calls) folds into
// one history block, and only the turn's last assistant text stays outside
// it. Both shells share this model so the two clients cannot drift.

// TranscriptKind is the chrome a transcript row wears.
type TranscriptKind uint8

const (
	// TranscriptUser is the user's own prompt.
	TranscriptUser TranscriptKind = iota
	// TranscriptAssistant is the assistant's markdown reply.
	TranscriptAssistant
	// TranscriptReasoning is the assistant's recorded reasoning: one line
	// that unfolds the whole thought.
	TranscriptReasoning
	// TranscriptTool is one tool call: one summary line that unfolds the
	// call's detail.
	TranscriptTool
)

// TranscriptAttachment is one file a user message carried.
type TranscriptAttachment struct {
	ID   string
	Name string
	Mime string
}

// TranscriptRow is one message or work item inside a turn.
type TranscriptRow struct {
	// ID is the row's stable key: a message ID, a reasoning part or tool
	// call key, so a rebuild keeps the list's place while text streams.
	ID string
	// Kind picks the row's chrome.
	Kind TranscriptKind
	// Text is the prompt, reply, or reasoning body; markdown for an
	// assistant row and plain text for a reasoning row.
	Text string
	// Streaming marks a row whose text still arrives.
	Streaming bool
	// Created is the message's Unix-millisecond timestamp, when it has one.
	Created int64
	// DurationMS is how long a reasoning block's text took to arrive, zero
	// when the wire carried no timing.
	DurationMS int64
	// Attachments are the files a user message carried, in part order.
	Attachments []TranscriptAttachment
	// Command names the command the server expanded a user prompt from,
	// empty for every other message. The stored text is the expansion, so
	// this is the transcript's only record of the `/cmd` the user typed,
	// and the prompt row's badge reads it.
	Command string
	// Automation marks a prompt the scheduler admitted for a scheduled run;
	// the prompt row shows the scheduled-task origin above the bubble.
	Automation bool
	// Card is the tool call's data when Kind is TranscriptTool.
	Card *ToolCard
}

// ToolFamily groups tool calls by the verb the summary speaks and by the
// statistics a folded run counts.
type ToolFamily uint8

const (
	// ToolOther is any tool without a renderer of its own.
	ToolOther ToolFamily = iota
	// ToolShell runs a command.
	ToolShell
	// ToolRead reads a file or directory.
	ToolRead
	// ToolWrite creates or replaces a file.
	ToolWrite
	// ToolEdit changes part of a file.
	ToolEdit
	// ToolSearch searches documentation.
	ToolSearch
	// ToolTodo updates the session's todo list.
	ToolTodo
	// ToolQuestion asks the user.
	ToolQuestion
	// ToolSkill loads a skill.
	ToolSkill
	// ToolSubagent delegates work to a child session.
	ToolSubagent
)

// ToolCard is one tool call: the one-line summary the transcript shows and
// the detail it unfolds.
type ToolCard struct {
	// Family picks the summary verb, icon, and detail renderer.
	Family ToolFamily
	// Tool is the call's tool name as the protocol carries it.
	Tool string
	// Title is the call's short display title, when the protocol carried
	// one.
	Title string
	// Status is the call's state: running, success, failed, or stopped.
	Status string
	// PendingApproval marks a call whose permission ask is still waiting on
	// the user: like ZCode's pendingApproval rows it breaks summary groups.
	PendingApproval bool
	// Error is the failure's message when the call failed.
	Error string
	// DurationMS is the call's wall-clock duration, when recorded.
	DurationMS int64

	// Input is the call's input as pretty JSON, kept for the fallback
	// detail and copying.
	Input string
	// Output is the result's text, attachments named where they sat.
	Output string

	// Command is a shell call's command.
	Command string
	// Path is a file tool's target.
	Path string
	// LineStart and LineEnd are a read call's page, zero when unknown.
	LineStart, LineEnd int
	// Query is a search call's query.
	Query string
	// Name is a skill or subagent name.
	Name string
	// Prompt is a subagent prompt.
	Prompt string
	// Content is a write call's new file body.
	Content string
	// OldString and NewString are an edit call's replacement.
	OldString, NewString string
	// DiffAdded and DiffRemoved count the lines a change adds and removes.
	DiffAdded, DiffRemoved int
	// TodoDone and TodoTotal count the todo list's states.
	TodoDone, TodoTotal int
	// TodoLines are a todo call's items in order.
	TodoLines []TodoLine
	// QuestionPrompts are an ask's prompts in order.
	QuestionPrompts []QuestionPromptCard
	// QuestionAnswers are the prompts' index-aligned answers, from the
	// result's metadata or its text.
	QuestionAnswers [][]string
	// JobID identifies a background shell job started by a bash call.
	JobID string
}

// QuestionPromptCard is one prompt of a question tool call: the header
// chip's text, the question, the option labels, and whether several may be
// chosen.
type QuestionPromptCard struct {
	Header   string
	Question string
	Options  []string
	Multiple bool
}

// TodoLine is one item of a todo list update.
type TodoLine struct {
	// Content is the item's text.
	Content string
	// Status is the item's state: pending, in_progress, completed, or
	// cancelled.
	Status string
}

// Running reports that the call has no terminal fact yet.
func (c *ToolCard) Running() bool { return c.Status == "running" }

// TranscriptTurn is one user prompt and everything the assistant did for it.
type TranscriptTurn struct {
	// ID is the turn's stable key: the prompt's message ID.
	ID string
	// User is the prompt, nil for assistant-only history.
	User *TranscriptRow
	// Work is the reasoning, tool calls, and earlier assistant text, in
	// part order.
	Work []TranscriptRow
	// Text is the finished turn's trailing assistant text, the part that stays
	// outside the folded history; nil while the turn is still running.
	Text *TranscriptRow
	// CopyText is every assistant text segment in this turn, joined in row
	// order, so the reply action copies the whole answer.
	CopyText string
	// Running reports that the turn's execution is still open.
	Running bool
	// Failed reports that the execution failed.
	Failed bool
	// Interrupted reports that the execution was stopped without failing.
	Interrupted bool
	// DurationMS is the turn's wall-clock duration, zero when unknown.
	DurationMS int64
	// DurationKnown reports that DurationMS is an authoritative measurement,
	// including a measured zero, rather than missing wire data.
	DurationKnown bool
	// StartedAt is the turn attempt's start in Unix milliseconds, used to
	// compute the running timer live every frame without waiting on events.
	StartedAt int64
	// Loading reports that the bottom Working indicator is visible for this
	// turn: running, the newest turn, and not blocked by asks or compaction.
	Loading bool
	// UserPreview and AssistantPreview summarize the turn for the query
	// map, whitespace collapsed.
	UserPreview      string
	AssistantPreview string
	// Background is set when the turn was triggered by a background shell or
	// subagent completion notice rather than a typed user prompt.
	Background *TranscriptBackgroundResult
}

// TranscriptBackgroundResult is the compact header of a turn started by a
// background shell or subagent completion. The raw <shell> or <subagent> user
// message is never rendered; a shell's original bash card carries the final
// status and output, while a subagent's output stays in its own child session.
type TranscriptBackgroundResult struct {
	JobID     string
	SessionID string
	Subagent  bool
	Title     string
	Status    string
}

// TranscriptNotice is a system marker between turns, such as compaction.
type TranscriptNotice struct {
	// ID is the marker's stable key.
	ID string
	// Key names the marker's text in the catalog.
	Key string
	// Fallback is the text shown when Key is empty.
	Fallback string
	// Label names the marker's kind, as the navigator and tests read it.
	Label string
	// Running marks a live in-progress notice, which renders the scanning
	// shimmer without the completed icon (the reference's compacting divider).
	Running bool
}

// TranscriptEntry is one row of the transcript: a turn or a notice.
// TranscriptWorktreeMarker is a persistent worktree creation timeline card.
type TranscriptWorktreeMarker struct {
	ID     string
	Path   string
	SHA    string
	Ref    string
	Output string
}

type TranscriptEntry struct {
	// ID is the entry's stable key.
	ID string
	// Turn is set for a conversation turn.
	Turn *TranscriptTurn
	// Notice is set for a system marker.
	Notice *TranscriptNotice
	// Worktree is set for a persistent worktree-creation marker card.
	Worktree *TranscriptWorktreeMarker
}

// BuildTranscript turns one projection into transcript entries, oldest
// first. A turn starts at a user prompt; an assistant message that opens
// the session (a subagent result or a background notice) forms a turn of
// its own. Compaction markers sit where the summary replaced the
// conversation — after the turn that holds their anchor, before the first
// kept turn when the anchor is not held, or in front of everything when
// the whole boundary is out of the window.
func BuildTranscript(proj *clientcore.SessionProjection) []TranscriptEntry {
	if proj == nil {
		return nil
	}
	entries := make([]TranscriptEntry, 0, len(proj.Messages)/2+len(proj.Compactions)+2)
	turns := make([]*TranscriptTurn, 0, len(proj.Messages)/2+1)
	streamingTurns := make(map[string]bool)
	byMessage := map[string]int{} // message ID -> turn index
	pendingTools := make(map[string]bool, len(proj.Permissions))
	for _, request := range proj.Permissions {
		pendingTools[string(request.ToolCallID)] = true
	}
	jobResults := collectShellJobResults(proj.Messages)
	var current *TranscriptTurn
	for _, message := range proj.Messages {
		id := string(message.ID)
		role := string(message.Role)
		if role == "user" {
			if message.Notice.Or("") == protocol.MessageNoticeInterrupt {
				// ZCode's hidden interrupt_marker reminder is model context
				// only: the turn's original prompt and timing carry it.
				continue
			}
			if _, queued := proj.QueuedInbox(message.ID); queued {
				// A prompt still waiting in the queue shows in the composer's
				// queue panel, not the conversation: it appears here only
				// once its delivery begins.
				continue
			}
			if message.Notice.Or("") == protocol.MessageNoticeJobNotification {
				meta := message.Metadata.Or(nil)
				jobID := meta["jobID"]
				title := message.Description.Or("")
				if title == "" {
					title = jobID
				}
				current = &TranscriptTurn{
					ID: id,
					Background: &TranscriptBackgroundResult{
						JobID:  jobID,
						Title:  title,
						Status: meta["status"],
					},
				}
				turns = append(turns, current)
				entries = append(entries, TranscriptEntry{ID: id, Turn: current})
				byMessage[id] = len(entries) - 1
				continue
			}
			if subagentTurn := subagentNoticeTurn(message); subagentTurn != nil {
				current = subagentTurn
				turns = append(turns, current)
				entries = append(entries, TranscriptEntry{ID: id, Turn: current})
				byMessage[id] = len(entries) - 1
				continue
			}
			current = &TranscriptTurn{ID: id}
			turns = append(turns, current)
			entries = append(entries, TranscriptEntry{ID: id, Turn: current})
			byMessage[id] = len(entries) - 1
			source := proj.CommandSources[message.ID]
			command := source
			automation := false
			if strings.HasPrefix(source, clientcore.AutomationSourcePrefix) {
				command = ""
				automation = true
			}
			current.User = &TranscriptRow{
				ID:          id,
				Kind:        TranscriptUser,
				Text:        message.Text,
				Created:     message.Created,
				Attachments: transcriptAttachments(message.Attachments),
				Command:     command,
				Automation:  automation,
			}
			current.UserPreview = transcriptPreview(message.Text)
			continue
		}
		if role != "assistant" {
			continue
		}
		if current == nil || (current.User == nil && (current.Text != nil || len(current.Work) > 0)) {
			// An assistant message that opens the session (a subagent result
			// or a background notice) is a turn of its own; only a prompt
			// gathers following assistant messages into one turn.
			current = &TranscriptTurn{ID: id}
			turns = append(turns, current)
			entries = append(entries, TranscriptEntry{ID: id, Turn: current})
		}
		byMessage[id] = len(entries) - 1
		text := message.Text
		streaming := string(message.Status) == "streaming"
		if proj.Streaming != nil && proj.Streaming.MessageID == message.ID {
			text = proj.Streaming.Text
		}
		liveReasoning := ""
		if proj.Streaming != nil && proj.Streaming.MessageID == message.ID {
			liveReasoning = proj.Streaming.Reasoning.Or("")
		}
		liveIsSeparate := false
		if strings.TrimSpace(liveReasoning) != "" {
			liveIsSeparate = true
			for _, part := range message.Reasoning {
				if strings.TrimSpace(part.Text) == strings.TrimSpace(liveReasoning) {
					liveIsSeparate = false
					break
				}
			}
		}
		for i, part := range message.Reasoning {
			if strings.TrimSpace(part.Text) == "" {
				continue
			}
			current.Work = append(current.Work, TranscriptRow{
				ID:         id + ":rsn:" + strconv.Itoa(i),
				Kind:       TranscriptReasoning,
				Text:       part.Text,
				Created:    message.Created,
				DurationMS: part.DurationMs.Or(0),
			})
		}
		if liveIsSeparate {
			// Reasoning arrives through the live stream before the completed
			// message carries its recorded parts. When no parts are recorded yet
			// it takes index 0's key so the row keeps its identity on completion;
			// a snapshot carrying both appends the unrecorded tail without a key
			// collision. Once text streams the thought has ended.
			index := len(message.Reasoning)
			current.Work = append(current.Work, TranscriptRow{
				ID:        id + ":rsn:" + strconv.Itoa(index),
				Kind:      TranscriptReasoning,
				Text:      liveReasoning,
				Streaming: strings.TrimSpace(text) == "",
				Created:   message.Created,
			})
		}
		if text != "" || len(message.Attachments) > 0 {
			// Text arrives before the step's tool calls in the wire stream;
			// keeping it here puts prose between calls where it was written.
			// An empty streaming text has no visible row and creates no spacing.
			current.Work = append(current.Work, TranscriptRow{
				ID:          id,
				Kind:        TranscriptAssistant,
				Text:        text,
				Streaming:   streaming,
				Created:     message.Created,
				Attachments: transcriptAttachments(message.Attachments),
			})
			// The preview covers every assistant text of the turn, joined in
			// row order as CopyText is (the reference builds the hover's
			// reply preview over the turn's whole text, not its last part).
			if text != "" {
				if current.CopyText != "" {
					current.CopyText += "\n\n"
				}
				current.CopyText += text
				current.AssistantPreview = transcriptPreview(current.CopyText)
			}
		}
		if streaming {
			streamingTurns[current.ID] = true
		}
		for _, call := range message.ToolCalls {
			card := buildToolCard(call)
			card.PendingApproval = pendingTools[call.ToolCallID]
			if card.Family == ToolShell && card.JobID != "" {
				if result, ok := jobResults[card.JobID]; ok {
					card.Output = result.output
					switch result.status {
					case "error":
						card.Status = string(protocol.ToolCallStatusFailed)
					case "completed":
						card.Status = string(protocol.ToolCallStatusSuccess)
					}
				}
			}
			// The todo tool's capsule above the composer is its only
			// surface: the reference hides the stream's todo cards behind
			// its messageStreamShowTodos setting, which this client does
			// not carry (ToolCallBlocks.tsx:289-291), so the row never
			// builds.
			if card.Family == ToolTodo {
				continue
			}
			current.Work = append(current.Work, TranscriptRow{
				ID:      id + ":tool:" + call.ToolCallID,
				Kind:    TranscriptTool,
				Created: message.Created,
				Card:    card,
			})
		}
	}

	// Turn lifecycle comes from the per-turn durable timing facts when the
	// server supplied them. Fallback for synthetic fixtures and promptless
	// turns keeps message-streaming flags and the newest execution's state on
	// the last prompted turn (so a trailing notice never steals Running).
	nowMS := time.Now().UnixMilli()
	execTurn := -1
	lastTurn := -1
	for i, turn := range turns {
		lastTurn = i
		if turn.User != nil {
			execTurn = i
		}
	}
	if execTurn < 0 {
		execTurn = lastTurn
	}
	for i, turn := range turns {
		var timing protocol.TurnTiming
		hasTiming := false
		if turn.User != nil || turn.Background != nil {
			timing, hasTiming = proj.TurnTimings[turn.ID]
		}
		if hasTiming {
			turn.Running = timing.Status == protocol.ExecutionStatusRunning
			turn.Failed = timing.Status == protocol.ExecutionStatusFailed
			turn.Interrupted = timing.Status == protocol.ExecutionStatusInterrupted
			turn.StartedAt = timing.Started
			if turn.Running && plausibleEpoch(timing.Started) {
				turn.DurationMS = maxInt64(0, nowMS-timing.Started)
				turn.DurationKnown = true
			} else if !turn.Running {
				if ended, ok := timing.Ended.Get(); ok && ended >= timing.Started {
					turn.DurationMS = ended - timing.Started
					turn.DurationKnown = true
				}
			}
			continue
		}
		turn.Running = streamingTurns[turn.ID]
		if i == execTurn && proj.Execution != nil {
			exec := proj.Execution
			switch string(exec.Status) {
			case "running":
				turn.Running = true
			case "failed":
				turn.Failed = true
			case "interrupted":
				turn.Interrupted = true
			}
			if plausibleEpoch(exec.Started) {
				switch string(exec.Status) {
				case "running":
					turn.StartedAt = exec.Started
					turn.DurationMS = maxInt64(0, nowMS-exec.Started)
					turn.DurationKnown = true
				default:
					if _, ok := exec.Ended.Get(); ok {
						turn.DurationMS = executionDuration(exec)
						turn.DurationKnown = true
					}
				}
			}
		}
		if !turn.DurationKnown {
			if ms := turnSpan(turn); ms > 0 {
				turn.DurationMS = ms
				turn.DurationKnown = true
			}
		}
	}

	// Only a turn that has stopped running lifts its trailing assistant text
	// out of the work into the standalone reply. While running every text row
	// keeps its place in Work in row order, so a step's preamble never jumps
	// out of Work and back in as the next tool or text arrives (ZCode keeps all
	// running segment rows inside the open history flow). A finished turn's
	// last text stays outside the folded work.
	for _, turn := range turns {
		if turn.Running || len(turn.Work) == 0 {
			continue
		}
		last := turn.Work[len(turn.Work)-1]
		if last.Kind != TranscriptAssistant {
			continue
		}
		turn.Work = turn.Work[:len(turn.Work)-1]
		turn.Text = &last
	}

	// Bottom Working visibility follows ZCode's shouldShowTurnChatLoading:
	// only on the newest turn, while its turn is running, and hidden while a
	// permission/question ask waits or a compaction is running. Running itself
	// stays true through asks and compaction, keeping the process expanded.
	blockedLoading := len(proj.Permissions) > 0 || len(proj.Questions) > 0 || proj.Compacting != nil
	for i, turn := range turns {
		turn.Loading = turn.Running && i == lastTurn && !blockedLoading
	}

	// A compaction marker sits where the compaction ran: before the first
	// turn whose newest message is at or after the compaction record's
	// created time, or after the last turn when it ran after every exchange.
	// A record without a usable timestamp falls back to the summarized
	// boundary so older fixtures and logs still render.
	type insertion struct {
		index  int
		after  bool
		notice TranscriptEntry
	}
	var insertions []insertion
	var front []TranscriptEntry
	for _, compaction := range proj.Compactions {
		status := compaction.Status.Or(protocol.CompactionStatusCompleted)
		if status == protocol.CompactionStatusRunning {
			continue
		}
		key, fallback, label := "transcript.compacted", "Context compressed", "Compaction"
		if status == protocol.CompactionStatusFailed {
			key, fallback, label = "transcript.compactionFailed", "Compaction failed", "Compaction failed"
		}
		notice := TranscriptEntry{
			ID: "cmp:" + string(compaction.ID),
			Notice: &TranscriptNotice{
				ID:       "cmp:" + string(compaction.ID),
				Key:      key,
				Fallback: fallback,
				Label:    label,
			},
		}
		if compaction.Created > 0 {
			position := len(entries)
			for i := range entries {
				if entries[i].Turn != nil && turnEndCreated(entries[i].Turn) >= compaction.Created {
					position = i
					break
				}
			}
			switch {
			case len(entries) == 0:
				front = append(front, notice)
			case position >= len(entries):
				insertions = append(insertions, insertion{index: len(entries) - 1, after: true, notice: notice})
			default:
				insertions = append(insertions, insertion{index: position, notice: notice})
			}
			continue
		}
		if index, ok := byMessage[string(compaction.SummarizedThroughMessageID)]; ok {
			insertions = append(insertions, insertion{index: index, after: true, notice: notice})
		} else if index, ok := byMessage[string(compaction.FirstKeptMessageID)]; ok {
			insertions = append(insertions, insertion{index: index, notice: notice})
		} else {
			front = append(front, notice)
		}
	}
	if len(insertions) > 0 || len(front) > 0 {
		laid := make([]TranscriptEntry, 0, len(entries)+len(insertions)+len(front)+1)
		laid = append(laid, front...)
		for index, entry := range entries {
			for _, ins := range insertions {
				if ins.index == index && !ins.after {
					laid = append(laid, ins.notice)
				}
			}
			laid = append(laid, entry)
			for _, ins := range insertions {
				if ins.index == index && ins.after {
					laid = append(laid, ins.notice)
				}
			}
		}
		entries = laid
	}
	if len(proj.WorktreeMarkers) > 0 {
		markers := make([]TranscriptEntry, 0, len(proj.WorktreeMarkers))
		for i := range proj.WorktreeMarkers {
			m := proj.WorktreeMarkers[i]
			markers = append(markers, TranscriptEntry{
				ID: "wtm:" + itoa(int(m.Seq)) + ":" + m.WorktreePath,
				Worktree: &TranscriptWorktreeMarker{
					ID: "wtm-" + itoa(int(m.Seq)), Path: m.WorktreePath, SHA: m.Sha, Ref: m.Ref.Or(""), Output: m.Output.Or(""),
				},
			})
		}
		entries = append(markers, entries...)
	}
	if proj.Compacting != nil {
		entries = append(entries, TranscriptEntry{
			ID: "cmp:active",
			Notice: &TranscriptNotice{
				ID:       "cmp:active",
				Key:      "transcript.compacting",
				Fallback: "Compressing context",
				Label:    "Compaction",
				Running:  true,
			},
		})
	}
	return entries
}

// turnEndCreated is the newest message timestamp the turn carries, used to
// place a compaction marker at the point in time it ran.
func turnEndCreated(turn *TranscriptTurn) int64 {
	if turn == nil {
		return 0
	}
	end := int64(0)
	if turn.User != nil && turn.User.Created > end {
		end = turn.User.Created
	}
	for _, row := range turn.Work {
		if row.Created > end {
			end = row.Created
		}
	}
	if turn.Text != nil && turn.Text.Created > end {
		end = turn.Text.Created
	}
	return end
}

// executionDuration is one execution's wall-clock time, zero while open.
func executionDuration(exec *clientcore.ExecutionState) int64 {
	ended, ok := exec.Ended.Get()
	if !ok || ended < exec.Started {
		return 0
	}
	return ended - exec.Started
}

// plausibleEpoch reports whether a timestamp can be a real Unix-millisecond
// wall clock: fixtures and cleared rows carry tiny values, which must not
// turn into a fifty-year running time.
func plausibleEpoch(ms int64) bool {
	return ms >= 946_684_800_000 // 2000-01-01
}

// maxInt64 returns the larger of two int64s.
func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// turnSpan is the gap between a prompt and the turn's last message, the
// fallback duration for history the execution no longer describes.
func turnSpan(turn *TranscriptTurn) int64 {
	if turn.User == nil || turn.User.Created <= 0 {
		return 0
	}
	end := int64(0)
	if turn.Text != nil && turn.Text.Created > end {
		end = turn.Text.Created
	}
	for _, row := range turn.Work {
		if row.Created > end {
			end = row.Created
		}
	}
	if end <= turn.User.Created {
		return 0
	}
	return end - turn.User.Created
}

// transcriptAttachments copies one message's attachments for the bubble.
func transcriptAttachments(attachments []clientcore.Attachment) []TranscriptAttachment {
	if len(attachments) == 0 {
		return nil
	}
	out := make([]TranscriptAttachment, 0, len(attachments))
	for _, attachment := range attachments {
		out = append(out, TranscriptAttachment{
			ID:   string(attachment.ID),
			Name: attachment.Filename,
			Mime: attachment.Mime,
		})
	}
	return out
}

// transcriptPreview builds a hover preview the reference's
// buildPreviewText does: whitespace folded, at most two paragraphs (runs
// of two or more newlines break one), capped at 220 characters and ended
// with "..." past that.
func transcriptPreview(text string) string {
	const (
		maxChars      = TranscriptPreviewChars
		maxParagraphs = TranscriptPreviewParagraphs
	)
	var out []rune
	paragraphs, whitespace, newlines := 1, false, 0
	for _, r := range text {
		if unicode.IsSpace(r) {
			whitespace = true
			if r == '\n' {
				newlines++
			}
			continue
		}
		if whitespace && len(out) > 0 {
			if newlines >= 2 {
				if paragraphs >= maxParagraphs {
					break
				}
				paragraphs++
				out = append(out, '\n')
			} else {
				out = append(out, ' ')
			}
		}
		whitespace, newlines = false, 0
		out = append(out, r)
		if len(out) > maxChars {
			break
		}
	}
	if len(out) <= maxChars {
		return string(out)
	}
	// truncatePreview: maxChars-3 characters, trailing whitespace trimmed,
	// then the ellipsis.
	end := maxChars - 3
	for end > 0 && unicode.IsSpace(out[end-1]) {
		end--
	}
	return string(out[:end]) + "..."
}

// buildToolCard derives one call's summary and detail fields. The wire
// carries no display title, so the fields come from the model's own input.
type shellJobResult struct {
	status string
	output string
}

// collectShellJobResults indexes shell job completion notices by job ID so
// the original bash tool cards can display the terminal result in place.
func collectShellJobResults(messages []protocol.Message) map[string]shellJobResult {
	out := map[string]shellJobResult{}
	for _, message := range messages {
		if message.Notice.Or("") != protocol.MessageNoticeJobNotification {
			continue
		}
		meta := message.Metadata.Or(nil)
		jobID := meta["jobID"]
		if jobID == "" {
			continue
		}
		body := shellNotificationBody(message.Text)
		if body == "" {
			body = message.Text
		}
		out[jobID] = shellJobResult{status: meta["status"], output: body}
	}
	return out
}

// shellNotificationBody extracts the inner text of a `<shell ...>\n...\n</shell>`
// note without exposing its XML envelope to the tool card.
func shellNotificationBody(text string) string {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "<shell ") {
		return ""
	}
	firstNewline := strings.IndexByte(trimmed, '\n')
	if firstNewline < 0 || !strings.HasSuffix(trimmed, "</shell>") {
		return ""
	}
	return strings.TrimSpace(trimmed[firstNewline+1 : len(trimmed)-len("</shell>")])
}

func subagentNoticeTurn(message protocol.Message) *TranscriptTurn {
	id := string(message.ID)
	if message.Notice.Or("") == protocol.MessageNoticeSubagentNotification {
		meta := message.Metadata.Or(nil)
		childID := meta["sessionID"]
		title := message.Description.Or("")
		if title == "" {
			title = childID
		}
		return &TranscriptTurn{
			ID: id,
			Background: &TranscriptBackgroundResult{
				SessionID: childID,
				Subagent:  true,
				Title:     title,
				Status:    meta["status"],
			},
		}
	}
	if message.Notice.Or("") != "" {
		return nil
	}
	childID, state, desc, ok := legacySubagentNotice(message.Text)
	if !ok {
		return nil
	}
	title := desc
	if title == "" {
		title = childID
	}
	return &TranscriptTurn{
		ID: id,
		Background: &TranscriptBackgroundResult{
			SessionID: childID,
			Subagent:  true,
			Title:     title,
			Status:    state,
		},
	}
}

// legacySubagentNotice recognizes a background subagent completion note
// persisted before subagent_notification notices carried a notice field, so
// old sessions also stop rendering child output as a user bubble.
func legacySubagentNotice(text string) (id, state, desc string, ok bool) {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "<subagent ") || !strings.HasSuffix(trimmed, "</subagent>") {
		return "", "", "", false
	}
	tok, err := xml.NewDecoder(strings.NewReader(trimmed)).Token()
	if err != nil {
		return "", "", "", false
	}
	start, isStart := tok.(xml.StartElement)
	if !isStart || start.Name.Local != "subagent" {
		return "", "", "", false
	}
	hasState := false
	for _, attr := range start.Attr {
		switch attr.Name.Local {
		case "id":
			id = attr.Value
		case "state":
			state = attr.Value
			hasState = true
		case "description":
			desc = attr.Value
		}
	}
	if id == "" || !hasState {
		return "", "", "", false
	}
	return id, state, desc, true
}

func buildToolCard(call clientcore.ToolCall) *ToolCard {
	card := &ToolCard{
		Family:     toolFamily(call.Tool),
		Tool:       call.Tool,
		Title:      call.Title.Or(""),
		Status:     string(call.Status),
		Error:      call.Error.Value.Message,
		Output:     toolOutputText(call.Content),
		DurationMS: call.DurationMs.Or(0),
	}
	fields := map[string]any{}
	if input, ok := call.Input.Get(); ok && len(input) > 0 {
		if pretty, err := json.MarshalIndent(input, "", "  "); err == nil {
			card.Input = string(pretty)
		}
		if raw, err := json.Marshal(input); err == nil {
			_ = json.Unmarshal(raw, &fields)
		}
	}
	if metadata, ok := call.Metadata.Get(); ok {
		if raw, present := metadata["jobID"]; present {
			_ = json.Unmarshal(raw, &card.JobID)
		}
	}
	card.Command = stringField(fields, "command")
	card.Path = stringField(fields, "path")
	card.Query = firstString(fields, "query", "q", "pattern")
	card.Name = firstString(fields, "name", "skill", "agent", "agentType", "description")
	card.Prompt = stringField(fields, "prompt")
	card.Content = stringField(fields, "content")
	card.OldString = stringField(fields, "oldString")
	card.NewString = stringField(fields, "newString")
	if offset := intField(fields, "offset"); offset > 0 {
		card.LineStart = offset
	}
	if limit := intField(fields, "limit"); limit > 0 && card.LineStart > 0 {
		card.LineEnd = card.LineStart + limit - 1
	}
	switch card.Family {
	case ToolEdit:
		card.DiffAdded, card.DiffRemoved = diffStat(card.OldString, card.NewString)
	case ToolWrite:
		card.DiffAdded = countLines(card.Content)
	case ToolRead:
		card.LineStart, card.LineEnd = readPage(card.Output, card.LineStart, card.LineEnd)
	}
	if card.Family == ToolTodo {
		card.TodoDone, card.TodoTotal = todoCounts(fields)
		card.TodoLines = todoLines(fields)
	}
	if card.Family == ToolQuestion {
		card.QuestionPrompts = questionPrompts(fields)
		card.QuestionAnswers = questionAnswers(call, card.Output, len(card.QuestionPrompts))
	}
	return card
}

// toolFamily maps a tool name to its renderer.
func toolFamily(name string) ToolFamily {
	switch name {
	case "bash":
		return ToolShell
	case "read":
		return ToolRead
	case "write":
		return ToolWrite
	case "edit":
		return ToolEdit
	case "docs_search":
		return ToolSearch
	case "todo":
		return ToolTodo
	case "question":
		return ToolQuestion
	case "skill":
		return ToolSkill
	case "task":
		return ToolSubagent
	}
	return ToolOther
}

// stringField reads one string field from a tool input.
func stringField(fields map[string]any, key string) string {
	value, _ := fields[key].(string)
	return value
}

// firstString reads the first non-empty string among keys.
func firstString(fields map[string]any, keys ...string) string {
	for _, key := range keys {
		if value := stringField(fields, key); value != "" {
			return value
		}
	}
	return ""
}

// intField reads one number field from a tool input.
func intField(fields map[string]any, key string) int {
	switch value := fields[key].(type) {
	case float64:
		return int(value)
	case int:
		return value
	}
	return 0
}

// countLines counts a text's lines.
func countLines(text string) int {
	if text == "" {
		return 0
	}
	return strings.Count(text, "\n") + 1
}

// readPage recovers a read call's page from its result header, which names
// the lines the call returned.
func readPage(output string, start, end int) (int, int) {
	if !strings.HasPrefix(output, "Read file ") {
		return start, end
	}
	header, _, _ := strings.Cut(output, "\n")
	index := strings.Index(header, "lines ")
	if index < 0 {
		return start, end
	}
	var pageStart, pageEnd int
	if _, err := fmt.Sscanf(header[index:], "lines %d-%d", &pageStart, &pageEnd); err == nil {
		return pageStart, pageEnd
	}
	return start, end
}

// todoCounts counts a todo call's total and completed items.
func todoCounts(fields map[string]any) (done, total int) {
	items, _ := fields["todos"].([]any)
	if items == nil {
		items, _ = fields["items"].([]any)
	}
	for _, item := range items {
		record, ok := item.(map[string]any)
		if !ok {
			continue
		}
		total++
		if status := stringField(record, "status"); status == "completed" || status == "done" {
			done++
		}
	}
	return done, total
}

// questionPrompts reads an ask's prompts in order: header, question,
// option labels, and the multi-select flag.
func questionPrompts(fields map[string]any) []QuestionPromptCard {
	questions, _ := fields["questions"].([]any)
	prompts := make([]QuestionPromptCard, 0, len(questions))
	for _, item := range questions {
		record, ok := item.(map[string]any)
		if !ok {
			continue
		}
		prompt := QuestionPromptCard{
			Header:   stringField(record, "header"),
			Question: stringField(record, "question"),
			Multiple: boolField(record, "multiple"),
		}
		if prompt.Question == "" {
			prompt.Question = prompt.Header
		}
		options, _ := record["options"].([]any)
		for _, raw := range options {
			choice, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if label := stringField(choice, "label"); label != "" {
				prompt.Options = append(prompt.Options, label)
			}
		}
		prompts = append(prompts, prompt)
	}
	if len(prompts) == 0 {
		return nil
	}
	return prompts
}

// questionAnswers recovers the prompts' answers: the result metadata's
// index-aligned arrays when the call recorded them, else the answered text
// the result carries, for calls that completed before the field existed.
func questionAnswers(call clientcore.ToolCall, output string, prompts int) [][]string {
	if metadata, ok := call.Metadata.Get(); ok {
		if raw, ok := metadata["answers"]; ok {
			var answers [][]string
			if err := json.Unmarshal(raw, &answers); err == nil && answers != nil {
				return answers
			}
		}
	}
	return answersFromOutput(output, prompts)
}

// answersFromOutput recovers the answers from a question result's text —
// the `User has answered your questions: "q"="a", …` shape, its strings
// quoted so an answer may hold the separators — for older results.
func answersFromOutput(output string, prompts int) [][]string {
	const prefix = "User has answered your questions: "
	start := strings.Index(output, prefix)
	if start < 0 {
		return nil
	}
	rest := output[start+len(prefix):]
	answers := make([][]string, 0, prompts)
	for {
		question, size, ok := scanQuoted(rest)
		if !ok {
			return nil
		}
		_ = question
		rest = rest[size:]
		if !strings.HasPrefix(rest, "=") {
			return nil
		}
		rest = rest[len("="):]
		answer, size, ok := scanQuoted(rest)
		if !ok {
			return nil
		}
		rest = rest[size:]
		answers = append(answers, []string{answer})
		if strings.HasPrefix(rest, ", ") {
			rest = rest[len(", "):]
			continue
		}
		break
	}
	if len(answers) == 0 {
		return nil
	}
	return answers
}

// scanQuoted reads one quoted string at the front of s, escapes and all.
func scanQuoted(s string) (string, int, bool) {
	if !strings.HasPrefix(s, `"`) {
		return "", 0, false
	}
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '"':
			value, err := strconv.Unquote(s[:i+1])
			if err != nil {
				return "", 0, false
			}
			return value, i + 1, true
		}
	}
	return "", 0, false
}

// boolField reads one boolean field from a tool input.
func boolField(fields map[string]any, key string) bool {
	value, _ := fields[key].(bool)
	return value
}

// todoLines reads a todo call's items in order.
func todoLines(fields map[string]any) []TodoLine {
	items, _ := fields["todos"].([]any)
	if items == nil {
		items, _ = fields["items"].([]any)
	}
	lines := make([]TodoLine, 0, len(items))
	for _, item := range items {
		record, ok := item.(map[string]any)
		if !ok {
			continue
		}
		content := firstString(record, "content", "text", "title")
		if content == "" {
			continue
		}
		lines = append(lines, TodoLine{Content: content, Status: stringField(record, "status")})
	}
	return lines
}

// toolOutputText joins a result's text parts, naming attachments where
// they sat.
func toolOutputText(parts []clientcore.ToolContent) string {
	var out []string
	for _, part := range parts {
		if text := part.Text.Or(""); text != "" {
			out = append(out, text)
			continue
		}
		if id := part.AttachmentID.Or(""); id != "" {
			out = append(out, "["+part.Name.Or("attachment")+" — "+part.Mime.Or("file")+"]")
		}
	}
	return strings.Join(out, "\n")
}

// TranscriptWorkGroup is one entry of a turn's work history: a single row,
// or a run of consecutive reasoning and tool rows the transcript folds
// into one summary line.
type TranscriptWorkGroup struct {
	// Key is the group's stable key.
	Key string
	// Rows are the grouped rows, one for a single row.
	Rows []TranscriptRow
}

// TranscriptWorkStats counts a folded group's work for its summary line.
type TranscriptWorkStats struct {
	// Explore, Run, and Change count tool calls by family.
	Explore, Run, Change int
	// Unresolved counts change calls with no path.
	Unresolved int
	// Files are the distinct changed paths.
	Files []string
	// Reasoning counts the group's reasoning rows.
	Reasoning int
}

// GroupTranscriptWork folds consecutive reasoning and tool rows into
// summary groups; any other row, and a tool family without a summary verb,
// breaks the run. A group of one renders as its own row.
func GroupTranscriptWork(rows []TranscriptRow) []TranscriptWorkGroup {
	groups := make([]TranscriptWorkGroup, 0, len(rows))
	var current *TranscriptWorkGroup
	flush := func() {
		if current != nil {
			groups = append(groups, *current)
			current = nil
		}
	}
	for _, row := range rows {
		if !groupable(row) {
			flush()
			groups = append(groups, TranscriptWorkGroup{Key: row.ID, Rows: []TranscriptRow{row}})
			continue
		}
		if current == nil {
			current = &TranscriptWorkGroup{Key: row.ID}
		}
		current.Rows = append(current.Rows, row)
	}
	flush()
	return groups
}

// groupable reports whether a row joins a folded run.
func groupable(row TranscriptRow) bool {
	if row.Kind == TranscriptReasoning {
		return true
	}
	if row.Kind != TranscriptTool || row.Card == nil || row.Card.PendingApproval {
		return false
	}
	switch row.Card.Family {
	case ToolRead, ToolSearch, ToolShell, ToolEdit, ToolWrite:
		return true
	}
	return false
}

// Stats counts a group's work for its summary line.
func (g TranscriptWorkGroup) Stats() TranscriptWorkStats {
	var stats TranscriptWorkStats
	seen := map[string]bool{}
	for _, row := range g.Rows {
		if row.Kind == TranscriptReasoning {
			stats.Reasoning++
			continue
		}
		card := row.Card
		if card == nil {
			continue
		}
		switch card.Family {
		case ToolRead, ToolSearch:
			stats.Explore++
		case ToolShell:
			stats.Run++
		case ToolEdit, ToolWrite:
			if card.Path == "" {
				stats.Unresolved++
				continue
			}
			if !seen[card.Path] {
				seen[card.Path] = true
				stats.Files = append(stats.Files, card.Path)
			}
		}
	}
	stats.Change = len(stats.Files)
	return stats
}

// diffStat counts the lines a replacement adds and removes. A line-based
// longest-common-subsequence keeps unchanged lines out of both counts.
func diffStat(before, after string) (added, removed int) {
	a, b := splitLines(before), splitLines(after)
	if len(a)*len(b) > 4_000_000 {
		// A pathological pair falls back to whole-block counts.
		return len(b), len(a)
	}
	dp := make([][]int32, len(a)+1)
	for i := range dp {
		dp[i] = make([]int32, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}
	same := int(dp[0][0])
	return len(b) - same, len(a) - same
}

// splitLines splits a text into lines, keeping a trailing newline from
// inventing an empty last line.
func splitLines(text string) []string {
	if text == "" {
		return nil
	}
	text = strings.TrimSuffix(text, "\n")
	if text == "" {
		return []string{""}
	}
	return strings.Split(text, "\n")
}
