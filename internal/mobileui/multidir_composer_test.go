package mobileui

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// TestMobileComposerFileMentionOverlayInsertsTargetMarkdown protects the
// mobile @file overlay path: active @query shows rows with root badges and
// tapping a row replaces only the trigger span with a file markdown token.
func TestMobileComposerFileMentionOverlayInsertsTargetMarkdown(t *testing.T) {
	h := newMobileHarness(t)
	item := clientui.FileMentionItem{
		Name: "api.go", RelativePath: "pkg/api.go", RootName: "backend",
		MentionPath: "/srv/backend/pkg/api.go", AbsPath: "/srv/backend/pkg/api.go",
	}
	h.m.composer.actions.Files = func() []clientui.FileMentionItem { return []clientui.FileMentionItem{item} }
	h.m.composer.actions.SearchFiles = func(string) {}

	h.m.composer.setPrompt("review @api")
	h.m.composer.doc.SetSelection(len([]rune("review @api")), len([]rune("review @api")))
	overlaySettle(h.tt)

	rowInfo, ok := h.tt.AccessByRole(ui.RoleButton, item.AbsPath)
	if !ok || rowInfo.Bounds.W <= 0 {
		t.Fatalf("mobile @file row not visible by AbsPath: %q", h.tt.Texts())
	}
	if !h.tt.HasText("backend") {
		t.Errorf("mobile @file row lacks root badge: %q", h.tt.Texts())
	}
	h.tt.ClickAt(rowInfo.Bounds.X+rowInfo.Bounds.W/2, rowInfo.Bounds.Y+rowInfo.Bounds.H/2)
	overlaySettle(h.tt)
	if got := h.m.composer.prompt(); got != "review [api.go](/srv/backend/pkg/api.go) " {
		t.Fatalf("mobile canonical prompt after file pick = %q", got)
	}
	if h.m.composer.fileMentionActive() {
		t.Error("mobile file mention panel stayed open after choosing")
	}
}
