package serverrelay

import (
	"net"
	"strings"
	"testing"
	"time"

	"github.com/xtaci/smux"
)

// tcpPair returns two connected local TCP sockets.
func tcpPair(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = ln.Close() }()
	type res struct {
		c net.Conn
		e error
	}
	ch := make(chan res, 1)
	go func() {
		c, e := ln.Accept()
		ch <- res{c, e}
	}()
	c1, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	r := <-ch
	if r.e != nil {
		t.Fatalf("accept: %v", r.e)
	}
	t.Cleanup(func() {
		_ = c1.Close()
		_ = r.c.Close()
	})
	return c1, r.c
}

func testSmuxPipe(t *testing.T) (*smux.Stream, *smux.Stream) {
	t.Helper()
	s1, s2 := tcpPair(t)
	cfg := smux.DefaultConfig()
	cfg.Version = 2
	peerSess, err := smux.Client(s1, cfg)
	if err != nil {
		t.Fatalf("smux client: %v", err)
	}
	legSess, err := smux.Server(s2, cfg)
	if err != nil {
		t.Fatalf("smux server: %v", err)
	}
	t.Cleanup(func() {
		_ = peerSess.Close()
		_ = legSess.Close()
	})
	peerStream, err := peerSess.OpenStream()
	if err != nil {
		t.Fatalf("open stream: %v", err)
	}
	legStream, err := legSess.AcceptStream()
	if err != nil {
		t.Fatalf("accept stream: %v", err)
	}
	return peerStream, legStream
}

// Reproduction of the SSE-over-relay pipe failure: the server sends a first
// keep-alive inside the grace window and subsequent keep-alives after it,
// while neither direction has closed. By pipeStream's contract ("until both
// directions finish, one side errors, or the stream is torn down"), all
// keep-alives must arrive and the pipe must not die on an elapsed clock since
// pipe birth.
func TestPipeStreamKeepsActiveStreamAlivePastGrace(t *testing.T) {
	const grace = 300 * time.Millisecond
	peerStream, legStream := testSmuxPipe(t)
	defer func() { _ = peerStream.Close() }()

	localClient, localServer := tcpPair(t)
	pipeDone := make(chan struct{})
	go func() {
		defer close(pipeDone)
		pipeStreamWithGrace(legStream, localServer, grace)
	}()

	payloads := []string{"keep-alive-one\n", "keep-alive-two\n", "keep-alive-three\n"}
	want := strings.Join(payloads, "")
	delays := []time.Duration{0, 400 * time.Millisecond, 250 * time.Millisecond}
	writeErr := make(chan error, 1)
	go func() {
		for i, p := range payloads {
			time.Sleep(delays[i])
			if _, err := localClient.Write([]byte(p)); err != nil {
				writeErr <- err
				return
			}
		}
		writeErr <- nil
	}()

	// Single reader loop on peerStream until all expected bytes arrive or
	// the stream closes/errors out (the bug closes it early).
	collected := make([]byte, 0, len(want))
	buf := make([]byte, 256)
	for len(collected) < len(want) {
		_ = peerStream.SetReadDeadline(time.Now().Add(2 * time.Second))
		n, err := peerStream.Read(buf)
		collected = append(collected, buf[:n]...)
		if err != nil {
			break
		}
	}

	// Finish the server->client direction cleanly now that payload writes
	// are done; the pipe must tear down cleanly within one grace window.
	_ = localClient.Close()
	select {
	case <-pipeDone:
	case <-time.After(2 * time.Second):
		t.Fatal("pipe did not tear down after clean end of server writes")
	}

	if werr := <-writeErr; werr != nil {
		t.Fatalf("writer failed because active pipe was closed early: %v", werr)
	}
	if string(collected) != want {
		t.Fatalf("peer received %q, want %q — active pipe dropped frames before both directions finished", string(collected), want)
	}
}

// The no-progress grace still applies AFTER one direction has ended: when a
// peer half-closes and the other side never finishes, the pipe reaps the
// lingering connection within the grace window rather than leaking it.
func TestPipeStreamHalfCloseGraceReapsStalledPeer(t *testing.T) {
	const grace = 200 * time.Millisecond
	peerStream, legStream := testSmuxPipe(t)
	defer func() { _ = peerStream.Close() }()

	localClient, localServer := tcpPair(t)
	pipeDone := make(chan struct{})
	go func() {
		defer close(pipeDone)
		pipeStreamWithGrace(legStream, localServer, grace)
	}()

	// localClient half-closes its write side: one copy direction sees clean
	// EOF and signals half-close. The other direction never produces another
	// byte, so without the post-half-close grace the pipe would hang forever.
	if cw, ok := localClient.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	} else {
		t.Fatal("local TCP conn lacks CloseWrite")
	}

	select {
	case <-pipeDone:
	case <-time.After(2 * time.Second):
		t.Fatal("pipe did not tear down a stalled remaining direction within grace after half-close")
	}
}
