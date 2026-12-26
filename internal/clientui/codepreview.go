package clientui

import (
	"github.com/egoist/mygo/ui/editor"
)

// NewReadOnlyCodeEditor builds the persistent state for a read-only,
// syntax-highlighted source preview: line numbers on, default theme token
// colors, text selectable and copyable but not editable. Keep the returned
// pointer across frames so the editor keeps its token and layout caches; only
// rebuild it when the loaded text changes. Language follows the file name or
// shebang via LanguageForText.
func NewReadOnlyCodeEditor(path, text string) *editor.State {
	buf := editor.NewBuffer(text)
	buf.SetLanguage(editor.LanguageForText(path, text))
	return &editor.State{
		Buffer:          buf,
		ReadOnly:        true,
		LineNumbers:     editor.LineNumbersOn,
		LineHeight:      1.5,
		TabSize:         4,
		NoActiveLine:    true,
		NoFolding:       true,
		NoIndentGuides:  true,
		NoScrollPastEnd: true,
		Label:           path,
	}
}
