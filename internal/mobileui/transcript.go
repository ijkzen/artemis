package mobileui

import (
	"encoding/json"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"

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
		t := c.Theme()
		ui.Column(c.Key("transcript-empty")).Padding(24, 8).Gap(4).Children(func() {
			ui.Text(c, msg(c, "transcript.empty.title", nil)).Bold()
			ui.Text(c, msg(c, "transcript.empty.hint", nil)).
				TextColor(t.TextMuted).FontSize(13)
		})
		return
	}
	ui.Column(c.Key("transcript")).Gap(12).FillWidth().Children(func() {
		for _, row := range rows {
			row := row
			m.transcriptRow(c, row)
		}
	})
}

// transcriptRow builds one row's chrome.
func (m *Mobile) transcriptRow(c *ui.Context, row TranscriptRow) {
	t := c.Theme()
	switch row.Kind {
	case TranscriptUser:
		ui.Row(c).Justify(ui.End).Children(func() {
			ui.Column(c).MaxWidth(560).Gap(2).Children(func() {
				ui.Text(c, msg(c, "transcript.you", nil)).TextColor(t.TextMuted).FontSize(11)
				ui.Text(c, row.Text).Selectable().Padding(8, 12).
					Background(t.Surface).Radius(8)
			})
		})
	case TranscriptAssistant:
		ui.Column(c).FillWidth().Gap(4).Children(func() {
			if row.Streaming {
				ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
					ui.Text(c, row.Label).TextColor(t.TextMuted).FontSize(11)
					ui.Text(c, msg(c, "transcript.working", nil)).TextColor(t.Accent).FontSize(11)
				})
				markdown.Stream(c, row.Text, &m.md)
				return
			}
			markdown.View(c, row.Text, &m.md)
		})
	case TranscriptReasoning:
		ui.Collapsible(c, msg(c, "transcript.reasoning", nil), m.openFlag("rsn:"+row.ID), func() {
			if row.Text != "" {
				markdown.View(c, row.Text, &m.md)
			}
		})
	case TranscriptToolCard:
		if row.Card != nil {
			m.toolCard(c, row)
		}
	default:
		ui.Row(c).Justify(ui.Center).Children(func() {
			ui.Text(c, row.Text).TextColor(t.TextMuted).FontSize(12)
		})
	}
}

// mobileToolPreviewLines is how much tool input or output a closed preview
// shows before the user asks for the rest. A phone transcript scrolls as one
// surface, so expanded tool bodies grow in place instead of nesting a scroll.
const mobileToolPreviewLines = 20

// toolCard is one tool call on mobile: the headline, then the failure, the
// input and the result, each bounded until asked to expand.
func (m *Mobile) toolCard(c *ui.Context, row TranscriptRow) {
	card := row.Card
	t := c.Theme()
	ui.Collapsible(c, card.headline(), m.openFlag("card:"+row.ID), func() {
		ui.Column(c).Gap(8).Padding(0, 4).Children(func() {
			if card.Error != "" {
				ui.Text(c, card.Error).TextColor(t.Danger).FontSize(13)
			}
			if card.Input != "" {
				m.toolBody(c, msg(c, "transcript.input", nil),
					msg(c, "transcript.copyInput", nil), card.Input, "in:"+row.ID)
			}
			if card.Output != "" {
				m.toolBody(c, msg(c, "transcript.output", nil),
					msg(c, "transcript.copyOutput", nil), card.Output, "out:"+row.ID)
			}
		})
	})
}

// toolBody is one tool-card section: a caption with copy, a bounded preview,
// and the show-all control. The full text stays one tap away, never one
// 2000-line wall away.
func (m *Mobile) toolBody(c *ui.Context, title, copyLabel, body, key string) {
	t := c.Theme()
	ui.Row(c).AlignItems(ui.Center).Children(func() {
		ui.Text(c, title).TextColor(t.TextMuted).FontSize(11)
		ui.Spacer(c)
		if ui.Button(c, msg(c, "transcript.copy", nil)).Label(copyLabel).Clicked() {
			c.WriteClipboard(body)
		}
	})
	shown, truncated := truncateLines(body, mobileToolPreviewLines)
	flag := m.openFlag(key)
	if *flag {
		shown, truncated = body, false
	}
	ui.Column(c).Padding(8, 10).Background(t.Surface).Radius(6).Children(func() {
		ui.Text(c, shown).Font("monospace").FontSize(12).Selectable()
	})
	if truncated {
		if ui.Button(c, msg(c, "mobile.showAll", nil)).
			Label(msg(c, "mobile.showAllHint", map[string]any{"title": title})).Clicked() {
			*flag = true
		}
	} else if *flag && strings.Count(body, "\n") >= mobileToolPreviewLines {
		if ui.Button(c, msg(c, "mobile.showLess", nil)).
			Label(msg(c, "mobile.showLessHint", map[string]any{"title": title})).Clicked() {
			*flag = false
		}
	}
}

// truncateLines keeps the first n lines of s and reports whether it cut any.
func truncateLines(s string, n int) (string, bool) {
	lines := strings.Split(s, "\n")
	if len(lines) <= n {
		return s, false
	}
	return strings.Join(lines[:n], "\n"), true
}

// openFlag returns a collapsible row's open flag, creating it on first use.
// It lives on the shell, so a streaming rebuild keeps what the user opened.
func (m *Mobile) openFlag(key string) *bool {
	if m.open == nil {
		m.open = map[string]*bool{}
	}
	if flag, ok := m.open[key]; ok {
		return flag
	}
	closed := false
	m.open[key] = &closed
	return &closed
}
