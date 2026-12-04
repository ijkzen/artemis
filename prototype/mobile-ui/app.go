// PROTOTYPE — throwaway feasibility spike, not production code.
//
// Question (wayfinder ticket #28): does the mobile UI spec (#16) hold on
// MyGo v0.11.1 beyond what #23 already proved? The phone shell, the approval
// sheet, composer/IME, QR + deep-link pairing, secrets, lifecycle and the
// tablet shell are exercised here.
//
// Everything is in memory except the pairing registry and the token, which
// the spike persists to test M6. The local HTTPS server is throwaway too.
package main

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/camera"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

type serverEntry struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Link    string `json:"link"`
	Status  string `json:"status"`
	Pending int    `json:"pending"`
}

type approval struct {
	ID       string   `json:"id"`
	Kind     string   `json:"kind"` // "approval" or "question"
	Tool     string   `json:"tool"`
	Summary  string   `json:"summary"`
	Options  []string `json:"options,omitempty"`
	Required bool     `json:"required"`
	Pending  bool     `json:"pending"`
	Winner   string   `json:"winner,omitempty"`
}

type savedState struct {
	Path    string `json:"path"`
	Server  int    `json:"server"`
	Draft   string `json:"draft"`
	LastID  int64  `json:"lastID"`
	Session string `json:"session"`
}

type pairState struct {
	Raw      string      `json:"raw"`
	Endpoint string      `json:"endpoint"`
	Code     string      `json:"code"`
	FP       string      `json:"fp"`
	PV       string      `json:"pv"`
	Meta     *serverMeta `json:"meta,omitempty"`
	Err      string      `json:"err,omitempty"`
	Paired   bool        `json:"paired"`
	TokenLen int         `json:"tokenLen"`
}

type app struct {
	started    time.Time
	firstFrame bool

	win, settingsWin, tabletWin *mygo.Window
	tabs                        *mygo.Tabs
	router, settingsRouter      ui.Router
	tabIndex                    int

	width, height float32
	shell         string
	tabletSearch  string
	tabletShown   bool

	servers    []serverEntry
	active     int
	switchOpen bool

	// session
	wsID, sessionID string
	md              markdown.Options
	messages        []string
	streamText      string
	draft           string
	composerNote    string
	composing       bool

	approvals     []*approval
	approvalOpen  bool
	approvalIndex int

	detailsOpen bool
	detailsTab  int

	// sync
	status     string
	connected  bool
	events     int
	reconnects int
	lastID     int64
	syncNote   string

	// lifecycle
	lifecycle     string
	resumeAt      time.Time
	resumePending bool

	// pairing
	pair       *pairState
	cam        *camera.Camera
	camErr     string
	pendingURL string
	pushedWin  *mygo.Window

	// upload / picker
	uploadPct  float64
	uploadNote string
	lastPick   string

	// secrets
	secretNote   string
	registryNote string

	// notification
	notifNote string

	// debug
	heapMB   float64
	logNote  string
	ready    bool
	restored savedState

	settingsOpen bool
	settingsSub  string

	mu     sync.Mutex
	cancel chan struct{}
}

var a *app

func pendingCount(list []*approval) int {
	n := 0
	for _, ap := range list {
		if ap.Pending {
			n++
		}
	}
	return n
}

func (a *app) activeServer() serverEntry {
	if a.active < 0 || a.active >= len(a.servers) {
		return serverEntry{Name: "no server", Status: "unreachable"}
	}
	return a.servers[a.active]
}

func (a *app) pending() int { return pendingCount(a.approvals) }

func (a *app) syncBadges() {
	if a.tabs == nil {
		return
	}
	n := a.pending()
	a.tabs.SetBadge(0, "")
	if n > 0 {
		a.tabs.SetBadge(0, strconv.Itoa(n))
	}
}

// noteSize picks the shell by width and switches windows when it changes.
// It runs on the main thread, inside a view build.
func (a *app) noteSize(c *ui.Context) {
	w, h := c.Size()
	a.width, a.height = w, h
	shell := "phone"
	if w >= 900 {
		shell = "tablet"
	}
	if shell == a.shell {
		return
	}
	first := a.shell == ""
	a.shell = shell
	log.Printf("SPIKE shell %s width=%.0f height=%.0f first=%v", shell, w, h, first)
	if shell == "tablet" {
		if !a.tabletShown {
			a.tabletShown = true
			go func() {
				time.Sleep(120 * time.Millisecond)
				if a.tabletWin != nil {
					a.tabletWin.Show()
				}
			}()
		}
		// #16 §4: if Android's portrait lock also covers tablets, undo it
		// once the tablet shell is visible.
		if runtime.GOOS == "android" {
			mygo.SetOrientations(mygo.OrientationAny)
		}
	} else if a.tabletShown {
		a.tabletShown = false
		go func() {
			time.Sleep(120 * time.Millisecond)
			if a.tabs != nil {
				a.tabs.Select(0)
			}
		}()
	}
}

// phoneRoot is the Sessions tab's content. A ui.Router belongs to one
// window, so the tablet window has a view of its own (tabletRoot) that
// never touches a.router.
func (a *app) phoneRoot(c *ui.Context) {
	if !a.firstFrame {
		a.firstFrame = true
		log.Printf("SPIKE first-frame ms=%d", time.Since(a.started).Milliseconds())
	}
	a.noteSize(c)
	a.phoneShell(c)
}

// tabletRoot is the tablet window's content. At phone widths it is not
// shown: noteSize brings the tabs window back instead.
func (a *app) tabletRoot(c *ui.Context) {
	a.noteSize(c)
	if a.width >= 900 {
		a.tabletShell(c)
		return
	}
	ui.Text(c, "").Padding(0)
}

// ---------------- lifecycle ----------------

func (a *app) setup() {
	a.win = mygo.NewWindow(mygo.WindowOptions{
		Title:   "Sessions",
		Content: ui.View(a.phoneRoot),
		Hidden:  true,
	})
	a.settingsWin = mygo.NewWindow(mygo.WindowOptions{
		Title:   "Settings",
		Content: ui.View(a.settingsView),
		Hidden:  true,
	})
	a.tabletWin = mygo.NewWindow(mygo.WindowOptions{
		Title:   "Artemis",
		Content: ui.View(a.tabletRoot),
		Hidden:  true,
	})
	tabs, err := mygo.NewTabs(
		mygo.TabItem{Title: "Sessions", Symbol: "bubble.left.and.bubble.right", Icon: tabIcon(false), Window: a.win},
		mygo.TabItem{Title: "Settings", Symbol: "gearshape", Icon: tabIcon(true), Window: a.settingsWin},
	)
	if err != nil {
		log.Fatalf("SPIKE tabs: %v", err)
	}
	a.tabs = tabs
	a.ready = true
	log.Printf("SPIKE ready ms=%d", time.Since(a.started).Milliseconds())

	// Apply what the system kept when it ended the app in the background.
	if a.restored.Path != "" {
		if a.restored.Server >= 0 && a.restored.Server < len(a.servers) {
			a.active = a.restored.Server
		}
		a.draft = a.restored.Draft
		a.lastID = a.restored.LastID
		if a.restored.Session != "" {
			a.sessionID = a.restored.Session
		}
		if a.restored.Path != "/" {
			a.router.Push(a.restored.Path)
		}
		log.Printf("SPIKE restored path=%q server=%d draft=%d lastID=%d", a.restored.Path, a.active, len(a.draft), a.lastID)
	}

	a.checkSecret()
	a.connect()

	if a.pendingURL != "" {
		u := a.pendingURL
		a.pendingURL = ""
		a.handlePairURL(u, true)
	}
}

func (a *app) checkSecret() {
	v, err := mygo.Secrets.Get(secretKey)
	if err != nil {
		if err == mygo.ErrSecretNotFound {
			log.Printf("SPIKE secret absent")
			return
		}
		log.Printf("SPIKE secret error=%v", err)
		return
	}
	log.Printf("SPIKE secret present bytes=%d", len(v))
}

func (a *app) onSaveState() []byte {
	s := savedState{
		Path:    a.router.Location(),
		Server:  a.active,
		Draft:   a.draft,
		LastID:  a.lastID,
		Session: a.sessionID,
	}
	if s.Path == "" {
		s.Path = "/"
	}
	b, _ := json.Marshal(s)
	log.Printf("SPIKE save-state path=%q draft=%d lastID=%d", s.Path, len(s.Draft), s.LastID)
	return b
}

func (a *app) onSuspend() {
	log.Printf("SPIKE lifecycle suspend")
	a.win.Update(func() {
		a.lifecycle = "suspend"
		a.disconnect()
	})
}

func (a *app) onResume() {
	log.Printf("SPIKE lifecycle resume")
	a.win.Update(func() {
		a.lifecycle = "resume"
		a.resumeAt = time.Now()
		a.resumePending = true
		a.connect()
	})
}

func (a *app) onMemoryWarning() {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	log.Printf("SPIKE memory-warning heap=%dKB goroutines=%d", ms.HeapAlloc/1024, runtime.NumGoroutine())
	a.win.Update(func() { a.logNote = fmt.Sprintf("memory warning · heap %.1f MB", float64(ms.HeapAlloc)/(1<<20)) })
}

func (a *app) onOpenURL(u string) {
	log.Printf("SPIKE deep-link %s", u)
	if !a.ready {
		a.pendingURL = u
		return
	}
	a.win.Update(func() {
		if !strings.HasPrefix(u, "artemis://") && !strings.HasPrefix(u, "artemis-spike://") {
			a.logNote = "Unsupported link"
			return
		}
		if !a.switchOpen {
			a.router.Push("/pairing")
		}
		a.handlePairURL(u, false)
	})
}

// ---------------- data dir / registry ----------------

const secretKey = "spike-server-token"

type registryEntry struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Endpoint string `json:"endpoint"`
	Link     string `json:"link"`
	TokenKey string `json:"tokenKey"`
}

type registryFile struct {
	Version int             `json:"version"`
	Servers []registryEntry `json:"servers"`
}

func (a *app) userDataDir() string {
	dir, err := mygo.App.Path(mygo.PathUserData)
	if err != nil {
		return os.TempDir()
	}
	return dir
}

func (a *app) registryPath() string {
	return filepath.Join(a.userDataDir(), "registry.json")
}

func (a *app) saveRegistry(e registryEntry) error {
	b := registryFile{Version: 1, Servers: []registryEntry{e}}
	data, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	p := a.registryPath()
	if err := os.WriteFile(p, data, 0o600); err != nil {
		return err
	}
	if err := os.Chmod(p, 0o600); err != nil {
		return err
	}
	fi, err := os.Stat(p)
	if err != nil {
		return err
	}
	a.registryNote = fmt.Sprintf("%s mode=%#o bytes=%d", filepath.Base(p), fi.Mode().Perm(), fi.Size())
	log.Printf("SPIKE registry path=%s mode=%#o bytes=%d", p, fi.Mode().Perm(), fi.Size())
	return nil
}

// ---------------- misc ----------------

func defaultServerURL() string {
	if runtime.GOOS == "android" {
		return "https://10.0.2.2:8443"
	}
	return "https://127.0.0.1:8443"
}

func main() {
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	log.Printf("SPIKE main start goos=%s goarch=%s", runtime.GOOS, runtime.GOARCH)

	a = &app{
		started: time.Now(),
		servers: []serverEntry{
			{ID: "srv-a", Name: "Studio Mac", Link: "relay", Status: "live"},
			{ID: "srv-b", Name: "Build Box", Link: "direct", Status: "connecting"},
			{ID: "srv-c", Name: "Old Laptop", Link: "relay", Status: "unreachable"},
		},
		active:    0,
		sessionID: "s1",
		wsID:      "ws1",
		status:    "starting",
		md:        markdown.Options{},
		lastPick:  "",
		approvals: nil,
		resumeAt:  time.Time{},
	}

	mygo.App.OnSaveState(a.onSaveState)
	mygo.App.OnOpenURL(a.onOpenURL)
	mygo.App.OnActivate(func(visible bool) {
		log.Printf("SPIKE lifecycle activate visible=%v", visible)
		if a.win != nil {
			a.win.Update(func() { a.lifecycle = fmt.Sprintf("activate visible=%v", visible) })
		}
	})
	mygo.Power.OnSuspend(a.onSuspend)
	mygo.Power.OnResume(a.onResume)
	mygo.App.OnMemoryWarning(a.onMemoryWarning)

	mygo.App.WhenReady(func() {
		a.setup()
	})

	// Heap sampler: the UI's idle number and the M9 log.
	go func() {
		var ms runtime.MemStats
		for {
			time.Sleep(5 * time.Second)
			runtime.ReadMemStats(&ms)
			mb := float64(ms.HeapAlloc) / (1 << 20)
			if a.win != nil {
				a.win.Update(func() { a.heapMB = mb })
			}
			log.Printf("SPIKE heap alloc=%dKB sys=%dKB goroutines=%d", ms.HeapAlloc/1024, ms.Sys/1024, runtime.NumGoroutine())
		}
	}()

	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
