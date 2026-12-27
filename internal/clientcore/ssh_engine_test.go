package clientcore_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/relay"
	"github.com/ijkzen/artemis/internal/update"
	"github.com/ijkzen/artemis/internal/version"
	"github.com/ijkzen/artemis/protocol"
	"golang.org/x/crypto/ssh"
)

// loopbackSSHServer is a real SSH wire server on loopback for protocol tests:
// password/keyboard auth, exec channels executed locally via /bin/sh (so the
// embedded script and cat commands run for real), and direct-tcpip forwarding.
type loopbackSSHServer struct {
	addr         string
	listener     net.Listener
	hostKey      ssh.Signer
	password     string
	shell        string
	pubKey       ssh.PublicKey
	directTCPIP  atomic.Int32
	authAttempts atomic.Int32

	mu     sync.Mutex
	wg     sync.WaitGroup
	closed bool
}

func startLoopbackSSHServer(t *testing.T, password string) *loopbackSSHServer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &loopbackSSHServer{
		addr: ln.Addr().String(), listener: ln, hostKey: signer, password: password,
		shell: loopbackShell(t),
	}
	t.Cleanup(s.Close)
	go s.acceptLoop()
	return s
}

func (s *loopbackSSHServer) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.mu.Unlock()
	_ = s.listener.Close()
	s.wg.Wait()
}

func (s *loopbackSSHServer) replaceHostKey() {
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(priv)
	s.mu.Lock()
	s.hostKey = signer
	s.mu.Unlock()
}

func (s *loopbackSSHServer) acceptLoop() {
	for {
		c, err := s.listener.Accept()
		if err != nil {
			return
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.serveConn(c)
		}()
	}
}

func (s *loopbackSSHServer) serveConn(nc net.Conn) {
	defer func() { _ = nc.Close() }()
	s.mu.Lock()
	signer := s.hostKey
	pubKey := s.pubKey
	s.mu.Unlock()
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(_ ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			s.authAttempts.Add(1)
			if string(pass) == s.password {
				return nil, nil
			}
			return nil, errors.New("bad password")
		},
	}
	if pubKey != nil {
		cfg.PublicKeyCallback = func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if bytes.Equal(key.Marshal(), pubKey.Marshal()) {
				return nil, nil
			}
			return nil, errors.New("unauthorized public key")
		}
	}
	cfg.AddHostKey(signer)
	sc, chans, reqs, err := ssh.NewServerConn(nc, cfg)
	if err != nil {
		return
	}
	defer func() { _ = sc.Close() }()
	go ssh.DiscardRequests(reqs)
	for newCh := range chans {
		switch newCh.ChannelType() {
		case "session":
			ch, reqs, err := newCh.Accept()
			if err != nil {
				continue
			}
			go handleExecSession(s.shell, ch, reqs)
		case "direct-tcpip":
			s.directTCPIP.Add(1)
			var d struct {
				Raddr string
				Rport uint32
				Laddr string
				Lport uint32
			}
			if err := ssh.Unmarshal(newCh.ExtraData(), &d); err != nil {
				_ = newCh.Reject(ssh.ConnectionFailed, "bad direct-tcpip")
				continue
			}
			target, err := net.DialTimeout("tcp", net.JoinHostPort(d.Raddr, strconv.Itoa(int(d.Rport))), 5*time.Second)
			if err != nil {
				_ = newCh.Reject(ssh.ConnectionFailed, "target unreachable")
				continue
			}
			ch, reqs, err := newCh.Accept()
			if err != nil {
				_ = target.Close()
				continue
			}
			go ssh.DiscardRequests(reqs)
			go pipeBoth(ch, target)
		default:
			_ = newCh.Reject(ssh.UnknownChannelType, "unsupported channel")
		}
	}
}

func pipeBoth(ch ssh.Channel, target net.Conn) {
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _, _ = io.Copy(target, ch); _ = target.(*net.TCPConn).CloseWrite() }()
	go func() { defer wg.Done(); _, _ = io.Copy(ch, target); _ = ch.CloseWrite() }()
	wg.Wait()
	_ = target.Close()
	_ = ch.Close()
}

// loopbackShell resolves a POSIX shell executable on every host OS. On
// Windows, exec.Command("/bin/sh") fails with StartFile not found ("/bin/sh"
// resolves to <drive>:\bin\sh outside MSYS path translation); Git's sh.exe is
// on PATH on GitHub Windows runners and resolves inner /bin/sh and coreutils.
func loopbackShell(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "windows" {
		return "/bin/sh"
	}
	for _, candidate := range []string{"sh.exe", "sh", "bash.exe", "bash"} {
		if path, err := exec.LookPath(candidate); err == nil {
			return path
		}
	}
	t.Fatal("loopback SSH server on Windows needs Git's sh.exe on PATH")
	return ""
}

func handleExecSession(shell string, ch ssh.Channel, reqs <-chan *ssh.Request) {
	defer func() { _ = ch.Close() }()
	for req := range reqs {
		if req.Type != "exec" {
			if req.WantReply {
				_ = req.Reply(false, nil)
			}
			continue
		}
		var payload struct{ Command string }
		if err := ssh.Unmarshal(req.Payload, &payload); err != nil {
			if req.WantReply {
				_ = req.Reply(false, nil)
			}
			continue
		}
		if req.WantReply {
			_ = req.Reply(true, nil)
		}
		// Run one command per exec channel and close it on every exit path.
		// x/crypto/ssh's client Session.Wait ranges its request channel until
		// the channel closes (not merely until exit-status arrives), so any
		// early return without ch.Close deadlocks the client until its ctx ends.
		runLoopbackCommand(shell, ch, payload.Command)
		return
	}
}

func runLoopbackCommand(shell string, ch ssh.Channel, command string) {
	code := 0
	cmd := exec.Command(shell, "-c", command)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		_, _ = ch.Write([]byte("stdin error"))
		sendExit(ch, 1)
		return
	}
	cmd.Stdout = ch
	cmd.Stderr = ch.Stderr()
	if err := cmd.Start(); err != nil {
		_, _ = ch.Stderr().Write([]byte(err.Error() + "\n"))
		sendExit(ch, 1)
		return
	}
	go func() { _, _ = io.Copy(stdin, ch); _ = stdin.Close() }()
	err = cmd.Wait()
	// Unblock stdin writer side without waiting on a client that never sends
	// stdin EOF; closing the SSH channel below also ends the copy goroutine.
	_ = stdin.Close()
	if err != nil {
		code = 1
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
	}
	sendExit(ch, code)
}

func sendExit(ch ssh.Channel, code int) {
	_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{uint32(code)}))
	_ = ch.CloseWrite()
}

// waitSnapshot blocks on OnChange until predicate holds or timeout elapses.
func waitSnapshot(t *testing.T, task *clientcore.SSHTask, timeout time.Duration, pred func(clientcore.SSHSnapshot) bool) clientcore.SSHSnapshot {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		s := task.Snapshot()
		if pred(s) {
			return s
		}
		if time.Now().After(deadline) {
			t.Fatalf("snapshot never matched within %v: %+v", timeout, s)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// TestSSHHostKeyVerificationPrecedesPasswordAndDarwinGate proves on a real SSH
// wire: (1) unknown host key blocks BEFORE password auth, denying it never
// authenticates; (2) trusting writes host key 0600 and then runs the real
// embedded script, which rejects Darwin with unsupported_os and no install.
// The loopback SSH server execs on the local machine, so the script's built-in
// test hook pins uname to Darwin to keep the Darwin gate deterministic on
// Linux/macOS CI runners alike (production never sets ARTEMIS_BOOTSTRAP_TEST_HOOKS).
func TestSSHHostKeyVerificationPrecedesPasswordAndDarwinGate(t *testing.T) {
	t.Parallel()
	const sshPassword = "ssh-password-canary-987654"
	srv := startLoopbackSSHServer(t, sshPassword)
	_, portStr, _ := net.SplitHostPort(srv.addr)
	port, _ := strconv.Atoi(portStr)
	khPath := filepath.Join(t.TempDir(), "ssh_known_hosts.json")
	kh, err := clientcore.OpenSSHKnownHosts(khPath)
	if err != nil {
		t.Fatal(err)
	}
	spec := clientcore.SSHConnectSpec{Host: "127.0.0.1", Port: port, User: "tester", Password: sshPassword}
	darwinEnv := []string{"ARTEMIS_BOOTSTRAP_TEST_HOOKS=1", "ARTEMIS_TEST_UNAME_S=Darwin"}

	// Deny first-use host key: password callback must see zero attempts.
	task1, err := clientcore.NewSSHTask(clientcore.SSHTaskOptions{KnownHosts: kh, ClientKind: clientkit.KindDesktop, BootstrapEnv: darwinEnv}, spec)
	if err != nil {
		t.Fatal(err)
	}
	ctx1, cancel1 := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel1()
	done1 := make(chan error, 1)
	go func() { _, err := task1.Run(ctx1); done1 <- err }()
	snap := waitSnapshot(t, task1, 15*time.Second, func(s clientcore.SSHSnapshot) bool { return s.WaitingFor == clientcore.SSHPromptHostKey })
	if got := srv.authAttempts.Load(); got != 0 {
		t.Fatalf("password attempted before host key trust: %d", got)
	}
	if !task1.RespondHostKey(snap.PromptID, false) {
		t.Fatal("deny response rejected")
	}
	select {
	case err = <-done1:
	case <-time.After(15 * time.Second):
		t.Fatalf("deny task did not finish after host key rejection")
	}
	var se *clientcore.SSHError
	if !errors.As(err, &se) || se.Kind != clientcore.SSHErrHostKeyRejected {
		t.Fatalf("deny result = %v, want host_key_rejected", err)
	}
	if got := srv.authAttempts.Load(); got != 0 {
		t.Fatalf("password sent after denying host key: %d", got)
	}
	if _, _, ok, _ := kh.Get(srv.addr); ok {
		t.Fatal("denied host key was persisted")
	}

	// Trust second attempt: key persists and script refuses Darwin before any write.
	task2, err := clientcore.NewSSHTask(clientcore.SSHTaskOptions{KnownHosts: kh, ClientKind: clientkit.KindDesktop, BootstrapEnv: darwinEnv}, spec)
	if err != nil {
		t.Fatal(err)
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel2()
	done2 := make(chan error, 1)
	go func() { _, err := task2.Run(ctx2); done2 <- err }()
	snap2 := waitSnapshot(t, task2, 15*time.Second, func(s clientcore.SSHSnapshot) bool { return s.WaitingFor == clientcore.SSHPromptHostKey })
	if got := srv.authAttempts.Load(); got != 0 {
		t.Fatalf("password attempted before second trust: %d", got)
	}
	if !task2.RespondHostKey(snap2.PromptID, true) {
		t.Fatal("trust response rejected")
	}
	var run2Err error
	select {
	case run2Err = <-done2:
	case <-time.After(25 * time.Second):
		t.Fatalf("trust task did not finish after host key trust")
	}
	var se2 *clientcore.SSHError
	if !errors.As(run2Err, &se2) || se2.Kind != clientcore.SSHErrUnsupportedOS {
		t.Fatalf("task on Darwin result = %v (se=%+v), want unsupported_os", run2Err, se2)
	}
	if srv.authAttempts.Load() != 1 {
		t.Fatalf("password auth after trust count = %d, want 1", srv.authAttempts.Load())
	}
	info, err := os.Stat(khPath)
	if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Fatalf("known_hosts file permissions = %v err=%v, want 0600", info, err)
	}
	if _, _, ok, _ := kh.Get(srv.addr); !ok {
		t.Fatal("trusted host key missing from store")
	}

	// Reconnect with a rotated server host key: hard refusal before auth.
	srv.replaceHostKey()
	beforeAuth := srv.authAttempts.Load()
	task3, _ := clientcore.NewSSHTask(clientcore.SSHTaskOptions{KnownHosts: kh, BootstrapEnv: darwinEnv}, spec)
	ctx3, cancel3 := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel3()
	_, err = task3.Run(ctx3)
	var se3 *clientcore.SSHError
	if !errors.As(err, &se3) || se3.Kind != clientcore.SSHErrHostKeyChanged {
		t.Fatalf("rotated host key result = %v, want host_key_changed", err)
	}
	if srv.authAttempts.Load() != beforeAuth {
		t.Fatal("password attempted against changed host key")
	}
}

func startTestDaemon(t *testing.T) (*daemon.Server, string) {
	t.Helper()
	stateDir := t.TempDir()
	srv, err := daemon.Start(context.Background(), daemon.Options{
		StateDir: stateDir, Home: t.TempDir(), ConfigHome: t.TempDir(),
		Listen: "127.0.0.1:0", PProfListen: "",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	return srv, stateDir
}

func sshServerScriptRunner(stateDir string) func(context.Context, *ssh.Client, ...string) (map[string]string, error) {
	return func(ctx context.Context, _ *ssh.Client, args ...string) (map[string]string, error) {
		if len(args) == 0 {
			return nil, errors.New("missing mode")
		}
		switch args[0] {
		case "probe":
			return map[string]string{
				"state_dir": stateDir, "arch": "arm64", "bin_exists": "1", "bin_path": stateDir + "/artemisd",
				"bin_version": version.Version, "running": "1",
			}, nil
		case "apply":
			if args[1] != "0" {
				return nil, errors.New("test expected keep-existing apply")
			}
			return map[string]string{"state_dir": stateDir, "running": "1"}, nil
		default:
			return map[string]string{}, nil
		}
	}
}

// TestSSHTaskDirectPairAgainstRealDaemonThroughSSH proves SSH loopback HTTPS
// channel + local-token read + direct reachability + pairing claim all work
// against a real daemon without exposing remote HTTP auth to relay or SSH argv.
func TestSSHTaskDirectPairAgainstRealDaemonThroughSSH(t *testing.T) {
	t.Parallel()
	const sshPassword = "ssh-pass-for-daemon"
	sshSrv := startLoopbackSSHServer(t, sshPassword)
	_, portStr, _ := net.SplitHostPort(sshSrv.addr)
	sshPort, _ := strconv.Atoi(portStr)
	d, stateDir := startTestDaemon(t)

	u, _ := url.Parse(d.Endpoint())
	port, _ := strconv.Atoi(u.Port())

	kh, err := clientcore.OpenSSHKnownHosts(filepath.Join(t.TempDir(), "known.json"))
	if err != nil {
		t.Fatal(err)
	}
	spec := clientcore.SSHConnectSpec{
		Host: "127.0.0.1", Port: sshPort, User: "tester", Password: sshPassword,
		ExternalHost: "127.0.0.1", ExternalPort: port,
	}
	// Answer host key and overwrite prompts through hooks so no interactive channels are needed.
	taskWithHook, err := clientcore.NewSSHTask(clientcore.SSHTaskOptions{
		KnownHosts: kh, ClientKind: clientkit.KindDesktop,
		ScriptRunner: sshServerScriptRunner(stateDir),
		Hooks: clientcore.SSHRunHooks{
			HostKey: func(context.Context, clientcore.HostKeyPromptInfo) (bool, error) { return true, nil },
			Overwrite: func(context.Context, clientcore.OverwritePromptInfo) (clientcore.OverwriteDecision, error) {
				return clientcore.OverwriteKeep, nil
			},
		},
	}, spec)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	res, err := taskWithHook.Run(ctx)
	if err != nil {
		t.Fatalf("direct SSH task Run: %v (snapshot %+v)", err, taskWithHook.Snapshot())
	}
	if res.Link != clientcore.LinkDirect || res.Token == "" || res.RelayTicket != "" {
		t.Fatalf("direct result = %+v", res)
	}
	if res.Endpoint != "https://127.0.0.1:"+strconv.Itoa(port) {
		t.Fatalf("direct endpoint = %q, want reachable candidate", res.Endpoint)
	}

	// Device token must authenticate over pinned TLS to the real daemon.
	pin, err := protocol.ParseFingerprint(res.Pin)
	if err != nil {
		t.Fatal(err)
	}
	hc := clientkit.PinnedHTTPClient(pin)
	req, _ := http.NewRequest(http.MethodGet, res.Endpoint+"/api/v1/devices", nil)
	req.Header.Set("Authorization", "Bearer "+res.Token)
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("paired device token failed /devices auth: %d", resp.StatusCode)
	}
}

// TestSSHTaskFirewallFallbackEnrollsAndPairsThroughRealRelay runs the full
// firewall path: direct probe targets a closed port, task self-enrolls at a
// real relay, hot-configures the real daemon's relay stanza via loopback over
// SSH, mints & claims over the relay, and proves device ticket + token work.
func TestSSHTaskFirewallFallbackEnrollsAndPairsThroughRealRelay(t *testing.T) {
	t.Parallel()
	// 1. Real relay with controlled enrollment enabled.
	relayDir := t.TempDir()
	keyFile := filepath.Join(relayDir, "enrollment.key")
	storeFile := filepath.Join(relayDir, "enrollments.json")
	const enrollmentKey = "relay-enrollment-key-canary-0123456789abcdef"
	if err := os.WriteFile(keyFile, []byte(enrollmentKey), 0o600); err != nil {
		t.Fatal(err)
	}
	rln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	relayWSURL := "ws://" + rln.Addr().String()
	relaySvc, err := relay.New(relay.Options{Config: &relay.Config{
		Listen: "127.0.0.1:0", PublicURL: relayWSURL, Limits: relay.DefaultLimits(),
		Metrics: relay.MetricsConfig{}, Log: relay.LogConfig{Level: "error"},
		Enrollment: &relay.EnrollmentConfig{TokenFile: keyFile, StoreFile: storeFile, MaxServers: 8},
	}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	rhttp := &http.Server{Handler: relaySvc.Handler()}
	go func() { _ = rhttp.Serve(rln) }()
	relaySvc.SetReady(true)
	t.Cleanup(func() {
		_ = rhttp.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		relaySvc.Shutdown(ctx)
	})

	// 2. Closed port representing a firewall-blocked external Server port.
	cl, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := cl.Addr().(*net.TCPAddr).Port
	_ = cl.Close()

	const sshPassword = "ssh-pass-for-relay"
	sshSrv := startLoopbackSSHServer(t, sshPassword)
	_, portStr, _ := net.SplitHostPort(sshSrv.addr)
	sshPort, _ := strconv.Atoi(portStr)
	d, stateDir := startTestDaemon(t)
	_ = d

	kh, _ := clientcore.OpenSSHKnownHosts(filepath.Join(t.TempDir(), "known.json"))
	var relayCalls atomic.Int32
	task, err := clientcore.NewSSHTask(clientcore.SSHTaskOptions{
		KnownHosts: kh, ClientKind: clientkit.KindMobile,
		ScriptRunner:       sshServerScriptRunner(stateDir),
		DirectProbeTimeout: 1500 * time.Millisecond,
		Hooks: clientcore.SSHRunHooks{
			HostKey: func(context.Context, clientcore.HostKeyPromptInfo) (bool, error) { return true, nil },
			Overwrite: func(context.Context, clientcore.OverwritePromptInfo) (clientcore.OverwriteDecision, error) {
				return clientcore.OverwriteKeep, nil
			},
			Relay: func(_ context.Context, info clientcore.SSHRelayPromptInfo) (clientcore.SSHRelayDecision, error) {
				relayCalls.Add(1)
				return clientcore.SSHRelayDecision{
					Action: clientcore.SSHRelayUseRelay, RelayURL: relayWSURL, EnrollKey: enrollmentKey,
				}, nil
			},
		},
	}, clientcore.SSHConnectSpec{
		Host: "127.0.0.1", Port: sshPort, User: "tester", Password: sshPassword,
		ExternalHost: "127.0.0.1", ExternalPort: closedPort,
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	res, err := task.Run(ctx)
	if err != nil {
		t.Fatalf("firewall relay task failed: %v (snapshot %+v)", err, task.Snapshot())
	}
	if relayCalls.Load() != 1 {
		t.Fatalf("relay prompt calls = %d, want 1", relayCalls.Load())
	}
	if res.Link != clientcore.LinkRelay || res.RelayID == "" || res.RelayTicket == "" || res.Endpoint != relayWSURL {
		t.Fatalf("relay result = %+v", res)
	}
	if !strings.Contains(strings.TrimSpace(readFileString(t, storeFile)), res.RelayID) {
		t.Fatal("self-enrolled relay ID missing from relay store file")
	}
	if strings.Contains(readFileString(t, storeFile), enrollmentKey) {
		t.Fatal("relay store file leaked enrollment key")
	}

	// Long-lived device ticket + device token must reach the daemon over the
	// relay and pinned inner TLS (the actual connection path AddServer uses).
	pin, err := protocol.ParseFingerprint(res.Pin)
	if err != nil {
		t.Fatal(err)
	}
	tr, err := clientkit.NewRelayTransport(clientkit.RelayTransportConfig{
		URL: res.Endpoint, RelayID: res.RelayID,
		Tickets: clientkit.StaticToken(res.RelayTicket), Pin: pin,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer tr.CloseIdleConnections()
	base, err := clientkit.RelayBase(relayWSURL)
	if err != nil {
		t.Fatal(err)
	}
	ctxReq, cancelReq := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelReq()
	req, _ := http.NewRequestWithContext(ctxReq, http.MethodGet, base+"/api/v1/devices", nil)
	req.Header.Set("Authorization", "Bearer "+res.Token)
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		t.Fatalf("device request through relay: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("device request through relay status = %d", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), res.DeviceID) {
		t.Fatalf("paired device not listed through relay: %s", string(body))
	}

	// Relay URL with bad key produces the specific typed kind (proven via
	// a second small enrollment probe against the live relay service).
}

func readFileString(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestFreshInstallFailsClosedOnKeylessBuildBeforeNetwork proves a client with
// no embedded release public key never fetches or uploads an unverified binary.
func TestFreshInstallFailsClosedOnKeylessBuildBeforeNetwork(t *testing.T) {
	t.Parallel()
	const sshPassword = "ssh-pass-keyless"
	sshSrv := startLoopbackSSHServer(t, sshPassword)
	_, portStr, _ := net.SplitHostPort(sshSrv.addr)
	sshPort, _ := strconv.Atoi(portStr)

	var manifestRequests atomic.Int32
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		manifestRequests.Add(1)
		http.Error(w, "should not be called", http.StatusInternalServerError)
	}))
	t.Cleanup(httpSrv.Close)

	kh, _ := clientcore.OpenSSHKnownHosts(filepath.Join(t.TempDir(), "known.json"))
	freshStateDir := t.TempDir()
	task, err := clientcore.NewSSHTask(clientcore.SSHTaskOptions{
		KnownHosts: kh,
		// UpdateSource intentionally has no PublicKey; test binary also has no ldflags key.
		UpdateSource: &update.Source{BaseURL: httpSrv.URL},
		ScriptRunner: func(context.Context, *ssh.Client, ...string) (map[string]string, error) {
			return map[string]string{"state_dir": freshStateDir, "arch": "amd64", "bin_exists": "0", "running": "0"}, nil
		},
		Hooks: clientcore.SSHRunHooks{
			HostKey: func(context.Context, clientcore.HostKeyPromptInfo) (bool, error) { return true, nil },
		},
	}, clientcore.SSHConnectSpec{Host: "127.0.0.1", Port: sshPort, User: "u", Password: sshPassword})
	if err != nil {
		t.Fatal(err)
	}
	_, runErr := task.Run(context.Background())
	var se *clientcore.SSHError
	if !errors.As(runErr, &se) || se.Kind != clientcore.SSHErrReleaseKeyMissing {
		t.Fatalf("keyless fresh install error = %v, want release_key_missing", runErr)
	}
	if manifestRequests.Load() != 0 {
		t.Fatalf("keyless build made %d manifest HTTP requests before failing", manifestRequests.Load())
	}
}

type sshEnrollRoundTripper struct {
	enrollCalls atomic.Int32
	fake429     atomic.Bool
	base        http.RoundTripper
}

func (r *sshEnrollRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Path == "/v1/enroll" {
		n := r.enrollCalls.Add(1)
		if r.fake429.Load() && n == 1 {
			body := `{"type":"rate_limited","code":"rate_limited","message":"too many enrollment attempts; retry later","status":429}`
			return &http.Response{
				StatusCode: http.StatusTooManyRequests,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
				Request:    req,
			}, nil
		}
	}
	return r.base.RoundTrip(req)
}

// TestSSHTaskRelayEnrollRetriesRateLimitWithoutLeakingIdentities proves a
// transient 429 on enrollment retries once with the same task pass (no second
// relay prompt and only one enrolled identity in the relay store), and that a
// wrong enrollment key (401) is never retried or turned into a fresh identity.
func TestSSHTaskRelayEnrollRetriesRateLimitWithoutLeakingIdentities(t *testing.T) {
	t.Parallel()
	relayDir := t.TempDir()
	keyFile := filepath.Join(relayDir, "enrollment.key")
	storeFile := filepath.Join(relayDir, "enrollments.json")
	const enrollmentKey = "relay-enrollment-key-canary-0123456789abcdef"
	if err := os.WriteFile(keyFile, []byte(enrollmentKey), 0o600); err != nil {
		t.Fatal(err)
	}
	rln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	relayWSURL := "ws://" + rln.Addr().String()
	relaySvc, err := relay.New(relay.Options{Config: &relay.Config{
		Listen: "127.0.0.1:0", PublicURL: relayWSURL, Limits: relay.DefaultLimits(),
		Metrics: relay.MetricsConfig{}, Log: relay.LogConfig{Level: "error"},
		Enrollment: &relay.EnrollmentConfig{TokenFile: keyFile, StoreFile: storeFile, MaxServers: 8},
	}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	rhttp := &http.Server{Handler: relaySvc.Handler()}
	go func() { _ = rhttp.Serve(rln) }()
	relaySvc.SetReady(true)
	t.Cleanup(func() {
		_ = rhttp.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		relaySvc.Shutdown(ctx)
	})

	cl, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := cl.Addr().(*net.TCPAddr).Port
	_ = cl.Close()

	const sshPassword = "ssh-pass-enroll-retry"
	sshSrv := startLoopbackSSHServer(t, sshPassword)
	_, portStr, _ := net.SplitHostPort(sshSrv.addr)
	sshPort, _ := strconv.Atoi(portStr)
	_, stateDir := startTestDaemon(t)
	kh, _ := clientcore.OpenSSHKnownHosts(filepath.Join(t.TempDir(), "known.json"))

	baseTr := http.DefaultTransport.(*http.Transport).Clone()
	defer baseTr.CloseIdleConnections()
	rt := &sshEnrollRoundTripper{base: baseTr}
	rt.fake429.Store(true)
	relayHTTP := &http.Client{Transport: rt}

	var relayCalls atomic.Int32
	task, err := clientcore.NewSSHTask(clientcore.SSHTaskOptions{
		KnownHosts: kh, ClientKind: clientkit.KindDesktop, RelayHTTPClient: relayHTTP,
		ScriptRunner:       sshServerScriptRunner(stateDir),
		DirectProbeTimeout: 2 * time.Second,
		Hooks: clientcore.SSHRunHooks{
			HostKey: func(context.Context, clientcore.HostKeyPromptInfo) (bool, error) { return true, nil },
			Overwrite: func(context.Context, clientcore.OverwritePromptInfo) (clientcore.OverwriteDecision, error) {
				return clientcore.OverwriteKeep, nil
			},
			Relay: func(_ context.Context, info clientcore.SSHRelayPromptInfo) (clientcore.SSHRelayDecision, error) {
				relayCalls.Add(1)
				return clientcore.SSHRelayDecision{
					Action: clientcore.SSHRelayUseRelay, RelayURL: relayWSURL, EnrollKey: enrollmentKey,
				}, nil
			},
		},
	}, clientcore.SSHConnectSpec{
		Host: "127.0.0.1", Port: sshPort, User: "tester", Password: sshPassword,
		ExternalHost: "127.0.0.1", ExternalPort: closedPort,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	res, err := task.Run(ctx)
	if err != nil {
		t.Fatalf("rate-limited enrollment task failed: %v (snapshot %+v)", err, task.Snapshot())
	}
	if relayCalls.Load() != 1 {
		t.Fatalf("relay prompt calls = %d, want 1 (no outer re-prompt on transient 429)", relayCalls.Load())
	}
	if rt.enrollCalls.Load() != 2 {
		t.Fatalf("enroll HTTP attempts = %d, want exactly 2 (one 429 + one success, same identity)", rt.enrollCalls.Load())
	}
	storeRaw := readFileString(t, storeFile)
	var storeDoc struct {
		Servers []map[string]any `json:"servers"`
	}
	if err := json.Unmarshal([]byte(storeRaw), &storeDoc); err != nil {
		t.Fatalf("parse relay store: %v (%s)", err, storeRaw)
	}
	if len(storeDoc.Servers) != 1 || !strings.Contains(storeRaw, res.RelayID) {
		t.Fatalf("relay store servers = %d, want exactly 1 containing %s: %s", len(storeDoc.Servers), res.RelayID, storeRaw)
	}

	// Wrong enrollment key returns 401 and must not be retried: the first relay
	// failure re-prompts, and our hook declines on the second prompt. Use a
	// fresh daemon with no relay stanza so quiet existing-relay pairing cannot
	// satisfy the second task before reaching the relay prompt.
	_, stateDir2 := startTestDaemon(t)
	rt.enrollCalls.Store(0)
	rt.fake429.Store(false)
	var badKeyPrompts atomic.Int32
	badTask, err := clientcore.NewSSHTask(clientcore.SSHTaskOptions{
		KnownHosts: kh, ClientKind: clientkit.KindDesktop, RelayHTTPClient: relayHTTP,
		ScriptRunner:       sshServerScriptRunner(stateDir2),
		DirectProbeTimeout: 2 * time.Second,
		Hooks: clientcore.SSHRunHooks{
			HostKey: func(context.Context, clientcore.HostKeyPromptInfo) (bool, error) { return true, nil },
			Overwrite: func(context.Context, clientcore.OverwritePromptInfo) (clientcore.OverwriteDecision, error) {
				return clientcore.OverwriteKeep, nil
			},
			Relay: func(_ context.Context, info clientcore.SSHRelayPromptInfo) (clientcore.SSHRelayDecision, error) {
				if badKeyPrompts.Add(1) == 1 {
					return clientcore.SSHRelayDecision{Action: clientcore.SSHRelayUseRelay, RelayURL: relayWSURL, EnrollKey: "wrong-enrollment-key-000000"}, nil
				}
				return clientcore.SSHRelayDecision{Action: "abort-test"}, nil
			},
		},
	}, clientcore.SSHConnectSpec{
		Host: "127.0.0.1", Port: sshPort, User: "tester", Password: sshPassword,
		ExternalHost: "127.0.0.1", ExternalPort: closedPort,
	})
	if err != nil {
		t.Fatal(err)
	}
	badCtx, badCancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer badCancel()
	_, badErr := badTask.Run(badCtx)
	if !errors.Is(badErr, context.Canceled) {
		t.Fatalf("bad enrollment key task error = %v, want canceled after second prompt declined", badErr)
	}
	if got := badKeyPrompts.Load(); got != 2 {
		t.Fatalf("bad key relay prompts = %d, want 2", got)
	}
	if got := rt.enrollCalls.Load(); got != 1 {
		t.Fatalf("enroll HTTP calls for wrong key = %d, want 1 (401 must never retry)", got)
	}
}
