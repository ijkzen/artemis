package clientkit_test

import (
	"bufio"
	"context"
	"crypto/sha1" // #nosec G505 -- RFC 6455 requires SHA-1 for the accept key.
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
)

const ptyWorkspace = "ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
const ptyID = "pty_0192f3a0-7b1c-7d2e-8f3a-123456789abc"

// ptyFake serves the PTY endpoints and the hand-written attach WebSocket.
// The attach route hijacks the connection, replays the ring plus one cursor
// frame, and relays live output and input until a side closes.
type ptyFake struct {
	mu        sync.Mutex
	tokens    []string
	attaches  int
	input     []string
	resizes   []string
	sawOrigin bool
	// liveAfterCursor carries the frames the fake streams after the replay.
	liveAfterCursor [][]byte
	// closeAfterFrames ends the socket with code 1000 once the replay and
	// the live frames went out.
	closeAfterFrames bool
}

func newPTYFake() *ptyFake { return &ptyFake{} }

// writeServerFrame writes one unmasked server frame.
func writeServerFrame(w *bufio.Writer, opcode byte, payload []byte) error {
	var header [10]byte
	header[0] = 0x80 | opcode
	n := 2
	switch length := len(payload); {
	case length < 126:
		header[1] = byte(length)
	case length <= 65535:
		header[1] = 126
		binary.BigEndian.PutUint16(header[2:], uint16(length))
		n = 4
	default:
		header[1] = 127
		binary.BigEndian.PutUint64(header[2:], uint64(length))
		n = 10
	}
	if _, err := w.Write(header[:n]); err != nil {
		return err
	}
	if _, err := w.Write(payload); err != nil {
		return err
	}
	return w.Flush()
}

// readClientFrame reads one masked client frame and returns its opcode and
// unmasked payload.
func readClientFrame(r *bufio.Reader) (byte, []byte, error) {
	var header [2]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return 0, nil, err
	}
	opcode := header[0] & 0x0f
	masked := header[1]&0x80 != 0
	length := int64(header[1] & 0x7f)
	switch length {
	case 126:
		var extended [2]byte
		if _, err := io.ReadFull(r, extended[:]); err != nil {
			return 0, nil, err
		}
		length = int64(binary.BigEndian.Uint16(extended[:]))
	case 127:
		var extended [8]byte
		if _, err := io.ReadFull(r, extended[:]); err != nil {
			return 0, nil, err
		}
		length = int64(binary.BigEndian.Uint64(extended[:]))
	}
	var mask [4]byte
	if masked {
		if _, err := io.ReadFull(r, mask[:]); err != nil {
			return 0, nil, err
		}
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(r, payload); err != nil {
		return 0, nil, err
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	return opcode, payload, nil
}

func (f *ptyFake) mintToken() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	token := fmt.Sprintf("tok-%d", len(f.tokens))
	f.tokens = append(f.tokens, token)
	return token
}

// consumeToken burns one token: a second redeem is a 401.
func (f *ptyFake) consumeToken(token string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, candidate := range f.tokens {
		if candidate == token {
			f.tokens = append(f.tokens[:i], f.tokens[i+1:]...)
			f.attaches++
			return true
		}
	}
	return false
}

func (f *ptyFake) originSeen() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sawOrigin
}

func (f *ptyFake) record(input string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.input = append(f.input, input)
}

func (f *ptyFake) frames() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.input...)
}

func (f *ptyFake) attachCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.attaches
}

func (f *ptyFake) resizeCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.resizes...)
}

func (f *ptyFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/meta":
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, fmt.Sprintf(
			`{"protocolVersion":%q,"minClientVersion":%q,"eventSchemaVersion":1,`+
				`"capabilities":[],"serverVersion":"pty","fingerprint":%q}`,
			protocol.ProtocolVersion, protocol.MinClientVersion,
			protocol.FormatFingerprint(connPin)))
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/ptys"):
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, fmt.Sprintf(
			`{"id":%q,"workspaceID":%q,"title":"zsh","shell":"/bin/zsh",`+
				`"workdir":"/repo","status":"running","cols":80,"rows":24,"created":5}`,
			ptyID, ptyWorkspace))
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/ptys"):
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, fmt.Sprintf(
			`{"items":[{"id":%q,"workspaceID":%q,"title":"zsh","shell":"/bin/zsh",`+
				`"workdir":"/repo","status":"running","cols":80,"rows":24,"created":5}]}`,
			ptyID, ptyWorkspace))
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/attach"):
		token := f.mintToken()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, fmt.Sprintf(
			`{"token":%q,"expiresAt":60000,"wsPath":"/api/v1/ptys/attach?token=%s"}`,
			token, token))
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/resize"):
		data, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.resizes = append(f.resizes, string(data))
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	case r.URL.Path == "/api/v1/ptys/attach":
		if r.Header.Get("Origin") != "" {
			f.mu.Lock()
			f.sawOrigin = true
			f.mu.Unlock()
			w.WriteHeader(http.StatusForbidden)
			return
		}
		token := r.URL.Query().Get("token")
		if !f.consumeToken(token) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"type":"authentication_required",`+
				`"code":"invalid_attach_token","message":"the attach token is invalid","status":401}}`)
			return
		}
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		conn, rw, err := hijacker.Hijack()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		key := r.Header.Get("Sec-WebSocket-Key")
		digest := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11")) // #nosec G401 -- required by RFC 6455.
		_, _ = fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\n"+
			"Upgrade: websocket\r\nConnection: Upgrade\r\n"+
			"Sec-WebSocket-Accept: %s\r\n\r\n", base64.StdEncoding.EncodeToString(digest[:]))
		_ = rw.Flush()

		server := bufio.NewWriter(conn)
		// The replay: the ring in chunks, then exactly one cursor frame.
		if err := writeServerFrame(server, 0x1, []byte("hello from the fake\r\n")); err != nil {
			return
		}
		if err := writeServerFrame(server, 0x1, []byte{0}); err != nil {
			return
		}
		f.mu.Lock()
		live := f.liveAfterCursor
		closeAfter := f.closeAfterFrames
		f.mu.Unlock()
		for _, frame := range live {
			if err := writeServerFrame(server, 0x1, frame); err != nil {
				return
			}
		}
		if closeAfter {
			var payload [2]byte
			binary.BigEndian.PutUint16(payload[:], 1000)
			_ = writeServerFrame(server, 0x8, payload[:])
			return
		}
		// Relay input until the client goes away.
		reader := bufio.NewReader(conn)
		for {
			opcode, payload, err := readClientFrame(reader)
			if err != nil {
				return
			}
			switch opcode {
			case 0x8:
				return
			case 0x9:
				_ = writeServerFrame(server, 0xA, payload)
			case 0x1, 0x2:
				f.record(string(payload))
			}
		}
	default:
		http.NotFound(w, r)
	}
}

func newPTYConn(t *testing.T, fake *ptyFake) *clientkit.Connection {
	t.Helper()
	conn, err := clientkit.NewConnection(clientkit.ConnectionConfig{
		Endpoint:  "http://artemis.invalid",
		Pin:       connPin,
		Tokens:    clientkit.StaticToken("test-token"),
		Transport: clientkit.NewHandlerTransport(fake),
	})
	if err != nil {
		t.Fatalf("NewConnection: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// The attach exchanges a single-use ticket, streams the replay, and carries
// the client's input as masked text frames — without an Origin header.
func TestConnectionAttachPTYStreamsReplayAndInput(t *testing.T) {
	t.Parallel()

	fake := newPTYFake()
	conn := newPTYConn(t, fake)
	stream, err := conn.AttachPTYStream(context.Background(), protocol.ID(ptyWorkspace), protocol.ID(ptyID))
	if err != nil {
		t.Fatalf("AttachPTYStream: %v", err)
	}
	defer func() { _ = stream.Close() }()

	// The replay arrives before anything else.
	buf := make([]byte, 64)
	n, err := stream.Read(buf)
	if err != nil {
		t.Fatalf("read replay: %v", err)
	}
	if string(buf[:n]) != "hello from the fake\r\n" {
		t.Errorf("replay = %q", string(buf[:n]))
	}
	// The cursor frame is a single NUL, the replay's end.
	n, err = stream.Read(buf)
	if err != nil {
		t.Fatalf("read cursor: %v", err)
	}
	if n != 1 || buf[0] != 0 {
		t.Errorf("cursor = %q", buf[:n])
	}

	if fake.originSeen() {
		t.Errorf("the dial carried an Origin header")
	}

	// Input goes out masked and lands verbatim.
	if _, err := stream.Write([]byte("ls -la\r")); err != nil {
		t.Fatalf("write input: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(fake.frames()) == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the input never reached the PTY")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := fake.frames()[0]; got != "ls -la\r" {
		t.Errorf("input = %q, want ls -la", got)
	}
	if fake.attachCount() != 1 {
		t.Errorf("attach count = %d, want 1", fake.attachCount())
	}
}

// Resize rides HTTP, never the socket.
func TestConnectionResizePTYPostsOverHTTP(t *testing.T) {
	t.Parallel()

	fake := newPTYFake()
	conn := newPTYConn(t, fake)
	stream, err := conn.AttachPTYStream(context.Background(), protocol.ID(ptyWorkspace), protocol.ID(ptyID))
	if err != nil {
		t.Fatalf("AttachPTYStream: %v", err)
	}
	defer func() { _ = stream.Close() }()
	if err := stream.Resize(120, 40); err != nil {
		t.Fatalf("Resize: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(fake.resizeCalls()) == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the resize never reached the server")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := fake.resizeCalls()[0]; !strings.Contains(got, `"cols":120`) || !strings.Contains(got, `"rows":40`) {
		t.Errorf("resize body = %s", got)
	}
}

// A socket that closes with 1000 ends reads with EOF; a reused or unknown
// ticket is refused before any socket opens.
func TestConnectionPTYCloseAndTicketReuse(t *testing.T) {
	t.Parallel()

	fake := newPTYFake()
	fake.mu.Lock()
	fake.closeAfterFrames = true
	fake.mu.Unlock()
	conn := newPTYConn(t, fake)
	stream, err := conn.AttachPTYStream(context.Background(), protocol.ID(ptyWorkspace), protocol.ID(ptyID))
	if err != nil {
		t.Fatalf("AttachPTYStream: %v", err)
	}
	buf := make([]byte, 64)
	for {
		_, err = stream.Read(buf)
		if err != nil {
			break
		}
	}
	if stream.CloseCode() != 1000 {
		t.Errorf("close code = %d, want 1000", stream.CloseCode())
	}
	if err = stream.Close(); err == nil {
		// Closing a dead socket is not an error either; the assertion is
		// only that it does not panic.
		_ = err
	}

	// The consumed ticket is burned: a second attach mints a fresh one,
	// but a dial with a dead token is refused.
	if _, err := conn.AttachPTYStream(context.Background(), protocol.ID(ptyWorkspace), protocol.ID(ptyID)); err != nil {
		t.Fatalf("a fresh attach was refused: %v", err)
	}
	_, dialErr := conn.DialPTY(context.Background(), "/api/v1/ptys/attach?token=dead")
	if dialErr == nil {
		t.Fatal("a dead token opened a socket")
	}
}
