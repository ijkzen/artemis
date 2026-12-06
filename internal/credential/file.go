package credential

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"

	"filippo.io/age"

	"github.com/ijkzen/artemis/internal/secret"
	"github.com/ijkzen/artemis/internal/state"
)

// maxVaultBytes bounds the decrypted age file. A credential map is tiny; a
// larger payload is corrupt or hostile.
const maxVaultBytes = 1 << 20 // 1 MiB

// maxVaultFileBytes bounds the encrypted file read into memory. Age adds only
// a small header and authentication tag to the plaintext bound above.
const maxVaultFileBytes = maxVaultBytes + 64<<10

// fileBackend stores every credential in one passphrase-encrypted age file.
// The file is rewritten atomically so a failed write keeps the previous value.
type fileBackend struct {
	path       string
	passphrase string
	workFactor int
	mu         sync.Mutex
}

// Get implements Backend.
func (f *fileBackend) Get(_ context.Context, name string) (secret.Secret, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	items, err := f.load()
	if err != nil {
		return secret.Secret{}, err
	}
	value, ok := items[name]
	if !ok {
		return secret.Secret{}, ErrNotFound
	}
	return secret.New(value), nil
}

// Set implements Backend.
func (f *fileBackend) Set(_ context.Context, name string, value secret.Secret) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	items, err := f.load()
	if err != nil {
		return err
	}
	items[name] = value.Value()
	return f.save(items)
}

// Delete implements Backend.
func (f *fileBackend) Delete(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	items, err := f.load()
	if err != nil {
		return err
	}
	if _, ok := items[name]; !ok {
		return ErrNotFound
	}
	delete(items, name)
	return f.save(items)
}

// Names implements enumerator. It decrypts the vault once and lists every
// non-empty credential name; the values themselves are never returned.
func (f *fileBackend) Names(_ context.Context) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	items, err := f.load()
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(items))
	for name, value := range items {
		if value == "" {
			continue
		}
		names = append(names, name)
	}
	return names, nil
}

// load decrypts the file. A missing file is an empty store; a file that cannot
// be decrypted is unavailable rather than silently empty.
func (f *fileBackend) load() (map[string]string, error) {
	file, err := os.Open(f.path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%w: read credentials file: %v", ErrUnavailable, err)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("%w: stat credentials file: %v", ErrUnavailable, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: credentials file is not a regular file", ErrUnavailable)
	}
	if info.Size() > maxVaultFileBytes {
		return nil, fmt.Errorf("%w: credentials file exceeds %d bytes", ErrUnavailable, maxVaultFileBytes)
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxVaultFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%w: read credentials file: %v", ErrUnavailable, err)
	}
	if len(raw) > maxVaultFileBytes {
		return nil, fmt.Errorf("%w: credentials file exceeds %d bytes", ErrUnavailable, maxVaultFileBytes)
	}
	identity, err := age.NewScryptIdentity(f.passphrase)
	if err != nil {
		return nil, fmt.Errorf("%w: build passphrase identity", ErrUnavailable)
	}
	reader, err := age.Decrypt(bytes.NewReader(raw), identity)
	if err != nil {
		return nil, fmt.Errorf("%w: decrypt credentials file: %v", ErrUnavailable, err)
	}
	data, err := io.ReadAll(io.LimitReader(reader, maxVaultBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%w: read credentials payload: %v", ErrUnavailable, err)
	}
	if len(data) > maxVaultBytes {
		return nil, fmt.Errorf("%w: credentials payload exceeds %d bytes", ErrUnavailable, maxVaultBytes)
	}
	items := map[string]string{}
	if len(data) > 0 {
		if err := json.Unmarshal(data, &items); err != nil {
			return nil, fmt.Errorf("%w: decode credentials payload: %v", ErrUnavailable, err)
		}
	}
	if items == nil {
		// A payload of "null" decodes to a nil map; Set must still work.
		items = map[string]string{}
	}
	return items, nil
}

// save encrypts the map into a temporary file and renames it over the old
// file. The plaintext exists only in memory and in the age writer.
func (f *fileBackend) save(items map[string]string) error {
	plaintext, err := json.Marshal(items)
	if err != nil {
		return fmt.Errorf("%w: encode credentials payload", ErrUnavailable)
	}
	recipient, err := age.NewScryptRecipient(f.passphrase)
	if err != nil {
		return fmt.Errorf("%w: build passphrase recipient", ErrUnavailable)
	}
	if f.workFactor > 0 {
		recipient.SetWorkFactor(f.workFactor)
	}

	tmp, err := os.CreateTemp(filepath.Dir(f.path), ".credentials-*.tmp")
	if err != nil {
		return fmt.Errorf("%w: create credentials temp file: %v", ErrUnavailable, err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()

	writer, err := age.Encrypt(tmp, recipient)
	if err != nil {
		_ = tmp.Close()
		return fmt.Errorf("%w: encrypt credentials", ErrUnavailable)
	}
	if _, err := writer.Write(plaintext); err != nil {
		_ = writer.Close()
		_ = tmp.Close()
		return fmt.Errorf("%w: write credentials", ErrUnavailable)
	}
	if err := writer.Close(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("%w: finalize credentials", ErrUnavailable)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("%w: sync credentials: %v", ErrUnavailable, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("%w: close credentials: %v", ErrUnavailable, err)
	}
	if err := os.Chmod(tmpName, state.FileMode); err != nil {
		return fmt.Errorf("%w: secure credentials file: %v", ErrUnavailable, err)
	}
	// os.Rename replaces the destination on every supported platform (MoveFileEx
	// with MOVEFILE_REPLACE_EXISTING on Windows).
	if err := os.Rename(tmpName, f.path); err != nil {
		return fmt.Errorf("%w: publish credentials file: %v", ErrUnavailable, err)
	}
	if runtime.GOOS == "windows" {
		return nil
	}
	if err := state.SecureFile(f.path); err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	return nil
}
