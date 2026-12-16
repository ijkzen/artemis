package relay

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	relayproto "github.com/ijkzen/artemis/protocol/relay"
)

// serveConfigFile renders one config in the operator's file shape and writes
// it, so the serve tests load a real file instead of a struct.
func serveConfigFile(t *testing.T, listen, metrics string, tlsPair *testKeyPair) string {
	t.Helper()
	tlsLine := ""
	if tlsPair != nil {
		cert, _ := json.Marshal(tlsPair.certPath)
		key, _ := json.Marshal(tlsPair.keyPath)
		tlsLine = fmt.Sprintf("  \"tls\": {\"cert_file\": %s, \"key_file\": %s},\n", cert, key)
	}
	body := `{
  "listen": "` + listen + `",
  "public_url": "wss://relay.example.com",
` + tlsLine + `  "servers": [{"relay_id": "` + testRelayID + `", "name": "home-mac", "token_hash": "sha256:` + hexEncode(hashOf(testToken)) + `"}],
  "limits": {"connects_per_minute": 600},
  "metrics": {"listen": "` + metrics + `"},
  "log": {"level": "info", "format": "json"}
}`
	return writeConfig(t, body)
}

func TestCheck(t *testing.T) {
	valid := writeConfig(t, `{"listen":"127.0.0.1:8443","public_url":"wss://relay.example.com","servers":[{"relay_id":"rly_ABCDEFGHIJKLMNOPQRSTUV","token_hash":"sha256:00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"}]}`)
	if err := Check(valid); err != nil {
		t.Fatalf("Check valid: %v", err)
	}
	invalid := writeConfig(t, `{"listen":"127.0.0.1:8443","public_url":"wss://relay.example.com","servers":[],"typo":1}`)
	if err := Check(invalid); err == nil {
		t.Fatal("Check must refuse an invalid config")
	}
}

func TestServeHealthReadyMetrics(t *testing.T) {
	listen := freePortAddr(t)
	metrics := freePortAddr(t)
	path := serveConfigFile(t, listen, metrics, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, ServeOptions{ConfigPath: path}) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("Serve: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("Serve did not return after cancel")
		}
	}()

	url := "http://" + listen
	if err := waitForStatus(url+relayproto.PathReadyz, 200, 5*time.Second); err != nil {
		t.Fatalf("readyz: %v", err)
	}
	resp, err := http.Get(url + relayproto.PathHealthz)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("healthz: %v %v", err, resp)
	}
	resp, err = http.Get("http://" + metrics + relayproto.PathMetrics)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("metrics: %v %v", err, resp)
	}
}

func TestServeTLSListener(t *testing.T) {
	pair := newTestKeyPair(t)
	listen := freePortAddr(t)
	metrics := freePortAddr(t)
	path := serveConfigFile(t, listen, metrics, pair)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, ServeOptions{ConfigPath: path}) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("Serve: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("Serve did not return after cancel")
		}
	}()

	// The TLS listener speaks TLS 1.3 with ALPN http/1.1; a control
	// handshake over it must succeed.
	if err := waitForConn(listen, 5*time.Second); err != nil {
		t.Fatalf("listener: %v", err)
	}
	conn, err := tls.Dial("tcp", listen, &tls.Config{
		InsecureSkipVerify: true,
		MinVersion:         tls.VersionTLS13,
		NextProtos:         []string{"http/1.1"},
	})
	if err != nil {
		t.Fatalf("TLS dial: %v", err)
	}
	defer func() { _ = conn.Close() }()
	if got := conn.ConnectionState().NegotiatedProtocol; got != "http/1.1" {
		t.Fatalf("ALPN %q, want http/1.1", got)
	}
	ws, resp, err := dial(context.Background(), "wss://"+listen+relayproto.PathServer, &dialOptions{
		HTTPHeader:   controlHeaders(testToken),
		Subprotocols: []string{relayproto.Subprotocol},
		HTTPClient:   insecureWSClient,
	})
	if err != nil {
		t.Fatalf("control over TLS: %v (resp %v)", err, resp)
	}
	defer ws.close()
	sendText(t, ws, helloMessage(nil))
	expectHelloOK(t, readText(t, ws, 2*time.Second))
}

// testKeyPair is a self-signed certificate pair for the TLS serve test.
type testKeyPair struct {
	certPath string
	keyPath  string
}

func newTestKeyPair(t *testing.T) *testKeyPair {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "relay-test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certPath := filepath.Join(dir, "tls.crt")
	keyPath := filepath.Join(dir, "tls.key")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	return &testKeyPair{certPath: certPath, keyPath: keyPath}
}

func freePortAddr(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	_ = listener.Close()
	return addr
}

func waitForConn(addr string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", addr, time.Second)
		if err == nil {
			_ = conn.Close()
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return fmt.Errorf("relay: the listener on %s never opened", addr)
}

func waitForStatus(url string, status int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var last error
	for time.Now().Before(deadline) {
		resp, err := http.Get(url)
		if err == nil {
			if resp.StatusCode == status {
				return nil
			}
			last = fmt.Errorf("status %d", resp.StatusCode)
		} else {
			last = err
		}
		time.Sleep(20 * time.Millisecond)
	}
	return fmt.Errorf("relay: %s never answered %d: %w", url, status, last)
}
