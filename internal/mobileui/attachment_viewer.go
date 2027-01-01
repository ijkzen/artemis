package mobileui

import (
	"context"
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The Mobile's attachment viewers: a picture chip opens the fullscreen
// lightbox — the images of its scope as the gallery the arrows walk — and
// a text-like chip opens the preview dialog the reference's mobile shell
// falls back to (ChatMediaAttachmentPreviewDialog.tsx). A draft's
// attachment reads its local path; a sent one fetches the server's copy.

// attachmentRef names one attachment a viewer can open: the server
// reference a sent or uploaded chip carries, or the local path a draft
// holds until its session exists.
type attachmentRef struct {
	name      string
	mime      string
	id        string
	path      string
	imagePath string
	url       string
	// data is already-fetched original bytes reused from the thumbnail cache.
	data []byte
}

// composerRef is the viewer's view of one composer chip.
func composerRef(att AttachedFile) attachmentRef {
	return attachmentRef{
		name: att.Name, mime: att.Mime,
		id:   string(att.Ref.AttachmentID),
		path: att.Path,
	}
}

// transcriptRef is the viewer's view of one prompt attachment.
func transcriptRef(att clientui.TranscriptAttachment) attachmentRef {
	return attachmentRef{name: att.Name, mime: att.Mime, id: att.ID}
}

// key is the viewer's stable identity, for the fetch gen's state.
func (r attachmentRef) key() string {
	if r.id != "" {
		return "att:" + r.id
	}
	if r.path != "" {
		return "att:local:" + r.path
	}
	return "att:src:" + r.imagePath + "|" + r.url
}

// imageStore lazily creates the transcript thumbnail cache backed by the
// active server connection.
func (m *Mobile) imageStore() *clientui.ImageStore {
	if m.imgStore == nil {
		m.imgStore = clientui.NewImageStore(m.fetchTranscriptImage)
	}
	return m.imgStore
}

func transcriptImageViewerRef(img clientui.TranscriptImage) attachmentRef {
	name := img.Name
	if name == "" {
		name = img.Alt
	}
	return attachmentRef{
		name: name, mime: img.Mime, id: img.AttachmentID,
		imagePath: img.Path, url: img.URL,
	}
}

func (m *Mobile) hydrateTranscriptImageRefs(refs []attachmentRef) {
	cache := m.imageStore()
	for i, ref := range refs {
		if len(ref.data) == 0 {
			refs[i].data = cache.CachedBytes(clientui.TranscriptImage{
				AttachmentID: ref.id, Path: ref.imagePath, URL: ref.url,
			})
		}
	}
}

// openTranscriptImages opens the Markdown lightbox on a clicked image group.
func (m *Mobile) openTranscriptImages(images []clientui.TranscriptImage, index int) {
	if len(images) == 0 || index < 0 || index >= len(images) {
		return
	}
	refs := make([]attachmentRef, len(images))
	for i, img := range images {
		refs[i] = transcriptImageViewerRef(img)
	}
	m.hydrateTranscriptImageRefs(refs)
	m.openImageViewer(refs, index)
}

func (m *Mobile) fetchTranscriptImage(img clientui.TranscriptImage) ([]byte, error) {
	server, proj, hasSession := m.activeSession()
	if !hasSession {
		return nil, fmt.Errorf("mobileui: no open session to fetch %s from", img.Name)
	}
	conn := server.Connection()
	loader := clientui.ImageSourceLoader{
		Attachment: func(id string) ([]byte, error) {
			content, err := conn.GetAttachment(context.Background(), id)
			if err != nil {
				return nil, fmt.Errorf("mobileui: fetch attachment %s: %w", id, err)
			}
			return content.Data, nil
		},
		Workspace: func(p string) ([]byte, error) {
			scope := clientkit.FileScope{Root: proj.Session.Directory, SessionID: string(proj.Session.ID)}
			content, err := conn.GetWorkspaceFileMedia(context.Background(), proj.Session.WorkspaceID, p, scope)
			if err != nil && scope.Root != "" {
				content, err = conn.GetWorkspaceFileMedia(context.Background(), proj.Session.WorkspaceID, p)
			}
			if err != nil {
				return nil, err
			}
			return content.Data, nil
		},
	}
	return loader.Load(img)
}

// openComposerAttachment opens one composer chip's viewer: a picture in
// the lightbox, with the composer's other image chips as its gallery; a
// text-like file in the preview dialog.
func (m *Mobile) openComposerAttachment(att AttachedFile, chipIndex int) {
	switch clientui.AttachmentViewOf(att.Name, att.Mime) {
	case clientui.AttachmentViewImage:
		refs := make([]attachmentRef, 0, len(m.composer.attachments))
		index := 0
		for i, item := range m.composer.attachments {
			if clientui.AttachmentViewOf(item.Name, item.Mime) != clientui.AttachmentViewImage {
				continue
			}
			if i == chipIndex {
				index = len(refs)
			}
			refs = append(refs, composerRef(item))
		}
		m.openImageViewer(refs, index)
	case clientui.AttachmentViewText:
		m.openPanelAttachment(composerRef(att))
	}
}

// openTranscriptAttachment opens one prompt attachment's viewer, with that
// message's other images as the lightbox's gallery.
func (m *Mobile) openTranscriptAttachment(rowID string, att clientui.TranscriptAttachment) {
	switch clientui.AttachmentViewOf(att.Name, att.Mime) {
	case clientui.AttachmentViewImage:
		refs := []attachmentRef{transcriptRef(att)}
		index := 0
		if _, session, ok := m.activeSession(); ok {
			gallery := make([]attachmentRef, 0, len(session.Messages))
			for _, message := range session.Messages {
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
						index = len(gallery)
					}
					gallery = append(gallery, ref)
				}
				break
			}
			if len(gallery) > 0 {
				refs = gallery
			}
		}
		m.hydrateTranscriptImageRefs(refs)
		m.openImageViewer(refs, index)
	case clientui.AttachmentViewText:
		m.openPanelAttachment(transcriptRef(att))
	}
}

// openImageViewer opens the lightbox on refs[index], resetting the zoom
// the earlier open held, and starts the shown image's bytes.
func (m *Mobile) openImageViewer(refs []attachmentRef, index int) {
	if len(refs) == 0 || index < 0 || index >= len(refs) {
		return
	}
	m.attViewerGen++
	items := make([]clientui.LightboxItem, len(refs))
	for i, ref := range refs {
		items[i] = clientui.LightboxItem{Name: ref.name}
	}
	m.attRefs = refs
	m.attItems = items
	m.attLightboxIndex = index
	m.attLightbox.Reset()
	m.attLightboxOpen = true
	m.ensureLightboxImage(index)
}

// closeAttachmentViewer ends the open viewer; the images' decoded bytes go
// with it, as the reference releases its object URLs on close.
func (m *Mobile) closeAttachmentViewer() {
	m.attViewerGen++
	m.attLightboxOpen = false
	m.attTextOpen = false
	m.attRefs = nil
	m.attItems = nil
}

// navigateAttachmentViewer walks the open gallery, wrapping at its ends.
func (m *Mobile) navigateAttachmentViewer(delta int) {
	if !m.attLightboxOpen || len(m.attItems) == 0 {
		return
	}
	count := len(m.attItems)
	m.attLightboxIndex = (m.attLightboxIndex + delta + count) % count
	m.ensureLightboxImage(m.attLightboxIndex)
}

// ensureLightboxImage starts one gallery image's bytes unless it already
// shows or failed. It runs on the UI thread.
func (m *Mobile) ensureLightboxImage(index int) {
	if index < 0 || index >= len(m.attItems) || index >= len(m.attRefs) {
		return
	}
	item := m.attItems[index]
	if item.Image != nil || item.Unavailable {
		return
	}
	ref := m.attRefs[index]
	gen := m.attViewerGen
	go func() {
		data, err := m.loadAttachmentBytes(ref)
		m.onMain(func() {
			if gen != m.attViewerGen || index >= len(m.attItems) {
				return
			}
			if err != nil {
				m.attItems[index].Unavailable = true
				return
			}
			// The decode runs here with every other bitmap job.
			image, imgErr := ui.DecodeImage(data)
			if imgErr != nil {
				m.attItems[index].Unavailable = true
				return
			}
			m.attItems[index].Image = image
		})
	}()
}

// loadAttachmentBytes reads one attachment's bytes: the local file a draft
// keeps, or the server's copy of a sent one. It runs off the UI thread.
func (m *Mobile) loadAttachmentBytes(ref attachmentRef) ([]byte, error) {
	if len(ref.data) > 0 {
		return ref.data, nil
	}
	if ref.path != "" {
		return clientui.ReadLocalImageFile(ref.path)
	}
	if ref.imagePath != "" || ref.url != "" {
		return m.fetchTranscriptImage(clientui.TranscriptImage{
			AttachmentID: ref.id, Path: ref.imagePath, URL: ref.url, Name: ref.name, Mime: ref.mime,
		})
	}
	if ref.id == "" {
		return nil, fmt.Errorf("mobileui: attachment %s carries no reference", ref.name)
	}
	server, _, ok := m.activeSession()
	if !ok {
		return nil, fmt.Errorf("mobileui: no open session to fetch %s from", ref.name)
	}
	content, err := server.Connection().GetAttachment(context.Background(), ref.id)
	if err != nil {
		return nil, fmt.Errorf("mobileui: fetch attachment %s: %w", ref.name, err)
	}
	return content.Data, nil
}

// textAttachment is one open text preview's state: the attachment it names
// and the fetch that lands its bytes. A stored attachment (a server ID)
// carries the delete's in-flight mark and its failure.
type textAttachment struct {
	ref attachmentRef

	loading bool
	loaded  bool
	failed  bool
	preview clientui.TextPreview

	deleting  bool
	deleteErr string
}

// openTextDialog opens the text preview dialog on one attachment and
// starts its fetch. The reference's mobile shell opens this dialog for a
// text attachment (ChatMediaAttachmentPreviewDialog.tsx); only one is open
// at a time.
func (m *Mobile) openTextDialog(ref attachmentRef) {
	m.attViewerGen++
	m.attTextOpen = true
	m.attText = &textAttachment{ref: ref}
	gen := m.attViewerGen
	go func() {
		data, err := m.loadAttachmentBytes(ref)
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if gen != m.attViewerGen || m.attText == nil || m.attText.ref.key() != ref.key() {
				return
			}
			m.attText.loading = false
			if err != nil {
				m.attText.failed = true
				return
			}
			m.attText.preview = clientui.TextPreviewOf(data)
			m.attText.loaded = true
		})
	}()
}

// attachmentViewerView builds the open viewer over the window.
func (m *Mobile) attachmentViewerView(c *ui.Context) {
	if m.attLightboxOpen {
		clientui.Lightbox(c, &m.attLightbox, m.attItems, m.attLightboxIndex, clientui.LightboxOptions{
			OnClose:    m.closeAttachmentViewer,
			OnNavigate: m.navigateAttachmentViewer,
		})
		return
	}
	if m.attTextOpen {
		m.textAttachmentDialog(c)
	}
}

// textAttachmentDialog is the text preview the mobile shell falls back to,
// the reference's ChatMediaAttachmentPreviewDialog: a centered 12-cornered
// panel, a filename and MIME header with the close button's room, and the
// text body on the surface fill, closing by its close button, the
// backdrop, or Escape.
// designlint:allow raw-color: 黑 α dialog scrim 效果层，非调色板 token；2026-12-23 确认
func (m *Mobile) textAttachmentDialog(c *ui.Context) {
	t := c.Theme()
	m.mu.Lock()
	att := m.attText
	var snap textAttachment
	if att != nil {
		snap = *att
	}
	m.mu.Unlock()
	if att == nil {
		return
	}
	ui.Overlay(c, func() {
		width, height := c.Size()
		back := ui.Box(c.Key("att-dialog-backdrop")).Absolute().Left(0).Top(0).Right(0).Bottom(0).
			Background(ui.RGBA(0, 0, 0, 0.6)).Modal().Transition(clientui.BackdropTransition())
		if back.Clicked() || back.OverlayShortcut(0, ui.KeyEscape) {
			m.closeAttachmentViewer()
			return
		}
		// The panel keeps the reference's bounds: 1024 wide at most,
		// the phone's margin winning on the way there, and its content
		// at most 72 percent of the window's height
		// (ChatMediaAttachmentPreviewDialog.tsx:81-90).
		panel := ui.Column(c.Key("att-dialog-panel")).FillWidth().
			MaxWidth(min(width-32, 1024)).MaxHeight(height*0.72).
			Radius(12).Background(t.Background).Clip().
			Shadow(0, 10, 30, 0, ui.RGBA(0, 0, 0, 0.3)).
			Transition(clientui.DialogTransition())
		panel.Role(ui.RoleDialog).Label(snap.ref.name)
		// Clicks in the panel stay in it; only the backdrop closes.
		panel.Clicked()
		panel.Children(func() {
			// The header: the filename over the raw MIME, one hairline
			// under, the close button's room kept at its right.
			header := ui.Column(c.Key("att-dialog-header")).FillWidth().Gap(2).
				Padding(clientui.Space12, clientui.Space16, clientui.Space12, 48).
				BorderWidth(0, 0, clientui.Hairline, 0).BorderColor(t.Border)
			header.Children(func() {
				ui.Text(c, snap.ref.name).FontSize(14).FontWeight(500).SingleLine()
				ui.Text(c, displayMime(snap.ref.mime)).FontSize(12).
					SingleLine().TextColor(t.TextMuted)
			})
			if ui.Button(c, "").Label(msg(c, "common.close", nil)).Height(44).Padding(0, 12).
				Absolute().Top(clientui.Space16).Right(clientui.Space16).Size(24, 24).
				Padding(0).Center().Children(func() {
				ui.Icon(c, icons.Close).FontSize(14).TextColor(t.Text)
			}).Clicked() {
				m.closeAttachmentViewer()
			}
			if snap.ref.id != "" {
				// The stored attachment's delete: a success closes the
				// dialog, since the file it names no longer exists; a
				// failure — a still-referenced attachment — shows here.
				deleteLabel := msg(c, "attachment.delete", nil)
				if snap.deleting {
					deleteLabel = msg(c, "attachment.deleting", nil)
				}
				if ui.Button(c, deleteLabel).Disabled(snap.deleting).Clicked() {
					m.deleteTextAttachment(att)
				}
				if snap.deleteErr != "" {
					ui.Text(c, snap.deleteErr).FontSize(12).TextColor(t.Danger).SingleLine()
				}
			}
			// The body: the text on the surface fill, wrapped, within
			// the header's rest of the 72-percent panel.
			body := ui.Column(c.Key("att-dialog-body")).Grow(1).FillWidth().
				Padding(clientui.Space16).Background(t.Surface)
			body.Children(func() { textAttachmentBody(c, &snap) })
		})
		panel.AttachTo(back, ui.AnchorCenter, ui.AnchorCenter)
	})
}

// displayMime trims a MIME to the form the reference's dialog header
// shows.
func displayMime(mime string) string {
	if i := strings.Index(mime, ";"); i >= 0 {
		mime = mime[:i]
	}
	return strings.TrimSpace(mime)
}

// deleteTextAttachment removes one stored attachment from the server: a
// success closes the dialog, since the file it names no longer exists; a
// failure shows in the dialog. The click runs inside the frame, so the
// result lands through onMain.
func (m *Mobile) deleteTextAttachment(att *textAttachment) {
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	m.mu.Lock()
	if att.deleting {
		m.mu.Unlock()
		return
	}
	att.deleting = true
	att.deleteErr = ""
	gen := m.attViewerGen
	m.mu.Unlock()
	go func() {
		err := server.Connection().DeleteAttachment(context.Background(), att.ref.id)
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if m.attText != att || gen != m.attViewerGen {
				return // the dialog closed before the answer landed
			}
			att.deleting = false
			if err != nil {
				att.deleteErr = err.Error()
				return
			}
			m.closeAttachmentViewer()
		})
	}()
}

// textAttachmentBody renders the preview states shared by the dialog and
// an attachment panel tab.
func textAttachmentBody(c *ui.Context, att *textAttachment) {
	t := c.Theme()
	switch {
	case att.loading:
		ui.Row(c).Grow(1).Justify(ui.Center).AlignItems(ui.Center).Children(func() {
			ui.Text(c, msg(c, "attachment.preview.loading", nil)).
				Role(ui.RoleStatus).FontSize(13).TextColor(t.TextMuted)
		})
	case att.failed:
		ui.Row(c).Grow(1).Justify(ui.Center).AlignItems(ui.Center).Children(func() {
			ui.Text(c, msg(c, "attachment.preview.unavailable", nil)).
				Role(ui.RoleAlert).FontSize(13).TextColor(t.Danger)
		})
	default:
		switch att.preview.State {
		case clientui.TextPreviewEmpty,
			clientui.TextPreviewBinary, clientui.TextPreviewTooLarge:
			stateKey := "attachment.text.empty"
			switch att.preview.State {
			case clientui.TextPreviewBinary:
				stateKey = "attachment.text.binary"
			case clientui.TextPreviewTooLarge:
				stateKey = "attachment.text.tooLarge"
			}
			ui.Row(c).Grow(1).Justify(ui.Center).AlignItems(ui.Center).Children(func() {
				ui.Text(c, msg(c, stateKey, nil)).FontSize(13).TextColor(t.TextMuted)
			})
		default:
			ui.Scroll(c.Key("att-tab-text")).Grow(1).FillWidth().Children(func() {
				ui.Text(c, att.preview.Text).FontSize(14).LineHeight(1.5).
					TextColor(t.Text).Selectable()
			})
		}
	}
}

// openPanelAttachment opens (or focuses) the attachment's text preview tab
// in the panel and starts its fetch once. Text tabs fetch per tab state, so
// several attachments load and stay open independently.
func (m *Mobile) openPanelAttachment(ref attachmentRef) {
	key := ref.key()
	m.mu.Lock()
	if m.panelAtts == nil {
		m.panelAtts = map[string]*textAttachment{}
	}
	att := m.panelAtts[key]
	needFetch := false
	if att == nil {
		att = &textAttachment{ref: ref, loading: true}
		m.panelAtts[key] = att
		needFetch = true
	}
	m.mu.Unlock()
	m.openMobilePanelTab(key)
	if !needFetch {
		return
	}
	go func() {
		data, err := m.loadAttachmentBytes(ref)
		m.mu.Lock()
		current := m.panelAtts[key] == att
		if current {
			att.loading = false
			if err != nil {
				att.failed = true
			} else {
				att.preview = clientui.TextPreviewOf(data)
				att.loaded = true
			}
		}
		m.mu.Unlock()
		m.onMain(func() {})
	}()
}

// attachmentPanelView renders one open text attachment tab's body with its
// MIME header and, for stored attachments, its delete action.
func (m *Mobile) attachmentPanelView(c *ui.Context, key string) {
	t := c.Theme()
	m.mu.Lock()
	att := m.panelAtts[key]
	var snap textAttachment
	if att != nil {
		snap = *att
	}
	m.mu.Unlock()
	if att == nil {
		ui.Text(c, msg(c, "attachment.preview.unavailable", nil)).TextColor(t.Danger)
		return
	}
	ui.Column(c.Key("att-pane-"+key)).Grow(1).MinHeight(0).FillWidth().Gap(8).
		Padding(4, 8).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
			ui.Column(c).Grow(1).Gap(4).Children(func() {
				ui.Text(c, snap.ref.name).FontSize(14).FontWeight(500).SingleLine()
				ui.Text(c, displayMime(snap.ref.mime)).FontSize(12).TextColor(t.TextMuted).SingleLine()
			})
			if clientui.TouchButton(c, clientui.TouchButtonOptions{
				Key: "att-pane-close-" + key, Label: msg(c, "common.close", nil),
			}).Clicked() {
				m.closeMobilePanelTabIndex(key)
			}
		})
		if snap.ref.id != "" {
			deleteLabel := msg(c, "attachment.delete", nil)
			if snap.deleting {
				deleteLabel = msg(c, "attachment.deleting", nil)
			}
			if clientui.TouchButton(c, clientui.TouchButtonOptions{
				Key: "att-pane-delete-" + key, Label: deleteLabel, Destructive: true, Disabled: snap.deleting,
			}).Clicked() {
				m.deletePanelAttachment(att, key)
			}
			if snap.deleteErr != "" {
				ui.Text(c, snap.deleteErr).FontSize(12).TextColor(t.Danger).SingleLine()
			}
		}
		body := ui.Column(c.Key("att-pane-body-" + key)).Grow(1).MinHeight(0).FillWidth().
			Padding(12).Radius(8).Background(t.Surface)
		body.Children(func() { textAttachmentBody(c, &snap) })
	})
}

func (m *Mobile) deletePanelAttachment(att *textAttachment, key string) {
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	m.mu.Lock()
	if att.deleting {
		m.mu.Unlock()
		return
	}
	att.deleting = true
	att.deleteErr = ""
	m.mu.Unlock()
	go func() {
		err := server.Connection().DeleteAttachment(context.Background(), att.ref.id)
		m.mu.Lock()
		att.deleting = false
		if err != nil {
			att.deleteErr = err.Error()
			m.mu.Unlock()
			m.onMain(func() {})
			return
		}
		delete(m.panelAtts, key)
		removeKind := func(tabs []string) []string {
			out := make([]string, 0, len(tabs))
			for _, k := range tabs {
				if k != key {
					out = append(out, k)
				}
			}
			return out
		}
		m.panelTabs = removeKind(m.panelTabs)
		for ws, tabs := range m.panelTabsByWS {
			m.panelTabsByWS[ws] = removeKind(tabs)
		}
		if m.panelTab == key {
			if len(m.panelTabs) == 0 {
				m.panelTabs = []string{mobilePanelTabLauncher}
				m.panelTab = mobilePanelTabLauncher
			} else {
				m.panelTab = m.panelTabs[0]
			}
		}
		m.storePanelTabsLocked()
		m.mu.Unlock()
		m.onMain(func() {})
		m.updateSessionFocus()
	}()
}

func (m *Mobile) closeMobilePanelTabIndex(key string) {
	m.mu.Lock()
	index := -1
	for i, kind := range m.panelTabs {
		if kind == key {
			index = i
			break
		}
	}
	m.mu.Unlock()
	if index >= 0 {
		m.closeMobilePanelTab(index)
	}
}
