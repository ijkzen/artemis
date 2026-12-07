package mobileui

import (
	"encoding/json"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// TranscriptKind is the chrome a mobile transcript row wears.
type TranscriptKind uint8

const (
	// TranscriptUser is the user's own prompt.
	TranscriptUser TranscriptKind = iota
	// TranscriptAssistant is the assistant's reply.
	TranscriptAssistant
	// TranscriptSystem is a marker: compaction, revert, restart.
	TranscriptSystem
	// TranscriptReasoning is the assistant's recorded reasoning.
	TranscriptReasoning
	// TranscriptToolCard is one tool call: a collapsed card.
	TranscriptToolCard
)

// TranscriptRow is one turn the transcript shows, keyed by a stable ID so a
// rebuild keeps its place across prepends and streaming appends.
type TranscriptRow struct {
	// ID is the row's stable key.
	ID string
	// Kind picks the row's chrome.
	Kind TranscriptKind
	// Text is the prompt, reply, or reasoning body.
	Text string
	// Streaming marks a row whose text still arrives.
	Streaming bool
	// Mine marks the user's own turns.
	Mine bool
	// Label is the small caption above the row.
	Label string
	// Card is the tool call's data when Kind is TranscriptToolCard.
	Card *ToolCard
}

// ToolCard is one tool call the transcript shows: the one-line summary and
// the result or the failure.
type ToolCard struct {
	Tool       string
	Title      string
	Status     string
	Input      string
	Output     string
	Error      string
	DurationMS int64
}

// headline is the card's one-line summary: the tool, its state, its
// duration.
func (c *ToolCard) headline() string {
	name := c.Title
	if name == "" {
		name = c.Tool
	}
	line := c.Tool + " — " + name
	switch c.Status {
	case "success":
		line += " — succeeded"
	case "failed":
		line += " — failed"
	default:
		line += " — running"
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
// reasoning, its tool calls, its text. Compaction markers sit where the
// summary replaced the conversation; a staged revert names itself at the
// end.
func transcriptRows(proj *clientcore.SessionProjection) []TranscriptRow {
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
			Text:  "A revert is staged; commit or cancel it from the session menu.",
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

// view builds the transcript into c: the rows the shell mirrored, oldest
// first, with the streaming row's live text. A mobile transcript scrolls;
// the newest row sits at the end.
func (m *Mobile) transcriptView(c *ui.Context) {
	rows := m.transcript.rows
	if len(rows) == 0 {
		ui.Text(c.Key("transcript-empty"), "No messages yet").TextColor(c.Theme().TextMuted)
		return
	}
	ui.Column(c.Key("transcript")).Gap(10).FillWidth().Children(func() {
		for _, row := range rows {
			row := row
			m.transcriptRow(c, row)
		}
	})
}

// transcriptRow builds one row's chrome.
func (m *Mobile) transcriptRow(c *ui.Context, row TranscriptRow) {
	t := c.Theme()
	ui.Column(c.Key("row-" + row.ID)).Gap(2).FillWidth().Children(func() {
		if row.Label != "" {
			ui.Text(c, row.Label).TextColor(t.TextMuted).FontSize(11)
		}
		switch row.Kind {
		case TranscriptUser:
			ui.Box(c).FillWidth().Children(func() {
				ui.Row(c).Justify(ui.End).Children(func() {
					ui.Column(c).MaxWidth(420).Padding(8, 12).Background(t.Accent).Radius(12).
						Role(ui.RoleListItem).Label("Your prompt").Children(func() {
						ui.Text(c, row.Text).TextColor(t.AccentText)
					})
				})
			})
		case TranscriptAssistant:
			ui.Column(c).MaxWidth(520).Padding(8, 12).Background(t.Surface).Radius(12).
				Role(ui.RoleListItem).Label("Artemis").Children(func() {
				ui.Text(c, row.Text)
				if row.Streaming {
					ui.Text(c, "…").TextColor(t.TextMuted)
				}
			})
		case TranscriptReasoning:
			ui.Column(c).Padding(4, 10).Radius(8).Children(func() {
				ui.Text(c, row.Text).TextColor(t.TextMuted).FontSize(13)
			})
		case TranscriptToolCard:
			if row.Card != nil {
				ui.Row(c).Gap(6).AlignItems(ui.Center).Padding(4, 10).Background(t.Surface).
					Radius(8).Role(ui.RoleListItem).Label("Tool call").Children(func() {
					ui.Text(c, row.Card.headline()).FontSize(13)
					if row.Card.Error != "" {
						ui.Text(c, row.Card.Error).TextColor(t.Danger).FontSize(12)
					}
				})
			}
		default:
			ui.Text(c, row.Text).TextColor(t.TextMuted).FontSize(12)
		}
	})
}
