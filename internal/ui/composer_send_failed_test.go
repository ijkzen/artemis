package ui

import (
	"net/http"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// wireIdleSessionSync is a finished one-turn session with no execution: the
// shape an ordinary send leaves the composer free in.
func wireIdleSessionSync() string {
	return `{
	  "session": {"id":"` + wireSession + `","workspaceID":"` + wireWorkspace + `","directory":"/repo",
	    "title":"Wire test","status":"idle","agentID":"build","model":"openai/gpt-test","depth":0,"created":5,"updated":9},
	  "watermark": 100,
	  "messages": [
	    {"id":"` + wireUserMsg + `","role":"user","text":"earlier prompt","status":"complete","created":5}
	  ],
	  "inbox": [],
	  "questions": [],
	  "todos": [],
	  "compactions": []
	}`
}

// TestSendFailureRestoresTheDraftAndSaysWhy protects the send-failure
// contract: a prompt the server refuses rolls its optimistic rows back,
// restores the composer's text and attachment chips, and says why — a
// refusal that only cleared the draft would read as the message vanishing.
func TestSendFailureRestoresTheDraftAndSaysWhy(t *testing.T) {
	h := newDesktopHarnessWith(t, wireIdleSessionSync())
	tt := h.tt
	tt.Frame()
	h.fake.setRoute(http.MethodPost, "/api/v1/sessions/"+wireSession+"/prompt",
		http.StatusBadRequest,
		`{"error":{"type":"api","code":"invalid_attachment","message":"attachment att_gone does not belong to this session","status":400}}`)

	h.d.composer.attachments = []AttachedFile{
		{Name: "notes.txt", Ref: clientcore.AttachmentRef{AttachmentID: "att_x"}, Mime: "text/plain"},
	}
	tt.Frame()
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("read the notes")
	tt.Key(0, ui.KeyEnter)

	deadline := time.Now().Add(10 * time.Second)
	for {
		tt.Frame()
		restored := h.d.composer.prompt() == "read the notes" &&
			len(h.d.composer.attachments) == 1 && h.d.composer.attachments[0].Name == "notes.txt"
		if restored && tt.HasText("Could not send the message") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the refusal never restored the draft or said why: draft %q, texts %q",
				h.d.composer.prompt(), tt.Texts())
		}
		time.Sleep(2 * time.Millisecond)
	}
}
