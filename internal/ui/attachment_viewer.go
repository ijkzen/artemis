package ui

import (
	"context"
	"fmt"
	"runtime"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The Desktop's attachment viewers: a picture chip opens the fullscreen
// lightbox — the images of its scope as the gallery the arrows walk — and
// a text-like chip opens the side pane's attachment preview tab. A draft's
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
	// thumb is the chip's decoded image when it has one, which opens the
	// viewer without a fetch.
	thumb *ui.Bitmap
}

// composerRef is the viewer's view of one composer chip.
func composerRef(att AttachedFile) attachmentRef {
	return attachmentRef{
		name: att.Name, mime: att.Mime,
		id:    string(att.Ref.AttachmentID),
		path:  att.Path,
		thumb: att.Thumb,
	}
}

// transcriptRef is the viewer's view of one prompt attachment.
func transcriptRef(att clientui.TranscriptAttachment) attachmentRef {
	return attachmentRef{name: att.Name, mime: att.Mime, id: att.ID}
}

// key is the viewer's stable identity for the side pane's tab and state.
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
func (d *Desktop) imageStore() *clientui.ImageStore {
	if d.imgStore == nil {
		d.imgStore = clientui.NewImageStore(d.fetchTranscriptImage)
	}
	return d.imgStore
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

func (d *Desktop) hydrateTranscriptImageRefs(refs []attachmentRef) {
	cache := d.imageStore()
	for i, ref := range refs {
		if len(ref.data) == 0 {
			refs[i].data = cache.CachedBytes(clientui.TranscriptImage{
				AttachmentID: ref.id, Path: ref.imagePath, URL: ref.url,
			})
		}
	}
}

// openTranscriptImages opens the Markdown lightbox on a clicked image group.
func (d *Desktop) openTranscriptImages(images []clientui.TranscriptImage, index int) {
	if len(images) == 0 || index < 0 || index >= len(images) {
		return
	}
	refs := make([]attachmentRef, len(images))
	for i, img := range images {
		refs[i] = transcriptImageViewerRef(img)
	}
	d.hydrateTranscriptImageRefs(refs)
	d.openImageViewer(refs, index)
}

func (d *Desktop) fetchTranscriptImage(img clientui.TranscriptImage) ([]byte, error) {
	server, proj, hasSession := d.activeSession()
	if !hasSession {
		return nil, fmt.Errorf("ui: no open session to fetch %s from", img.Name)
	}
	conn := server.Connection()
	loader := clientui.ImageSourceLoader{
		AllowLocalFileRead: true,
		Attachment: func(id string) ([]byte, error) {
			content, err := conn.GetAttachment(context.Background(), id)
			if err != nil {
				return nil, fmt.Errorf("ui: fetch attachment %s: %w", id, err)
			}
			return content.Data, nil
		},
		Workspace: func(p string) ([]byte, error) {
			scope := clientkit.FileScope{Root: proj.Session.Directory, SessionID: string(proj.Session.ID)}
			content, err := conn.GetWorkspaceFileMedia(context.Background(), proj.Session.WorkspaceID, p, scope)
			if err != nil && scope.Root != "" {
				// Absolute paths inside another approved project root (e.g. the
				// main checkout while viewing a worktree session) resolve under
				// the workspace's default root.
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
// text-like file in the side pane's attachment preview.
func (d *Desktop) openComposerAttachment(att AttachedFile, chipIndex int) {
	switch clientui.AttachmentViewOf(att.Name, att.Mime) {
	case clientui.AttachmentViewImage:
		// The gallery is the composer's image chips in row order; the
		// opened chip sits among them at how many images came before it.
		refs := make([]attachmentRef, 0, len(d.composer.attachments))
		index := 0
		for i, item := range d.composer.attachments {
			if clientui.AttachmentViewOf(item.Name, item.Mime) != clientui.AttachmentViewImage {
				continue
			}
			if i == chipIndex {
				index = len(refs)
			}
			refs = append(refs, composerRef(item))
		}
		d.openImageViewer(refs, index)
	case clientui.AttachmentViewText:
		d.openTextPane(composerRef(att))
	}
}

// openTranscriptAttachment opens one prompt attachment's viewer, with that
// message's other images as the lightbox's gallery.
func (d *Desktop) openTranscriptAttachment(rowID string, att clientui.TranscriptAttachment) {
	switch clientui.AttachmentViewOf(att.Name, att.Mime) {
	case clientui.AttachmentViewImage:
		refs := []attachmentRef{transcriptRef(att)}
		index := 0
		if _, session, ok := d.activeSession(); ok {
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
		d.hydrateTranscriptImageRefs(refs)
		d.openImageViewer(refs, index)
	case clientui.AttachmentViewText:
		d.openTextPane(transcriptRef(att))
	}
}

// openImageViewer opens the lightbox on refs[index], resetting the zoom
// the earlier open held, and starts the shown image's bytes.
func (d *Desktop) openImageViewer(refs []attachmentRef, index int) {
	if len(refs) == 0 || index < 0 || index >= len(refs) {
		return
	}
	d.attViewerGen++
	items := make([]clientui.LightboxItem, len(refs))
	for i, ref := range refs {
		// A nil thumb must not enter the interface field: a typed-nil
		// *Bitmap reads non-nil there and renders a 0×0 blank.
		item := clientui.LightboxItem{Name: ref.name}
		if ref.thumb != nil {
			item.Image = ref.thumb
		}
		items[i] = item
	}
	d.attRefs = refs
	d.attItems = items
	d.attLightboxIndex = index
	d.attLightbox.Reset()
	d.attLightboxOpen = true
	d.ensureLightboxImage(index)
}

// closeAttachmentViewer ends the open viewer; the images' decoded bytes go
// with it, as the reference releases its object URLs on close.
func (d *Desktop) closeAttachmentViewer() {
	d.attViewerGen++
	d.attLightboxOpen = false
	d.attRefs = nil
	d.attItems = nil
}

// navigateAttachmentViewer walks the open gallery, wrapping at its ends.
func (d *Desktop) navigateAttachmentViewer(delta int) {
	if !d.attLightboxOpen || len(d.attItems) == 0 {
		return
	}
	count := len(d.attItems)
	d.attLightboxIndex = (d.attLightboxIndex + delta + count) % count
	d.ensureLightboxImage(d.attLightboxIndex)
}

// ensureLightboxImage starts one gallery image's bytes unless it already
// shows or failed. It runs on the UI thread.
func (d *Desktop) ensureLightboxImage(index int) {
	if index < 0 || index >= len(d.attItems) || index >= len(d.attRefs) {
		return
	}
	item := d.attItems[index]
	if item.Image != nil || item.Unavailable {
		return
	}
	ref := d.attRefs[index]
	gen := d.attViewerGen
	go func() {
		data, err := d.loadAttachmentBytes(ref)
		d.onMain(func() {
			if gen != d.attViewerGen || index >= len(d.attItems) {
				return
			}
			if err != nil {
				d.attItems[index].Unavailable = true
				return
			}
			// The decode runs here with every other bitmap job.
			image, imgErr := ui.DecodeImage(data)
			if imgErr != nil {
				d.attItems[index].Unavailable = true
				return
			}
			d.attItems[index].Image = image
		})
	}()
}

// loadAttachmentBytes reads one attachment's bytes: the local file a draft
// keeps, or the server's copy of a sent one. It runs off the UI thread.
func (d *Desktop) loadAttachmentBytes(ref attachmentRef) ([]byte, error) {
	if len(ref.data) > 0 {
		return ref.data, nil
	}
	if ref.path != "" {
		return clientui.ReadLocalImageFile(ref.path)
	}
	if ref.imagePath != "" || ref.url != "" {
		return d.fetchTranscriptImage(clientui.TranscriptImage{
			AttachmentID: ref.id, Path: ref.imagePath, URL: ref.url, Name: ref.name, Mime: ref.mime,
		})
	}
	if ref.id == "" {
		return nil, fmt.Errorf("ui: attachment %s carries no reference", ref.name)
	}
	server, _, ok := d.activeSession()
	if !ok {
		return nil, fmt.Errorf("ui: no open session to fetch %s from", ref.name)
	}
	content, err := server.Connection().GetAttachment(context.Background(), ref.id)
	if err != nil {
		return nil, fmt.Errorf("ui: fetch attachment %s: %w", ref.name, err)
	}
	return content.Data, nil
}

// attachmentViewerView builds the open lightbox over the window.
func (d *Desktop) attachmentViewerView(c *ui.Context) {
	if !d.attLightboxOpen {
		return
	}
	topInset := float32(0)
	if runtime.GOOS == "darwin" {
		topInset = clientui.LightboxMacTopInset
	}
	clientui.Lightbox(c, &d.attLightbox, d.attItems, d.attLightboxIndex, clientui.LightboxOptions{
		TopInset:   topInset,
		OnClose:    d.closeAttachmentViewer,
		OnNavigate: d.navigateAttachmentViewer,
	})
}

// paneAttachment is one attachment preview tab's content: the file it
// names, and the bounded text its fetch landed, under the reference's
// preview rules.
type paneAttachment struct {
	name string
	mime string
	id   string
	path string

	loading bool
	loaded  bool
	failed  bool
	preview clientui.TextPreview
	// deleting marks the stored attachment's delete in flight, and
	// deleteErr the failure it left in the header.
	deleting  bool
	deleteErr string
}

// openTextPane opens — or activates, as the reference re-opens no tab for
// an attachment already previewing — the side pane's attachment preview
// tab; openPaneWith reveals the pane and dedupes the tab by its key.
func (d *Desktop) openTextPane(ref attachmentRef) {
	if d.paneAtt == nil {
		d.paneAtt = map[string]*paneAttachment{}
	}
	key := ref.key()
	if _, ok := d.paneAtt[key]; !ok {
		d.paneAtt[key] = &paneAttachment{
			name: ref.name, mime: ref.mime, id: ref.id, path: ref.path,
		}
	}
	d.openPaneWith(key)
}

// loadTextPane starts one tab's text fetch, once, when it first shows. It
// runs on the UI thread.
func (d *Desktop) loadTextPane(tab *paneAttachment, key string) {
	if tab.loaded || tab.loading || tab.failed {
		return
	}
	tab.loading = true
	gen := d.attViewerGen
	go func() {
		data, err := d.loadAttachmentBytes(attachmentRef{
			name: tab.name, mime: tab.mime, id: tab.id, path: tab.path,
		})
		d.onMain(func() {
			// The tab the fetch belongs to may have closed meanwhile; the
			// shell's live entry receives the result, none other.
			live, ok := d.paneAtt[key]
			if !ok || live != tab || gen != d.attViewerGen {
				return
			}
			tab.loading = false
			if err != nil {
				tab.failed = true
				return
			}
			tab.preview = clientui.TextPreviewOf(data)
			tab.loaded = true
		})
	}()
}

// closeTextPane drops a closed tab's fetch state, as the reference aborts
// its read and frees the object URL when its tab leaves.
func (d *Desktop) closeTextPane(key string) {
	delete(d.paneAtt, key)
}

// deletePaneAttachment removes one stored attachment from the server: a
// success closes the preview tab, since the file it names no longer exists;
// a failure — a still-referenced attachment is a 409 — shows in the header.
// It runs on the UI thread.
func (d *Desktop) deletePaneAttachment(tab *paneAttachment, key string) {
	server, _, ok := d.activeServer()
	if !ok {
		return
	}
	d.mu.Lock()
	if tab.deleting {
		d.mu.Unlock()
		return
	}
	tab.deleting = true
	tab.deleteErr = ""
	d.mu.Unlock()
	go func() {
		err := server.Connection().DeleteAttachment(context.Background(), tab.id)
		d.onMain(func() {
			d.mu.Lock()
			current, ok := d.paneAtt[key]
			if !ok || current != tab {
				d.mu.Unlock()
				return // the tab closed before the answer landed
			}
			tab.deleting = false
			if err != nil {
				tab.deleteErr = err.Error()
				d.mu.Unlock()
				return
			}
			// The file is gone: the tab closes with it, wherever it sits.
			index := -1
			for i, kind := range d.paneTabs {
				if kind == key {
					index = i
					break
				}
			}
			d.mu.Unlock()
			if index >= 0 {
				d.closePaneTab(index)
			} else {
				d.closeTextPane(key)
			}
		})
	}()
}

// attachmentPaneView builds one attachment preview tab's body: the file's
// 40-high header, and the bounded text below it, under the reference's
// preview rules (AttachmentPreviewSidePane.tsx:82-118, PreviewPane's
// partial and state banners).
func (d *Desktop) attachmentPaneView(c *ui.Context, key string) {
	t := c.Theme()
	tab := d.paneAtt[key]
	if tab == nil {
		return // the workspace swap dropped it
	}
	d.loadTextPane(tab, key)

	// The header names the file and, on a partial read, what was cut.
	header := ui.Row(c.Key("att-tab-header")).Height(40).FillWidth().AlignItems(ui.Center).Gap(8).
		Padding(0, clientui.Space12).Background(t.Surface.Alpha(0.3)).
		BorderWidth(0, 0, clientui.Hairline, 0).BorderColor(t.Border)
	header.Children(func() {
		ui.Icon(c, icons.FileText).FontSize(14).TextColor(t.TextMuted)
		ui.Text(c, tab.name).FontSize(12).Grow(1).SingleLine().TextColor(t.Text)
		if tab.loaded && tab.preview.State == clientui.TextPreviewPartial {
			partial := msg(c, "attachment.text.partial", nil)
			partialText := ui.Text(c, partial).FontSize(12).SingleLine().TextColor(t.TextMuted)
			clientui.Tooltip(c, partialText, partial)
		}
		if tab.id != "" {
			if tab.deleteErr != "" {
				errText := ui.Text(c, tab.deleteErr).FontSize(12).TextColor(t.Danger).SingleLine()
				clientui.Tooltip(c, errText, tab.deleteErr)
			}
			deleteLabel := msg(c, "attachment.delete", nil)
			if tab.deleting {
				deleteLabel = msg(c, "attachment.deleting", nil)
			}
			if clientui.QuietIcon(c, "att-delete-"+tab.id, deleteLabel, deleteLabel, icons.Trash).
				Disabled(tab.deleting).Clicked() {
				d.deletePaneAttachment(tab, key)
			}
		}
	})
	header.Role(ui.RoleGroup).Label(msg(c, "sidepane.attachment", nil))

	switch {
	case tab.loading:
		ui.Row(c.Key("att-tab-loading")).Grow(1).Justify(ui.Center).AlignItems(ui.Center).Children(func() {
			ui.Text(c, msg(c, "attachment.preview.loading", nil)).
				Role(ui.RoleStatus).FontSize(13).TextColor(t.TextMuted)
		})
	case tab.failed:
		ui.Row(c.Key("att-tab-failed")).Grow(1).Justify(ui.Center).AlignItems(ui.Center).Children(func() {
			ui.Text(c, msg(c, "attachment.preview.unavailable", nil)).
				Role(ui.RoleAlert).FontSize(13).TextColor(t.Danger)
		})
	case tab.loaded:
		preview := tab.preview
		switch preview.State {
		case clientui.TextPreviewEmpty, clientui.TextPreviewBinary, clientui.TextPreviewTooLarge:
			stateKey := "attachment.text.empty"
			switch preview.State {
			case clientui.TextPreviewBinary:
				stateKey = "attachment.text.binary"
			case clientui.TextPreviewTooLarge:
				stateKey = "attachment.text.tooLarge"
			}
			ui.Row(c.Key("att-tab-state")).Grow(1).Justify(ui.Center).AlignItems(ui.Center).Children(func() {
				ui.Text(c, msg(c, stateKey, nil)).FontSize(13).TextColor(t.TextMuted)
			})
		default:
			// The text reads like the reference's code viewer: monospace,
			// unbroken lines scrolling both ways, selectable.
			ui.ScrollBoth(c.Key("att-tab-text")).Grow(1).FillWidth().
				Background(t.Surface).BorderWidth(1).BorderColor(t.Border).Radius(8).
				Padding(clientui.Space12, clientui.Space16).Children(func() {
				ui.Text(c, preview.Text).Font("monospace").FontSize(12).
					LineHeight(1.5).TextColor(t.Text).Selectable().NoWrap()
			})
			if preview.State == clientui.TextPreviewPartial {
				banner := ui.Row(c.Key("att-tab-banner")).FillWidth().Gap(8).AlignItems(ui.Center).
					Padding(clientui.Space8, clientui.Space12).Radius(8).Background(t.Warning.Alpha(0.3))
				banner.Role(ui.RoleStatus).Label(msg(c, "attachment.text.partialBanner", nil))
				banner.Children(func() {
					ui.Icon(c, icons.TriangleAlert).FontSize(14).TextColor(t.Warning)
					ui.Text(c, msg(c, "attachment.text.partialBanner", nil)).
						FontSize(12).TextColor(t.Text)
				})
			}
		}
	}
}
