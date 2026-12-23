package clientcore

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// SecretsFileEnv opts one process out of the platform credential store for
// the servers' device tokens. ADR-0013 keeps device tokens on the platform
// secret store for every normal run; an environment that names a file gets
// that file instead, so automated suites never touch the keychain — an
// unsigned development binary's keychain writes can stall on a securityd
// prompt the test cannot answer. The file sits inside the caller's own
// private directory and carries the same 0600 discipline as the state
// directory.
const SecretsFileEnv = "ARTEMIS_SECRETS_FILE"

// SecretsFileFromEnv reads the SecretsFileEnv override. An empty value
// returns false and leaves the platform store in place.
func SecretsFileFromEnv() (TokenStore, bool) {
	path := os.Getenv(SecretsFileEnv)
	if path == "" {
		return nil, false
	}
	return NewFileTokenStore(path), true
}

// NewFileTokenStore keeps device tokens in one JSON object file, keyed by
// server ID.
func NewFileTokenStore(path string) TokenStore {
	return &fileTokenStore{path: path}
}

type fileTokenStore struct {
	path string
	mu   sync.Mutex
}

// read holds the mu on return.
func (s *fileTokenStore) read() (map[string]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readLocked()
}

func (s *fileTokenStore) readLocked() (map[string]string, error) {
	tokens := map[string]string{}
	raw, err := os.ReadFile(s.path)
	if os.IsNotExist(err) {
		return tokens, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read token store: %w", err)
	}
	if err := json.Unmarshal(raw, &tokens); err != nil {
		return nil, fmt.Errorf("decode token store: %w", err)
	}
	return tokens, nil
}

func (s *fileTokenStore) Get(serverID string) (string, bool) {
	tokens, err := s.read()
	if err != nil {
		return "", false
	}
	token, ok := tokens[serverID]
	return token, ok
}

func (s *fileTokenStore) Put(serverID, token string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tokens, err := s.readLocked()
	if err != nil {
		return err
	}
	tokens[serverID] = token
	return s.writeLocked(tokens)
}

func (s *fileTokenStore) Delete(serverID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tokens, err := s.readLocked()
	if err != nil {
		return err
	}
	delete(tokens, serverID)
	return s.writeLocked(tokens)
}

// writeLocked replaces the file atomically and keeps it 0600 even when a
// looser-mode file already existed. The caller holds s.mu.
func (s *fileTokenStore) writeLocked(tokens map[string]string) error {
	data, err := json.Marshal(tokens)
	if err != nil {
		return fmt.Errorf("encode token store: %w", err)
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create token store directory: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".secrets-*")
	if err != nil {
		return fmt.Errorf("create temp token store file: %w", err)
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod token store file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write token store file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close token store file: %w", err)
	}
	if err := os.Rename(tmpPath, s.path); err != nil {
		return fmt.Errorf("replace token store file: %w", err)
	}
	return nil
}
