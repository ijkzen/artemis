package catalog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"time"
)

// Cache file and bound constants.
const (
	cacheFileName = "models-dev.json"
	cacheVersion  = 1
	// maxCacheBytes bounds the on-disk envelope, including its JSON wrapper.
	maxCacheBytes = 32 << 20
	// refreshTimeout bounds one catalog fetch.
	refreshTimeout = 10 * time.Second
)

// cacheEnvelope is the validated disk cache. Body is the raw models.dev
// payload; the digest proves it was not truncated or edited in place.
type cacheEnvelope struct {
	Version      int    `json:"version"`
	FetchedAt    int64  `json:"fetchedAt"`
	ETag         string `json:"etag,omitempty"`
	LastModified string `json:"lastModified,omitempty"`
	Digest       string `json:"digest"`
	Body         string `json:"body"`
}

// catalogStore owns the current snapshot, its disk cache, and the conditional
// refresh state.
type catalogStore struct {
	dir    string
	url    string
	client *http.Client
	logger *slog.Logger
	now    func() time.Time

	// trusted is the embedded snapshot, the only source allowed to establish a
	// provider endpoint or credential-source pin.
	trusted *Snapshot

	mu           sync.RWMutex
	snapshot     *Snapshot
	etag         string
	lastModified string
	digest       string
	fetchedAt    time.Time
	lastError    string
	lastSuccess  time.Time
}

// newCatalogStore loads the embedded snapshot first, then a valid cache, so
// startup never depends on the network. A corrupt cache is ignored.
func newCatalogStore(opts Options) (*catalogStore, error) {
	embedded, err := Embedded()
	if err != nil {
		return nil, err
	}
	store := &catalogStore{
		dir:      opts.Dir,
		url:      opts.URL,
		client:   opts.HTTPClient,
		logger:   opts.Logger,
		now:      opts.Now,
		snapshot: embedded,
		trusted:  embedded,
	}
	if store.url == "" {
		store.url = DefaultURL
	}
	if store.client == nil {
		store.client = &http.Client{Timeout: refreshTimeout}
	}
	if store.now == nil {
		store.now = time.Now
	}
	if store.logger == nil {
		store.logger = slog.Default()
	}
	if store.dir != "" {
		if envelope, cached, err := store.readCache(); err == nil {
			cached, held := restrictToTrusted(cached, embedded)
			if len(held) > 0 {
				store.logger.Warn("catalog: disk cache carried endpoint or credential changes the catalog pin holds",
					"providers", held)
			}
			if len(cached.Providers) == 0 {
				cached = embedded
			}
			store.snapshot = cached
			store.etag = envelope.ETag
			store.lastModified = envelope.LastModified
			store.digest = envelope.Digest
			store.fetchedAt = time.UnixMilli(envelope.FetchedAt)
			store.lastSuccess = store.fetchedAt
		} else if !errors.Is(err, os.ErrNotExist) {
			store.logger.Warn("catalog: disk cache is invalid; using the embedded snapshot", "error", err)
		}
	}
	return store, nil
}

// current returns the active snapshot.
func (c *catalogStore) current() *Snapshot {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.snapshot
}

// readCache loads and validates the cache envelope and its body.
func (c *catalogStore) readCache() (*cacheEnvelope, *Snapshot, error) {
	path := filepath.Join(c.dir, "catalog", cacheFileName)
	info, err := os.Stat(path)
	if err != nil {
		return nil, nil, err
	}
	if info.Size() > maxCacheBytes {
		return nil, nil, fmt.Errorf("catalog: cache is %d bytes, above the %d cap", info.Size(), maxCacheBytes)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	var envelope cacheEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, nil, fmt.Errorf("catalog: cache envelope is not JSON: %w", err)
	}
	if envelope.Version != cacheVersion || envelope.Body == "" {
		return nil, nil, fmt.Errorf("catalog: cache envelope has an unsupported version")
	}
	digest := sha256.Sum256([]byte(envelope.Body))
	if hex.EncodeToString(digest[:]) != envelope.Digest {
		return nil, nil, fmt.Errorf("catalog: cache digest does not match its body")
	}
	snapshot, err := parseSnapshot([]byte(envelope.Body))
	if err != nil {
		return nil, nil, err
	}
	return &envelope, snapshot, nil
}

// refresh performs one conditional fetch. A 304 or an identical body keeps
// the current snapshot; a failed or malformed response keeps the last good
// snapshot and reports why.
func (c *catalogStore) refresh(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, refreshTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url, nil)
	if err != nil {
		return false, &Error{Code: "catalog_refresh_failed", Message: "catalog endpoint is invalid"}
	}
	c.mu.RLock()
	etag, lastModified := c.etag, c.lastModified
	c.mu.RUnlock()
	if etag != "" {
		request.Header.Set("If-None-Match", etag)
	}
	if lastModified != "" {
		request.Header.Set("If-Modified-Since", lastModified)
	}
	response, err := c.client.Do(request)
	if err != nil {
		return false, c.fail(err, "catalog refresh failed")
	}
	defer func() { _ = response.Body.Close() }()
	switch response.StatusCode {
	case http.StatusNotModified:
		c.markSuccess(c.now(), etag, lastModified)
		return false, nil
	case http.StatusOK:
	default:
		return false, c.fail(fmt.Errorf("catalog endpoint answered %d", response.StatusCode), "catalog refresh failed")
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxCacheBytes+1))
	if err != nil {
		return false, c.fail(err, "catalog refresh could not be read")
	}
	if len(body) > maxCacheBytes {
		return false, c.fail(fmt.Errorf("catalog payload exceeds the %d byte cap", maxCacheBytes), "catalog refresh failed")
	}
	snapshot, err := parseSnapshot(body)
	if err != nil {
		return false, c.fail(err, "catalog refresh carried invalid data")
	}
	newETag, newLastModified := response.Header.Get("ETag"), response.Header.Get("Last-Modified")
	c.mu.RLock()
	previousDigest := c.digest
	trusted := c.trusted
	c.mu.RUnlock()
	// A runtime refresh may update model metadata for trusted providers but
	// cannot introduce a provider or change an established endpoint or
	// credential source. A change the refresh carried is held and surfaced.
	snapshot, held := restrictToTrusted(snapshot, trusted)
	if len(held) > 0 {
		c.logger.Warn("catalog: refresh carried endpoint or credential changes the catalog pin holds",
			"providers", held)
	}
	if len(snapshot.Providers) == 0 {
		return false, c.fail(fmt.Errorf("catalog has no trusted provider"), "catalog refresh failed")
	}
	digest := sha256.Sum256(body)
	bodyDigest := hex.EncodeToString(digest[:])
	same := previousDigest != "" && previousDigest == bodyDigest
	envelope := cacheEnvelope{
		Version:      cacheVersion,
		FetchedAt:    c.now().UnixMilli(),
		ETag:         newETag,
		LastModified: newLastModified,
		Digest:       bodyDigest,
		Body:         string(body),
	}
	if err := c.writeCache(&envelope); err != nil {
		c.logger.Warn("catalog: cannot persist the refreshed snapshot", "error", err)
	}
	c.mu.Lock()
	c.snapshot = snapshot
	c.etag = newETag
	c.lastModified = newLastModified
	c.digest = bodyDigest
	c.fetchedAt = time.UnixMilli(envelope.FetchedAt)
	c.lastSuccess = c.fetchedAt
	c.lastError = ""
	c.mu.Unlock()
	return !same, nil
}

// fail records a refresh failure without changing the active snapshot.
func (c *catalogStore) fail(err error, message string) error {
	c.mu.Lock()
	c.lastError = message
	c.mu.Unlock()
	return &Error{Code: "catalog_refresh_failed", Message: message + ": " + err.Error()}
}

// markSuccess records a 304 without touching the snapshot body.
func (c *catalogStore) markSuccess(at time.Time, etag, lastModified string) {
	c.mu.Lock()
	c.fetchedAt = at
	c.lastSuccess = at
	c.etag = etag
	c.lastModified = lastModified
	c.lastError = ""
	c.mu.Unlock()
}

// writeCache atomically replaces the cache envelope with 0600 permissions.
func (c *catalogStore) writeCache(envelope *cacheEnvelope) error {
	if c.dir == "" {
		return nil
	}
	dir := filepath.Join(c.dir, "catalog")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.Marshal(envelope)
	if err != nil {
		return err
	}
	if len(raw) > maxCacheBytes {
		return fmt.Errorf("catalog: cache envelope would exceed the %d byte cap", maxCacheBytes)
	}
	tmp, err := os.CreateTemp(dir, ".models-dev-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, filepath.Join(dir, cacheFileName))
}

// restrictToTrusted keeps only providers the embedded snapshot pins, and takes
// their endpoint and environment credential names from it. A refresh may
// update model metadata; it can never establish a new pin. Providers whose
// refreshed endpoint or env list differs from the pin are returned by name so
// the held change is surfaced (CFG-4, ST-53) instead of silently swallowed.
func restrictToTrusted(snapshot, trusted *Snapshot) (out *Snapshot, held []string) {
	if snapshot == nil || trusted == nil {
		return nil, nil
	}
	out = &Snapshot{Providers: make(map[string]Provider)}
	for id, pinned := range trusted.Providers {
		entry, ok := snapshot.Providers[id]
		if !ok {
			continue
		}
		if entry.BaseURL != pinned.BaseURL || !slices.Equal(entry.Env, pinned.Env) {
			held = append(held, id)
		}
		entry.BaseURL = pinned.BaseURL
		entry.Env = append([]string(nil), pinned.Env...)
		out.Providers[id] = entry
	}
	sort.Strings(held)
	return out, held
}
