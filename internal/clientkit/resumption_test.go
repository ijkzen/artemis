package clientkit_test

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/tlsutil"
)

// TestPinnedTLSVerifiesResumedSession is the TLS-1 gate: VerifyConnection must
// run on every handshake, including resumptions, and the pin must still match.
func TestPinnedTLSVerifiesResumedSession(t *testing.T) {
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

	config := clientkit.PinnedTLSConfig(identity.Pin())
	config.ClientSessionCache = tls.NewLRUClientSessionCache(4)
	verify := config.VerifyConnection
	var verifications atomic.Int32
	config.VerifyConnection = func(state tls.ConnectionState) error {
		verifications.Add(1)
		return verify(state)
	}

	addr := ts.Listener.Addr().String()
	handshake(t, addr, config)
	state := handshake(t, addr, config)

	if got := verifications.Load(); got != 2 {
		t.Errorf("VerifyConnection calls = %d, want 2 (one per handshake)", got)
	}
	if !state.DidResume {
		t.Error("second handshake DidResume = false, want a resumed session")
	}
	if state.Version != tls.VersionTLS13 {
		t.Errorf("TLS version = %#x, want TLS 1.3", state.Version)
	}
}

// handshake dials, completes the TLS handshake, lets the session ticket arrive,
// and returns the connection state.
func handshake(t *testing.T, addr string, config *tls.Config) tls.ConnectionState {
	t.Helper()
	conn, err := tls.Dial("tcp", addr, config)
	if err != nil {
		t.Fatalf("tls.Dial %s: %v", addr, err)
	}
	defer func() { _ = conn.Close() }()

	// TLS 1.3 delivers NewSessionTicket after the handshake. A short read
	// processes it before the deadline fires.
	_ = conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	_, _ = conn.Read(make([]byte, 1))
	return conn.ConnectionState()
}
