package state

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Hash is the SHA-256 digest of a blob's contents. It is the blob's identity:
// identical bytes are stored once.
type Hash [32]byte

// String renders the lowercase hex digest used in paths and metadata.
func (h Hash) String() string {
	return hex.EncodeToString(h[:])
}

// BlobStore is the content-addressed store at <state>/blobs. Writes stage in
// <state>/blobs/tmp and publish with an atomic rename.
type BlobStore struct {
	root string
	tmp  string
}

// NewBlobStore creates the blob directories under dataDir.
func NewBlobStore(dataDir string) (*BlobStore, error) {
	root := filepath.Join(dataDir, "blobs")
	tmp := filepath.Join(root, "tmp")
	for _, dir := range []string{root, filepath.Join(root, "sha256"), tmp} {
		if err := os.MkdirAll(dir, DirMode); err != nil {
			return nil, fmt.Errorf("state: create blob store: %w", err)
		}
		if err := SecureDir(dir); err != nil {
			return nil, err
		}
	}
	return &BlobStore{root: root, tmp: tmp}, nil
}

// Put streams r into the store and returns its hash. Storing the same bytes
// twice is idempotent.
func (b *BlobStore) Put(ctx context.Context, r io.Reader) (Hash, int64, error) {
	var zero Hash
	file, err := os.CreateTemp(b.tmp, "blob-*")
	if err != nil {
		return zero, 0, fmt.Errorf("state: stage blob: %w", err)
	}
	tmpName := file.Name()
	cleanup := func() {
		_ = file.Close()
		_ = os.Remove(tmpName)
	}

	hasher := sha256.New()
	n, err := io.Copy(io.MultiWriter(file, hasher), contextReader{ctx: ctx, r: r})
	if err != nil {
		cleanup()
		return zero, n, fmt.Errorf("state: write blob: %w", err)
	}
	if err := file.Sync(); err != nil {
		cleanup()
		return zero, n, fmt.Errorf("state: sync blob: %w", err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(tmpName)
		return zero, n, fmt.Errorf("state: close blob: %w", err)
	}

	var hash Hash
	copy(hash[:], hasher.Sum(nil))

	dst := b.Path(hash)
	if err := os.MkdirAll(filepath.Dir(dst), DirMode); err != nil {
		_ = os.Remove(tmpName)
		return zero, n, fmt.Errorf("state: create blob directory: %w", err)
	}
	if _, err := os.Stat(dst); err == nil {
		_ = os.Remove(tmpName)
		return hash, n, nil
	}
	if err := os.Rename(tmpName, dst); err != nil {
		// A concurrent writer may have published the same bytes first.
		if _, statErr := os.Stat(dst); statErr == nil {
			_ = os.Remove(tmpName)
			return hash, n, nil
		}
		_ = os.Remove(tmpName)
		return zero, n, fmt.Errorf("state: publish blob: %w", err)
	}
	return hash, n, nil
}

// Open returns the blob contents. A missing blob returns an error satisfying
// errors.Is(err, os.ErrNotExist).
func (b *BlobStore) Open(hash Hash) (io.ReadCloser, error) {
	file, err := os.Open(b.Path(hash))
	if err != nil {
		return nil, fmt.Errorf("state: open blob %s: %w", hash, err)
	}
	return file, nil
}

// Has reports whether the blob is stored.
func (b *BlobStore) Has(hash Hash) bool {
	_, err := os.Stat(b.Path(hash))
	return err == nil
}

// Path returns the canonical path of a blob. It does not check existence.
func (b *BlobStore) Path(hash Hash) string {
	hexHash := hash.String()
	return filepath.Join(b.root, "sha256", hexHash[:2], hexHash[2:4], hexHash)
}

// Root returns the blob store root directory.
func (b *BlobStore) Root() string {
	return b.root
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (c contextReader) Read(p []byte) (int, error) {
	select {
	case <-c.ctx.Done():
		return 0, c.ctx.Err()
	default:
		return c.r.Read(p)
	}
}
