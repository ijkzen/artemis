package ui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

// The composer's paste and drop pipeline: whatever the clipboard, a dropped
// file list, or a picker hands over becomes attachments through one path.
// A session's files upload, a draft's ride as local paths until its first
// prompt creates the session, and images decode into the chips'
// thumbnails.

const (
	// longPasteThreshold is the text length that pastes as an attachment,
	// as the reference does.
	longPasteThreshold = 15 * 1024
	// pastedTextName names the attachment a long paste becomes.
	pastedTextName = "Pasted text.txt"
)

// imageExtensions are the path extensions that decode into a thumbnail.
var imageExtensions = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true,
	".gif": true, ".webp": true, ".bmp": true,
}

// pasteInto handles one paste into the composer: clipboard files become
// attachments, an image on the clipboard becomes one, a text too long for
// the editor becomes a Pasted text attachment, and short text inserts.
// A paste that reads as a spreadsheet stays text, as the reference keeps it.
func (d *Desktop) pasteInto(text string) bool {
	spreadsheet := strings.Contains(text, "\t") || strings.Contains(text, "<table")
	if files := d.clipboardFiles(); len(files) > 0 && !spreadsheet {
		d.attachPaths(files, d.composerAttachments())
		return true
	}
	if data := d.clipboardImage(); len(data) > 0 && !spreadsheet {
		d.attachPastedImage(data)
		return true
	}
	if len(text) >= longPasteThreshold && !spreadsheet {
		d.attachPastedText(text)
		return true
	}
	return false
}

// clipboardFiles reads the clipboard's file list, empty when it holds none.
// The native clipboard answers only once the app is up: a read before that
// would wait on a main loop tests never run.
func (d *Desktop) clipboardFiles() []string {
	if d.cfg.ClipboardFiles != nil {
		files, err := d.cfg.ClipboardFiles()
		if err != nil {
			return nil
		}
		return files
	}
	if !d.clipboardReady {
		return nil
	}
	files, err := mygo.Clipboard.ReadFiles()
	if err != nil {
		return nil
	}
	return files
}

// clipboardText reads the clipboard's plain text, empty when it holds
// none. It is the paste seam's text: the rich editor's paste command
// carries none of its own.
func (d *Desktop) clipboardText() string {
	if !d.clipboardReady {
		return ""
	}
	data, err := mygo.Clipboard.Read(transfer.Text)
	if err != nil {
		return ""
	}
	text, err := data.Read(transfer.Text)
	if err != nil {
		return ""
	}
	return string(text)
}

// clipboardImage reads the clipboard's image bytes, nil when it holds none.
func (d *Desktop) clipboardImage() []byte {
	if d.cfg.ClipboardImage != nil {
		data, ok := d.cfg.ClipboardImage()
		if !ok {
			return nil
		}
		return data
	}
	if !d.clipboardReady {
		return nil
	}
	data, err := mygo.Clipboard.Read(transfer.PNG)
	if err != nil {
		return nil
	}
	bytes, err := data.Read(transfer.PNG)
	if err != nil {
		return nil
	}
	return bytes
}

// composerAttachments is the deliver that lands attachments in the open
// composer's scope: a delivery lands only while the composer still drafts
// for the workspace it was handed to.
func (d *Desktop) composerAttachments() func([]AttachedFile) {
	scope := d.composerWorkspace()
	return func(files []AttachedFile) {
		if scope == "" || d.composerWorkspace() != scope {
			return
		}
		d.composer.acceptAttachments(files)
	}
}

// attachPaths turns paths into chips, wherever they came from — the picker,
// a paste of copied files, or a drop into the window. A draft keeps the
// local paths; a session uploads them. Directories skip: the state store
// takes files only.
func (d *Desktop) attachPaths(paths []string, deliver func([]AttachedFile)) {
	scope := d.composerWorkspace()
	if scope == "" {
		return
	}
	if d.draftWorkspace == scope {
		go func() {
			files := make([]AttachedFile, 0, len(paths))
			var thumbData [][]byte
			for _, path := range paths {
				if info, err := os.Stat(path); err != nil || info.IsDir() {
					continue
				}
				data, ok := readThumbBytes(path)
				name := filepath.Base(path)
				files = append(files, AttachedFile{
					Name: name, Path: path,
					Mime: clientui.InferAttachmentMime(name),
				})
				if ok {
					thumbData = append(thumbData, data)
				} else {
					thumbData = append(thumbData, nil)
				}
			}
			d.onMain(func() {
				decodeThumbs(files, thumbData)
				deliver(files)
			})
		}()
		return
	}
	server, session, ok := d.activeSession()
	if !ok || string(session.Session.WorkspaceID) != scope {
		return
	}
	d.uploadChosen(server, session, paths, deliver)
}

// attachPastedText writes the clipboard's text to a temp file and attaches
// it, as the reference turns a long paste into an attachment. The temp
// file stays for the draft that keeps the path: the temp directory
// collects it.
func (d *Desktop) attachPastedText(text string) {
	path := filepath.Join(os.TempDir(), fmt.Sprintf("artemis-paste-%d.txt", os.Getpid()))
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		return // the paste inserts as text instead
	}
	d.attachPaths([]string{path}, func(files []AttachedFile) {
		for i := range files {
			files[i].Name = pastedTextName
			files[i].Mime = clientui.InferAttachmentMime(pastedTextName)
		}
		d.composerAttachments()(files)
	})
}

// attachPastedImage attaches the clipboard's image: it uploads like a
// picked file, and its bytes decode into the chip's thumbnail.
func (d *Desktop) attachPastedImage(data []byte) {
	path := filepath.Join(os.TempDir(), fmt.Sprintf("artemis-paste-%d.png", os.Getpid()))
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return
	}
	d.attachPaths([]string{path}, func(files []AttachedFile) {
		for i := range files {
			files[i].Name = "Pasted image.png"
			files[i].Mime = clientui.InferAttachmentMime("Pasted image.png")
		}
		d.composerAttachments()(files)
	})
}

// uploadChosen uploads every chosen path to the session the user was
// composing for, then hands the attachment references back on the UI
// thread. It runs off the UI thread.
func (d *Desktop) uploadChosen(server *clientcore.ServerCore, session clientcore.SessionProjection, paths []string, deliver func([]AttachedFile)) {
	conn := server.Connection()
	files := make([]AttachedFile, 0, len(paths))
	var thumbData [][]byte
	for _, path := range paths {
		if info, err := os.Stat(path); err != nil || info.IsDir() {
			continue
		}
		file, err := os.Open(path)
		if err != nil {
			continue
		}
		attachment, err := conn.UploadAttachment(context.Background(), session.Session.ID,
			filepath.Base(path), "", file)
		_ = file.Close()
		if err != nil {
			continue
		}
		data, ok := readThumbBytes(path)
		files = append(files, AttachedFile{
			Name: attachment.Filename,
			Ref:  clientcore.AttachmentRef{AttachmentID: attachment.ID},
			Mime: attachment.Mime,
		})
		if ok {
			thumbData = append(thumbData, data)
		} else {
			thumbData = append(thumbData, nil)
		}
	}
	d.onMain(func() {
		// The session the user was composing for is still the open one: a
		// scope switch drops the chips, as these references belong to the
		// session they were uploaded to.
		if _, live, ok := d.activeSession(); ok && live.Session.ID == session.Session.ID {
			decodeThumbs(files, thumbData)
			deliver(files)
		}
	})
}

// readThumbBytes reads an image file's bytes for a thumbnail, ok=false when
// the path is not a decodable image.
func readThumbBytes(path string) ([]byte, bool) {
	if !imageExtensions[strings.ToLower(filepath.Ext(path))] {
		return nil, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	return data, true
}

// decodeThumbs decodes the read bytes into the files' thumbnails on the UI
// thread, as bitmap work runs there. A decode that fails leaves the file
// chip plain.
func decodeThumbs(files []AttachedFile, thumbData [][]byte) {
	for i := range files {
		if i >= len(thumbData) || thumbData[i] == nil {
			continue
		}
		bitmap, err := ui.DecodeBitmap(thumbData[i])
		if err != nil {
			continue
		}
		files[i].Thumb = bitmap
	}
}
