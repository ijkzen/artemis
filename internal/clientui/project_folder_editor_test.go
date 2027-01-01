package clientui_test

import (
	"reflect"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/ijkzen/artemis/internal/clientui"
)

// TestProjectEditorDraftRootMutationsOnlyTouchDraft protects ZCode's editor
// semantics: dedup append, first root becomes primary, removing primary picks
// remaining next[0], removing all clears primary, set-primary mutates draft.
func TestProjectEditorDraftRootMutationsOnlyTouchDraft(t *testing.T) {
	d := clientui.NewProjectEditorCreateDraft()
	if len(d.Roots) != 0 || d.Primary != "" || d.Editing || d.NameEdited {
		t.Fatalf("initial create draft = %+v", d)
	}
	d.AddRoot("/a")
	d.AddRoot("/b")
	d.AddRoot("/a") // duplicate ignored
	d.Browsing = true
	if !reflect.DeepEqual(d.Roots, []string{"/a", "/b"}) || d.Primary != "/a" {
		t.Fatalf("after AddRoot = roots %v primary %q", d.Roots, d.Primary)
	}
	// SetPrimary only updates draft (no busy/server side effects).
	d.SetPrimary("/b")
	if d.Primary != "/b" {
		t.Errorf("SetPrimary = %q, want /b", d.Primary)
	}
	d.SetPrimary("/not-a-root")
	if d.Primary != "/b" {
		t.Errorf("SetPrimary to non-root changed primary to %q", d.Primary)
	}

	d.RemoveRoot("/b")
	if d.Primary != "/a" || !reflect.DeepEqual(d.Roots, []string{"/a"}) {
		t.Errorf("after removing primary B: roots %v primary %q, want primary A", d.Roots, d.Primary)
	}
	d.RemoveRoot("/a")
	if len(d.Roots) != 0 || d.Primary != "" {
		t.Errorf("after removing all roots: roots %v primary %q, want empty", d.Roots, d.Primary)
	}

	edit := clientui.NewProjectEditorEditDraft("ws_1", 4, "Custom", []string{"/x", "/y"}, "/y")
	if !edit.Editing || edit.BaseRevision != 4 || edit.NameEdited || edit.Primary != "/y" {
		t.Errorf("edit draft init = %+v", edit)
	}
}

// TestFileMentionCanonicalMarkdownAndTokensRoundTrip protects @file token
// serialization to [label](path), relative path ./ prefixing, URL exclusion,
// and namespaced $skill / /command round trips.
func TestFileMentionCanonicalMarkdownAndTokensRoundTrip(t *testing.T) {
	cases := []string{
		"Read [guide.md](./docs/guide.md) please",
		"[main.go](/abs/root/src/main.go)",
		"[main.go](./src/main.go)",
		"mix [a.ts](./src/a.ts) and $web/review and /web/build",
	}
	for _, input := range cases {
		doc := clientui.PromptDocument(input)
		got := clientui.CanonicalPrompt(doc)
		if got != input {
			t.Errorf("round trip of %q = %q", input, got)
		}
	}

	// A freshly inserted file token canonicalizes with ./ prefix on bare relative path.
	doc := clientui.PromptFileTokenDoc("main.go", "src/main.go")
	canon := clientui.CanonicalPrompt(doc)
	if canon != "[main.go](./src/main.go) " {
		t.Errorf("fresh file token canonical = %q, want [main.go](./src/main.go)", canon)
	}
	spans := clientui.PromptSpans(doc)
	if len(spans) != 1 || spans[0].Kind != clientui.PromptFileToken {
		t.Fatalf("PromptSpans on file token = %+v, want one PromptFileToken", spans)
	}
	// Backspace inside token deletes whole token + trailing space.
	a, b, ok := clientui.PromptDeletionRange(doc, spans[0].End, spans[0].End)
	if !ok || a != 0 || b != spans[0].EndWithSpace {
		t.Errorf("deletion range = (%d,%d,%v), want whole token removed", a, b, ok)
	}

	// URLs stay plain text and round-trip verbatim without becoming tokens.
	urlText := "see [site](https://example.com) and [mail](mailto:a@b.c)"
	urlDoc := clientui.PromptDocument(urlText)
	if len(clientui.PromptSpans(urlDoc)) != 0 {
		t.Errorf("web/mailto link became a file mention token")
	}
	if got := clientui.CanonicalPrompt(urlDoc); got != urlText {
		t.Errorf("URL prompt canonical = %q, want %q", got, urlText)
	}

	// Bubble spans render file and skill glyph objects without error.
	spansOut, objs := clientui.PromptBubbleSpans(&ui.Theme{Dark: false}, "Look [a.md](./a.md) $web/review", "")
	if len(objs) != 2 || len(spansOut) == 0 {
		t.Errorf("bubble spans objects = %d, want 2 tokens", len(objs))
	}
}
