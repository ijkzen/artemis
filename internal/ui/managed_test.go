package ui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
)

// The managed-child tests drive a helper child that behaves like artemisd:
// it listens on an ephemeral loopback port, writes the discovery file
// atomically with 0600, removes it on SIGTERM, and honors the crash knobs
// the tests set. The helper runs inside this test binary through its
// helper mode.
const helperEnv = "ARTEMIS_UI_TEST_MANAGED_CHILD"

func TestMain(m *testing.M) {
	if os.Getenv(helperEnv) != "" {
		runManagedChildHelper()
		return
	}
	os.Exit(m.Run())
}

// helperRaceExitSleep turns off the race runtime's exit sleep for a helper
// child: a race-instrumented process waits atexit_sleep_ms (one second) at
// exit, which every restart round would pay while the supervisor reaps the
// helper. The child is test infrastructure, not the code the race detector
// is on the run for, so the sleep only slows the suite.
const helperRaceExitSleep = "GORACE=atexit_sleep_ms=0"

// helperSpawn is the helper child's spawn configuration for a supervisor.
func helperSpawn(env ...string) (binary string, args, envExtra []string) {
	return os.Args[0], []string{"-test.run=TestManagedChildHelper$"},
		append([]string{helperEnv + "=1", helperRaceExitSleep}, env...)
}

// spawnConfig builds a ManagedConfig that spawns the helper child. The
// helper's output is discarded so test runs stay quiet.
func spawnConfig(dir string, env ...string) ManagedConfig {
	binary, args, envExtra := helperSpawn(env...)
	return ManagedConfig{
		Binary:    binary,
		StateDir:  dir,
		SpawnArgs: args,
		Env:       envExtra,
		Stderr:    io.Discard,
	}
}

// startLivingChild starts a helper child directly and returns the endpoint
// its discovery file reports once it is up.
func startLivingChild(t *testing.T, dir string, env ...string) (string, string) {
	t.Helper()
	binary, args, envExtra := helperSpawn(env...)
	cmd := exec.Command(binary, args...)
	cmd.Env = append(os.Environ(), append(envExtra, "ARTEMIS_UI_TEST_STATE="+dir)...)
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatalf("start living helper child: %v", err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	})
	deadline := time.Now().Add(10 * time.Second)
	for {
		d, err := readManagedDiscovery(dir)
		if err == nil && d.Endpoint != "" {
			return d.Endpoint, d.Fingerprint
		}
		if time.Now().After(deadline) {
			t.Fatalf("living helper child never wrote a discovery file: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// managedClock is the supervisor's test clock: After records the requested
// delays and releases them at once, and Now advances by hand.
type managedClock struct {
	mu     sync.Mutex
	now    time.Time
	delays []time.Duration
}

func newManagedClock() *managedClock {
	return &managedClock{now: time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)}
}

func (c *managedClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *managedClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// After returns a channel that closes at once, so no test sleeps through a
// real backoff; the requested delay is recorded.
func (c *managedClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	c.delays = append(c.delays, d)
	c.mu.Unlock()
	ready := make(chan time.Time, 1)
	ready <- c.Now()
	return ready
}

func (c *managedClock) requestedDelays() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]time.Duration(nil), c.delays...)
}

// newManaged builds a supervisor with the test clock wired in.
func newManaged(t *testing.T, cfg ManagedConfig) (*ManagedServer, *managedClock) {
	t.Helper()
	clock := newManagedClock()
	cfg.Now = clock.Now
	cfg.After = clock.After
	if cfg.SpawnWait == 0 {
		cfg.SpawnWait = 10 * time.Second
	}
	m := NewManagedServer(cfg)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = m.Stop(ctx)
	})
	return m, clock
}

// awaitState waits for the supervisor to report a state.
func awaitState(t *testing.T, m *ManagedServer, want ManagedState) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		if m.State() == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("managed child never reached %s; state %s (err %v)", want, m.State(), m.Err())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// writeDiscovery lays down a discovery file the way the daemon does, for
// attach and stale-file tests.
func writeDiscovery(t *testing.T, dir, endpoint, fingerprint string, pid int) {
	t.Helper()
	body := fmt.Sprintf(`{"pid":%d,"endpoint":%q,"protocolVersion":"1.0.0","serverVersion":"test","fingerprint":%q,"startedAt":%d}`,
		pid, endpoint, fingerprint, time.Now().UnixMilli())
	path := filepath.Join(dir, "server.json")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(path, 0o600)
}

// The app starts the bundled child, the child writes the discovery file
// atomically with 0600, the supervisor reads the endpoint from that file
// alone, and stopping signals the child and leaves no discovery file.
func TestManagedSpawnAndStop(t *testing.T) {
	dir := t.TempDir()
	m, _ := newManaged(t, spawnConfig(dir))

	ctx := context.Background()
	if err := m.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	awaitState(t, m, ManagedRunning)
	if !m.SpawnedByUs() {
		t.Errorf("SpawnedByUs = false, want true after a spawn")
	}
	if m.Endpoint() == "" {
		t.Errorf("Endpoint is empty; the supervisor never read the discovery file")
	}
	if m.PID() == 0 {
		t.Errorf("PID is zero; the supervisor did not record the child's process")
	}
	// The fingerprint is the discovery file's own: the certificate the
	// child generated under its state directory.
	if reported, err := readManagedDiscovery(dir); err != nil {
		t.Fatalf("discovery file: %v", err)
	} else if m.Fingerprint() != reported.Fingerprint {
		t.Errorf("Fingerprint = %q, want the child's %q", m.Fingerprint(), reported.Fingerprint)
	}

	// The discovery file the child wrote is 0600.
	info, err := os.Stat(filepath.Join(dir, "server.json"))
	if err != nil {
		t.Fatalf("discovery file: %v", err)
	}
	if got := info.Mode().Perm(); runtime.GOOS != "windows" && got != 0o600 {
		t.Errorf("discovery file mode = %o, want 600", got)
	}

	stopCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := m.Stop(stopCtx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	awaitState(t, m, ManagedIdle)
	if _, err := os.Stat(filepath.Join(dir, "server.json")); !os.IsNotExist(err) {
		t.Errorf("discovery file survived Stop: %v", err)
	}
}

// A second launch attaches to the healthy instance instead of starting a
// duplicate, and quitting an attached server leaves the child alone.
func TestManagedAttachDoesNotDuplicate(t *testing.T) {
	dir := t.TempDir()
	live := spawnConfig(dir)
	endpoint, _ := startLivingChild(t, dir)

	m, _ := newManaged(t, ManagedConfig{
		Binary:   live.Binary,
		StateDir: dir,
		// A spawn would write nothing and exit at once, so reaching
		// attached proves the supervisor chose the attach path.
		SpawnArgs: []string{"-test.run=TestManagedChildHelper$"},
		Env:       append([]string{helperEnv + "=1"}, "ARTEMIS_UI_TEST_NO_LISTEN=1", "ARTEMIS_UI_TEST_NO_DISCOVERY=1"),
		Stderr:    io.Discard,
	})
	if err := m.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	awaitState(t, m, ManagedAttached)
	if m.SpawnedByUs() {
		t.Errorf("SpawnedByUs = true, want false for an attached instance")
	}
	if m.Endpoint() != endpoint {
		t.Errorf("Endpoint = %q, want the live child's %q", m.Endpoint(), endpoint)
	}

	// Quitting stops only a child this app spawned.
	stopCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := m.Stop(stopCtx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "server.json")); err != nil {
		t.Errorf("the attached child's discovery file vanished: %v", err)
	}
}

// A stale discovery file a crashed child left behind is never trusted: the
// supervisor removes it and spawns a fresh child, and only the fresh child's
// own PID makes its file the one that counts.
func TestManagedNeverGuessesPort(t *testing.T) {
	dir := t.TempDir()
	writeDiscovery(t, dir, "http://127.0.0.1:1", "sha256:0000000000000000000000000000000000000000000000000000000000000000", 424242)

	m, _ := newManaged(t, spawnConfig(dir))
	if err := m.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	awaitState(t, m, ManagedRunning)
	if m.Endpoint() == "http://127.0.0.1:1" {
		t.Errorf("the supervisor trusted the stale endpoint %q", m.Endpoint())
	}
	if m.PID() == 424242 {
		t.Errorf("the supervisor trusted the stale PID")
	}
}

// A crashed child restarts on the documented 1/2/4/8-second schedule, capped
// at five attempts per ten minutes, and gives up after the cap.
func TestManagedCrashBackoff(t *testing.T) {
	dir := t.TempDir()
	// The child never writes a discovery file and exits at once, so every
	// restart crashes too.
	m, clock := newManaged(t, spawnConfig(dir,
		"ARTEMIS_UI_TEST_NO_LISTEN=1", "ARTEMIS_UI_TEST_NO_DISCOVERY=1", "ARTEMIS_UI_TEST_EXIT_NOW=1"))

	if err := m.Start(context.Background()); err != nil {
		t.Fatalf("Start with a permanently crashing child: %v", err)
	}
	awaitState(t, m, ManagedFailed)

	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 8 * time.Second}
	got := clock.requestedDelays()
	if len(got) != len(want) {
		t.Fatalf("backoff delays = %v (n=%d), want %v", got, len(got), want)
	}
	for i, d := range want {
		if got[i] != d {
			t.Errorf("backoff delay %d = %s, want %s", i+1, got[i], d)
		}
	}
	if err := m.Err(); err == nil {
		t.Errorf("a failed supervisor must carry the reason")
	}
}

// A child that crashes once and then comes back healthy is restarted, and
// the supervisor returns to running with the fresh child's endpoint.
func TestManagedRestartRecovers(t *testing.T) {
	dir := t.TempDir()
	// The child crashes once, 250 ms after discovery, then stays up.
	m, _ := newManaged(t, spawnConfig(dir,
		"ARTEMIS_UI_TEST_CRASH_MS=250", "ARTEMIS_UI_TEST_CRASH_ONCE=1"))

	ctx := context.Background()
	if err := m.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	awaitState(t, m, ManagedRunning)
	firstPID := m.PID()
	if firstPID == 0 {
		t.Fatalf("no PID after the first run")
	}

	// The restart must land on the fresh child: a new PID, running again.
	for deadline := time.Now().Add(15 * time.Second); m.State() != ManagedRunning || m.PID() == firstPID; {
		if time.Now().After(deadline) {
			t.Fatalf("the child never came back; state %s (err %v)", m.State(), m.Err())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if m.Endpoint() == "" {
		t.Errorf("endpoint lost after the restart")
	}
	if m.PID() == firstPID {
		t.Errorf("the PID did not change across the restart")
	}
}

// Ten minutes of stable running resets the restart window, so an old crash
// run does not count against a later one; a fresh Start starts a fresh
// window, too.
func TestManagedStabilityResetsWindow(t *testing.T) {
	dir := t.TempDir()
	// Crash on every run: the child writes nothing and exits at once.
	m, clock := newManaged(t, spawnConfig(dir,
		"ARTEMIS_UI_TEST_NO_LISTEN=1", "ARTEMIS_UI_TEST_NO_DISCOVERY=1", "ARTEMIS_UI_TEST_EXIT_NOW=1"))

	ctx := context.Background()
	if err := m.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	awaitState(t, m, ManagedFailed)
	if got := len(clock.requestedDelays()); got != 5 {
		t.Fatalf("attempts before giving up = %d, want 5", got)
	}

	// Ten minutes pass; the window clears. A fresh Start schedules five
	// restarts again.
	clock.Advance(10 * time.Minute)
	if err := m.Start(ctx); err != nil {
		t.Fatalf("Start after the window cleared: %v", err)
	}
	awaitState(t, m, ManagedFailed)
	if got := len(clock.requestedDelays()); got != 10 {
		t.Errorf("attempts after the reset = %d, want 10 (a fresh window)", got)
	}
}

// An attached instance is not the app's child, so nobody waits on its exit.
// When it goes away the supervisor must notice through its health watch and
// spawn its own child instead of keeping a dead endpoint forever.
func TestManagedAttachedDeathSpawns(t *testing.T) {
	dir := t.TempDir()
	attachedEndpoint, _ := startLivingChild(t, dir)

	var mu sync.Mutex
	probes := 0
	cfg := spawnConfig(dir)
	cfg.AttachProbeInterval = 10 * time.Millisecond
	cfg.Probe = func(_ context.Context, endpoint, _ string) error {
		mu.Lock()
		defer mu.Unlock()
		if endpoint != attachedEndpoint {
			return nil // the spawned child's fresh endpoint
		}
		probes++
		if probes == 1 {
			return nil // the attach probe: the instance is healthy
		}
		return errors.New("the attached instance went away")
	}
	m, _ := newManaged(t, cfg)
	if err := m.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	awaitState(t, m, ManagedAttached)
	attachedPID := m.PID()

	// The watch's failed probes must hand the round to the spawn path.
	awaitState(t, m, ManagedRunning)
	if m.PID() == attachedPID {
		t.Errorf("PID = %d still names the dead attached instance", m.PID())
	}
	if !m.SpawnedByUs() {
		t.Errorf("SpawnedByUs = false after the attached instance died")
	}
	if endpoint := m.Endpoint(); endpoint == "" || endpoint == attachedEndpoint {
		t.Errorf("Endpoint = %q, want the spawned child's fresh endpoint", endpoint)
	}
}

// A transient probe failure does not write off a live instance: the attach
// path retries the probe, attaches on the first success, and leaves the
// live instance's discovery file exactly where it is.
func TestManagedAttachProbeRetries(t *testing.T) {
	dir := t.TempDir()
	if _, fingerprint := startLivingChild(t, dir); fingerprint == "" {
		t.Fatalf("the living child reported no fingerprint")
	}

	calls := 0
	cfg := spawnConfig(dir)
	cfg.Probe = func(ctx context.Context, endpoint, fingerprint string) error {
		calls++
		if calls <= 2 {
			return fmt.Errorf("probe %d fails", calls)
		}
		return nil
	}
	m, _ := newManaged(t, cfg)
	if err := m.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	awaitState(t, m, ManagedAttached)
	if calls < 3 {
		t.Errorf("probe calls = %d, want at least 3 (two failing, one passing)", calls)
	}
	if _, err := os.Stat(filepath.Join(dir, "server.json")); err != nil {
		t.Errorf("the live instance's discovery file was destroyed: %v", err)
	}
}

// A child that cannot report its discovery file never leaves the supervisor
// guessing: after the restart cap, the state is failed with a reason.
func TestManagedStartFailure(t *testing.T) {
	dir := t.TempDir()
	m, _ := newManaged(t, ManagedConfig{
		Binary:    os.Args[0],
		StateDir:  dir,
		SpawnArgs: []string{"-test.run=TestManagedChildHelper$"},
		Env:       []string{helperEnv + "=1", helperRaceExitSleep, "ARTEMIS_UI_TEST_STATE=" + dir, "ARTEMIS_UI_TEST_NO_DISCOVERY=1", "ARTEMIS_UI_TEST_NO_LISTEN=1", "ARTEMIS_UI_TEST_EXIT_NOW=1"},
		Stderr:    io.Discard,
	})
	if err := m.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	// The child dies before reporting on every attempt; the supervisor gives
	// up after the cap and reports the reason.
	awaitState(t, m, ManagedFailed)
	if err := m.Err(); err == nil {
		t.Errorf("a failed supervisor must carry the reason")
	}
}

// The health probe is pluggable: the supervisor probes the discovered
// endpoint before it reports running or attached.
func TestManagedProbeGate(t *testing.T) {
	dir := t.TempDir()
	calls := 0
	cfg := spawnConfig(dir)
	cfg.Probe = func(ctx context.Context, endpoint, fingerprint string) error {
		calls++
		if endpoint == "" {
			t.Errorf("probed an empty endpoint")
		}
		// The probed fingerprint is the discovery file's own — the
		// certificate the child generated under its state directory.
		if reported, err := readManagedDiscovery(dir); err != nil {
			t.Errorf("read the discovery file at probe %d: %v", calls, err)
		} else if fingerprint != reported.Fingerprint {
			t.Errorf("probed %q with fingerprint %q, want %q", endpoint, fingerprint, reported.Fingerprint)
		}
		// The first two probes fail, the rest succeed.
		if calls <= 2 {
			return fmt.Errorf("probe %d fails", calls)
		}
		return nil
	}
	m, _ := newManaged(t, cfg)
	if err := m.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	awaitState(t, m, ManagedRunning)
	if calls < 3 {
		t.Errorf("probe calls = %d, want at least 3 (two failing, one passing)", calls)
	}
}

// The built-in health probe is bounded on every scheme: an endpoint that
// accepts the connection and never answers returns an error when the probe
// timeout passes, not a hung request that holds the supervision in Starting
// forever.
func TestProbeManagedHealthIsBounded(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	// A server whose handler never answers: the request stalls past any
	// handshake, the way a wedged child would.
	server := &http.Server{Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		<-make(chan struct{})
	})}
	go func() { _ = server.Serve(ln) }()

	done := make(chan error, 1)
	go func() {
		done <- probeManagedHealth(context.Background(), "http://"+ln.Addr().String(), "")
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Errorf("a stalled endpoint answered healthy")
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("the probe hung past its bound")
	}
}

// A probe that hangs cannot hold the supervision in Starting: the spawn
// wait bounds the probes, the round ends on its deadline, and the child
// goes onto the restart schedule until supervision gives up.
func TestManagedSpawnWaitBoundsAHungProbe(t *testing.T) {
	dir := t.TempDir()
	// The probe honors its context and blocks until the bound cancels it,
	// so the round can only end through the spawn wait.
	var probeCtxErr error
	cfg := spawnConfig(dir)
	cfg.SpawnWait = 300 * time.Millisecond
	cfg.Probe = func(ctx context.Context, endpoint, fingerprint string) error {
		<-ctx.Done()
		probeCtxErr = ctx.Err()
		return ctx.Err()
	}
	// The deadline is wall-clock, so this one runs on the real clock; the
	// restart delays still release at once so the cap is reached fast.
	clock := newManagedClock()
	cfg.After = clock.After
	m := NewManagedServer(cfg)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = m.Stop(ctx)
	})

	if err := m.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	awaitState(t, m, ManagedFailed)
	if probeCtxErr == nil {
		t.Errorf("the hung probe never saw its context cancelled")
	}
	if err := m.Err(); err == nil {
		t.Errorf("a failed supervisor must carry the reason")
	}
}
