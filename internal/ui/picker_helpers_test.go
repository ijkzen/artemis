package ui

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

// clickLabelled clicks the first element whose accessible label starts with
// prefix. A picker chip's label names the value it shows, so a test that
// pins the whole string breaks whenever the value changes; the prefix names
// the control instead.
func clickLabelled(t *testing.T, tt *ui.Tester, prefix string) {
	t.Helper()
	for _, text := range tt.Texts() {
		if !strings.HasPrefix(text, prefix) {
			continue
		}
		if err := tt.Click(text); err == nil {
			return
		}
	}
	t.Fatalf("no element labelled %q: %q", prefix, tt.Texts())
}

// hasLabelled reports whether an accessible label starts with prefix.
func hasLabelled(tt *ui.Tester, prefix string) bool {
	for _, text := range tt.Texts() {
		if strings.HasPrefix(text, prefix) {
			return true
		}
	}
	return false
}

// labelledRect is the box of the first element whose accessible label starts
// with prefix, for geometry assertions on a chip whose value varies.
func labelledRect(tt *ui.Tester, prefix string) (ui.Rect, bool) {
	for _, text := range tt.Texts() {
		if !strings.HasPrefix(text, prefix) {
			continue
		}
		if rect, ok := tt.Find(text); ok {
			return rect, true
		}
	}
	return ui.Rect{}, false
}
