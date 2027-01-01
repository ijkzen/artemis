package mobileui

import (
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/richtext"

	"github.com/ijkzen/artemis/internal/clientui"
)

// Mobile @file mention state and overlay mirroring desktop composer_mention.go.
// Touch rows are chosen by tap; physical keyboard arrows/Enter/Esc also work
// through onKey and OverlayShortcut.

type mobileFileMentionState struct {
	doc       *richtext.Document
	version   uint64
	dismissed bool
	index     int
	reset     bool
	reveal    bool
}

func (co *mobileComposer) fileMentionActive() bool {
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

func (co *mobileComposer) fileTrigger() (int, string, bool) {
	_, caret := co.doc.Selection()
	return clientui.FileMentionQuery(co.doc.Text().String(), caret)
}

func (co *mobileComposer) fileItems() []clientui.FileMentionItem {
	if !co.fileMentionActive() {
		return nil
	}
	return co.actions.Files()
}

func (co *mobileComposer) fileSelection(items []clientui.FileMentionItem) int {
	if len(items) == 0 || co.fileState.reset {
		return 0
	}
	return min(max(co.fileState.index, 0), len(items)-1)
}

func (co *mobileComposer) chooseFile(entry clientui.FileMentionItem) {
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

func (co *mobileComposer) handleFileMentionKey(key ui.Key, mods ui.Modifiers) bool {
	if mods != 0 || !co.fileMentionActive() {
		return false
	}
	items := co.fileItems()
	switch key {
	case ui.KeyEscape:
		co.fileState.dismissed = true
		return true
	case ui.KeyUp:
		if len(items) > 0 {
			co.fileState.reset = false
			co.fileState.reveal = true
			co.fileState.index = min(max(co.fileSelection(items)-1, 0), len(items)-1)
		}
		return true
	case ui.KeyDown:
		if len(items) > 0 {
			co.fileState.reset = false
			co.fileState.reveal = true
			co.fileState.index = min(co.fileSelection(items)+1, len(items)-1)
		}
		return true
	case ui.KeyTab:
		if len(items) > 0 {
			co.chooseFile(items[co.fileSelection(items)])
		}
		return true
	case ui.KeyEnter:
		if len(items) > 0 {
			co.chooseFile(items[co.fileSelection(items)])
		}
		return true
	default:
		return false
	}
}

func (co *mobileComposer) fileMentionOverlay(c *ui.Context, card ui.Element) {
	t := c.Theme()
	ui.Overlay(c, func() {
		panel := ui.Column(c.Key("file-mention-panel")).Width(co.slashWidth)
		clientui.ComposerPanelSurface(t, panel, 16)
		clientui.AnimateMenuAbovePanel(panel)
		panel.Children(func() {
			loading := co.actions.FilesLoading != nil && co.actions.FilesLoading()
			items := co.fileItems()
			clientui.FileMentionPanelBody(c, items, co.fileSelection(items), mobileSlashMaxHeight,
				co.fileState.reveal, loading, func(entry clientui.FileMentionItem) {
					co.chooseFile(entry)
				})
			co.fileState.reveal = false
		})
		panel.AttachTo(card, ui.AnchorTopStart, ui.AnchorBottomStart).Margin(0, 0, 4, 0)
		if panel.PressedOutside() {
			co.fileState.dismissed = true
		}
		if panel.OverlayShortcut(0, ui.KeyEscape) {
			co.fileState.dismissed = true
		}
	})
}
