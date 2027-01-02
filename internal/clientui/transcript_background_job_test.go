package clientui_test

import (
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/go-faster/jx"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/protocol"
)

func TestBuildTranscriptFoldsShellJobNoticeOntoBashCard(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		status    string
		text      string
		wantState string
		wantOut   string
	}{
		{
			name:      "completed",
			status:    "completed",
			text:      "<shell id=\"job_bg1\" state=\"completed\" command=\"npm test\">\nall 12 tests passed\n</shell>\n",
			wantState: "success",
			wantOut:   "all 12 tests passed",
		},
		{
			name:      "error",
			status:    "error",
			text:      "<shell id=\"job_bg1\" state=\"error\" command=\"npm test\">\nExited with code 1\n</shell>\n",
			wantState: "failed",
			wantOut:   "Exited with code 1",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proj := clientcore.SessionProjection{
				Messages: []protocol.Message{
					{
						ID: "msg_u1", Role: protocol.MessageRoleUser, Text: "run tests in background",
						Status: protocol.MessageStatusComplete, Created: 1,
					},
					{
						ID: "msg_a1", Role: protocol.MessageRoleAssistant, Text: "Started the tests.",
						Status: protocol.MessageStatusComplete, Created: 2,
						ToolCalls: []protocol.ToolCall{{
							ToolCallID: "call_bg1", Tool: "bash", Status: protocol.ToolCallStatusSuccess,
							Input:    protocol.NewOptToolCallInput(protocol.ToolCallInput{"command": jx.Raw(`"npm test"`), "background": jx.Raw(`true`)}),
							Content:  []protocol.ToolContent{{Type: "text", Text: protocol.NewOptString("Command moved to the background (job ID: job_bg1).")}},
							Metadata: protocol.NewOptToolCallMetadata(protocol.ToolCallMetadata{"jobID": jx.Raw(`"job_bg1"`)}),
						}},
					},
					{
						ID: "msg_job1", Role: protocol.MessageRoleUser, Text: tc.text,
						Status: protocol.MessageStatusComplete, Created: 3,
						Notice:      protocol.NewOptString(protocol.MessageNoticeJobNotification),
						Description: protocol.NewOptString("npm test"),
						Metadata:    protocol.NewOptMessageMetadata(protocol.MessageMetadata{"jobID": "job_bg1", "status": tc.status}),
					},
					{
						ID: "msg_a2", Role: protocol.MessageRoleAssistant, Text: "Tests finished cleanly.",
						Status: protocol.MessageStatusComplete, Created: 4,
					},
				},
			}
			entries := clientui.BuildTranscript(&proj)
			if len(entries) != 2 {
				t.Fatalf("entries = %d, want 2 (prompt turn and background result turn): %+v", len(entries), entries)
			}
			if entries[0].Turn == nil || entries[0].Turn.User == nil {
				t.Fatalf("first entry lost its user bubble: %+v", entries[0])
			}
			bgTurn := entries[1].Turn
			if bgTurn == nil || bgTurn.Background == nil {
				t.Fatalf("second entry = %+v, want background result turn", entries[1])
			}
			if bgTurn.User != nil {
				t.Fatalf("background notification rendered as user bubble: %+v", bgTurn.User)
			}
			if bgTurn.Background.JobID != "job_bg1" || bgTurn.Background.Title != "npm test" || bgTurn.Background.Status != tc.status {
				t.Fatalf("background header = %+v", bgTurn.Background)
			}

			var bashCard *clientui.ToolCard
			for _, row := range entries[0].Turn.Work {
				if row.Kind == clientui.TranscriptTool && row.Card != nil && row.Card.Family == clientui.ToolShell {
					bashCard = row.Card
				}
			}
			if bashCard == nil {
				t.Fatalf("original bash tool card not found in first turn: %+v", entries[0].Turn.Work)
			}
			if bashCard.Status != tc.wantState || bashCard.Output != tc.wantOut {
				t.Fatalf("bash card status/output = %q/%q, want %q/%q", bashCard.Status, bashCard.Output, tc.wantState, tc.wantOut)
			}

			tt := ui.NewTester(func(c *ui.Context) {
				c.SetTheme(clientui.ThemeFor(false))
				clientui.TranscriptTurnView(c, bgTurn, clientui.TranscriptOptions{})
			}, 800, 300)
			tt.Frame()
			if tt.HasText(tc.text) || !tt.HasText("npm test") {
				t.Fatalf("rendered texts = %q, want command title without raw <shell> text", tt.Texts())
			}
			if _, ok := tt.Access("Background task result"); !ok {
				t.Fatalf("background result row missing accessible label: %q", tt.Texts())
			}
		})
	}
}
