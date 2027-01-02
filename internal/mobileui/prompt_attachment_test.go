package mobileui

import (
	"strings"
	"testing"
	"time"
)

// A user prompt carrying attachments must render its text bubble and its
// attachment affordances in the mobile transcript: an image attachment
// renders as the thumbnail button whose tap opens the lightbox, a text
// attachment as the chip button whose tap opens the preview. The chip's
// filename is pruned from the a11y tree by its button label, so the buttons
// and the prompt text are the witnesses.
func TestMobileUserMessageWithAttachmentRenders(t *testing.T) {
	attachmentID := "att_0192f3a0-7b1c-7d2e-8f3a-0000000000aa"
	textID := "att_0192f3a0-7b1c-7d2e-8f3a-0000000000bb"
	for _, tc := range []struct {
		name      string
		text      string
		width     int
		wantText  string
		wantImage bool
	}{
		{"text and attachments", "look at this", 390, "look at this", true},
		{"attachment only", "", 390, "", true},
		{"narrow", "look at this", 320, "look at this", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{
			  "session": {"id":"` + wireSession + `","workspaceID":"` + wireWorkspace + `","directory":"/repo",
			    "title":"Wire test","status":"idle","agentID":"build","model":"openai/gpt-test","depth":0,"created":5,"updated":9},
			  "watermark": 100,
			  "messages": [
			    {"id":"` + wireUserMsg + `","role":"user","text":"` + tc.text + `","status":"complete","created":5,
			     "attachments":[
			       {"id":"` + attachmentID + `","filename":"shot.png","mime":"image/png","size":12,"sha256":"` + wireFingerprint + `","kind":"image"},
			       {"id":"` + textID + `","filename":"notes.md","mime":"text/markdown","size":34,"sha256":"` + wireFingerprint + `","kind":"text"}
			     ]},
			    {"id":"` + wireReplyMsg + `","role":"assistant","text":"done","status":"complete","created":6}
			  ],
			  "inbox": [], "questions": [], "todos": [], "compactions": []
			}`
			h := newMobileHarnessSync(t, body, "")
			tt := h.tt
			tt.SetSize(tc.width, 844)

			// Advance past the router's slide-in transition.
			for i := 0; i < 30; i++ {
				tt.Advance(20 * time.Millisecond)
				tt.Frame()
			}

			texts := tt.Texts()
			joined := strings.Join(texts, "\n")
			if tc.wantText != "" && !strings.Contains(joined, tc.wantText) {
				t.Errorf("%q missing from the mobile transcript: %q", tc.wantText, texts)
			}
			if !strings.Contains(joined, "Open text preview") {
				t.Errorf("the text attachment's chip is missing: %q", texts)
			}
			if tc.wantImage && !strings.Contains(joined, "Open image preview") {
				t.Errorf("the image attachment's thumbnail is missing: %q", texts)
			}
		})
	}
}
