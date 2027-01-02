package mobileui

import (
	"net/http"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// A send the server refuses must not vanish silently: the optimistic rows
// roll back, the composer says why, and the draft — its text and its
// attachment chips — comes back for the next attempt.
func TestMobileSendFailureRestoresTheDraftAndSaysWhy(t *testing.T) {
	body := `{
	  "session": {"id":"` + wireSession + `","workspaceID":"` + wireWorkspace + `","directory":"/repo",
	    "title":"Wire test","status":"idle","agentID":"build","model":"openai/gpt-test","depth":0,"created":5,"updated":9},
	  "watermark": 100,
	  "messages": [
	    {"id":"` + wireUserMsg + `","role":"user","text":"earlier prompt","status":"complete","created":5}
	  ],
	  "inbox": [], "questions": [], "todos": [], "compactions": []
	}`
	h := newMobileHarnessSync(t, body, "")
	tt := h.tt
	settleMobileRoute(tt)
	h.fake.setRoute(http.MethodPost, "/api/v1/sessions/"+wireSession+"/prompt",
		http.StatusBadRequest,
		`{"error":{"type":"api","code":"invalid_attachment","message":"attachment att_gone does not belong to this session","status":400}}`)

	h.m.composer.acceptAttachments([]AttachedFile{
		{Name: "notes.txt", Ref: clientcore.AttachmentRef{AttachmentID: "att_x"}, Mime: "text/plain"},
	})
	// The shell's own focus entry stands in for the tap a real user makes on
	// the editor; the tester's typed keys follow the focused handle.
	h.m.composer.focus()
	tt.Frame()
	tt.Type("read the notes")
	tt.Frame()
	after, ok := tt.AccessByRole(ui.RoleTextField, "Message the agent…")
	h.m.viewMu.Lock()
	typed := h.m.composer.prompt()
	h.m.viewMu.Unlock()
	if !ok {
		t.Fatalf("the composer editor vanished: %q", tt.Texts())
	}
	if typed != "read the notes" || after.Value != "read the notes" {
		t.Fatalf("the typed text never landed: prompt %q, field %q", typed, after.Value)
	}
	if err := tt.Click("Send"); err != nil {
		t.Fatalf("send the prompt: %v", err)
	}

	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		h.m.viewMu.Lock()
		defer h.m.viewMu.Unlock()
		return h.m.composer.error != ""
	}, "the send failure's explanation")
	tt.Frame()

	h.m.viewMu.Lock()
	defer h.m.viewMu.Unlock()
	if got := h.m.composer.prompt(); got != "read the notes" {
		t.Errorf("the failed send lost the draft: %q", got)
	}
	if len(h.m.composer.attachments) != 1 || h.m.composer.attachments[0].Name != "notes.txt" {
		t.Errorf("the failed send lost the attachment chips: %+v", h.m.composer.attachments)
	}
	if h.m.composer.sending {
		t.Error("the composer stayed locked after the refusal")
	}
	if !tt.HasText("Could not send the message") {
		t.Errorf("the failure text is missing from the composer: %q", tt.Texts())
	}
}
