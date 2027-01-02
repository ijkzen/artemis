package clientui_test

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

func solidPNG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func openImageButtons(tt *ui.Tester) []ui.AccessInfo {
	var out []ui.AccessInfo
	for _, a := range tt.AccessAll() {
		if a.Role == ui.RoleButton && a.Name == "Open image preview" {
			out = append(out, a)
		}
	}
	return out
}

func pumpUntil(t *testing.T, tt *ui.Tester, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for {
		tt.Frame()
		tt.Advance(50 * time.Millisecond)
		if cond() {
			tt.Frame()
			if cond() {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("condition never settled; texts=%q", tt.Texts())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func pixelIs(img *image.RGBA, x, y float32, want color.RGBA) bool {
	r, g, b, _ := img.At(int(x), int(y)).RGBA()
	return uint8(r>>8) == want.R && uint8(g>>8) == want.G && uint8(b>>8) == want.B
}

// A user prompt's image attachments render as 80×80 picture thumbnails
// (not filename chips), non-image attachments keep their chips, and clicking
// a thumbnail opens that attachment in the viewer.
func TestUserImageAttachmentsRenderThumbnailsAndOpenThem(t *testing.T) {
	redPNG := solidPNG(t, 120, 80, color.RGBA{R: 220, G: 10, B: 10, A: 255})
	bluePNG := solidPNG(t, 120, 80, color.RGBA{R: 10, G: 20, B: 230, A: 255})

	turn := &clientui.TranscriptTurn{
		ID: "msg_1",
		User: &clientui.TranscriptRow{
			ID:   "msg_1",
			Kind: clientui.TranscriptUser,
			Text: "look at these",
			Attachments: []clientui.TranscriptAttachment{
				{ID: "att_red", Name: "red-shot.png", Mime: "image/png"},
				{ID: "att_blue", Name: "blue-shot.png", Mime: "image/png"},
				{ID: "att_doc", Name: "notes.md", Mime: "text/plain"},
			},
		},
	}
	store := clientui.NewImageStore(func(img clientui.TranscriptImage) ([]byte, error) {
		if img.AttachmentID == "att_red" {
			return redPNG, nil
		}
		return bluePNG, nil
	})
	var mu sync.Mutex
	var opened []string
	tt := ui.NewTester(func(c *ui.Context) {
		clientui.TranscriptTurnView(c, turn, clientui.TranscriptOptions{
			Images: store,
			OnOpenAttachment: func(rowID string, att clientui.TranscriptAttachment) {
				mu.Lock()
				opened = append(opened, rowID+":"+att.ID)
				mu.Unlock()
			},
		})
	}, 700, 600)

	pumpUntil(t, tt, func() bool {
		buttons := openImageButtons(tt)
		if len(buttons) != 2 {
			return false
		}
		img := tt.Image()
		return pixelIs(img, buttons[0].Bounds.X+40, buttons[0].Bounds.Y+40, color.RGBA{R: 220, G: 10, B: 10, A: 255}) &&
			pixelIs(img, buttons[1].Bounds.X+40, buttons[1].Bounds.Y+40, color.RGBA{R: 10, G: 20, B: 230, A: 255})
	})

	buttons := openImageButtons(tt)
	for i, b := range buttons {
		if b.Bounds.W != clientui.PromptImageThumbSize || b.Bounds.H != clientui.PromptImageThumbSize {
			t.Fatalf("thumbnail %d size = %vx%v, want 80x80", i, b.Bounds.W, b.Bounds.H)
		}
	}
	if tt.HasText("red-shot.png") || tt.HasText("blue-shot.png") {
		t.Fatalf("image attachment still rendered as a filename chip: %q", tt.Texts())
	}
	if !tt.HasText("notes.md") {
		t.Fatalf("non-image attachment lost its chip: %q", tt.Texts())
	}

	// Click the second thumbnail's center: opens att_blue, not the first.
	second := buttons[1].Bounds
	tt.ClickAt(second.X+second.W/2, second.Y+second.H/2)
	tt.Frame()
	mu.Lock()
	defer mu.Unlock()
	if len(opened) != 1 || opened[0] != "msg_1:att_blue" {
		t.Fatalf("opened = %v, want [msg_1:att_blue]", opened)
	}
}

// Markdown body images (attachment://, data:, and inline) render as clickable
// thumbnails with ZCode's gallery sizes, group images for the lightbox, and
// leave image syntax inside fenced code blocks alone.
func TestMarkdownBodyImagesRenderThumbnailsAndOpenGallery(t *testing.T) {
	redPNG := solidPNG(t, 400, 200, color.RGBA{R: 210, G: 0, B: 0, A: 255})
	greenPNG := solidPNG(t, 400, 200, color.RGBA{R: 0, G: 210, B: 0, A: 255})
	bluePNG := solidPNG(t, 100, 100, color.RGBA{R: 0, G: 0, B: 220, A: 255})
	dataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(greenPNG)

	src := "Before text\n\n![one](attachment://att_one)\n\n![two](" + dataURL + ")\n\nAfter " +
		"![three](attachment://att_three) tail\n\n```md\n![code](attachment://att_code)\n```\n"

	var mu sync.Mutex
	fetched := map[string]int{}
	store := clientui.NewImageStore(func(img clientui.TranscriptImage) ([]byte, error) {
		mu.Lock()
		fetched[img.AttachmentID]++
		mu.Unlock()
		if strings.HasPrefix(img.URL, "data:") {
			return greenPNG, nil
		}
		switch img.AttachmentID {
		case "att_one":
			return redPNG, nil
		case "att_three":
			return bluePNG, nil
		}
		return nil, &testFetchError{}
	})

	type openedGallery struct {
		count int
		index int
	}
	var opened []openedGallery
	turn := &clientui.TranscriptTurn{
		ID: "m_md",
		Text: &clientui.TranscriptRow{
			ID: "m_md", Kind: clientui.TranscriptAssistant, Text: src,
		},
	}
	tt := ui.NewTester(func(c *ui.Context) {
		clientui.TranscriptTurnView(c, turn, clientui.TranscriptOptions{
			Density: clientui.DensityCompact,
			Images:  store,
			OnOpenImage: func(images []clientui.TranscriptImage, index int) {
				mu.Lock()
				opened = append(opened, openedGallery{count: len(images), index: index})
				mu.Unlock()
			},
		})
	}, 800, 1100)

	pumpUntil(t, tt, func() bool {
		buttons := openImageButtons(tt)
		if len(buttons) != 3 {
			return false
		}
		shot := tt.Image()
		// First two thumbnails sit in one gallery at 176px height; the 2:1
		// aspect images measure 352x176. The inline third image is square.
		return buttons[0].Bounds.H == clientui.TranscriptImageGalleryHeight &&
			pixelIs(shot, buttons[0].Bounds.X+buttons[0].Bounds.W/2, buttons[0].Bounds.Y+buttons[0].Bounds.H/2, color.RGBA{R: 210, G: 0, B: 0, A: 255}) &&
			pixelIs(shot, buttons[1].Bounds.X+buttons[1].Bounds.W/2, buttons[1].Bounds.Y+buttons[1].Bounds.H/2, color.RGBA{R: 0, G: 210, B: 0, A: 255}) &&
			pixelIs(shot, buttons[2].Bounds.X+buttons[2].Bounds.W/2, buttons[2].Bounds.Y+buttons[2].Bounds.H/2, color.RGBA{R: 0, G: 0, B: 220, A: 255})
	})

	mu.Lock()
	codeFetches := fetched["att_code"]
	mu.Unlock()
	if codeFetches != 0 {
		t.Fatalf("code-fence image syntax triggered %d network loads", codeFetches)
	}
	if joined := strings.Join(tt.Texts(), "\n"); !strings.Contains(joined, "att_code") || !strings.Contains(joined, "Before text") {
		t.Fatalf("surrounding prose or fenced code lost: %q", tt.Texts())
	}

	// Click the second image in the gallery: lightbox gallery is [one, two], index 1.
	buttons := openImageButtons(tt)
	second := buttons[1].Bounds
	tt.ClickAt(second.X+second.W/2, second.Y+second.H/2)
	tt.Frame()
	mu.Lock()
	defer mu.Unlock()
	if len(opened) != 1 || opened[0].count != 2 || opened[0].index != 1 {
		t.Fatalf("opened gallery = %+v, want count=2 index=1", opened)
	}
}

type testFetchError struct{}

func (*testFetchError) Error() string { return "fetch failed" }

// Source parsing maps attachment URIs and server attachment URLs to IDs,
// local paths without schemes, and rejects non-image schemes.
func TestParseImageSourceClassifiesDestinations(t *testing.T) {
	if im, ok := clientui.ParseImageSource("attachment://att_123", "alt"); !ok || im.AttachmentID != "att_123" {
		t.Fatalf("attachment URI = %+v ok=%v", im, ok)
	}
	if im, ok := clientui.ParseImageSource("https://srv.example/api/v1/attachments/att_9?x=1", ""); !ok || im.AttachmentID != "att_9" {
		t.Fatalf("attachment URL = %+v ok=%v", im, ok)
	}
	if im, ok := clientui.ParseImageSource("assets/my%20pic.png", ""); !ok || im.Path != "assets/my pic.png" || im.Name != "my pic.png" {
		t.Fatalf("relative path = %+v ok=%v", im, ok)
	}
	if im, ok := clientui.ParseImageSource("file:///tmp/pic%201.png", ""); !ok || im.Path != filepath.FromSlash("/tmp/pic 1.png") {
		t.Fatalf("file URL = %+v ok=%v", im, ok)
	}
	if _, ok := clientui.ParseImageSource("javascript:alert(1)", ""); ok {
		t.Fatal("javascript: destination accepted as image")
	}
}
