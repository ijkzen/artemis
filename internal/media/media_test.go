package media_test

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"testing"

	"github.com/ijkzen/artemis/internal/media"
)

func encodePNG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode PNG: %v", err)
	}
	return buf.Bytes()
}

func solid(width, height int, c color.NRGBA) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.SetNRGBA(x, y, c)
		}
	}
	return img
}

func TestSniffClassifiesMediaByMagic(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		head []byte
		kind media.Kind
		mime string
	}{
		{"png", []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, media.KindImage, media.MIMEPNG},
		{"jpeg", []byte{0xff, 0xd8, 0xff, 0xe0}, media.KindImage, media.MIMEJPEG},
		{"gif", []byte("GIF89a"), media.KindImage, media.MIMEGIF},
		{"webp", []byte("RIFF\x00\x00\x00\x00WEBPVP8 "), media.KindImage, media.MIMEWebP},
		{"pdf", []byte("%PDF-1.7\n"), media.KindPDF, media.MIMEPDF},
		{"text", []byte("hello"), "", ""},
	}
	for _, tc := range cases {
		info := media.Sniff(tc.head)
		if info.Kind != tc.kind || info.MIME != tc.mime {
			t.Errorf("%s: Sniff = %+v, want kind %q mime %q", tc.name, info, tc.kind, tc.mime)
		}
	}
}

func TestDetectEncoding(t *testing.T) {
	t.Parallel()

	if got := media.DetectEncoding([]byte{0xff, 0xfe, 'h', 0}); got != media.EncodingUTF16 {
		t.Errorf("UTF-16 LE = %v, want EncodingUTF16", got)
	}
	if got := media.DetectEncoding([]byte{0xfe, 0xff, 0, 'h'}); got != media.EncodingUTF16 {
		t.Errorf("UTF-16 BE = %v, want EncodingUTF16", got)
	}
	if got := media.DetectEncoding([]byte{0x00, 0x00, 0xfe, 0xff}); got != media.EncodingUnsupported {
		t.Errorf("UTF-32 BE = %v, want EncodingUnsupported", got)
	}
	if got := media.DetectEncoding([]byte("plain")); got != media.EncodingUnknown {
		t.Errorf("plain = %v, want EncodingUnknown", got)
	}
}

func TestTranscodeUTF16(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer
	// "hi" in little-endian UTF-16 with a BOM.
	err := media.TranscodeUTF16(bytes.NewReader([]byte{0xff, 0xfe, 'h', 0, 'i', 0}), &out)
	if err != nil {
		t.Fatalf("TranscodeUTF16: %v", err)
	}
	if got := out.String(); got != "hi" {
		t.Errorf("transcoded = %q, want %q", got, "hi")
	}
}

func TestIsTextScansTheWholeStream(t *testing.T) {
	t.Parallel()

	if ok, err := media.IsText(bytes.NewReader([]byte("hello\nworld\n"))); err != nil || !ok {
		t.Errorf("valid UTF-8 = %v, %v; want true, nil", ok, err)
	}
	if ok, _ := media.IsText(bytes.NewReader([]byte{'c', 'a', 'f', 0xe9})); ok {
		t.Error("latin-1 bytes classified as text")
	}
	if ok, _ := media.IsText(bytes.NewReader([]byte("hello\x00world"))); ok {
		t.Error("NUL byte classified as text")
	}

	// A multi-byte rune split across the 32 KiB scan buffer is still one
	// valid rune, not corruption.
	var stream bytes.Buffer
	stream.Write(bytes.Repeat([]byte("a"), 32<<10-1))
	stream.WriteString("é")
	stream.WriteString("tail")
	if ok, err := media.IsText(bytes.NewReader(stream.Bytes())); err != nil || !ok {
		t.Errorf("split rune = %v, %v; want true, nil", ok, err)
	}
}

func TestNormalizeImageLeavesASmallImageAlone(t *testing.T) {
	t.Parallel()

	data := encodePNG(t, solid(20, 10, color.NRGBA{R: 10, G: 20, B: 30, A: 255}))
	out, mime, err := media.NormalizeImage(data, media.MIMEPNG)
	if err != nil {
		t.Fatalf("NormalizeImage: %v", err)
	}
	if mime != media.MIMEPNG || !bytes.Equal(out, data) {
		t.Errorf("small image was re-encoded: mime %q, %d bytes vs %d", mime, len(out), len(data))
	}
}

func TestNormalizeImageCapsTheLongEdge(t *testing.T) {
	t.Parallel()

	data := encodePNG(t, solid(3000, 100, color.NRGBA{R: 200, G: 10, B: 10, A: 255}))
	out, mime, err := media.NormalizeImage(data, media.MIMEPNG)
	if err != nil {
		t.Fatalf("NormalizeImage: %v", err)
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("decode normalized image: %v", err)
	}
	if mime != media.MIMEJPEG || format != "jpeg" {
		t.Errorf("opaque image mime = %q format = %q, want jpeg", mime, format)
	}
	if config.Width != media.MaxImageEdge {
		t.Errorf("width = %d, want %d", config.Width, media.MaxImageEdge)
	}
	if config.Height != 67 {
		t.Errorf("height = %d, want the proportional 67", config.Height)
	}
}

func TestNormalizeImageKeepsTransparencyAsPNG(t *testing.T) {
	t.Parallel()

	data := encodePNG(t, solid(3000, 100, color.NRGBA{R: 10, G: 20, B: 30, A: 100}))
	out, mime, err := media.NormalizeImage(data, media.MIMEPNG)
	if err != nil {
		t.Fatalf("NormalizeImage: %v", err)
	}
	if mime != media.MIMEPNG {
		t.Errorf("transparent image mime = %q, want image/png", mime)
	}
	config, _, err := image.DecodeConfig(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("decode normalized image: %v", err)
	}
	if config.Width != media.MaxImageEdge {
		t.Errorf("width = %d, want %d", config.Width, media.MaxImageEdge)
	}
}

func TestNormalizeImageReducesAnimatedGIFToFirstFrame(t *testing.T) {
	t.Parallel()

	frame := solid(10, 10, color.NRGBA{R: 1, G: 2, B: 3, A: 255})
	var buf bytes.Buffer
	animation := &gif.GIF{
		Image: []*image.Paletted{toPaletted(frame), toPaletted(frame)},
		Delay: []int{0, 0},
	}
	if err := gif.EncodeAll(&buf, animation); err != nil {
		t.Fatalf("encode GIF: %v", err)
	}
	out, mime, err := media.NormalizeImage(buf.Bytes(), media.MIMEGIF)
	if err != nil {
		t.Fatalf("NormalizeImage: %v", err)
	}
	if mime == media.MIMEGIF {
		t.Errorf("GIF was delivered unchanged as a GIF")
	}
	if _, format, err := image.DecodeConfig(bytes.NewReader(out)); err != nil || format != "jpeg" {
		t.Errorf("normalized GIF format = %q, err = %v; want a single JPEG frame", format, err)
	}
}

func toPaletted(img image.Image) *image.Paletted {
	bounds := img.Bounds()
	palette := color.Palette{color.NRGBA{}, color.NRGBA{R: 1, G: 2, B: 3, A: 255}}
	out := image.NewPaletted(bounds, palette)
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			out.Set(x, y, img.At(x, y))
		}
	}
	return out
}

func TestNormalizeImageCapsTheBase64Payload(t *testing.T) {
	t.Parallel()

	// A noisy image does not compress: a 2000 px PNG is far above 5 MiB, so
	// the normalizer has to re-encode and scale it below the cap.
	img := image.NewNRGBA(image.Rect(0, 0, 2000, 2000))
	state := uint32(1)
	for y := 0; y < 2000; y++ {
		for x := 0; x < 2000; x++ {
			state ^= state << 13
			state ^= state >> 17
			state ^= state << 5
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(state), G: uint8(state >> 8), B: uint8(state >> 16), A: 255})
		}
	}
	data := encodePNG(t, img)
	out, mime, err := media.NormalizeImage(data, media.MIMEPNG)
	if err != nil {
		t.Fatalf("NormalizeImage: %v", err)
	}
	if mime == media.MIMEPNG {
		t.Errorf("noisy PNG stayed PNG")
	}
	encoded := (len(out) + 2) / 3 * 4
	if encoded > media.MaxImageBase64Bytes {
		t.Errorf("base64 payload = %d bytes, want at most %d", encoded, media.MaxImageBase64Bytes)
	}
	config, _, err := image.DecodeConfig(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("decode normalized image: %v", err)
	}
	if max(config.Width, config.Height) > media.MaxImageEdge {
		t.Errorf("long edge = %d, want at most %d", max(config.Width, config.Height), media.MaxImageEdge)
	}
}

// The JPEG path is exercised through an actual JPEG so the decoder and
// encoder agree on the delivered format.
func TestNormalizeImageAcceptsJPEG(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, solid(100, 50, color.NRGBA{A: 255}), &jpeg.Options{Quality: 80}); err != nil {
		t.Fatalf("encode JPEG: %v", err)
	}
	out, mime, err := media.NormalizeImage(buf.Bytes(), media.MIMEJPEG)
	if err != nil {
		t.Fatalf("NormalizeImage: %v", err)
	}
	if mime != media.MIMEJPEG || !bytes.Equal(out, buf.Bytes()) {
		t.Errorf("small JPEG was re-encoded: mime %q", mime)
	}
}
