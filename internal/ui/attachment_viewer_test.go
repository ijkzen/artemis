package ui

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// attachDraftChips opens a draft and attaches the files the injected
// picker returns, leaving the chips on the composer.
func attachDraftChips(t *testing.T, h *desktopHarness, files []AttachedFile) *ui.Tester {
	t.Helper()
	h.d.cfg.PickFiles = func() ([]AttachedFile, error) {
		return files, nil
	}
	tt := h.tt
	if err := tt.Click("New session"); err != nil {
		t.Fatalf("open a draft: %v", err)
	}
	if err := tt.Click("Add attachment"); err != nil {
		t.Fatalf("attach: %v", err)
	}
	tt.Frame()
	return tt
}

// writeAttachmentPNG renders a w×h picture the decoders take, so a viewer
// test can size its image beyond the viewport and watch it pan.
func writeAttachmentPNG(t *testing.T, dir, name string, w, h int) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{
				R: uint8(x * 255 / max(w-1, 1)),
				G: uint8(y * 255 / max(h-1, 1)),
				B: 0x80, A: 0xff,
			})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode the test picture: %v", err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("write the test picture: %v", err)
	}
	return path
}

// lightboxTopInset is the room the floating chrome sits under in tests:
// the macOS title band's 48 on the mac, none elsewhere.
func lightboxTopInset() float32 {
	if runtime.GOOS == "darwin" {
		return clientui.LightboxMacTopInset
	}
	return 0
}

// An image chip opens the reference's fullscreen lightbox: the close
// button is a 28 circle at the window's top right — raised by the macOS
// title band — and the picture sits centered within the window at its fit
// size. (Reference: image-preview-dialog.tsx:128-163,
// ImagePreviewSurface.tsx:491-521.)
func TestComposerImageChipOpensTheLightbox(t *testing.T) {
	h := newDesktopHarness(t)
	thumb := decodeTestBitmap(t, tinyPNG(t))
	tt := attachDraftChips(t, h, []AttachedFile{
		{Name: "shot.png", Thumb: thumb},
	})
	if err := tt.Click("Open image preview"); err != nil {
		t.Fatalf("open the lightbox: %v", err)
	}
	tt.Frame()
	overlaySettle(tt)

	closeBtn, ok := tt.AccessByRole(ui.RoleButton, "Close")
	if !ok {
		t.Fatalf("the lightbox never opened: %q", tt.Texts())
	}
	top := clientui.LightboxCloseInset + lightboxTopInset()
	if closeBtn.Bounds.W != clientui.LightboxButtonSize || closeBtn.Bounds.H != clientui.LightboxButtonSize {
		t.Errorf("the close button = %v, want the reference's 28 circle", closeBtn.Bounds)
	}
	if closeBtn.Bounds.X != 1280-clientui.LightboxCloseInset-clientui.LightboxButtonSize ||
		closeBtn.Bounds.Y != top {
		t.Errorf("the close button sits at %v, want right 16 top %v", closeBtn.Bounds, top)
	}
	picture, ok := tt.Access("shot.png")
	if !ok {
		t.Fatalf("the picture is missing from the viewer: %q", tt.Texts())
	}
	width, height := float32(1280), float32(820)
	if picture.Bounds.X+picture.Bounds.W/2 != width/2 || picture.Bounds.Y+picture.Bounds.H/2 != height/2 {
		t.Errorf("the picture is not centered: %v", picture.Bounds)
	}
	if picture.Bounds.W > width || picture.Bounds.H > height {
		t.Errorf("the picture overflows its fit: %v", picture.Bounds)
	}

	// The zoom strip reads the zoom and resets it: a wheel notch rolls
	// out, the percentage shows it, and clicking the percentage returns
	// the fit. (Reference: ImagePreviewActions.tsx.)
	centerX := picture.Bounds.X + picture.Bounds.W/2
	centerY := picture.Bounds.Y + picture.Bounds.H/2
	before := picture.Bounds.W
	tt.Wheel(centerX, centerY, 0, 120)
	tt.Frame()
	zoomed, ok := tt.Access("shot.png")
	if !ok || zoomed.Bounds.W >= before {
		t.Fatalf("a wheel-down notch did not roll the zoom out: %v/%v", ok, zoomed.Bounds)
	}
	if !tt.HasText("79%") {
		t.Errorf("the percentage never read the zoom: %q", tt.Texts())
	}
	if err := tt.Click("79%"); err != nil {
		t.Fatalf("click the percentage: %v", err)
	}
	tt.Frame()
	rest, ok := tt.Access("shot.png")
	if !ok || rest.Bounds.W != before {
		t.Errorf("the percentage never reset the fit: %v vs %v", rest.Bounds.W, before)
	}

	// The wheel's ceiling is the reference's 3: notching up past it stops
	// at 300%.
	for i := 0; i < 30; i++ {
		tt.Wheel(centerX, centerY, 0, -300)
	}
	tt.Frame()
	if !tt.HasText("300%") {
		t.Errorf("the zoom never clamped at the reference's 3: %q", tt.Texts())
	}

	// Esc closes, as the reference's dialog does.
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if _, ok := tt.AccessByRole(ui.RoleButton, "Close"); ok {
		t.Fatalf("Escape never closed the viewer")
	}
}

// A picture larger than the window pans by drag once it is zoomed past
// its fit, and stays centered while it fits — the reference's surface
// pans the zoomed picture only. (Reference: ImagePreviewSurface.tsx.)
func TestLightboxPansTheZoomedPicture(t *testing.T) {
	h := newDesktopHarness(t)
	path := writeAttachmentPNG(t, os.TempDir(), "artemis-test-wide.png", 800, 600)
	defer func() { _ = os.Remove(path) }()
	bitmap, err := ui.DecodeBitmap(readFile(t, path))
	if err != nil {
		t.Fatalf("decode the test picture: %v", err)
	}
	tt := attachDraftChips(t, h, []AttachedFile{{Name: "wide.png", Thumb: bitmap}})
	if err := tt.Click("Open image preview"); err != nil {
		t.Fatalf("open the lightbox: %v", err)
	}
	tt.Frame()
	overlaySettle(tt)
	at, ok := tt.Access("wide.png")
	if !ok {
		t.Fatalf("the picture is missing: %q", tt.Texts())
	}
	fitX := at.Bounds.X

	// While the picture fits, a drag pans nothing: the clamps hold it
	// centered.
	centerX := at.Bounds.X + at.Bounds.W/2
	centerY := at.Bounds.Y + at.Bounds.H/2
	tt.Press(centerX, centerY)
	tt.Move(centerX+60, centerY+40)
	tt.Release(centerX+60, centerY+40)
	tt.Frame()
	fit, ok := tt.Access("wide.png")
	if !ok || fit.Bounds.X != fitX {
		t.Fatalf("a drag moved a fitting picture: %v vs %v", ok, fit.Bounds)
	}

	// Zoomed past the fit, the same drag pans within the clamps. The
	// zoomed picture fills the window, so its clipped bounds stay put:
	// the picture's own gradient shows the pan, its red channel shifting
	// one step per DIP.
	for i := 0; i < 3; i++ {
		tt.Wheel(centerX, centerY, 0, -100)
	}
	tt.Frame()
	before := pixelRed(t, tt, 100, 100)
	tt.Press(centerX, centerY)
	tt.Move(centerX+60, centerY+40)
	tt.Release(centerX+60, centerY+40)
	tt.Frame()
	after := pixelRed(t, tt, 100, 100)
	if before == after {
		t.Fatalf("a drag did not pan the zoomed picture: red %d stayed", before)
	}
}

// pixelRed reads the painted red channel at one point.
func pixelRed(t *testing.T, tt *ui.Tester, x, y int) int {
	t.Helper()
	r, _, _, _ := tt.Image().At(x, y).RGBA()
	return int(r >> 8)
}

// Two image chips open as one gallery: the arrows walk it, wrapping at
// its ends, and a single image shows no arrows at all.
// (Reference: image-preview-dialog.tsx:164-190.)
func TestLightboxGalleryWalksAndWraps(t *testing.T) {
	h := newDesktopHarness(t)
	thumb := decodeTestBitmap(t, tinyPNG(t))
	tt := attachDraftChips(t, h, []AttachedFile{
		{Name: "shot.png", Thumb: thumb},
		{Name: "second.png", Thumb: thumb},
	})
	if err := tt.Click("Open image preview"); err != nil {
		t.Fatalf("open the lightbox: %v", err)
	}
	tt.Frame()
	overlaySettle(tt)
	if !tt.HasText("Next image") || !tt.HasText("Previous image") {
		t.Fatalf("the gallery arrows are missing: %q", tt.Texts())
	}
	if err := tt.Click("Next image"); err != nil {
		t.Fatalf("walk to the next image: %v", err)
	}
	tt.Frame()
	if _, ok := tt.Access("second.png"); !ok {
		t.Fatalf("the gallery never walked to the second image: %q", tt.Texts())
	}
	// The walk wraps: back from the first image lands on the last.
	if err := tt.Click("Previous image"); err != nil {
		t.Fatalf("walk back: %v", err)
	}
	tt.Frame()
	if _, ok := tt.Access("shot.png"); !ok {
		t.Fatalf("the gallery never walked back: %q", tt.Texts())
	}
	if err := tt.Click("Previous image"); err != nil {
		t.Fatalf("wrap back: %v", err)
	}
	tt.Frame()
	if _, ok := tt.Access("second.png"); !ok {
		t.Fatalf("the gallery never wrapped at its start: %q", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
}

// A text chip opens the side pane's attachment preview tab: the file's
// 40-high header over the bounded text, one tab per attachment — a second
// click activates the tab that is already there — and closing it drops
// its state.
func TestComposerTextChipOpensTheAttachmentPaneTab(t *testing.T) {
	h := newDesktopHarness(t)
	path := filepath.Join(t.TempDir(), "notes.md")
	if err := os.WriteFile(path, []byte("# hello\nbody"), 0o600); err != nil {
		t.Fatalf("write the attachment: %v", err)
	}
	tt := attachDraftChips(t, h, []AttachedFile{{Name: "notes.md", Path: path}})
	if err := tt.Click("Open text preview"); err != nil {
		t.Fatalf("open the preview: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		return tt.HasText("notes.md") && tt.HasText("# hello")
	}, "the tab's text to load")

	header, ok := tt.AccessByRole(ui.RoleGroup, "Attachment preview")
	if !ok {
		t.Fatalf("the tab's header is missing: %q", tt.Texts())
	}
	// The reference's pane header is 40 high (AttachmentPreviewSidePane
	// .tsx:99-104).
	if header.Bounds.H != 40 {
		t.Errorf("the tab header = %v high, want the reference's 40", header.Bounds)
	}

	// The second click activates the tab that is already open instead of
	// stacking a second one.
	if err := tt.Click("Open text preview"); err != nil {
		t.Fatalf("re-open the preview: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool { return true }, "nothing")
	if len(h.d.paneTabs) != 1 {
		t.Errorf("the pane carries %d tabs, want one preview: %v", len(h.d.paneTabs), h.d.paneTabs)
	}

	// Closing the tab drops its fetch state with it.
	if err := tt.Click("Close notes.md"); err != nil {
		t.Fatalf("close the tab: %v", err)
	}
	tt.Frame()
	if len(h.d.paneAtt) != 0 {
		t.Errorf("the closed tab left its state: %d entries", len(h.d.paneAtt))
	}
}

// The remove badge never opens a viewer: a click on it removes the chip
// and nothing else happens, as the reference stops the propagation.
func TestAttachmentRemoveBadgeDoesNotOpenTheViewer(t *testing.T) {
	h := newDesktopHarness(t)
	thumb := decodeTestBitmap(t, tinyPNG(t))
	tt := attachDraftChips(t, h, []AttachedFile{
		{Name: "shot.png", Thumb: thumb},
		{Name: "notes.md"},
	})
	if err := tt.Click("Remove shot.png"); err != nil {
		t.Fatalf("click the badge: %v", err)
	}
	tt.Frame()
	if tt.HasText("Open image preview") {
		t.Fatalf("the badge's chip survived its removal")
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, "Close"); ok {
		t.Fatalf("the badge's click opened the lightbox")
	}
	if !tt.HasText("Open text preview") {
		t.Fatalf("the neighbouring chip was lost: %q", tt.Texts())
	}
}

// An openable chip is reachable by keyboard: Tab rests on it and Enter
// opens its viewer, as the reference's role button takes Enter and Space.
func TestAttachmentChipOpensWithTheKeyboard(t *testing.T) {
	h := newDesktopHarness(t)
	thumb := decodeTestBitmap(t, tinyPNG(t))
	tt := attachDraftChips(t, h, []AttachedFile{{Name: "shot.png", Thumb: thumb}})

	opened := false
	for i := 0; i < 40 && !opened; i++ {
		tt.Key(0, ui.KeyTab)
		tt.Frame()
		chip, ok := tt.AccessByRole(ui.RoleButton, "Open image preview")
		opened = ok && chip.Focused
	}
	if !opened {
		t.Fatalf("Tab never rested on the image chip")
	}
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if _, ok := tt.AccessByRole(ui.RoleButton, "Close"); !ok {
		t.Fatalf("Enter never opened the lightbox: %q", tt.Texts())
	}
}

// readFile is os.ReadFile's test form, so the PNG helper stays small.
func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

// A transcript image chip opens the lightbox on the server's copy: the
// viewer fetches the attachment by its ID, decodes it, and the picture
// appears — the sent message's image previews even when no chip thumbnail
// ever carried it.
func TestTranscriptImageChipFetchesAndShowsTheLightbox(t *testing.T) {
	attachmentID := "att_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	sync := strings.Replace(wireSessionSync(),
		`"role":"user","text":"fix the failing test"`,
		`"role":"user","text":"fix the failing test","attachments":[{`+
			`"id":"`+attachmentID+`","filename":"shot.png","mime":"image/png",`+
			`"size":120,"sha256":"aa","kind":"image","width":2,"height":2}]`, 1)
	h := newDesktopHarnessWith(t, sync)
	h.fake.setRoute("GET", "/api/v1/attachments/"+attachmentID, http.StatusOK,
		string(tinyPNG(t)))
	tt := h.tt
	tt.Frame()

	// Isolate the fetch first: the same call the viewer's goroutine makes.
	data, fetchErr := h.d.loadAttachmentBytes(attachmentRef{id: attachmentID})
	t.Logf("direct fetch: len=%d err=%v", len(data), fetchErr)
	if err := tt.Click("Open image preview"); err != nil {
		t.Fatalf("open the lightbox: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		tt.Advance(10 * time.Millisecond)
		tt.Frame()
		if picture, ok := tt.Access("shot.png"); ok {
			if picture.Bounds.W <= 0 || picture.Bounds.H <= 0 {
				for _, a := range tt.AccessAll() {
					if a.Name == "shot.png" || a.Role == ui.RoleImage {
						t.Logf("AT role=%v name=%q bounds=%v", a.Role, a.Name, a.Bounds)
					}
				}
				h.d.mu.Lock()
				for i, item := range h.d.attItems {
					t.Logf("item %d name=%q image=%v unavailable=%v", i, item.Name, item.Image != nil, item.Unavailable)
				}
				for i, ref := range h.d.attRefs {
					t.Logf("ref %d name=%q id=%q path=%q thumb=%v", i, ref.name, ref.id, ref.path, ref.thumb != nil)
				}
				h.d.mu.Unlock()
				t.Logf("attachment GETs: %d", h.fake.gets["/api/v1/attachments/"+attachmentID])
				if idx := h.fake.requestOrder("GET /api/v1/attachments/" + attachmentID); idx >= 0 {
					t.Logf("saw the attachment request at %d", idx)
				} else {
					t.Logf("the attachment request never reached the fake")
				}
				if h.d.attItems[0].Image != nil {
					w, h := ui.ImageSize(h.d.attItems[0].Image)
					t.Logf("decoded natural size: %vx%v", w, h)
				}
				t.Fatalf("the fetched picture rendered empty: %v", picture.Bounds)
			}
			if picture.Bounds.X+picture.Bounds.W/2 != float32(1280)/2 {
				t.Errorf("the fetched picture is not centered: %v", picture.Bounds)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the fetched picture never showed: %q", tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
}

// A stored attachment's preview carries the delete action: the server's
// removal closes the tab with the file it named, and the DELETE reached the
// attachment's own route.
func TestAttachmentPaneDeletesTheStoredAttachment(t *testing.T) {
	h := newDesktopHarness(t)
	const id = "att_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	h.fake.setRoute("DELETE", "/api/v1/attachments/"+id, http.StatusNoContent, "")
	tt := h.tt
	tt.Frame()
	h.d.openTextPane(attachmentRef{name: "notes.md", mime: "text/markdown", id: id})
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		return tt.HasText("notes.md")
	}, "the preview tab")
	if err := tt.Click("Delete the attachment"); err != nil {
		t.Fatalf("the delete action is not clickable: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		return !tt.HasText("notes.md")
	}, "the tab to close")
	if h.fake.deleteHits("/"+id) != 1 {
		t.Errorf("the delete endpoint never took the call (order %d)", h.fake.requestOrder("DELETE /api/v1/attachments/"+id))
	}
}
