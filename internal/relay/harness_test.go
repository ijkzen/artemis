package relay

import (
	"context"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/coder/websocket"
	relayproto "github.com/ijkzen/artemis/protocol/relay"
)

// insecureWSClient dials the test TLS listener without verifying the
// self-signed certificate.
var insecureWSClient = &http.Client{
	Transport: &http.Transport{
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: true,
			MinVersion:         tls.VersionTLS13,
			NextProtos:         []string{"http/1.1"},
		},
	},
}

// wsConn wraps the harness side of one relay WebSocket.
type wsConn struct {
	conn *websocket.Conn
}

// dial performs the WebSocket handshake against the test server.
func dial(ctx context.Context, url string, opts *websocket.DialOptions) (*wsConn, *http.Response, error) {
	conn, resp, err := websocket.Dial(ctx, url, opts)
	if err != nil {
		return nil, resp, err
	}
	return &wsConn{conn: conn}, resp, nil
}

// dialOptions is the harness dial option type.
type dialOptions = websocket.DialOptions

func (w *wsConn) writeText(ctx context.Context, body string) error {
	writeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return w.conn.Write(writeCtx, websocket.MessageText, []byte(body))
}

// writeBinary writes one binary frame: one client-leg data chunk.
func (w *wsConn) writeBinary(ctx context.Context, data []byte) error {
	writeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return w.conn.Write(writeCtx, websocket.MessageBinary, data)
}

func (w *wsConn) readText(deadline time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), deadline)
	defer cancel()
	kind, data, err := w.conn.Read(ctx)
	if err != nil {
		return "", err
	}
	if kind != websocket.MessageText {
		return "", errors.New("harness: expected a text frame")
	}
	return string(data), nil
}

func (w *wsConn) close() {
	_ = w.conn.Close(websocket.StatusNormalClosure, "")
}

// awaitClose reads until the peer closes and reports its close code.
func (w *wsConn) awaitClose(deadline time.Duration) (int, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), deadline)
	defer cancel()
	for {
		_, _, err := w.conn.Read(ctx)
		if err == nil {
			continue
		}
		var closeErr websocket.CloseError
		if errors.As(err, &closeErr) {
			return int(closeErr.Code), closeErr.Reason, nil
		}
		return 0, "", err
	}
}

func hexEncode(raw [32]byte) string {
	return hex.EncodeToString(raw[:])
}

func mustEncode(message any) []byte {
	raw, err := relayproto.Encode(message)
	if err != nil {
		panic(err)
	}
	return raw
}

// errorText renders a refused dial's body for diagnostics and assertions.
func errorText(resp *http.Response, err error) string {
	if resp == nil || resp.Body == nil {
		return err.Error()
	}
	body, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return err.Error()
	}
	return string(body)
}

// waitStreamsIdle polls the live stream counter — the value the
// relay_active_streams metric reports — until it reaches want. A leg's
// reservation is released asynchronously by the copy loop's defer, so a test
// that closes a leg and then dials again must wait for this sync point.
func waitStreamsIdle(t *testing.T, service *Service, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, _, streams, _ := service.liveGauges()
		if streams == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the relay's stream count never reached %d: %d still active", want, streams)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// waitPending polls the live pending counter — the value the
// relay_pending_connects metric reports — until it reaches want.
func waitPending(t *testing.T, service *Service, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, _, _, pending := service.liveGauges()
		if pending == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the relay's pending count never reached %d", want)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// assertConnectRefused checks a refused dial's status and Error envelope code.
func assertConnectRefused(t *testing.T, resp *http.Response, err error, status int, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected refusal, got an upgrade")
	}
	if resp == nil {
		t.Fatalf("refusal carries no response: %v", err)
	}
	if resp.StatusCode != status {
		t.Fatalf("refusal status %d, want %d: %s", resp.StatusCode, status, errorText(resp, err))
	}
	if code == "" {
		return
	}
	body := errorText(resp, err)
	message, decodeErr := relayproto.DecodeError([]byte(body))
	if decodeErr != nil {
		t.Fatalf("refusal body is not an Error envelope: %q (%v)", body, decodeErr)
	}
	if message.Code != code {
		t.Fatalf("refusal code %q, want %q", message.Code, code)
	}
}
