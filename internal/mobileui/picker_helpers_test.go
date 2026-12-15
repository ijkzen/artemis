package mobileui

import (
	"strings"

	"github.com/egoist/mygo/ui"
)

// labelledRect is the box of the first element whose accessible label starts
// with prefix, for geometry assertions on a control whose value varies.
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
