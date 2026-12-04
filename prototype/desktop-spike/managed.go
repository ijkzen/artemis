package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/egoist/mygo/ui"
)

// managedSupervisor is the desktop's child-server contract: spawn an
// artemisd, wait for its discovery file, attach to an existing one, and
// stop it without orphans. The spike's child is cmd/fake-artemisd (plain
// HTTP); TLS and the real protocol belong to implementation.
type managedSupervisor struct {
	mu       sync.Mutex
	bin      string
	stateDir string
	cmd      *exec.Cmd
	endpoint string
	state    string
	log      []string
	restarts int
}

type discovery struct {
	PID             int    `json:"pid"`
	Endpoint        string `json:"endpoint"`
	Version         string `json:"version"`
	ProtocolVersion string `json:"protocolVersion"`
	StartedAt       int64  `json:"startedAt"`
}

func newManagedSupervisor() *managedSupervisor {
	return &managedSupervisor{state: "not started"}
}

func (m *managedSupervisor) setState(format string, args ...any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state = fmt.Sprintf(format, args...)
	m.log = append(m.log, m.state)
	if len(m.log) > 20 {
		m.log = m.log[len(m.log)-20:]
	}
}

func (m *managedSupervisor) snapshot() (state, endpoint string, log []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state, m.endpoint, append([]string(nil), m.log...)
}

func (m *managedSupervisor) start(bin, stateDir string) error {
	m.mu.Lock()
	m.bin, m.stateDir = bin, stateDir
	m.mu.Unlock()
	m.setState("spawning %s", bin)

	cmd := exec.Command(bin, "--state-dir", stateDir, "--listen", "127.0.0.1:0")
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		m.setState("spawn failed: %v", err)
		return err
	}
	m.mu.Lock()
	m.cmd = cmd
	m.mu.Unlock()

	disc, err := waitDiscovery(stateDir, 10*time.Second)
	if err != nil {
		m.setState("discovery failed: %v", err)
		_ = cmd.Process.Kill()
		return err
	}
	if err := waitHealth(disc.Endpoint, 10*time.Second); err != nil {
		m.setState("health failed: %v", err)
		_ = cmd.Process.Kill()
		return err
	}
	m.mu.Lock()
	m.endpoint = disc.Endpoint
	m.mu.Unlock()
	m.setState("spawned pid %d at %s", disc.PID, disc.Endpoint)
	return nil
}

func (m *managedSupervisor) attach(stateDir string) error {
	disc, err := readDiscovery(stateDir)
	if err != nil {
		m.setState("attach failed: %v", err)
		return err
	}
	if err := waitHealth(disc.Endpoint, 3*time.Second); err != nil {
		m.setState("attach health failed: %v", err)
		return err
	}
	m.mu.Lock()
	m.stateDir, m.endpoint = stateDir, disc.Endpoint
	m.mu.Unlock()
	m.setState("attached to pid %d at %s", disc.PID, disc.Endpoint)
	return nil
}

func (m *managedSupervisor) crashAndRestart() error {
	m.mu.Lock()
	cmd := m.cmd
	m.mu.Unlock()
	if cmd == nil || cmd.Process == nil {
		return errors.New("nothing spawned")
	}
	m.setState("killing pid %d", cmd.Process.Pid)
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	m.mu.Lock()
	m.cmd = nil
	m.restarts++
	restarts := m.restarts
	m.mu.Unlock()
	m.setState("exited unexpectedly (restart %d)", restarts)
	bin, dir := m.bin, m.stateDir
	// A killed child leaves a stale discovery file; the restarted child
	// writes a fresh one. Never trust an endpoint before the new pid.
	_ = os.Remove(filepath.Join(dir, "server.json"))
	return m.start(bin, dir)
}

func (m *managedSupervisor) stop() error {
	m.mu.Lock()
	cmd := m.cmd
	dir := m.stateDir
	m.mu.Unlock()
	if cmd == nil || cmd.Process == nil {
		m.setState("nothing to stop")
		return nil
	}
	m.setState("sending SIGTERM to pid %d", cmd.Process.Pid)
	_ = cmd.Process.Signal(syscall.SIGTERM)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		m.setState("stopped: %v", err)
	case <-time.After(2 * time.Second):
		m.setState("SIGTERM timed out; killing")
		_ = cmd.Process.Kill()
		<-done
	}
	m.mu.Lock()
	m.cmd = nil
	m.endpoint = ""
	m.mu.Unlock()
	if _, err := os.Stat(filepath.Join(dir, "server.json")); err == nil {
		m.setState("warning: discovery file was not removed")
	}
	return nil
}

func readDiscovery(stateDir string) (*discovery, error) {
	b, err := os.ReadFile(filepath.Join(stateDir, "server.json"))
	if err != nil {
		return nil, err
	}
	var d discovery
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, err
	}
	return &d, nil
}

func waitDiscovery(stateDir string, timeout time.Duration) (*discovery, error) {
	deadline := time.Now().Add(timeout)
	for {
		d, err := readDiscovery(stateDir)
		if err == nil && d.Endpoint != "" {
			return d, nil
		}
		if time.Now().After(deadline) {
			if err != nil {
				return nil, err
			}
			return nil, errors.New("timed out")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func waitHealth(endpoint string, timeout time.Duration) error {
	client := &http.Client{Timeout: time.Second}
	deadline := time.Now().Add(timeout)
	var last error
	for {
		resp, err := client.Get(endpoint + "/health")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
			last = fmt.Errorf("health status %d", resp.StatusCode)
		} else {
			last = err
		}
		if time.Now().After(deadline) {
			return last
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// p5Page drives the supervisor from the UI.
func (a *app) p5Page(c *ui.Context) {
	t := c.Theme()
	if a.managed == nil {
		a.managed = newManagedSupervisor()
	}
	state, endpoint, lines := a.managed.snapshot()
	ui.Column(c).Grow(1).Padding(16, 20).Gap(10).Children(func() {
		ui.Text(c, "P5 · managed artemisd").Bold().FontSize(20)
		ui.Text(c, "Spawn the child on loopback, read server.json + /health, attach to an existing server, crash-restart, "+
			"and stop it gracefully without leaving an orphan. The spike child is cmd/fake-artemisd (plain HTTP).").
			TextColor(t.TextMuted).MaxWidth(780)
		ui.Text(c, "state: "+state).Bold()
		ui.Text(c, "endpoint: "+endpoint).TextColor(t.TextMuted)
		ui.Row(c).Gap(8).Wrap().Children(func() {
			if ui.Button(c, "Spawn").Clicked() {
				dir, _ := os.MkdirTemp("", "artemis-spike-state-")
				go func() {
					bin := os.Getenv("SPIKE_ARTEMISD")
					if bin == "" {
						bin = "./fake-artemisd"
					}
					_ = a.managed.start(bin, dir)
					if a.win != nil {
						a.win.Update(func() {})
					}
				}()
			}
			if ui.Button(c, "Attach").Clicked() {
				go func() {
					dir := os.Getenv("SPIKE_STATE_DIR")
					if dir == "" {
						dir = filepath.Join(os.TempDir(), "artemis-spike-attach")
					}
					_ = a.managed.attach(dir)
					if a.win != nil {
						a.win.Update(func() {})
					}
				}()
			}
			if ui.Button(c, "Crash + restart").Clicked() {
				go func() {
					_ = a.managed.crashAndRestart()
					if a.win != nil {
						a.win.Update(func() {})
					}
				}()
			}
			if ui.Button(c, "Graceful stop").Clicked() {
				go func() {
					_ = a.managed.stop()
					if a.win != nil {
						a.win.Update(func() {})
					}
				}()
			}
		})
		ui.Text(c, "log").Bold()
		for _, line := range lines {
			ui.Text(c, "• "+line).TextColor(t.TextMuted).FontSize(12)
		}
		ui.Spacer(c)
		ui.Text(c, "Attach expects SPIKE_STATE_DIR to point at a running fake-artemisd's state directory. "+
			"Real discovery uses https + pinned TLS and the local-token file (#7/#11); the file shape is the same.").
			TextColor(t.TextMuted).FontSize(12)
	})
}
