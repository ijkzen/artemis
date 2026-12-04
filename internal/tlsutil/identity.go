package tlsutil

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

const (
	certFile = "cert.pem"
	keyFile  = "key.pem"
	// validity is long because rotation requires every client to re-pair.
	validity = 10 * 365 * 24 * time.Hour
)

// Identity is the server certificate and its canonical fingerprint.
type Identity struct {
	Certificate tls.Certificate
	fingerprint [32]byte
}

// Fingerprint returns the canonical sha256: fingerprint advertised in /meta.
func (i *Identity) Fingerprint() string {
	return protocol.FormatFingerprint(i.fingerprint)
}

// Pin returns the raw certificate digest.
func (i *Identity) Pin() [32]byte {
	return i.fingerprint
}

// ServerConfig returns the TLS configuration for the API listener.
func (i *Identity) ServerConfig() *tls.Config {
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{i.Certificate},
		NextProtos:   []string{"http/1.1"},
	}
}

// LoadOrCreate loads the certificate and key from dir/tls, generating them on
// first use. hosts adds SANs for the listener; loopback and the local hostname
// are always included.
func LoadOrCreate(dir string, hosts []string) (*Identity, error) {
	tlsDir := filepath.Join(dir, "tls")
	if err := os.MkdirAll(tlsDir, state.DirMode); err != nil {
		return nil, fmt.Errorf("tlsutil: create certificate directory: %w", err)
	}
	if err := state.SecureDir(tlsDir); err != nil {
		return nil, fmt.Errorf("tlsutil: secure certificate directory: %w", err)
	}
	certPath := filepath.Join(tlsDir, certFile)
	keyPath := filepath.Join(tlsDir, keyFile)

	certExists, err := exists(certPath)
	if err != nil {
		return nil, err
	}
	keyExists, err := exists(keyPath)
	if err != nil {
		return nil, err
	}
	switch {
	case certExists && keyExists:
		return load(certPath, keyPath)
	case certExists != keyExists:
		return nil, fmt.Errorf("tlsutil: certificate and key must both exist in %s", tlsDir)
	default:
		return generate(certPath, keyPath, hosts)
	}
}

func exists(path string) (bool, error) {
	_, err := os.Stat(path)
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, fmt.Errorf("tlsutil: stat %s: %w", path, err)
}

func load(certPath, keyPath string) (*Identity, error) {
	if err := secureFile(certPath); err != nil {
		return nil, err
	}
	if err := secureFile(keyPath); err != nil {
		return nil, err
	}
	certPEM, err := os.ReadFile(certPath)
	if err != nil {
		return nil, fmt.Errorf("tlsutil: read certificate: %w", err)
	}
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, fmt.Errorf("tlsutil: read key: %w", err)
	}
	certificate, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("tlsutil: load certificate: %w", err)
	}
	leaf, err := x509.ParseCertificate(certificate.Certificate[0])
	if err != nil {
		return nil, fmt.Errorf("tlsutil: parse certificate: %w", err)
	}
	if _, ok := leaf.PublicKey.(*ecdsa.PublicKey); !ok {
		return nil, fmt.Errorf("tlsutil: certificate key is not ECDSA")
	}
	if leaf.PublicKey.(*ecdsa.PublicKey).Curve != elliptic.P256() {
		return nil, fmt.Errorf("tlsutil: certificate key is not P-256")
	}
	if time.Now().After(leaf.NotAfter) {
		return nil, fmt.Errorf("tlsutil: certificate expired at %s; remove %s and re-pair clients", leaf.NotAfter.Format(time.RFC3339), filepath.Dir(certPath))
	}
	certificate.Leaf = leaf
	return &Identity{
		Certificate: certificate,
		fingerprint: protocol.FingerprintCert(certificate.Certificate[0]),
	}, nil
}

func generate(certPath, keyPath string, hosts []string) (*Identity, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("tlsutil: generate key: %w", err)
	}
	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, serialLimit)
	if err != nil {
		return nil, fmt.Errorf("tlsutil: generate serial: %w", err)
	}

	notBefore := time.Now().Add(-time.Hour).Truncate(time.Second)
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "artemis", Organization: []string{"Artemis"}},
		NotBefore:             notBefore,
		NotAfter:              notBefore.Add(validity),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              certificateHosts(hosts),
		IPAddresses:           certificateIPs(hosts),
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, fmt.Errorf("tlsutil: create certificate: %w", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("tlsutil: marshal key: %w", err)
	}

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	if err := writeFile(certPath, certPEM); err != nil {
		return nil, err
	}
	if err := writeFile(keyPath, keyPEM); err != nil {
		return nil, err
	}

	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("tlsutil: parse generated certificate: %w", err)
	}
	return &Identity{
		Certificate: tls.Certificate{
			Certificate: [][]byte{der},
			PrivateKey:  key,
			Leaf:        leaf,
		},
		fingerprint: protocol.FingerprintCert(der),
	}, nil
}

func certificateHosts(hosts []string) []string {
	seen := map[string]bool{"localhost": true}
	names := []string{"localhost"}
	if hostname, err := os.Hostname(); err == nil && hostname != "" {
		if !seen[hostname] {
			seen[hostname] = true
			names = append(names, hostname)
		}
	}
	for _, host := range hosts {
		if host == "" || net.ParseIP(host) != nil || seen[host] {
			continue
		}
		seen[host] = true
		names = append(names, host)
	}
	return names
}

func certificateIPs(hosts []string) []net.IP {
	seen := map[string]bool{"127.0.0.1": true, "::1": true}
	ips := []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")}
	for _, host := range hosts {
		ip := net.ParseIP(host)
		if ip == nil || seen[ip.String()] {
			continue
		}
		seen[ip.String()] = true
		ips = append(ips, ip)
	}
	return ips
}

func writeFile(path string, data []byte) error {
	if err := os.WriteFile(path, data, state.FileMode); err != nil {
		return fmt.Errorf("tlsutil: write %s: %w", filepath.Base(path), err)
	}
	if err := state.SecureFile(path); err != nil {
		return fmt.Errorf("tlsutil: secure %s: %w", filepath.Base(path), err)
	}
	return nil
}

func secureFile(path string) error {
	if err := state.SecureFile(path); err != nil {
		return fmt.Errorf("tlsutil: secure %s: %w", filepath.Base(path), err)
	}
	return nil
}
