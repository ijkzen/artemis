// Package ringbuf keeps the newest N bytes of a byte stream. It is the bounded
// tail shared by background job output and PTY replay. It is not safe for
// concurrent use; the owner holds its own lock.
package ringbuf

// Buffer is a fixed-capacity ring of bytes.
type Buffer struct {
	buf    []byte
	start  int
	length int
}

// New returns a buffer that keeps at most size bytes.
func New(size int) *Buffer {
	if size < 0 {
		size = 0
	}
	return &Buffer{buf: make([]byte, size)}
}

// Write appends p, dropping the oldest bytes once the buffer is full.
func (b *Buffer) Write(p []byte) (int, error) {
	size := len(b.buf)
	if size == 0 {
		return len(p), nil
	}
	if len(p) >= size {
		copy(b.buf, p[len(p)-size:])
		b.start, b.length = 0, size
		return len(p), nil
	}
	if overflow := b.length + len(p) - size; overflow > 0 {
		b.start = (b.start + overflow) % size
		b.length -= overflow
	}
	end := (b.start + b.length) % size
	take := copy(b.buf[end:], p)
	if take < len(p) {
		copy(b.buf, p[take:])
	}
	b.length += len(p)
	return len(p), nil
}

// Bytes returns the retained bytes in order as a copy.
func (b *Buffer) Bytes() []byte {
	if b.length == 0 {
		return nil
	}
	out := make([]byte, b.length)
	for i := 0; i < b.length; i++ {
		out[i] = b.buf[(b.start+i)%len(b.buf)]
	}
	return out
}

// Len returns how many bytes are retained.
func (b *Buffer) Len() int { return b.length }

// Cap returns the buffer's capacity.
func (b *Buffer) Cap() int { return len(b.buf) }
