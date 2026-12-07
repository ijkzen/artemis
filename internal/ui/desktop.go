package ui

import (
	"context"
	"errors"
	"fmt"
	"log"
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
	// Secrets stores the servers' device tokens outside the registry. Nil
	// uses the platform's credential store; tests inject a memory store.
	Secrets clientcore.TokenStore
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

	// shownSession and shownRevision mirror what the transcript last
	// rendered: a session change or a core revision bump replaces the rows.
	shownSession  string
	shownRevision uint64

	// paging is the shell's side of the transcript's load-earlier paging,
	// in rows of the open session's projection. The view builds and the
	// pages load on the UI thread alone.
	paging transcriptPaging

	// agents and models are the composer sources' data: the built-in
	// profiles and the server's merged catalog, fetched once the
	// attachment is live. The config's injections win when present.
	agents []AgentOption
	models []ModelOption

	// commands are the slash menu's entries per workspace, fetched over the
	// commands endpoint once a focused session names its workspace, and
	// commandsTried marks the workspaces a fetch was attempted for so a
	// view rebuild does not loop. The config's injection wins when present.
	commands      map[string][]SlashCommand
	commandsTried map[string]bool

	// settingsNav is the Settings window's selected category, and addServer
	// its add form: memory-only, the token never reaching disk except
	// through the secret store. The form's fields are owned by the UI thread
	// — the text inputs write through their pointers — so the add worker
	// only leaves a note here for the view to apply on its next build.
	settingsNav   int
	addServer     addServerForm
	addServerDone bool
	addServerErr  string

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
// The servers the user added — remote or manually started local ones —
// attach from the registry, and the app reopens where the user was.
func (d *Desktop) Start(ctx context.Context) error {
	d.startMu.Lock()
	if d.started {
		d.startMu.Unlock()
		return nil
	}
	d.started = true
	d.startMu.Unlock()

	if d.cfg.Managed.Binary != "" {
		d.managed = NewManagedServer(d.cfg.Managed)
		if err := d.managed.Start(ctx); err != nil {
			return err
		}
		if err := d.attachManaged(); err != nil {
			return err
		}
	}
	d.attachRegistry()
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

// platformSecrets keeps device tokens in the platform's credential store
// (GLOSSARY: Device token — the client stores the value in the platform
// secret store; the registry never carries it). Where there is no store,
// reads and writes fail and the server must be paired again.
type platformSecrets struct{}

func (platformSecrets) Get(serverID string) (string, bool) {
	token, err := mygo.Secrets.Get(deviceSecretKey(serverID))
	if err != nil {
		return "", false
	}
	return string(token), true
}

func (platformSecrets) Put(serverID, token string) error {
	return mygo.Secrets.Set(deviceSecretKey(serverID), []byte(token))
}

func (platformSecrets) Delete(serverID string) error {
	return mygo.Secrets.Delete(deviceSecretKey(serverID))
}

// deviceSecretKey names one server's token in the store.
func deviceSecretKey(serverID string) string {
	return "artemis-server-" + serverID
}

// secrets returns the device-token store: the injected one, or the
// platform's credential store.
func (d *Desktop) secrets() clientcore.TokenStore {
	if d.cfg.Secrets != nil {
		return d.cfg.Secrets
	}
	return platformSecrets{}
}

// attachRegistry attaches every server the registry carries — a remote
// server or a manually started local one the user added, each over its
// pinned direct link with its device token. A server that fails to attach
// stays in the registry; its connection's own state machine reports the
// reason in the rail.
func (d *Desktop) attachRegistry() {
	for _, entry := range d.registry.Servers() {
		if _, err := d.core.Server(entry.ID); err == nil {
			continue // already attached this launch
		}
		if _, err := d.attachEntry(entry); err != nil {
			log.Printf("ui: attach %s: %v", entry.Name, err)
			continue
		}
		d.setServerName(entry.ID, entry.Name)
	}
}

// attachEntry wires one registry entry into the core: pinned TLS, the
// entry's device token from the secret store, and the link kind it was
// paired with.
func (d *Desktop) attachEntry(entry clientcore.ServerEntry) (*clientcore.ServerCore, error) {
	pin, err := clientcore.ParsePin(entry.Pin)
	if err != nil {
		return nil, err
	}
	cfg := clientkit.ConnectionConfig{
		Endpoint:  entry.Endpoint,
		Pin:       pin,
		Tokens:    clientcore.TokenSourceFor(d.secrets(), entry.ID),
		Link:      entry.Link,
		UserAgent: "artemis-desktop/" + version.Version,
	}
	server, err := d.core.Attach(entry.ID, cfg)
	if err != nil {
		return nil, err
	}
	if err := server.Connection().Connect(); err != nil {
		d.core.Detach(entry.ID)
		return nil, err
	}
	return server, nil
}

// AddServerSpec is one server the user adds: a named direct link to an
// endpoint, pinned to its certificate fingerprint, authorized by a device
// token. The pairing flow that issues the token is the settings ticket's
// scope; the pasted form is how the shell attaches to an existing server
// meanwhile.
type AddServerSpec struct {
	// Name is the user-visible label.
	Name string
	// Endpoint is the server's HTTPS base URL.
	Endpoint string
	// Pin is the canonical `sha256:…` certificate fingerprint. The
	// connection refuses a direct link without one.
	Pin string
	// Token is the device token the server issued the client.
	Token string
}

// AddServer adds a server to the registry and attaches to it. The entry's
// stable ID is the pin: the server's identity, kept when the endpoint
// changes. Adding an attached server again replaces its entry and
// reattaches it.
func (d *Desktop) AddServer(spec AddServerSpec) (string, error) {
	if spec.Token == "" {
		return "", errors.New("ui: a device token is required")
	}
	if _, err := clientcore.ParsePin(spec.Pin); err != nil {
		return "", fmt.Errorf("ui: %w", err)
	}
	// ParsePin is strict about the canonical form, so the pin is the
	// canonical fingerprint the registry keys on.
	fingerprint := spec.Pin
	if err := d.registry.Put(clientcore.ServerEntry{
		ID:       fingerprint,
		Name:     spec.Name,
		Endpoint: spec.Endpoint,
		Pin:      fingerprint,
		Link:     clientcore.LinkDirect,
	}); err != nil {
		return "", err
	}
	if err := d.secrets().Put(fingerprint, spec.Token); err != nil {
		return "", fmt.Errorf("ui: store the device token: %w", err)
	}
	if _, err := d.core.Server(fingerprint); err == nil {
		d.core.Detach(fingerprint)
	}
	if _, err := d.attachEntry(clientcore.ServerEntry{
		ID: fingerprint, Name: spec.Name, Endpoint: spec.Endpoint,
		Pin: fingerprint, Link: clientcore.LinkDirect,
	}); err != nil {
		return "", err
	}
	d.setServerName(fingerprint, spec.Name)
	return fingerprint, nil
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
		Commands:   d.commandsSource,
		Agents:     d.agentsSource,
		Models:     d.modelsSource,
		ApplyModel: d.applyModel,
		ApplyAgent: d.applyAgent,
		Agent:      d.liveAgent,
		CanSend:    d.canSend,
	}
}

// commandsSource is the slash menu's entries: the injected source, or the
// focused session's workspace commands fetched over the server's commands
// endpoint — the same catalog a prompt's `/<command ID>` expands through.
func (d *Desktop) commandsSource() []SlashCommand {
	if d.cfg.Commands != nil {
		return d.cfg.Commands()
	}
	_, proj, ok := d.activeSession()
	if !ok {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.commands[string(proj.Session.WorkspaceID)]
}

// refreshCommands fetches one workspace's commands for the slash menu, once
// per workspace. An unreachable listing closes the menu until a later
// session switch retries the workspace; the menu itself stays closed for a
// workspace whose fetch has not landed.
func (d *Desktop) refreshCommands(workspace clientcore.ID) {
	if d.cfg.Commands != nil || workspace == "" {
		return
	}
	d.mu.Lock()
	tried := d.commandsTried[string(workspace)]
	serverID := d.activeServerID
	d.mu.Unlock()
	if tried {
		return
	}
	server, err := d.core.Server(serverID)
	if err != nil {
		return
	}
	go func() {
		list, err := server.Connection().ListCommands(context.Background(), workspace)
		if err != nil {
			d.onMain(func() {
				d.mu.Lock()
				delete(d.commandsTried, string(workspace))
				d.mu.Unlock()
			})
			return
		}
		options := make([]SlashCommand, 0, len(list.Items))
		for _, item := range list.Items {
			options = append(options, SlashCommand{
				ID:          item.ID,
				Title:       item.ID,
				Description: item.Description.Or(""),
			})
		}
		d.onMain(func() {
			d.mu.Lock()
			if d.commands == nil {
				d.commands = map[string][]SlashCommand{}
			}
			d.commands[string(workspace)] = options
			d.mu.Unlock()
		})
	}()
}

// agentsSource is the agent picker's profiles: the injected source, or the
// shell's list of the server's built-in profiles.
func (d *Desktop) agentsSource() []AgentOption {
	if d.cfg.Agents != nil {
		return d.cfg.Agents()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.agents
}

// modelsSource is the model picker's catalog: the injected source, or the
// list the shell fetched from the server.
func (d *Desktop) modelsSource() []ModelOption {
	if d.cfg.Models != nil {
		return d.cfg.Models()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.models
}

// liveAgent is the open session's running agent profile.
func (d *Desktop) liveAgent() string {
	_, proj, ok := d.activeSession()
	if !ok {
		return ""
	}
	if agent, ok := proj.Session.AgentID.Get(); ok {
		return agent
	}
	return ""
}

// canSend reports whether a send has somewhere to go.
func (d *Desktop) canSend() bool {
	_, _, ok := d.activeSession()
	return ok
}

// wireComposerSources feeds the composer's pickers with the shell's own
// data: the built-in agent profiles at once, and the server's merged
// catalog over GET /api/v1/models. It runs once the attachment is live.
func (d *Desktop) wireComposerSources() {
	d.mu.Lock()
	d.agents = builtinAgents()
	d.mu.Unlock()
	server, _, ok := d.activeServer()
	if !ok {
		return
	}
	go func() {
		list, err := server.Connection().Models(context.Background())
		if err != nil {
			// An unreachable catalog leaves the picker on the injected
			// source or empty; the next build still shows the truth.
			return
		}
		options := make([]ModelOption, 0, len(list.Models))
		for _, model := range list.Models {
			options = append(options, ModelOption{Reference: model.ID, Title: model.Name})
		}
		d.onMain(func() {
			d.mu.Lock()
			d.models = options
			d.mu.Unlock()
		})
	}()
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

// applyAgent applies one agent profile to the open session. The session's
// agent event the server appends is the truth the picker shows; a running
// execution keeps the profile it pinned at the turn's start.
func (d *Desktop) applyAgent(agent string) {
	server, session, ok := d.activeSession()
	if !ok {
		return
	}
	go func() {
		_, _ = server.Connection().UpdateSession(context.Background(),
			session.Session.ID, clientcore.UpdateSessionAgent(agent))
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

// hasActiveExecutionLocked reports whether any session runs, focused or
// not: a session's summary stays busy while an execution is open, and the
// summary list covers every session the server carries. It runs with mu
// held.
func (d *Desktop) hasActiveExecutionLocked() bool {
	for _, serverID := range d.core.Servers() {
		server, err := d.core.Server(serverID)
		if err != nil {
			continue
		}
		for _, summary := range server.Summaries() {
			if string(summary.Status) == "busy" {
				return true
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
// signals are coalesced, so a burst repaints once. A shell without a
// managed child — an attach-only desktop — subscribes to the core alone.
func (d *Desktop) subscribe() {
	coreSignals, cancelCore := d.core.Subscribe()
	go func() {
		defer cancelCore()
		for range coreSignals {
			d.onMain(func() {})
		}
	}()
	if d.managed == nil {
		return
	}
	managedSignals, cancelManaged := d.managed.Subscribe()
	go func() {
		defer cancelManaged()
		for range managedSignals {
			d.onMain(func() {})
		}
	}()
}
