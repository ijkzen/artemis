package clientcore_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/relay"
	"github.com/ijkzen/artemis/protocol"
	relayproto "github.com/ijkzen/artemis/protocol/relay"
	_ "modernc.org/sqlite"
)

func startPairedConnectionForSyncTest(t *testing.T) (*clientkit.Connection, string, string) {
	t.Helper()
	_, stateDir := startTestDaemon(t)
	discRaw, err := os.ReadFile(filepath.Join(stateDir, "server.json"))
	if err != nil {
		t.Fatal(err)
	}
	var disc struct {
		Endpoint    string `json:"endpoint"`
		Fingerprint string `json:"fingerprint"`
	}
	if err := json.Unmarshal(discRaw, &disc); err != nil {
		t.Fatal(err)
	}
	pin, err := protocol.ParseFingerprint(disc.Fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	hc := clientkit.PinnedHTTPClient(pin)
	localTok, err := os.ReadFile(filepath.Join(stateDir, "local-token"))
	if err != nil {
		t.Fatal(err)
	}
	reqBody, _ := json.Marshal(map[string]any{"link": "direct"})
	req, err := http.NewRequest(http.MethodPost, disc.Endpoint+"/api/v1/pair", bytes.NewReader(reqBody))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(localTok)))
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		t.Fatalf("mint pair status %d: %s", resp.StatusCode, string(b))
	}
	var grant protocol.PairingGrant
	if err := json.NewDecoder(resp.Body).Decode(&grant); err != nil {
		t.Fatal(err)
	}
	payload, err := clientkit.ParsePairLink(grant.PairLink.Or(""))
	if err != nil {
		t.Fatal(err)
	}
	claim, err := clientkit.ClaimPair(payload, clientkit.DeviceInfo{Os: "darwin", ClientKind: "desktop"})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := clientkit.NewConnection(clientkit.ConnectionConfig{
		Endpoint: disc.Endpoint, Pin: pin, Tokens: clientkit.StaticToken(claim.Token),
		Link: protocol.ServerLinkKindDirect,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn, disc.Fingerprint, stateDir
}

func dbProviderKey(t *testing.T, stateDir, id string) (string, bool) {
	t.Helper()
	u := "file:" + filepath.ToSlash(filepath.Join(stateDir, "artemisd.db")) + "?mode=ro&_pragma=query_only(1)"
	db, err := sql.Open("sqlite", u)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var v string
	err = db.QueryRow(`SELECT value FROM credentials WHERE scope = 'providers' AND id = ?`, id).Scan(&v)
	if err == sql.ErrNoRows {
		return "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	return v, true
}

func mustCtx(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()
	return context.WithTimeout(context.Background(), 30*time.Second)
}

// TestSSHProviderSyncCreatesMissingSkipsExistingAndCopiesLocalKeys proves:
// - existing same-ID target providers (and their keys) are never overwritten;
// - project/catalog-only entries are not blindly copied;
// - local DB keys copy ONLY when server.json fingerprint matches SourcePin;
// - missing keys are accurately reported as NeedsKey, report never leaks keys.
func TestSSHProviderSyncCreatesMissingSkipsExistingAndCopiesLocalKeys(t *testing.T) {
	t.Parallel()
	const mainKey = "sk-canary-sync-main-9f8e7d6c5b4a"
	const keepKeyOnTarget = "sk-canary-target-keep-1122334455"

	setupPair := func(t *testing.T) (srcConn, dstConn *clientkit.Connection, srcPin, srcDir, dstDir string) {
		t.Helper()
		srcConn, srcPin, srcDir = startPairedConnectionForSyncTest(t)
		dstConn, _, dstDir = startPairedConnectionForSyncTest(t)
		ctx, cancel := mustCtx(t)
		defer cancel()

		srcCfg, err := srcConn.Config(ctx)
		if err != nil {
			t.Fatal(err)
		}
		srcDoc, err := srcConn.CreateProviderInput(ctx, "acme-main", clientkit.ProviderWriteInput{
			BaseRevision: srcCfg.Revision, Name: "Acme Main", Protocol: "openai-chat",
			BaseURL: "https://api.acme.example/v1", AuthType: "store",
		})
		if err != nil {
			t.Fatalf("create acme-main on source: %v", err)
		}
		if _, err := srcConn.PutProviderModelInput(ctx, "acme-main", clientkit.ProviderModelInput{
			BaseRevision: srcDoc.Revision, ModelID: "acme-special-1", Context: 128000, MaxOutput: 8192, Tools: true,
		}); err != nil {
			t.Fatalf("put custom model: %v", err)
		}
		cfgAfterModel, err := srcConn.Config(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := srcConn.CreateProviderInput(ctx, "acme-skip", clientkit.ProviderWriteInput{
			BaseRevision: cfgAfterModel.Revision, Name: "Acme Source Name", Protocol: "openai-chat",
			BaseURL: "https://source-should-not-win.example/v1", AuthType: "store",
		}); err != nil {
			t.Fatalf("create acme-skip on source: %v", err)
		}
		if err := srcConn.StoreProviderCredential(ctx, "acme-main", mainKey); err != nil {
			t.Fatalf("store source key: %v", err)
		}

		dstCfg, err := dstConn.Config(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := dstConn.CreateProviderInput(ctx, "acme-skip", clientkit.ProviderWriteInput{
			BaseRevision: dstCfg.Revision, Name: "Target Existing", Protocol: "openai-chat",
			BaseURL: "https://target-keep.example/v1", AuthType: "store",
		}); err != nil {
			t.Fatalf("create acme-skip on target: %v", err)
		}
		if err := dstConn.StoreProviderCredential(ctx, "acme-skip", keepKeyOnTarget); err != nil {
			t.Fatalf("store target keep key: %v", err)
		}
		return srcConn, dstConn, srcPin, srcDir, dstDir
	}

	t.Run("remote source syncs definitions and flags missing keys without reading DB", func(t *testing.T) {
		t.Parallel()
		srcConn, dstConn, _, srcDir, dstDir := setupPair(t)
		ctx, cancel := mustCtx(t)
		defer cancel()
		// Candidate dir given, but SourcePin deliberately mismatched (remote source).
		wrongPin := "sha256:" + strings.Repeat("0", 64)
		rep, err := clientcore.SyncSSHProviders(ctx, srcConn, dstConn, clientcore.SSHProviderSyncOptions{
			CandidateLocalStateDirs: []string{srcDir}, SourcePin: wrongPin, CopyDefaultModel: true,
		})
		if err != nil {
			t.Fatalf("SyncSSHProviders: %v", err)
		}
		if rep.LocalKeysUsed || rep.KeysCopied != 0 {
			t.Fatalf("mismatched pin must never read/copy local keys: %+v", rep)
		}
		if rep.Created != 1 || rep.SkippedExisting != 1 {
			t.Fatalf("created/skipped = %d/%d, want 1/1 (%+v)", rep.Created, rep.SkippedExisting, rep)
		}
		if len(rep.Items) != 1 || rep.Items[0].ID != "acme-main" || !rep.Items[0].NeedsKey {
			t.Fatalf("expected acme-main needing key, got %+v", rep.Items)
		}
		doc, err := dstConn.ProviderDocument(ctx, "acme-skip")
		if err != nil || doc.Provider.BaseURL != "https://target-keep.example/v1" {
			t.Fatalf("existing target provider baseURL modified: %+v err=%v", doc, err)
		}
		if got, ok := dbProviderKey(t, dstDir, "acme-skip"); !ok || got != keepKeyOnTarget {
			t.Fatal("existing target credential was overwritten or lost")
		}
		if strings.Contains(fmt.Sprintf("%+v", *rep), mainKey) {
			t.Fatal("report leaked source key value")
		}
		models, err := dstConn.ProviderModels(ctx, "acme-main")
		if err != nil {
			t.Fatal(err)
		}
		foundModel := false
		for _, m := range models.Models {
			if m.ID == "acme-special-1" && m.Source == protocol.ProviderModelSourceConfig {
				foundModel = true
			}
		}
		if !foundModel {
			t.Fatalf("custom model overlay was not copied to target: %+v", models.Models)
		}
	})

	t.Run("verified local source DB copies exact key into target and clears NeedsKey", func(t *testing.T) {
		t.Parallel()
		srcConn, dstConn, srcPin, srcDir, dstDir := setupPair(t)
		ctx, cancel := mustCtx(t)
		defer cancel()
		rep, err := clientcore.SyncSSHProviders(ctx, srcConn, dstConn, clientcore.SSHProviderSyncOptions{
			CandidateLocalStateDirs: []string{srcDir}, SourcePin: srcPin, CopyDefaultModel: true,
		})
		if err != nil {
			t.Fatalf("SyncSSHProviders: %v", err)
		}
		if !rep.LocalKeysUsed || rep.KeysCopied != 1 {
			t.Fatalf("expected local key copied, got %+v", rep)
		}
		if len(rep.Items) != 1 || rep.Items[0].NeedsKey {
			t.Fatalf("acme-main should no longer need key after copy: %+v", rep.Items)
		}
		got, ok := dbProviderKey(t, dstDir, "acme-main")
		if !ok || got != mainKey {
			t.Fatal("target DB does not hold the exact synced API key")
		}
		if strings.Contains(fmt.Sprintf("%+v", *rep), mainKey) {
			t.Fatal("report leaked API key canary")
		}
	})
}

func startEnrollmentRelayForTest(t *testing.T) (wsURL, storeFile string) {
	t.Helper()
	relayDir := t.TempDir()
	keyFile := filepath.Join(relayDir, "enrollment.key")
	storeFile = filepath.Join(relayDir, "enrollments.json")
	const enrollmentKey = "relay-enrollment-key-canary-0123456789abcdef"
	if err := os.WriteFile(keyFile, []byte(enrollmentKey), 0o600); err != nil {
		t.Fatal(err)
	}
	rln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	wsURL = "ws://" + rln.Addr().String()
	svc, err := relay.New(relay.Options{Config: &relay.Config{
		Listen: "127.0.0.1:0", PublicURL: wsURL, Limits: relay.DefaultLimits(),
		Metrics: relay.MetricsConfig{}, Log: relay.LogConfig{Level: "error"},
		Enrollment: &relay.EnrollmentConfig{TokenFile: keyFile, StoreFile: storeFile, MaxServers: 8},
	}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	rhttp := &http.Server{Handler: svc.Handler()}
	go func() { _ = rhttp.Serve(rln) }()
	svc.SetReady(true)
	t.Cleanup(func() {
		_ = rhttp.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		svc.Shutdown(ctx)
	})
	return wsURL, storeFile
}

// TestSSHRelaySilentReuseAllocatesFreshIDWithoutPrompting proves a remembered
// enrollment key for the current Server's relay URL silently enrolls a NEW
// relay_id (never sharing the current Server's ID) with zero relay prompts.
func TestSSHRelaySilentReuseAllocatesFreshIDWithoutPrompting(t *testing.T) {
	t.Parallel()
	wsURL, storeFile := startEnrollmentRelayForTest(t)
	const enrollmentKey = "relay-enrollment-key-canary-0123456789abcdef"

	// Pre-enroll a "current Server" identity on the same relay to prove the new
	// task never reuses its relay_id.
	idBytes := make([]byte, 16)
	if _, err := rand.Read(idBytes); err != nil {
		t.Fatal(err)
	}
	currentRelayID := relayproto.PrefixRelay + base64.RawURLEncoding.EncodeToString(idBytes)
	httpURL := "http://" + strings.TrimPrefix(wsURL, "ws://") + "/v1/enroll"
	enrollBody := fmt.Sprintf(`{"relayId":%q,"name":"current","tokenHash":"sha256:%s"}`, currentRelayID, strings.Repeat("a", 64))
	req, _ := http.NewRequest(http.MethodPost, httpURL, strings.NewReader(enrollBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Artemis-Relay-Version", "1")
	req.Header.Set("Authorization", "Bearer "+enrollmentKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || (resp.StatusCode < 200 || resp.StatusCode >= 300 && resp.StatusCode != http.StatusCreated) {
		t.Fatalf("pre-enroll current server failed: resp=%v err=%v", resp, err)
	}
	_ = resp.Body.Close()

	cl, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := cl.Addr().(*net.TCPAddr).Port
	_ = cl.Close()

	const sshPassword = "ssh-pass-reuse"
	sshSrv := startLoopbackSSHServer(t, sshPassword)
	_, portStr, _ := net.SplitHostPort(sshSrv.addr)
	sshPort, _ := strconv.Atoi(portStr)
	_, stateDir := startTestDaemon(t)
	kh, _ := clientcore.OpenSSHKnownHosts(filepath.Join(t.TempDir(), "kh.json"))

	var relayPromptCalls atomic.Int32
	var savedKeyCalls atomic.Int32
	task, err := clientcore.NewSSHTask(clientcore.SSHTaskOptions{
		KnownHosts: kh, ClientKind: clientkit.KindDesktop,
		ScriptRunner: sshServerScriptRunner(stateDir), DirectProbeTimeout: 1500 * time.Millisecond,
		PreferredRelayURL: wsURL,
		LookupRelayEnrollKey: func(normURL string) (string, bool) {
			if normURL != wsURL {
				return "", false
			}
			return enrollmentKey, true
		},
		SaveRelayEnrollKey: func(string, string) { savedKeyCalls.Add(1) },
		Hooks: clientcore.SSHRunHooks{
			HostKey: func(context.Context, clientcore.HostKeyPromptInfo) (bool, error) { return true, nil },
			Overwrite: func(context.Context, clientcore.OverwritePromptInfo) (clientcore.OverwriteDecision, error) {
				return clientcore.OverwriteKeep, nil
			},
			Relay: func(context.Context, clientcore.SSHRelayPromptInfo) (clientcore.SSHRelayDecision, error) {
				relayPromptCalls.Add(1)
				return clientcore.SSHRelayDecision{Action: clientcore.SSHRelayRetryDirect}, nil
			},
		},
	}, clientcore.SSHConnectSpec{
		Host: "127.0.0.1", Port: sshPort, User: "tester", Password: sshPassword,
		ExternalHost: "127.0.0.1", ExternalPort: closedPort,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	res, err := task.Run(ctx)
	if err != nil {
		t.Fatalf("silent relay reuse failed: %v (snap %+v)", err, task.Snapshot())
	}
	if relayPromptCalls.Load() != 0 {
		t.Fatalf("expected zero relay prompts on remembered key hit, got %d", relayPromptCalls.Load())
	}
	if res.Link != clientcore.LinkRelay || res.RelayID == "" || res.RelayID == currentRelayID {
		t.Fatalf("expected fresh independent relay_id distinct from current Server's %s, got %+v", currentRelayID, res)
	}
	if savedKeyCalls.Load() != 0 {
		t.Fatal("silent reuse should not redundantly re-save the already stored key")
	}
	snapStr := fmt.Sprintf("%+v", task.Snapshot())
	if strings.Contains(snapStr, enrollmentKey) {
		t.Fatal("enrollment key leaked into SSHSnapshot")
	}
	if raw, err := os.ReadFile(storeFile); err != nil || strings.Count(string(raw), `"relay_id"`) < 2 {
		t.Fatalf("relay store should hold both current and new IDs: err=%v", err)
	}
}

// TestSSHRelayStaleKeyForgottenAndManualSave proves a rejected remembered key
// is forgotten, falls back to a prompt pre-filled with SuggestedRelayURL, and
// saves a newly entered key when RememberKey is true.
func TestSSHRelayStaleKeyForgottenAndManualSave(t *testing.T) {
	t.Parallel()
	wsURL, _ := startEnrollmentRelayForTest(t)
	const goodKey = "relay-enrollment-key-canary-0123456789abcdef"
	cl, _ := net.Listen("tcp", "127.0.0.1:0")
	closedPort := cl.Addr().(*net.TCPAddr).Port
	_ = cl.Close()
	sshSrv := startLoopbackSSHServer(t, "pw-stale")
	_, portStr, _ := net.SplitHostPort(sshSrv.addr)
	sshPort, _ := strconv.Atoi(portStr)
	_, stateDir := startTestDaemon(t)
	kh, _ := clientcore.OpenSSHKnownHosts(filepath.Join(t.TempDir(), "kh.json"))

	var forgot atomic.Int32
	var savedKey string
	prompts := make(chan clientcore.SSHRelayPromptInfo, 2)
	task, err := clientcore.NewSSHTask(clientcore.SSHTaskOptions{
		KnownHosts: kh, ClientKind: clientkit.KindDesktop,
		ScriptRunner: sshServerScriptRunner(stateDir), DirectProbeTimeout: 1500 * time.Millisecond,
		PreferredRelayURL: wsURL,
		LookupRelayEnrollKey: func(string) (string, bool) {
			return "stale-wrong-enrollment-key-000000000000", true
		},
		ForgetRelayEnrollKey: func(string) { forgot.Add(1) },
		SaveRelayEnrollKey:   func(_ string, k string) { savedKey = k },
		Hooks: clientcore.SSHRunHooks{
			HostKey: func(context.Context, clientcore.HostKeyPromptInfo) (bool, error) { return true, nil },
			Overwrite: func(context.Context, clientcore.OverwritePromptInfo) (clientcore.OverwriteDecision, error) {
				return clientcore.OverwriteKeep, nil
			},
			Relay: func(ctx context.Context, p clientcore.SSHRelayPromptInfo) (clientcore.SSHRelayDecision, error) {
				prompts <- p
				return clientcore.SSHRelayDecision{
					Action: clientcore.SSHRelayUseRelay, RelayURL: p.SuggestedRelayURL, EnrollKey: goodKey, RememberKey: true,
				}, nil
			},
		},
	}, clientcore.SSHConnectSpec{
		Host: "127.0.0.1", Port: sshPort, User: "tester", Password: "pw-stale",
		ExternalHost: "127.0.0.1", ExternalPort: closedPort,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	res, err := task.Run(ctx)
	if err != nil {
		t.Fatalf("stale fallback run failed: %v (snap %+v)", err, task.Snapshot())
	}
	if forgot.Load() != 1 {
		t.Fatalf("expected ForgetRelayEnrollKey called once on 401, got %d", forgot.Load())
	}
	if savedKey != goodKey {
		t.Fatal("RememberKey=true did not save the successful enrollment key")
	}
	select {
	case p := <-prompts:
		if p.SuggestedRelayURL != wsURL {
			t.Fatalf("SuggestedRelayURL = %q, want %q", p.SuggestedRelayURL, wsURL)
		}
	default:
		t.Fatal("expected one fallback relay prompt")
	}
	if res.Link != clientcore.LinkRelay {
		t.Fatalf("expected relay link after fallback, got %+v", res)
	}
}
