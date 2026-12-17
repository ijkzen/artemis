//go:build e2e

package e2e_test

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image/png"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// lockedBuffer collects a child process's output while the test may read it
// from another goroutine.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type automationError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// automationClient sends one JSON request at a time over the socket the
// Automation plugin listens on.
type automationClient struct {
	t    *testing.T
	conn net.Conn
	r    *bufio.Reader
	n    int
}

func (c *automationClient) call(method string, params any, out any) *automationError {
	c.t.Helper()
	c.n++
	request := map[string]any{"id": c.n, "method": method}
	if params != nil {
		request["params"] = params
	}
	line, err := json.Marshal(request)
	if err != nil {
		c.t.Fatal(err)
	}
	if _, err := c.conn.Write(append(line, '\n')); err != nil {
		c.t.Fatalf("%s: send: %v", method, err)
	}
	answer, err := c.r.ReadBytes('\n')
	if err != nil {
		c.t.Fatalf("%s: read: %v", method, err)
	}
	var response struct {
		Result json.RawMessage  `json:"result"`
		Error  *automationError `json:"error"`
	}
	if err := json.Unmarshal(answer, &response); err != nil {
		c.t.Fatalf("%s: answer %q: %v", method, answer, err)
	}
	if response.Error != nil {
		return response.Error
	}
	if out != nil {
		if err := json.Unmarshal(response.Result, out); err != nil {
			c.t.Fatalf("%s: result %s: %v", method, response.Result, err)
		}
	}
	return nil
}

func (c *automationClient) must(method string, params any, out any) {
	c.t.Helper()
	if e := c.call(method, params, out); e != nil {
		c.t.Fatalf("%s: %s: %s", method, e.Code, e.Message)
	}
}

// TestDesktopSmoke protects the desktop shell's real-window startup path: an
// e2e build links the Automation plugin, opens its main window with native UI
// content, answers the automation protocol, paints a PNG capture, and exits
// through File > Quit Artemis without leaving its socket behind.
func TestDesktopSmoke(t *testing.T) {
	t.Parallel()

	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	// Keep the temp directory short: the automation socket is a Unix domain
	// socket whose path must stay under about 100 bytes.
	tmp, err := os.MkdirTemp("", "artemis-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })

	bin := filepath.Join(tmp, "artemis")
	build := exec.Command("go", "build", "-tags", "e2e", "-o", bin, "./cmd/artemis")
	build.Dir = root
	build.Env = append(os.Environ(), "GOTOOLCHAIN=auto", "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the e2e desktop binary: %v\n%s", err, out)
	}

	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(tmp, "automation.sock")
	cmd := exec.Command(bin)
	cmd.Dir = tmp
	cmd.Env = append(os.Environ(),
		"HOME="+home,
		"USERPROFILE="+home,
		"APPDATA="+filepath.Join(home, "AppData", "Roaming"),
		"LOCALAPPDATA="+filepath.Join(home, "AppData", "Local"),
		"XDG_CONFIG_HOME="+filepath.Join(home, "config"),
		"XDG_CACHE_HOME="+filepath.Join(home, "cache"),
		"XDG_DATA_HOME="+filepath.Join(home, "data"),
		// Isolates the single-instance socket from a running Artemis.
		"XDG_RUNTIME_DIR="+tmp,
		"TMPDIR="+tmp,
		"MYGO_AUTOMATION="+socket,
	)
	output := &lockedBuffer{}
	cmd.Stdout = output
	cmd.Stderr = output
	if err := cmd.Start(); err != nil {
		t.Fatalf("start artemis: %v", err)
	}
	done := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		select {
		case <-done:
		default:
			_ = cmd.Process.Kill()
			<-done
		}
		if t.Failed() {
			t.Logf("artemis output:\n%s", output.String())
		}
	})

	conn := dialAutomation(t, socket, done, output, 20*time.Second)
	defer conn.Close()
	client := &automationClient{t: t, conn: conn, r: bufio.NewReader(conn)}

	type window struct {
		ID    int    `json:"id"`
		Title string `json:"title"`
		Kind  string `json:"kind"`
	}
	var win window
	deadline := time.Now().Add(20 * time.Second)
	for {
		select {
		case <-done:
			t.Fatalf("artemis exited before showing a window: %v", waitErr)
		default:
		}
		var listed struct {
			Windows []window `json:"windows"`
		}
		client.must("windows", nil, &listed)
		for _, candidate := range listed.Windows {
			if candidate.Title == "Artemis" {
				win = candidate
				break
			}
		}
		if win.ID != 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the Artemis window did not appear: %+v", listed.Windows)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if win.Kind != "content" {
		t.Errorf("main window kind = %q, want content (native UI)", win.Kind)
	}

	var tree struct {
		Nodes []json.RawMessage `json:"nodes"`
	}
	client.must("tree", map[string]any{"window": win.ID}, &tree)
	if len(tree.Nodes) == 0 {
		t.Error("the main window's accessibility tree is empty")
	}

	var capture struct {
		PNG    string `json:"png"`
		Width  int    `json:"width"`
		Height int    `json:"height"`
	}
	client.must("capture", map[string]any{"window": win.ID}, &capture)
	pngData, err := base64.StdEncoding.DecodeString(capture.PNG)
	if err != nil {
		t.Fatalf("decode the capture: %v", err)
	}
	config, err := png.DecodeConfig(bytes.NewReader(pngData))
	if err != nil {
		t.Fatalf("the capture is not a PNG: %v", err)
	}
	if config.Width != capture.Width || config.Height != capture.Height || config.Width < 200 || config.Height < 200 {
		t.Errorf("capture is %dx%d, reported %dx%d", config.Width, config.Height, capture.Width, capture.Height)
	}

	// File > Quit Artemis drives the shell's own quit path; its answer may
	// not arrive because the app exits while handling the request.
	line, err := json.Marshal(map[string]any{
		"id":     client.n + 1,
		"method": "menu",
		"params": map[string]any{
			"window": win.ID,
			"path":   []string{"File", "Quit Artemis"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(append(line, '\n')); err != nil {
		t.Fatalf("send quit: %v", err)
	}
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatalf("artemis did not quit through File > Quit Artemis\n%s", output.String())
	}
	if _, err := os.Lstat(socket); !os.IsNotExist(err) {
		t.Errorf("the automation socket remains after quit: %v", err)
	}
}

// dialAutomation waits for the app's automation socket, failing fast if the
// process exits before it listens.
func dialAutomation(t *testing.T, socket string, done <-chan struct{}, output *lockedBuffer, timeout time.Duration) net.Conn {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		conn, err := net.DialTimeout("unix", socket, 200*time.Millisecond)
		if err == nil {
			return conn
		}
		select {
		case <-done:
			t.Fatalf("artemis exited before the automation socket was ready\n%s", output.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("automation socket %s not ready: %v\n%s", socket, err, output.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
}
