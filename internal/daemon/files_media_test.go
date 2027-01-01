package daemon_test

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The workspace media endpoint serves raw image bytes from inside the
// approved root for remote clients, while refusing non-images, oversized
// files, and paths or symlinks that escape the root.
func TestWorkspaceFileMediaServesOnlyJailedImages(t *testing.T) {
	t.Parallel()

	env, session, root := filesEnv(t)
	img := image.NewRGBA(image.Rect(0, 0, 6, 4))
	for y := 0; y < 4; y++ {
		for x := 0; x < 6; x++ {
			img.Set(x, y, color.RGBA{R: 200, G: 40, B: 90, A: 255})
		}
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	pngBytes := pngBuf.Bytes()
	if err := os.WriteFile(filepath.Join(root, "shot.png"), pngBytes, 0o600); err != nil {
		t.Fatalf("write png: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "notes.txt"), []byte("not an image"), 0o600); err != nil {
		t.Fatalf("write text: %v", err)
	}
	outside := filepath.Join(filepath.Dir(root), "outside-secret.png")
	if err := os.WriteFile(outside, pngBytes, 0o600); err != nil {
		t.Fatalf("write outside png: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape.png")); err != nil {
		t.Fatalf("symlink outside: %v", err)
	}
	bigPath := filepath.Join(root, "huge.png")
	bigFile, err := os.Create(bigPath)
	if err != nil {
		t.Fatalf("create sparse png: %v", err)
	}
	if err := bigFile.Truncate(20<<20 + 1); err != nil {
		_ = bigFile.Close()
		t.Fatalf("truncate sparse png: %v", err)
	}
	_ = bigFile.Close()

	base := "/api/v1/workspaces/" + string(session.WorkspaceID) + "/files/media"
	fetch := func(query url.Values) (int, []byte, string) {
		t.Helper()
		resp := env.do(t, http.MethodGet, base+"?"+query.Encode(), nil, "")
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read media response: %v", err)
		}
		return resp.StatusCode, body, resp.Header.Get("Content-Type")
	}

	q := url.Values{"path": {"shot.png"}}
	code, body, contentType := fetch(q)
	if code != http.StatusOK || !bytes.Equal(body, pngBytes) {
		t.Fatalf("shot.png status=%d len=%d want %d bytes", code, len(body), len(pngBytes))
	}
	if strings.Split(contentType, ";")[0] != "application/octet-stream" {
		t.Errorf("Content-Type = %q, want application/octet-stream", contentType)
	}

	// Client session scope (session directory + sessionID) is accepted.
	q = url.Values{
		"path":      {"shot.png"},
		"root":      {session.Directory},
		"sessionID": {string(session.ID)},
	}
	if code, _, _ := fetch(q); code != http.StatusOK {
		t.Errorf("session-scoped media read status = %d, want 200", code)
	}

	cases := []struct {
		name     string
		query    url.Values
		wantCode int
		wantText string
	}{
		{"non-image extension", url.Values{"path": {"notes.txt"}}, http.StatusBadRequest, "unsupported_image"},
		{"parent escape", url.Values{"path": {"../outside-secret.png"}}, http.StatusBadRequest, "invalid_path"},
		{"symlink escape", url.Values{"path": {"escape.png"}}, http.StatusBadRequest, "invalid_path"},
		{"unapproved root", url.Values{"path": {"shot.png"}, "root": {filepath.Dir(root)}, "sessionID": {string(session.ID)}}, http.StatusBadRequest, "invalid_root"},
		{"oversized image", url.Values{"path": {"huge.png"}}, http.StatusRequestEntityTooLarge, "image_too_large"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, body, _ := fetch(tc.query)
			if code != tc.wantCode || !strings.Contains(string(body), tc.wantText) {
				t.Fatalf("status=%d body=%s, want %d containing %s", code, body, tc.wantCode, tc.wantText)
			}
		})
	}
}
