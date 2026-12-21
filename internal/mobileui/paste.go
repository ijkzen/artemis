package mobileui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo/transfer"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

// The mobile composer's paste pipeline, the desktop composer_paste.go's
// twin: whatever the clipboard hands over becomes an attachment through
// one path. A session's files upload, a draft's ride as local paths until
// its first prompt creates the session, and a long text becomes the
// reference's Pasted text attachment.

const (
	// longPasteThreshold is the text length that pastes as an attachment,
	// as the reference does.
	longPasteThreshold = 15 * 1024
	// pastedTextName names the attachment a long paste becomes.
	pastedTextName = "Pasted text.txt"
	// pastedImageName names the attachment a clipboard image becomes.
	pastedImageName = "Pasted image.png"
)

// pasteInto handles one paste into the composer: clipboard files become
// attachments, an image on the clipboard becomes one, a text too long for
// the editor becomes a Pasted text attachment, and short text inserts. A
// paste that reads as a spreadsheet stays text, as the reference keeps
// it. The rich editor's paste command carries no text of its own, so the
// clipboard answers here.
func (m *Mobile) pasteInto(text string) bool {
	spreadsheet := strings.Contains(text, "\t") || strings.Contains(text, "<table")
	if !spreadsheet && text == "" {
		if data, err := m.composer.services.ReadClipboardData(transfer.Text).Read(transfer.Text); err == nil {
			text = string(data)
			spreadsheet = strings.Contains(text, "\t") || strings.Contains(text, "<table")
		}
	}
	if spreadsheet {
		return false
	}
	if files := m.clipboardFiles(); len(files) > 0 {
		m.attachPaths(files, m.composerAttachments())
		return true
	}
	if data := m.clipboardImage(); len(data) > 0 {
		m.attachPastedImage(data)
		return true
	}
	if len(text) >= longPasteThreshold {
		m.attachPastedText(text)
		return true
	}
	return false
}

// clipboardFiles reads the clipboard's file list, empty when it holds
// none. The Services value the view captured answers on the app's runtime.
func (m *Mobile) clipboardFiles() []string {
	data := m.composer.services.ReadClipboardData(transfer.FileList)
	files, err := data.Files()
	if err != nil {
		return nil
	}
	return files
}

// clipboardImage reads the clipboard's image bytes, nil when it holds
// none, whatever the system's own format rides as.
func (m *Mobile) clipboardImage() []byte {
	data := m.composer.services.ReadClipboardData(transfer.PNG)
	png, err := data.Read(transfer.PNG)
	if err != nil {
		return nil
	}
	return png
}

// composerAttachments is the deliver that lands attachments in the open
// composer's scope: a delivery lands only while the composer still drafts
// for the workspace it was handed to.
func (m *Mobile) composerAttachments() func([]AttachedFile) {
	scope := m.composerWorkspace()
	return func(files []AttachedFile) {
		if scope == "" || m.composerWorkspace() != scope {
			return
		}
		m.composer.acceptAttachments(files)
	}
}

// attachPaths turns paths into chips, wherever they came from — the
// picker or a paste of copied files. A draft keeps the local paths; a
// session uploads them. Directories skip: the state store takes files
// only.
func (m *Mobile) attachPaths(paths []string, deliver func([]AttachedFile)) {
	if top, draft := m.draftActive(); draft && string(top.workspace) != "" {
		workspace := string(top.workspace)
		go func() {
			files := make([]AttachedFile, 0, len(paths))
			for _, path := range paths {
				info, err := os.Stat(path)
				if err != nil || info.IsDir() {
					continue
				}
				name := filepath.Base(path)
				files = append(files, AttachedFile{
					Name: name, Path: path,
					Mime: clientui.InferAttachmentMime(name),
				})
			}
			m.onMain(func() {
				if m.composerWorkspace() != workspace {
					return
				}
				deliver(files)
			})
		}()
		return
	}
	server, session, ok := m.activeSession()
	if !ok {
		return
	}
	m.uploadChosen(server, session, paths, deliver)
}

// attachPastedText writes the clipboard's text to a temp file and attaches
// it, as the reference turns a long paste into an attachment. The temp
// file stays for the draft that keeps the path: the temp directory
// collects it.
func (m *Mobile) attachPastedText(text string) {
	path := filepath.Join(os.TempDir(), fmt.Sprintf("artemis-paste-%d.txt", os.Getpid()))
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		return // the paste inserts as text instead
	}
	m.attachPaths([]string{path}, func(files []AttachedFile) {
		for i := range files {
			files[i].Name = pastedTextName
			files[i].Mime = clientui.InferAttachmentMime(pastedTextName)
		}
		m.composerAttachments()(files)
	})
}

// attachPastedImage attaches the clipboard's image: it uploads like a
// picked file.
func (m *Mobile) attachPastedImage(data []byte) {
	path := filepath.Join(os.TempDir(), fmt.Sprintf("artemis-paste-%d.png", os.Getpid()))
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return
	}
	m.attachPaths([]string{path}, func(files []AttachedFile) {
		for i := range files {
			files[i].Name = pastedImageName
			files[i].Mime = clientui.InferAttachmentMime(pastedImageName)
		}
		m.composerAttachments()(files)
	})
}

// uploadChosen uploads every chosen path to the session the user was
// composing for, then hands the attachment references back on the UI
// thread. It runs off the UI thread.
func (m *Mobile) uploadChosen(server *clientcore.ServerCore, session clientcore.SessionProjection,
	paths []string, deliver func([]AttachedFile)) {
	conn := server.Connection()
	files := make([]AttachedFile, 0, len(paths))
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil || info.IsDir() {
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
		files = append(files, AttachedFile{
			Name: attachment.Filename,
			Ref:  clientcore.AttachmentRef{AttachmentID: attachment.ID},
			Mime: attachment.Mime,
		})
	}
	m.onMain(func() {
		// The session the user was composing for is still the open one: a
		// session switch drops the chips, as these references belong to the
		// session they were uploaded to.
		if m.activeSessionID != string(session.Session.ID) {
			return
		}
		deliver(files)
	})
}
