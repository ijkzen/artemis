package clientui_test

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/go-faster/jx"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/protocol"
)

func TestBuildTranscriptHidesSubagentNoticeBody(t *testing.T) {
	t.Parallel()
	const childBody = "CHILD_SECRET_FINAL_ANSWER_SHOULD_NOT_APPEAR"
	const wrapped = "<subagent id=\"ses_child1\" state=\"completed\" description=\"Investigate bug\">\n" + childBody + "\n</subagent>\n"
	for _, tc := range []struct {
		name    string
		notice  string
		text    string
		wantLen int
	}{
		{
			name:    "marked notice",
			notice:  protocol.MessageNoticeSubagentNotification,
			text:    wrapped,
			wantLen: 2,
		},
		{
			name:    "legacy unmarked note",
			notice:  "",
			text:    wrapped,
			wantLen: 2,
		},
		{
			name:    "ordinary prompt mentioning tag stays visible",
			notice:  "",
			text:    "Please explain this snippet: <subagent id=\"x\">hi</subagent> inline",
			wantLen: 2,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			messages := []protocol.Message{
				{
					ID: "msg_u1", Role: protocol.MessageRoleUser, Text: "delegate investigation",
					Status: protocol.MessageStatusComplete, Created: 1,
				},
				{
					ID: "msg_a1", Role: protocol.MessageRoleAssistant, Text: "I started a subagent.",
					Status: protocol.MessageStatusComplete, Created: 2,
					ToolCalls: []protocol.ToolCall{{
						ToolCallID: "call_sub1", Tool: "task", Status: protocol.ToolCallStatusSuccess,
						Input: protocol.NewOptToolCallInput(protocol.ToolCallInput{"description": jx.Raw(`"Investigate bug"`)}),
					}},
				},
			}
			if tc.name == "ordinary prompt mentioning tag stays visible" {
				messages = append(messages, protocol.Message{
					ID: "msg_sub1", Role: protocol.MessageRoleUser, Text: tc.text,
					Status: protocol.MessageStatusComplete, Created: 3,
				})
			} else {
				msg := protocol.Message{
					ID: "msg_sub1", Role: protocol.MessageRoleUser, Text: tc.text,
					Status: protocol.MessageStatusComplete, Created: 3,
				}
				if tc.notice != "" {
					msg.Notice = protocol.NewOptString(tc.notice)
					msg.Description = protocol.NewOptString("Investigate bug")
					msg.Metadata = protocol.NewOptMessageMetadata(protocol.MessageMetadata{"sessionID": "ses_child1", "status": "completed"})
				}
				messages = append(messages, msg)
			}
			messages = append(messages, protocol.Message{
				ID: "msg_a2", Role: protocol.MessageRoleAssistant, Text: "Main agent summary of findings.",
				Status: protocol.MessageStatusComplete, Created: 4,
			})
			proj := clientcore.SessionProjection{Messages: messages}
			entries := clientui.BuildTranscript(&proj)
			if len(entries) != tc.wantLen {
				t.Fatalf("entries = %d, want %d", len(entries), tc.wantLen)
			}

			if tc.name == "ordinary prompt mentioning tag stays visible" {
				if entries[1].Turn == nil || entries[1].Turn.User == nil {
					t.Fatalf("prose mentioning <subagent> must stay a user bubble: %+v", entries[1])
				}
				return
			}

			noticeTurn := entries[1].Turn
			if noticeTurn == nil || noticeTurn.Background == nil || !noticeTurn.Background.Subagent {
				t.Fatalf("second entry = %+v, want subagent background result turn", entries[1])
			}
			if noticeTurn.User != nil {
				t.Fatalf("subagent notice rendered as user bubble: %+v", noticeTurn.User)
			}
			if noticeTurn.Background.SessionID != "ses_child1" || noticeTurn.Background.Title != "Investigate bug" || noticeTurn.Background.Status != "completed" {
				t.Fatalf("background header = %+v", noticeTurn.Background)
			}
			// The main agent's reply lands on the promptless notice turn, never the
			// raw <subagent> payload or child answer text.
			if noticeTurn.Text == nil || noticeTurn.Text.Text != "Main agent summary of findings." {
				t.Fatalf("notice turn reply = %+v, want main agent summary", noticeTurn.Text)
			}
			if strings.Contains(noticeTurn.CopyText, childBody) || strings.Contains(noticeTurn.AssistantPreview, childBody) {
				t.Fatalf("child body leaked into turn copy/preview: %+v", noticeTurn)
			}

			for _, entry := range entries {
				if entry.Turn != nil && entry.Turn.User != nil && strings.Contains(entry.Turn.User.Text, childBody) {
					t.Fatalf("child body rendered in a user bubble: %+v", entry.Turn.User)
				}
			}

			tt := ui.NewTester(func(c *ui.Context) {
				c.SetTheme(clientui.ThemeFor(false))
				clientui.TranscriptTurnView(c, noticeTurn, clientui.TranscriptOptions{})
			}, 800, 400)
			tt.Frame()
			joined := strings.Join(tt.Texts(), "\n")
			if strings.Contains(joined, childBody) || strings.Contains(joined, "<subagent") {
				t.Fatalf("subagent body rendered in main transcript: %q", joined)
			}
			if !tt.HasText("Investigate bug") || !tt.HasText("Main agent summary of findings.") {
				t.Fatalf("rendered texts = %q, want description header and main agent reply", tt.Texts())
			}
			if _, ok := tt.Access("Subagent result"); !ok {
				t.Fatalf("subagent result row missing accessible label: %q", tt.Texts())
			}
		})
	}
}
