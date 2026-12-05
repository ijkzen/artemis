package lower_test

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/media"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/lower"
)

func parts() []provider.ContentPart {
	return []provider.ContentPart{
		{Kind: provider.ContentText, Filename: "notes.txt", MIME: media.MIMETextPlain, Size: 5, Text: "hello"},
		{Kind: provider.ContentImage, Filename: "shot.png", MIME: media.MIMEPNG, Size: 4, Data: []byte{1, 2, 3, 4}},
		{Kind: provider.ContentPDF, Filename: "spec.pdf", MIME: media.MIMEPDF, Size: 2048, Data: []byte("%PDF-1")},
		{Kind: provider.ContentBinary, Filename: "blob.bin", MIME: media.MIMEOctetStream, Size: 99},
	}
}

func TestChatLowersTheMatrix(t *testing.T) {
	t.Parallel()

	out := lower.Chat(parts())
	if len(out) != 4 {
		t.Fatalf("parts = %d, want 4", len(out))
	}
	if out[0].Type != "text" || out[0].Text != "--- notes.txt ---\nhello" {
		t.Errorf("text part = %+v", out[0])
	}
	if out[1].Type != "image_url" || out[1].ImageURL == nil ||
		out[1].ImageURL.URL != "data:image/png;base64,"+base64.StdEncoding.EncodeToString([]byte{1, 2, 3, 4}) {
		t.Errorf("image part = %+v", out[1])
	}
	// Chat models receive a PDF placeholder, never a document block.
	if out[2].Type != "text" || !strings.Contains(out[2].Text, "[Attached file: spec.pdf (application/pdf, 2 KiB)") {
		t.Errorf("PDF part = %+v", out[2])
	}
	if out[3].Type != "text" || !strings.Contains(out[3].Text, "blob.bin") {
		t.Errorf("binary part = %+v", out[3])
	}
}

func TestResponsesLowersTheMatrix(t *testing.T) {
	t.Parallel()

	out := lower.Responses(parts())
	if len(out) != 4 {
		t.Fatalf("parts = %d, want 4", len(out))
	}
	if out[0].Type != "input_text" || out[0].Text != "--- notes.txt ---\nhello" {
		t.Errorf("text part = %+v", out[0])
	}
	if out[1].Type != "input_image" || !strings.HasPrefix(out[1].ImageURL, "data:image/png;base64,") {
		t.Errorf("image part = %+v", out[1])
	}
	if out[2].Type != "input_file" || out[2].Filename != "spec.pdf" ||
		out[2].FileData != base64.StdEncoding.EncodeToString([]byte("%PDF-1")) {
		t.Errorf("PDF part = %+v", out[2])
	}
	if out[3].Type != "input_text" || !strings.Contains(out[3].Text, "content not available") {
		t.Errorf("binary part = %+v", out[3])
	}
}

func TestAnthropicLowersTheMatrix(t *testing.T) {
	t.Parallel()

	out := lower.Anthropic(parts())
	if len(out) != 4 {
		t.Fatalf("parts = %d, want 4", len(out))
	}
	if out[0].Type != "text" || out[0].Text != "--- notes.txt ---\nhello" {
		t.Errorf("text part = %+v", out[0])
	}
	if out[1].Type != "image" || out[1].Source == nil || out[1].Source.MediaType != media.MIMEPNG ||
		out[1].Source.Type != "base64" {
		t.Errorf("image part = %+v", out[1])
	}
	if out[2].Type != "document" || out[2].Source == nil || out[2].Source.MediaType != media.MIMEPDF {
		t.Errorf("PDF part = %+v", out[2])
	}
	if out[3].Type != "text" || !strings.Contains(out[3].Text, "blob.bin") {
		t.Errorf("binary part = %+v", out[3])
	}
}

func TestLoweringEncodesTheWireShape(t *testing.T) {
	t.Parallel()

	raw, err := json.Marshal(lower.Chat(parts())[1])
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	want := `{"type":"image_url","image_url":{"url":"data:image/png;base64,AQIDBA=="}}`
	if string(raw) != want {
		t.Errorf("chat image JSON = %s, want %s", raw, want)
	}

	raw, err = json.Marshal(lower.Anthropic(parts())[2])
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	want = `{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"JVBERi0x"}}`
	if string(raw) != want {
		t.Errorf("anthropic PDF JSON = %s, want %s", raw, want)
	}
}

func TestTextCapsApplyPerAttachmentAndPerMessage(t *testing.T) {
	t.Parallel()

	huge := strings.Repeat("a", media.MaxInlineTextBytes+100)
	out := lower.Chat([]provider.ContentPart{
		{Kind: provider.ContentText, Filename: "one.txt", Text: huge},
	})
	if len(out) != 1 {
		t.Fatalf("parts = %d, want 1", len(out))
	}
	if !strings.HasSuffix(out[0].Text, "\n[truncated]") {
		t.Error("per-attachment truncation marker missing")
	}
	body := out[0].Text
	if strings.Count(body, "a") > media.MaxInlineTextBytes {
		t.Errorf("text kept %d bytes, want at most %d", len(body), media.MaxInlineTextBytes)
	}

	// Four full attachments plus a fifth: the per-message budget stops the
	// remainder from being inlined.
	attachments := make([]provider.ContentPart, 5)
	for i := range attachments {
		attachments[i] = provider.ContentPart{
			Kind: provider.ContentText, Filename: "big.txt",
			Text: strings.Repeat("b", media.MaxInlineTextBytes),
		}
	}
	anthropicParts := lower.Anthropic(attachments)
	var total int
	for _, part := range anthropicParts {
		total += len(part.Text)
	}
	if total > media.MaxInlineMessageTextBytes {
		t.Errorf("message text = %d bytes, want at most %d", total, media.MaxInlineMessageTextBytes)
	}
	last := anthropicParts[len(anthropicParts)-1]
	if !strings.Contains(last.Text, "truncated") {
		t.Errorf("last part = %q, want the message truncation marker", last.Text)
	}
	if len(anthropicParts) > len(attachments) {
		t.Errorf("parts = %d, want at most one per attachment", len(anthropicParts))
	}
}

func TestEmptyPartsLowerToNothing(t *testing.T) {
	t.Parallel()

	if len(lower.Chat(nil)) != 0 || len(lower.Responses(nil)) != 0 || len(lower.Anthropic(nil)) != 0 {
		t.Error("empty input produced content parts")
	}
}
