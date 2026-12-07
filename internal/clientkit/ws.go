package clientkit

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1" // #nosec G505 -- RFC 6455 requires SHA-1 for the accept key.
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// A minimal RFC 6455 WebSocket client for the routes that upgrade past
// HTTP: the PTY attach. Text frames carry the terminal bytes both ways;
// client frames are masked, server frames are not. Control frames are
// answered: a ping gets its pong, a close is echoed.

// wsGUID is the fixed RFC 6455 accept-key suffix.
const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

// WebSocket opcodes.
const (
	wsOpContinuation byte = 0x0
	wsOpText         byte = 0x1
	wsOpBinary       byte = 0x2
	wsOpClose        byte = 0x8
	wsOpPing         byte = 0x9
	wsOpPong         byte = 0xA
)

// wsMaxMessage bounds one inbound message: the replay's largest chunk is
// 64 KiB and live output frames are 32 KiB, with slack for the unexpected.
const wsMaxMessage = 2 << 20

// wsDialer dials the socket a WebSocket upgrade runs over.
type wsDialer func(ctx context.Context) (net.Conn, error)

// transportDialer exposes the injected transport's own dial path, so an
// in-process or relay link carries the upgrade the way it carries HTTP.
func transportDialer(transport http.RoundTripper) (wsDialer, bool) {
	if tr, ok := transport.(interface {
		DialContext(ctx context.Context, network, addr string) (net.Conn, error)
	}); ok {
		return func(ctx context.Context) (net.Conn, error) {
			return tr.DialContext(ctx, "tcp", "artemis.invalid:443")
		}, true
	}
	return nil, false
}

// directDialer dials the endpoint's host over TCP with the pinned TLS
// configuration: the same trust the connection's HTTP client applies.
func directDialer(base string, pin [32]byte) (wsDialer, error) {
	parsed, err := url.Parse(base)
	if err != nil {
		return nil, fmt.Errorf("clientkit: parse endpoint for the attach dial: %w", err)
	}
	host := parsed.Hostname()
	port := parsed.Port()
	if port == "" {
		port = "443"
	}
	if host == "" {
		return nil, errors.New("clientkit: endpoint has no host for the attach dial")
	}
	dialer := &tls.Dialer{Config: PinnedTLSConfig(pin)}
	address := net.JoinHostPort(host, port)
	return func(ctx context.Context) (net.Conn, error) {
		return dialer.DialContext(ctx, "tcp", address)
	}, nil
}

// dialWebSocket performs the upgrade handshake over one dialed connection
// and returns the framed client. The request carries no Origin header: the
// server refuses one, and a native client is not a browser.
func dialWebSocket(ctx context.Context, dial wsDialer, host, wsPath string) (*wsClient, error) {
	conn, err := dial(ctx)
	if err != nil {
		return nil, fmt.Errorf("clientkit: dial the attach socket: %w", err)
	}
	deadline := time.Now().Add(30 * time.Second)
	_ = conn.SetDeadline(deadline)

	keyBytes := make([]byte, 16)
	if _, err := rand.Read(keyBytes); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("clientkit: mint the websocket key: %w", err)
	}
	key := base64.StdEncoding.EncodeToString(keyBytes)
	request := "GET " + wsPath + " HTTP/1.1\r\n" +
		"Host: " + host + "\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Key: " + key + "\r\n" +
		"Sec-WebSocket-Version: 13\r\n\r\n"
	if _, err := conn.Write([]byte(request)); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("clientkit: send the websocket upgrade: %w", err)
	}
	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, nil)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("clientkit: read the websocket upgrade: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusSwitchingProtocols {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		_ = conn.Close()
		return nil, fmt.Errorf("clientkit: the attach upgrade answered %d: %s", response.StatusCode, strings.TrimSpace(string(body)))
	}
	if response.Header.Get("Sec-WebSocket-Accept") != acceptKey(key) {
		_ = conn.Close()
		return nil, errors.New("clientkit: the attach upgrade's accept key does not match")
	}
	_ = conn.SetDeadline(time.Time{})
	return &wsClient{conn: conn, reader: reader}, nil
}

// acceptKey is the RFC 6455 accept header for a client key.
func acceptKey(key string) string {
	digest := sha1.Sum([]byte(key + wsGUID)) // #nosec G401 -- required by RFC 6455.
	return base64.StdEncoding.EncodeToString(digest[:])
}

// wsClient is one framed WebSocket connection.
type wsClient struct {
	conn   net.Conn
	reader *bufio.Reader

	// mu guards writes and the close state.
	mu        sync.Mutex
	closeOnce sync.Once
	closeCode atomic.Int32
	leftover  []byte
	dead      bool
}

// Read returns the next data message's payload, answering control frames on
// the way. A peer close ends reads with io.EOF and its code in CloseCode.
// Fewer bytes than the caller asked for are buffered for the next Read.
func (c *wsClient) Read(p []byte) (int, error) {
	for len(c.leftover) == 0 {
		message, err := c.readMessage()
		if err != nil {
			return 0, err
		}
		c.leftover = message
	}
	n := copy(p, c.leftover)
	c.leftover = c.leftover[n:]
	return n, nil
}

// readMessage reads one complete data message, handling control frames.
func (c *wsClient) readMessage() ([]byte, error) {
	var (
		messageOp byte
		data      []byte
	)
	for {
		opcode, fin, payload, err := c.readFrame()
		if err != nil {
			return nil, err
		}
		switch opcode {
		case wsOpClose:
			c.rememberClose(payload)
			c.writeControl(wsOpClose, nil)
			return nil, io.EOF
		case wsOpPing:
			c.writeControl(wsOpPong, payload)
		case wsOpPong:
			// Liveness only.
		case wsOpText, wsOpBinary:
			if messageOp != 0 {
				return nil, errors.New("clientkit: interleaved websocket messages")
			}
			messageOp = opcode
			data = payload
		case wsOpContinuation:
			if messageOp == 0 {
				return nil, errors.New("clientkit: stray websocket continuation")
			}
			data = append(data, payload...)
		default:
			return nil, fmt.Errorf("clientkit: unknown websocket opcode %d", opcode)
		}
		if len(data) > wsMaxMessage {
			return nil, errors.New("clientkit: websocket message too large")
		}
		if fin {
			return data, nil
		}
	}
}

// rememberClose records the peer's close code.
func (c *wsClient) rememberClose(payload []byte) {
	code := int32(1000)
	if len(payload) >= 2 {
		code = int32(binary.BigEndian.Uint16(payload[:2]))
	}
	c.closeCode.CompareAndSwap(0, code)
	c.mu.Lock()
	c.dead = true
	c.mu.Unlock()
}

// readFrame reads one server frame: unmasked, possibly fragmented.
func (c *wsClient) readFrame() (opcode byte, fin bool, payload []byte, err error) {
	var header [2]byte
	if _, err = io.ReadFull(c.reader, header[:]); err != nil {
		return 0, false, nil, err
	}
	fin = header[0]&0x80 != 0
	if header[0]&0x70 != 0 {
		return 0, false, nil, errors.New("clientkit: reserved websocket bits set")
	}
	opcode = header[0] & 0x0f
	masked := header[1]&0x80 != 0
	if masked {
		return 0, false, nil, errors.New("clientkit: the server sent a masked frame")
	}
	length := int64(header[1] & 0x7f)
	switch length {
	case 126:
		var extended [2]byte
		if _, err = io.ReadFull(c.reader, extended[:]); err != nil {
			return 0, false, nil, err
		}
		length = int64(binary.BigEndian.Uint16(extended[:]))
	case 127:
		var extended [8]byte
		if _, err = io.ReadFull(c.reader, extended[:]); err != nil {
			return 0, false, nil, err
		}
		length = int64(binary.BigEndian.Uint64(extended[:]))
	}
	if length < 0 || length > wsMaxMessage {
		return 0, false, nil, errors.New("clientkit: websocket frame too large")
	}
	payload = make([]byte, length)
	if _, err = io.ReadFull(c.reader, payload); err != nil {
		return 0, false, nil, err
	}
	return opcode, fin, payload, nil
}

// Write sends one text frame with the payload, masked as clients must.
func (c *wsClient) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dead {
		return 0, errors.New("clientkit: the websocket is closed")
	}
	if err := c.writeFrameLocked(wsOpText, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Close sends a normal close and closes the socket.
func (c *wsClient) Close() error {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		already := c.dead
		c.dead = true
		c.mu.Unlock()
		if !already {
			c.writeControl(wsOpClose, nil)
		}
		_ = c.conn.Close()
	})
	return nil
}

// CloseCode is the peer's close code, 1000 when none arrived.
func (c *wsClient) CloseCode() int {
	if code := c.closeCode.Load(); code != 0 {
		return int(code)
	}
	return 1000
}

// writeControl writes one control frame outside the data lock.
func (c *wsClient) writeControl(opcode byte, payload []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dead {
		return
	}
	_ = c.writeFrameLocked(opcode, payload)
}

// writeFrameLocked writes one masked frame; the caller holds mu. The
// client frame is a header, a 4-byte mask, and the masked payload.
func (c *wsClient) writeFrameLocked(opcode byte, payload []byte) error {
	var header [10]byte
	header[0] = 0x80 | opcode | 0x80 // FIN and the client mask bit.
	var n int
	switch length := len(payload); {
	case length < 126:
		header[1] = byte(length) | 0x80
		n = 2
	case length <= 65535:
		header[1] = 126 | 0x80
		binary.BigEndian.PutUint16(header[2:4], uint16(length))
		n = 4
	default:
		header[1] = 127 | 0x80
		binary.BigEndian.PutUint64(header[2:10], uint64(length))
		n = 10
	}
	mask := header[n : n+4]
	if _, err := rand.Read(mask); err != nil {
		return fmt.Errorf("clientkit: mint the websocket mask: %w", err)
	}
	if _, err := c.conn.Write(header[:n+4]); err != nil {
		return err
	}
	masked := make([]byte, len(payload))
	for i, b := range payload {
		masked[i] = b ^ mask[i%4]
	}
	if _, err := c.conn.Write(masked); err != nil {
		return err
	}
	return nil
}
