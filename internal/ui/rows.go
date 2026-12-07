package ui

import (
	"strings"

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
)

// TranscriptRow is one turn the transcript shows. Rows are keyed by a stable
// ID — a message ID, or a synthetic marker ID — so virtualization keeps its
// place across prepends and streaming appends.
type TranscriptRow struct {
	// ID is the row's stable key.
	ID string
	// Kind picks the row's chrome.
	Kind TranscriptKind
	// Text is the prompt or reply body; markdown for an assistant row.
	Text string
	// Streaming marks a row whose text still arrives.
	Streaming bool
	// Mine marks the user's own turns.
	Mine bool
	// Label is the small caption above the row.
	Label string
}

// transcriptRows turns one session projection into transcript rows, oldest
// first. The protocol's v1 messages carry text only — reasoning and tool
// cards are content parts a later protocol version adds, and this
// conversion grows with them.
func transcriptRows(proj *clientcore.SessionProjection) []TranscriptRow {
	rows := make([]TranscriptRow, 0, len(proj.Messages)+len(proj.Compactions)+2)
	for _, message := range proj.Messages {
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
			rows = append(rows, TranscriptRow{
				ID:        string(message.ID),
				Kind:      TranscriptAssistant,
				Text:      text,
				Streaming: streaming,
				Label:     "Artemis",
			})
		}
	}
	// Compaction markers sit where the summary replaced the conversation:
	// after the messages the summary precedes, oldest first.
	for _, compaction := range proj.Compactions {
		rows = append(rows, TranscriptRow{
			ID:    "cmp:" + string(compaction.ID),
			Kind:  TranscriptSystem,
			Text:  "Conversation compacted; later turns start from the summary.",
			Label: "Compaction",
		})
	}
	if proj.Revert != nil {
		rows = append(rows, TranscriptRow{
			ID:    "rev:" + string(proj.Revert.SnapshotID),
			Kind:  TranscriptSystem,
			Text:  "A revert is staged; commit or cancel it from the banner.",
			Label: "Revert",
		})
	}
	return rows
}

// PendingCount is what the pending chip shows: the approvals and questions
// waiting on this session.
func PendingCount(proj *clientcore.SessionProjection) (approvals, questions int) {
	return len(proj.Permissions), len(proj.Questions)
}

// SessionTitle is the display title of one projection: its title, or the
// untitled placeholder.
func SessionTitle(proj *clientcore.SessionProjection) string {
	if title := strings.TrimSpace(proj.Session.Title); title != "" {
		return title
	}
	return "Untitled session"
}
