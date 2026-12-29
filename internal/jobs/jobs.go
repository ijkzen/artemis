// Package jobs runs the session-scoped background jobs the shell tool starts
// in background mode. A job is one child process with its own process group
// and a capped output file; bounded output is read back from that file instead
// of an in-memory ring. The in-memory job registry is process-local: a restart
// drops it and the completed tool call remains. When a BackgroundStore is
// configured, a recoverable notification marker is persisted before the
// process starts and its result is persisted as it settles, so restart
// recovery can deliver the notification once without reviving the process.
package jobs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ijkzen/artemis/internal/procgroup"
	"github.com/ijkzen/artemis/internal/shelltext"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// Documented job limits from the core-tool contract. Configuration may lower
// them later.
const (
	DefaultActivePerSession = 16
	DefaultActiveGlobal     = 64
	DefaultRecentFinished   = 25
	DefaultRingBytes        = 1 << 20  // 1 MiB
	DefaultFileBytes        = 50 << 20 // 50 MiB
	// maxTailBytes and maxTailLines bound the output tail carried by a
	// completion item.
	maxTailBytes = 50 << 10
	maxTailLines = 2000
	// fileTruncationMarker ends a capped job log, as the core-tool contract
	// requires.
	fileTruncationMarker = "[output truncated]"
)

// Job errors, matched with errors.Is.
var (
	// ErrNotFound reports a job that is not in this session.
	ErrNotFound = errors.New("jobs: job not found")
	// ErrLimit reports that the session or server is at its active-job limit.
	ErrLimit = errors.New("jobs: job limit reached")
	// ErrClosed reports a start after the manager shut down.
	ErrClosed = errors.New("jobs: manager is closed")
)

// Status is a job's lifecycle state.
type Status string

// Job statuses.
const (
	StatusRunning   Status = "running"
	StatusCompleted Status = "completed"
	StatusFailed    Status = "failed"
	StatusCancelled Status = "cancelled"
)

// Limits bounds a manager. The zero value uses the documented defaults.
type Limits struct {
	// ActivePerSession bounds concurrently running jobs in one session.
	ActivePerSession int
	// ActiveGlobal bounds concurrently running jobs across the server.
	ActiveGlobal int
	// RecentFinished is how many finished jobs stay readable in memory per
	// session. Finished jobs beyond it are forgotten; their output files join
	// the tool-output sweep.
	RecentFinished int
	// RingBytes bounds the output window read back from a job's log file:
	// Get returns at most the newest RingBytes bytes of normalized output.
	RingBytes int
	// FileBytes caps the per-job output file.
	FileBytes int64
}

func (l Limits) withDefaults() Limits {
	if l.ActivePerSession <= 0 {
		l.ActivePerSession = DefaultActivePerSession
	}
	if l.ActiveGlobal <= 0 {
		l.ActiveGlobal = DefaultActiveGlobal
	}
	if l.RecentFinished <= 0 {
		l.RecentFinished = DefaultRecentFinished
	}
	if l.RingBytes <= 0 {
		l.RingBytes = DefaultRingBytes
	}
	if l.FileBytes <= 0 {
		l.FileBytes = DefaultFileBytes
	}
	return l
}

// Snapshot is one job's observable state. It is a value copy, safe to read
// after the manager moves on. NotificationID is the durable background
// notification marker ID, empty when no BackgroundStore is configured.
type Snapshot struct {
	ID             string
	NotificationID string
	SessionID      string
	WorkspaceID    string
	ToolCallID     string
	Command        string
	Workdir        string
	Shell          string
	OutputPath     string
	Status         Status
	StartedMs      int64
	EndedMs        int64
	ExitCode       *int
	Signal         string
	TimedOut       bool
	OutputBytes    int64
	Truncated      bool
}

// Detail is a snapshot plus the job's bounded output.
type Detail struct {
	Snapshot
	Output string
}

// Completion is the terminal fact of a job. Tail is the bounded, still-raw
// output the session inbox item carries.
type Completion struct {
	Snapshot
	Tail string
}

// StartRequest is one background shell run.
type StartRequest struct {
	SessionID   string
	WorkspaceID string
	ToolCallID  string
	Command     string
	ShellPath   string
	// ShellArgs run before Command; the last one is -c or the platform
	// equivalent.
	ShellArgs []string
	Workdir   string
	Env       []string
	// TimeoutMs terminates the job after this many milliseconds. Zero means
	// no timeout. A foreground job's timeout is disabled when it is handed
	// off to the background.
	TimeoutMs int64
	// Foreground starts an unbackgrounded foreground shell process without a
	// notification marker and outside the background active-job limits. Use
	// StartForeground rather than setting this directly.
	Foreground bool
}

// Options configures a manager.
type Options struct {
	// Dir is the state directory's tool-output root. Job logs live beside
	// ordinary tool output as job_*.log and join its retention sweep.
	Dir string
	// Limits bounds jobs. The zero value uses the defaults.
	Limits Limits
	// Logger receives lifecycle messages. Nil means slog.Default.
	Logger *slog.Logger
	// OnUpdate receives a snapshot when a job starts and when it ends, for a
	// transient event. It may be called from the waiting goroutine.
	OnUpdate func(Snapshot)
	// OnComplete receives the terminal fact and is where the completion inbox
	// item is delivered.
	OnComplete func(Completion)
	// BackgroundStore persists a recoverable notification marker for every
	// background job. Nil disables persistence (memory-only jobs).
	BackgroundStore BackgroundStore
}

// BackgroundStore is the persistence seam for recoverable background shell
// notifications. *state.Store satisfies it.
type BackgroundStore interface {
	PutBackgroundNotification(ctx context.Context, rec state.BackgroundNotification) error
	UpdateBackgroundNotification(ctx context.Context, notificationID string, status state.BackgroundStatus, output, errText string) error
	DeleteBackgroundNotification(ctx context.Context, notificationID string) error
}

// Manager owns every session's jobs.
type Manager struct {
	limits     Limits
	dir        string
	log        *slog.Logger
	onUpdate   func(Snapshot)
	onComplete func(Completion)
	bgStore    BackgroundStore

	mu               sync.Mutex
	byID             map[string]*job
	bySession        map[string][]*job
	runningSession   map[string]int
	runningGlobal    int
	fgRunningSession map[string]int
	fgRunningGlobal  int
	closed           bool
}

// New returns a manager. Job logs live under Dir and join the tool-output
// retention sweep.
func New(opts Options) *Manager {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	onUpdate := opts.OnUpdate
	onComplete := opts.OnComplete
	if onUpdate == nil {
		onUpdate = func(Snapshot) {}
	}
	if onComplete == nil {
		onComplete = func(Completion) {}
	}
	return &Manager{
		limits:           opts.Limits.withDefaults(),
		dir:              opts.Dir,
		log:              opts.Logger,
		onUpdate:         onUpdate,
		onComplete:       onComplete,
		bgStore:          opts.BackgroundStore,
		byID:             map[string]*job{},
		bySession:        map[string][]*job{},
		runningSession:   map[string]int{},
		fgRunningSession: map[string]int{},
	}
}

// Start launches one background job and returns its initial snapshot. It fails
// closed at the active per-session and global limits.
func (m *Manager) Start(req StartRequest) (*Snapshot, error) {
	return m.start(req, false)
}

func (m *Manager) start(req StartRequest, foreground bool) (*Snapshot, error) {
	if req.SessionID == "" || req.WorkspaceID == "" || req.Command == "" || req.ShellPath == "" {
		return nil, fmt.Errorf("jobs: start: incomplete request")
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, ErrClosed
	}
	if !foreground {
		if m.runningSession[req.SessionID] >= m.limits.ActivePerSession {
			running := m.runningSession[req.SessionID]
			m.mu.Unlock()
			return nil, fmt.Errorf("%w: %d active jobs in the session", ErrLimit, running)
		}
		if m.runningGlobal >= m.limits.ActiveGlobal {
			running := m.runningGlobal
			m.mu.Unlock()
			return nil, fmt.Errorf("%w: %d active jobs on the server", ErrLimit, running)
		}
	}

	id := protocol.NewID(protocol.PrefixJob)
	path := ""
	if m.dir != "" {
		if err := os.MkdirAll(m.dir, 0o700); err != nil {
			m.mu.Unlock()
			return nil, fmt.Errorf("jobs: create output directory: %w", err)
		}
		path = filepath.Join(m.dir, id+".log")
	}

	// Persist the running marker before spawning: a background shell never
	// starts unpersisted. A failed spawn removes the marker again. Foreground
	// shells persist a marker only if a later background handoff converts them.
	notificationID := ""
	if !foreground && m.bgStore != nil {
		notificationID = protocol.NewID(protocol.PrefixMessage)
		now := time.Now().UnixMilli()
		pctx, pcancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := m.bgStore.PutBackgroundNotification(pctx, state.BackgroundNotification{
			NotificationID: notificationID,
			JobID:          id,
			Kind:           state.BackgroundKindShell,
			SessionID:      req.SessionID,
			Command:        req.Command,
			Status:         state.BackgroundStatusRunning,
			CreatedMs:      now,
			UpdatedMs:      now,
		})
		pcancel()
		if err != nil {
			m.mu.Unlock()
			return nil, fmt.Errorf("jobs: persist background marker: %w", err)
		}
	}
	dropMarker := func() {
		if notificationID == "" || m.bgStore == nil {
			return
		}
		pctx, pcancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = m.bgStore.DeleteBackgroundNotification(pctx, notificationID)
		pcancel()
	}

	readEnd, writeEnd, err := os.Pipe()
	if err != nil {
		dropMarker()
		m.mu.Unlock()
		return nil, fmt.Errorf("jobs: create output pipe: %w", err)
	}
	command := exec.Command(req.ShellPath, append(append([]string(nil), req.ShellArgs...), req.Command)...)
	command.Dir = req.Workdir
	command.Env = req.Env
	command.Stdout = writeEnd
	command.Stderr = writeEnd
	procgroup.Configure(command)
	if err := command.Start(); err != nil {
		dropMarker()
		_ = readEnd.Close()
		_ = writeEnd.Close()
		m.mu.Unlock()
		return nil, fmt.Errorf("jobs: start %s: %w", req.ShellPath, err)
	}
	_ = writeEnd.Close()

	var out *os.File
	if path != "" {
		out, err = os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
		if err != nil {
			// A missing log file loses the job's readable output.
			m.log.Warn("jobs: cannot create output file", "job", id, "path", path, "error", err)
			out = nil
		}
	}

	j := &job{
		manager:      m,
		id:           id,
		session:      req.SessionID,
		workspace:    req.WorkspaceID,
		foreground:   foreground,
		out:          out,
		cmd:          command,
		backgrounded: make(chan struct{}),
		pumpDone:     make(chan struct{}),
		done:         make(chan struct{}),
	}
	j.normalizer = shelltext.NewWriter(jobSink{j})
	j.snap = Snapshot{
		ID: id, NotificationID: notificationID, SessionID: req.SessionID, WorkspaceID: req.WorkspaceID,
		ToolCallID: req.ToolCallID, Command: req.Command, Workdir: req.Workdir,
		Shell: req.ShellPath, OutputPath: path, Status: StatusRunning,
		StartedMs: time.Now().UnixMilli(),
	}
	m.byID[id] = j
	m.bySession[req.SessionID] = append(m.bySession[req.SessionID], j)
	if foreground {
		j.fgCounted = true
		m.fgRunningSession[req.SessionID]++
		m.fgRunningGlobal++
	} else {
		j.bgCounted = true
		m.runningSession[req.SessionID]++
		m.runningGlobal++
	}
	if req.TimeoutMs > 0 {
		j.timer = time.AfterFunc(time.Duration(req.TimeoutMs)*time.Millisecond, j.timeout)
	}
	m.mu.Unlock()

	// The running update goes out before the wait goroutine can report a
	// completion: a fast command must not deliver "completed" and then be
	// overwritten by a stale "running".
	snapshot := j.snapshot()
	m.log.Info("jobs: started", "job", id, "session", req.SessionID, "foreground", foreground)
	if !foreground {
		m.onUpdate(snapshot)
	}
	go j.pump(readEnd)
	go j.wait(readEnd)
	return &snapshot, nil
}

// List returns the session's in-memory background jobs, oldest first. Pure
// foreground shells appear only after a background handoff converts them.
func (m *Manager) List(sessionID string) []Snapshot {
	m.mu.Lock()
	jobs := append([]*job(nil), m.bySession[sessionID]...)
	m.mu.Unlock()
	out := make([]Snapshot, 0, len(jobs))
	for _, j := range jobs {
		if !j.backgroundVisible() {
			continue
		}
		out = append(out, j.snapshot())
	}
	return out
}

// WorkspaceCount reports the running background jobs in one workspace.
func (m *Manager) WorkspaceCount(workspaceID string) int {
	m.mu.Lock()
	jobs := make([]*job, 0)
	for _, item := range m.byID {
		if item.workspace == workspaceID {
			jobs = append(jobs, item)
		}
	}
	m.mu.Unlock()
	count := 0
	for _, item := range jobs {
		if item.backgroundVisible() && item.snapshot().Status == StatusRunning {
			count++
		}
	}
	return count
}

// Get returns one job with its bounded output window read from the log file.
func (m *Manager) Get(sessionID, id string) (*Detail, error) {
	j := m.lookup(sessionID, id)
	if j == nil {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	return &Detail{Snapshot: j.snap, Output: string(j.readTailLocked())}, nil
}

// Cancel terminates the job's process group. It reports false when the job is
// unknown or already finished.
func (m *Manager) Cancel(sessionID, id string) bool {
	j := m.lookup(sessionID, id)
	if j == nil {
		return false
	}
	j.mu.Lock()
	if j.snap.Status != StatusRunning {
		j.mu.Unlock()
		return false
	}
	j.cancelRequested = true
	command := j.cmd
	j.mu.Unlock()
	procgroup.Kill(command, procgroup.KillGrace)
	return true
}

// CancelSession terminates every running job of one session without waiting.
func (m *Manager) CancelSession(sessionID string) {
	m.mu.Lock()
	jobs := make([]*job, 0, len(m.bySession[sessionID]))
	for _, j := range m.bySession[sessionID] {
		if !j.finished() {
			jobs = append(jobs, j)
		}
	}
	m.mu.Unlock()
	for _, j := range jobs {
		go j.cancel()
	}
}

// DeleteSession cancels and forgets every job of one session.
func (m *Manager) DeleteSession(sessionID string) {
	m.removeWhere(func(j *job) bool { return j.session == sessionID })
}

// DeleteWorkspace cancels and forgets every job of one workspace.
func (m *Manager) DeleteWorkspace(workspaceID string) {
	m.removeWhere(func(j *job) bool { return j.workspace == workspaceID })
}

// removeWhere forgets matching jobs and terminates them in the background, so
// a session or workspace deletion does not wait on a process group.
func (m *Manager) removeWhere(match func(*job) bool) {
	m.mu.Lock()
	var removed []*job
	for _, j := range m.byID {
		if match(j) {
			removed = append(removed, j)
		}
	}
	for _, j := range removed {
		m.forgetLocked(j)
	}
	m.mu.Unlock()
	for _, j := range removed {
		go j.cancel()
	}
}

// Shutdown cancels every running job and waits for their terminal paths to
// flush, bounded by ctx.
func (m *Manager) Shutdown(ctx context.Context) error {
	m.mu.Lock()
	m.closed = true
	jobs := make([]*job, 0, len(m.byID))
	for _, j := range m.byID {
		if !j.finished() {
			jobs = append(jobs, j)
		}
	}
	m.mu.Unlock()
	for _, j := range jobs {
		j.cancel()
	}
	for _, j := range jobs {
		select {
		case <-j.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// lookup returns one job when it belongs to the session.
func (m *Manager) lookup(sessionID, id string) *job {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.byID[id]
	if j == nil || j.session != sessionID {
		return nil
	}
	return j
}

// ProcessStats reports the live process envelope (foreground and background
// shell processes currently running) separately from background cap slots.
type ProcessStats struct {
	ForegroundGlobal int
	BackgroundGlobal int
	TotalGlobal      int
	// ForegroundBySession is a copy of currently running foreground process
	// counts per session (allocated per call on cold observation paths only).
	ForegroundBySession map[string]int
}

// ProcessStats returns current running process counts across the server. It is
// safe to call at any time and allocates only the small per-session copy map.
func (m *Manager) ProcessStats() ProcessStats {
	m.mu.Lock()
	defer m.mu.Unlock()
	fg := make(map[string]int, len(m.fgRunningSession))
	for k, v := range m.fgRunningSession {
		fg[k] = v
	}
	return ProcessStats{
		ForegroundGlobal:    m.fgRunningGlobal,
		BackgroundGlobal:    m.runningGlobal,
		TotalGlobal:         m.fgRunningGlobal + m.runningGlobal,
		ForegroundBySession: fg,
	}
}

// forgetLocked removes one job from the manager's indexes. The caller holds
// m.mu. Counter slots are released idempotently here so removeWhere on a still
// running job never leaks process or background counts when its goroutine exits.
func (m *Manager) forgetLocked(j *job) {
	m.releaseCountsLocked(j)
	j.forgotten = true
	delete(m.byID, j.id)
	sessions := m.bySession[j.session]
	for i, candidate := range sessions {
		if candidate == j {
			sessions = append(sessions[:i], sessions[i+1:]...)
			break
		}
	}
	if len(sessions) == 0 {
		delete(m.bySession, j.session)
	} else {
		m.bySession[j.session] = sessions
	}
}

// releaseCountsLocked releases whichever active counter slots j still holds.
// The flags are guarded exclusively by m.mu. Caller holds m.mu.
func (m *Manager) releaseCountsLocked(j *job) {
	if j.fgCounted {
		j.fgCounted = false
		if m.fgRunningSession[j.session] > 0 {
			m.fgRunningSession[j.session]--
		}
		if m.fgRunningSession[j.session] == 0 {
			delete(m.fgRunningSession, j.session)
		}
		if m.fgRunningGlobal > 0 {
			m.fgRunningGlobal--
		}
	}
	if j.bgCounted {
		j.bgCounted = false
		if m.runningSession[j.session] > 0 {
			m.runningSession[j.session]--
		}
		if m.runningSession[j.session] == 0 {
			delete(m.runningSession, j.session)
		}
		if m.runningGlobal > 0 {
			m.runningGlobal--
		}
	}
}

// finishLocked releases active counters once and trims a session's finished
// jobs (foreground and background alike) to RecentFinished. The caller holds
// m.mu.
func (m *Manager) finishLocked(j *job) {
	m.releaseCountsLocked(j)
	if j.forgotten {
		return
	}

	sessions := m.bySession[j.session]
	var finished []*job
	for _, candidate := range sessions {
		if candidate.finished() {
			finished = append(finished, candidate)
		}
	}
	for len(finished) > m.limits.RecentFinished {
		m.forgetLocked(finished[0])
		finished = finished[1:]
	}
}

// job is one running or finished process.
type job struct {
	manager    *Manager
	id         string
	session    string
	workspace  string
	foreground bool

	// fgCounted, bgCounted, and forgotten are guarded by Manager.mu only.
	fgCounted bool
	bgCounted bool
	forgotten bool

	mu              sync.Mutex
	snap            Snapshot
	converted       bool
	timeoutDisabled bool
	out             *os.File
	fileBytes       int64
	fileTruncated   bool
	cancelRequested bool
	timedOut        bool
	cmd             *exec.Cmd
	timer           *time.Timer

	backgrounded chan struct{}
	normalizer   *shelltext.Writer
	pumpDone     chan struct{}
	done         chan struct{}
}

func (j *job) backgroundVisible() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return !j.foreground || j.converted
}

// finished reports whether the job's terminal fact is recorded.
func (j *job) finished() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.snap.Status != StatusRunning
}

// snapshot returns a value copy under the job lock.
func (j *job) snapshot() Snapshot {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.snap
}

// recordRaw counts one raw read, before normalization or caps.
func (j *job) recordRaw(n int) {
	j.mu.Lock()
	j.snap.OutputBytes += int64(n)
	j.mu.Unlock()
}

// writeNormalized appends normalized output to the capped log file. When the
// file reaches its cap it ends with the documented marker and stops.
func (j *job) writeNormalized(p []byte) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.out == nil || j.fileTruncated {
		return
	}
	remaining := j.manager.limits.FileBytes - j.fileBytes
	marker := []byte(fileTruncationMarker)
	if int64(len(p)) >= remaining {
		room := remaining - int64(len(marker))
		if room < 0 {
			room = 0
		}
		if int64(len(p)) > room {
			p = p[:room]
		}
		if _, err := j.out.Write(p); err == nil {
			_, _ = j.out.Write(marker)
		}
		_ = j.out.Close()
		j.out = nil
		j.fileBytes = j.manager.limits.FileBytes
		j.fileTruncated = true
		return
	}
	if _, err := j.out.Write(p); err != nil {
		j.manager.log.Warn("jobs: write output file", "job", j.id, "error", err)
		_ = j.out.Close()
		j.out = nil
		return
	}
	j.fileBytes += int64(len(p))
}

// pump drains the child's merged output until the pipe closes.
func (j *job) pump(readEnd *os.File) {
	defer close(j.pumpDone)
	defer func() { _ = readEnd.Close() }()
	buffer := make([]byte, 32<<10)
	for {
		n, err := readEnd.Read(buffer)
		if n > 0 {
			j.recordRaw(n)
			if _, writeErr := j.normalizer.Write(buffer[:n]); writeErr != nil {
				j.manager.log.Warn("jobs: normalize output", "job", j.id, "error", writeErr)
			}
		}
		if err != nil {
			if flushErr := j.normalizer.Flush(); flushErr != nil && !errors.Is(flushErr, os.ErrClosed) {
				j.manager.log.Warn("jobs: flush output", "job", j.id, "error", flushErr)
			}
			return
		}
	}
}

// jobSink adapts the job's normalized-output writer to io.Writer.
type jobSink struct{ job *job }

// Write implements io.Writer.
func (s jobSink) Write(p []byte) (int, error) {
	s.job.writeNormalized(p)
	return len(p), nil
}

// timeout terminates the job after its timeout elapsed.
func (j *job) timeout() {
	j.mu.Lock()
	if j.snap.Status != StatusRunning || j.timeoutDisabled {
		j.mu.Unlock()
		return
	}
	j.timedOut = true
	j.cancelRequested = true
	command := j.cmd
	j.mu.Unlock()
	procgroup.Kill(command, procgroup.KillGrace)
}

// wait waits for the process, gives the pump a drain grace, and records the
// terminal fact.
func (j *job) wait(readEnd *os.File) {
	waitErr := j.cmd.Wait()
	select {
	case <-j.pumpDone:
	case <-time.After(procgroup.DrainGrace):
		// A grandchild may hold the write end; never hang on it.
		_ = readEnd.Close()
		<-j.pumpDone
	}

	exitCode, signal := procgroup.ExitStatus(waitErr)
	j.mu.Lock()
	if j.timer != nil {
		j.timer.Stop()
	}
	// A timeout settles as completed with TimedOut set (OpenCode V2 alignment
	// #18); it is checked before cancelRequested, which timeout() also sets.
	status := StatusCompleted
	switch {
	case j.timedOut:
		status = StatusCompleted
	case j.cancelRequested:
		status = StatusCancelled
	case signal != "":
		status = StatusFailed
	}
	j.snap.Status = status
	j.snap.EndedMs = time.Now().UnixMilli()
	j.snap.ExitCode = exitCode
	j.snap.Signal = signal
	j.snap.TimedOut = j.timedOut
	j.snap.Truncated = j.fileTruncated
	if j.out != nil {
		_ = j.out.Close()
		j.out = nil
	}
	// The window is transient: read once for the completion tail and let it
	// be collected, rather than retaining a per-job output buffer.
	tail := string(j.readTailLocked())
	snapshot := j.snap
	converted := j.converted
	j.mu.Unlock()

	// Persist the terminal status and bounded result before signalling done, so
	// Manager.Shutdown (which waits on j.done) cannot close the store first.
	// Delivery itself happens in onComplete or on next boot's recovery, never
	// inline during shutdown. Foreground jobs carry NotificationID only after
	// a background handoff converted them, so unconverted foreground completions
	// never touch the marker table.
	if j.manager.bgStore != nil && snapshot.NotificationID != "" {
		status, output, errText := BackgroundResult(snapshot, tail)
		pctx, pcancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := j.manager.bgStore.UpdateBackgroundNotification(pctx, snapshot.NotificationID, status, output, errText)
		pcancel()
		if err != nil && !errors.Is(err, state.ErrNotFound) {
			j.manager.log.Warn("jobs: persist background result", "job", snapshot.ID, "error", err)
		}
	}

	// Run finish accounting (counters + RecentFinished retention) before
	// closing done so a caller unblocked by <-j.done observes settled counts.
	j.manager.mu.Lock()
	j.manager.finishLocked(j)
	closing := j.manager.closed
	j.manager.mu.Unlock()
	close(j.done)
	if closing || (j.foreground && !converted) {
		// Shutdown (or an unconverted foreground run) must not deliver a
		// background completion note. A converted job's persisted marker lets
		// the next server deliver the outcome once during shutdown.
		return
	}

	j.manager.log.Info("jobs: finished", "job", snapshot.ID,
		"session", snapshot.SessionID, "status", snapshot.Status)
	if !j.foreground || converted {
		j.manager.onUpdate(snapshot)
	}
	j.manager.onComplete(Completion{Snapshot: snapshot, Tail: boundTail(tail)})
}

// cancel requests termination of the process group, if it is still running.
func (j *job) cancel() {
	j.mu.Lock()
	if j.snap.Status != StatusRunning {
		j.mu.Unlock()
		return
	}
	j.cancelRequested = true
	command := j.cmd
	j.mu.Unlock()
	procgroup.Kill(command, procgroup.KillGrace)
}

// readTailLocked reads the job's bounded output window from its log file: the
// last min(fileBytes, RingBytes) bytes of normalized output. The caller holds
// j.mu. A job with no log file has an empty window. Because the file stops at
// the FileBytes cap, a truncated job's window is the tail of the capped file
// and may end with the truncation marker; any output past the file cap is not
// recoverable.
func (j *job) readTailLocked() []byte {
	if j.snap.OutputPath == "" || j.fileBytes <= 0 {
		return nil
	}
	length := j.fileBytes
	if limit := int64(j.manager.limits.RingBytes); length > limit {
		length = limit
	}
	if length <= 0 {
		return nil
	}
	file, err := os.Open(j.snap.OutputPath)
	if err != nil {
		return nil
	}
	defer func() { _ = file.Close() }()
	buffer := make([]byte, length)
	n, err := file.ReadAt(buffer, j.fileBytes-length)
	if err != nil && !errors.Is(err, io.EOF) && n == 0 {
		return nil
	}
	return buffer[:n]
}

// boundTail keeps the newest 2,000 lines and at most 50 KiB of output for a
// completion item. The <shell> block carries the tail without extra markers.
func boundTail(output string) string {
	if len(output) > maxTailBytes {
		output = output[len(output)-maxTailBytes:]
	}
	lines := strings.Split(output, "\n")
	if len(lines) > maxTailLines {
		output = strings.Join(lines[len(lines)-maxTailLines:], "\n")
	}
	return output
}
