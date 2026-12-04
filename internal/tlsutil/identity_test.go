package tlsutil_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/tls"
	"crypto/x509"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/ijkzen/artemis/internal/tlsutil"
	"github.com/ijkzen/artemis/protocol"
)

func TestLoadOrCreateIsStable(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	first, err := tlsutil.LoadOrCreate(dir, []string{"127.0.0.1"})
	if err != nil {
		t.Fatalf("first LoadOrCreate: %v", err)
	}
	if !protocol.ValidFingerprint(first.Fingerprint()) {
		t.Fatalf("Fingerprint = %q, not canonical", first.Fingerprint())
	}

	second, err := tlsutil.LoadOrCreate(dir, []string{"127.0.0.1"})
	if err != nil {
		t.Fatalf("second LoadOrCreate: %v", err)
	}
	if got, want := second.Fingerprint(), first.Fingerprint(); got != want {
		t.Errorf("fingerprint changed across loads: %q != %q", got, want)
	}
	if got, want := second.Pin(), first.Pin(); got != want {
		t.Errorf("pin changed across loads")
	}
}

func TestCertificateShape(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	identity, err := tlsutil.LoadOrCreate(dir, []string{"127.0.0.1"})
	if err != nil {
		t.Fatalf("LoadOrCreate: %v", err)
	}
	leaf := identity.Certificate.Leaf
	if leaf == nil {
		t.Fatal("Leaf is nil")
	}
	key, ok := leaf.PublicKey.(*ecdsa.PublicKey)
	if !ok {
		t.Fatalf("public key type = %T, want ECDSA", leaf.PublicKey)
	}
	if key.Curve != elliptic.P256() {
		t.Errorf("curve = %v, want P-256", key.Curve)
	}
	if identity.ServerConfig().MinVersion != tls.VersionTLS13 {
		t.Errorf("MinVersion = %x, want TLS 1.3", identity.ServerConfig().MinVersion)
	}
	if got, want := protocol.FormatFingerprint(protocol.FingerprintCert(identity.Certificate.Certificate[0])), identity.Fingerprint(); got != want {
		t.Errorf("fingerprint = %q, want cert digest %q", want, got)
	}

	certPath := filepath.Join(dir, "tls", "cert.pem")
	keyPath := filepath.Join(dir, "tls", "key.pem")
	for _, path := range []string{certPath, keyPath} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat %s: %v", path, err)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Errorf("%s mode = %o, want 600", filepath.Base(path), info.Mode().Perm())
		}
	}
	if _, err := os.Stat(keyPath); err != nil {
		t.Fatalf("private key missing: %v", err)
	}
	if _, err := os.Stat(certPath); err != nil {
		t.Fatalf("certificate missing: %v", err)
	}
}

func TestCorruptCertificateFailsClosed(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	tlsDir := filepath.Join(dir, "tls")
	if err := os.MkdirAll(tlsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tlsDir, "cert.pem"), []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tlsDir, "key.pem"), []byte("not a key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := tlsutil.LoadOrCreate(dir, nil); err == nil {
		t.Fatal("LoadOrCreate accepted corrupt certificate material")
	}
}

func TestMissingKeyFailsClosed(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	identity, err := tlsutil.LoadOrCreate(dir, nil)
	if err != nil {
		t.Fatalf("LoadOrCreate: %v", err)
	}
	_ = identity
	if err := os.Remove(filepath.Join(dir, "tls", "key.pem")); err != nil {
		t.Fatal(err)
	}
	if _, err := tlsutil.LoadOrCreate(dir, nil); err == nil {
		t.Fatal("LoadOrCreate accepted a certificate without its key")
	}
}

func TestCertificateParsesAsX509(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	identity, err := tlsutil.LoadOrCreate(dir, nil)
	if err != nil {
		t.Fatalf("LoadOrCreate: %v", err)
	}
	leaf, err := x509.ParseCertificate(identity.Certificate.Certificate[0])
	if err != nil {
		t.Fatalf("parse certificate: %v", err)
	}
	if len(leaf.DNSNames) == 0 {
		t.Error("certificate has no DNS SANs")
	}
	if len(leaf.IPAddresses) == 0 {
		t.Error("certificate has no IP SANs")
	}
}
