//go:build e2e

package e2e_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// sshE2EServer is a minimal real SSH server for desktop real-window tests:
// it executes session commands locally under a hermetic HOME so the real
// embedded bootstrap script runs against the host's real `uname -s`.
type sshE2EServer struct {
	listener     net.Listener
	hostSigner   ssh.Signer
	password     string
	hermeticHome string
	authAttempts atomic.Int32

	mu     sync.Mutex
	closed bool
	wg     sync.WaitGroup
}

func startSSHE2EServer(t *testing.T, password, home string) *sshE2EServer {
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
	s := &sshE2EServer{listener: ln, hostSigner: signer, password: password, hermeticHome: home}
	t.Cleanup(s.Close)
	go s.acceptLoop()
	return s
}

func (s *sshE2EServer) addrPort() (string, int) {
	host, portStr, _ := net.SplitHostPort(s.listener.Addr().String())
	p, _ := strconv.Atoi(portStr)
	return host, p
}

func (s *sshE2EServer) Close() {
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

func (s *sshE2EServer) acceptLoop() {
	for {
		nc, err := s.listener.Accept()
		if err != nil {
			return
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.serve(nc)
		}()
	}
}

func (s *sshE2EServer) serve(nc net.Conn) {
	defer nc.Close()
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(_ ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			s.authAttempts.Add(1)
			if string(pass) == s.password {
				return nil, nil
			}
			return nil, errors.New("invalid password")
		},
	}
	cfg.AddHostKey(s.hostSigner)
	sc, chans, reqs, err := ssh.NewServerConn(nc, cfg)
	if err != nil {
		return
	}
	defer sc.Close()
	go ssh.DiscardRequests(reqs)
	for newCh := range chans {
		if newCh.ChannelType() != "session" {
			_ = newCh.Reject(ssh.UnknownChannelType, "unsupported")
			continue
		}
		ch, creqs, err := newCh.Accept()
		if err != nil {
			continue
		}
		go func() {
			defer ch.Close()
			started := false
			for req := range creqs {
				if req.Type != "exec" || started {
					if req.WantReply {
						_ = req.Reply(false, nil)
					}
					continue
				}
				var payload struct{ Command string }
				if ssh.Unmarshal(req.Payload, &payload) != nil {
					continue
				}
				started = true
				if req.WantReply {
					_ = req.Reply(true, nil)
				}
				cmd := exec.Command("/bin/sh", "-c", payload.Command)
				stdin, serr := cmd.StdinPipe()
				if serr != nil {
					continue
				}
				cmd.Stdout = ch
				cmd.Stderr = ch.Stderr()
				// Hermetic remote HOME: on non-Linux probe fails before any write,
				// so this directory must stay completely empty at the end.
				cmd.Env = append(os.Environ(), "HOME="+s.hermeticHome, "USERPROFILE="+s.hermeticHome)
				if cmd.Start() != nil {
					continue
				}
				go func() { _, _ = io.Copy(stdin, ch); _ = stdin.Close() }()
				go func() {
					err := cmd.Wait()
					code := 0
					if err != nil {
						code = 1
						var ee *exec.ExitError
						if errors.As(err, &ee) {
							code = ee.ExitCode()
						}
					}
					_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{uint32(code)}))
					_ = ch.CloseWrite()
					_ = ch.Close()
				}()
			}
		}()
	}
}

// Non-Linux target over real SSH: password is held until SSH host fingerprint
// is explicitly trusted in the real desktop window, then the real script
// refuses Darwin with nothing written and no server added to the registry.
func TestSSHBootstrapNonLinuxRefusesInRealWindow(t *testing.T) {
	home := t.TempDir()
	const password = "e2e-ssh-password-123456"
	srv := startSSHE2EServer(t, password, home)
	host, port := srv.addrPort()

	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"a reply"}}},
		workspaceFiles:    map[string]string{"README.md": "# ssh e2e\n"},
		registerWorkspace: true,
	})
	openSettings(f)
	gotoSettingsPage(f, "servers", "servers-add")
	beforeTiles := 0
	for _, n := range f.client.tree(f.winID).Nodes {
		if strings.Contains(string(n.Key), "server-tile-") {
			beforeTiles++
		}
	}
	f.pressMenuButton("servers-add", "Add via SSH")
	f.waitTree(10*time.Second, "the SSH dialog to open", func(s *treeSnapshot) bool {
		return s.byKey("servers-ssh-panel") != nil
	})

	f.typeInto("ssh-host", host)
	f.typeInto("ssh-port", strconv.Itoa(port))
	f.typeInto("ssh-user", "e2e-user")
	f.typeInto("ssh-password", password)
	f.waitTree(5*time.Second, "SSH submit to enable", func(s *treeSnapshot) bool {
		n := s.byKey("ssh-submit")
		return n != nil && !n.Disabled()
	})
	f.press("ssh-submit")

	f.waitTree(15*time.Second, "the SSH host key trust prompt", func(s *treeSnapshot) bool {
		return s.byRole("button", "Trust and continue") != nil
	})
	if got := srv.authAttempts.Load(); got != 0 {
		t.Fatalf("password was sent %d times before host fingerprint confirmation, want 0", got)
	}
	trustBtn := f.client.tree(f.winID).byRole("button", "Trust and continue")
	f.pressNode(trustBtn)

	f.waitTree(20*time.Second, "the non-Linux refusal error", func(s *treeSnapshot) bool {
		return s.hasText("not Linux")
	})
	entries, err := os.ReadDir(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("non-Linux probe wrote %d entries into remote HOME, want 0", len(entries))
	}
	if got := srv.authAttempts.Load(); got != 1 {
		t.Fatalf("password auth attempts after trust = %d, want 1", got)
	}

	// Close the failed dialog and confirm the registry gained no server tile.
	f.pressInDialog("servers-ssh-panel", "Close")
	f.waitTree(5*time.Second, "the SSH dialog to close", func(s *treeSnapshot) bool {
		return s.byKey("servers-ssh-panel") == nil
	})
	snap := f.client.tree(f.winID)
	afterTiles := 0
	for _, n := range snap.Nodes {
		if strings.Contains(string(n.Key), "server-tile-") {
			afterTiles++
		}
	}
	if afterTiles != beforeTiles {
		t.Fatalf("server tile count changed from %d to %d after non-Linux refusal", beforeTiles, afterTiles)
	}
}
