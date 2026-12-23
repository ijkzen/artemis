//go:build e2e

package e2e_test

// The harness drives the real desktop client: it builds the e2e binaries
// once, launches each test's app in an isolated environment with the
// Automation plugin listening, scripts the model the agent loop talks to,
// and reads and acts on the window through the automation protocol.

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// binDir holds the two binaries TestMain builds once for the whole run:
// the desktop client with the Automation plugin, and the daemon next to
// it, which the client's managed attach discovers by its own path.
var binDir string

// TestMain builds the e2e client and daemon into a short temp directory,
// whose path must keep the automation socket under the Unix socket length
// limit, then runs the tests.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "artemis-bin-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "artemis e2e: build dir:", err)
		os.Exit(1)
	}
	binDir = dir
	code := 1
	func() {
		root, err := filepath.Abs("..")
		if err != nil {
			fmt.Fprintln(os.Stderr, "artemis e2e: repo root:", err)
			return
		}
		for _, spec := range []struct {
			out  string
			pkg  string
			tags string
		}{
			{"artemis", "./cmd/artemis", "e2e"},
			{"artemisd", "./cmd/artemisd", ""},
		} {
			args := []string{"build", "-o", filepath.Join(binDir, spec.out)}
			if spec.tags != "" {
				args = append(args, "-tags", spec.tags)
			}
			args = append(args, spec.pkg)
			build := exec.Command("go", args...)
			build.Dir = root
			build.Env = append(os.Environ(), "GOTOOLCHAIN=auto", "CGO_ENABLED=0")
			if out, err := build.CombinedOutput(); err != nil {
				fmt.Fprintf(os.Stderr, "artemis e2e: build %s: %v\n%s", spec.out, err, out)
				return
			}
		}
		code = m.Run()
	}()
	os.RemoveAll(binDir)
	os.Exit(code)
}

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

func (e *automationError) Error() string { return e.Code + ": " + e.Message }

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

// windowInfo is one entry of the windows answer.
type windowInfo struct {
	ID      int    `json:"id"`
	Title   string `json:"title"`
	Kind    string `json:"kind"`
	Focused bool   `json:"focused"`
	Visible bool   `json:"visible"`
}

func (c *automationClient) windows() []windowInfo {
	c.t.Helper()
	var listed struct {
		Windows []windowInfo `json:"windows"`
	}
	c.must("windows", nil, &listed)
	return listed.Windows
}

// rect is an element or window bound, in DIPs from the content's corner.
type rect struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

// nodeID is an element ID, which the protocol carries as a string of its
// decimal digits because JavaScript's numbers would round it.
type nodeID uint64

func (id *nodeID) UnmarshalJSON(b []byte) error {
	s := string(b)
	if u, err := strconv.Unquote(s); err == nil {
		s = u
	}
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return fmt.Errorf("an element ID is a string of digits, not %s", b)
	}
	*id = nodeID(n)
	return nil
}

// treeNode is one element of the window's accessibility tree.
type treeNode struct {
	ID          nodeID          `json:"id"`
	Parent      nodeID          `json:"parent,omitempty"`
	Role        string          `json:"role"`
	Key         json.RawMessage `json:"key,omitempty"`
	Label       string          `json:"label,omitempty"`
	Value       string          `json:"value,omitempty"`
	Placeholder string          `json:"placeholder,omitempty"`
	Description string          `json:"description,omitempty"`
	Bounds      rect            `json:"bounds"`
	States      []string        `json:"states,omitempty"`
	Actions     []string        `json:"actions,omitempty"`
	Selection   *[2]int         `json:"selection,omitempty"`

	keyString string
}

func (n *treeNode) has(state string) bool {
	for _, s := range n.States {
		if s == state {
			return true
		}
	}
	return false
}

func (n *treeNode) Disabled() bool { return n.has("disabled") }

// String is one compact line for tree dumps.
func (n *treeNode) String() string {
	parts := []string{n.Role}
	if n.keyString != "" {
		parts = append(parts, "key="+n.keyString)
	}
	if n.Label != "" {
		parts = append(parts, strconv.Quote(n.Label))
	}
	if n.Value != "" {
		parts = append(parts, "value="+strconv.Quote(trim(n.Value, 80)))
	}
	if n.Placeholder != "" {
		parts = append(parts, "placeholder="+strconv.Quote(trim(n.Placeholder, 40)))
	}
	if len(n.States) > 0 {
		parts = append(parts, strings.Join(n.States, ","))
	}
	return strings.Join(parts, " ")
}

func trim(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n]) + "…"
}

// decodeKeyString renders an element key the way the automation protocol
// would round-trip it, so tests can match keys as plain strings.
func decodeKeyString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return string(raw)
	}
	switch t := v.(type) {
	case string:
		return t
	case float64:
		if t == math.Trunc(t) {
			return strconv.FormatFloat(t, 'f', -1, 64)
		}
		return fmt.Sprint(t)
	case bool:
		return strconv.FormatBool(t)
	default:
		return fmt.Sprint(v)
	}
}

// treeSnapshot is one window's tree, with lookup helpers.
type treeSnapshot struct {
	Window int    `json:"window"`
	Focus  nodeID `json:"focus,omitempty"`
	Nodes  []treeNode

	index map[nodeID]*treeNode
}

func (c *automationClient) tree(window int) *treeSnapshot {
	c.t.Helper()
	var raw treeSnapshot
	c.must("tree", map[string]any{"window": window}, &raw)
	raw.index = make(map[nodeID]*treeNode, len(raw.Nodes))
	for i := range raw.Nodes {
		n := &raw.Nodes[i]
		n.keyString = decodeKeyString(n.Key)
		raw.index[n.ID] = n
	}
	return &raw
}

func (s *treeSnapshot) find(pred func(*treeNode) bool) *treeNode {
	for i := range s.Nodes {
		if n := &s.Nodes[i]; pred(n) {
			return n
		}
	}
	return nil
}

func (s *treeSnapshot) byKey(key string) *treeNode {
	return s.find(func(n *treeNode) bool { return n.keyString == key })
}

func (s *treeSnapshot) byKeyPrefix(prefix string) *treeNode {
	return s.find(func(n *treeNode) bool { return strings.HasPrefix(n.keyString, prefix) })
}

func (s *treeSnapshot) byKeySuffix(suffix string) *treeNode {
	return s.find(func(n *treeNode) bool { return strings.HasSuffix(n.keyString, suffix) })
}

func (s *treeSnapshot) byLabel(label string) *treeNode {
	return s.find(func(n *treeNode) bool { return n.Label == label })
}

func (s *treeSnapshot) byLabelPrefix(prefix string) *treeNode {
	return s.find(func(n *treeNode) bool { return strings.HasPrefix(n.Label, prefix) })
}

func (s *treeSnapshot) byRole(role, label string) *treeNode {
	return s.find(func(n *treeNode) bool { return n.Role == role && (label == "" || n.Label == label) })
}

// subtreeOf collects the node of the key and its descendants in draw
// order: a dialog's own contents live inside it while same-labeled page
// elements behind the dialog do not.
func (s *treeSnapshot) subtreeOf(key string) []*treeNode {
	panel := s.byKey(key)
	if panel == nil {
		return nil
	}
	inside := map[nodeID]bool{panel.ID: true}
	for changed := true; changed; {
		changed = false
		for i := range s.Nodes {
			if n := &s.Nodes[i]; !inside[n.ID] && inside[n.Parent] {
				inside[n.ID] = true
				changed = true
			}
		}
	}
	out := make([]*treeNode, 0, len(inside))
	for i := range s.Nodes {
		if n := &s.Nodes[i]; inside[n.ID] {
			out = append(out, n)
		}
	}
	return out
}

func (s *treeSnapshot) byRolePrefix(role, prefix string) *treeNode {
	return s.find(func(n *treeNode) bool { return n.Role == role && strings.HasPrefix(n.Label, prefix) })
}

func (s *treeSnapshot) hasText(sub string) bool {
	return s.find(func(n *treeNode) bool {
		return strings.Contains(n.Label, sub) || strings.Contains(n.Value, sub)
	}) != nil
}

// summarize renders up to limit elements, deepest contents first, for
// failure evidence.
func (s *treeSnapshot) summarize(limit int) string {
	var b strings.Builder
	for i, n := range s.Nodes {
		if i >= limit {
			fmt.Fprintf(&b, "… (%d more)\n", len(s.Nodes)-limit)
			break
		}
		b.WriteString(n.String())
		b.WriteByte('\n')
	}
	return b.String()
}

// idle waits until the window has drawn every frame it asked for. A
// timeout is not fatal: a window that keeps animating still reads.
func (c *automationClient) idle(window int, timeout time.Duration) error {
	var p struct{}
	if e := c.call("idle", map[string]any{"window": window, "timeout": timeout.Milliseconds()}, &p); e != nil {
		return e
	}
	return nil
}

// keyParam marshals an element key the way the act method matches it:
// strings, booleans and numbers as themselves, anything else printed.
func keyParam(key any) json.RawMessage {
	if raw, err := json.Marshal(key); err == nil {
		return raw
	}
	raw, _ := json.Marshal(fmt.Sprint(key))
	return raw
}

func (c *automationClient) act(params map[string]any) {
	c.t.Helper()
	var done struct{}
	c.must("act", params, &done)
}

func (c *automationClient) actKey(window int, key any, action string) {
	c.act(map[string]any{"window": window, "key": json.RawMessage(keyParam(key)), "action": action})
}

func (c *automationClient) actKeyText(window int, key any, action, text string) {
	c.act(map[string]any{"window": window, "key": json.RawMessage(keyParam(key)), "action": action, "text": text})
}

func (c *automationClient) actID(window int, id nodeID, action string) {
	c.act(map[string]any{"window": window, "id": strconv.FormatUint(uint64(id), 10), "action": action})
}

func (c *automationClient) actIDText(window int, id nodeID, action, text string) {
	c.act(map[string]any{"window": window, "id": strconv.FormatUint(uint64(id), 10), "action": action, "text": text})
}

// inputEvent mirrors the input request's event shape.
type inputEvent struct {
	Type   string   `json:"type"`
	X      float64  `json:"x,omitempty"`
	Y      float64  `json:"y,omitempty"`
	Button string   `json:"button,omitempty"`
	Clicks int      `json:"clicks,omitempty"`
	DX     float64  `json:"dx,omitempty"`
	DY     float64  `json:"dy,omitempty"`
	Key    string   `json:"key,omitempty"`
	Mods   []string `json:"mods,omitempty"`
	Text   string   `json:"text,omitempty"`
}

func (c *automationClient) rawInput(window int, evs ...inputEvent) {
	c.t.Helper()
	var done struct{}
	c.must("input", map[string]any{"window": window, "events": evs}, &done)
}

func (c *automationClient) menu(window int, path ...string) {
	c.t.Helper()
	var done struct{}
	c.must("menu", map[string]any{"window": window, "path": path}, &done)
}

// capture returns the window's PNG and its size in pixels. The protocol
// encodes the PNG as base64, which encoding/json decodes into the []byte
// field already.
func (c *automationClient) capture(window int) ([]byte, int, int, error) {
	var res struct {
		PNG    []byte `json:"png"`
		Width  int    `json:"width"`
		Height int    `json:"height"`
	}
	if e := c.call("capture", map[string]any{"window": window}, &res); e != nil {
		return nil, 0, 0, e
	}
	if len(res.PNG) == 0 {
		return nil, 0, 0, errors.New("capture returned no PNG")
	}
	return res.PNG, res.Width, res.Height, nil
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

// waitForWindow polls the windows list until one of title shows up.
func waitForWindow(t *testing.T, c *automationClient, done <-chan struct{}, waitErr *error, title string, timeout time.Duration) windowInfo {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		select {
		case <-done:
			t.Fatalf("artemis exited before showing a window: %v\n", *waitErr)
		default:
		}
		for _, candidate := range c.windows() {
			if candidate.Title == title {
				return candidate
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the %q window did not appear", title)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// appFixture owns one launched app: its isolated environment, its
// automation connection, its scripted model server, and its daemon API.
type appFixture struct {
	t *testing.T

	dir       string // the short root temp dir of this instance
	home      string
	envDirs   [4]string // config, cache, data, runtime
	configDir string    // <user config>/artemis, the global config home
	stateDir  string    // the managed server's state dir
	socket    string
	workspace string
	bin       string

	winID  int
	client *automationClient
	stub   *stubServer
	api    *daemonAPI

	workspaceID string

	cmd     *exec.Cmd
	done    chan struct{}
	waitErr error
	output  *lockedBuffer
}

// userConfigDirFor mirrors os.UserConfigDir() for the environment the test
// hands the app: macOS ignores XDG_CONFIG_HOME, Linux honors it.
func userConfigDirFor(home, xdgConfig string) string {
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support")
	case "windows":
		return filepath.Join(home, "AppData", "Roaming")
	default:
		return xdgConfig
	}
}

// env builds the child's environment: the ambient one with every MyGo and
// Artemis variable removed, then this instance's isolation block.
func (f *appFixture) env() []string {
	out := make([]string, 0, len(os.Environ())+16)
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "MYGO_") || strings.HasPrefix(name, "ARTEMIS_") {
			continue
		}
		out = append(out, kv)
	}
	return append(out,
		"HOME="+f.home,
		"USERPROFILE="+f.home,
		"APPDATA="+filepath.Join(f.home, "AppData", "Roaming"),
		"LOCALAPPDATA="+filepath.Join(f.home, "AppData", "Local"),
		"XDG_CONFIG_HOME="+f.envDirs[0],
		"XDG_CACHE_HOME="+f.envDirs[1],
		"XDG_DATA_HOME="+f.envDirs[2],
		"XDG_RUNTIME_DIR="+f.envDirs[3],
		"TMPDIR="+f.dir,
		"MYGO_AUTOMATION="+f.socket,
		"MYGO_LOCALE=en",
		// Device tokens go to a file the test owns: the keychain is out of
		// reach for an unsigned development binary, whose writes can stall
		// on a prompt the suite cannot answer.
		"ARTEMIS_SECRETS_FILE="+filepath.Join(f.dir, "secrets.json"),
	)
}

// startOptions describes what one test's app gets.
type startOptions struct {
	// withoutDaemon copies the client where no artemisd sits beside it,
	// so the shell boots without a managed child. Default runs the client
	// from binDir, where the daemon TestMain built waits beside it.
	withoutDaemon bool
	// stub scripts the model server, and writes the global config that
	// points the default model at it. Empty runs no stub and no config.
	stub []stubTurn
	// stubFailAll answers every completion with a 500, retries included.
	stubFailAll bool
	// stubTitle is the answer of the background title-generation request.
	stubTitle string
	// config replaces the default scripted-provider config entirely.
	config string
	// workspaceFiles seeds the project folder, relative paths to content.
	workspaceFiles map[string]string
	// gitInit commits the seeded files, so review sees real diffs.
	gitInit bool
	// registerWorkspace registers the seeded folder on the daemon once
	// connected, then waits for the sidebar to show it.
	registerWorkspace bool
	// effortLevels defines two reasoning variants on the scripted model,
	// so the composer's effort cycling has levels to walk.
	effortLevels bool
	// unknownConfigKey plants an unknown key in the global config, so the
	// daemon's resolution reports a diagnostic the config page shows.
	unknownConfigKey bool
}

func startApp(t *testing.T, opts startOptions) *appFixture {
	t.Helper()
	// The cleanup order matters: the temp directory goes last, after the
	// app has quit.
	tmp, err := os.MkdirTemp("", "e2e-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(tmp) })

	f := &appFixture{t: t, dir: tmp, home: filepath.Join(tmp, "home")}
	if err := os.MkdirAll(f.home, 0o755); err != nil {
		t.Fatal(err)
	}
	for i, name := range []string{"config", "cache", "data", "runtime"} {
		dir := filepath.Join(tmp, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		f.envDirs[i] = dir
	}
	configUser := userConfigDirFor(f.home, f.envDirs[0])
	f.configDir = filepath.Join(configUser, "artemis")
	f.stateDir = filepath.Join(f.configDir, "desktop", "server")
	f.socket = filepath.Join(tmp, "automation.sock")
	f.workspace = filepath.Join(tmp, "workspace")

	if len(opts.workspaceFiles) > 0 {
		if err := writeFiles(f.workspace, opts.workspaceFiles); err != nil {
			t.Fatal(err)
		}
		if opts.gitInit {
			if out, err := gitCommitDir(f.workspace); err != nil {
				t.Fatalf("git seed the workspace: %v\n%s", err, out)
			}
		}
	}

	if opts.stub != nil {
		f.stub = newStubServerFailAll(t, opts.stubTitle, opts.stub, opts.stubFailAll)
		config := opts.config
		if config == "" {
			config = scriptedProviderConfig(f.stub.server.URL, opts.effortLevels)
		}
		if err := os.MkdirAll(f.configDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if opts.unknownConfigKey {
			config = strings.Replace(config, `"model": "scripted/m1",`,
				"\"model\": \"scripted/m1\",\n  \"e2eUnknownKey\": true,", 1)
		}
		if err := os.WriteFile(filepath.Join(f.configDir, "artemis.json"), []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	f.bin = filepath.Join(binDir, "artemis")
	if opts.withoutDaemon {
		// Move the client where no artemisd sits beside it, so the shell
		// boots without a managed child.
		f.bin = filepath.Join(tmp, "artemis")
		data, err := os.ReadFile(filepath.Join(binDir, "artemis"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f.bin, data, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	f.launch(f.bin, f.env())
	f.winID = int(waitForWindow(t, f.client, f.done, &f.waitErr, "Artemis", 20*time.Second).ID)

	if !opts.withoutDaemon {
		f.api = openDaemonAPI(t, f.stateDir)
		f.waitConnected(30 * time.Second)
		if opts.registerWorkspace && (len(opts.workspaceFiles) > 0 || opts.gitInit) {
			f.registerWorkspace("")
		}
	}
	return f
}

// launch spawns bin with env, dials the automation socket, and registers
// the cleanup that quits or kills the app. The cleanup registers before
// the dial, so a launch that fails mid-way never leaks the process.
func (f *appFixture) launch(bin string, env []string) {
	f.cmd = exec.Command(bin)
	f.cmd.Dir = f.dir
	f.cmd.Env = env
	// The managed daemon inherits the app's pipes; without WaitDelay,
	// Wait would block on the pipe readers after the app's own exit.
	f.cmd.WaitDelay = 2 * time.Second
	f.output = &lockedBuffer{}
	f.cmd.Stdout = f.output
	f.cmd.Stderr = f.output
	if err := f.cmd.Start(); err != nil {
		f.t.Fatalf("start artemis: %v", err)
	}
	f.done = make(chan struct{})
	go func() {
		f.waitErr = f.cmd.Wait()
		close(f.done)
	}()
	f.t.Cleanup(f.stopApp)
	conn := dialAutomation(f.t, f.socket, f.done, f.output, 20*time.Second)
	f.client = &automationClient{t: f.t, conn: conn, r: bufio.NewReader(conn)}
}

// stopApp quits the app through its own menu so the managed child stops
// with it, kills as a fallback, and dumps evidence when the test failed.
func (f *appFixture) stopApp() {
	if f.client != nil && f.winID != 0 {
		f.quitViaMenu()
	}
	select {
	case <-f.done:
	default:
		_ = f.cmd.Process.Kill()
		<-f.done
	}
	// The managed child can outlive its killed parent; end it by the pid
	// its discovery file names, so no daemon is left holding the state
	// directory's lock.
	if pid, err := f.daemonPID(); err == nil && pid > 0 {
		proc, err := os.FindProcess(pid)
		if err == nil {
			_ = proc.Kill()
		}
	}
	if f.t.Failed() {
		f.dumpEvidence()
	}
}

// daemonPID reads the managed child's pid from its discovery file.
func (f *appFixture) daemonPID() (int, error) {
	raw, err := os.ReadFile(filepath.Join(f.stateDir, "server.json"))
	if err != nil {
		return 0, err
	}
	var file struct {
		PID int `json:"pid"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		return 0, err
	}
	return file.PID, nil
}

// quitViaMenu sends the quit menu item without waiting for its answer,
// which may never come because the app exits while handling it.
func (f *appFixture) quitViaMenu() {
	line, err := json.Marshal(map[string]any{
		"id":     f.client.n + 1,
		"method": "menu",
		"params": map[string]any{"window": f.winID, "path": []string{"File", "Quit Artemis"}},
	})
	if err != nil {
		return
	}
	_, _ = f.client.conn.Write(append(line, '\n'))
}

// debugSync dumps the server's sync payload of the first session of the
// fixture's workspace — a debug probe for composer-state failures.
func (f *appFixture) debugSync(what string) {
	f.t.Helper()
	if f.api == nil || f.stateDir == "" {
		return
	}
	var list struct {
		Items []struct {
			ID          string `json:"id"`
			WorkspaceID string `json:"workspaceID"`
		} `json:"items"`
	}
	if err := f.api.do("GET", "/api/v1/sessions", nil, &list); err != nil || len(list.Items) == 0 {
		f.t.Logf("%s: list sessions: %v (%d)", what, err, len(list.Items))
		return
	}
	var out map[string]any
	if err := f.api.do("GET", "/api/v1/sessions/"+list.Items[0].ID+"/sync", nil, &out); err != nil {
		f.t.Logf("%s: sync: %v", what, err)
		return
	}
	exec, _ := json.Marshal(out["execution"])
	inbox, _ := json.Marshal(out["inbox"])
	streaming, _ := json.Marshal(out["streaming"])
	f.t.Logf("%s: server execution=%s inbox=%s streaming=%s", what, exec, inbox, streaming)
	// The session log is an SSE stream; follow=false replays and closes.
	// Collect the event types the client was fed, in order.
	req, err := http.NewRequest("GET", f.api.base+"/api/v1/sessions/"+list.Items[0].ID+"/log?after=0", nil)
	if err != nil {
		f.t.Logf("%s: log request: %v", what, err)
		return
	}
	req.Header.Set("Authorization", "Bearer "+f.api.token)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := f.api.client.Do(req)
	if err != nil {
		f.t.Logf("%s: log fetch: %v", what, err)
		return
	}
	defer resp.Body.Close()
	scanner := bufio.NewScanner(resp.Body)
	var types []string
	for scanner.Scan() {
		line := scanner.Text()
		// The frames carry only data lines; the envelope's type names the
		// event.
		rest, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		var envelope struct {
			Type string `json:"type"`
		}
		if json.Unmarshal([]byte(rest), &envelope) == nil && envelope.Type != "" {
			types = append(types, envelope.Type)
		}
	}
	f.t.Logf("%s: log events: %s", what, strings.Join(types, ", "))
}

// waitTree polls the tree until pred holds, failing with the tree as
// evidence when the deadline passes.
func (f *appFixture) waitTree(timeout time.Duration, what string, pred func(*treeSnapshot) bool) *treeSnapshot {
	f.t.Helper()
	deadline := time.Now().Add(timeout)
	var s *treeSnapshot
	for {
		s = f.client.tree(f.winID)
		if pred(s) {
			return s
		}
		if time.Now().After(deadline) {
			f.t.Fatalf("timed out after %s waiting for %s\n%s", timeout, what, s.summarize(150))
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// waitTreeOk waits for a predicate without failing the test: it reports
// whether the predicate held before its deadline. It backs the probes a
// test may retry on instead of fail, such as a press that a busy frame
// can land nowhere.
func (f *appFixture) waitTreeOk(timeout time.Duration, pred func(*treeSnapshot) bool) bool {
	f.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if pred(f.client.tree(f.winID)) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// settle waits for the window to draw what the last action asked for.
func (f *appFixture) settle() {
	_ = f.client.idle(f.winID, 3*time.Second)
}

// press presses the element of the key and settles.
func (f *appFixture) press(key any) {
	f.t.Helper()
	f.client.actKey(f.winID, key, "press")
	f.settle()
}

// pressNode presses an element of the latest tree read and settles.
func (f *appFixture) pressNode(n *treeNode) {
	f.t.Helper()
	f.client.actID(f.winID, n.ID, "press")
	f.settle()
}

// pressEscape sends the Escape key to the window.
func (f *appFixture) pressEscape() {
	f.client.rawInput(f.winID, inputEvent{Type: "key", Key: "Escape"})
	f.settle()
}

// scrollUp wheels the surface up at the point: the transcript's list
// virtualizes its rows, so content far above the viewport — the pager,
// the oldest rows — is outside the a11y tree until a scroll brings it in.
func (f *appFixture) scrollUp(x, y float64, amount float64) {
	f.t.Helper()
	f.client.rawInput(f.winID, inputEvent{Type: "wheel", X: x, Y: y, DY: -amount})
	f.settle()
}

// wheelUntil scrolls the point up until the predicate holds in the tree,
// reporting whether the notches ran out first.
func (f *appFixture) wheelUntil(x, y float64, notches int, pred func(*treeSnapshot) bool) bool {
	f.t.Helper()
	for i := 0; i < notches; i++ {
		if f.waitTreeOk(300*time.Millisecond, pred) {
			return true
		}
		f.scrollUp(x, y, 420)
	}
	return f.waitTreeOk(300*time.Millisecond, pred)
}

// typeInto replaces the text of the text field of the key. A search
// control may key its container and carry the real text field as a child,
// so the write lands on the innermost text field of the subtree.
func (f *appFixture) typeInto(key string, text string) {
	f.t.Helper()
	f.client.actKeyText(f.winID, key, "setValue", text)
	f.settle()
}

// typeIntoSearch types into the search control of the key: the control's
// real text field can be a keyed container's child.
func (f *appFixture) typeIntoSearch(key string, text string) {
	f.t.Helper()
	field := f.client.tree(f.winID).byKey(key)
	if field != nil && field.Role != "textField" {
		snap := f.client.tree(f.winID)
		for _, n := range snap.subtreeOf(key) {
			if n.Role == "textField" {
				field = n
				break
			}
		}
	}
	if field == nil {
		f.t.Fatalf("no text field under %q\n%s", key, f.client.tree(f.winID).summarize(80))
	}
	f.client.actIDText(f.winID, field.ID, "setValue", text)
	f.settle()
}

// typeComposer fills the draft composer's editor.
func (f *appFixture) typeComposer(text string) {
	f.t.Helper()
	s := f.client.tree(f.winID)
	editor := s.byRolePrefix("textField", composerInputPrefix)
	if editor == nil {
		f.t.Fatalf("no composer editor in the tree\n%s", s.summarize(150))
	}
	f.client.actIDText(f.winID, editor.ID, "setValue", text)
	f.settle()
}

const composerInputPrefix = "Message the agent"

// waitConnected waits for the shell to show the attached managed server.
// The switcher names the managed child "Local server"; the disconnected
// state also starts with "Server " ("Server No server attached"), so the
// match is exact.
func (f *appFixture) waitConnected(timeout time.Duration) {
	f.t.Helper()
	f.waitTree(timeout, "the managed server to attach", func(s *treeSnapshot) bool {
		return s.byLabel("Server Local server") != nil
	})
}

// registerWorkspace registers f.workspace on the daemon and waits for the
// sidebar to show its project row. A name renames it after registering.
func (f *appFixture) registerWorkspace(name string) string {
	f.t.Helper()
	root := f.workspace
	project := filepath.Base(root)
	if name != "" {
		project = name
	}
	ws := f.api.createWorkspace(root)
	if name != "" {
		f.api.renameWorkspace(ws.ID, name)
	}
	f.workspaceID = ws.ID
	f.waitTree(15*time.Second, "the project row to appear in the sidebar", func(s *treeSnapshot) bool {
		return s.byLabel("Project "+project) != nil || s.byLabel(project) != nil
	})
	return ws.ID
}

// waitProjectRow returns the sidebar row of the named project.
func (f *appFixture) waitProjectRow(project string, timeout time.Duration) *treeNode {
	f.t.Helper()
	return f.waitTree(timeout, "the project row "+project, func(s *treeSnapshot) bool {
		return s.byLabel("Project "+project) != nil
	}).byLabel("Project " + project)
}

// dumpEvidence logs everything a failed test needs for a human to look at:
// the app's output, the last tree, a screenshot path, and the daemon log.
func (f *appFixture) dumpEvidence() {
	f.t.Logf("app output:\n%s", clip(f.output.String(), 4000))
	if f.client != nil && f.winID != 0 {
		if s := f.client.tree(f.winID); s != nil {
			f.t.Logf("a11y tree:\n%s", s.summarize(200))
		}
		if data, w, h, err := f.client.capture(f.winID); err == nil {
			path := filepath.Join(f.dir, "failure.png")
			if err := os.WriteFile(path, data, 0o600); err == nil {
				f.t.Logf("screenshot: %s (%dx%d) — evidence for a human, not a gate", path, w, h)
			}
		}
	}
	if f.stateDir != "" {
		f.t.Logf("daemon log tail:\n%s", clip(tailFile(filepath.Join(f.stateDir, "logs", "artemisd.log"), 2000), 2000))
	}
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "\n… (clipped)"
}

func tailFile(path string, n int) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return "(none)"
	}
	if len(data) <= n {
		return string(data)
	}
	return string(data[len(data)-n:])
}

func writeFiles(root string, files map[string]string) error {
	for rel, content := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// gitCommitDir makes dir a git repository with one commit of everything,
// so the review tab sees real diffs when the agent edits files.
func gitCommitDir(dir string) (string, error) {
	git := func(args ...string) (string, error) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := git("init", "-q"); err != nil {
		return out, err
	}
	if out, err := git("add", "-A"); err != nil {
		return out, err
	}
	return git("-c", "user.name=e2e", "-c", "user.email=e2e@artemis.invalid", "commit", "-qm", "seed")
}

// scriptedProviderConfig is the global config that makes the daemon's
// default model the scripted provider over the loopback stub. The context
// limit is generous on purpose: a small ceiling trips the agent's
// compaction-at-ceiling path, which a scripted stub cannot answer.
// effortLevels adds two reasoning variants, so the composer's effort
// cycling has levels to walk.
func scriptedProviderConfig(stubURL string, effortLevels bool) string {
	variants := ""
	if effortLevels {
		variants = `,
          "variants": [
            {"id": "low", "settings": {"reasoningEffort": "low"}},
            {"id": "high", "settings": {"reasoningEffort": "high"}}
          ]`
	}
	return fmt.Sprintf(`{
  // The adapter appends /chat/completions to this base URL.
  "model": "scripted/m1",
  "providers": {
    "scripted": {
      "name": "Scripted e2e provider",
      "protocol": "openai-chat",
      "baseURL": %q,
      "auth": {"type": "none"},
      "models": {
        "m1": {
          "name": "Scripted model",
          "limit": {"context": 200000, "output": 8192},
          "tools": true,
          "input": ["text"],
          "output": ["text"]%s
        }
      }
    }
  }
}`, stubURL+"/v1", variants)
}

// stubTool is one tool call a scripted turn asks for.
type stubTool struct {
	Name string
	Args string // the JSON arguments
}

// stubTurn is one completion the stub answers with, in script order.
// Hold stalls the stream, for stop and queue tests; Status answers an
// HTTP error instead, for failure-path tests.
type stubTurn struct {
	Text []string
	// Reasoning streams as reasoning_content deltas before the text.
	Reasoning []string
	Tools     []stubTool
	Hold      time.Duration
	Status    int
	Err       string
}

// stubMessage is one request message as the stub records it.
type stubMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

// stubRequest is one completion request as the stub recorded it.
type stubRequest struct {
	Path     string
	Model    string
	System   string
	Messages []stubMessage
	HasTools bool
	// ToolNames lists the tools the request offered.
	ToolNames []string
	// ToolTexts are the plain texts of the request's tool messages —
	// tool results, as the agent fed them back.
	ToolTexts []string
}

// userTexts extracts the plain text of the request's user messages, for
// assertions on what the agent sent back (denied feedback, tool results).
func (r stubRequest) userTexts() []string {
	var out []string
	for _, m := range r.Messages {
		if m.Role != "user" {
			continue
		}
		var v any
		if err := json.Unmarshal(m.Content, &v); err != nil {
			continue
		}
		switch t := v.(type) {
		case string:
			out = append(out, t)
		case []any:
			for _, part := range t {
				if obj, ok := part.(map[string]any); ok {
					if text, ok := obj["text"].(string); ok {
						out = append(out, text)
					}
				}
			}
		}
	}
	return out
}

// stubServer is the loopback model server of one app fixture: it answers
// the agent's chat completions in script order, and the daemon's
// background title request out of band.
type stubServer struct {
	t      *testing.T
	server *httptest.Server

	mu     sync.Mutex
	turns  []stubTurn
	next   int
	served int
	title  string
	// completions counts every non-title completion the stub answered,
	// scripted or off script.
	nonTitle int
	// failAll answers every completion — scripted or off script — with
	// the same HTTP error, so a provider retry cannot escape the failure.
	failAll  bool
	requests []stubRequest
}

func newStubServer(t *testing.T, title string, turns []stubTurn) *stubServer {
	return newStubServerFailAll(t, title, turns, false)
}

// newStubServerFailAll builds the stub with failAll on, for tests that
// need every completion to fail, retries included.
func newStubServerFailAll(t *testing.T, title string, turns []stubTurn, failAll bool) *stubServer {
	t.Helper()
	if title == "" {
		title = "E2E Session"
	}
	s := &stubServer{t: t, turns: turns, title: title, failAll: failAll}
	s.server = httptest.NewServer(http.HandlerFunc(s.handle))
	t.Cleanup(s.server.Close)
	return s
}

// consumed reports how many scripted turns the stub has answered, for
// assertions on how often the agent ran.
func (s *stubServer) consumed() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.served
}

// completions reports how many non-title completions the stub answered,
// scripted or off script: a test that drives runs past the script counts
// these.
func (s *stubServer) completions() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.nonTitle
}

// recorded returns a copy of the requests the stub saw.
func (s *stubServer) recorded() []stubRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]stubRequest(nil), s.requests...)
}

func (s *stubServer) handle(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "read: "+err.Error(), http.StatusBadRequest)
		return
	}
	var req struct {
		Model    string        `json:"model"`
		Stream   bool          `json:"stream"`
		Messages []stubMessage `json:"messages"`
		Tools    []struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, "body: "+err.Error(), http.StatusBadRequest)
		return
	}
	system := ""
	for _, m := range req.Messages {
		if m.Role == "system" {
			system = string(m.Content)
		}
	}
	var toolNames []string
	for _, tool := range req.Tools {
		toolNames = append(toolNames, tool.Function.Name)
	}
	var toolTexts []string
	for _, m := range req.Messages {
		if m.Role != "tool" {
			continue
		}
		var text string
		if json.Unmarshal(m.Content, &text) == nil {
			toolTexts = append(toolTexts, text)
		}
	}
	s.mu.Lock()
	s.requests = append(s.requests, stubRequest{
		Path: r.URL.Path, Model: req.Model, System: system,
		Messages: req.Messages, HasTools: len(req.Tools) > 0, ToolNames: toolNames,
		ToolTexts: toolTexts,
	})
	// The daemon asks for a session title out of band, with a system
	// prompt of its own; answer it from the title, not the script.
	isTitle := strings.Contains(system, "session title")
	var turn *stubTurn
	if !isTitle && s.next < len(s.turns) {
		turn = &s.turns[s.next]
		s.next++
	}
	if !isTitle {
		s.nonTitle++
	}
	s.mu.Unlock()

	// A failAll stub fails before its script: every completion — the
	// prompt's, a retry's — takes the same HTTP error.
	if s.failAll {
		s.writeFailure(w, 500, "the scripted provider is down")
		return
	}
	if isTitle {
		s.writeChat(w, stubTurn{Text: []string{s.title}})
		return
	}
	if turn == nil {
		// Off script: a fixed line so a stray request never hangs, or the
		// failure for a failAll stub.
		if s.failAll {
			s.writeFailure(w, 500, "the scripted provider is down")
			return
		}
		s.writeChat(w, stubTurn{Text: []string{"(no scripted turn)"}})
		return
	}
	s.mu.Lock()
	s.served++
	s.mu.Unlock()
	if turn.Hold > 0 {
		select {
		case <-r.Context().Done():
			return
		case <-time.After(turn.Hold):
		}
	}
	if turn.Status != 0 {
		s.writeFailure(w, turn.Status, turn.Err)
		return
	}
	s.writeChat(w, *turn)
}

// writeChat streams one chat-completion answer as SSE, in the shape the
// openai-chat adapter parses. The reasoning field is reasoning_content,
// which the adapter's "auto" capture reads.
func (s *stubServer) writeChat(w http.ResponseWriter, turn stubTurn) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "no flusher", http.StatusInternalServerError)
		return
	}
	chunk := func(delta map[string]any, finish string) {
		choice := map[string]any{"delta": delta}
		if finish != "" {
			choice["finish_reason"] = finish
		}
		body := map[string]any{"choices": []any{choice}}
		if finish != "" {
			// A real provider reports the turn's token usage on the final
			// chunk; the shell's context ring reads it.
			body["usage"] = map[string]any{
				"prompt_tokens": 1240, "completion_tokens": 380, "total_tokens": 1620,
			}
		}
		encoded, _ := json.Marshal(body)
		fmt.Fprintf(w, "data: %s\n\n", encoded)
		flusher.Flush()
	}
	for _, t := range turn.Reasoning {
		chunk(map[string]any{"reasoning_content": t}, "")
	}
	for _, t := range turn.Text {
		chunk(map[string]any{"content": t}, "")
	}
	if len(turn.Tools) > 0 {
		calls := make([]any, 0, len(turn.Tools))
		for i, tool := range turn.Tools {
			args := tool.Args
			if args == "" {
				args = "{}"
			}
			calls = append(calls, map[string]any{
				"index": i,
				"id":    fmt.Sprintf("call_%d", i),
				"type":  "function",
				"function": map[string]any{
					"name":      tool.Name,
					"arguments": args,
				},
			})
		}
		chunk(map[string]any{"tool_calls": calls}, "")
		chunk(map[string]any{}, "tool_calls")
	} else {
		chunk(map[string]any{}, "stop")
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
	flusher.Flush()
}

// writeFailure answers one completion with an HTTP error, the shape the
// provider client maps to a provider error.
func (s *stubServer) writeFailure(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	fmt.Fprintf(w, `{"error":{"message":%q,"type":"invalid_request_error"}}`, firstNonEmpty(message, "scripted failure"))
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// daemonAPI drives the daemon over its real HTTPS endpoint with the local
// token, for seeding state the test does not want to drive through the UI
// (long histories, attachments, stale sessions). InsecureSkipVerify is
// fine here: the test instance's identity is established by the app's own
// pinned connection, and the endpoint is loopback.
type daemonAPI struct {
	t      *testing.T
	base   string
	token  string
	client *http.Client
}

type daemonEndpoint struct {
	Endpoint string `json:"endpoint"`
}

func openDaemonAPI(t *testing.T, stateDir string) *daemonAPI {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(stateDir, "server.json"))
	if err != nil {
		t.Fatalf("read server.json: %v", err)
	}
	var endpoint daemonEndpoint
	if err := json.Unmarshal(raw, &endpoint); err != nil || endpoint.Endpoint == "" {
		t.Fatalf("parse server.json: %v (%s)", err, raw)
	}
	token, err := os.ReadFile(filepath.Join(stateDir, "local-token"))
	if err != nil {
		t.Fatalf("read local-token: %v", err)
	}
	return &daemonAPI{
		t:      t,
		base:   endpoint.Endpoint,
		token:  strings.TrimSpace(string(token)),
		client: &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}, Timeout: 15 * time.Second},
	}
}

func (a *daemonAPI) do(method, path string, body any, out any) error {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequest(method, a.base+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		data, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("%s %s: %s: %s", method, path, resp.Status, clip(string(data), 300))
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

type workspaceResult struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Root string `json:"root"`
}

func (a *daemonAPI) createWorkspace(root string) workspaceResult {
	var ws workspaceResult
	if err := a.do("POST", "/api/v1/workspaces", map[string]any{"root": root}, &ws); err != nil {
		a.fail("create workspace", err)
	}
	return ws
}

func (a *daemonAPI) renameWorkspace(id, name string) {
	if err := a.do("PATCH", "/api/v1/workspaces/"+id, map[string]any{"name": name}, nil); err != nil {
		a.fail("rename workspace", err)
	}
}

func (a *daemonAPI) createSession(workspaceID, title string) string {
	var out struct {
		ID string `json:"id"`
	}
	body := map[string]any{"workspaceID": workspaceID}
	if title != "" {
		body["title"] = title
	}
	if err := a.do("POST", "/api/v1/sessions", body, &out); err != nil {
		a.fail("create session", err)
	}
	return out.ID
}

func (a *daemonAPI) prompt(sessionID, text string) {
	if err := a.do("POST", "/api/v1/sessions/"+sessionID+"/prompt", map[string]any{"text": text}, nil); err != nil {
		a.fail("prompt", err)
	}
}

func (a *daemonAPI) deleteSession(id string) {
	if err := a.do("DELETE", "/api/v1/sessions/"+id, nil, nil); err != nil {
		a.fail("delete session", err)
	}
}

// fail turns a seeding error into a test failure naming what it was for.
func (a *daemonAPI) fail(what string, err error) {
	a.t.Helper()
	a.t.Fatalf("%s: %v", what, err)
}
