package clientkit

import (
	"crypto/subtle"
	"crypto/tls"
	"fmt"
	"net/http"

	"github.com/ijkzen/artemis/protocol"
)

// PinMismatchError reports that the server certificate does not match the
// pin. It is terminal: the client never retries or falls back to an insecure
// connection.
type PinMismatchError struct {
	Expected string
	Actual   string
}

func (e *PinMismatchError) Error() string {
	if e.Actual == "" {
		return fmt.Sprintf("clientkit: server presented no certificate; expected pin %s", e.Expected)
	}
	return fmt.Sprintf("clientkit: certificate pin mismatch: expected %s, got %s", e.Expected, e.Actual)
}

// PinnedTLSConfig verifies the server certificate's SHA-256 digest in
// VerifyConnection, which also runs on resumed sessions. An empty certificate
// chain fails closed.
func PinnedTLSConfig(pin [32]byte) *tls.Config {
	expected := protocol.FormatFingerprint(pin)
	return &tls.Config{
		MinVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true,
		// Pin-only verification: no SNI and no hostname check.
		ServerName: "",
		NextProtos: []string{"http/1.1"},
		VerifyConnection: func(state tls.ConnectionState) error {
			if len(state.PeerCertificates) == 0 {
				return &PinMismatchError{Expected: expected}
			}
			actual := protocol.FingerprintCert(state.PeerCertificates[0].Raw)
			if subtle.ConstantTimeCompare(actual[:], pin[:]) != 1 {
				return &PinMismatchError{Expected: expected, Actual: protocol.FormatFingerprint(actual)}
			}
			return nil
		},
	}
}

// PinnedHTTPClient returns an HTTP client that reaches a server only over TLS
// 1.3 with a matching certificate pin. Redirects are not followed: the bearer
// token must never travel to a location the original server chooses.
func PinnedHTTPClient(pin [32]byte) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: PinnedTLSConfig(pin),
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}
