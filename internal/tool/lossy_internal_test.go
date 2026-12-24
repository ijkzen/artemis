package tool

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

// TestLineScannerBoundsInvalidLineMemoryAndChecksWholeLineNUL protects bounded
// memory on huge invalid lines: capture never exceeds maxLineCaptureRunes whole
// runes, yet NUL is still detected at the very end of an overflowed line.
func TestLineScannerBoundsInvalidLineMemoryAndChecksWholeLineNUL(t *testing.T) {
	t.Parallel()

	raw := append(bytes.Repeat([]byte{0xff}, 8<<20), '\n')
	raw = append(raw, "next\n"...)
	sc := newLineScanner(bytes.NewReader(raw))
	line, longer, ok, err := sc.next()
	if err != nil || !ok || !longer {
		t.Fatalf("next = longer=%v ok=%v err=%v", longer, ok, err)
	}
	if !utf8.ValidString(line) {
		t.Fatal("line is not valid UTF-8")
	}
	if runes := utf8.RuneCountInString(line); runes != maxLineCaptureRunes {
		t.Fatalf("captured %d runes, want %d", runes, maxLineCaptureRunes)
	}
	if cap(sc.capture) > 4*maxLineCaptureRunes*2 {
		t.Fatalf("capture backing array grew to %d bytes for one line", cap(sc.capture))
	}
	line2, _, ok2, err2 := sc.next()
	if err2 != nil || !ok2 || line2 != "next" {
		t.Fatalf("second line = %q ok=%v err=%v", line2, ok2, err2)
	}

	nulTail := bytes.Repeat([]byte{0x80}, 8<<20)
	nulTail = append(nulTail, 0, '\n')
	scNUL := newLineScanner(bytes.NewReader(nulTail))
	if _, _, _, err := scNUL.next(); !errors.Is(err, errBinaryContent) {
		t.Fatalf("NUL after 8 MiB of invalid bytes error = %v, want errBinaryContent", err)
	}
}

// TestDecodeLossyUTF8WHATWGMaximalSubparts pins WHATWG TextDecoder replacement
// cases where utf8.DecodeRune's 1-byte error step gives different rune counts.
func TestDecodeLossyUTF8WHATWGMaximalSubparts(t *testing.T) {
	t.Parallel()

	r := "\uFFFD"
	cases := []struct {
		in   []byte
		want string
	}{
		{[]byte{0xe9, 0x82, 'A'}, r + "A"},
		{[]byte{0xe2, 0x82}, r},
		{[]byte{0xf0, 0x9f, 0x92}, r},
		{[]byte{0xed, 0xa0, 0x80}, r + r + r},
		{[]byte{0xe0, 0x80, 0x80}, r + r + r},
		{[]byte{0xf4, 0x90, 0x80, 0x80}, r + r + r + r},
		{[]byte{0xc0, 0xaf}, r + r},
		{[]byte{0xef, 0xbb, 'x'}, r + "x"},
		{[]byte{0xe2, 0x82, 0xac}, "€"},
	}
	for _, tc := range cases {
		if got := decodeLossyUTF8(tc.in); got != tc.want {
			t.Errorf("decodeLossyUTF8(%x) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if strings.Contains(decodeLossyUTF8([]byte("plain ascii")), r) {
		t.Fatal("ASCII fast path inserted replacement runes")
	}
}
