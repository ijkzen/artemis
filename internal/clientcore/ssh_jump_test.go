package clientcore_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"golang.org/x/crypto/ssh"
)

// TestSSHProxyJumpChainReachesTargetThroughBastion proves multi-hop traffic
// actually traverses the bastion: a client public key authenticates to the
// jump host from IdentityFile (target password not used there), a second TCP
// hop opens to the target SSH server, the target password authenticates there,
// and a full SSH loopback pairing completes. Host keys of both hops are
// independently verified.
func TestSSHProxyJumpChainReachesTargetThroughBastion(t *testing.T) {
	t.Parallel()
	jumpPub, jumpPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(jumpPriv, "")
	if err != nil {
		t.Fatal(err)
	}
	pemBytes := pem.EncodeToMemory(block)
	keyPath := filepath.Join(t.TempDir(), "jump_id")
	if err := os.WriteFile(keyPath, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	pubKey, err := ssh.NewPublicKey(jumpPub)
	if err != nil {
		t.Fatal(err)
	}

	jumpSrv := startLoopbackSSHServer(t, "unused-jump-password")
	jumpSrv.mu.Lock()
	jumpSrv.pubKey = pubKey
	jumpSrv.mu.Unlock()
	jumpHost, jumpPort := hostPortOf(jumpSrv.addr)

	const targetPassword = "target-only-password-123"
	targetSrv := startLoopbackSSHServer(t, targetPassword)
	_, targetSSHPort := hostPortOf(targetSrv.addr)

	_, stateDir := startTestDaemon(t)
	raw, err := os.ReadFile(filepath.Join(stateDir, "server.json"))
	if err != nil {
		t.Fatal(err)
	}
	var disc struct {
		Endpoint string `json:"endpoint"`
	}
	if err := json.Unmarshal(raw, &disc); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(disc.Endpoint)
	if err != nil {
		t.Fatal(err)
	}
	realDaemonPort, _ := strconv.Atoi(u.Port())

	home := t.TempDir()
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfgText := "Host bastion\n  HostName " + jumpHost + "\n  Port " + strconv.Itoa(jumpPort) +
		"\n  User jumpuser\n  IdentityFile " + keyPath + "\n"
	configPath := filepath.Join(sshDir, "config")
	if err := os.WriteFile(configPath, []byte(cfgText), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, err := clientcore.LoadSSHConfigHosts(configPath, home)
	if err != nil || len(entries) != 1 {
		t.Fatalf("LoadSSHConfigHosts: %+v err=%v", entries, err)
	}
	jumps, err := clientcore.ResolveSSHProxyJump("bastion", entries)
	if err != nil || len(jumps) != 1 {
		t.Fatalf("ResolveSSHProxyJump: %+v err=%v", jumps, err)
	}

	kh, err := clientcore.OpenSSHKnownHosts(filepath.Join(t.TempDir(), "kh.json"))
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var seenHostKeys []string
	task, err := clientcore.NewSSHTask(clientcore.SSHTaskOptions{
		KnownHosts: kh, ClientKind: clientkit.KindDesktop,
		ScriptRunner: sshServerScriptRunner(stateDir),
		Hooks: clientcore.SSHRunHooks{
			HostKey: func(_ context.Context, info clientcore.HostKeyPromptInfo) (bool, error) {
				mu.Lock()
				seenHostKeys = append(seenHostKeys, info.Address)
				mu.Unlock()
				return true, nil
			},
			Overwrite: func(context.Context, clientcore.OverwritePromptInfo) (clientcore.OverwriteDecision, error) {
				return clientcore.OverwriteKeep, nil
			},
		},
	}, clientcore.SSHConnectSpec{
		Host: "127.0.0.1", Port: targetSSHPort, User: "targetuser", Password: targetPassword,
		ExternalHost: "127.0.0.1", ExternalPort: realDaemonPort,
		JumpHops: jumps, ProxyJump: "bastion",
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	res, err := task.Run(ctx)
	if err != nil {
		t.Fatalf("ProxyJump task failed: %v (snap %+v)", err, task.Snapshot())
	}
	if res.Token == "" || res.Link != clientcore.LinkDirect {
		t.Fatalf("unexpected pair result: %+v", res)
	}
	if jumpSrv.directTCPIP.Load() == 0 {
		t.Fatal("bastion did not carry any direct-tcpip channel; target bypassed jump host")
	}
	if targetSrv.directTCPIP.Load() == 0 {
		t.Fatal("target SSH server carried no loopback HTTPS channel")
	}
	if jumpSrv.authAttempts.Load() != 0 {
		t.Fatalf("target password was tried against publickey bastion (%d password attempts)", jumpSrv.authAttempts.Load())
	}
	mu.Lock()
	addresses := append([]string(nil), seenHostKeys...)
	mu.Unlock()
	seenJ, seenT := false, false
	for _, a := range addresses {
		if a == net.JoinHostPort(jumpHost, strconv.Itoa(jumpPort)) {
			seenJ = true
		}
		if a == net.JoinHostPort("127.0.0.1", strconv.Itoa(targetSSHPort)) {
			seenT = true
		}
	}
	if !seenJ || !seenT {
		t.Fatalf("expected TOFU checks for both bastion and target, got %v", addresses)
	}
	if _, _, ok, _ := kh.Get(net.JoinHostPort(jumpHost, strconv.Itoa(jumpPort))); !ok {
		t.Fatal("bastion host key not stored")
	}
	if _, _, ok, _ := kh.Get(net.JoinHostPort("127.0.0.1", strconv.Itoa(targetSSHPort))); !ok {
		t.Fatal("target host key not stored")
	}
}

func hostPortOf(addr string) (string, int) {
	h, ps, _ := net.SplitHostPort(addr)
	p, _ := strconv.Atoi(ps)
	return h, p
}
