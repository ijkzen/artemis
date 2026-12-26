package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
)

// managedDiscoveryFile is the discovery file the server publishes in its
// state directory (internal/daemon's server.json). The desktop reads it; it
// never writes it.
const managedDiscoveryFile = "server.json"

// The restart schedule: a crashed child comes back after 1, 2, 4, and 8
// seconds, held at 8 seconds, and no more than five restarts happen in any
// ten minutes. A child that stayed up for the stability window clears the
// schedule again.
const (
	maxRestartAttempts = 5
	stabilityWindow    = 10 * time.Minute
	maxRestartDelay    = 8 * time.Second
	defaultSpawnWait   = 10 * time.Second
	// stopGrace is how long Stop waits for the child's own graceful
	// shutdown before it kills it. The server bounds its shutdown to ten
	// seconds, so the wait matches.
	stopGrace = 10 * time.Second
	// probeTimeout bounds one health-probe request, whatever scheme the
	// endpoint uses: a server that accepts the connection but never
	// answers cannot hold a probe — and with it the supervision — open
	// past it.
	probeTimeout = 2 * time.Second
	// defaultAttachProbeInterval is how often an attached instance's health
	// is checked. The app did not spawn it, so there is no child process to
	// wait on; the health probe is the only signal that it went away, and
	// the interval trades a little loopback traffic for a prompt recovery.
	defaultAttachProbeInterval = 2 * time.Second
)

// ManagedState is the managed child's supervision state.
type ManagedState string

const (
	// ManagedIdle reports no supervision: nothing started, or a stop
	// finished.
	ManagedIdle ManagedState = "idle"
	// ManagedStarting reports a spawn in progress: the child is coming up.
	ManagedStarting ManagedState = "starting"
	// ManagedRunning reports a child this app spawned, discovered, and
	// healthy.
	ManagedRunning ManagedState = "running"
	// ManagedAttached reports a healthy instance this app attached to: an
	// existing local server the desktop did not spawn.
	ManagedAttached ManagedState = "attached"
	// ManagedRestarting reports a crashed child waiting out its restart
	// delay.
	ManagedRestarting ManagedState = "restarting"
	// ManagedFailed reports supervision gave up: the restart cap was
	// reached, or the child cannot run at all.
	ManagedFailed ManagedState = "failed"
)

// ErrAlreadyStarted reports a Start on a supervisor that is already
// supervising or attached.
var ErrAlreadyStarted = errors.New("ui: the managed server is already started")

// ManagedConfig configures the managed child.
type ManagedConfig struct {
	// Binary is the artemisd executable to spawn. The caller resolves the
	// bundled binary; the supervisor never guesses a path.
	Binary string
	// StateDir is the child's state directory. Required.
	StateDir string
	// SpawnArgs are appended after the state directory and the ephemeral
	// loopback listener.
	SpawnArgs []string
	// Env is appended to the child's environment.
	Env []string
	// Stderr receives the child's output. Nil inherits the app's stderr.
	Stderr io.Writer
	// Now is the clock the restart window uses. Nil uses the system clock.
	Now func() time.Time
	// After waits out a restart delay. Nil uses time.After; tests replace
	// it with a clock they control.
	After func(time.Duration) <-chan time.Time
	// Probe replaces the built-in health probe. Nil probes the endpoint's
	// /health over pinned TLS for https and plain HTTP for http.
	Probe func(ctx context.Context, endpoint, fingerprint string) error
	// AttachProbeInterval is how often an attached instance's health is
	// checked. Zero uses the default 2 seconds.
	AttachProbeInterval time.Duration
	// SpawnWait bounds one spawn's wait for the discovery file and health.
	// Zero uses ten seconds.
	SpawnWait time.Duration
}

// managedDiscovery is the discovery file's document, the daemon's own shape.
type managedDiscovery struct {
	PID             int    `json:"pid"`
	Endpoint        string `json:"endpoint"`
	ProtocolVersion string `json:"protocolVersion"`
	ServerVersion   string `json:"serverVersion"`
	Fingerprint     string `json:"fingerprint"`
	StartedAt       int64  `json:"startedAt"`
}

// readManagedDiscovery reads and validates one discovery file.
func readManagedDiscovery(dir string) (*managedDiscovery, error) {
	data, err := os.ReadFile(filepath.Join(dir, managedDiscoveryFile))
	if err != nil {
		return nil, err
	}
	var d managedDiscovery
	if err := json.Unmarshal(data, &d); err != nil {
		return nil, fmt.Errorf("ui: parse discovery file: %w", err)
	}
	if d.Endpoint == "" {
		return nil, errors.New("ui: discovery file carries no endpoint")
	}
	parsed, err := url.Parse(d.Endpoint)
	if err != nil || parsed.Hostname() == "" {
		return nil, fmt.Errorf("ui: discovery endpoint %q is not a usable URL", d.Endpoint)
	}
	return &d, nil
}

// ManagedServer starts, supervises, and stops the bundled artemisd: the
// managed child. It never guesses a port — the child picks an ephemeral
// loopback port and reports it in its discovery file, and only a file the
// running child's own PID wrote is trusted. A second launch attaches to the
// healthy instance the discovery file names instead of starting a duplicate;
// the server's own state-directory lock is what keeps that instance single.
//
// Quitting stops only a child this app spawned; an attached server keeps
// running. The supervision never resumes work: it restarts processes, and
// the sessions' durable state is the server's, not the client's.
type ManagedServer struct {
	cfg ManagedConfig

	probe     func(ctx context.Context, endpoint, fingerprint string) error
	after     func(time.Duration) <-chan time.Time
	now       func() time.Time
	spawnWait time.Duration
	probeGap  time.Duration
	stopGrace time.Duration

	mu          sync.Mutex
	state       ManagedState
	stateErr    error
	endpoint    string
	fingerprint string
	pid         int
	spawned     bool
	stopping    bool
	restarts    []time.Time
	upSince     time.Time
	runningCmd  *exec.Cmd

	stopSignal  chan struct{}
	stopOnce    sync.Once
	stopped     chan struct{}
	stoppedOnce sync.Once
	done        sync.WaitGroup
	subs        map[chan struct{}]struct{}
}

// NewManagedServer returns an idle supervisor.
func NewManagedServer(cfg ManagedConfig) *ManagedServer {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.After == nil {
		cfg.After = time.After
	}
	probe := cfg.Probe
	if probe == nil {
		probe = probeManagedHealth
	}
	spawnWait := cfg.SpawnWait
	if spawnWait <= 0 {
		spawnWait = defaultSpawnWait
	}
	probeGap := cfg.AttachProbeInterval
	if probeGap <= 0 {
		probeGap = defaultAttachProbeInterval
	}
	return &ManagedServer{
		cfg:        cfg,
		probe:      probe,
		after:      cfg.After,
		now:        cfg.Now,
		spawnWait:  spawnWait,
		probeGap:   probeGap,
		stopGrace:  stopGrace,
		state:      ManagedIdle,
		stopSignal: make(chan struct{}),
		stopped:    make(chan struct{}),
		subs:       map[chan struct{}]struct{}{},
	}
}

// Start brings the managed child up. A healthy instance the discovery file
// names is attached to, not replaced; otherwise the bundled binary is
// spawned and supervised. It returns once the initial attach or spawn
// succeeded — or with an error when the configuration is unusable. A child
// that crashes later is handled by the restart schedule; Stop ends the
// supervision. The supervision is not bound to ctx: it runs until Stop.
func (m *ManagedServer) Start(ctx context.Context) error {
	if m.cfg.StateDir == "" {
		return errors.New("ui: the managed server needs a state directory")
	}
	m.mu.Lock()
	switch m.state {
	case ManagedIdle, ManagedFailed:
	default:
		m.mu.Unlock()
		return ErrAlreadyStarted
	}
	m.state = ManagedStarting
	m.stateErr = nil
	// A fresh round: the previous crash run does not count against this
	// one.
	m.restarts = nil
	m.notifyLocked()
	m.mu.Unlock()

	// The previous round's goroutine, if any, is finishing; wait for it
	// before rewiring the stop signals it may still select on.
	m.done.Wait()
	m.mu.Lock()
	m.stopping = false
	m.stopSignal = make(chan struct{})
	m.stopOnce = sync.Once{}
	m.stopped = make(chan struct{})
	m.stoppedOnce = sync.Once{}
	m.mu.Unlock()

	if err := m.tryAttach(ctx); err == nil {
		m.startAttachWatch()
		return nil
	}
	// No healthy instance: spawn. A stale discovery file — a crashed child
	// leaves one behind — stays on disk: it is never trusted (the fresh
	// child's own PID makes its file the one that counts), and deleting it
	// could destroy a live instance's pointer.
	m.done.Add(1)
	go m.supervise()
	return nil
}

// attachProbeAttempts is how many times the attach path probes a
// discovered instance before it counts as absent. A transient failure —
// a slow endpoint, a TLS hiccup — must not write off a live server.
const attachProbeAttempts = 3

// attachProbeGap is the wait between the attach probes.
const attachProbeGap = 200 * time.Millisecond

// tryAttach attaches to a healthy instance the discovery file names. The
// probe retries before the instance counts as absent; it reports nil only
// when a live, healthy instance answers.
func (m *ManagedServer) tryAttach(ctx context.Context) error {
	d, err := readManagedDiscovery(m.cfg.StateDir)
	if err != nil {
		return err
	}
	var last error
	for attempt := 0; attempt < attachProbeAttempts; attempt++ {
		if attempt > 0 {
			select {
			case <-m.after(attachProbeGap):
			case <-m.stopSignal:
				return errors.New("ui: attaching stopped")
			}
		}
		// One attach probe is bounded like one built-in request: a probe
		// that never answers cannot stretch the attach path past three
		// bounded attempts.
		probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
		last = m.probe(probeCtx, d.Endpoint, d.Fingerprint)
		cancel()
		if last == nil {
			m.mu.Lock()
			m.state = ManagedAttached
			m.stateErr = nil
			m.endpoint = d.Endpoint
			m.fingerprint = d.Fingerprint
			m.pid = d.PID
			m.spawned = false
			m.notifyLocked()
			m.mu.Unlock()
			return nil
		}
	}
	return fmt.Errorf("ui: the discovered instance is not healthy: %w", last)
}

// startAttachWatch begins watching the attached instance's liveness. The
// caller must hold a done slot (the supervision round) first, so the counter
// never reaches zero between one watcher and the next.
func (m *ManagedServer) startAttachWatch() {
	m.done.Add(1)
	go m.watchAttached()
}

// attachProbeMisses is how many consecutive health probes must fail before an
// attached instance counts as gone. One failed probe can be a slow endpoint
// or a TLS hiccup; spawning a second server over it would be worse than the
// delay.
const attachProbeMisses = 2

// watchAttached keeps an attached instance honest. The app did not spawn it,
// so there is no child process to wait on and no exit to observe; a health
// probe every probeGap is the only way to learn it went away. When it does,
// the supervisor takes over: a fresh instance the discovery file names is
// adopted (the shell re-attaches through its state signal), and otherwise the
// app spawns its own child.
func (m *ManagedServer) watchAttached() {
	defer m.done.Done()
	ticker := time.NewTicker(m.probeGap)
	defer ticker.Stop()
	misses := 0
	for {
		select {
		case <-m.stopSignal:
			return
		case <-ticker.C:
		}
		if m.isStopping() {
			return
		}
		endpoint, fingerprint, pid, ok := m.attachedTarget()
		if !ok {
			return // another path already replaced the attachment
		}
		if m.probeOnce(endpoint, fingerprint) == nil {
			misses = 0
			// The instance may have been replaced under the same state
			// directory while this one kept answering; adopt the fresh
			// pointer so a stale endpoint does not outlive its server.
			m.adoptReplacement(pid)
			continue
		}
		misses++
		if m.isStopping() {
			return
		}
		if m.adoptReplacement(pid) {
			return
		}
		if misses < attachProbeMisses {
			continue
		}
		m.spawnAfterAttach(fmt.Errorf("ui: the attached server at %s went away", endpoint))
		return
	}
}

// attachedTarget copies the attached instance's identity while the supervisor
// is still attached to it.
func (m *ManagedServer) attachedTarget() (endpoint, fingerprint string, pid int, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state != ManagedAttached {
		return "", "", 0, false
	}
	return m.endpoint, m.fingerprint, m.pid, true
}

// adoptReplacement attaches the discovery file's instance when it names a
// different, healthy process than the one being watched. It reports whether
// the watch should end: a successful adoption (the new pointer is recorded
// and the shell re-attaches) or a state the watcher no longer owns.
func (m *ManagedServer) adoptReplacement(watchedPID int) bool {
	d, err := readManagedDiscovery(m.cfg.StateDir)
	if err != nil || d.PID == watchedPID {
		return false
	}
	if m.probeOnce(d.Endpoint, d.Fingerprint) != nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopping || m.state != ManagedAttached {
		return true
	}
	m.endpoint = d.Endpoint
	m.fingerprint = d.Fingerprint
	m.pid = d.PID
	m.stateErr = nil
	m.notifyLocked()
	return true
}

// probeOnce runs one bounded health probe, the unit both the attach path and
// the liveness watcher use.
func (m *ManagedServer) probeOnce(endpoint, fingerprint string) error {
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	return m.probe(ctx, endpoint, fingerprint)
}

// spawnAfterAttach hands an attached instance that went away to the spawn
// path. The watcher still holds its done slot, so adding the supervision's
// slot here cannot race a WaitGroup that has reached zero.
func (m *ManagedServer) spawnAfterAttach(cause error) {
	m.mu.Lock()
	if m.stopping {
		m.mu.Unlock()
		return
	}
	m.state = ManagedStarting
	m.stateErr = cause
	m.endpoint = ""
	m.fingerprint = ""
	m.pid = 0
	m.spawned = false
	m.done.Add(1)
	m.notifyLocked()
	m.mu.Unlock()
	go m.supervise()
}

// launch spawns one child process and returns it with the channel its exit
// arrives on.
func (m *ManagedServer) launch() (*exec.Cmd, <-chan childExit, error) {
	args := []string{"--state-dir", m.cfg.StateDir, "--listen", "127.0.0.1:0"}
	args = append(args, m.cfg.SpawnArgs...)
	cmd := exec.Command(m.cfg.Binary, args...)
	cmd.Env = append(append(os.Environ(), m.cfg.Env...), "ARTEMIS_MANAGED_CHILD=1")
	stderr := m.cfg.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}
	cmd.Stdout = stderr
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return nil, nil, fmt.Errorf("ui: start the managed server: %w", err)
	}
	m.mu.Lock()
	m.runningCmd = cmd
	m.mu.Unlock()
	exited := make(chan childExit, 1)
	go func() {
		exited <- childExit{err: cmd.Wait()}
	}()
	return cmd, exited, nil
}

// supervise owns one child process at a time: it spawns it, waits for the
// discovery file and health, reports running, and restarts it on the
// schedule when it dies. It runs until the child gives up for good or Stop
// ends the supervision.
func (m *ManagedServer) supervise() {
	defer m.done.Done()
	for {
		if m.isStopping() {
			m.markStopped()
			return
		}
		cmd, exited, err := m.launch()
		if err != nil {
			// The child cannot run at all: a missing binary is a setup
			// error, not a crash to retry.
			m.setFailed(err)
			return
		}
		switch m.awaitReady(cmd, exited) {
		case spawnReady:
			// The child is up. Wait for its exit — the only consumer of
			// the channel, so nothing races over it.
		case spawnEnded:
			return
		case spawnCrash:
			// The restart is already on the schedule; take a fresh child.
			continue
		}
		exit := <-exited
		if m.isStopping() {
			m.markStopped()
			return
		}
		if !m.recordCrash(exit.err) {
			return
		}
	}
}

// spawnResult is what awaitReady concluded about one spawned child.
type spawnResult uint8

const (
	// spawnReady reports the child discovered, probed, and healthy.
	spawnReady spawnResult = iota
	// spawnCrash reports the child died before reporting; the restart is
	// already on the schedule.
	spawnCrash
	// spawnEnded reports the supervision round ended: a stop, an attach to
	// another instance, or a give-up.
	spawnEnded
)

// awaitReady waits for the fresh child's discovery file and health, then
// reports running. Every probe runs under one context the spawn wait
// bounds: a probe that hangs — an endpoint that accepts and never answers —
// cannot keep the supervision in Starting past the documented bound, and
// the deadline check below still ends the round on the restart schedule.
func (m *ManagedServer) awaitReady(cmd *exec.Cmd, exited <-chan childExit) spawnResult {
	deadline := m.now().Add(m.spawnWait)
	ctx, cancel := context.WithTimeout(context.Background(), m.spawnWait)
	defer cancel()
	pid := cmd.Process.Pid
	for {
		if d, err := readManagedDiscovery(m.cfg.StateDir); err == nil && d.PID == pid {
			if err := m.probe(ctx, d.Endpoint, d.Fingerprint); err == nil {
				m.mu.Lock()
				m.upSince = m.now()
				m.endpoint = d.Endpoint
				m.fingerprint = d.Fingerprint
				m.mu.Unlock()
				m.setRunning(pid)
				return spawnReady
			}
		}
		if m.isStopping() {
			terminateChild(cmd)
			<-exited
			m.markStopped()
			return spawnEnded
		}
		select {
		case exit := <-exited:
			// Dead before reporting. If another instance took the state
			// directory meanwhile, attach to it instead of crash-restarting
			// into a lock conflict.
			if m.isStopping() {
				m.markStopped()
				return spawnEnded
			}
			if m.tryAttach(ctx) == nil {
				m.startAttachWatch()
				return spawnEnded
			}
			if m.recordCrash(fmt.Errorf("ui: the managed server exited before reporting: %v", exit.err)) {
				return spawnCrash
			}
			return spawnEnded
		case <-m.stopSignal:
			terminateChild(cmd)
			<-exited
			m.markStopped()
			return spawnEnded
		default:
		}
		if m.now().After(deadline) {
			terminateChild(cmd)
			<-exited
			if m.isStopping() {
				m.markStopped()
				return spawnEnded
			}
			if m.recordCrash(errors.New("ui: the managed server never reported a discovery file")) {
				return spawnCrash
			}
			return spawnEnded
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// terminateChild ends a child process: SIGTERM where the platform has a
// graceful terminate, a kill at once where it does not (Windows).
func terminateChild(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	if runtime.GOOS != "windows" {
		if err := cmd.Process.Signal(syscall.SIGTERM); err == nil {
			return
		}
	}
	_ = cmd.Process.Kill()
}

// recordCrash accounts one dead child and schedules the next attempt on the
// documented schedule, or fails when the restart cap is reached. It reports
// false when the supervision round must end.
func (m *ManagedServer) recordCrash(cause error) bool {
	now := m.now()
	m.mu.Lock()
	if m.upSince != (time.Time{}) && now.Sub(m.upSince) >= stabilityWindow {
		// A long-lived run clears the schedule: the crashes behind it are
		// history, not this run's.
		m.restarts = nil
	}
	m.upSince = time.Time{}
	// Drop restarts older than the window.
	kept := m.restarts[:0]
	for _, at := range m.restarts {
		if now.Sub(at) <= stabilityWindow {
			kept = append(kept, at)
		}
	}
	m.restarts = kept
	if len(m.restarts) >= maxRestartAttempts {
		m.state = ManagedFailed
		m.stateErr = fmt.Errorf("%w: after %d restarts in %s", cause, len(m.restarts), stabilityWindow)
		m.endpoint = ""
		m.fingerprint = ""
		m.pid = 0
		m.spawned = false
		m.runningCmd = nil
		m.notifyLocked()
		m.mu.Unlock()
		return false
	}
	delay := restartDelay(len(m.restarts))
	m.state = ManagedRestarting
	m.stateErr = cause
	m.notifyLocked()
	m.mu.Unlock()

	select {
	case <-m.after(delay):
	case <-m.stopSignal:
		m.markStopped()
		return false
	}
	if m.isStopping() {
		m.markStopped()
		return false
	}
	m.mu.Lock()
	m.restarts = append(m.restarts, now)
	m.mu.Unlock()
	return true
}

// restartDelay is the wait before the nth restart (zero-based): one, two,
// four, and eight seconds, held at eight.
func restartDelay(attempt int) time.Duration {
	delay := time.Second << min(attempt, 3)
	if delay > maxRestartDelay {
		delay = maxRestartDelay
	}
	return delay
}

// setRunning reports a healthy spawned child.
func (m *ManagedServer) setRunning(pid int) {
	m.mu.Lock()
	m.state = ManagedRunning
	m.stateErr = nil
	m.pid = pid
	m.spawned = true
	m.notifyLocked()
	m.mu.Unlock()
}

// setFailed reports the supervision gave up.
func (m *ManagedServer) setFailed(err error) {
	m.mu.Lock()
	m.state = ManagedFailed
	m.stateErr = err
	m.endpoint = ""
	m.fingerprint = ""
	m.pid = 0
	m.spawned = false
	m.runningCmd = nil
	m.notifyLocked()
	m.mu.Unlock()
}

// markStopped ends the supervision round cleanly.
func (m *ManagedServer) markStopped() {
	m.mu.Lock()
	m.state = ManagedIdle
	m.stateErr = nil
	m.endpoint = ""
	m.fingerprint = ""
	m.pid = 0
	m.spawned = false
	m.runningCmd = nil
	m.notifyLocked()
	m.mu.Unlock()
	m.stoppedOnce.Do(func() { close(m.stopped) })
}

// isStopping reports whether Stop has begun.
func (m *ManagedServer) isStopping() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stopping
}

// Stop tears the managed child down. Only a child this app spawned is
// signalled; an attached server keeps running. It waits for the child's own
// graceful shutdown — bounded, with a kill at the end — and removes a
// discovery file the child left behind. It is idempotent.
func (m *ManagedServer) Stop(ctx context.Context) error {
	m.mu.Lock()
	m.stopping = true
	cmd := m.runningCmd
	spawned := m.spawned
	m.mu.Unlock()
	m.stopOnce.Do(func() { close(m.stopSignal) })

	if spawned && cmd != nil {
		terminateChild(cmd)
		select {
		case <-m.stopped:
		case <-ctx.Done():
		case <-time.After(m.stopGrace):
			_ = cmd.Process.Kill()
			select {
			case <-m.stopped:
			case <-ctx.Done():
			}
		}
		if _, err := os.Stat(filepath.Join(m.cfg.StateDir, managedDiscoveryFile)); err == nil {
			// A child killed without the chance to clean up leaves the
			// file behind; the next Start must not trust it.
			_ = os.Remove(filepath.Join(m.cfg.StateDir, managedDiscoveryFile))
		}
	}
	m.done.Wait()
	m.mu.Lock()
	if m.state != ManagedFailed {
		m.state = ManagedIdle
		m.stateErr = nil
	}
	m.notifyLocked()
	m.mu.Unlock()
	return nil
}

// State copies the supervision state.
func (m *ManagedServer) State() ManagedState {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state
}

// Err copies the failure or last crash's cause, nil when healthy.
func (m *ManagedServer) Err() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stateErr
}

// Endpoint copies the healthy child's HTTPS base URL, empty while none is.
func (m *ManagedServer) Endpoint() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.endpoint
}

// Fingerprint copies the healthy child's canonical certificate fingerprint.
func (m *ManagedServer) Fingerprint() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.fingerprint
}

// PID copies the healthy child's process ID, zero while none is.
func (m *ManagedServer) PID() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.pid
}

// SpawnedByUs reports whether the running child was spawned by this app, so
// quitting knows whether to stop it.
func (m *ManagedServer) SpawnedByUs() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.spawned
}

// Subscribe returns a change signal channel and its cancel function. The
// signal is coalesced: bursts produce at most one pending signal, so a UI
// repaint loop that drains it repaints once per burst.
func (m *ManagedServer) Subscribe() (<-chan struct{}, func()) {
	sub := make(chan struct{}, 1)
	m.mu.Lock()
	m.subs[sub] = struct{}{}
	m.mu.Unlock()
	return sub, func() {
		m.mu.Lock()
		delete(m.subs, sub)
		m.mu.Unlock()
	}
}

// notifyLocked wakes the subscribers. It runs with mu held.
func (m *ManagedServer) notifyLocked() {
	for sub := range m.subs {
		select {
		case sub <- struct{}{}:
		default:
		}
	}
}

// childExit is one child process's exit, carried through the supervisor's
// channel as a value.
type childExit struct {
	err error
}

// probeManagedHealth is the built-in health probe: GET /health on the
// discovered endpoint, over pinned TLS 1.3 when the endpoint is https — the
// fingerprint comes from the same discovery file — and plain HTTP only for
// an http endpoint, which the tests use.
func probeManagedHealth(ctx context.Context, endpoint, fingerprint string) error {
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Hostname() == "" {
		return fmt.Errorf("ui: endpoint %q is not a usable URL", endpoint)
	}
	var client *http.Client
	switch parsed.Scheme {
	case "https":
		pin, err := clientcore.ParsePin(fingerprint)
		if err != nil {
			return err
		}
		client = clientkit.PinnedHTTPClient(pin)
	case "http":
		client = &http.Client{}
	default:
		return fmt.Errorf("ui: endpoint scheme %q is neither https nor http", parsed.Scheme)
	}
	// One probe is bounded for both schemes: the pinned client carries no
	// Timeout of its own, so the request's context carries the bound. The
	// caller's deadline, when it sets one, still wins — the two take the
	// earlier deadline.
	reqCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint+"/health", nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("ui: health check answered %d", resp.StatusCode)
	}
	return nil
}
