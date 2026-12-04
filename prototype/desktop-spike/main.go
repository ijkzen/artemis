// Artemis desktop feasibility spike (PROTOTYPE, throwaway).
//
// Ticket #25: prove the MyGo v0.11.1 standard-component stack for the
// desktop client. No Onevra, no third-party UI library.
package main

import (
	"flag"
	"fmt"
	"log"
	"runtime"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/command"
	"github.com/egoist/mygo/ui/markdown"
)

var smoke = flag.Bool("smoke", false, "log startup state and quit after two seconds")

type serverInfo struct{ name, status string }

type sessionInfo struct {
	title  string
	status string
	child  bool
}

type workspaceInfo struct {
	name     string
	sessions []sessionInfo
}

type app struct {
	win *mygo.Window

	page           int
	servers        []serverInfo
	activeServer   int
	workspaces     []workspaceInfo
	activeSession  int
	search         string
	rightTab       int
	rightOpen      bool
	terminalOpen   bool
	approvalOpen   bool
	approvalTool   string
	approvalDetail string
	approvalResult string

	// P2: transcript.
	turns      []*turn
	turnSeq    int
	streaming  bool
	list       ui.ListState
	md         markdown.Options
	frameTimes []time.Duration
	streamStop chan struct{}
	p2Requests int

	// P3: composer.
	draft     string
	sent      []string
	steer     bool
	composing bool

	// P4: OS integration.
	lastURL     string
	keepRunning func()
	tray        *mygo.Tray
	notifOK     bool
	notifResult string
	quitting    bool
	pair        *pairLink
	pairErr     string

	// P2 frame pacing.
	lastView time.Time

	// P5: managed server.
	managed *managedSupervisor

	// P6: provider editor.
	provider providerForm

	// P7: terminal.
	term *terminalPane

	// P8: theme, locale, accessibility.
	themeSource mygo.ThemeSource
	locale      string

	// Command palette (P1).
	palette  command.State
	commands []command.Item
}

func newApp() *app {
	a := &app{
		servers: []serverInfo{
			{name: "local", status: "live"},
			{name: "buildbox", status: "connecting"},
			{name: "laptop", status: "unreachable"},
		},
		workspaces: []workspaceInfo{
			{name: "artemis", sessions: []sessionInfo{
				{title: "Spike harness", status: "running"},
				{title: "Protocol v1 review", status: "idle"},
				{title: "Relay tests", status: "approval", child: true},
			}},
			{name: "mygo", sessions: []sessionInfo{
				{title: "Terminal plugin", status: "idle"},
				{title: "IME bug", status: "failed"},
			}},
		},
		rightOpen:   true,
		rightTab:    0,
		themeSource: mygo.ThemeSystem,
		locale:      "en",
	}
	a.md.Reveal = &markdown.Reveal{Unit: markdown.ByWord}
	a.provider = newProviderForm()
	a.palette = command.State{Label: "Commands"}
	titles := append([]string{"P1 · Stack parity and shell"}, spikeTitles...)
	for i, title := range titles {
		a.commands = append(a.commands, command.Item{
			ID:       fmt.Sprintf("p%d", i+1),
			Title:    title,
			Keywords: "spike wayfinder desktop",
		})
	}
	a.resetTranscript()
	return a
}

func main() {
	flag.Parse()
	a := newApp()
	if !mygo.App.RequestSingleInstanceLock() {
		return
	}
	if err := mygo.App.RegisterURLScheme("artemis-dev"); err != nil {
		log.Printf("spike: register url scheme: %v", err)
	}
	mygo.App.OnSecondInstance(func(args []string, _ string) {
		a.handleArgs(args)
		a.show()
	})
	mygo.App.OnOpenURL(func(u string) {
		a.handleURL(u)
		a.show()
	})
	mygo.App.WhenReady(a.start)
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}

func (a *app) start() {
	a.win = mygo.NewWindow(mygo.WindowOptions{
		Title:     "Artemis Desktop Spike",
		Width:     1280,
		Height:    820,
		MinWidth:  960,
		MinHeight: 620,
		StateKey:  "spike-main",
		Content:   ui.View(a.view),
	})
	a.win.OnClose(func(e *mygo.CloseEvent) {
		if !a.quitting {
			e.PreventDefault()
			a.win.Hide()
		}
	})
	mygo.App.OnActivate(func(bool) { a.show() })
	a.applyMenu()
	a.notifOK = mygo.NotificationsSupported()
	a.applyTray()
	log.Printf("spike: ready %s/%s notifications=%v tray=%v", runtime.GOOS, runtime.GOARCH, a.notifOK, a.tray != nil)
	if *smoke {
		time.AfterFunc(2*time.Second, func() {
			a.quitting = true
			mygo.App.Quit()
		})
	}
}

func (a *app) show() {
	if a.win != nil {
		a.win.Show()
	}
}

func (a *app) handleURL(u string) {
	a.lastURL = u
	p, err := parsePairLink(u)
	a.pair = p
	if err != nil {
		a.pairErr = err.Error()
	} else {
		a.pairErr = ""
	}
	a.page = 4
	if a.win != nil {
		a.win.Update(func() {})
	}
}

func (a *app) handleArgs(args []string) {
	for _, arg := range args {
		if strings.HasPrefix(arg, "artemis-dev://") {
			a.handleURL(arg)
		}
	}
}

func (a *app) setKeepRunning(on bool) {
	if on && a.keepRunning == nil {
		a.keepRunning = mygo.Power.KeepRunning("Artemis spike stream active")
	}
	if !on && a.keepRunning != nil {
		a.keepRunning()
		a.keepRunning = nil
	}
}

func (a *app) applyMenu() {
	mygo.App.SetMenu(mygo.NewMenu([]*mygo.MenuItem{
		{Role: mygo.RoleAppMenu},
		{Label: "File", Submenu: []*mygo.MenuItem{
			{Label: "New Session", Accelerator: "CmdOrCtrl+N", Click: func(*mygo.MenuItem, *mygo.Window) { a.page = 2 }},
			{Label: "Settings…", Accelerator: "CmdOrCtrl+,", Click: func(*mygo.MenuItem, *mygo.Window) { a.page = 7 }},
			{Type: mygo.MenuItemSeparator},
			{Label: "Command Palette", Accelerator: "CmdOrCtrl+K", Click: func(*mygo.MenuItem, *mygo.Window) { a.page = 0 }},
		}},
		{Label: "View", Submenu: []*mygo.MenuItem{
			{Label: "Toggle Right Panel", Accelerator: "CmdOrCtrl+Shift+E", Click: func(*mygo.MenuItem, *mygo.Window) { a.rightOpen = !a.rightOpen }},
			{Label: "Toggle Terminal", Accelerator: "CmdOrCtrl+`", Click: func(*mygo.MenuItem, *mygo.Window) { a.terminalOpen = !a.terminalOpen }},
		}},
		{Role: mygo.RoleEditMenu},
		{Role: mygo.RoleWindowMenu},
	}))
}

func (a *app) applyTray() {
	menu := mygo.NewMenu([]*mygo.MenuItem{
		{Label: "Open Artemis", Click: func(*mygo.MenuItem, *mygo.Window) { a.show() }},
		{Label: "Approvals…", Click: func(*mygo.MenuItem, *mygo.Window) {
			a.approvalOpen = true
			a.show()
		}},
		{Type: mygo.MenuItemSeparator},
		{Label: "Quit Artemis", Click: func(*mygo.MenuItem, *mygo.Window) {
			a.quitting = true
			mygo.App.Quit()
		}},
	})
	tray, err := mygo.NewTray(mygo.TrayOptions{
		ID:             "spike",
		Icon:           trayIcon(),
		IconIsTemplate: true,
		ToolTip:        "Artemis desktop spike",
		Menu:           menu,
	})
	if err != nil {
		log.Printf("spike: tray: %v", err)
		return
	}
	a.tray = tray
}
