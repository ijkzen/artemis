package pty

import (
	"bufio"
	"crypto/sha1" // #nosec G505 -- RFC 6455 requires SHA-1 for the accept key.
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/ijkzen/artemis/internal/apierr"
)

// PTY WebSocket close codes from the protocol decision.
const (
	closeNormal   = 1000
	closeShutdown = 1012
	closeNotFound = 4404
)

// wsGUID is the fixed RFC 6455 accept-key suffix.
const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

// WebSocket opcodes.
const (
	opContinuation byte = 0x0
	opText         byte = 0x1
	opBinary       byte = 0x2
	opClose        byte = 0x8
	opPing         byte = 0x9
	opPong         byte = 0xA
)

var (
	errWSProtocol = errors.New("pty: websocket protocol error")
	errWSTooLarge = errors.New("pty: websocket message too large")
)

// AttachHandler returns the unauthenticated WebSocket route. The single-use
// ticket in the query string is the credential; the bearer token middleware
// does not run for this path.
func (m *Manager) AttachHandler() http.Handler {
	return http.HandlerFunc(m.serveAttach)
}

// serveAttach redeems the ticket, upgrades, replays the ring plus one cursor
// frame, then relays live output and input until either side closes.
func (m *Manager) serveAttach(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		apierr.Write(w, apierr.New(http.StatusMethodNotAllowed, apierr.TypeInvalidRequest,
			"method_not_allowed", "the PTY attach route accepts GET"))
		return
	}
	if r.Header.Get("Origin") != "" {
		apierr.Write(w, apierr.New(http.StatusForbidden, apierr.TypeForbidden,
			"forbidden_origin", "requests with an Origin header are not accepted"))
		return
	}
	id, ok := m.redeem(r.URL.Query().Get("token"))
	if !ok {
		apierr.Write(w, apierr.New(http.StatusUnauthorized, apierr.TypeAuthenticationRequired,
			"invalid_attach_token", "the attach token is invalid, expired, or already used"))
		return
	}
	conn, err := upgrade(w, r)
	if err != nil {
		return
	}
	defer conn.Close()

	s := m.terminalByID(id)
	if s == nil {
		_ = conn.writeClose(closeNotFound, "pty not found")
		return
	}
	sub, replay, exited, code := s.subscribe()
	if sub != nil {
		defer s.unsubscribe(sub)
	}
	if err := writeReplay(conn, replay); err != nil {
		return
	}
	if exited {
		_ = conn.writeClose(code, "")
		return
	}

	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		for {
			opcode, payload, err := conn.readMessage(maxInputMessage)
			if err != nil {
				return
			}
			if opcode == opClose {
				return
			}
			if len(payload) == 0 {
				continue
			}
			if err := s.write(payload); err != nil {
				return
			}
		}
	}()

	var carry []byte
	for {
		select {
		case chunk := <-sub.chunks:
			carry = writeLive(conn, carry, chunk)
		case <-sub.closed:
			// The close wins the race only after the queue is drained: a
			// select could pick the closed case while the terminal's last
			// output still sits buffered, and the attach would lose the
			// tail of the transcript. The pump has stopped by the time
			// closed fires, so the queue only ever shrinks here.
			for {
				select {
				case chunk := <-sub.chunks:
					carry = writeLive(conn, carry, chunk)
				default:
					writeCarry(conn, carry)
					_ = conn.writeClose(sub.code, "")
					return
				}
			}
		case <-readDone:
			writeCarry(conn, carry)
			_ = conn.writeClose(closeNormal, "")
			return
		}
	}
}

// writeReplay sends the ring in at most 64 KiB text frames aligned to rune
// boundaries, then exactly one cursor frame whose payload is a single NUL.
func writeReplay(conn *wsConn, replay []byte) error {
	for len(replay) > 0 {
		n := min(replayChunk, len(replay))
		for n > 1 && n < len(replay) && !utf8.RuneStart(replay[n]) {
			n--
		}
		text := strings.ToValidUTF8(string(replay[:n]), "\uFFFD")
		if err := conn.writeFrame(opText, []byte(text)); err != nil {
			return err
		}
		replay = replay[n:]
	}
	return conn.writeFrame(opText, []byte{0})
}

// writeLive sends one live chunk, holding back an incomplete trailing rune so
// a multi-byte character split across reads is never replaced. It returns the
// carry.
func writeLive(conn *wsConn, carry, chunk []byte) []byte {
	data := make([]byte, 0, len(carry)+len(chunk))
	data = append(data, carry...)
	data = append(data, chunk...)
	cut := len(data)
	for i := 1; i <= utf8.UTFMax && i <= len(data); i++ {
		start := len(data) - i
		if utf8.RuneStart(data[start]) {
			if !utf8.FullRune(data[start:]) {
				cut = start
			}
			break
		}
	}
	if cut > 0 {
		text := strings.ToValidUTF8(string(data[:cut]), "\uFFFD")
		_ = conn.writeFrame(opText, []byte(text))
	}
	return append([]byte(nil), data[cut:]...)
}

// writeCarry flushes the final incomplete rune, replaced.
func writeCarry(conn *wsConn, carry []byte) {
	if len(carry) == 0 {
		return
	}
	_ = conn.writeFrame(opText, []byte("\uFFFD"))
}

// wsConn is one hijacked WebSocket connection.
type wsConn struct {
	conn   net.Conn
	reader *bufio.Reader
	writer *bufio.Writer
	mu     sync.Mutex
}

// Close releases the underlying connection.
func (c *wsConn) Close() { _ = c.conn.Close() }

// upgrade performs the RFC 6455 handshake on a hijacked HTTP connection.
func upgrade(w http.ResponseWriter, r *http.Request) (*wsConn, error) {
	if !headerHasToken(r.Header, "Connection", "upgrade") {
		apierr.Write(w, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"upgrade_required", "the request is not a WebSocket upgrade"))
		return nil, errWSProtocol
	}
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		apierr.Write(w, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"upgrade_required", "the request is not a WebSocket upgrade"))
		return nil, errWSProtocol
	}
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	decoded, keyErr := base64.StdEncoding.DecodeString(key)
	if keyErr != nil || len(decoded) != 16 || r.Header.Get("Sec-WebSocket-Version") != "13" {
		apierr.Write(w, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_websocket", "the WebSocket handshake is invalid"))
		return nil, errWSProtocol
	}
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		apierr.Write(w, apierr.Internal())
		return nil, errors.New("pty: hijacking is unavailable")
	}
	conn, rw, err := hijacker.Hijack()
	if err != nil {
		return nil, fmt.Errorf("pty: hijack: %w", err)
	}
	digest := sha1.Sum([]byte(key + wsGUID)) // #nosec G401 -- required by RFC 6455.
	accept := base64.StdEncoding.EncodeToString(digest[:])
	_, err = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + accept + "\r\n\r\n")
	if err == nil {
		err = rw.Flush()
	}
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("pty: websocket handshake: %w", err)
	}
	return &wsConn{conn: conn, reader: rw.Reader, writer: rw.Writer}, nil
}

// headerHasToken reports whether a comma-separated header names token.
func headerHasToken(header http.Header, name, token string) bool {
	for _, value := range header.Values(name) {
		for _, part := range strings.Split(value, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}

// readMessage reads one complete data message, answering control frames. A
// client close is returned as opClose with its payload.
func (c *wsConn) readMessage(max int) (byte, []byte, error) {
	var (
		messageOp byte
		data      []byte
	)
	for {
		opcode, fin, payload, err := c.readFrame(max)
		if err != nil {
			return 0, nil, err
		}
		switch opcode {
		case opClose, opPing, opPong:
			if len(payload) > 125 || !fin {
				return 0, nil, errWSProtocol
			}
			switch opcode {
			case opClose:
				return opClose, payload, nil
			case opPing:
				if err := c.writeFrame(opPong, payload); err != nil {
					return 0, nil, err
				}
			}
			continue
		case opText, opBinary:
			if messageOp != 0 {
				return 0, nil, errWSProtocol
			}
			messageOp = opcode
			data = payload
		case opContinuation:
			if messageOp == 0 {
				return 0, nil, errWSProtocol
			}
			data = append(data, payload...)
		default:
			return 0, nil, errWSProtocol
		}
		if len(data) > max {
			return 0, nil, errWSTooLarge
		}
		if fin {
			return messageOp, data, nil
		}
	}
}

// readFrame reads one masked client frame.
func (c *wsConn) readFrame(max int) (opcode byte, fin bool, payload []byte, err error) {
	var header [2]byte
	if _, err = io.ReadFull(c.reader, header[:]); err != nil {
		return 0, false, nil, err
	}
	fin = header[0]&0x80 != 0
	if header[0]&0x70 != 0 {
		return 0, false, nil, errWSProtocol
	}
	opcode = header[0] & 0x0f
	masked := header[1]&0x80 != 0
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
	if length < 0 || length > int64(max) {
		return 0, false, nil, errWSTooLarge
	}
	if !masked {
		return 0, false, nil, errWSProtocol
	}
	var mask [4]byte
	if _, err = io.ReadFull(c.reader, mask[:]); err != nil {
		return 0, false, nil, err
	}
	payload = make([]byte, length)
	if _, err = io.ReadFull(c.reader, payload); err != nil {
		return 0, false, nil, err
	}
	for i := range payload {
		payload[i] ^= mask[i%4]
	}
	return opcode, fin, payload, nil
}

// writeFrame writes one unmasked server frame.
func (c *wsConn) writeFrame(opcode byte, payload []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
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
	if _, err := c.writer.Write(header[:n]); err != nil {
		return err
	}
	if _, err := c.writer.Write(payload); err != nil {
		return err
	}
	return c.writer.Flush()
}

// writeClose sends a close frame with the given code and reason.
func (c *wsConn) writeClose(code int, reason string) error {
	payload := make([]byte, 2, 2+len(reason))
	binary.BigEndian.PutUint16(payload, uint16(code))
	payload = append(payload, reason...)
	return c.writeFrame(opClose, payload)
}
