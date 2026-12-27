package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	relayproto "github.com/ijkzen/artemis/protocol/relay"
)

// testEnrollKey is the enrollment bearer key the enrollment tests configure.
// It is at least 32 bytes and never appears in logs or responses.
const testEnrollKey = "enroll-key-0123456789abcdef0123456789abcdef"

// enrollFixture owns one enrollment-enabled test service's config and files.
type enrollFixture struct {
	cfg       *Config
	keyPath   string
	storePath string
	logs      *syncLogBuffer
}

func newEnrollFixture(t *testing.T, maxServers int) *enrollFixture {
	t.Helper()
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "enrollment.key")
	if err := os.WriteFile(keyPath, []byte(testEnrollKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(keyPath, 0o600); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(dir, "enrolled.json")
	fixture := &enrollFixture{
		keyPath:   keyPath,
		storePath: storePath,
		logs:      &syncLogBuffer{},
	}
	fixture.cfg = &Config{
		Listen:    "127.0.0.1:0",
		PublicURL: "wss://relay.example.com",
		Servers: []ServerEntry{{
			RelayID:   testRelayID,
			Name:      "home-mac",
			TokenHash: hashOf(testToken),
		}},
		Enrollment: &EnrollmentConfig{
			TokenFile:  keyPath,
			StoreFile:  storePath,
			MaxServers: maxServers,
		},
		Limits:  DefaultLimits(),
		Metrics: MetricsConfig{Listen: "127.0.0.1:9090"},
		Log:     LogConfig{Level: "info", Format: "json"},
	}
	return fixture
}

func startEnrollService(t *testing.T, cfg *Config, logs *syncLogBuffer, ready bool) (*Service, *httptest.Server) {
	t.Helper()
	logger := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	service, err := New(Options{Config: cfg, Logger: logger})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if ready {
		service.SetReady(true)
	}
	server := httptest.NewServer(service.Handler())
	t.Cleanup(func() {
		server.Close()
		service.Shutdown(context.Background())
	})
	return service, server
}

type enrollReply struct {
	status int
	header http.Header
	body   []byte
}

func (r enrollReply) text() string { return string(r.body) }

// doEnroll sends one enrollment POST with the standard version header. A
// non-empty token sets the bearer Authorization; mutate runs last so a test
// can delete or replace headers or add a forwarding IP.
func doEnroll(t *testing.T, serverURL, token, body string, mutate func(*http.Request)) enrollReply {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, serverURL+relayproto.PathEnroll, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set(relayproto.HeaderVersion, "1")
	request.Header.Set("Content-Type", "application/json")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	if mutate != nil {
		mutate(request)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("POST %s: %v", relayproto.PathEnroll, err)
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return enrollReply{status: response.StatusCode, header: response.Header, body: data}
}

func tokenHashString(token string) string {
	hash := hashOf(token)
	return "sha256:" + hexEncode(hash)
}

func enrollBodyForHash(relayID, name, hash string) string {
	raw, err := json.Marshal(relayproto.EnrollRequest{RelayID: relayID, Name: name, TokenHash: hash})
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func enrollBody(relayID, name, token string) string {
	return enrollBodyForHash(relayID, name, tokenHashString(token))
}

func dynamicRelayID(index int) string {
	return fmt.Sprintf("rly_%022d", index)
}

func expectEnrollError(t *testing.T, reply enrollReply, status int, code string) {
	t.Helper()
	if reply.status != status {
		t.Fatalf("enrollment status = %d, want %d (body %s)", reply.status, status, reply.body)
	}
	envelope, err := relayproto.DecodeError(reply.body)
	if err != nil {
		t.Fatalf("enrollment refusal is not an Error envelope: %v (body %s)", err, reply.body)
	}
	if envelope.Code != code {
		t.Fatalf("enrollment code = %q, want %q (body %s)", envelope.Code, code, reply.body)
	}
}

func decodeEnrollSuccess(t *testing.T, reply enrollReply, wantRelayID string, wantCreated bool) {
	t.Helper()
	if reply.status != http.StatusOK {
		t.Fatalf("enrollment status = %d, want 200 (body %s)", reply.status, reply.body)
	}
	var response relayproto.EnrollResponse
	if err := json.Unmarshal(reply.body, &response); err != nil {
		t.Fatalf("decode enrollment response: %v (body %s)", err, reply.body)
	}
	if response.RelayID != wantRelayID || response.Created != wantCreated {
		t.Fatalf("enrollment response = %+v, want relayId %s created %v", response, wantRelayID, wantCreated)
	}
}

func readEnrollmentStore(t *testing.T, path string) enrollmentStoreFile {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read enrollment store: %v", err)
	}
	var file enrollmentStoreFile
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatalf("decode enrollment store: %v (%s)", err, data)
	}
	return file
}

// TestEnrollDisabledWithoutEnrollmentConfig protects fail-closed behavior:
// without an enrollment object every POST /v1/enroll is 403 even with a
// valid-looking key and body.
func TestEnrollDisabledWithoutEnrollmentConfig(t *testing.T) {
	t.Parallel()
	_, server := newTestService(t, nil)
	reply := doEnroll(t, server.URL, testEnrollKey,
		enrollBody(dynamicRelayID(1), "dyn", "server-token-dynamic"), nil)
	expectEnrollError(t, reply, http.StatusForbidden, relayproto.CodeEnrollDisabled)
}

// TestEnrollPreflightOrder checks method, readiness, version, origin, and
// that enrollment needs no WebSocket subprotocol while /v1/connect still does.
func TestEnrollPreflightOrder(t *testing.T) {
	t.Parallel()
	fixture := newEnrollFixture(t, 0)
	service, server := startEnrollService(t, fixture.cfg, fixture.logs, false)
	body := enrollBody(dynamicRelayID(1), "dyn", "server-token-preflight")

	// The method is checked before readiness.
	request, err := http.NewRequest(http.MethodGet, server.URL+relayproto.PathEnroll, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set(relayproto.HeaderVersion, "1")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	methodBody, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET status = %d, want 405 (body %s)", response.StatusCode, methodBody)
	}
	if response.Header.Get("Allow") != "POST" {
		t.Fatalf("GET Allow = %q, want POST", response.Header.Get("Allow"))
	}
	methodEnvelope, err := relayproto.DecodeError(methodBody)
	if err != nil || methodEnvelope.Code != "method_not_allowed" {
		t.Fatalf("GET error envelope = %+v (%v)", methodEnvelope, err)
	}

	expectEnrollError(t, doEnroll(t, server.URL, testEnrollKey, body, nil),
		http.StatusServiceUnavailable, relayproto.CodeNotReady)

	service.SetReady(true)
	expectEnrollError(t, doEnroll(t, server.URL, testEnrollKey, body, func(r *http.Request) {
		r.Header.Del(relayproto.HeaderVersion)
	}), http.StatusUpgradeRequired, relayproto.CodeVersionUnsupported)
	expectEnrollError(t, doEnroll(t, server.URL, testEnrollKey, body, func(r *http.Request) {
		r.Header.Set(relayproto.HeaderVersion, "2")
	}), http.StatusUpgradeRequired, relayproto.CodeVersionUnsupported)
	expectEnrollError(t, doEnroll(t, server.URL, testEnrollKey, body, func(r *http.Request) {
		r.Header.Set("Origin", "https://evil.example")
	}), http.StatusForbidden, relayproto.CodeOriginRefused)

	// Plain POST without Sec-WebSocket-Protocol succeeds.
	reply := doEnroll(t, server.URL, testEnrollKey, body, nil)
	decodeEnrollSuccess(t, reply, dynamicRelayID(1), true)

	// The WebSocket connect path still requires the relay subprotocol.
	ws, resp, err := dialWebSocket(t, server.URL, relayproto.PathConnect,
		connectHeaders(deviceTicket, testRelayID), false)
	if err == nil {
		ws.close()
		t.Fatal("/v1/connect accepted a request without the relay subprotocol")
	}
	assertConnectRefused(t, resp, err, http.StatusBadRequest, "subprotocol_required")
}

// TestEnrollAuthAndRateLimit proves missing/wrong keys are 401 and that the
// dedicated per-IP bucket answers 429 with Retry-After after five attempts,
// before body decoding or credential checks.
func TestEnrollAuthAndRateLimit(t *testing.T) {
	t.Parallel()
	fixture := newEnrollFixture(t, 0)
	_, server := startEnrollService(t, fixture.cfg, fixture.logs, true)
	body := enrollBody(dynamicRelayID(1), "dyn", "server-token-auth")

	expectEnrollError(t, doEnroll(t, server.URL, "", body, nil),
		http.StatusUnauthorized, relayproto.CodeEnrollUnauthorized)
	for i := 0; i < 4; i++ {
		expectEnrollError(t, doEnroll(t, server.URL, fmt.Sprintf("wrong-enrollment-key-%d", i), body, nil),
			http.StatusUnauthorized, relayproto.CodeEnrollUnauthorized)
	}
	limited := doEnroll(t, server.URL, testEnrollKey, body, nil)
	expectEnrollError(t, limited, http.StatusTooManyRequests, relayproto.CodeRateLimited)
	if limited.header.Get("Retry-After") == "" {
		t.Fatal("429 enrollment refusal carries no Retry-After header")
	}
	if _, err := os.Stat(fixture.storePath); !os.IsNotExist(err) {
		t.Fatalf("refused enrollment attempts wrote the store: %v", err)
	}
}

// TestEnrollRequestValidation checks strict body decoding and field rules:
// each malformed request is 400 enrollment_invalid with no state change.
func TestEnrollRequestValidation(t *testing.T) {
	t.Parallel()
	fixture := newEnrollFixture(t, 0)
	_, server := startEnrollService(t, fixture.cfg, fixture.logs, true)
	validID := dynamicRelayID(1)
	validHash := tokenHashString("server-token-validation")
	validBody := enrollBodyForHash(validID, "dyn", validHash)

	cases := map[string]string{
		"empty body":       "",
		"array body":       "[]",
		"oversized body":   `{"relayId":"` + validID + `","name":"` + strings.Repeat("a", 17<<10) + `","tokenHash":"` + validHash + `"}`,
		"unknown field":    `{"relayId":"` + validID + `","tokenHash":"` + validHash + `","extra":1}`,
		"trailing json":    validBody + `{"extra":1}`,
		"trailing garbage": validBody + `x`,
		"bad hash format":  enrollBodyForHash(validID, "dyn", "sha256:1234"),
		"uppercase hash": enrollBodyForHash(validID, "dyn",
			"sha256:"+strings.ToUpper(strings.TrimPrefix(validHash, "sha256:"))),
		"bad relay id":         enrollBodyForHash("rly_short", "dyn", validHash),
		"name too long":        enrollBodyForHash(validID, strings.Repeat("n", 65), validHash),
		"name newline":         enrollBodyForHash(validID, "home\nmac", validHash),
		"name carriage return": enrollBodyForHash(validID, "home\rmac", validHash),
	}
	index := 0
	for name, body := range cases {
		index++
		ip := fmt.Sprintf("203.0.113.%d", index)
		reply := doEnroll(t, server.URL, testEnrollKey, body, func(r *http.Request) {
			r.Header.Set("X-Forwarded-For", ip)
		})
		if reply.status != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400 (body %s)", name, reply.status, reply.body)
			continue
		}
		envelope, err := relayproto.DecodeError(reply.body)
		if err != nil || envelope.Code != relayproto.CodeEnrollInvalid {
			t.Errorf("%s: error envelope = %+v (%v), want %s", name, envelope, err, relayproto.CodeEnrollInvalid)
		}
	}
	if _, err := os.Stat(fixture.storePath); !os.IsNotExist(err) {
		t.Fatalf("invalid enrollment requests wrote the store: %v", err)
	}
}

// TestEnrollCreatedReplayConflict covers dynamic create/replay/conflict,
// static idempotency/conflict, single store entry, trimmed name, and
// immediate control-leg authentication with the new relay ID.
func TestEnrollCreatedReplayConflict(t *testing.T) {
	t.Parallel()
	fixture := newEnrollFixture(t, 0)
	service, server := startEnrollService(t, fixture.cfg, fixture.logs, true)
	relayID := dynamicRelayID(1)
	token := "dynamic-server-token-0123456789"

	reply := doEnroll(t, server.URL, testEnrollKey, enrollBody(relayID, " dyn-one ", token), nil)
	decodeEnrollSuccess(t, reply, relayID, true)

	// A same-hash replay is idempotent even with a different name.
	reply = doEnroll(t, server.URL, testEnrollKey, enrollBody(relayID, "other-name", token), nil)
	decodeEnrollSuccess(t, reply, relayID, false)

	expectEnrollError(t, doEnroll(t, server.URL, testEnrollKey,
		enrollBody(relayID, "dyn", "another-token"), nil), http.StatusConflict, relayproto.CodeEnrollConflict)

	// Static entries replay idempotently on the same hash and conflict on a
	// different hash.
	reply = doEnroll(t, server.URL, testEnrollKey,
		enrollBodyForHash(testRelayID, "home-mac", tokenHashString(testToken)), nil)
	decodeEnrollSuccess(t, reply, testRelayID, false)
	expectEnrollError(t, doEnroll(t, server.URL, testEnrollKey,
		enrollBody(testRelayID, "impostor", "not-the-static-token"), nil),
		http.StatusConflict, relayproto.CodeEnrollConflict)

	store := readEnrollmentStore(t, fixture.storePath)
	if store.Version != EnrollmentStoreVersion || len(store.Servers) != 1 {
		t.Fatalf("store = %+v, want version 1 with one dynamic entry", store)
	}
	if store.Servers[0].RelayID != relayID || store.Servers[0].Name != "dyn-one" ||
		store.Servers[0].TokenHash != tokenHashString(token) {
		t.Fatalf("store entry = %+v", store.Servers[0])
	}

	// The enrolled server immediately authenticates a real control leg.
	dialServerLegFor(t, service, server.URL, relayID, token, nil)
}

// TestEnrollCapacityCountsOnlyDynamic protects the cap accounting: static
// config servers don't consume dynamic slots and replays bypass capacity.
func TestEnrollCapacityCountsOnlyDynamic(t *testing.T) {
	t.Parallel()
	fixture := newEnrollFixture(t, 2)
	_, server := startEnrollService(t, fixture.cfg, fixture.logs, true)

	for i := 1; i <= 2; i++ {
		relayID := dynamicRelayID(i)
		reply := doEnroll(t, server.URL, testEnrollKey, enrollBody(relayID, "", fmt.Sprintf("token-%d", i)), nil)
		decodeEnrollSuccess(t, reply, relayID, true)
	}

	third := doEnroll(t, server.URL, testEnrollKey, enrollBody(dynamicRelayID(3), "", "token-3"), nil)
	expectEnrollError(t, third, http.StatusServiceUnavailable, relayproto.CodeCapacity)
	if third.header.Get("Retry-After") == "" {
		t.Fatal("503 capacity refusal carries no Retry-After header")
	}
	// Replaying an existing identity still succeeds at capacity.
	replay := doEnroll(t, server.URL, testEnrollKey, enrollBody(dynamicRelayID(1), "", "token-1"), nil)
	decodeEnrollSuccess(t, replay, dynamicRelayID(1), false)

	store := readEnrollmentStore(t, fixture.storePath)
	if len(store.Servers) != 2 {
		t.Fatalf("store has %d entries, want 2", len(store.Servers))
	}
}

// TestEnrollPersistFailureLeavesMemoryUntouched protects the persist-before-
// publish order: a failed store write leaves the map and credentials without
// the new entry and the store file byte-identical.
func TestEnrollPersistFailureLeavesMemoryUntouched(t *testing.T) {
	t.Parallel()
	fixture := newEnrollFixture(t, 0)
	service, server := startEnrollService(t, fixture.cfg, fixture.logs, true)
	existingID := dynamicRelayID(1)
	reply := doEnroll(t, server.URL, testEnrollKey, enrollBody(existingID, "existing", "existing-token"), nil)
	decodeEnrollSuccess(t, reply, existingID, true)
	before, err := os.ReadFile(fixture.storePath)
	if err != nil {
		t.Fatal(err)
	}

	// Point StoreFile at a path whose parent component is a regular file so
	// persistEnrollmentStore fails in os.MkdirAll with ENOTDIR on every OS,
	// including Windows where chmod write bits don't block elevated writes.
	// enrollMu serializes the StoreFile read in serveEnroll.
	blockerPath := filepath.Join(filepath.Dir(fixture.storePath), "blocker-file")
	if err := os.WriteFile(blockerPath, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	service.enrollMu.Lock()
	origStoreFile := fixture.cfg.Enrollment.StoreFile
	fixture.cfg.Enrollment.StoreFile = filepath.Join(blockerPath, "enrolled.json")
	service.enrollMu.Unlock()
	t.Cleanup(func() {
		service.enrollMu.Lock()
		fixture.cfg.Enrollment.StoreFile = origStoreFile
		service.enrollMu.Unlock()
	})

	newID := dynamicRelayID(2)
	failed := doEnroll(t, server.URL, testEnrollKey, enrollBody(newID, "new", "new-token"), nil)
	if failed.status != http.StatusInternalServerError {
		t.Fatalf("persist failure status = %d, want 500 (body %s)", failed.status, failed.body)
	}
	after, err := os.ReadFile(fixture.storePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("failed enrollment changed the store:\nbefore %s\nafter %s", before, after)
	}

	// The failed identity is not enrolled: its control leg is still 401.
	ws, resp, err := dialWebSocket(t, server.URL, relayproto.PathServer,
		controlHeadersFor(newID, "new-token"), true)
	if err == nil {
		ws.close()
		t.Fatal("/v1/server accepted a server whose enrollment failed to persist")
	}
	assertConnectRefused(t, resp, err, http.StatusUnauthorized, relayproto.CodeTicketInvalid)

	// The existing entry is untouched and replays without a write.
	replay := doEnroll(t, server.URL, testEnrollKey, enrollBody(existingID, "", "existing-token"), nil)
	decodeEnrollSuccess(t, replay, existingID, false)
}

// TestEnrollRestartReloadsDynamicServer protects startup merge: a persisted
// dynamic enrollment authenticates a real control leg after New.
func TestEnrollRestartReloadsDynamicServer(t *testing.T) {
	t.Parallel()
	fixture := newEnrollFixture(t, 0)
	_, server := startEnrollService(t, fixture.cfg, fixture.logs, true)
	relayID := dynamicRelayID(7)
	token := "restart-token-0123456789abcdef"
	reply := doEnroll(t, server.URL, testEnrollKey, enrollBody(relayID, "restarted", token), nil)
	decodeEnrollSuccess(t, reply, relayID, true)

	service, restarted := startEnrollService(t, fixture.cfg, fixture.logs, true)
	service.mu.Lock()
	entry := service.enrolled[relayID]
	dynamic := service.dynamicEnrolled[relayID]
	service.mu.Unlock()
	if entry == nil || !dynamic || entry.tokenHash != hashOf(token) {
		t.Fatalf("restarted service enrollment = %+v dynamic=%v", entry, dynamic)
	}
	leg := dialServerLegFor(t, service, restarted.URL, relayID, token, nil)
	if leg == nil || leg.hello == nil {
		t.Fatal("the persisted dynamic server did not complete a control handshake")
	}
}

// TestEnrollConcurrentDistinctPersistAcrossRestart verifies serialized
// persistence: twenty concurrent distinct enrollments all reach the store
// and reload after restart.
func TestEnrollConcurrentDistinctPersistAcrossRestart(t *testing.T) {
	t.Parallel()
	fixture := newEnrollFixture(t, 0)
	_, server := startEnrollService(t, fixture.cfg, fixture.logs, true)
	const count = 20
	var wg sync.WaitGroup
	failures := make(chan string, count)
	for i := 1; i <= count; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			relayID := dynamicRelayID(i)
			token := fmt.Sprintf("concurrent-token-%02d-0123456789abcdef", i)
			ip := fmt.Sprintf("203.0.113.%d", i)
			reply := doEnroll(t, server.URL, testEnrollKey, enrollBody(relayID, "", token), func(r *http.Request) {
				r.Header.Set("X-Forwarded-For", ip)
			})
			if reply.status != http.StatusOK {
				failures <- fmt.Sprintf("enroll %s: status %d body %s", relayID, reply.status, reply.body)
				return
			}
			var response relayproto.EnrollResponse
			if err := json.Unmarshal(reply.body, &response); err != nil ||
				response.RelayID != relayID || !response.Created {
				failures <- fmt.Sprintf("enroll %s: response %s (%v)", relayID, reply.body, err)
			}
		}()
	}
	wg.Wait()
	close(failures)
	for failure := range failures {
		t.Error(failure)
	}
	if t.Failed() {
		return
	}
	store := readEnrollmentStore(t, fixture.storePath)
	if len(store.Servers) != count {
		t.Fatalf("store has %d servers, want %d", len(store.Servers), count)
	}

	service, _ := startEnrollService(t, fixture.cfg, fixture.logs, true)
	service.mu.Lock()
	if len(service.dynamicEnrolled) != count {
		service.mu.Unlock()
		t.Fatalf("restarted service has %d dynamic servers, want %d", count, len(service.dynamicEnrolled))
	}
	var mismatches []string
	for i := 1; i <= count; i++ {
		relayID := dynamicRelayID(i)
		token := fmt.Sprintf("concurrent-token-%02d-0123456789abcdef", i)
		entry := service.enrolled[relayID]
		if entry == nil || !service.dynamicEnrolled[relayID] || entry.tokenHash != hashOf(token) {
			mismatches = append(mismatches, relayID)
		}
	}
	service.mu.Unlock()
	if len(mismatches) > 0 {
		t.Fatalf("restarted service lost enrollments: %v", mismatches)
	}
}

// TestEnrollStartupSkipsStaticCollision protects persisted-store merge:
// a store entry using a statically configured relay ID is skipped with a
// warning naming only the relay ID, and the static token hash wins.
func TestEnrollStartupSkipsStaticCollision(t *testing.T) {
	t.Parallel()
	fixture := newEnrollFixture(t, 0)
	store := enrollmentStoreFile{
		Version: EnrollmentStoreVersion,
		Servers: []serverEntryRaw{
			{RelayID: testRelayID, Name: "shadow", TokenHash: tokenHashString("shadow-token")},
			{RelayID: dynamicRelayID(5), Name: "dyn", TokenHash: tokenHashString("dyn-token")},
		},
	}
	data, err := json.Marshal(store)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fixture.storePath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	service, _ := startEnrollService(t, fixture.cfg, fixture.logs, true)
	service.mu.Lock()
	staticEntry := service.enrolled[testRelayID]
	dynamicEntry := service.enrolled[dynamicRelayID(5)]
	dynamicOnly := len(service.dynamicEnrolled)
	_, staticMarkedDynamic := service.dynamicEnrolled[testRelayID]
	service.mu.Unlock()
	if staticEntry == nil || staticEntry.tokenHash != hashOf(testToken) {
		t.Fatalf("static entry was overwritten by the persisted store: %+v", staticEntry)
	}
	if dynamicEntry == nil || !service.dynamicEnrolled[dynamicRelayID(5)] || dynamicOnly != 1 || staticMarkedDynamic {
		t.Fatalf("dynamic merge state: entry=%+v dynamic=%d staticMarked=%v", dynamicEntry, dynamicOnly, staticMarkedDynamic)
	}
	logged := fixture.logs.String()
	if !strings.Contains(logged, "ignoring persisted enrollment") || !strings.Contains(logged, testRelayID) {
		t.Fatalf("no static collision warning with relay_id in logs:\n%s", logged)
	}
	if strings.Contains(logged, tokenHashString("shadow-token")) || strings.Contains(logged, "shadow-token") {
		t.Fatalf("static collision warning leaks credentials:\n%s", logged)
	}
}

// TestEnrollSecretsNeverLoggedOrReturned checks the enrollment key and raw
// server token canaries never appear in logs, responses, or the store file.
func TestEnrollSecretsNeverLoggedOrReturned(t *testing.T) {
	t.Parallel()
	const keyCanary = "enrollment-key-canary-0123456789abcdef"
	const tokenCanary = "server-token-canary-fedcba9876543210"
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "enrollment.key")
	if err := os.WriteFile(keyPath, []byte(keyCanary), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(keyPath, 0o600); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(dir, "enrolled.json")
	logs := &syncLogBuffer{}
	cfg := &Config{
		Listen:    "127.0.0.1:0",
		PublicURL: "wss://relay.example.com",
		Servers: []ServerEntry{{
			RelayID:   testRelayID,
			Name:      "home-mac",
			TokenHash: hashOf(testToken),
		}},
		Enrollment: &EnrollmentConfig{TokenFile: keyPath, StoreFile: storePath},
		Limits:     DefaultLimits(),
		Metrics:    MetricsConfig{Listen: "127.0.0.1:9090"},
		Log:        LogConfig{Level: "info", Format: "json"},
	}
	_, server := startEnrollService(t, cfg, logs, true)
	relayID := dynamicRelayID(11)
	hash := tokenHashString(tokenCanary)

	var bodies []string
	reply := doEnroll(t, server.URL, keyCanary, enrollBodyForHash(relayID, "display-name", hash), nil)
	bodies = append(bodies, reply.text())
	decodeEnrollSuccess(t, reply, relayID, true)

	reply = doEnroll(t, server.URL, keyCanary, enrollBodyForHash(relayID, "again", hash), nil)
	bodies = append(bodies, reply.text())
	decodeEnrollSuccess(t, reply, relayID, false)

	// A raw server token presented as the wrong bearer key is refused and
	// never echoed.
	reply = doEnroll(t, server.URL, tokenCanary,
		enrollBodyForHash(dynamicRelayID(12), "x", tokenHashString("other-token")), nil)
	bodies = append(bodies, reply.text())
	expectEnrollError(t, reply, http.StatusUnauthorized, relayproto.CodeEnrollUnauthorized)

	// A malformed body carrying both canaries is refused generically.
	reply = doEnroll(t, server.URL, keyCanary,
		`{"relayId":"`+relayID+`","name":"ok","tokenHash":"`+hash+`","unknown":"`+tokenCanary+keyCanary+`"}`, nil)
	bodies = append(bodies, reply.text())
	expectEnrollError(t, reply, http.StatusBadRequest, relayproto.CodeEnrollInvalid)

	captured := logs.String()
	storeData, err := os.ReadFile(storePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{keyCanary, tokenCanary} {
		if strings.Contains(captured, secret) {
			t.Fatalf("relay log leaks %q:\n%s", secret, captured)
		}
		if strings.Contains(string(storeData), secret) {
			t.Fatalf("store file leaks %q: %s", secret, storeData)
		}
		for _, body := range bodies {
			if strings.Contains(body, secret) {
				t.Fatalf("HTTP response leaks %q: %s", secret, body)
			}
		}
	}
	if strings.Contains(captured, hash) {
		t.Fatalf("relay log leaks token hash %q:\n%s", hash, captured)
	}
	for _, body := range bodies {
		if strings.Contains(body, hash) {
			t.Fatalf("HTTP response leaks token hash %q: %s", hash, body)
		}
	}
}
