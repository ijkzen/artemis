package mobileui

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// On touch layouts, a Markdown image in the assistant body renders as a
// thumbnail whose tap opens the fullscreen lightbox with the picture loaded.
func TestMobileMarkdownImageThumbnailOpensLightbox(t *testing.T) {
	attachmentID := "att_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	body := map[string]any{
		"session": map[string]any{
			"id": wireSession, "workspaceID": wireWorkspace, "directory": "/repo",
			"title": "Image test", "status": "idle", "agentID": "build",
			"model": "openai/gpt-test", "depth": 0, "created": 5, "updated": 9,
		},
		"watermark": 100,
		"messages": []any{
			map[string]any{"id": wireUserMsg, "role": "user", "text": "draw", "status": "complete", "created": 5},
			map[string]any{
				"id": wireReplyMsg, "role": "assistant",
				"text":   "Result:\n\n![phone-shot](attachment://" + attachmentID + ")",
				"status": "complete", "created": 6,
			},
		},
		"inbox": []any{}, "questions": []any{}, "todos": []any{}, "compactions": []any{},
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal sync: %v", err)
	}
	fake := newWireServer()
	fake.setSync(wireSession, string(raw))
	fake.setSummaries(wireSummaries())

	picture := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			picture.Set(x, y, color.RGBA{R: 210, A: 255})
		}
	}
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, picture); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	pngBytes := buffer.Bytes()
	fake.setRouteFunc("GET", "/api/v1/attachments/"+attachmentID, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	})
	h := newMobileHarnessWithFake(t, fake, MobileConfig{})
	tt := h.tt

	// Advance past the router's slide-in transition before clicking.
	for i := 0; i < 30; i++ {
		tt.Advance(20 * time.Millisecond)
		tt.Frame()
	}
	if err := tt.Click("Open image preview"); err != nil {
		t.Fatalf("tap Markdown image thumbnail: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return h.m.attLightboxOpen && len(h.m.attItems) == 1 && h.m.attItems[0].Image != nil
	}, "the tapped Markdown picture to load in the lightbox")

	h.m.closeAttachmentViewer()
	if h.m.attLightboxOpen {
		t.Fatal("lightbox stayed open after close")
	}
}
