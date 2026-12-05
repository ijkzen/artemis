// Package media classifies attachment bytes and prepares media for model
// requests. Classification is always on the bytes, never on a filename or a
// client-declared type.
package media

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	_ "image/gif" // register GIF with image.Decode
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"unicode/utf8"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // register WebP with image.Decode
	"golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"
)

// Limits from the attachment and core-tool contracts.
const (
	// MaxUploadBytes bounds one attachment's stored bytes.
	MaxUploadBytes int64 = 20 << 20
	// MaxFilesPerMessage bounds file parts in one prompt.
	MaxFilesPerMessage = 8
	// MaxMessageAttachmentBytes bounds the total attachment bytes one prompt
	// may reference.
	MaxMessageAttachmentBytes int64 = 40 << 20
	// MaxInlineTextBytes bounds one text attachment inlined for the model.
	MaxInlineTextBytes = 128 << 10
	// MaxInlineMessageTextBytes bounds all inlined text of one message.
	MaxInlineMessageTextBytes = 512 << 10
	// MaxImageEdge is the long-edge limit of a delivered image.
	MaxImageEdge = 2000
	// MaxImageBase64Bytes bounds the base64 payload of a delivered image.
	MaxImageBase64Bytes = 5 << 20
	// MaxListingEntries bounds one directory-listing attachment.
	MaxListingEntries = 500
	// MaxListingBytes bounds the text of one directory-listing attachment.
	MaxListingBytes = 64 << 10
)

// Kind is the server-classified form of an attachment.
type Kind string

// Attachment kinds. The value decides how the content reaches the model.
const (
	KindText      Kind = "text"
	KindImage     Kind = "image"
	KindPDF       Kind = "pdf"
	KindDirectory Kind = "directory"
	KindBinary    Kind = "binary"
)

// ValidKind reports whether kind is one of the attachment kinds.
func ValidKind(kind Kind) bool {
	switch kind {
	case KindText, KindImage, KindPDF, KindDirectory, KindBinary:
		return true
	}
	return false
}

// MIME types assigned by classification.
const (
	MIMETextPlain   = "text/plain"
	MIMEMarkdown    = "text/markdown"
	MIMEPNG         = "image/png"
	MIMEJPEG        = "image/jpeg"
	MIMEGIF         = "image/gif"
	MIMEWebP        = "image/webp"
	MIMEPDF         = "application/pdf"
	MIMEOctetStream = "application/octet-stream"
)

// Info is the classification of one attachment.
type Info struct {
	Kind   Kind
	MIME   string
	Width  int
	Height int
}

var (
	pngMagic  = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
	jpegMagic = []byte{0xff, 0xd8, 0xff}
	gifMagic  = []byte("GIF8")
	pdfMagic  = []byte("%PDF-")
	webpMagic = []byte("WEBP")

	utf32BEBOM = []byte{0x00, 0x00, 0xFE, 0xFF}
	utf32LEBOM = []byte{0xFF, 0xFE, 0x00, 0x00}
	utf16BEBOM = []byte{0xFE, 0xFF}
	utf16LEBOM = []byte{0xFF, 0xFE}
)

// Sniff classifies a head of a stream by magic. A zero Kind means the bytes
// carry no media signature and still need text/binary classification.
func Sniff(head []byte) Info {
	switch {
	case bytes.HasPrefix(head, pngMagic):
		return Info{Kind: KindImage, MIME: MIMEPNG}
	case bytes.HasPrefix(head, jpegMagic):
		return Info{Kind: KindImage, MIME: MIMEJPEG}
	case bytes.HasPrefix(head, gifMagic):
		return Info{Kind: KindImage, MIME: MIMEGIF}
	case len(head) >= 12 && bytes.HasPrefix(head[8:], webpMagic):
		return Info{Kind: KindImage, MIME: MIMEWebP}
	case bytes.HasPrefix(head, pdfMagic):
		return Info{Kind: KindPDF, MIME: MIMEPDF}
	}
	return Info{}
}

// Encoding says how a non-media stream should be read.
type Encoding int

// Non-media encodings.
const (
	EncodingUnknown Encoding = iota
	// EncodingUTF16 means the stream starts with a UTF-16 BOM and is
	// transcoded to UTF-8 before it is stored.
	EncodingUTF16
	// EncodingUnsupported means a UTF-32 BOM or a BOM-shaped prefix the
	// server cannot classify as text.
	EncodingUnsupported
)

// DetectEncoding reports the encoding marker of a non-media stream.
func DetectEncoding(head []byte) Encoding {
	switch {
	case bytes.HasPrefix(head, utf32BEBOM), bytes.HasPrefix(head, utf32LEBOM):
		return EncodingUnsupported
	case bytes.HasPrefix(head, utf16LEBOM), bytes.HasPrefix(head, utf16BEBOM):
		return EncodingUTF16
	}
	return EncodingUnknown
}

// TranscodeUTF16 copies a UTF-16 stream with a BOM to UTF-8. The output is
// not validated here; the caller classifies the transcoded bytes as text or
// binary.
func TranscodeUTF16(r io.Reader, w io.Writer) error {
	decoder := unicode.UTF16(unicode.BigEndian, unicode.UseBOM).NewDecoder()
	if _, err := io.Copy(w, transform.NewReader(r, decoder)); err != nil {
		return fmt.Errorf("media: transcode UTF-16: %w", err)
	}
	return nil
}

// IsText reports whether the whole stream is valid UTF-8 with no NUL byte.
// It reads the stream to EOF.
func IsText(r io.Reader) (bool, error) {
	buf := make([]byte, 32<<10)
	carry := make([]byte, 0, utf8.UTFMax)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			data := buf[:n]
			if len(carry) > 0 {
				data = append(carry, data...)
				carry = carry[:0]
			}
			if bytes.IndexByte(data, 0) >= 0 {
				return false, nil
			}
			index := 0
			for index < len(data) {
				r, size := utf8.DecodeRune(data[index:])
				switch {
				case r == utf8.RuneError && size == 1:
					if !utf8.FullRune(data[index:]) {
						carry = append(carry, data[index:]...)
						index = len(data)
						continue
					}
					return false, nil
				default:
					index += size
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return len(carry) == 0, nil
			}
			return false, fmt.Errorf("media: validate text: %w", err)
		}
	}
}

// ImageDimensions decodes only an image header. A format that cannot be
// decoded returns zero dimensions, not an error: the bytes stay classified
// as an image by their magic.
func ImageDimensions(r io.Reader) (int, int) {
	config, _, err := image.DecodeConfig(r)
	if err != nil {
		return 0, 0
	}
	return config.Width, config.Height
}

// NormalizeImage prepares image bytes for delivery to a model. The long edge
// is capped at MaxImageEdge and the base64 payload at MaxImageBase64Bytes.
// An image that already fits is returned unchanged, except a GIF, which is
// always reduced to its first frame. Transparency is preserved by encoding
// as PNG; opaque images become JPEG.
func NormalizeImage(data []byte, mime string) ([]byte, string, error) {
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, "", fmt.Errorf("media: decode image: %w", err)
	}
	bounds := img.Bounds()
	if bounds.Dx() <= 0 || bounds.Dy() <= 0 {
		return nil, "", fmt.Errorf("media: decode image: empty bounds")
	}

	animated := mime == MIMEGIF
	if !animated && fitsPayload(data, bounds) {
		return data, mime, nil
	}

	opaque := true
	if checker, ok := img.(interface{ Opaque() bool }); ok {
		opaque = checker.Opaque()
	}
	outputMIME := MIMEJPEG
	if !opaque {
		outputMIME = MIMEPNG
	}

	scale := 1.0
	if longEdge := max(bounds.Dx(), bounds.Dy()); longEdge > MaxImageEdge {
		scale = float64(MaxImageEdge) / float64(longEdge)
	}
	if outputMIME == MIMEPNG {
		// PNG has no quality knob: scale down in 75% steps until it fits.
		for {
			encoded, err := encodeScaled(img, outputMIME, scale, 0)
			if err != nil {
				return nil, "", err
			}
			if len(encoded) <= maxImageBytes() {
				return encoded, outputMIME, nil
			}
			scale *= 0.75
			if scale < 0.01 {
				return nil, "", fmt.Errorf("media: image does not fit the delivery cap")
			}
		}
	}

	// JPEG first tries the documented quality ladder at the current scale,
	// then keeps scaling down by 75% per attempt.
	for _, quality := range []int{85, 75, 60} {
		encoded, err := encodeScaled(img, outputMIME, scale, quality)
		if err != nil {
			return nil, "", err
		}
		if len(encoded) <= maxImageBytes() {
			return encoded, outputMIME, nil
		}
	}
	for {
		scale *= 0.75
		if scale < 0.01 {
			return nil, "", fmt.Errorf("media: image does not fit the delivery cap")
		}
		encoded, err := encodeScaled(img, outputMIME, scale, 60)
		if err != nil {
			return nil, "", err
		}
		if len(encoded) <= maxImageBytes() {
			return encoded, outputMIME, nil
		}
	}
}

// fitsPayload reports whether the original bytes are already deliverable.
func fitsPayload(data []byte, bounds image.Rectangle) bool {
	longEdge := max(bounds.Dx(), bounds.Dy())
	return longEdge <= MaxImageEdge && len(data) <= maxImageBytes()
}

// maxImageBytes is the decoded byte length of the base64 cap.
func maxImageBytes() int {
	return MaxImageBase64Bytes * 3 / 4
}

// encodeScaled resizes and encodes one attempt. quality applies to JPEG only.
func encodeScaled(src image.Image, mime string, scale float64, quality int) ([]byte, error) {
	width := max(1, int(math.Round(float64(src.Bounds().Dx())*scale)))
	height := max(1, int(math.Round(float64(src.Bounds().Dy())*scale)))
	dst := image.NewNRGBA(image.Rect(0, 0, width, height))
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Over, nil)

	var buf bytes.Buffer
	if mime == MIMEPNG {
		if err := png.Encode(&buf, dst); err != nil {
			return nil, fmt.Errorf("media: encode PNG: %w", err)
		}
		return buf.Bytes(), nil
	}
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: quality}); err != nil {
		return nil, fmt.Errorf("media: encode JPEG: %w", err)
	}
	return buf.Bytes(), nil
}
