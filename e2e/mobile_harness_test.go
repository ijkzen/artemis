//go:build e2e

package e2e_test

// The mobile harness drives the real artemis-mobile process in a macOS
// window through MyGo's Automation plugin. The shell is remote-only, so the
// harness runs one or more standalone artemisd daemons, mints real pairing
// links, and either pre-seeds the registry plus the file token store before
// launch or pairs through the Settings paste sheet. A loopback stub scripts
// the model the daemons' agent loops call.

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
)

type mobileOptions struct {
	// unpaired starts the app with an empty registry instead of a
	// pre-paired first server.
	unpaired bool
	// windowSize is ARTEMIS_MOBILE_WINDOW_SIZE, e.g. "1024x768" for tablet.
	windowSize string
	// stub scripts the model server; nil without failAll runs no stub.
	stub        []stubTurn
	stubFailAll bool
	stubTitle   string
	// config replaces the default scripted-provider daemon config.
	config string
	// effortLevels gives m1 and m2 low/high reasoning variants.
	effortLevels bool
	// workspaceFiles seeds the project folder on the primary daemon.
	workspaceFiles map[string]string
	gitInit        bool
	// noWorkspace skips registering the seeded folder on the daemon.
	noWorkspace bool
}

type mobileDaemon struct {
	stateDir   string
	home       string
	listenAddr string
	configPath string
	dirs       [4]string

	cmd       *exec.Cmd
	done      chan struct{}
	output    *lockedBuffer
	waitErr   error
	api       *daemonAPI
	workspace workspaceResult
	stub      *stubServer
}

func (d *mobileDaemon) alive() bool {
	select {
	case <-d.done:
		return false
	default:
		return true
	}
}

type mobileFixture struct {
	*appFixture
	mobileDataDir   string
	secretsPath     string
	daemons         []*mobileDaemon
	primary         *mobileDaemon
	primaryServerID string
	pairLink        string
}

// isolatedChildEnv returns os.Environ stripped of MYGO_/ARTEMIS_ variables,
// plus HOME, XDG directories and TMPDIR rooted in tmp.
func isolatedChildEnv(home, tmp string, dirs [4]string, extra ...string) []string {
	out := make([]string, 0, len(os.Environ())+len(extra)+12)
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "MYGO_") || strings.HasPrefix(name, "ARTEMIS_") {
			continue
		}
		out = append(out, kv)
	}
	out = append(out,
		"HOME="+home,
		"USERPROFILE="+home,
		"APPDATA="+filepath.Join(home, "AppData", "Roaming"),
		"LOCALAPPDATA="+filepath.Join(home, "AppData", "Local"),
		"XDG_CONFIG_HOME="+dirs[0],
		"XDG_CACHE_HOME="+dirs[1],
		"XDG_DATA_HOME="+dirs[2],
		"XDG_RUNTIME_DIR="+dirs[3],
	)
	return append(out, extra...)
}

func startMobileDaemon(t *testing.T, f *appFixture, stubTurns []stubTurn, failAll bool, title, config string, effortLevels ...bool) *mobileDaemon {
	t.Helper()
	d := &mobileDaemon{
		stateDir: filepath.Join(f.dir, fmt.Sprintf("dstate-%d", time.Now().UnixNano())),
	}
	if err := os.MkdirAll(d.stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	d.home = filepath.Join(d.stateDir, "home")
	for _, sub := range []string{"", "config", "cache", "data", "runtime"} {
		if err := os.MkdirAll(filepath.Join(d.home, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for i, sub := range []string{"config", "cache", "data", "runtime"} {
		d.dirs[i] = filepath.Join(d.home, sub)
	}
	levels := len(effortLevels) > 0 && effortLevels[0]
	if stubTurns != nil || failAll {
		d.stub = newStubServer(t, title, stubTurns, failAll)
		if config == "" {
			config = scriptedProviderConfig(d.stub.server.URL, levels)
		}
	} else if config == "" {
		config = `{"model":"scripted/m1"}`
	}
	config = strings.ReplaceAll(config, "__STUB_URL__", func() string {
		if d.stub != nil {
			return d.stub.server.URL
		}
		return ""
	}())
	d.configPath = filepath.Join(d.stateDir, "artemis.json")
	if err := os.WriteFile(d.configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	d.listenAddr = ln.Addr().String()
	_ = ln.Close()

	d.launch(t)
	t.Cleanup(func() { d.stopGraceful() })
	return d
}

// launch starts artemisd on the daemon's fixed listen address and waits for
// its API to answer. On a restart over an existing state dir the endpoint
// and local token do not change.
func (d *mobileDaemon) launch(t *testing.T) {
	t.Helper()
	cmd := exec.Command(filepath.Join(binDir, "artemisd"),
		"-state-dir", d.stateDir, "-listen", d.listenAddr, "-config", d.configPath)
	cmd.Dir = d.stateDir
	cmd.Env = isolatedChildEnv(d.home, d.stateDir, d.dirs)
	d.output = &lockedBuffer{}
	cmd.Stdout = d.output
	cmd.Stderr = d.output
	if err := cmd.Start(); err != nil {
		t.Fatalf("start artemisd: %v", err)
	}
	d.cmd = cmd
	d.done = make(chan struct{})
	go func() {
		d.waitErr = cmd.Wait()
		close(d.done)
	}()

	deadline := time.Now().Add(25 * time.Second)
	for {
		if !d.alive() {
			t.Fatalf("artemisd exited before serving:\n%s", d.output.String())
		}
		if api, err := tryOpenDaemonAPI(d.stateDir); err == nil {
			var list struct {
				Items []json.RawMessage `json:"items"`
			}
			if api.do("GET", "/api/v1/sessions", nil, &list) == nil {
				d.api = api
				return
			}
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			t.Fatalf("timed out waiting for artemisd to serve its API:\n%s", d.output.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (d *mobileDaemon) stopGraceful() {
	if !d.alive() {
		return
	}
	_ = d.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-d.done:
	case <-time.After(10 * time.Second):
		_ = d.cmd.Process.Kill()
		<-d.done
	}
}

func tryOpenDaemonAPI(stateDir string) (*daemonAPI, error) {
	raw, err := os.ReadFile(filepath.Join(stateDir, "server.json"))
	if err != nil {
		return nil, err
	}
	var endpoint daemonEndpoint
	if err := json.Unmarshal(raw, &endpoint); err != nil || endpoint.Endpoint == "" {
		return nil, errors.New("server.json incomplete")
	}
	token, err := os.ReadFile(filepath.Join(stateDir, "local-token"))
	if err != nil {
		return nil, err
	}
	return &daemonAPI{
		base:  endpoint.Endpoint,
		token: strings.TrimSpace(string(token)),
		client: &http.Client{
			Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
			Timeout:   15 * time.Second,
		},
	}, nil
}

func startMobile(t *testing.T, opts mobileOptions) *mobileFixture {
	t.Helper()
	tmp, err := os.MkdirTemp("", "mob-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	f := &appFixture{t: t, dir: tmp, home: filepath.Join(tmp, "home")}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("preserving mobile e2e directory for inspection: %s", tmp)
			return
		}
		_ = os.RemoveAll(tmp)
	})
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
	f.configDir = filepath.Join(userConfigDirFor(f.home, f.envDirs[0]), "artemis")
	f.socket = filepath.Join(tmp, "m.sock")
	f.workspace = filepath.Join(tmp, "workspace")
	f.bin = filepath.Join(binDir, "artemis-mobile")

	mf := &mobileFixture{
		appFixture: f,
		mobileDataDir: filepath.Join(
			userConfigDirFor(f.home, f.envDirs[0]), "artemis", "mobile"),
		secretsPath: filepath.Join(tmp, "secrets.json"),
	}

	// Daemons are registered for cleanup before the app, so LIFO stops the
	// app first and every daemon second; stopApp also runs on its own.
	d := startMobileDaemon(t, f, opts.stub, opts.stubFailAll, opts.stubTitle, opts.config, opts.effortLevels)
	mf.primary = d
	mf.daemons = append(mf.daemons, d)
	f.api = d.api
	f.stub = d.stub
	f.stateDir = d.stateDir

	if len(opts.workspaceFiles) > 0 {
		if err := writeFiles(f.workspace, opts.workspaceFiles); err != nil {
			t.Fatal(err)
		}
		if opts.gitInit {
			if out, err := gitCommitDir(f.workspace); err != nil {
				t.Fatalf("git seed the workspace: %v\n%s", err, out)
			}
		}
		if !opts.noWorkspace {
			d.workspace = d.api.createWorkspace(f.workspace)
			f.workspaceID = d.workspace.ID
		}
	}

	secrets := clientcore.NewFileTokenStore(mf.secretsPath)
	if !opts.unpaired {
		entry, pairLink := preseedPairedServer(t, mf.mobileDataDir, secrets, d.api, "")
		mf.primaryServerID = entry.ID
		mf.pairLink = pairLink
	}

	// Registered before launch so a failed dial still stops the app.
	t.Cleanup(func() {
		stopMobileFixture(mf)
	})
	mf.launchApp(opts.windowSize)
	if !opts.unpaired {
		mf.waitServerAttached(30 * time.Second)
	}
	return mf
}

func preseedPairedServer(t *testing.T, mobileDataDir string, secrets clientcore.TokenStore, api *daemonAPI, name string) (clientcore.ServerEntry, string) {
	t.Helper()
	pairLink := mintDirectPairLink(t, api)
	payload, err := clientkit.ParsePairLink(pairLink)
	if err != nil {
		t.Fatalf("parse pair link: %v", err)
	}
	claim, err := clientkit.ClaimPair(payload, clientkit.LocalDeviceInfo(clientkit.KindMobile))
	if err != nil {
		t.Fatalf("claim pair link: %v", err)
	}
	entryName := clientkit.PairedServerName(payload, claim)
	if name != "" {
		entryName = name
	}
	entry := clientcore.ServerEntry{
		ID:       payload.Fingerprint,
		Name:     entryName,
		Endpoint: clientkit.TrimEndpoint(payload.Endpoint),
		Pin:      payload.Fingerprint,
		DeviceID: clientcore.ParseID(claim.DeviceID),
		Link:     clientcore.LinkDirect,
	}
	if err := os.MkdirAll(mobileDataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	registry, err := clientcore.OpenRegistry(filepath.Join(mobileDataDir, "registry.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.Put(entry); err != nil {
		t.Fatalf("store registry entry: %v", err)
	}
	if err := secrets.Put(entry.ID, claim.Token); err != nil {
		t.Fatalf("store device token: %v", err)
	}
	return entry, pairLink
}

func mintDirectPairLink(t *testing.T, api *daemonAPI) string {
	t.Helper()
	var grant struct {
		Code     string `json:"code"`
		PairLink string `json:"pairLink"`
	}
	if err := api.do("POST", "/api/v1/pair", map[string]any{"link": "direct"}, &grant); err != nil {
		t.Fatalf("mint pairing link: %v", err)
	}
	if grant.PairLink == "" {
		t.Fatal("daemon returned no pairLink in its pairing grant")
	}
	return grant.PairLink
}

func (mf *mobileFixture) appEnv(windowSize string) []string {
	extra := []string{
		"MYGO_AUTOMATION=" + mf.socket,
		"MYGO_LOCALE=en",
		"ARTEMIS_SECRETS_FILE=" + mf.secretsPath,
	}
	if windowSize != "" {
		extra = append(extra, "ARTEMIS_MOBILE_WINDOW_SIZE="+windowSize)
	}
	return isolatedChildEnv(mf.home, mf.dir, mf.envDirs, extra...)
}

func (mf *mobileFixture) launchApp(windowSize string) {
	f := mf.appFixture
	// Close the previous launch's client before dialing the new socket.
	if f.client != nil {
		_ = f.client.conn.Close()
	}
	f.launch(mf.bin, mf.appEnv(windowSize))
	f.winID = int(waitForWindow(f.t, f.client, f.done, &f.waitErr, "Artemis", 25*time.Second).ID)
}

// relaunchApp hard-stops the running window process and starts a fresh
// artemis-mobile over the same files, testing durable state recovery.
func (mf *mobileFixture) relaunchApp(windowSize string) {
	f := mf.appFixture
	if len(f.procs) > 0 {
		last := f.procs[len(f.procs)-1]
		_ = last.cmd.Process.Kill()
		select {
		case <-last.done:
		case <-time.After(5 * time.Second):
			f.t.Fatal("old mobile process did not exit after Kill")
		}
	}
	mf.launchApp(windowSize)
}

func stopMobileFixture(mf *mobileFixture) {
	f := mf.appFixture
	f.t.Helper()
	if f.t.Failed() {
		if f.client != nil && f.winID != 0 {
			f.dumpEvidence()
		}
		crashPath := filepath.Join(f.home, "Library", "Logs", "artemis-mobile", "crash.log")
		if raw, err := os.ReadFile(crashPath); err == nil && len(raw) > 0 {
			tail := raw
			if len(tail) > 5000 {
				tail = tail[len(tail)-5000:]
			}
			f.t.Logf("mobile native crash.log tail:\n%s", string(tail))
		}
	}
	// Artemis's mobile shell has no desktop File > Quit menu on every host;
	// terminate each tracked process directly and close its socket.
	for _, p := range f.procs {
		select {
		case <-p.done:
		default:
			_ = p.cmd.Process.Kill()
			select {
			case <-p.done:
			case <-time.After(5 * time.Second):
			}
		}
		if p.client != nil {
			_ = p.client.conn.Close()
		}
	}
}

func (mf *mobileFixture) waitServerAttached(timeout time.Duration) {
	mf.t.Helper()
	// The workspaces page renders project rows once the paired server's
	// initial sync lands; an unreachable server shows its name on the tile
	// switcher but no workspace list. With no workspaces the Tasks card and
	// Projects section still render.
	mf.waitTree(timeout, "the paired server to sync its workspace page", func(s *treeSnapshot) bool {
		return s.byKey("tasks-row") != nil && s.byKey("workspaces-add") != nil
	})
}

// pairViaUI drives Settings > Servers > Add a server > Paste a pairing link
// from the root of the phone shell and confirms the probe's identity card.
func (mf *mobileFixture) pairViaUI(pairLink string) {
	mf.t.Helper()
	mf.openSettingsCategory("servers")
	mf.pressMenuButton("servers-add", "Paste a pairing link")
	mf.waitTree(10*time.Second, "the paste sheet to open", func(s *treeSnapshot) bool {
		return s.byKey("paste-link") != nil
	})
	mf.typeInto("paste-link", pairLink)
	mf.press("paste-connect")
	mf.waitTree(15*time.Second, "the probe's confirm step", func(s *treeSnapshot) bool {
		return s.byKey("paste-confirm") != nil
	})
	mf.press("paste-confirm")
	mf.waitTree(20*time.Second, "the pairing to complete", func(s *treeSnapshot) bool {
		return s.byKey("paste-close") != nil
	})
	mf.press("paste-close")
	mf.waitTree(5*time.Second, "the paste sheet to close", func(s *treeSnapshot) bool {
		return s.byKey("paste-link") == nil
	})
	// Leave the settings stack back on the Sessions tab's workspace page.
	mf.goSessionsRoot()
	mf.waitTree(10*time.Second, "the paired server after UI pairing", func(s *treeSnapshot) bool {
		return s.byKey("tasks-row") != nil && s.byKey("workspaces-add") != nil
	})
}

func (mf *mobileFixture) openSettingsCategory(key string) {
	mf.t.Helper()
	mf.selectBottomTab("Settings")
	// The settings stack survives tab switches: pop any open category page
	// back to the category list before pushing the requested one.
	for i := 0; i < 3; i++ {
		s := mf.client.tree(mf.winID)
		if s.byKey("settings-cat-"+key) != nil {
			break
		}
		if s.byKey("settings-back") != nil {
			mf.press("settings-back")
		} else {
			break
		}
	}
	mf.waitTree(10*time.Second, "the settings list", func(s *treeSnapshot) bool {
		return s.byKey("settings-cat-"+key) != nil
	})
	mf.press("settings-cat-" + key)
}

func (mf *mobileFixture) selectBottomTab(label string) {
	mf.t.Helper()
	mf.waitTree(10*time.Second, "bottom tab "+label, func(s *treeSnapshot) bool {
		return s.byRole("tab", label) != nil
	})
	f := mf.appFixture
	s := f.client.tree(f.winID)
	tab := s.byRole("tab", label)
	f.pressNode(tab)
}

func (mf *mobileFixture) goSessionsRoot() {
	mf.t.Helper()
	// Pop pushed pages first: they hide the bottom destination bar.
popLoop:
	for i := 0; i < 5; i++ {
		s := mf.client.tree(mf.winID)
		if s.byRole("tab", "Sessions") != nil {
			break
		}
		switch {
		case s.byKey("session-back") != nil:
			mf.press("session-back")
		case s.byKey("draft-back") != nil:
			mf.press("draft-back")
		case s.byKey("sessions-back") != nil:
			mf.press("sessions-back")
		default:
			break popLoop
		}
	}
	mf.selectBottomTab("Sessions")
	for i := 0; i < 3; i++ {
		s := mf.client.tree(mf.winID)
		if s.byKey("workspaces-switch") != nil {
			return
		}
		if s.byKey("sessions-back") != nil {
			mf.press("sessions-back")
		} else {
			break
		}
	}
	mf.waitTree(10*time.Second, "the workspace list root", func(s *treeSnapshot) bool {
		return s.byKey("workspaces-switch") != nil
	})
}

// openMenuNode opens a row or tile's bottom action sheet through the
// hardware-keyboard parity path (Shift+F10 on the focused element). MyGo's
// finger long-press pipeline only links on phone OSes, so real-window macOS
// suites drive the same sheets through LIST-04's keyboard route.
func (mf *mobileFixture) openMenuNode(n *treeNode) {
	mf.t.Helper()
	mf.client.actID(mf.winID, n.ID, "scrollIntoView")
	mf.settle()
	fresh := mf.client.tree(mf.winID).find(func(x *treeNode) bool { return x.ID == n.ID })
	if fresh != nil {
		n = fresh
	}
	mf.client.actID(mf.winID, n.ID, "focus")
	mf.settle()
	mf.client.rawInput(mf.winID, inputEvent{Type: "key", Key: "Shift+F10"})
	mf.settle()
}

func (mf *mobileFixture) openMenuKey(key string) {
	mf.t.Helper()
	n := mf.client.tree(mf.winID).byKey(key)
	if n == nil {
		mf.t.Fatalf("no element with key %q to open a menu for\n%s", key, mf.client.tree(mf.winID).summarize(100))
	}
	mf.openMenuNode(n)
}

func (mf *mobileFixture) openMenuLabel(label string) {
	mf.t.Helper()
	n := mf.client.tree(mf.winID).byLabel(label)
	if n == nil {
		mf.t.Fatalf("no element with label %q to open a menu for\n%s", label, mf.client.tree(mf.winID).summarize(100))
	}
	mf.openMenuNode(n)
}

// tapAt sends a pointer tap at window content coordinates (sheet scrims,
// dismissal outside cards).
func (mf *mobileFixture) tapAt(x, y float64) {
	mf.t.Helper()
	mf.client.rawInput(mf.winID, inputEvent{Type: "click", X: x, Y: y})
	mf.settle()
}

// chooseAction taps a bottom-sheet action row by its label inside the
// topmost dialog, retrying until that row closes its sheet. Only rows with
// MobileActionSheet's integer element keys match, so a following confirm
// dialog's same-labelled button is never mistaken for the sheet row.
func (mf *mobileFixture) chooseAction(label string) {
	mf.t.Helper()
	pressAndWaitM(mf, "action row "+label, 12*time.Second, func(s *treeSnapshot) bool {
		return actionRowButton(s, label) == nil
	}, func() {
		if n := actionRowButton(mf.client.tree(mf.winID), label); n != nil {
			mf.tapNode(n)
		}
	})
}

func actionRowButton(s *treeSnapshot, label string) *treeNode {
	for i := range s.Nodes {
		n := &s.Nodes[i]
		if n.Role != "button" || n.Label != label {
			continue
		}
		if _, err := strconv.Atoi(n.keyString); err == nil {
			return n
		}
	}
	return nil
}

// dialogButton finds a button of the label inside the last dialog in the
// tree, falling back to any button with that label.
func dialogButton(s *treeSnapshot, label string) *treeNode {
	var lastDialog *treeNode
	for i := range s.Nodes {
		if s.Nodes[i].Role == "dialog" || s.Nodes[i].Role == "alertDialog" {
			lastDialog = &s.Nodes[i]
		}
	}
	if lastDialog == nil {
		return s.byRole("button", label)
	}
	inside := map[nodeID]bool{lastDialog.ID: true}
	for i := range s.Nodes {
		if inside[s.Nodes[i].Parent] {
			inside[s.Nodes[i].ID] = true
		}
	}
	for i := range s.Nodes {
		n := &s.Nodes[i]
		if inside[n.ID] && n.ID != lastDialog.ID && n.Role == "button" && n.Label == label {
			return n
		}
	}
	return nil
}

// pressAndWaitM presses (usually a button) until pred holds on a fresh
// tree, re-reading the tree between rounds so entrance animations and busy
// frames cannot drop the only attempt.
func pressAndWaitM(mf *mobileFixture, what string, timeout time.Duration, pred func(*treeSnapshot) bool, press func()) *treeSnapshot {
	mf.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if s := mf.client.tree(mf.winID); pred(s) {
			return s
		}
		press()
		if mf.waitTreeOk(600*time.Millisecond, pred) {
			return mf.client.tree(mf.winID)
		}
		if time.Now().After(deadline) {
			mf.t.Fatalf("timed out after %s waiting for %s\n%s", timeout, what, mf.client.tree(mf.winID).summarize(120))
		}
	}
}

func (mf *mobileFixture) openWorkspaceByName(name string) {
	mf.t.Helper()
	label := "Workspace " + name
	mf.waitTree(15*time.Second, "workspace row "+name, func(s *treeSnapshot) bool {
		return s.byLabel(label) != nil
	})
	mf.pressNode(mf.client.tree(mf.winID).byLabel(label))
	mf.waitTree(10*time.Second, "session list of "+name, func(s *treeSnapshot) bool {
		return s.byKey("sessions-new") != nil
	})
}

func (mf *mobileFixture) openNewDraft() {
	mf.t.Helper()
	mf.press("sessions-new")
	mf.waitTree(10*time.Second, "draft page", func(s *treeSnapshot) bool {
		return s.byKey("draft-back") != nil
	})
}

func (mf *mobileFixture) openSessionByTitle(title string) {
	mf.t.Helper()
	label := "Session " + title
	mf.waitTree(15*time.Second, "session row "+title, func(s *treeSnapshot) bool {
		return s.byLabel(label) != nil
	})
	mf.pressNode(mf.client.tree(mf.winID).byLabel(label))
	mf.waitTree(10*time.Second, "session page for "+title, func(s *treeSnapshot) bool {
		return s.byKey("session-back") != nil
	})
}

func (mf *mobileFixture) sendPrompt(text string) {
	mf.t.Helper()
	mf.waitTree(15*time.Second, "composer editor", func(s *treeSnapshot) bool {
		return s.byRolePrefix("textField", "Message the agent") != nil
	})
	mf.typeComposer(text)
	mf.press("primary-send")
}

func (mf *mobileFixture) sessionIDsList() []string {
	mf.t.Helper()
	var list struct {
		Items []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		} `json:"items"`
	}
	if err := mf.primary.api.do("GET", "/api/v1/sessions", nil, &list); err != nil {
		mf.t.Fatalf("list sessions: %v", err)
	}
	out := make([]string, 0, len(list.Items))
	for _, item := range list.Items {
		out = append(out, item.ID)
	}
	return out
}

func (mf *mobileFixture) peerDaemon(stubTurns []stubTurn) *mobileDaemon {
	mf.t.Helper()
	d := startMobileDaemon(mf.t, mf.appFixture, stubTurns, false, "", "")
	mf.daemons = append(mf.daemons, d)
	return d
}

// setField replaces a keyed input's text, following the inner setValue node
// when the key sits on a wrapper (search fields, custom editor wells).
func (mf *mobileFixture) setField(key, text string) {
	mf.t.Helper()
	s := mf.client.tree(mf.winID)
	node := s.byKey(key)
	if node == nil {
		mf.t.Fatalf("no element with key %q to setValue\n%s", key, s.summarize(120))
	}
	chosen := node
	if !hasAction(chosen, "setValue") {
		for _, sub := range s.subtreeOf(key) {
			if hasAction(sub, "setValue") {
				chosen = sub
				break
			}
		}
	}
	mf.client.actIDText(mf.winID, chosen.ID, "setValue", text)
	mf.settle()
}

func hasAction(n *treeNode, action string) bool {
	for _, a := range n.Actions {
		if a == action {
			return true
		}
	}
	return false
}

// tapNode sends a pointer tap at a node's center bounds (option rows and
// list items whose activation lives on pointer clicks).
func (mf *mobileFixture) tapNode(n *treeNode) {
	mf.t.Helper()
	if n == nil {
		mf.t.Fatal("tapNode on nil node")
	}
	mf.tapAt(n.Bounds.X+n.Bounds.Width/2, n.Bounds.Y+n.Bounds.Height/2)
}
