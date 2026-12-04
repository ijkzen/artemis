package clientkit_test

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/tlsutil"
	"github.com/ijkzen/artemis/protocol"
)

func TestHandlerTransportRoundTrip(t *testing.T) {
	t.Parallel()

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Path", r.URL.Path)
		w.Header().Set("X-Auth", r.Header.Get("Authorization"))
		_, _ = io.WriteString(w, "hello")
	})
	transport := clientkit.NewHandlerTransport(handler)
	t.Cleanup(func() { _ = transport.Close() })

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://artemis.invalid/health", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer token")
	resp, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want 200", resp.StatusCode)
	}
	if got := resp.Header.Get("X-Path"); got != "/health" {
		t.Errorf("X-Path = %q, want /health", got)
	}
	if got := resp.Header.Get("X-Auth"); got != "Bearer token" {
		t.Errorf("X-Auth = %q, want Bearer token", got)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if string(body) != "hello" {
		t.Errorf("body = %q, want hello", body)
	}
}

func TestHandlerTransportStreams(t *testing.T) {
	t.Parallel()

	firstChunk := make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		_, _ = io.WriteString(w, "data: one\n\n")
		flusher.Flush()
		close(firstChunk)
		// Block until the client has read the first chunk, then finish.
		<-r.Context().Done()
	})
	transport := clientkit.NewHandlerTransport(handler)
	t.Cleanup(func() { _ = transport.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://artemis.invalid/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	if err != nil {
		t.Fatalf("read first event line: %v", err)
	}
	if line != "data: one\n" {
		t.Errorf("first line = %q, want data: one", line)
	}
	select {
	case <-firstChunk:
	case <-ctx.Done():
		t.Fatal("handler did not flush the first chunk")
	}
}

func TestHandlerTransportClose(t *testing.T) {
	t.Parallel()

	transport := clientkit.NewHandlerTransport(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	if err := transport.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := transport.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	req, _ := http.NewRequest(http.MethodGet, "http://artemis.invalid/health", nil)
	if _, err := transport.RoundTrip(req); err == nil {
		t.Fatal("RoundTrip after Close succeeded")
	}
}

func TestPinnedTLSClient(t *testing.T) {
	t.Parallel()

	identity, err := tlsutil.LoadOrCreate(t.TempDir(), []string{"127.0.0.1"})
	if err != nil {
		t.Fatalf("LoadOrCreate: %v", err)
	}
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "pinned")
	}))
	ts.TLS = identity.ServerConfig()
	ts.StartTLS()
	t.Cleanup(ts.Close)

	resp, err := clientkit.PinnedHTTPClient(identity.Pin()).Get(ts.URL)
	if err != nil {
		t.Fatalf("pinned GET: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "pinned" {
		t.Errorf("response = %d %q, want 200 pinned", resp.StatusCode, body)
	}
	if got := resp.TLS.Version; got != 0x0304 {
		t.Errorf("TLS version = %#x, want TLS 1.3", got)
	}
}

func TestPinnedTLSClientRejectsWrongPin(t *testing.T) {
	t.Parallel()

	identity, err := tlsutil.LoadOrCreate(t.TempDir(), []string{"127.0.0.1"})
	if err != nil {
		t.Fatalf("LoadOrCreate: %v", err)
	}
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	ts.TLS = identity.ServerConfig()
	ts.StartTLS()
	t.Cleanup(ts.Close)

	wrong := identity.Pin()
	wrong[0] ^= 0xff
	_, err = clientkit.PinnedHTTPClient(wrong).Get(ts.URL)
	if err == nil {
		t.Fatal("GET with the wrong pin succeeded")
	}
	var mismatch *clientkit.PinMismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("error = %v, want PinMismatchError", err)
	}
	if want := protocol.FormatFingerprint(wrong); mismatch.Expected != want {
		t.Errorf("Expected = %q, want the configured pin %q", mismatch.Expected, want)
	}
	if got, want := mismatch.Actual, identity.Fingerprint(); got != want {
		t.Errorf("Actual = %q, want the server fingerprint %q", got, want)
	}
}

func TestPinnedTLSConfigRejectsEmptyChain(t *testing.T) {
	t.Parallel()

	identity, err := tlsutil.LoadOrCreate(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("LoadOrCreate: %v", err)
	}
	config := clientkit.PinnedTLSConfig(identity.Pin())
	if config.MinVersion != tls.VersionTLS13 {
		t.Errorf("MinVersion = %#x, want TLS 1.3", config.MinVersion)
	}
	if config.VerifyConnection == nil {
		t.Fatal("VerifyConnection is nil")
	}
	err = config.VerifyConnection(tls.ConnectionState{})
	var mismatch *clientkit.PinMismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("empty chain error = %v, want PinMismatchError", err)
	}
	if !strings.Contains(mismatch.Error(), "no certificate") {
		t.Errorf("error = %q, want an empty-chain message", mismatch.Error())
	}
}
