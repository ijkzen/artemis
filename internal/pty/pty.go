// Package pty runs the workspace-owned interactive terminals the desktop
// terminal drawer attaches to. A PTY is memory-only: it owns a child process
// group, a 2 MiB replay ring, and single-use WebSocket attach tickets. It is
// never exposed to the model as a tool.
package pty

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/ijkzen/artemis/internal/procgroup"
	"github.com/ijkzen/artemis/internal/ringbuf"
	"github.com/ijkzen/artemis/protocol"
)

// Documented PTY limits and wire sizes.
const (
	DefaultPerWorkspace = 8
	DefaultGlobal       = 16
	DefaultReplayBytes  = 2 << 20 // 2 MiB
	// AttachTTL is how long a single-use attach token stays valid.
	AttachTTL = 60 * time.Second
	// replayChunk is the maximum size of one replayed text frame.
	replayChunk = 64 << 10
	// maxInputMessage bounds one client input message.
	maxInputMessage = 1 << 20
	// subscriberQueue bounds how many live chunks a slow socket may fall
	// behind before it is closed for the client to reattach.
	subscriberQueue = 256
)

// PTY errors, matched with errors.Is.
var (
	// ErrNotFound reports a PTY that does not exist in the workspace.
	ErrNotFound = errors.New("pty: not found")
	// ErrLimit reports that a workspace or the server is at its PTY limit.
	ErrLimit = errors.New("pty: limit reached")
	// ErrExited reports input or resize after the process ended.
	ErrExited = errors.New("pty: exited")
	// ErrUnsupported reports a platform without PTY allocation.
	ErrUnsupported = errors.New("pty: unsupported on this platform")
	// ErrClosed reports a start after the manager shut down.
	ErrClosed = errors.New("pty: manager is closed")
	// ErrInvalidToken reports an expired, unknown, or already-used attach
	// token.
	ErrInvalidToken = errors.New("pty: invalid attach token")
)

// Status is a PTY's lifecycle state.
type Status string

// PTY statuses.
const (
	StatusRunning Status = "running"
	StatusExited  Status = "exited"
)

// Limits bounds a manager. The zero value uses the documented defaults.
type Limits struct {
	// PerWorkspace bounds PTYs in one workspace.
	PerWorkspace int
	// Global bounds PTYs across the server.
	Global int
	// ReplayBytes is the per-PTY replay ring.
	ReplayBytes int
}

func (l Limits) withDefaults() Limits {
	if l.PerWorkspace <= 0 {
		l.PerWorkspace = DefaultPerWorkspace
	}
	if l.Global <= 0 {
		l.Global = DefaultGlobal
	}
	if l.ReplayBytes <= 0 {
		l.ReplayBytes = DefaultReplayBytes
	}
	return l
}

// Snapshot is one PTY's observable state.
type Snapshot struct {
	ID          string
	WorkspaceID string
	SessionID   string
	Title       string
	Shell       string
	Workdir     string
	Status      Status
	Cols        int
	Rows        int
	CreatedMs   int64
	ExitedMs    int64
	ExitCode    *int
	Signal      string
}

// StartRequest is one PTY to spawn.
type StartRequest struct {
	WorkspaceID string
	SessionID   string
	Title       string
	ShellPath   string
	// ShellArgs run before the command. Interactive PTYs pass the shell's
	// interactive flags; command PTYs pass -c and the command as the last
	// argument.
	ShellArgs []string
	Workdir   string
	Env       []string
	Cols      int
	Rows      int
}

// Attach is one single-use WebSocket ticket.
type Attach struct {
	Token     string
	ExpiresAt int64
	WSPath    string
}

// Options configures a manager.
type Options struct {
	// Limits bounds PTYs. The zero value uses the defaults.
	Limits Limits
	// Logger receives lifecycle messages. Nil means slog.Default.
	Logger *slog.Logger
	// Now overrides the clock in tests.
	Now func() time.Time
}

// Manager owns every workspace's PTYs.
type Manager struct {
	limits Limits
	log    *slog.Logger
	now    func() time.Time

	mu        sync.Mutex
	terminals map[string]*terminal
	order     []string
	tickets   map[string]ticket
	closed    bool
}

// New returns a manager.
func New(opts Options) *Manager {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Manager{
		limits:    opts.Limits.withDefaults(),
		log:       opts.Logger,
		now:       opts.Now,
		terminals: map[string]*terminal{},
		tickets:   map[string]ticket{},
	}
}

// Start spawns one PTY and returns its initial snapshot.
func (m *Manager) Start(req StartRequest) (*Snapshot, error) {
	if req.WorkspaceID == "" || req.ShellPath == "" || req.Workdir == "" {
		return nil, fmt.Errorf("pty: start: incomplete request")
	}
	if req.Cols <= 0 {
		req.Cols = 80
	}
	if req.Rows <= 0 {
		req.Rows = 24
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, ErrClosed
	}
	perWorkspace, global := 0, 0
	for _, t := range m.terminals {
		global++
		if t.workspace == req.WorkspaceID {
			perWorkspace++
		}
	}
	if perWorkspace >= m.limits.PerWorkspace || global >= m.limits.Global {
		m.mu.Unlock()
		return nil, fmt.Errorf("%w: %d in the workspace, %d on the server", ErrLimit, perWorkspace, global)
	}

	process, err := spawn(req)
	if err != nil {
		m.mu.Unlock()
		return nil, err
	}
	id := protocol.NewID(protocol.PrefixPTY)
	title := req.Title
	if title == "" {
		title = filepath.Base(req.ShellPath)
	}
	s := &terminal{
		manager:   m,
		id:        id,
		workspace: req.WorkspaceID,
		sessionID: req.SessionID,
		title:     title,
		shell:     req.ShellPath,
		workdir:   req.Workdir,
		master:    process.master,
		cmd:       process.cmd,
		ring:      ringbuf.New(m.limits.ReplayBytes),
		subs:      map[*subscriber]struct{}{},
		pumpDone:  make(chan struct{}),
		done:      make(chan struct{}),
	}
	s.snap = Snapshot{
		ID: id, WorkspaceID: req.WorkspaceID, SessionID: req.SessionID,
		Title: title, Shell: req.ShellPath, Workdir: req.Workdir,
		Status: StatusRunning, Cols: req.Cols, Rows: req.Rows,
		CreatedMs: m.now().UnixMilli(),
	}
	m.terminals[id] = s
	m.order = append(m.order, id)
	m.mu.Unlock()

	go s.pump()
	go s.wait()
	m.log.Info("pty: started", "pty", id, "workspace", req.WorkspaceID)
	snapshot := s.snapshot()
	return &snapshot, nil
}

// List returns a workspace's PTYs, newest first. A non-empty sessionID
// restricts the listing to that session.
func (m *Manager) List(workspaceID, sessionID string) []Snapshot {
	m.mu.Lock()
	ids := append([]string(nil), m.order...)
	terminals := make([]*terminal, 0, len(ids))
	for i := len(ids) - 1; i >= 0; i-- {
		t := m.terminals[ids[i]]
		if t == nil || t.workspace != workspaceID {
			continue
		}
		if sessionID != "" && t.sessionID != sessionID {
			continue
		}
		terminals = append(terminals, t)
	}
	m.mu.Unlock()
	out := make([]Snapshot, 0, len(terminals))
	for _, t := range terminals {
		out = append(out, t.snapshot())
	}
	return out
}

// Get returns one PTY of a workspace.
func (m *Manager) Get(workspaceID, id string) (*Snapshot, error) {
	s := m.get(workspaceID, id)
	if s == nil {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	snapshot := s.snapshot()
	return &snapshot, nil
}

// Resize applies a terminal window size over HTTP.
func (m *Manager) Resize(workspaceID, id string, cols, rows int) error {
	if cols <= 0 || rows <= 0 {
		return fmt.Errorf("pty: resize: size must be positive")
	}
	s := m.get(workspaceID, id)
	if s == nil {
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	return s.resize(cols, rows)
}

// Delete terminates a PTY and ends attached sockets with close code 1000.
func (m *Manager) Delete(workspaceID, id string) error {
	m.mu.Lock()
	s := m.terminals[id]
	if s == nil || s.workspace != workspaceID {
		m.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	delete(m.terminals, id)
	for i, candidate := range m.order {
		if candidate == id {
			m.order = append(m.order[:i], m.order[i+1:]...)
			break
		}
	}
	m.mu.Unlock()
	s.shutdown(closeNormal)
	return nil
}

// DeleteWorkspace terminates every PTY of one workspace.
func (m *Manager) DeleteWorkspace(workspaceID string) {
	m.removeWhere(func(t *terminal) bool { return t.workspace == workspaceID })
}

// ReleaseSession clears the session association of a deleted session's PTYs.
// They stay alive because the workspace owns them.
func (m *Manager) ReleaseSession(sessionID string) {
	m.mu.Lock()
	for _, t := range m.terminals {
		if t.sessionID != sessionID {
			continue
		}
		t.sessionID = ""
		t.mu.Lock()
		t.snap.SessionID = ""
		t.mu.Unlock()
	}
	m.mu.Unlock()
}

// removeWhere forgets matching terminals and shuts them down in the
// background, so a workspace deletion does not wait on a process group.
func (m *Manager) removeWhere(match func(*terminal) bool) {
	m.mu.Lock()
	var removed []*terminal
	for id, t := range m.terminals {
		if match(t) {
			delete(m.terminals, id)
			removed = append(removed, t)
		}
	}
	if len(removed) > 0 {
		kept := m.order[:0]
		for _, id := range m.order {
			if m.terminals[id] != nil {
				kept = append(kept, id)
			}
		}
		m.order = kept
	}
	m.mu.Unlock()
	for _, t := range removed {
		go t.shutdown(closeNormal)
	}
}

// Shutdown ends every attached socket with close code 1012 and terminates the
// process groups, bounded by ctx.
func (m *Manager) Shutdown(ctx context.Context) error {
	m.mu.Lock()
	m.closed = true
	terminals := make([]*terminal, 0, len(m.terminals))
	for _, s := range m.terminals {
		terminals = append(terminals, s)
	}
	m.mu.Unlock()

	var wg sync.WaitGroup
	for _, s := range terminals {
		wg.Add(1)
		go func(s *terminal) {
			defer wg.Done()
			s.shutdown(closeShutdown)
		}(s)
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Write sends client input to the PTY.
func (m *Manager) Write(id string, p []byte) error {
	m.mu.Lock()
	s := m.terminals[id]
	m.mu.Unlock()
	if s == nil {
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	return s.write(p)
}

// Ticket issues a single-use attach token for one PTY.
func (m *Manager) Ticket(workspaceID, id string) (*Attach, error) {
	if m.get(workspaceID, id) == nil {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	token, err := newToken()
	if err != nil {
		return nil, err
	}
	expires := m.now().Add(AttachTTL)
	m.mu.Lock()
	for candidate, ticket := range m.tickets {
		if m.now().After(ticket.expiresAt) {
			delete(m.tickets, candidate)
		}
	}
	m.tickets[token] = ticket{ptyID: id, expiresAt: expires}
	m.mu.Unlock()
	return &Attach{
		Token:     token,
		ExpiresAt: expires.UnixMilli(),
		WSPath:    "/api/v1/ptys/attach?token=" + url.QueryEscape(token),
	}, nil
}

// redeem consumes an attach token. A token is valid exactly once.
func (m *Manager) redeem(token string) (string, bool) {
	if token == "" {
		return "", false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	ticket, ok := m.tickets[token]
	if !ok {
		return "", false
	}
	delete(m.tickets, token)
	if m.now().After(ticket.expiresAt) {
		return "", false
	}
	return ticket.ptyID, true
}

// terminalByID looks up a PTY regardless of workspace, for ticket redemption.
func (m *Manager) terminalByID(id string) *terminal {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.terminals[id]
}

// get looks up a PTY inside a workspace.
func (m *Manager) get(workspaceID, id string) *terminal {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.terminals[id]
	if s == nil || s.workspace != workspaceID {
		return nil
	}
	return s
}

// ticket is one outstanding attach token.
type ticket struct {
	ptyID     string
	expiresAt time.Time
}

// terminal is one PTY process and its replay ring.
type terminal struct {
	manager   *Manager
	id        string
	workspace string
	sessionID string
	title     string
	shell     string
	workdir   string
	master    *os.File
	cmd       *exec.Cmd

	mu        sync.Mutex
	snap      Snapshot
	ring      *ringbuf.Buffer
	subs      map[*subscriber]struct{}
	exited    bool
	closeCode int
	pumpDone  chan struct{}
	done      chan struct{}
}

// snapshot returns a value copy under the terminal lock.
func (s *terminal) snapshot() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snap
}

// pump reads the master until the slave closes.
func (s *terminal) pump() {
	defer close(s.pumpDone)
	buffer := make([]byte, 32<<10)
	for {
		n, err := s.master.Read(buffer)
		if n > 0 {
			s.broadcast(buffer[:n])
		}
		if err != nil {
			return
		}
	}
}

// wait records the terminal fact after the child exits and the output has
// drained.
func (s *terminal) wait() {
	waitErr := s.cmd.Wait()
	select {
	case <-s.pumpDone:
	case <-time.After(procgroup.DrainGrace):
		_ = s.master.Close()
		<-s.pumpDone
	}
	exitCode, signal := procgroup.ExitStatus(waitErr)
	s.finish(exitCode, signal, closeNormal)
}

// finish records the PTY as exited and closes attached sockets.
func (s *terminal) finish(exitCode *int, signal string, code int) {
	s.mu.Lock()
	if s.exited {
		s.mu.Unlock()
		return
	}
	s.exited = true
	s.snap.Status = StatusExited
	s.snap.ExitedMs = s.manager.now().UnixMilli()
	s.snap.ExitCode = exitCode
	s.snap.Signal = signal
	s.closeCode = code
	for sub := range s.subs {
		sub.close(code)
	}
	s.subs = map[*subscriber]struct{}{}
	s.mu.Unlock()
	_ = s.master.Close()
	close(s.done)
}

// shutdown terminates the process group, closes attachments with code, and
// waits for the terminal fact.
func (s *terminal) shutdown(code int) {
	s.mu.Lock()
	if !s.exited {
		s.closeCode = code
		for sub := range s.subs {
			sub.close(code)
		}
		s.subs = map[*subscriber]struct{}{}
	}
	command := s.cmd
	s.mu.Unlock()
	procgroup.Kill(command, procgroup.KillGrace)
	select {
	case <-s.done:
	case <-time.After(procgroup.KillGrace + time.Second):
	}
}

// broadcast appends output to the ring and fans it out to live subscribers.
func (s *terminal) broadcast(p []byte) {
	s.mu.Lock()
	_, _ = s.ring.Write(p)
	subs := make([]*subscriber, 0, len(s.subs))
	for sub := range s.subs {
		subs = append(subs, sub)
	}
	s.mu.Unlock()
	if len(subs) == 0 {
		return
	}
	chunk := append([]byte(nil), p...)
	for _, sub := range subs {
		select {
		case sub.chunks <- chunk:
		default:
			// A slow socket must not grow without bound; ending it makes the
			// client reattach with a new ticket and replay.
			s.mu.Lock()
			delete(s.subs, sub)
			s.mu.Unlock()
			sub.close(closeNormal)
		}
	}
}

// subscribe registers a live subscriber and snapshots the replay ring in one
// critical section, so no output falls between replay and live delivery.
func (s *terminal) subscribe() (sub *subscriber, replay []byte, exited bool, closeCode int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	replay = s.ring.Bytes()
	if s.exited {
		return nil, replay, true, s.closeCode
	}
	sub = &subscriber{chunks: make(chan []byte, subscriberQueue), closed: make(chan struct{})}
	s.subs[sub] = struct{}{}
	return sub, replay, false, 0
}

// unsubscribe removes a subscriber without closing the PTY.
func (s *terminal) unsubscribe(sub *subscriber) {
	if sub == nil {
		return
	}
	s.mu.Lock()
	delete(s.subs, sub)
	s.mu.Unlock()
	sub.close(0)
}

// write sends input bytes to the PTY.
func (s *terminal) write(p []byte) error {
	s.mu.Lock()
	exited := s.exited
	master := s.master
	s.mu.Unlock()
	if exited {
		return ErrExited
	}
	if _, err := master.Write(p); err != nil {
		return fmt.Errorf("pty: write: %w", err)
	}
	return nil
}

// resize applies a window size and records it.
func (s *terminal) resize(cols, rows int) error {
	s.mu.Lock()
	exited := s.exited
	master := s.master
	s.mu.Unlock()
	if exited {
		return ErrExited
	}
	if err := setSize(master, cols, rows); err != nil {
		return err
	}
	s.mu.Lock()
	s.snap.Cols, s.snap.Rows = cols, rows
	s.mu.Unlock()
	return nil
}

// subscriber is one attached socket's live queue.
type subscriber struct {
	chunks chan []byte
	closed chan struct{}
	once   sync.Once
	code   int
}

// close ends the subscriber exactly once with a WebSocket close code.
func (sub *subscriber) close(code int) {
	sub.once.Do(func() {
		sub.code = code
		close(sub.closed)
	})
}

// newToken returns a 32-byte single-use attach secret.
func newToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("pty: generate attach token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}
