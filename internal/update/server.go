package update

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"
)

// Gate controls admission of new agent executions during an unattended server
// upgrade. PauseIfIdle must atomically check that zero sessions are running
// and block new admissions; UnpauseAdmission reopens admission.
type Gate interface {
	PauseIfIdle() bool
	UnpauseAdmission()
}

// Server update states exposed by ServerController.Status.
const (
	ServerStateIdle     = "idle"
	ServerStateChecking = "checking"
	ServerStateStaged   = "staged"
	ServerStateWaiting  = "waiting_idle"
	ServerStateReady    = "ready"
	ServerStateError    = "error"
)

// ServerStatus is a point-in-time snapshot of the server updater.
type ServerStatus struct {
	State     string
	Version   string
	LastError string
	CheckedAt time.Time
}

// StagedUpdate is a downloaded and verified server binary ready to install.
type StagedUpdate struct {
	Path     string
	Version  string
	Artifact *Artifact
}

// ServerOptions configures an unattended Linux server updater.
type ServerOptions struct {
	Source            *Source
	CurrentVersion    string
	TargetKey         string // default: linux-<runtime.GOARCH>
	ExePath           string
	Gate              Gate
	Logger            *slog.Logger
	InitialDelay      time.Duration
	CheckInterval     time.Duration
	IdleRetryInterval time.Duration
}

// ServerController downloads and verifies a newer server binary in the
// background and only reports it ready once no sessions are running.
type ServerController struct {
	opts    ServerOptions
	readyCh chan StagedUpdate

	mu     sync.Mutex
	status ServerStatus
}

// NewServerController builds a controller with production defaults filled in.
func NewServerController(opts ServerOptions) (*ServerController, error) {
	if opts.Source == nil {
		opts.Source = &Source{}
	}
	if opts.ExePath == "" {
		return nil, errors.New("server updater needs executable path")
	}
	if opts.Gate == nil {
		return nil, errors.New("server updater needs admission gate")
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.TargetKey == "" {
		opts.TargetKey = "linux-" + runtime.GOARCH
	}
	if opts.InitialDelay <= 0 {
		opts.InitialDelay = 60 * time.Second
	}
	if opts.CheckInterval <= 0 {
		opts.CheckInterval = 6 * time.Hour
	}
	if opts.IdleRetryInterval <= 0 {
		opts.IdleRetryInterval = 30 * time.Second
	}
	return &ServerController{
		opts:    opts,
		readyCh: make(chan StagedUpdate, 1),
		status:  ServerStatus{State: ServerStateIdle},
	}, nil
}

// Ready returns a channel receiving the verified staged binary once admission
// has been paused for an idle server. Ownership of unpausing passes to the
// caller after receiving from Ready.
func (c *ServerController) Ready() <-chan StagedUpdate { return c.readyCh }

// Status returns a copy of the latest status.
func (c *ServerController) Status() ServerStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status
}

func (c *ServerController) setStatus(st string, version string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.status.State = st
	if version != "" {
		c.status.Version = version
	}
	if err != nil {
		c.status.LastError = err.Error()
	} else if st != ServerStateError {
		c.status.LastError = ""
	}
	if st == ServerStateChecking || st == ServerStateReady || err != nil {
		c.status.CheckedAt = time.Now()
	}
}

// CheckAndStageOnce checks the release manifest and downloads the newer
// server binary into the executable's directory without installing it. It
// returns (nil, nil) when the server is already up to date.
func (c *ServerController) CheckAndStageOnce(ctx context.Context) (*StagedUpdate, error) {
	c.setStatus(ServerStateChecking, "", nil)
	m, err := c.opts.Source.Check(ctx)
	if err != nil {
		c.setStatus(ServerStateError, "", err)
		return nil, err
	}
	if Compare(m.Version, c.opts.CurrentVersion) <= 0 {
		c.setStatus(ServerStateIdle, c.opts.CurrentVersion, nil)
		return nil, nil
	}
	a := m.ArtifactFor(c.opts.TargetKey, KindLinuxServer)
	if a == nil {
		err := fmt.Errorf("release %s has no server artifact for %s", m.Version, c.opts.TargetKey)
		c.setStatus(ServerStateError, m.Version, err)
		return nil, err
	}
	path, err := c.opts.Source.Download(ctx, m, c.opts.TargetKey, KindLinuxServer, filepath.Dir(c.opts.ExePath), nil)
	if err != nil {
		c.setStatus(ServerStateError, m.Version, err)
		return nil, err
	}
	if err := os.Chmod(path, 0o755); err != nil {
		_ = os.Remove(path)
		c.setStatus(ServerStateError, m.Version, err)
		return nil, err
	}
	c.setStatus(ServerStateStaged, m.Version, nil)
	return &StagedUpdate{Path: path, Version: m.Version, Artifact: a}, nil
}

// Run runs the periodic background update loop until ctx is canceled.
func (c *ServerController) Run(ctx context.Context) {
	timer := time.NewTimer(c.opts.InitialDelay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}

		staged, err := c.CheckAndStageOnce(ctx)
		if err != nil {
			c.opts.Logger.Warn("server auto-update check failed", "error", err)
			if !waitTimer(ctx, timer, c.opts.CheckInterval) {
				return
			}
			continue
		}
		if staged == nil {
			if !waitTimer(ctx, timer, c.opts.CheckInterval) {
				return
			}
			continue
		}

		c.opts.Logger.Info("server update downloaded; waiting for idle", "version", staged.Version, "staged", staged.Path)
		c.setStatus(ServerStateWaiting, staged.Version, nil)
		outcome := c.waitIdleAndStage(ctx, staged)
		switch outcome {
		case idleHandedOff:
			return // ownership of pause handed to caller; main execs or exits
		case idleStopped:
			c.opts.Gate.UnpauseAdmission()
			return
		case idleDiscard:
			if !waitTimer(ctx, timer, c.opts.CheckInterval) {
				return
			}
		}
	}
}

type idleOutcome int

const (
	idleHandedOff idleOutcome = iota
	idleStopped
	idleDiscard
)

func (c *ServerController) waitIdleAndStage(ctx context.Context, staged *StagedUpdate) idleOutcome {
	ticker := time.NewTicker(c.opts.IdleRetryInterval)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return idleStopped
		}
		if c.opts.Gate.PauseIfIdle() {
			// Re-verify bytes after pausing to close the TOCTOU window between
			// download verification and binary replacement (UPD-4).
			if err := verifyLocalFile(staged.Path, staged.Artifact, c.opts.Source.publicKey()); err != nil {
				c.opts.Gate.UnpauseAdmission()
				_ = os.Remove(staged.Path)
				c.opts.Logger.Error("staged update failed re-verification; discarded", "error", err)
				c.setStatus(ServerStateError, staged.Version, err)
				return idleDiscard
			}
			c.setStatus(ServerStateReady, staged.Version, nil)
			select {
			case c.readyCh <- *staged:
				return idleHandedOff
			case <-ctx.Done():
				return idleStopped // caller deferred unpause
			}
		}
		select {
		case <-ctx.Done():
			return idleStopped
		case <-ticker.C:
		}
	}
}

func waitTimer(ctx context.Context, timer *time.Timer, d time.Duration) bool {
	timer.Reset(d)
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// InstallBinary atomically replaces exe with the verified staged binary after
// linking the old binary at exe+".previous" for rollback. exePath must be a
// real path (symlinks resolved) on the same filesystem as staged.
func InstallBinary(staged, exe string) error {
	if staged == exe {
		return errors.New("staged binary path equals target executable")
	}
	st, err := os.Stat(staged)
	if err != nil || !st.Mode().IsRegular() {
		return fmt.Errorf("staged binary %s is not a regular file", staged)
	}
	if err := os.Chmod(staged, 0o755); err != nil {
		return fmt.Errorf("ensure staged binary executable: %w", err)
	}
	prev := exe + ".previous"
	if err := os.Remove(prev); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove stale previous binary: %w", err)
	}
	if err := os.Link(exe, prev); err != nil {
		if cerr := copyRegularFile(exe, prev); cerr != nil {
			return fmt.Errorf("create previous binary backup: %w (link err: %v)", cerr, err)
		}
	}
	if err := os.Rename(staged, exe); err != nil {
		return fmt.Errorf("replace executable %s: %w", exe, err)
	}
	if dir, err := os.Open(filepath.Dir(exe)); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}

func copyRegularFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Sync()
	}
	cerr := out.Close()
	if err != nil {
		_ = os.Remove(dst)
		return err
	}
	return cerr
}

// EnsureAdmissionOpen unpauses the gate; used by callers when install or exec
// fails after Ready fired so the running server keeps serving.
func (c *ServerController) EnsureAdmissionOpen() {
	c.opts.Gate.UnpauseAdmission()
}
