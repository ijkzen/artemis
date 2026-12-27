package clientcore

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

const sshKnownHostsVersion = 1

type sshKnownHostEntry struct {
	KeyType   string `json:"keyType"`
	PublicKey []byte `json:"publicKey"` // key.Marshal() wire blob
}

type sshKnownHostsFile struct {
	Version int                          `json:"version"`
	Hosts   map[string]sshKnownHostEntry `json:"hosts"`
}

// SSHKnownHosts stores accepted SSH host keys per normalized host:port. It
// never stores user credentials and writes with the same 0700/0600 and
// temp+fsync+rename discipline as Registry.
type SSHKnownHosts struct {
	path string
	mu   sync.Mutex
}

func OpenSSHKnownHosts(path string) (*SSHKnownHosts, error) {
	if path == "" {
		return nil, errors.New("clientcore: ssh known_hosts path is required")
	}
	s := &SSHKnownHosts{path: path}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, _, err := s.getLocked(""); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *SSHKnownHosts) loadLocked() (sshKnownHostsFile, error) {
	out := sshKnownHostsFile{Version: sshKnownHostsVersion, Hosts: map[string]sshKnownHostEntry{}}
	data, err := os.ReadFile(s.path)
	if os.IsNotExist(err) {
		return out, nil
	}
	if err != nil {
		return out, fmt.Errorf("clientcore: read ssh known_hosts: %w", err)
	}
	var doc sshKnownHostsFile
	if err := json.Unmarshal(data, &doc); err != nil {
		return out, fmt.Errorf("clientcore: decode ssh known_hosts: %w", err)
	}
	if doc.Version != sshKnownHostsVersion {
		return out, fmt.Errorf("clientcore: unsupported ssh known_hosts version %d", doc.Version)
	}
	if doc.Hosts == nil {
		doc.Hosts = map[string]sshKnownHostEntry{}
	}
	return doc, nil
}

// getLocked with an empty address just validates the store is readable.
func (s *SSHKnownHosts) getLocked(addr string) (sshKnownHostEntry, bool, error) {
	doc, err := s.loadLocked()
	if err != nil {
		return sshKnownHostEntry{}, false, err
	}
	if addr == "" {
		return sshKnownHostEntry{}, false, nil
	}
	entry, ok := doc.Hosts[addr]
	return entry, ok, nil
}

func (s *SSHKnownHosts) Get(addr string) (keyType string, publicKey []byte, ok bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, found, err := s.getLocked(addr)
	if err != nil || !found {
		return "", nil, false, err
	}
	return entry.KeyType, append([]byte(nil), entry.PublicKey...), true, nil
}

func (s *SSHKnownHosts) Put(addr, keyType string, publicKey []byte) error {
	if addr == "" || keyType == "" || len(publicKey) == 0 {
		return errors.New("clientcore: incomplete SSH host key")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	doc, err := s.loadLocked()
	if err != nil {
		return err
	}
	doc.Hosts[addr] = sshKnownHostEntry{KeyType: keyType, PublicKey: append([]byte(nil), publicKey...)}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("clientcore: encode ssh known_hosts: %w", err)
	}
	data = append(data, '\n')
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("clientcore: create ssh known_hosts dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".ssh-known-hosts-*")
	if err != nil {
		return fmt.Errorf("clientcore: create ssh known_hosts temp: %w", err)
	}
	tmpName := tmp.Name()
	keep := false
	defer func() {
		_ = tmp.Close()
		if !keep {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		return fmt.Errorf("clientcore: replace ssh known_hosts: %w", err)
	}
	keep = true
	return nil
}

func equalHostKeyBlob(a, b []byte) bool { return bytes.Equal(a, b) }
