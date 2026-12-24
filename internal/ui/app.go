package ui

import (
	"context"
	"log"
	"runtime"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// trafficLightDiameter is the macOS window controls' own height, used to
// place the close button's top-left corner (TrafficLightPosition) so the
// group centers on the shell's header band and reads as part of it.
const trafficLightDiameter = 14

// secretsForRun honors the ARTEMIS_SECRETS_FILE override: a process that
// names a file keeps its device tokens there instead of the platform
// credential store, so automated suites never touch the keychain. Every
// normal run leaves the platform store in place (ADR-0013).
func secretsForRun() clientcore.TokenStore {
	store, ok := clientcore.SecretsFileFromEnv()
	if !ok {
		return nil
	}
	return store
}

// desktopWindowChrome returns the desktop window's title bar options. macOS
// hides the system title bar so the header and the sidebar run to the top
// edge, with the traffic lights floating over the sidebar's top band;
// Windows and Linux keep their system title bars, whose window buttons the
// header's actions would otherwise sit under.
func desktopWindowChrome() (mygo.TitleBarStyle, *mygo.Point) {
	if runtime.GOOS != "darwin" {
		return mygo.TitleBarDefault, nil
	}
	return mygo.TitleBarHidden, &mygo.Point{
		X: 16,
		Y: (headerHeight - trafficLightDiameter) / 2,
	}
}

// Run runs the desktop app: the single-instance lock, the main window, the
// tray, and the lifecycle. It returns when the app quits.
func Run(managed ManagedConfig) error {
	if !mygo.App.RequestSingleInstanceLock() {
		// A second launch hands its command line to the first one; it
		// attaches there, never spawning a duplicate server.
		return nil
	}
	if err := mygo.App.RegisterURLScheme("artemis"); err != nil {
		log.Printf("ui: register the artemis URL scheme: %v", err)
	}
	d, err := NewDesktop(DesktopConfig{
		Managed: managed,
		Secrets: secretsForRun(),
	})
	if err != nil {
		return err
	}
	mygo.App.OnSecondInstance(func([]string, string) {
		d.showWindow()
	})
	// The artemis://pair deep links: validated before any network call, and
	// confirmed on a screen of their own before anything is stored.
	mygo.App.OnOpenURL(func(link string) {
		d.handleDeepLink(link)
	})
	// A notification's click opens the app and routes to the session the
	// intent was about — even one from an earlier run.
	mygo.App.OnNotificationClick(func(id string) {
		intent, ok := intentOfID(id)
		if !ok {
			d.showWindow()
			return
		}
		d.routeNotification(intent)
	})
	mygo.App.OnBeforeQuit(d.handleBeforeQuit)
	mygo.App.OnQuitCanceled(d.handleQuitCanceled)
	mygo.App.WhenReady(func() { d.startApp() })
	return mygo.App.Run()
}

// startApp is the app's ready path: the data plane comes up first, then
// the windows and the tray. The theme follows the system appearance, and
// the app carries its own light and dark values on top of it.
func (d *Desktop) startApp() {
	ctx := context.Background()
	if err := d.Start(ctx); err != nil {
		log.Printf("ui: start the desktop: %v", err)
		// The shell still opens: an unreachable server is a display state,
		// not a dead window.
	}
	d.subscribe()
	d.wireComposerSources()
	d.watchAttention()
	titleBarStyle, trafficLights := desktopWindowChrome()
	d.win = mygo.NewWindow(mygo.WindowOptions{
		Title:                "Artemis",
		Width:                1280,
		Height:               820,
		MinWidth:             960,
		MinHeight:            620,
		StateKey:             "artemis-main",
		TitleBarStyle:        titleBarStyle,
		TrafficLightPosition: trafficLights,
		Content:              ui.View(d.view),
	})
	// A drop anywhere in the window attaches, as the reference treats the
	// whole conversation surface as the drop target.
	d.win.OnFileDrop(func(e *mygo.FileDropEvent) {
		if len(e.Paths) == 0 {
			return
		}
		d.onMain(func() { d.attachPaths(e.Paths, d.composerAttachments()) })
	})
	// The app's main loop is up: the native clipboard reads answer now.
	d.clipboardReady = true
	// The window's focus is the core's foreground: a focused foreground
	// session never fires an attention intent, per NOT-01 — notifications
	// wait for the window to lose focus. The hide-to-tray path counts as
	// leaving the foreground even where hiding does not blur, because the
	// tray is exactly where notifications must reach the user.
	d.win.OnFocus(func() { d.windowFocusChanged(true) })
	d.win.OnBlur(func() { d.windowFocusChanged(false) })
	d.win.OnHide(func() { d.windowFocusChanged(false) })
	// Closing the window hides to tray. Quitting from anywhere else — Dock
	// Quit, the app menu's Quit / Cmd+Q, AppleScript quit, SIGTERM — goes
	// through mygo.App's quit sequence, which calls OnBeforeQuit first and
	// then closes windows through OnClose.
	d.win.OnClose(d.handleWindowClose)
	d.applyMenu()
	d.applyTray()
	// A deep link that arrived before the window existed opens its screen
	// now.
	d.mu.Lock()
	pending := d.pairConfirm != nil
	d.mu.Unlock()
	if pending {
		d.openPairWindow()
	}
	mygo.App.OnActivate(func(bool) { d.showWindow() })
	d.win.Show()
}

// showWindow reveals the main window, the way activation, the tray, and a
// second launch do.
func (d *Desktop) showWindow() {
	if d.win != nil {
		d.win.Show()
	}
}

// applyMenu installs the app menu with the shell's accelerators.
func (d *Desktop) applyMenu() {
	mygo.App.SetMenu(mygo.NewMenu([]*mygo.MenuItem{
		{Role: mygo.RoleAppMenu},
		{Label: msgNow("app.menu.file", nil), Submenu: []*mygo.MenuItem{
			{Label: msgNow("shell.newSession", nil), Accelerator: "CmdOrCtrl+N", Click: func(*mygo.MenuItem, *mygo.Window) {
				d.createDefaultSession()
			}},
			{Label: msgNow("shell.addProject", nil), Accelerator: "CmdOrCtrl+O", Click: func(*mygo.MenuItem, *mygo.Window) {
				d.quickAddWorkspace()
			}},
			{Type: mygo.MenuItemSeparator},
			{Label: msgNow("app.menu.settings", nil), Accelerator: "CmdOrCtrl+,", Click: func(*mygo.MenuItem, *mygo.Window) {
				d.openSettings()
				d.onMain(func() {})
			}},
		}},
		{Label: msgNow("app.menu.view", nil), Submenu: []*mygo.MenuItem{
			{Label: msgNow("app.menu.toggleSidebar", nil), Accelerator: "CmdOrCtrl+Shift+B", Click: func(*mygo.MenuItem, *mygo.Window) {
				d.toggleSidebar()
				d.onMain(func() {})
			}},
			{Label: msgNow("shell.togglePanel", nil), Accelerator: "CmdOrCtrl+Alt+B", Click: func(*mygo.MenuItem, *mygo.Window) {
				d.togglePane()
				d.onMain(func() {})
			}},
			{Label: msgNow("shell.toggleTerminal", nil), Accelerator: "CmdOrCtrl+J", Click: func(*mygo.MenuItem, *mygo.Window) {
				d.toggleTerminalPanel()
				d.onMain(func() {})
			}},
		}},
		{Role: mygo.RoleEditMenu},
		{Role: mygo.RoleWindowMenu},
	}))
}

// applyTray installs the tray: status, pending asks, open, quit. Click-only
// menus; notification bodies never carry content.
func (d *Desktop) applyTray() {
	menu := mygo.NewMenu([]*mygo.MenuItem{
		{Label: msgNow("notify.trayOpen", nil), Click: func(*mygo.MenuItem, *mygo.Window) { d.showWindow() }},
		{Label: msgNow("app.menu.settings", nil), Click: func(*mygo.MenuItem, *mygo.Window) {
			// The Settings page lives in the main window, so the tray's
			// entry reveals it first.
			d.showWindow()
			d.openSettings()
			d.onMain(func() {})
		}},
		{Type: mygo.MenuItemSeparator},
		{Label: msgNow("app.menu.quit", nil), Click: func(*mygo.MenuItem, *mygo.Window) { mygo.App.Quit() }},
	})
	tray, err := mygo.NewTray(mygo.TrayOptions{
		ID:             "artemis",
		Icon:           trayIcon(),
		IconIsTemplate: true,
		ToolTip:        msgNow("app.tray.tooltip", nil),
		Menu:           menu,
	})
	if err != nil {
		log.Printf("ui: tray: %v", err)
		return
	}
	d.mu.Lock()
	d.tray = tray
	d.mu.Unlock()
}

// setTrayWaiting mirrors what waits for the user in the tray's title: the
// count of live attention intents, empty when nothing waits.
func (d *Desktop) setTrayWaiting(count int) {
	d.mu.Lock()
	tray := d.tray
	d.mu.Unlock()
	if tray == nil {
		return
	}
	if count > 0 {
		tray.SetTitle(itoa(count))
	} else {
		tray.SetTitle("")
	}
}

// handleWindowClose hides the main window to the tray on a plain close
// request, and lets it close when the app is quitting.
func (d *Desktop) handleWindowClose(e *mygo.CloseEvent) {
	d.mu.Lock()
	quitting := d.quitting
	d.mu.Unlock()
	if !quitting {
		e.PreventDefault()
		if d.win != nil {
			d.win.Hide()
		}
	}
}

// handleBeforeQuit hooks Desktop.Quit (active-execution confirmation, core
// close, managed child stop) into mygo.App's quit sequence so every quit
// request — Dock Quit, Cmd+Q / the app menu's Quit, AppleScript quit,
// SIGTERM, and the tray's Quit — runs the same checks and cleanup and is
// allowed to close the windows afterward. A declined quit prevents the
// sequence before any window closes.
func (d *Desktop) handleBeforeQuit(e *mygo.QuitEvent) {
	if e.SessionEnding {
		// OS session end cannot be canceled and must not show dialogs.
		d.mu.Lock()
		d.quitting = true
		d.mu.Unlock()
		d.finishQuit()
		return
	}
	d.Quit()
	d.mu.Lock()
	quitting := d.quitting
	d.mu.Unlock()
	if !quitting {
		e.PreventDefault()
	}
}

// handleQuitCanceled resets Desktop.quitting when a quit sequence it
// entered is canceled after OnBeforeQuit, so closing the window keeps
// hiding to tray and the next quit runs the checks again.
func (d *Desktop) handleQuitCanceled() {
	d.mu.Lock()
	d.quitting = false
	d.mu.Unlock()
}

// trayIcon draws the 32×32 template mark the menu bar tints: a black round
// square with a notch, so the mark reads as an A.
func trayIcon() []byte {
	return trayIconPNG()
}
