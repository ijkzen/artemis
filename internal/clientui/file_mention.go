package clientui

import (
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// FileMentionItem is one row in the composer's @file mention panel.
type FileMentionItem struct {
	// Name is the file base name shown as the row title.
	Name string
	// RelativePath is the path relative to the searched root (detail line).
	RelativePath string
	// RootName is the searched root's base name shown as a right-side badge.
	RootName string
	// MentionPath is the path written into the prompt link target: relative
	// to the session cwd for the cwd root, absolute for other roots.
	MentionPath string
	// AbsPath is the canonical absolute path, used as the stable row ID.
	AbsPath string
}

// FileMentionPanelBody renders the scrolling file mention list with root-name
// badges (ZCode fileMentionProvider + ContextMentionOptionContent), a loading
// row while a fresh query has no results yet, or an empty row.
func FileMentionPanelBody(c *ui.Context, items []FileMentionItem, selected int, maxHeight float32, reveal bool, loading bool, onChoose func(FileMentionItem)) {
	t := c.Theme()
	menuTheme := ComposerMenuTheme(t)
	ui.Column(c).Children(func() {
		list := ui.Scroll(c).Key("file-mention-list").MaxHeight(maxHeight).Padding(SlashListInset)
		list.Children(func() {
			switch {
			case len(items) == 0 && loading:
				fileMentionStatusRow(c, "loading", message(c, "composer.mention.files.loading", nil))
			case len(items) == 0:
				fileMentionStatusRow(c, "empty", message(c, "composer.mention.files.empty", nil))
			default:
				for i, item := range items {
					item := item
					chosen := i == selected
					row := ui.ButtonBase(c.Key("file-mention-row-"+item.AbsPath)).Padding(Space0, Space12).
						Gap(Space8).AlignItems(ui.Center).MinHeight(SlashRowHeight).Radius(12).Justify(ui.Start)
					// Unique accessible label by full path; visible title is the base name.
					row.Label(item.AbsPath)
					switch {
					case chosen:
						row.Background(menuTheme.Accent)
					case row.Pressed(), row.Hovered():
						row.Background(menuTheme.AccentHover)
					}
					row.Children(func() {
						textColor := menuTheme.Text
						if chosen {
							textColor = menuTheme.AccentText
						}
						ui.Icon(c, icons.File).FontSize(16).TextColor(textColor)
						ui.Text(c, item.Name).FontSize(13).FontWeight(500).TextColor(textColor).SingleLine().Shrink(0)
						ui.Text(c, item.RelativePath).FontSize(13).TextColor(t.TextMuted).SingleLine().Grow(1)
						if item.RootName != "" {
							ui.Text(c, item.RootName).FontSize(13).TextColor(t.TextMuted).SingleLine()
						}
					})
					if row.Clicked() {
						onChoose(item)
					}
					if chosen && reveal {
						row.ScrollIntoView()
					}
				}
			}
		})
	})
}

func fileMentionStatusRow(c *ui.Context, state, text string) {
	t := c.Theme()
	row := ui.Row(c.Key("file-mention-"+state)).Padding(Space0, Space12).
		AlignItems(ui.Center).MinHeight(SlashRowHeight).Radius(12).Label(text)
	row.Children(func() {
		ui.Text(c, text).FontSize(13).SingleLine().TextColor(t.TextMuted)
	})
}

// FileMentionQuery finds the active `@query` trigger ending at rune caret in
// the composer's raw document string (object replacement runes included as
// one rune each, matching richtext selection offsets). It returns the rune
// index of '@' and the query after it. '@' opens a trigger only at the start
// of text or after whitespace, and the query cannot contain whitespace,
// another '@', or an object replacement rune.
func FileMentionQuery(raw string, caret int) (start int, query string, ok bool) {
	runes := []rune(raw)
	if caret < 0 || caret > len(runes) {
		return 0, "", false
	}
	for i := caret - 1; i >= 0; i-- {
		r := runes[i]
		if r == '@' {
			if i == 0 || promptIsSpaceByte(runes[i-1]) {
				return i, string(runes[i+1 : caret]), true
			}
			return 0, "", false
		}
		if promptIsSpaceByte(r) || r == '\uFFFC' || r == '[' || r == ']' || r == '(' {
			return 0, "", false
		}
	}
	return 0, "", false
}

func promptIsSpaceByte(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\r', '\v', '\f':
		return true
	default:
		return false
	}
}
