package relay

import (
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/xtaci/smux"
)

// copyChunk bounds one relayed chunk: one inner TLS record fits with
// headroom, and a bounded chunk keeps backpressure per direction.
const copyChunk = 16 << 10

// writeDeadliner bounds a write by deadline.
type writeDeadliner interface {
	SetWriteDeadline(time.Time) error
}

// writeHalfCloser closes the write side while reads continue. The smux
// stream has it; the client leg's net.Conn does not.
type writeHalfCloser interface {
	CloseWrite() error
}

// runPipe carries bytes between the client WebSocket and the smux stream
// until both directions finish, a write stalls past the no-progress window,
// or the stream is torn down. It releases the reservation and the stream.
func runPipe(client net.Conn, stream *smux.Stream, s *Service, res *reservation) {
	reasons := &reasons{}
	defer func() {
		res.tunnel.unregister(stream)
		_ = stream.Close()
		_ = client.Close()
		s.release(res)
		s.metrics.observeStreamClose(reasons.name())
	}()

	// client → server ends with a half-close: the server keeps its side
	// until its own close_notify. server → client ends when the stream does;
	// both directions together close the client leg.
	c2sDone := make(chan directionResult, 1)
	s2cDone := make(chan directionResult, 1)
	noProgress := s.limits.NoProgressTimeout
	go func() {
		c2sDone <- pipeDirection(stream, client, s, "client_to_server", noProgress, true, reasons)
	}()
	go func() {
		s2cDone <- pipeDirection(client, stream, s, "server_to_client", noProgress, false, reasons)
	}()

	// The stream can die without either copy loop noticing: a grant revoke
	// or a tunnel replacement closes it from the outside. When it does, the
	// client leg goes with it.
	dieCh := stream.GetDieCh()
	tornDown := make(chan struct{})
	defer close(tornDown)
	go func() {
		select {
		case <-dieCh:
			reasons.record(directionResult{err: io.ErrClosedPipe}, false)
			_ = client.Close()
		case <-tornDown:
		}
	}()

	// Whichever direction ends first arms the grace: the no-progress window
	// to let the other side finish — a half-finished pairing claim keeps its
	// response only that long — after which the leg is torn down.
	var pending chan directionResult
	select {
	case r := <-c2sDone:
		pending = s2cDone
		reasons.record(r, r.err == nil)
	case r := <-s2cDone:
		pending = c2sDone
		reasons.record(r, false)
	}
	timer := time.NewTimer(noProgress)
	defer timer.Stop()
	select {
	case r := <-pending:
		reasons.record(r, false)
	case <-timer.C:
		// The peer never finished; tear the leg down.
		_ = stream.Close()
		_ = client.Close()
		reasons.record(<-pending, false)
	}
}

// directionResult is one direction's end.
type directionResult struct {
	err error
}

// reasons classifies the leg's close reason for the metrics from whichever
// direction failed. Both copy goroutines record into it, so it locks.
type reasons struct {
	mu      sync.Mutex
	timeout bool
	server  bool
	client  bool
}

// record notes one direction's end. endedByPeer marks a client-side
// direction that finished cleanly, which makes the leg's own end the
// client's doing.
func (r *reasons) record(result directionResult, endedByPeer bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if result.err == nil {
		if endedByPeer {
			r.client = true
		}
		return
	}
	if isTimeout(result.err) {
		r.timeout = true
		return
	}
	if isRemoteClosed(result.err) {
		r.server = true
	}
}

// markTimeout records a write that outlived the no-progress window. The
// deadline is the relay's own observation of the stall, and it dominates the
// transport's wording: a write deadline can race the transport's own
// teardown and surface as a closed pipe instead of a timeout.
func (r *reasons) markTimeout() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.timeout = true
}

func (r *reasons) name() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.timeout:
		return "timeout"
	case r.client:
		return "client"
	case r.server:
		return "server"
	default:
		return "error"
	}
}

// pipeDirection copies src into dst in bounded chunks. It keeps every write
// inside the no-progress window: a stalled peer closes the leg. When
// halfClose is set (the client side), the destination's write side is closed
// on a clean source end so the server sees an end of stream.
func pipeDirection(dst io.Writer, src io.Reader, s *Service, direction string, noProgress time.Duration, halfClose bool, r *reasons) directionResult {
	buf := make([]byte, copyChunk)
	for {
		n, readErr := src.Read(buf)
		if n > 0 {
			var noProgressAt time.Time
			if deadline, ok := dst.(writeDeadliner); ok {
				noProgressAt = time.Now().Add(noProgress)
				_ = deadline.SetWriteDeadline(noProgressAt)
			}
			written, err := dst.Write(buf[:n])
			s.metrics.observeBytes(direction, written)
			if err != nil {
				// A write that outlived the window is a no-progress close
				// even when the transport worded the stall as a closed
				// pipe: the deadline is the relay's own clock.
				if !noProgressAt.IsZero() && !time.Now().Before(noProgressAt) {
					r.markTimeout()
				}
				r.record(directionResult{err: err}, false)
				return directionResult{err: err}
			}
		}
		if readErr != nil {
			if cleanEnd(readErr) {
				if halfClose {
					if closer, ok := dst.(writeHalfCloser); ok {
						_ = closer.CloseWrite()
					}
				}
				return directionResult{}
			}
			r.record(directionResult{err: readErr}, false)
			return directionResult{err: readErr}
		}
	}
}

// cleanEnd reports a source that finished its side: EOF, or the WebSocket
// close frame the client leg uses instead of a half-close.
func cleanEnd(err error) bool {
	if errors.Is(err, io.EOF) {
		return true
	}
	var closeErr websocket.CloseError
	return errors.As(err, &closeErr)
}

// isTimeout reports a write or read that outlived the no-progress window.
func isTimeout(err error) bool {
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	return errors.Is(err, os.ErrDeadlineExceeded)
}

// isRemoteClosed reports a stream the server's side ended.
func isRemoteClosed(err error) bool {
	return errors.Is(err, smux.ErrConsumed) ||
		errors.Is(err, smux.ErrGoAway) ||
		errors.Is(err, smux.ErrInvalidProtocol) ||
		errors.Is(err, io.ErrClosedPipe) ||
		errors.Is(err, net.ErrClosed)
}
