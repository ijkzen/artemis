package ui

import (
	"encoding/json"
	"os"
	"sync"

	"github.com/ijkzen/artemis/internal/clientcore"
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

// fileTokenStore keeps device tokens in one JSON object file. It is the
// SecretsFileEnv store: the caller opts in by naming the file.
type fileTokenStore struct {
	path string
	mu   sync.Mutex
}

// fileSecrets reads the env override. An empty path means no override: the
// platform store stays.
func fileSecrets() (clientcore.TokenStore, bool) {
	path := os.Getenv(SecretsFileEnv)
	if path == "" {
		return nil, false
	}
	return &fileTokenStore{path: path}, true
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
		return nil, err
	}
	if err := json.Unmarshal(raw, &tokens); err != nil {
		return nil, err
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
	data, err := json.Marshal(tokens)
	if err != nil {
		return err
	}
	return os.WriteFile(s.path, data, 0o600)
}

func (s *fileTokenStore) Delete(serverID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tokens, err := s.readLocked()
	if err != nil {
		return err
	}
	delete(tokens, serverID)
	data, err := json.Marshal(tokens)
	if err != nil {
		return err
	}
	return os.WriteFile(s.path, data, 0o600)
}
