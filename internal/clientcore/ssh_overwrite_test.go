package clientcore_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/tlsutil"
	"github.com/ijkzen/artemis/internal/update"
	"github.com/ijkzen/artemis/protocol"
	"golang.org/x/crypto/ssh"
)

type signedServerFixture struct {
	serverVersion string
	identity      *tlsutil.Identity
	ts            *httptest.Server

	pubB64     string
	mirrorBase string
	manifestB  []byte
	sigB       []byte
	artifactB  []byte
	tamper     atomic.Bool
	pairCodes  atomic.Int32
}

func startSignedServerFixture(t *testing.T, version string) *signedServerFixture {
	t.Helper()
	identity, err := tlsutil.LoadOrCreate(t.TempDir(), []string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	f := &signedServerFixture{serverVersion: version, identity: identity}

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"ok"}`)
	})
	mux.HandleFunc("/meta", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"protocolVersion": protocol.ProtocolVersion, "minClientVersion": "0.0.0",
			"eventSchemaVersion": 1, "capabilities": []string{"pairing"}, "serverVersion": f.serverVersion,
			"fingerprint": identity.Fingerprint(),
		})
	})
	mux.HandleFunc("/api/v1/pair", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		f.pairCodes.Add(1)
		codeRaw := make([]byte, 32)
		_, _ = rand.Read(codeRaw)
		code := base64.RawURLEncoding.EncodeToString(codeRaw)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": code, "expiresAt": time.Now().Add(5 * time.Minute).UnixMilli(),
			"server": map[string]any{
				"endpoint": f.ts.URL, "protocolVersion": protocol.ProtocolVersion,
				"serverVersion": f.serverVersion, "fingerprint": identity.Fingerprint(),
			},
			"link": map[string]any{"kind": "direct", "endpoint": f.ts.URL},
		})
	})
	mux.HandleFunc("/api/v1/pair/claim", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"device": map[string]any{"id": "dev_01900000-0000-7000-8000-0000000000aa", "name": "ssh-device", "createdAt": 1},
			"token":  "device-token-from-claim",
			"server": map[string]any{
				"endpoint": f.ts.URL, "protocolVersion": protocol.ProtocolVersion,
				"serverVersion": f.serverVersion, "fingerprint": identity.Fingerprint(),
			},
			"link": map[string]any{"kind": "direct", "endpoint": f.ts.URL},
		})
	})

	f.ts = httptest.NewUnstartedServer(mux)
	f.ts.TLS = identity.ServerConfig()
	f.ts.StartTLS()
	t.Cleanup(f.ts.Close)

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f.pubB64 = base64.StdEncoding.EncodeToString(pub)
	bin := make([]byte, (2<<20)+137)
	_, _ = rand.Read(bin)
	sum := sha256.Sum256(bin)
	fileName := fmt.Sprintf("artemisd-%s-linux-amd64", version)
	artifact := update.NewArtifact("linux-amd64", fileName, int64(len(bin)), sum[:], priv)
	manifest := update.Manifest{
		Schema: update.SchemaVersion, Version: version, Tag: "v" + version,
		Channel: "stable", Date: time.Now().UTC().Format("2006-01-02"),
		KeyID: update.KeyID(pub), Artifacts: []update.Artifact{artifact},
	}
	data, sig, err := update.SignManifest(manifest, priv)
	if err != nil {
		t.Fatal(err)
	}
	f.manifestB, f.sigB, f.artifactB = data, []byte(sig), bin

	rts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/" + update.ManifestName:
			_, _ = w.Write(f.manifestB)
		case "/" + update.SignatureName:
			_, _ = w.Write(f.sigB)
		case "/" + fileName:
			if f.tamper.Load() {
				bad := append([]byte(nil), f.artifactB...)
				bad[0] ^= 0xff
				_, _ = w.Write(bad)
				return
			}
			_, _ = w.Write(f.artifactB)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(rts.Close)
	f.mirrorBase = rts.URL
	return f
}

func writeFakeDiscovery(t *testing.T, path string, pid int, endpoint, fp string, startedAt int64) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"pid": pid, "endpoint": endpoint, "protocolVersion": protocol.ProtocolVersion,
		"serverVersion": "0.9.9", "fingerprint": fp, "startedAt": startedAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestSSHOverwriteReplaceDownloadsUploadsVerifiesAndPairs proves the
// overwrite=Yes path: signed local download, real SSH stream upload to stage,
// remote verification/atomic replacement boundary, version check and direct
// pair claim against the server identity.
func TestSSHOverwriteReplaceDownloadsUploadsVerifiesAndPairs(t *testing.T) {
	t.Parallel()
	const version = "0.9.9"
	f := startSignedServerFixture(t, version)
	u, _ := url.Parse(f.ts.URL)
	port, _ := strconv.Atoi(u.Port())

	const sshPassword = "overwrite-ssh-pass"
	sshSrv := startLoopbackSSHServer(t, sshPassword)
	_, sshPortStr, _ := net.SplitHostPort(sshSrv.addr)
	sshPort, _ := strconv.Atoi(sshPortStr)

	stateDir := t.TempDir()
	localToken := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{0x42}, 32))
	if err := os.WriteFile(filepath.Join(stateDir, "local-token"), []byte(localToken), 0o600); err != nil {
		t.Fatal(err)
	}
	writeFakeDiscovery(t, filepath.Join(stateDir, "server.json"), os.Getpid(), f.ts.URL, f.identity.Fingerprint(), 1000)

	var applyCalls, stageCalls atomic.Int32
	var sawInstallFlag atomic.Bool
	var remoteStageDir, nativeStageDir string
	runner := func(_ context.Context, _ *ssh.Client, args ...string) (map[string]string, error) {
		switch args[0] {
		case "probe":
			return map[string]string{
				"state_dir": stateDir, "arch": "amd64", "bin_exists": "1", "bin_path": "/home/u/.local/bin/artemisd",
				"bin_version": "0.9.8", "running": "1",
			}, nil
		case "stage-dir":
			stageCalls.Add(1)
			native := filepath.Join(t.TempDir(), ".local", "lib", "artemis-stage", "run.test1")
			if err := os.MkdirAll(native, 0o700); err != nil {
				return nil, err
			}
			// Remote stage paths must satisfy POSIX Linux layout validation; on
			// Windows the loopback MSYS shell reaches C:\... through /c/... while
			// the Go-side fake apply reads the native directory directly.
			remote := native
			if runtime.GOOS == "windows" {
				vol := filepath.VolumeName(native)
				rest := strings.TrimLeft(strings.TrimPrefix(native, vol), `\/`)
				remote = "/" + strings.ToLower(vol[:1]) + "/" + filepath.ToSlash(rest)
			}
			nativeStageDir, remoteStageDir = native, remote
			return map[string]string{"stage_dir": remote}, nil
		case "cleanup-stage":
			return map[string]string{}, nil
		case "apply":
			applyCalls.Add(1)
			if args[1] != "1" {
				return nil, errors.New("expected do_install=1 on overwrite")
			}
			sawInstallFlag.Store(true)
			if args[2] != remoteStageDir {
				return nil, fmt.Errorf("apply stage dir = %q, want %q", args[2], remoteStageDir)
			}
			uploaded := filepath.Join(nativeStageDir, "artemisd")
			raw, err := os.ReadFile(uploaded)
			if err != nil {
				return nil, fmt.Errorf("uploaded binary missing: %w", err)
			}
			sum := sha256.Sum256(raw)
			if strconv.Itoa(len(raw)) != args[3] {
				return nil, errors.New("uploaded size mismatch")
			}
			if hex.EncodeToString(sum[:]) != args[4] || hex.EncodeToString(sum[:]) != f.artifactSHAForTest() {
				return nil, errors.New("uploaded sha mismatch")
			}
			writeFakeDiscovery(t, filepath.Join(stateDir, "server.json"), os.Getpid(), f.ts.URL, f.identity.Fingerprint(), 5000)
			return map[string]string{"state_dir": stateDir, "installed": "1"}, nil
		default:
			return nil, fmt.Errorf("unexpected script mode %q", args[0])
		}
	}

	kh, _ := clientcore.OpenSSHKnownHosts(filepath.Join(t.TempDir(), "kh.json"))
	var promptSeen atomic.Bool
	task, err := clientcore.NewSSHTask(clientcore.SSHTaskOptions{
		KnownHosts: kh, ClientKind: clientkit.KindDesktop,
		UpdateSource: &update.Source{BaseURL: f.mirrorBase, PublicKey: f.pubB64},
		CacheDir:     t.TempDir(),
		ScriptRunner: runner,
		Hooks: clientcore.SSHRunHooks{
			HostKey: func(context.Context, clientcore.HostKeyPromptInfo) (bool, error) { return true, nil },
			Overwrite: func(_ context.Context, info clientcore.OverwritePromptInfo) (clientcore.OverwriteDecision, error) {
				promptSeen.Store(true)
				if info.InstalledVersion != "0.9.8" || info.TargetVersion != version {
					return clientcore.OverwriteCancel, fmt.Errorf("unexpected overwrite prompt %+v", info)
				}
				return clientcore.OverwriteReplace, nil
			},
		},
	}, clientcore.SSHConnectSpec{
		Host: "127.0.0.1", Port: sshPort, User: "tester", Password: sshPassword,
		ExternalHost: "127.0.0.1", ExternalPort: port,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	res, err := task.Run(ctx)
	if err != nil {
		t.Fatalf("overwrite task failed: %v (snapshot %+v)", err, task.Snapshot())
	}
	if !promptSeen.Load() || applyCalls.Load() != 1 || !sawInstallFlag.Load() || stageCalls.Load() != 1 {
		t.Fatalf("overwrite pipeline stages: prompt=%v apply=%d stage=%d", promptSeen.Load(), applyCalls.Load(), stageCalls.Load())
	}
	if res.Token != "device-token-from-claim" || res.Link != clientcore.LinkDirect || f.pairCodes.Load() != 1 {
		t.Fatalf("overwrite pair result = %+v, mints=%d", res, f.pairCodes.Load())
	}
}

func (f *signedServerFixture) artifactSHAForTest() string {
	s := sha256.Sum256(f.artifactB)
	return hex.EncodeToString(s[:])
}

func TestSSHTamperedReleaseFailsBeforeRemoteStaging(t *testing.T) {
	t.Parallel()
	f := startSignedServerFixture(t, "0.9.9")
	f.tamper.Store(true)

	const sshPassword = "tamper-ssh-pass"
	sshSrv := startLoopbackSSHServer(t, sshPassword)
	_, portStr, _ := net.SplitHostPort(sshSrv.addr)
	sshPort, _ := strconv.Atoi(portStr)

	var stageCalls atomic.Int32
	freshDir := t.TempDir()
	runner := func(_ context.Context, _ *ssh.Client, args ...string) (map[string]string, error) {
		switch args[0] {
		case "probe":
			return map[string]string{"state_dir": freshDir, "arch": "amd64", "bin_exists": "0", "running": "0"}, nil
		case "stage-dir":
			stageCalls.Add(1)
			return map[string]string{"stage_dir": "/forbidden"}, nil
		default:
			return nil, errors.New("must not reach remote install on tampered download")
		}
	}

	kh, _ := clientcore.OpenSSHKnownHosts(filepath.Join(t.TempDir(), "kh.json"))
	task, err := clientcore.NewSSHTask(clientcore.SSHTaskOptions{
		KnownHosts:   kh,
		UpdateSource: &update.Source{BaseURL: f.mirrorBase, PublicKey: f.pubB64},
		CacheDir:     t.TempDir(),
		ScriptRunner: runner,
		Hooks: clientcore.SSHRunHooks{
			HostKey: func(context.Context, clientcore.HostKeyPromptInfo) (bool, error) { return true, nil },
		},
	}, clientcore.SSHConnectSpec{Host: "127.0.0.1", Port: sshPort, User: "u", Password: sshPassword})
	if err != nil {
		t.Fatal(err)
	}
	_, runErr := task.Run(context.Background())
	var se *clientcore.SSHError
	if !errors.As(runErr, &se) || se.Kind != clientcore.SSHErrReleaseVerify {
		t.Fatalf("tampered download error = %v, want release_verify_failed", runErr)
	}
	if stageCalls.Load() != 0 {
		t.Fatalf("tampered binary reached remote staging %d times", stageCalls.Load())
	}
}
