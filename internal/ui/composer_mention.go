package ui

import (
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/richtext"

	"github.com/ijkzen/artemis/internal/clientui"
)

// @file mention panel state and behavior on the shared composer. The panel
// floats above the composer card like slashOverlay and inserts a file token
// in place of the `@query` trigger at the caret without touching surrounding
// text. Trigger/parser rules live in clientui.FileMentionQuery.

type fileMentionState struct {
	doc       *richtext.Document
	version   uint64
	dismissed bool
	index     int
	reset     bool
	reveal    bool
}

func (co *composer) fileMentionActive() bool {
	if co.actions.Files == nil {
		return false
	}
	if co.fileState.doc != co.doc || co.fileState.version != co.doc.Version() {
		co.fileState.doc = co.doc
		co.fileState.version = co.doc.Version()
		co.fileState.dismissed = false
		co.fileState.index = 0
		co.fileState.reset = true
		co.fileState.reveal = true
	}
	if co.fileState.dismissed {
		return false
	}
	_, q, ok := co.fileTrigger()
	if !ok {
		return false
	}
	if co.actions.SearchFiles != nil {
		co.actions.SearchFiles(q)
	}
	return true
}

func (co *composer) fileTrigger() (int, string, bool) {
	_, caret := co.doc.Selection()
	return clientui.FileMentionQuery(co.doc.Text().String(), caret)
}

func (co *composer) fileItems() []clientui.FileMentionItem {
	if !co.fileMentionActive() {
		return nil
	}
	return co.actions.Files()
}

func (co *composer) fileSelection(items []clientui.FileMentionItem) int {
	if len(items) == 0 {
		return 0
	}
	if co.fileState.reset {
		return 0
	}
	return min(max(co.fileState.index, 0), len(items)-1)
}

func (co *composer) fileMove(step int) bool {
	items := co.fileItems()
	if len(items) > 0 {
		co.fileState.reset = false
		co.fileState.reveal = true
		co.fileState.index = min(max(co.fileSelection(items)+step, 0), len(items)-1)
	}
	return true
}

func (co *composer) chooseFile(entry clientui.FileMentionItem) {
	start, _, ok := co.fileTrigger()
	if !ok {
		return
	}
	_, caret := co.doc.Selection()
	if start < 0 || start > caret {
		return
	}
	n := clientui.PromptFileTokenRunes(entry.Name)
	co.doc.Edit(func(e *richtext.Edit) {
		e.Replace(start, caret, clientui.PromptFileTokenDoc(entry.Name, entry.MentionPath))
		e.Select(start+n, start+n)
	})
	co.fileState.dismissed = true
	co.input.Focus()
}

func (co *composer) handleFileMentionKey(key ui.Key, mods ui.Modifiers) bool {
	if mods != 0 || !co.fileMentionActive() {
		return false
	}
	items := co.fileItems()
	switch key {
	case ui.KeyEscape:
		co.fileState.dismissed = true
		return true
	case ui.KeyUp:
		return co.fileMove(-1)
	case ui.KeyDown:
		return co.fileMove(1)
	case ui.KeyTab:
		if len(items) > 0 {
			co.chooseFile(items[co.fileSelection(items)])
			return true
		}
		return true
	case ui.KeyEnter:
		if len(items) > 0 {
			co.chooseFile(items[co.fileSelection(items)])
		}
		// Enter never sends while the @file panel is open (ZCode behavior).
		return true
	default:
		return false
	}
}

func (co *composer) fileMentionOverlay(c *ui.Context, card ui.Element) {
	t := c.Theme()
	ui.Overlay(c, func() {
		panel := ui.Column(c.Key("file-mention-panel")).Width(co.slashWidth)
		clientui.ComposerPanelSurface(t, panel, slashPanelRadius)
		clientui.AnimateMenuAbovePanel(panel)
		panel.Children(func() {
			clientui.FileMentionPanelBody(c, co.fileItems(), co.fileSelection(co.fileItems()),
				slashPanelMaxHeight, co.fileState.reveal, co.fileMentionLoading(), func(entry clientui.FileMentionItem) {
					co.chooseFile(entry)
				})
			co.fileState.reveal = false
		})
		panel.AttachTo(card, ui.AnchorTopStart, ui.AnchorBottomStart).Margin(0, 0, 4, 0)
		if panel.PressedOutside() {
			co.fileState.dismissed = true
		}
	})
}

func (co *composer) fileMentionLoading() bool {
	return co.actions.FilesLoading != nil && co.actions.FilesLoading()
}
