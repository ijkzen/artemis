package clientui_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// The viewers' classification is the reference's one whitelist: a picture
// goes to the lightbox even when its name alone says so, a text-like file
// goes to the text preview by MIME or by the extension list, and anything
// else stays static, as the reference leaves a zip.
// (Reference: media-preview.ts resolveAttachmentSidePanePreviewKind and
// its TEXT_LIKE lists.)
func TestAttachmentViewOfFollowsTheReferenceWhitelist(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		mime string
		want clientui.AttachmentViewKind
	}{
		{"shot.png", "", clientui.AttachmentViewImage},
		{"shot.jpeg", "", clientui.AttachmentViewImage},
		{"logo.svg", "", clientui.AttachmentViewImage},
		{"shot", "image/png", clientui.AttachmentViewImage},
		{"notes.md", "", clientui.AttachmentViewText},
		{"main.go", "", clientui.AttachmentViewText},
		{"data.csv", "", clientui.AttachmentViewText},
		{"pasted text.txt", "", clientui.AttachmentViewText},
		{"notes", "text/markdown", clientui.AttachmentViewText},
		{"data", "application/json; charset=utf-8", clientui.AttachmentViewText},
		{"data", "application/x-sh", clientui.AttachmentViewText},
		{"archive.zip", "application/octet-stream", clientui.AttachmentViewNone},
		{"report.bin", "", clientui.AttachmentViewNone},
		{"report", "", clientui.AttachmentViewNone},
	}
	for _, tc := range cases {
		if got := clientui.AttachmentViewOf(tc.name, tc.mime); got != tc.want {
			t.Errorf("AttachmentViewOf(%q, %q) = %q, want %q", tc.name, tc.mime, got, tc.want)
		}
	}
}

// A draft's chip carries no server classification until its first prompt
// uploads it; the name implies the MIME the reference's infer does, and
// the classification then sorts the chip the same way the server's would.
func TestInferAttachmentMimeMirrorsTheReference(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"notes.md":   "text/markdown",
		"data.json":  "application/json",
		"run.log":    "text/plain",
		"shot.png":   "image/png",
		"shot.webp":  "image/webp",
		"figure.svg": "image/svg+xml",
		"doc.pdf":    "application/pdf",
		"blob":       "application/octet-stream",
	}
	for name, want := range cases {
		if got := clientui.InferAttachmentMime(name); got != want {
			t.Errorf("InferAttachmentMime(%q) = %q, want %q", name, got, want)
		}
	}
}

// The text preview's bounds are the reference's PreviewPane rules: no
// bytes are empty, a NUL in the 8-KiB prefix is binary, a body within the
// limit reads whole, a longer one cuts at its last newline, and a giant
// single line shows nothing rather than a dishonest page.
func TestTextPreviewOfAppliesTheReferenceBounds(t *testing.T) {
	t.Parallel()

	if got := clientui.TextPreviewOf(nil); got.State != clientui.TextPreviewEmpty {
		t.Errorf("an empty body = %v, want TextPreviewEmpty", got.State)
	}

	binary := make([]byte, clientui.BinarySniffBytes)
	if got := clientui.TextPreviewOf(binary); got.State != clientui.TextPreviewBinary {
		t.Errorf("a NUL in the prefix = %v, want TextPreviewBinary", got.State)
	}

	whole := []byte("one\ntwo\n")
	if got := clientui.TextPreviewOf(whole); got.State != clientui.TextPreviewComplete ||
		got.Text != "one\ntwo\n" {
		t.Errorf("a short body = %q/%v, want it whole", got.Text, got.State)
	}

	// A body past the limit cuts at its last newline: the shown text ends
	// with one and never runs past the limit.
	var body bytes.Buffer
	for body.Len() <= clientui.TextPreviewLimit+4096 {
		body.WriteString(strings.Repeat("line\n", 1))
	}
	got := clientui.TextPreviewOf(body.Bytes())
	if got.State != clientui.TextPreviewPartial {
		t.Fatalf("a long multi-line body = %v, want TextPreviewPartial", got.State)
	}
	if len(got.Text) > clientui.TextPreviewLimit {
		t.Errorf("the partial text is %d bytes, past the limit", len(got.Text))
	}
	if !strings.HasSuffix(got.Text, "\n") {
		t.Errorf("the partial text cut mid-line: %q", got.Text[len(got.Text)-20:])
	}

	singleLine := bytes.Repeat([]byte("x"), clientui.TextPreviewLimit+16)
	if got := clientui.TextPreviewOf(singleLine); got.State != clientui.TextPreviewTooLarge {
		t.Errorf("a giant single line = %v, want TextPreviewTooLarge", got.State)
	}
}

// A prompt attachment chip a viewer covers is a button: clicking it hands
// the row and the attachment to the shell's open action, as the shared
// transcript's contract says. A chip no viewer covers stays still.
func TestTranscriptAttachmentChipOpensTheViewer(t *testing.T) {
	t.Parallel()

	turn := &clientui.TranscriptTurn{
		ID: "msg_1",
		User: &clientui.TranscriptRow{
			ID:   "msg_1",
			Kind: clientui.TranscriptUser,
			Text: "look at these",
			Attachments: []clientui.TranscriptAttachment{
				{ID: "att_1", Name: "notes.md", Mime: "text/plain"},
				{ID: "att_2", Name: "blob.bin", Mime: "application/octet-stream"},
			},
		},
	}
	var opened []string
	tt := ui.NewTester(func(c *ui.Context) {
		clientui.TranscriptTurnView(c, turn, clientui.TranscriptOptions{
			OnOpenAttachment: func(rowID string, att clientui.TranscriptAttachment) {
				opened = append(opened, rowID+":"+att.ID)
			},
		})
	}, 400, 300)
	tt.Frame()
	if err := tt.Click("Open text preview"); err != nil {
		t.Fatalf("open the text preview: %v", err)
	}
	tt.Frame()
	if len(opened) != 1 || opened[0] != "msg_1:att_1" {
		t.Fatalf("the chip's open action = %v, want the row and the attachment", opened)
	}
	if tt.HasText("Open image preview") || tt.HasText("blob.bin: the viewer") {
		t.Fatalf("a static chip grew an affordance: %q", tt.Texts())
	}
}
