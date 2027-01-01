package ui

import (
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
)

// Subagent sessions live in the right side pane as read-only tabs, matching
// ZCode's SubagentSessionSidePane: they are not rows in the left session
// tree, one tab per child session id, reused when opened again, and focused
// alongside the main session so their projection stays live.

const paneTabSubagentPrefix = "subagent:"

// paneSubagentTabKind names one child session's tab.
func paneSubagentTabKind(childSessionID string) string {
	return paneTabSubagentPrefix + childSessionID
}

// paneTabSubagentChild reports whether a pane tab kind is a subagent session
// tab and returns its child session id.
func paneTabSubagentChild(kind string) (string, bool) {
	if strings.HasPrefix(kind, paneTabSubagentPrefix) {
		return strings.TrimPrefix(kind, paneTabSubagentPrefix), true
	}
	return "", false
}

// paneSubagentState is one subagent tab's transcript view state, UI-thread
// only: its keyed list, scroll place, and disclosures.
type paneSubagentState struct {
	transcript *transcript
	revision   uint64
}

// openPaneSubagent opens (or focuses) the read-only side tab for one
// subagent child session.
func (d *Desktop) openPaneSubagent(agent clientcore.ActivitySubagent) {
	childID := agent.ChildSessionID
	if childID == "" {
		return
	}
	server, _, ok := d.activeServer()
	if !ok {
		return
	}
	// The pane's tabs belong to the main session's workspace; the view has
	// already called syncPane, but a menu-driven open may arrive first.
	d.syncPane()
	kind := paneSubagentTabKind(childID)
	d.mu.Lock()
	if d.paneSubagentTitles == nil {
		d.paneSubagentTitles = map[string]string{}
	}
	if title := strings.TrimSpace(agent.Title); title != "" {
		d.paneSubagentTitles[childID] = title
	} else if d.paneSubagentTitles[childID] == "" {
		for _, summary := range server.Summaries() {
			if string(summary.ID) == childID {
				d.paneSubagentTitles[childID] = summary.Title
				break
			}
		}
	}
	d.paneOpen = true
	found := -1
	for i, tab := range d.paneTabs {
		if tab == kind {
			found = i
			break
		}
	}
	if found >= 0 {
		d.paneActive = found
	} else {
		d.paneTabs = append(d.paneTabs, kind)
		d.paneActive = len(d.paneTabs) - 1
	}
	d.mu.Unlock()
	d.updateSessionFocus()
}

// updateSessionFocus keeps the main session and the active subagent side
// tab's child session focused, so both projections stay live. Desktop allows
// four focused sessions per server; the shell holds at most two.
func (d *Desktop) updateSessionFocus() {
	server, _, ok := d.activeServer()
	if !ok {
		return
	}
	var ids []clientcore.ID
	d.mu.Lock()
	if d.activeSessionID != "" {
		ids = append(ids, clientcore.ParseID(d.activeSessionID))
	}
	if d.paneOpen && d.paneActive >= 0 && d.paneActive < len(d.paneTabs) {
		if child, ok := paneTabSubagentChild(d.paneTabs[d.paneActive]); ok && child != "" &&
			(string(d.activeSessionID) == "" || child != d.activeSessionID) {
			ids = append(ids, clientcore.ParseID(child))
		}
	}
	d.mu.Unlock()
	_ = server.SetFocus(ids)
}

// pruneSubagentPaneTabs closes subagent tabs whose child session no longer
// exists in the session list. It runs from the view so a deleted child closes
// its tab without a separate event path; other tabs and workspaces stay put.
func (d *Desktop) pruneSubagentPaneTabs(server *clientcore.ServerCore) {
	if server == nil || server.State() != clientkit.StateLive {
		return
	}
	known := map[string]bool{}
	for _, summary := range server.Summaries() {
		known[string(summary.ID)] = true
	}
	removed := false
	pruneTabs := func(tabs []string, active int) ([]string, int) {
		kept := make([]string, 0, len(tabs))
		previousKind := ""
		if active >= 0 && active < len(tabs) {
			previousKind = tabs[active]
		}
		for _, tab := range tabs {
			if child, ok := paneTabSubagentChild(tab); ok && !known[child] {
				removed = true
				continue
			}
			kept = append(kept, tab)
		}
		if len(kept) == len(tabs) {
			return tabs, active
		}
		if len(kept) == 0 {
			return []string{paneTabLauncher}, 0
		}
		if active >= 0 && active < len(tabs) && tabs[active] == previousKind {
			for i, tab := range kept {
				if tab == previousKind {
					return kept, i
				}
			}
		}
		return kept, max(0, min(active, len(kept)-1))
	}
	d.mu.Lock()
	if len(d.paneTabs) > 0 {
		d.paneTabs, d.paneActive = pruneTabs(d.paneTabs, d.paneActive)
	}
	for workspace, tabs := range d.paneTabsByWS {
		kept, _ := pruneTabs(tabs, d.paneActiveByWS[workspace])
		if len(kept) != len(tabs) {
			d.paneTabsByWS[workspace] = kept
			if kept[0] == paneTabLauncher && len(kept) == 1 {
				d.paneActiveByWS[workspace] = 0
			}
		}
	}
	if d.paneSubagentTitles != nil {
		for child := range d.paneSubagentTitles {
			if !known[child] {
				delete(d.paneSubagentTitles, child)
			}
		}
	}
	d.mu.Unlock()
	if removed {
		if d.paneTranscripts != nil {
			for child := range d.paneTranscripts {
				if !known[child] {
					delete(d.paneTranscripts, child)
				}
			}
		}
		d.updateSessionFocus()
	}
}

// subagentPaneTitle resolves a subagent tab's label: the child's current
// summary title, the title remembered when opened, then the generic noun.
func (d *Desktop) subagentPaneTitle(c *ui.Context, server *clientcore.ServerCore, childID string) string {
	if server != nil {
		for _, summary := range server.Summaries() {
			if string(summary.ID) == childID && strings.TrimSpace(summary.Title) != "" {
				return summary.Title
			}
		}
	}
	d.mu.Lock()
	title := d.paneSubagentTitles[childID]
	d.mu.Unlock()
	if strings.TrimSpace(title) != "" {
		return title
	}
	return msg(c, "sidepane.subagent", nil)
}

// subagentSessionPane renders one child session's read-only conversation in
// the side pane: its live projection's transcript, with no composer or
// composer-owned actions.
func (d *Desktop) subagentSessionPane(c *ui.Context, childID string, width float32) {
	t := c.Theme()
	server, _, ok := d.activeServer()
	if !ok {
		ui.Column(c.Key("subagent-pane-empty")).Grow(1).Justify(ui.Center).AlignItems(ui.Center).
			Children(func() {
				ui.Text(c, msg(c, "sidepane.subagentOpening", nil)).TextColor(t.TextMuted)
			})
		return
	}
	proj, ok := server.Session(clientcore.ParseID(childID))
	if !ok {
		ui.Column(c.Key("subagent-pane-empty")).Grow(1).Justify(ui.Center).AlignItems(ui.Center).
			Children(func() {
				ui.Text(c, msg(c, "sidepane.subagentOpening", nil)).TextColor(t.TextMuted)
			})
		return
	}
	if proj.Stale {
		ui.Column(c.Key("subagent-pane-stale")).Grow(1).Justify(ui.Center).AlignItems(ui.Center).
			Children(func() {
				ui.Text(c, msg(c, "transcript.stale", nil)).TextColor(t.TextMuted)
			})
		return
	}
	if d.paneTranscripts == nil {
		d.paneTranscripts = map[string]*paneSubagentState{}
	}
	state := d.paneTranscripts[childID]
	if state == nil {
		tr := newTranscript()
		tr.keyPrefix = "subagent:" + childID + ":"
		state = &paneSubagentState{transcript: tr}
		d.paneTranscripts[childID] = state
	}
	rev := d.core.Revision()
	if state.revision != rev {
		live := clientui.BuildTranscript(&proj)
		state.transcript.syncHistoryFolding(live)
		state.transcript.SetEntries(live)
		state.transcript.setMore(false)
		state.transcript.earlier = nil
		state.revision = rev
	}
	state.transcript.copied = func(id string) bool { return d.transcriptCopied[id] }
	state.transcript.onOpenFile = d.openTranscriptFilePreview
	state.transcript.images = d.imageStore()
	state.transcript.onOpenImage = d.openTranscriptImages
	state.transcript.view(c, width, d.copyTranscript, d.subagentTranscriptAttachment(proj))
}

// subagentTranscriptAttachment opens one attachment from the child's
// transcript: pictures as their own gallery, text in the side pane preview.
func (d *Desktop) subagentTranscriptAttachment(proj clientcore.SessionProjection) func(string, clientui.TranscriptAttachment) {
	return func(rowID string, att clientui.TranscriptAttachment) {
		switch clientui.AttachmentViewOf(att.Name, att.Mime) {
		case clientui.AttachmentViewImage:
			index := 0
			refs := make([]attachmentRef, 0, len(proj.Messages))
			for _, message := range proj.Messages {
				if string(message.ID) != rowID {
					continue
				}
				for _, item := range message.Attachments {
					if clientui.AttachmentViewOf(item.Filename, item.Mime) != clientui.AttachmentViewImage {
						continue
					}
					ref := transcriptRef(clientui.TranscriptAttachment{
						ID:   string(item.ID),
						Name: item.Filename,
						Mime: item.Mime,
					})
					if ref.id == att.ID {
						index = len(refs)
					}
					refs = append(refs, ref)
				}
				break
			}
			if len(refs) == 0 {
				refs = []attachmentRef{transcriptRef(att)}
			}
			d.hydrateTranscriptImageRefs(refs)
			d.openImageViewer(refs, index)
		case clientui.AttachmentViewText:
			d.openTextPane(transcriptRef(att))
		}
	}
}
