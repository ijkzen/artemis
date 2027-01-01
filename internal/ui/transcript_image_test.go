package ui

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// A Markdown image inside the assistant's body renders as a thumbnail in
// the real desktop transcript; clicking it opens the lightbox on the full
// picture and reuses the bytes already fetched for the thumbnail.
func TestDesktopMarkdownImageThumbnailOpensLightboxFromCache(t *testing.T) {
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
				"text":   "Result:\n\n![preview](attachment://" + attachmentID + ")",
				"status": "complete", "created": 6,
			},
		},
		"inbox": []any{}, "questions": []any{}, "todos": []any{}, "compactions": []any{},
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal sync: %v", err)
	}
	h := newDesktopHarnessWith(t, string(raw))
	pngData := tinyPNG(t)
	var gets atomic.Int32
	h.fake.setRouteFunc("GET", "/api/v1/attachments/"+attachmentID, func(w http.ResponseWriter, r *http.Request) {
		gets.Add(1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngData)
	})

	tt := h.tt
	deadline := time.Now().Add(5 * time.Second)
	for {
		tt.Advance(20 * time.Millisecond)
		tt.Frame()
		info, ok := tt.AccessByRole(ui.RoleButton, "Open image preview")
		cached := h.d.imageStore().CachedBytes(clientui.TranscriptImage{AttachmentID: attachmentID}) != nil

		if ok && info.Bounds.W > 0 && gets.Load() == 1 && cached {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("thumbnail never loaded; gets=%d texts=%q", gets.Load(), tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if strings.Contains(strings.Join(tt.Texts(), "\n"), "[preview]") {
		t.Fatalf("markdown image still fell back to [alt] text: %q", tt.Texts())
	}

	if err := tt.Click("Open image preview"); err != nil {
		t.Fatalf("click markdown image thumbnail: %v", err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for {
		tt.Advance(20 * time.Millisecond)
		tt.Frame()
		if h.d.attLightboxOpen && len(h.d.attItems) == 1 && h.d.attItems[0].Image != nil {
			if picture, ok := tt.Access("preview"); ok && picture.Bounds.W > 0 && picture.Bounds.H > 0 {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("lightbox never showed the picture: open=%v texts=%q", h.d.attLightboxOpen, tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := gets.Load(); got != 1 {
		t.Fatalf("lightbox re-downloaded an already-cached image: GETs = %d, want 1", got)
	}

	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if h.d.attLightboxOpen {
		t.Fatal("Escape did not close the Markdown lightbox")
	}
}

// Workspace-relative Markdown image paths load through the server's
// /files/media endpoint with the session's root scope (not as client-local
// UTF-8 text), and absolute local paths fall back to the local file when
// outside the workspace jail on desktop.
func TestDesktopFetchTranscriptImageWorkspacePathAndLocalFallback(t *testing.T) {
	// Open the wire session so activeSession has a workspace and directory.
	h := newDesktopHarnessWith(t, wireSessionSync())
	pngData := tinyPNG(t)
	h.fake.setRoute("GET", "/api/v1/workspaces/"+wireWorkspace+"/files/media", http.StatusOK, string(pngData))

	data, err := h.d.fetchTranscriptImage(clientui.TranscriptImage{Path: "shots/relative.png"})
	if err != nil || string(data) != string(pngData) {
		t.Fatalf("workspace relative image load len=%d err=%v", len(data), err)
	}

	// A path outside the jail fails the media route; an absolute local file
	// still previews on desktop.
	h.fake.setRoute("GET", "/api/v1/workspaces/"+wireWorkspace+"/files/media", http.StatusBadRequest,
		`{"error":{"type":"invalid_request","code":"invalid_path","message":"path is not inside the workspace root","status":400}}`)
	localPath := writeAttachmentPNG(t, t.TempDir(), "local-only.png", 8, 4)
	localBytes, err := h.d.fetchTranscriptImage(clientui.TranscriptImage{Path: localPath})
	if err != nil || len(localBytes) == 0 {
		t.Fatalf("absolute local fallback failed: len=%d err=%v", len(localBytes), err)
	}
}
