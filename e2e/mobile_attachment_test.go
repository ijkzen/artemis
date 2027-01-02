//go:build e2e

package e2e_test

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"math/rand"
	"mime/multipart"
	"net/http"
	"testing"
	"time"
)

// uploadAttachment posts one multipart attachment to the daemon and returns
// its ID, as the clients' upload path does.
func uploadAttachment(t *testing.T, api *daemonAPI, sessionID, filename string, content []byte) string {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", filename)
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatalf("write form file: %v", err)
	}
	if err := writer.WriteField("sessionID", sessionID); err != nil {
		t.Fatalf("write sessionID: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, api.base+"/api/v1/attachments", &body)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+api.token)
	resp, err := api.client.Do(req)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload status = %d, body = %s", resp.StatusCode, data)
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("decode upload: %v (%s)", err, data)
	}
	return out.ID
}

// promptWithAttachment admits one prompt carrying attachments through the
// real daemon, the way a client's send does.
func promptWithAttachment(t *testing.T, api *daemonAPI, sessionID, text string, attachmentIDs ...string) {
	t.Helper()
	attachments := make([]map[string]string, 0, len(attachmentIDs))
	for _, id := range attachmentIDs {
		attachments = append(attachments, map[string]string{"attachmentID": id})
	}
	err := api.do("POST", "/api/v1/sessions/"+sessionID+"/prompt", map[string]any{
		"text":        text,
		"attachments": attachments,
	}, nil)
	if err != nil {
		t.Fatalf("prompt with attachment: %v", err)
	}
}

// encodePng builds a real, decodable picture: the attachment pipeline
// classifies by bytes, so a valid image exercises the loaded-thumbnail path.
// noise fills every pixel from a RNG so the encoded file stays close to its
// raw size — a solid color or a smooth pattern compresses to kilobytes.
func encodePng(t *testing.T, w, h int, noise bool) []byte {
	t.Helper()
	rnd := rand.New(rand.NewSource(1))
	picture := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if noise {
				picture.Set(x, y, color.RGBA{
					R: uint8(rnd.Intn(256)), G: uint8(rnd.Intn(256)),
					B: uint8(rnd.Intn(256)), A: 255,
				})
				continue
			}
			picture.Set(x, y, color.RGBA{R: 210, A: 255})
		}
	}
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, picture); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buffer.Bytes()
}

// TestMobileUserAttachmentMessageDisplays opens a session whose user message
// was sent with attachments (an image and a text file, admitted through the
// real daemon) and requires the prompt bubble, the image thumbnail, and the
// file chip to show in the real mobile window.
func TestMobileUserAttachmentMessageDisplays(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		stub:           []stubTurn{{Text: []string{"attachment read"}}},
		workspaceFiles: map[string]string{"README.md": "# e2e workspace\n"},
	})
	sid := mf.primary.api.createSession(mf.primary.workspace.ID, "Attach Session")
	notes := uploadAttachment(t, mf.primary.api, sid, "notes.txt", []byte("attachment body"))
	shot := uploadAttachment(t, mf.primary.api, sid, "shot.png", encodePng(t, 24, 24, false))
	promptWithAttachment(t, mf.primary.api, sid, "read the notes", notes, shot)

	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.openSessionByTitle("Attach Session")
	// The chip's filename is pruned from the a11y tree by its button label;
	// the buttons and the prompt text are the display's witnesses.
	mf.waitTree(25*time.Second, "the prompt bubble with its attachment chips", func(s *treeSnapshot) bool {
		return s.hasText("read the notes") &&
			s.byLabel("Open text preview") != nil && s.byLabel("Open image preview") != nil
	})
	if !mf.client.tree(mf.winID).hasText("read the notes") {
		t.Fatalf("transcript lost the prompt text:\n%s", mf.client.tree(mf.winID).summarize(80))
	}
}

// TestMobileUserAttachmentLightboxOpens taps the prompt image thumbnail and
// requires the lightbox to open with the picture's bytes loaded (its a11y
// label is the attachment's filename, which only the loaded image carries).
func TestMobileUserAttachmentLightboxOpens(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		stub:           []stubTurn{{Text: []string{"done"}}},
		workspaceFiles: map[string]string{"README.md": "# e2e workspace\n"},
	})
	sid := mf.primary.api.createSession(mf.primary.workspace.ID, "Lightbox Session")
	shot := uploadAttachment(t, mf.primary.api, sid, "shot.png", encodePng(t, 24, 24, false))
	promptWithAttachment(t, mf.primary.api, sid, "look at the picture", shot)

	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.openSessionByTitle("Lightbox Session")
	thumb := mf.waitTree(25*time.Second, "the prompt's image thumbnail", func(s *treeSnapshot) bool {
		return s.byLabel("Open image preview") != nil
	}).byLabel("Open image preview")
	mf.tapNode(thumb)
	mf.waitTree(15*time.Second, "the lightbox naming the loaded shot.png", func(s *treeSnapshot) bool {
		return mf.client.tree(mf.winID).hasText("shot.png")
	})
}
