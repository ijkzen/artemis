package ringbuf_test

import (
	"testing"

	"github.com/ijkzen/artemis/internal/ringbuf"
)

func TestBufferKeepsNewestBytes(t *testing.T) {
	t.Parallel()
	buffer := ringbuf.New(4)
	_, _ = buffer.Write([]byte("ab"))
	_, _ = buffer.Write([]byte("cde"))
	if got := string(buffer.Bytes()); got != "bcde" {
		t.Fatalf("bytes = %q, want bcde", got)
	}
	_, _ = buffer.Write([]byte("fghij"))
	if got := string(buffer.Bytes()); got != "ghij" {
		t.Fatalf("bytes = %q, want ghij", got)
	}
	if buffer.Len() != 4 {
		t.Fatalf("len = %d, want 4", buffer.Len())
	}
}

func TestBufferWrapsRepeatedly(t *testing.T) {
	t.Parallel()
	buffer := ringbuf.New(5)
	for _, chunk := range []string{"abc", "de", "fgh", "ij"} {
		_, _ = buffer.Write([]byte(chunk))
	}
	if got := string(buffer.Bytes()); got != "fghij" {
		t.Fatalf("bytes = %q, want fghij", got)
	}
}

func TestEmptyBuffer(t *testing.T) {
	t.Parallel()
	buffer := ringbuf.New(0)
	_, _ = buffer.Write([]byte("ignored"))
	if buffer.Bytes() != nil || buffer.Len() != 0 {
		t.Fatalf("empty buffer retained data: %q", buffer.Bytes())
	}
}
