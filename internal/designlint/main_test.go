package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The tool's own contract: each rule fires on a source that breaches it and
// stays silent on a conforming one, a waiver forgives exactly its case, a
// stale waiver fails the run, and a shared-container anchor fails when the
// inset it pins is moved or deleted.

// writeSource creates one scanned file under dir and returns its path.
func writeSource(t *testing.T, dir, name, source string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// rulesOf reduces lintFile's result to "rule text" pairs for comparison.
func rulesOf(t *testing.T, path string) map[string]bool {
	t.Helper()
	satisfied := map[int]bool{}
	out := map[string]bool{}
	for _, v := range lintFile(path, sharedContainers, satisfied) {
		out[v.rule+" "+v.text] = true
	}
	return out
}

// TestRulesFireOnBreaches pins each rule's boundary against one synthetic
// file that breaks every rule and one that breaks none.
func TestRulesFireOnBreaches(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	bad := writeSource(t, dir, "bad.go", `package ui

import "github.com/egoist/mygo/ui"

func build(c *ui.Context) {
	_ = ui.Row(c).Padding(13).Gap(7)
	_ = ui.Box(c).Background(ui.Hex("#ff00ff"))
	_ = ui.Text(c, "x").FontSize(19)
	_ = ui.Text(c, "y").FontSize(13)
	_ = ui.Icon(c, icons.X).FontSize(10)
}
`)
	got := rulesOf(t, bad)
	for _, want := range []string{
		"spacing-scale Padding(13) is off the spacing scale",
		"spacing-scale Gap(7) is off the spacing scale",
		"raw-color raw color ui.Hex(\"#ff00ff\"): use a theme token or record a reviewed waiver",
		"font-size-scale FontSize(19) is off the type scale",
	} {
		if !got[want] {
			t.Fatalf("the breach %q was not reported: %v", want, got)
		}
	}
	// A scale member, a scaled expression, and an icon glyph are not text
	// the type scale governs.
	for _, absent := range []string{
		"font-size-scale FontSize(13) is off the type scale",
		"font-size-scale FontSize(10) is off the type scale",
	} {
		if got[absent] {
			t.Fatalf("the conforming case %q was reported: %v", absent, got)
		}
	}
	good := writeSource(t, dir, "good.go", `package ui

import "github.com/egoist/mygo/ui"

func build(c *ui.Context) {
	_ = ui.Row(c).Padding(0, 16).Gap(clientui.Space12)
	_ = ui.Box(c).Background(c.Theme().Surface)
	_ = ui.Text(c, "x").FontSize(14)
}
`)
	if got := rulesOf(t, good); len(got) != 0 {
		t.Fatalf("the conforming file reported %v", got)
	}
}

// TestAnchorFailsWhenTheInsetMoves pins the shared-container rule: the
// anchor is satisfied by the exact call, fails when the inset changes, and
// never reports a file the anchor does not belong to.
func TestAnchorFailsWhenTheInsetMoves(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	anchor := sharedContainers[0]
	anchor.file = filepath.Join(dir, "settings.go")
	anchors := []sharedContainer{anchor}

	satisfying := writeSource(t, dir, "settings.go", "package ui\n\nfunc (d *Desktop) settingsPage(c *ui.Context) {\n\t_ = ui.Column(c).Padding(clientui.SettingsPanelInset, clientui.SettingsPanelInset, clientui.SettingsPanelInset, 0)\n}\n")
	satisfied := map[int]bool{}
	if got := lintFile(satisfying, anchors, satisfied); len(got) != 0 {
		t.Fatalf("the intact anchor reported %v", got)
	}
	if !satisfied[0] {
		t.Fatal("the intact anchor was never marked satisfied")
	}

	changed := writeSource(t, dir, "changed.go", "package ui\n\nfunc (d *Desktop) settingsPage(c *ui.Context) {\n\t_ = ui.Column(c).Padding(0, 0, 0, 0)\n}\n")
	anchors[0].file = filepath.Join(dir, "changed.go")
	if got := lintFile(changed, anchors, map[int]bool{}); len(got) != 1 {
		t.Fatalf("the moved inset reported %v, want exactly the anchor breach", got)
	}

	// A third file whose body is fine but whose anchor lives elsewhere: the
	// tool must not report anchors the file does not own.
	anchors[0].file = filepath.Join(dir, "settings.go")
	other := writeSource(t, dir, "other.go", "package ui\n\nfunc (d *Desktop) elsewhere(c *ui.Context) {}\n")
	if got := lintFile(other, anchors, map[int]bool{}); len(got) != 0 {
		t.Fatalf("a file without the anchor reported %v", got)
	}
}

// TestAllowDirectivesForgiveTheirFunction pins the inline waiver contract:
// a directive waives its rules inside its own function only, an identical
// breach in another function still reports, a directive whose rule no
// longer fires is stale, and a malformed directive is a finding of its
// own that nothing can forgive.
func TestAllowDirectivesForgiveTheirFunction(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	allowed := writeSource(t, dir, "allowed.go", `package ui

import "github.com/egoist/mygo/ui"

// scrimmed draws one scrim.
//
// designlint:allow raw-color: the reference's scrim; reviewed 2026-12-23.
func scrimmed(c *ui.Context) {
	_ = ui.Box(c).Background(ui.RGBA(0, 0, 0, 0.4))
}

// scrimmedAgain draws the same scrim without a directive.
func scrimmedAgain(c *ui.Context) {
	_ = ui.Box(c).Background(ui.RGBA(0, 0, 0, 0.4))
}
`)
	satisfied := map[int]bool{}
	violations := lintFile(allowed, nil, satisfied)
	if len(violations) != 1 {
		t.Fatalf("the directed function must be forgiven and the undirected one reported: %v", violations)
	}
	if violations[0].fn != "scrimmedAgain" {
		t.Fatalf("the survivor is %q, want the undirected function", violations[0].fn)
	}

	// A directive on a clean function is stale: the breach it forgave is
	// gone, so the comment must go too.
	stale := writeSource(t, dir, "stale.go", `package ui

// clean draws nothing breaching.
//
// designlint:allow raw-color: the breach was fixed; delete me.
func clean(c *ui.Context) {
	_ = ui.Box(c).Background(c.Theme().Surface)
}
`)
	if violations := lintFile(stale, nil, map[int]bool{}); len(violations) != 1 ||
		violations[0].rule != RuleDirective || !strings.HasPrefix(violations[0].text, "stale designlint:allow") {
		t.Fatalf("the stale directive must be reported: %v", violations)
	}

	malformed := writeSource(t, dir, "malformed.go", `package ui

// noReason waives without a written justification.
//
// designlint:allow raw-color:
func noReason(c *ui.Context) {}

// unknownRule names a rule the tool does not check.
//
// designlint:allow mystery-rule: looks plausible.
func unknownRule(c *ui.Context) {}
`)
	found := map[string]bool{}
	for _, v := range lintFile(malformed, nil, map[int]bool{}) {
		found[v.rule+" "+v.text] = true
	}
	if len(found) != 2 || !found["design-directive malformed designlint:allow directive: the reason is empty: designlint:allow(<rule>: \"why\")"] {
		t.Fatalf("the malformed directives must be findings: %v", found)
	}
	if !anyPrefix(found, "design-directive designlint:allow names the unknown rule \"mystery-rule\"") {
		t.Fatalf("the unknown rule must be a finding: %v", found)
	}
}

// anyPrefix reports whether one of the entries starts with the prefix.
func anyPrefix(found map[string]bool, prefix string) bool {
	for entry := range found {
		if strings.HasPrefix(entry, prefix) {
			return true
		}
	}
	return false
}
