package mobileui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
)

// TestMobilePasteImageAttaches protects the paste pipeline's parity with
// the desktop composer: an image on the clipboard becomes an attachment
// chip, uploaded to the open session, instead of inserting into the
// editor.
func TestMobilePasteImageAttaches(t *testing.T) {
	h := newMobileHarness(t)
	h.fake.setRoute("POST", "/api/v1/attachments", 200,
		`{"id":"att_paste","filename":"Pasted image.png","mime":"image/png","size":4,"sha256":"ab","kind":"image"}`)
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("Message the agent…") },
		"the composer to render so it holds the clipboard service")
	h.tt.SetClipboardData(transfer.New(transfer.NewItem(transfer.Bytes(transfer.PNG, []byte("png!")))))
	if !h.m.pasteInto("") {
		t.Fatalf("the image paste was not consumed")
	}
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("Pasted image.png") },
		"the pasted image to land as a chip")
	if h.fake.postHits("/attachments") != 1 {
		t.Errorf("the paste never uploaded: %d posts", h.fake.postHits("/attachments"))
	}
}

// TestMobilePasteLongTextAttaches protects the long-paste path: a text
// past the threshold becomes the reference's Pasted text attachment
// instead of inserting.
func TestMobilePasteLongTextAttaches(t *testing.T) {
	h := newMobileHarness(t)
	h.fake.setRoute("POST", "/api/v1/attachments", 200,
		`{"id":"att_paste_text","filename":"Pasted text.txt","mime":"text/plain","size":16000,"sha256":"ab","kind":"text"}`)
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("Message the agent…") },
		"the composer to render so it holds the clipboard service")
	h.tt.SetClipboard(strings.Repeat("x", longPasteThreshold+1))
	if !h.m.pasteInto("") {
		t.Fatalf("the long paste was not consumed")
	}
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("Pasted text.txt") },
		"the long paste to land as a Pasted text chip")
}

// TestMobilePasteSpreadsheetStaysText protects the seam's guard: a paste
// that reads as a spreadsheet is the editor's own to insert.
func TestMobilePasteSpreadsheetStaysText(t *testing.T) {
	h := newMobileHarness(t)
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("Message the agent…") },
		"the composer to render so it holds the clipboard service")
	h.tt.SetClipboard("name\tcount\nx\t1")
	if h.m.pasteInto("name\tcount\nx\t1") {
		t.Fatalf("a spreadsheet paste consumed the paste")
	}
}

// TestMobilePasteShortTextInserts protects the seam's negative path: a
// short text is the editor's own to insert, and nothing attaches.
func TestMobilePasteShortTextInserts(t *testing.T) {
	h := newMobileHarness(t)
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("Message the agent…") },
		"the composer to render so it holds the clipboard service")
	if h.m.pasteInto("short note") {
		t.Fatalf("a short paste consumed the paste")
	}
	if len(h.m.composer.attachments) != 0 {
		t.Fatalf("a short paste attached: %v", h.m.composer.attachments)
	}
}

// TestMobilePasteClipboardFilesAttaches protects the file-list path: files
// on the clipboard attach like picked files.
func TestMobilePasteClipboardFilesAttaches(t *testing.T) {
	h := newMobileHarness(t)
	h.fake.setRoute("POST", "/api/v1/attachments", 200,
		`{"id":"att_paste_file","filename":"notes.md","mime":"text/markdown","size":4,"sha256":"ab","kind":"text"}`)
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("Message the agent…") },
		"the composer to render so it holds the clipboard service")
	dir := t.TempDir()
	path := filepath.Join(dir, "notes.md")
	if err := os.WriteFile(path, []byte("hi"), 0o600); err != nil {
		t.Fatalf("stage the file: %v", err)
	}
	files, err := transfer.FileData(path)
	if err != nil {
		t.Fatalf("stage the clipboard files: %v", err)
	}
	h.tt.SetClipboardData(files)
	if !h.m.pasteInto("") {
		t.Fatalf("the file paste was not consumed")
	}
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("notes.md") },
		"the pasted file to land as a chip")
	if strings.Contains(h.m.composer.prompt(), "notes.md") {
		t.Errorf("the file path leaked into the draft")
	}
}
