//go:build unix

package pty_test

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/pty"
)

// ws opcodes used by the test client.
const (
	wsText  byte = 0x1
	wsClose byte = 0x8
)

// shellPath returns bash when available, then sh.
func shellPath(t *testing.T) string {
	t.Helper()
	for _, name := range []string{"bash", "sh"} {
		path, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		if absolute, err := filepath.Abs(path); err == nil {
			return absolute
		}
	}
	t.Skip("no bash or sh available")
	return ""
}

// startPTY runs a one-shot command in a PTY.
func startPTY(t *testing.T, manager *pty.Manager, command string) *pty.Snapshot {
	t.Helper()
	snapshot, err := manager.Start(pty.StartRequest{
		WorkspaceID: "ws_1",
		ShellPath:   shellPath(t),
		ShellArgs:   []string{"-c", command},
		Workdir:     t.TempDir(),
		Env:         append(os.Environ(), "TERM=xterm-256color"),
		Cols:        80,
		Rows:        24,
	})
	if err != nil {
		t.Fatalf("Start(%q): %v", command, err)
	}
	return snapshot
}

// wsClient is a minimal RFC 6455 client for the test suite.
type wsClient struct {
	conn net.Conn
	read *bufio.Reader
}

// dialWS performs the handshake. A non-101 response is returned for the
// caller to assert; it is not a test failure.
func dialWS(t *testing.T, server *httptest.Server, path string) (*wsClient, *http.Response) {
	t.Helper()
	address := strings.TrimPrefix(server.URL, "http://")
	conn, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatalf("dial WS: %v", err)
	}
	key := "dGhlIHNhbXBsZSBub25jZQ=="
	request := fmt.Sprintf("GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\n"+
		"Connection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n",
		path, address, key)
	if _, err := io.WriteString(conn, request); err != nil {
		t.Fatalf("write handshake: %v", err)
	}
	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, &http.Request{Method: http.MethodGet})
	if err != nil {
		t.Fatalf("read handshake: %v", err)
	}
	if response.StatusCode != http.StatusSwitchingProtocols {
		_ = conn.Close()
		return nil, response
	}
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	return &wsClient{conn: conn, read: reader}, response
}

// close releases the socket.
func (c *wsClient) close() { _ = c.conn.Close() }

// readFrame reads one unmasked server frame.
func (c *wsClient) readFrame(t *testing.T) (byte, []byte) {
	t.Helper()
	var header [2]byte
	if _, err := io.ReadFull(c.read, header[:]); err != nil {
		t.Fatalf("read frame header: %v", err)
	}
	opcode := header[0] & 0x0f
	length := int64(header[1] & 0x7f)
	switch length {
	case 126:
		var extended [2]byte
		if _, err := io.ReadFull(c.read, extended[:]); err != nil {
			t.Fatalf("read extended length: %v", err)
		}
		length = int64(binary.BigEndian.Uint16(extended[:]))
	case 127:
		var extended [8]byte
		if _, err := io.ReadFull(c.read, extended[:]); err != nil {
			t.Fatalf("read long length: %v", err)
		}
		length = int64(binary.BigEndian.Uint64(extended[:]))
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(c.read, payload); err != nil {
		t.Fatalf("read frame payload: %v", err)
	}
	return opcode, payload
}

// writeFrame sends one masked client frame.
func (c *wsClient) writeFrame(t *testing.T, opcode byte, payload []byte) {
	t.Helper()
	if len(payload) > 125 {
		t.Fatalf("test client only sends short frames, got %d bytes", len(payload))
	}
	frame := []byte{0x80 | opcode, 0x80 | byte(len(payload)), 1, 2, 3, 4}
	for i, b := range payload {
		frame = append(frame, b^frame[2+i%4])
	}
	if _, err := c.conn.Write(frame); err != nil {
		t.Fatalf("write frame: %v", err)
	}
}

// readReplay reads frames through the cursor frame and returns the replayed
// text.
func (c *wsClient) readReplay(t *testing.T) string {
	t.Helper()
	var text strings.Builder
	for {
		opcode, payload := c.readFrame(t)
		switch opcode {
		case wsText:
			if len(payload) == 1 && payload[0] == 0 {
				return text.String()
			}
			text.Write(payload)
		case wsClose:
			t.Fatalf("socket closed before the cursor frame: code %d", closeCode(payload))
		}
	}
}

// readUntilClose drains frames until the server closes.
func (c *wsClient) readUntilClose(t *testing.T) int {
	t.Helper()
	for {
		opcode, payload := c.readFrame(t)
		if opcode == wsClose {
			return closeCode(payload)
		}
	}
}

// readUntilText drains frames until the accumulated text contains want.
func (c *wsClient) readUntilText(t *testing.T, seen *strings.Builder, want string) {
	t.Helper()
	for !strings.Contains(seen.String(), want) {
		opcode, payload := c.readFrame(t)
		if opcode == wsClose {
			t.Fatalf("socket closed before %q arrived: code %d, seen=%q", want, closeCode(payload), seen.String())
		}
		if opcode == wsText {
			seen.Write(payload)
		}
	}
}

// closeCode decodes a close frame payload.
func closeCode(payload []byte) int {
	if len(payload) < 2 {
		return 1000
	}
	return int(binary.BigEndian.Uint16(payload))
}

func TestPTYReplayCursorAndExitClose(t *testing.T) {
	t.Parallel()
	manager := pty.New(pty.Options{})
	t.Cleanup(func() { shutdown(t, manager) })
	snapshot := startPTY(t, manager, "printf 'hello\\n'; sleep 0.4")

	// Give the child time to write before attaching, so the replay carries
	// the output.
	time.Sleep(200 * time.Millisecond)
	attach, err := manager.Ticket("ws_1", snapshot.ID)
	if err != nil {
		t.Fatalf("Ticket: %v", err)
	}
	server := httptest.NewServer(manager.AttachHandler())
	defer server.Close()
	client, response := dialWS(t, server, attach.WSPath)
	if client == nil {
		t.Fatalf("handshake = %d, want 101", response.StatusCode)
	}
	defer client.close()
	if replay := client.readReplay(t); !strings.Contains(replay, "hello") {
		t.Fatalf("replay = %q, want hello", replay)
	}
	if code := client.readUntilClose(t); code != 1000 {
		t.Fatalf("exit close code = %d, want 1000", code)
	}
	exited := waitStatus(t, manager, snapshot.ID, pty.StatusExited)
	if exited.ExitCode == nil || *exited.ExitCode != 0 {
		t.Fatalf("exit code = %v, want 0", exited.ExitCode)
	}
}

func TestPTYTokenIsSingleUse(t *testing.T) {
	t.Parallel()
	manager := pty.New(pty.Options{})
	t.Cleanup(func() { shutdown(t, manager) })
	snapshot := startPTY(t, manager, "cat")
	attach, err := manager.Ticket("ws_1", snapshot.ID)
	if err != nil {
		t.Fatalf("Ticket: %v", err)
	}
	server := httptest.NewServer(manager.AttachHandler())
	defer server.Close()

	first, response := dialWS(t, server, attach.WSPath)
	if first == nil {
		t.Fatalf("first handshake = %d, want 101", response.StatusCode)
	}
	defer first.close()
	second, response := dialWS(t, server, attach.WSPath)
	if second != nil {
		second.close()
		t.Fatal("a reused attach token upgraded")
	}
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("reuse status = %d, want 401", response.StatusCode)
	}
	_ = response.Body.Close()
}

func TestPTYInputResizeDetachAndReattach(t *testing.T) {
	t.Parallel()
	manager := pty.New(pty.Options{})
	t.Cleanup(func() { shutdown(t, manager) })
	snapshot := startPTY(t, manager, "stty size; echo ready; while read line; do stty size; done")
	server := httptest.NewServer(manager.AttachHandler())
	defer server.Close()

	attach, err := manager.Ticket("ws_1", snapshot.ID)
	if err != nil {
		t.Fatalf("Ticket: %v", err)
	}
	client, response := dialWS(t, server, attach.WSPath)
	if client == nil {
		t.Fatalf("handshake = %d, want 101", response.StatusCode)
	}
	var seen strings.Builder
	seen.WriteString(client.readReplay(t))
	client.readUntilText(t, &seen, "ready")

	if err := manager.Resize("ws_1", snapshot.ID, 120, 40); err != nil {
		t.Fatalf("Resize: %v", err)
	}
	client.writeFrame(t, wsText, []byte("next\n"))
	client.readUntilText(t, &seen, "40 120")

	// A client close detaches; it must not kill the PTY.
	client.writeFrame(t, wsClose, []byte{0x03, 0xe8})
	if code := client.readUntilClose(t); code != 1000 {
		t.Fatalf("detach close code = %d, want 1000", code)
	}
	client.close()
	running := waitStatus(t, manager, snapshot.ID, pty.StatusRunning)
	if running.Status != pty.StatusRunning {
		t.Fatalf("status after detach = %s, want running", running.Status)
	}

	// Reattach with a new ticket and replay the ring.
	second, err := manager.Ticket("ws_1", snapshot.ID)
	if err != nil {
		t.Fatalf("second Ticket: %v", err)
	}
	reclient, response := dialWS(t, server, second.WSPath)
	if reclient == nil {
		t.Fatalf("reattach handshake = %d, want 101", response.StatusCode)
	}
	defer reclient.close()
	if replay := reclient.readReplay(t); !strings.Contains(replay, "40 120") {
		t.Fatalf("reattach replay = %q, want the resized output", replay)
	}
}

func TestPTYMissingCloses4404(t *testing.T) {
	t.Parallel()
	manager := pty.New(pty.Options{})
	t.Cleanup(func() { shutdown(t, manager) })
	snapshot := startPTY(t, manager, "cat")
	attach, err := manager.Ticket("ws_1", snapshot.ID)
	if err != nil {
		t.Fatalf("Ticket: %v", err)
	}
	if err := manager.Delete("ws_1", snapshot.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	server := httptest.NewServer(manager.AttachHandler())
	defer server.Close()
	client, response := dialWS(t, server, attach.WSPath)
	if client == nil {
		t.Fatalf("handshake = %d, want 101", response.StatusCode)
	}
	defer client.close()
	if code := client.readUntilClose(t); code != 4404 {
		t.Fatalf("missing PTY close code = %d, want 4404", code)
	}
}

func TestPTYShutdownCloses1012(t *testing.T) {
	t.Parallel()
	manager := pty.New(pty.Options{})
	snapshot := startPTY(t, manager, "cat")
	server := httptest.NewServer(manager.AttachHandler())
	defer server.Close()
	attach, err := manager.Ticket("ws_1", snapshot.ID)
	if err != nil {
		t.Fatalf("Ticket: %v", err)
	}
	client, response := dialWS(t, server, attach.WSPath)
	if client == nil {
		t.Fatalf("handshake = %d, want 101", response.StatusCode)
	}
	defer client.close()
	client.readReplay(t)
	shutdown(t, manager)
	if code := client.readUntilClose(t); code != 1012 {
		t.Fatalf("shutdown close code = %d, want 1012", code)
	}
}

func TestPTYLimits(t *testing.T) {
	t.Parallel()
	workspace := pty.New(pty.Options{Limits: pty.Limits{PerWorkspace: 1}})
	t.Cleanup(func() { shutdown(t, workspace) })
	startPTY(t, workspace, "cat")
	if _, err := workspace.Start(pty.StartRequest{
		WorkspaceID: "ws_1", ShellPath: shellPath(t), ShellArgs: []string{"-c", "cat"},
		Workdir: t.TempDir(), Env: os.Environ(),
	}); !errors.Is(err, pty.ErrLimit) {
		t.Fatalf("workspace limit = %v, want ErrLimit", err)
	}

	global := pty.New(pty.Options{Limits: pty.Limits{PerWorkspace: 2, Global: 1}})
	t.Cleanup(func() { shutdown(t, global) })
	startPTY(t, global, "cat")
	if _, err := global.Start(pty.StartRequest{
		WorkspaceID: "ws_2", ShellPath: shellPath(t), ShellArgs: []string{"-c", "cat"},
		Workdir: t.TempDir(), Env: os.Environ(),
	}); !errors.Is(err, pty.ErrLimit) {
		t.Fatalf("global limit = %v, want ErrLimit", err)
	}
}

func TestPTYResizeAfterExit(t *testing.T) {
	t.Parallel()
	manager := pty.New(pty.Options{})
	t.Cleanup(func() { shutdown(t, manager) })
	snapshot := startPTY(t, manager, "true")
	waitStatus(t, manager, snapshot.ID, pty.StatusExited)
	if err := manager.Resize("ws_1", snapshot.ID, 100, 30); !errors.Is(err, pty.ErrExited) {
		t.Fatalf("resize after exit = %v, want ErrExited", err)
	}
}

// waitStatus polls until the PTY reaches want.
func waitStatus(t *testing.T, manager *pty.Manager, id string, want pty.Status) *pty.Snapshot {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		snapshot, err := manager.Get("ws_1", id)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if snapshot.Status == want {
			return snapshot
		}
		if time.Now().After(deadline) {
			t.Fatalf("status = %s, want %s", snapshot.Status, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// shutdown stops a manager within the test budget.
func shutdown(t *testing.T, manager *pty.Manager) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := manager.Shutdown(ctx); err != nil {
		t.Logf("PTY shutdown: %v", err)
	}
}

func TestPTYReleaseSessionKeepsTerminal(t *testing.T) {
	t.Parallel()
	manager := pty.New(pty.Options{})
	t.Cleanup(func() { shutdown(t, manager) })
	snapshot, err := manager.Start(pty.StartRequest{
		WorkspaceID: "ws_1",
		SessionID:   "ses_1",
		ShellPath:   shellPath(t),
		ShellArgs:   []string{"-c", "cat"},
		Workdir:     t.TempDir(),
		Env:         os.Environ(),
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	manager.ReleaseSession("ses_1")
	released, err := manager.Get("ws_1", snapshot.ID)
	if err != nil {
		t.Fatalf("Get after release: %v", err)
	}
	if released.SessionID != "" {
		t.Fatalf("sessionID = %q, want none", released.SessionID)
	}
	if released.Status != pty.StatusRunning {
		t.Fatalf("status = %s, want running", released.Status)
	}
	filtered := manager.List("ws_1", "ses_1")
	if len(filtered) != 0 {
		t.Fatalf("session filter still lists %d terminals", len(filtered))
	}
}

func TestPTYAttachTokenExpires(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_764_800_000, 0)
	manager := pty.New(pty.Options{Now: func() time.Time { return now }})
	t.Cleanup(func() { shutdown(t, manager) })
	snapshot := startPTY(t, manager, "cat")
	attach, err := manager.Ticket("ws_1", snapshot.ID)
	if err != nil {
		t.Fatalf("Ticket: %v", err)
	}
	server := httptest.NewServer(manager.AttachHandler())
	defer server.Close()
	now = now.Add(61 * time.Second)
	client, response := dialWS(t, server, attach.WSPath)
	if client != nil {
		client.close()
		t.Fatal("an expired attach token upgraded")
	}
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expired token status = %d, want 401", response.StatusCode)
	}
	_ = response.Body.Close()
}
