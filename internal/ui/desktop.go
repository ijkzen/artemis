package ui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/egoist/mygo"

	"github.com/ijkzen/artemis/internal/auth"
	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/version"
)

// DefaultDesktopPaths returns the desktop's own files: the registry, the
// navigation save state, and the managed child's state directory, under the
// platform's per-user application data directory. A manually started
// server's state directory is never shared with the managed child's.
func DefaultDesktopPaths() (registry, saveState, serverState string, err error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", "", "", fmt.Errorf("ui: locate the desktop data directory: %w", err)
	}
	home := filepath.Join(base, "artemis", "desktop")
	return filepath.Join(home, "registry.json"),
		filepath.Join(home, "savestate.json"),
		filepath.Join(home, "server"),
		nil
}

// DesktopConfig configures the desktop shell.
type DesktopConfig struct {
	// RegistryPath and SaveStatePath name the desktop's two durable files.
	// Defaults come from DefaultDesktopPaths.
	RegistryPath  string
	SaveStatePath string
	// Managed is the managed child's configuration. An empty Binary skips
	// the managed child entirely (tests attach their own server).
	Managed ManagedConfig
	// TokenForManaged reads the managed child's local token. The default
	// reads <state>/local-token, the file the server secures.
	TokenForManaged func() (string, error)
	// PickFiles replaces the attachment file picker (tests inject).
	PickFiles func() ([]AttachedFile, error)
	// Commands, Agents, and Models feed the composer's pickers.
	Commands func() []SlashCommand
	Agents   func() []AgentOption
	Models   func() []ModelOption
	// ConfirmQuit asks the user before an exit that would interrupt work.
	// Nil uses the app's dialog.
	ConfirmQuit func() bool
}

// Desktop is the desktop client shell: one memory-only client core, the
// managed child, the one main window, the singleton Settings window, and a
// tray. It never resumes work, never persists a draft, and treats the
// server as the only source of truth: conversations, drafts, and scroll
// positions live in memory alone.
type Desktop struct {
	cfg       DesktopConfig
	core      *clientcore.Core
	registry  *clientcore.Registry
	saveState *clientcore.SaveStateFile
	managed   *ManagedServer

	win      *mygo.Window
	settings *mygo.Window

	transcript *transcript
	composer   *composer

	// nav is the shell's navigation. The view builds on the UI thread and
	// the lifecycle calls come from hooks and goroutines, so mu guards it.
	mu              sync.Mutex
	filter          string
	rightOpen       bool
	rightTab        int
	terminalOpen    bool
	quitting        bool
	activeServerID  string
	activeSessionID string
	serverNames     map[string]string

	// shownSession and shownWatermark mirror what the transcript last
	// rendered, so a projection's fresh read replaces the rows once.
	shownSession   string
	shownWatermark int64

	started bool
	startMu sync.Mutex
}

// NewDesktop builds the shell without starting anything.
func NewDesktop(cfg DesktopConfig) (*Desktop, error) {
	if cfg.RegistryPath == "" || cfg.SaveStatePath == "" {
		registry, saveState, _, err := DefaultDesktopPaths()
		if err != nil {
			return nil, err
		}
		if cfg.RegistryPath == "" {
			cfg.RegistryPath = registry
		}
		if cfg.SaveStatePath == "" {
			cfg.SaveStatePath = saveState
		}
	}
	d := &Desktop{
		cfg:        cfg,
		transcript: newTranscript(),
		composer:   newComposer(),
		rightOpen:  true,
	}
	registry, err := clientcore.OpenRegistry(d.cfg.RegistryPath)
	if err != nil {
		return nil, err
	}
	d.registry = registry
	saveState, err := clientcore.OpenSaveState(d.cfg.SaveStatePath)
	if err != nil {
		return nil, err
	}
	d.saveState = saveState
	d.core = clientcore.NewCore(clientcore.CoreConfig{})
	d.composer.actions = d.composerActions()
	return d, nil
}

// Core exposes the shell's client core.
func (d *Desktop) Core() *clientcore.Core { return d.core }

// Managed exposes the managed child's supervisor.
func (d *Desktop) Managed() *ManagedServer { return d.managed }

// Start brings the shell's data plane up: the managed child (when
// configured) and, once it or an existing instance is healthy, the core
// attachment over loopback with the local token and the discovered pin.
func (d *Desktop) Start(ctx context.Context) error {
	d.startMu.Lock()
	if d.started {
		d.startMu.Unlock()
		return nil
	}
	d.started = true
	d.startMu.Unlock()

	if d.cfg.Managed.Binary == "" {
		return nil
	}
	d.managed = NewManagedServer(d.cfg.Managed)
	if err := d.managed.Start(ctx); err != nil {
		return err
	}
	if err := d.attachManaged(); err != nil {
		return err
	}
	d.restoreNavigation()
	return nil
}

// attachManaged wires the healthy managed child, or the instance this
// launch attached to, into the core: pinned TLS from the discovery
// fingerprint, the state directory's local token, and the managed link.
// The server's stable identity is its certificate fingerprint, so the
// registry entry keeps its key when the endpoint changes.
func (d *Desktop) attachManaged() error {
	endpoint := d.managed.Endpoint()
	fingerprint := d.managed.Fingerprint()
	if endpoint == "" || fingerprint == "" {
		return errors.New("ui: the managed server did not report its endpoint")
	}
	pin, err := clientcore.ParsePin(fingerprint)
	if err != nil {
		return err
	}
	token, err := d.managedToken()
	if err != nil {
		return err
	}
	server, err := d.core.Attach(fingerprint, clientkit.ConnectionConfig{
		Endpoint:  endpoint,
		Pin:       pin,
		Tokens:    clientcore.StaticTokenSource(token),
		Link:      clientcore.LinkManaged,
		UserAgent: "artemis-desktop/" + version.Version,
	})
	if err != nil {
		return fmt.Errorf("ui: attach the managed server: %w", err)
	}
	if err := server.Connection().Connect(); err != nil {
		return err
	}
	d.mu.Lock()
	d.activeServerID = fingerprint
	if d.serverNames == nil {
		d.serverNames = map[string]string{}
	}
	d.serverNames[fingerprint] = "Local server"
	d.mu.Unlock()
	// The managed server is where the user was; navigation only.
	state := d.saveState.State()
	state.Server = fingerprint
	_ = d.saveState.Set(state)
	return nil
}

// managedToken reads the managed child's local token. The token is never
// logged or persisted by the shell.
func (d *Desktop) managedToken() (string, error) {
	if d.cfg.TokenForManaged != nil {
		return d.cfg.TokenForManaged()
	}
	data, err := os.ReadFile(filepath.Join(d.cfg.Managed.StateDir, auth.LocalTokenFile))
	if err != nil {
		return "", fmt.Errorf("ui: read the managed server's local token: %w", err)
	}
	token := string(data)
	if token == "" {
		return "", errors.New("ui: the managed server's local token file is empty")
	}
	return token, nil
}

// restoreNavigation reopens where the user was: the saved server and
// session — navigation only, never conversation.
func (d *Desktop) restoreNavigation() {
	state := d.saveState.State()
	if state.Server == "" {
		return
	}
	server, err := d.core.Server(state.Server)
	if err != nil {
		return
	}
	d.mu.Lock()
	d.activeServerID = state.Server
	if state.Session != "" {
		d.activeSessionID = string(state.Session)
	}
	session := d.activeSessionID
	d.mu.Unlock()
	if session != "" {
		_ = server.SetFocus(clientcore.IDs(clientcore.ParseID(session)))
	}
}

// composerActions wires the composer to the shell's calls.
func (d *Desktop) composerActions() ComposerActions {
	return ComposerActions{
		Send:       d.sendPrompt,
		Stop:       d.interrupt,
		Attach:     d.attachFiles,
		Commands:   d.cfg.Commands,
		Agents:     d.cfg.Agents,
		Models:     d.cfg.Models,
		ApplyModel: d.applyModel,
	}
}

// sendPrompt admits one prompt through the optimistic overlay and releases
// the composer when the send settles.
func (d *Desktop) sendPrompt(text string, delivery clientcore.InboxDelivery, refs []clientcore.AttachmentRef) {
	server, session, ok := d.activeSession()
	if !ok {
		return
	}
	result := server.SendPrompt(context.Background(), session.Session.ID, clientcore.PromptInput{
		Text:        text,
		Delivery:    delivery,
		Attachments: refs,
	})
	go func() {
		<-result
		d.onMain(func() { d.composer.sending = false })
	}()
}

// interrupt stops the active session's execution.
func (d *Desktop) interrupt() {
	server, session, ok := d.activeSession()
	if !ok {
		return
	}
	go func() {
		_ = server.Interrupt(context.Background(), session.Session.ID)
	}()
}

// attachFiles opens the picker and uploads every chosen file, so a chip is
// a real attachment reference before it shows.
func (d *Desktop) attachFiles() ([]AttachedFile, error) {
	if d.cfg.PickFiles != nil {
		return d.cfg.PickFiles()
	}
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Title:    "Attach files",
		Multiple: true,
	})
	if err != nil {
		return nil, err
	}
	server, session, ok := d.activeSession()
	if !ok {
		return nil, errors.New("ui: no session is open to attach to")
	}
	conn := server.Connection()
	files := make([]AttachedFile, 0, len(paths))
	for _, path := range paths {
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		attachment, err := conn.UploadAttachment(context.Background(), session.Session.ID,
			filepath.Base(path), "", file)
		_ = file.Close()
		if err != nil {
			return nil, err
		}
		files = append(files, AttachedFile{
			Name: attachment.Filename,
			Ref:  clientcore.AttachmentRef{AttachmentID: attachment.ID},
		})
	}
	return files, nil
}

// applyModel applies one model selection to the open session. A refusal
// clears the picker: the session's model never lies.
func (d *Desktop) applyModel(reference string) {
	server, session, ok := d.activeSession()
	if !ok || reference == "" {
		return
	}
	go func() {
		_, err := server.Connection().UpdateSession(context.Background(),
			session.Session.ID, clientcore.UpdateSessionModel(reference))
		if err != nil {
			d.onMain(func() { d.composer.model = "" })
		}
	}()
}

// createSession opens a session in a workspace and focuses it.
func (d *Desktop) createSession(workspace string) {
	server, serverID, ok := d.activeServer()
	if !ok {
		return
	}
	go func() {
		session, err := server.Connection().CreateSession(context.Background(),
			clientcore.CreateSessionIn(clientcore.ParseID(workspace), ""))
		if err != nil {
			return
		}
		d.onMain(func() {
			d.mu.Lock()
			d.activeServerID = serverID
			d.activeSessionID = string(session.ID)
			d.mu.Unlock()
			_ = server.SetFocus(clientcore.IDs(session.ID))
			d.saveNavigation()
		})
	}()
}

// selectSession focuses one session: the connection syncs it and the
// content area shows its projection. The draft and per-session UI state
// stay memory-only and the composer resets with the session.
func (d *Desktop) selectSession(sessionID string) {
	server, _, ok := d.activeServer()
	if !ok {
		return
	}
	d.mu.Lock()
	d.activeSessionID = sessionID
	d.mu.Unlock()
	_ = server.SetFocus(clientcore.IDs(clientcore.ParseID(sessionID)))
	d.composer.Reset()
	d.transcript = newTranscript()
	d.saveNavigation()
}

// saveNavigation records where the user is.
func (d *Desktop) saveNavigation() {
	d.mu.Lock()
	state := clientcore.SaveState{Tab: d.saveState.State().Tab}
	state.Server = d.activeServerID
	if d.activeSessionID != "" {
		state.Session = clientcore.ParseID(d.activeSessionID)
	}
	d.mu.Unlock()
	_ = d.saveState.Set(state)
}

// activeServer returns the active attached server.
func (d *Desktop) activeServer() (*clientcore.ServerCore, string, bool) {
	d.mu.Lock()
	serverID := d.activeServerID
	d.mu.Unlock()
	if serverID == "" {
		return nil, "", false
	}
	server, err := d.core.Server(serverID)
	if err != nil {
		return nil, "", false
	}
	return server, serverID, true
}

// activeSession returns the attached server and the open session's
// projection.
func (d *Desktop) activeSession() (*clientcore.ServerCore, clientcore.SessionProjection, bool) {
	server, _, ok := d.activeServer()
	if !ok {
		return nil, clientcore.SessionProjection{}, false
	}
	d.mu.Lock()
	sessionID := d.activeSessionID
	d.mu.Unlock()
	if sessionID == "" {
		return nil, clientcore.SessionProjection{}, false
	}
	proj, ok := server.Session(clientcore.ParseID(sessionID))
	return server, proj, ok
}

// Quit ends the app: it warns about active executions first, then detaches
// the core and stops only a child this app spawned. An attached server
// keeps running.
func (d *Desktop) Quit() {
	d.mu.Lock()
	if d.quitting {
		d.mu.Unlock()
		return
	}
	d.quitting = true
	busy := d.hasActiveExecutionLocked()
	d.mu.Unlock()
	if busy && !d.confirmQuit() {
		d.mu.Lock()
		d.quitting = false
		d.mu.Unlock()
		return
	}
	_ = d.core.Close()
	if d.managed != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = d.managed.Stop(ctx)
	}
}

// confirmQuit asks the user; the injected hook wins, the dialog follows.
func (d *Desktop) confirmQuit() bool {
	if d.cfg.ConfirmQuit != nil {
		return d.cfg.ConfirmQuit()
	}
	result, err := mygo.Dialog.Message(mygo.MessageOptions{
		Title:   "Quit Artemis",
		Message: "An execution is still running. Quit and leave it to the server?",
		Buttons: []string{"Quit", "Cancel"},
	})
	if err != nil {
		return false
	}
	return result.Button == 0
}

// hasActiveExecutionLocked reports whether any focused session runs. It
// runs with mu held.
func (d *Desktop) hasActiveExecutionLocked() bool {
	for _, serverID := range d.core.Servers() {
		server, err := d.core.Server(serverID)
		if err != nil {
			continue
		}
		for _, id := range server.Focus() {
			if proj, ok := server.Session(id); ok {
				if proj.Execution != nil && string(proj.Execution.Status) == "running" {
					return true
				}
			}
		}
	}
	return false
}

// onMain runs fn on the UI thread when the window is up, and inline when
// there is none (tests drive the view without an app loop).
func (d *Desktop) onMain(fn func()) {
	if d.win != nil {
		d.win.Update(fn)
		return
	}
	fn()
}

// subscribe repaints the window on core and managed-child changes. The
// signals are coalesced, so a burst repaints once.
func (d *Desktop) subscribe() {
	coreSignals, cancelCore := d.core.Subscribe()
	managedSignals, cancelManaged := d.managed.Subscribe()
	go func() {
		defer cancelCore()
		for range coreSignals {
			d.onMain(func() {})
		}
	}()
	go func() {
		defer cancelManaged()
		for range managedSignals {
			d.onMain(func() {})
		}
	}()
}
