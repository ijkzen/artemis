package ui

import (
	"encoding/json"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// TranscriptKind is the chrome a transcript row wears.
type TranscriptKind uint8

const (
	// TranscriptUser is the user's own prompt.
	TranscriptUser TranscriptKind = iota
	// TranscriptAssistant is the assistant's markdown reply.
	TranscriptAssistant
	// TranscriptSystem is a marker: compaction, revert, restart.
	TranscriptSystem
	// TranscriptReasoning is the assistant's recorded reasoning: a collapsed
	// block the user opens.
	TranscriptReasoning
	// TranscriptToolCard is one tool call: a collapsed card the user opens
	// for the input and the result.
	TranscriptToolCard
)

// TranscriptRow is one turn the transcript shows. Rows are keyed by a stable
// ID — a message ID, a reasoning-part or tool-call key, or a synthetic
// marker ID — so virtualization keeps its place across prepends and
// streaming appends.
type TranscriptRow struct {
	// ID is the row's stable key.
	ID string
	// Kind picks the row's chrome.
	Kind TranscriptKind
	// Text is the prompt, reply, or reasoning body; markdown for an
	// assistant or reasoning row.
	Text string
	// Streaming marks a row whose text still arrives.
	Streaming bool
	// Mine marks the user's own turns.
	Mine bool
	// Label is the small caption above the row.
	Label string
	// Key names a system marker's message in the catalog; Text is the
	// fallback when it is empty.
	Key string
	// Card is the tool call's data when Kind is TranscriptToolCard.
	Card *ToolCard
}

// ToolCard is one tool call the transcript shows: the one-line summary and,
// opened, the input and the result or the failure.
type ToolCard struct {
	// Tool is the call's tool name.
	Tool string
	// Title is the call's short display title, when the protocol carried
	// one.
	Title string
	// Status is the call's state: running, success, or failed.
	Status string
	// Input is the call's input as pretty JSON. Empty when the call carries
	// none.
	Input string
	// Output is the result's text, its attachment parts named. Empty until a
	// terminal fact records the result.
	Output string
	// Error is the failure's message when the call failed.
	Error string
	// DurationMS is the call's wall-clock duration, when a terminal fact
	// recorded one.
	DurationMS int64
}

// Headline is the card's one-line summary: the tool, its title or input
// preview, its state, and its duration.
func (c *ToolCard) Headline(ctx *ui.Context) string {
	name := c.Title
	if name == "" {
		name = c.Tool
	}
	line := c.Tool + " — " + name
	switch c.Status {
	case "success":
		line += " — " + msg(ctx, "transcript.tool.success", nil)
	case "failed":
		line += " — " + msg(ctx, "transcript.tool.failed", nil)
	default:
		line += " — " + msg(ctx, "transcript.tool.running", nil)
	}
	if c.DurationMS > 0 {
		line += " · " + toolDuration(c.DurationMS)
	}
	return line
}

// toolDuration is a call's duration in the card's unit.
func toolDuration(ms int64) string {
	switch {
	case ms >= 60_000:
		return itoa(int(ms/60_000)) + "m " + itoa(int((ms%60_000)/1000)) + "s"
	case ms >= 1000:
		return itoa(int(ms/1000)) + "s"
	}
	return itoa(int(ms)) + "ms"
}

// transcriptRows turns one session projection into transcript rows, oldest
// first. An assistant message lays out in part order: its recorded
// reasoning, its tool calls, its text.
func transcriptRows(proj *clientcore.SessionProjection) []TranscriptRow {
	// Each compaction marker sits where the summary replaced the
	// conversation — after the summarized-through message's rows, before
	// the first kept one. A message the client no longer holds (past the
	// projection's bound) cannot carry the marker's after-anchor, so the
	// marker goes before the first kept message it still holds, or in front
	// of everything when the whole boundary is out of the window.
	after := map[string][]TranscriptRow{}
	before := map[string][]TranscriptRow{}
	var front []TranscriptRow
	held := make(map[string]bool, len(proj.Messages))
	for _, message := range proj.Messages {
		held[string(message.ID)] = true
	}
	for _, compaction := range proj.Compactions {
		row := TranscriptRow{
			ID:    "cmp:" + string(compaction.ID),
			Kind:  TranscriptSystem,
			Text:  "Conversation compacted; later turns start from the summary.",
			Key:   "transcript.compacted",
			Label: "Compaction",
		}
		switch {
		case held[string(compaction.SummarizedThroughMessageID)]:
			after[string(compaction.SummarizedThroughMessageID)] =
				append(after[string(compaction.SummarizedThroughMessageID)], row)
		case held[string(compaction.FirstKeptMessageID)]:
			before[string(compaction.FirstKeptMessageID)] =
				append(before[string(compaction.FirstKeptMessageID)], row)
		default:
			front = append(front, row)
		}
	}
	rows := make([]TranscriptRow, 0, len(proj.Messages)+len(proj.Compactions)+2)
	rows = append(rows, front...)
	for _, message := range proj.Messages {
		rows = append(rows, before[string(message.ID)]...)
		switch string(message.Role) {
		case "user":
			rows = append(rows, TranscriptRow{
				ID:    string(message.ID),
				Kind:  TranscriptUser,
				Text:  message.Text,
				Mine:  true,
				Label: "You",
			})
		case "assistant":
			text := message.Text
			streaming := string(message.Status) == "streaming"
			if proj.Streaming != nil && proj.Streaming.MessageID == message.ID {
				text = proj.Streaming.Text
			}
			for i, part := range message.Reasoning {
				rows = append(rows, TranscriptRow{
					ID:    string(message.ID) + ":rsn:" + itoa(i),
					Kind:  TranscriptReasoning,
					Text:  part.Text,
					Label: "Reasoning",
				})
			}
			for _, call := range message.ToolCalls {
				rows = append(rows, toolCardRow(string(message.ID), call))
			}
			if text != "" || streaming {
				rows = append(rows, TranscriptRow{
					ID:        string(message.ID),
					Kind:      TranscriptAssistant,
					Text:      text,
					Streaming: streaming,
					Label:     "Artemis",
				})
			}
		}
		rows = append(rows, after[string(message.ID)]...)
	}
	if proj.Revert != nil {
		rows = append(rows, TranscriptRow{
			ID:    "rev:" + string(proj.Revert.SnapshotID),
			Kind:  TranscriptSystem,
			Text:  "A revert is staged; commit or cancel it from the banner.",
			Key:   "transcript.revert",
			Label: "Revert",
		})
	}
	return rows
}

// toolCardRow builds one call's card row, keyed by its stable call ID.
func toolCardRow(messageID string, call clientcore.ToolCall) TranscriptRow {
	card := &ToolCard{
		Tool:       call.Tool,
		Status:     string(call.Status),
		Title:      call.Title.Or(""),
		Output:     toolOutput(call.Content),
		Error:      call.Error.Value.Message,
		DurationMS: call.DurationMs.Or(0),
	}
	if input, ok := call.Input.Get(); ok && len(input) > 0 {
		// The input shows verbatim, pretty-printed; the map's values are the
		// raw JSON the model sent.
		if pretty, err := json.MarshalIndent(input, "", "  "); err == nil {
			card.Input = string(pretty)
		}
	}
	return TranscriptRow{
		ID:   messageID + ":tool:" + call.ToolCallID,
		Kind: TranscriptToolCard,
		Card: card,
	}
}

// toolOutput is the result's text: the text parts joined, attachment parts
// named where they were.
func toolOutput(parts []clientcore.ToolContent) string {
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

// PendingCount is what the pending chip shows: the approvals and questions
// waiting on this session.
func PendingCount(proj *clientcore.SessionProjection) (approvals, questions int) {
	return len(proj.Permissions), len(proj.Questions)
}

// SessionTitle is the display title of one projection: its title, or the
// untitled placeholder. It is the context-less form for tests and non-UI
// callers; the shells render their own localized placeholder.
func SessionTitle(proj *clientcore.SessionProjection) string {
	if title := strings.TrimSpace(proj.Session.Title); title != "" {
		return title
	}
	return "Untitled session"
}
