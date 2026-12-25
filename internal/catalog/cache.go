package catalog

import (
	"bytes"
	"compress/gzip"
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
	// embeddedBodyFile is the extracted build-pinned models.dev body stored
	// read-only alongside the cache so embedded lookups can ReadAt one
	// provider's byte range instead of streaming the whole catalog.
	embeddedBodyFile = "embedded-models-body.json"
	// cacheVersion 2 stores the models.dev payload as a nested JSON object so
	// on-demand readers can ReadAt provider byte ranges directly. Version 1
	// (string body) remains readable and is upgraded on load.
	cacheVersion = 2
	// maxCacheBytes bounds the on-disk envelope (and the extracted embedded body).
	maxCacheBytes = 32 << 20
	// refreshTimeout bounds one catalog fetch.
	refreshTimeout = 10 * time.Second
)

var (
	errStopWalk        = errors.New("catalog: stop walk")
	errNoTrustedHolder = errors.New("catalog has no trusted provider")
	errTooManyModels   = errors.New("catalog: provider exceeds model cap")
)

// cacheEnvelope is the validated disk cache. For cacheVersion 2 Body is the
// raw models.dev JSON object; for version 1 Body holds a quoted JSON string.
// The digest proves the body bytes were not truncated or edited in place.
type cacheEnvelope struct {
	Version      int             `json:"version"`
	FetchedAt    int64           `json:"fetchedAt"`
	ETag         string          `json:"etag,omitempty"`
	LastModified string          `json:"lastModified,omitempty"`
	Digest       string          `json:"digest"`
	Body         json.RawMessage `json:"body"`
}

// providerPin is the trust anchor's pin for one provider: its endpoint and
// credential environment names. Keeping only these pins (~hundreds of entries)
// avoids retaining a parsed embedded Snapshot.
type providerPin struct {
	BaseURL string
	Env     []string
}

// providerSpan locates one raw provider JSON value inside an active source
// file. The index stores offsets and keys only — no decoded model metadata.
type providerSpan struct {
	rawKey string
	off    int64
	size   int64
}

type cacheMeta struct {
	etag         string
	lastModified string
	digest       string
	fetchedAt    time.Time
}

type decodedCache struct {
	meta    cacheMeta
	version int
	body    []byte
	bodyOff int // byte offset of body inside the file for v2; -1 for v1 string body
}

// catalogStore owns the trust pins, the byte-range index of the active source
// file, and conditional refresh metadata. It holds NO parsed *Snapshot or
// Model map in memory: reads fetch only the needed provider byte ranges with
// ReadAt (served by the OS page cache) and release them when the call returns.
type catalogStore struct {
	dir    string
	url    string
	client *http.Client
	logger *slog.Logger
	now    func() time.Time

	// pins is immutable after construction.
	pins map[string]providerPin

	// mu guards the active source selection below. srcSpans maps are immutable
	// once published and replaced as a whole on refresh.
	mu           sync.RWMutex
	useCache     bool
	srcPath      string // active JSON source file for ReadAt; empty -> gzip streaming fallback
	srcSpans     map[string]providerSpan
	memGzip      []byte // compressed body for cacheless Dir=="" or failed cache writes
	etag         string
	lastModified string
	digest       string
	fetchedAt    time.Time
	lastError    string
	lastSuccess  time.Time
}

func (c *catalogStore) cachePath() string {
	return filepath.Join(c.dir, "catalog", cacheFileName)
}

func (c *catalogStore) embeddedBodyPath() string {
	return filepath.Join(c.dir, "catalog", embeddedBodyFile)
}

var embeddedIndexOnce = sync.OnceValues(func() (struct {
	pins  map[string]providerPin
	spans map[string]providerSpan
}, error) {
	var index struct {
		pins  map[string]providerPin
		spans map[string]providerSpan
	}
	embeddedRaw, err := embeddedBodyBytes()
	if err != nil {
		return index, err
	}
	pins, err := buildTrustedPins(embeddedRaw)
	if err != nil {
		return index, err
	}
	spans, err := spansFromRawBody(embeddedRaw)
	if err != nil {
		return index, err
	}
	index.pins = pins
	index.spans = spans
	return index, nil
})

// newCatalogStore shares the process-immutable embedded pins and provider span
// index (computed once by embeddedIndexOnce, never mutated) and writes the
// extracted 0600 random-access source file for on-disk ReadAt. Uncompressed
// startup buffers are dropped before return; no Model or Snapshot tree is kept.
func newCatalogStore(opts Options) (*catalogStore, error) {
	index, err := embeddedIndexOnce()
	if err != nil {
		return nil, err
	}
	embeddedRaw, err := embeddedBodyBytes()
	if err != nil {
		return nil, err
	}
	pins := index.pins
	store := &catalogStore{
		dir:    opts.Dir,
		url:    opts.URL,
		client: opts.HTTPClient,
		logger: opts.Logger,
		now:    opts.Now,
		pins:   pins,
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

	embeddedPath, err := store.prepareEmbeddedSource(embeddedRaw)
	if err != nil {
		return nil, err
	}
	store.srcPath = embeddedPath
	if embeddedPath != "" {
		store.srcSpans = index.spans
	}
	// embeddedRaw goes out of scope here; nothing on store references it.

	if store.dir != "" {
		meta, spans, held, err := store.loadValidatedCache(pins)
		if err == nil {
			store.useCache = true
			store.srcPath = store.cachePath()
			store.srcSpans = spans
			store.etag = meta.etag
			store.lastModified = meta.lastModified
			store.digest = meta.digest
			store.fetchedAt = meta.fetchedAt
			store.lastSuccess = meta.fetchedAt
			if len(held) > 0 {
				store.logger.Warn("catalog: disk cache carried endpoint or credential changes the catalog pin holds",
					"providers", held)
			}
		} else if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, errNoTrustedHolder) {
			store.logger.Warn("catalog: disk cache is invalid; using the embedded snapshot", "error", err)
		}
	}
	return store, nil
}

func embeddedBodyBytes() ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(embeddedSnapshot))
	if err != nil {
		return nil, fmt.Errorf("catalog: embedded snapshot is unreadable: %w", err)
	}
	defer func() { _ = gz.Close() }()
	raw, err := io.ReadAll(io.LimitReader(gz, maxCatalogBytes+1))
	if err != nil {
		return nil, fmt.Errorf("catalog: embedded snapshot is unreadable: %w", err)
	}
	if len(raw) == 0 || len(raw) > maxCatalogBytes {
		return nil, &Error{Code: "catalog_invalid", Message: "catalog payload has an invalid size"}
	}
	return raw, nil
}

// prepareEmbeddedSource writes the embedded raw body atomically as a 0600 file
// inside the 0700 state catalog dir. When Dir == "" it returns no file so reads
// fall back to gzip streaming. Callers pair a persisted path with the embedded
// span index (or nil spans when falling back to streaming).
func (c *catalogStore) prepareEmbeddedSource(raw []byte) (string, error) {
	if c.dir == "" {
		return "", nil
	}
	path := c.embeddedBodyPath()
	if err := writeFileAtomic0600(filepath.Join(c.dir, "catalog"), path, raw); err != nil {
		c.logger.Warn("catalog: cannot persist extracted embedded source; using gzip streaming fallback", "error", err)
		return "", nil
	}
	return path, nil
}

func writeFileAtomic0600(dir, path string, data []byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".catalog-src-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// validModelKeyBytes mirrors the modelID filter in normalizeProvider without
// allocating a string for plain ASCII keys.
func validModelKeyBytes(rawKey []byte) bool {
	inner := rawKey[1 : len(rawKey)-1]
	plain := true
	for i := 0; i < len(inner); i++ {
		if inner[i] < 0x20 || inner[i] == '\\' || inner[i] >= 0x7f {
			plain = false
			break
		}
	}
	if plain {
		return len(inner) > 0 && len(inner) <= maxCatalogNameBytes
	}
	key, err := unquoteJSONKey(rawKey)
	if err != nil {
		return false
	}
	mid := sanitizeText(key)
	return mid != "" && len(mid) <= maxCatalogNameBytes
}

// providerSummary extracts only provider-level fields and model-key
// eligibility from one provider's JSON object slice. It never decodes rawModel
// values. Eligibility mirrors normalizeProvider's per-provider skip rules.
func providerSummary(rawID string, prov []byte) (id, baseURL string, env []string, eligible bool, err error) {
	id = sanitizeText(rawID)
	var envRaw, nameRaw, apiRaw, modelsRaw []byte
	err = scanObjectMembersRaw(prov, func(rawKey []byte, s, e int) error {
		switch string(rawKey[1 : len(rawKey)-1]) {
		case "env":
			envRaw = prov[s:e]
		case "name":
			nameRaw = prov[s:e]
		case "api":
			apiRaw = prov[s:e]
		case "models":
			modelsRaw = prov[s:e]
		}
		return nil
	})
	if err != nil {
		return "", "", nil, false, err
	}

	var envList []string
	var name, api string
	if len(envRaw) > 0 {
		if err := json.Unmarshal(envRaw, &envList); err != nil {
			return "", "", nil, false, fmt.Errorf("catalog: provider env: %w", err)
		}
	}
	if len(nameRaw) > 0 {
		if err := json.Unmarshal(nameRaw, &name); err != nil {
			return "", "", nil, false, fmt.Errorf("catalog: provider name: %w", err)
		}
	}
	if len(apiRaw) > 0 {
		if err := json.Unmarshal(apiRaw, &api); err != nil {
			return "", "", nil, false, fmt.Errorf("catalog: provider api: %w", err)
		}
	}

	modelCount := 0
	hasModel := false
	if len(modelsRaw) > 0 {
		merr := scanObjectMembersRaw(modelsRaw, func(rawKey []byte, _, _ int) error {
			modelCount++
			if modelCount > maxModelsPerProvider {
				return errTooManyModels
			}
			if !hasModel && validModelKeyBytes(rawKey) {
				hasModel = true
			}
			return nil
		})
		if merr != nil {
			if errors.Is(merr, errTooManyModels) {
				return "", "", nil, false, nil // matches parseSnapshot `continue` for oversized provider
			}
			return "", "", nil, false, merr
		}
	}

	// Same skip rules as normalizeProvider + entry.Models non-empty check.
	if id == "" || len(id) > maxCatalogNameBytes || name == "" && modelCount == 0 || !hasModel {
		return "", "", nil, false, nil
	}
	baseURL = api
	if baseURL == "" {
		baseURL = builtinBaseURL(id)
	}
	return id, baseURL, boundedStrings(envList, 64), true, nil
}

// buildTrustedPins scans the embedded raw body once and extracts only
// BaseURL/Env pins for providers satisfying normalizeProvider's eligibility.
func buildTrustedPins(raw []byte) (map[string]providerPin, error) {
	if len(raw) == 0 || len(raw) > maxCatalogBytes || !json.Valid(raw) {
		return nil, &Error{Code: "catalog_invalid", Message: "catalog payload is not valid JSON"}
	}
	pins := make(map[string]providerPin)
	seen := 0
	err := scanObjectMembers(raw, func(rawID string, s, e int) error {
		seen++
		if seen > maxCatalogProviders {
			return &Error{Code: "catalog_invalid", Message: "catalog carries too many providers"}
		}
		id, baseURL, env, eligible, err := providerSummary(rawID, raw[s:e])
		if err != nil {
			return err
		}
		if eligible {
			pins[id] = providerPin{BaseURL: baseURL, Env: env}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(pins) == 0 {
		return nil, &Error{Code: "catalog_invalid", Message: "catalog carries no usable provider"}
	}
	return pins, nil
}

// summarizePinsFromRaw computes the restricted provider count and held pin
// change IDs over raw body using pins, without building Model structs. Its
// result is identical to summarizeRestricted(parseSnapshot(body), pins).
func summarizePinsFromRaw(body []byte, pins map[string]providerPin) (int, []string, error) {
	if len(body) == 0 || len(body) > maxCacheBytes || !json.Valid(body) {
		return 0, nil, &Error{Code: "catalog_invalid", Message: "catalog payload is not valid JSON"}
	}
	present := make(map[string]providerPin, len(pins))
	err := scanObjectMembers(body, func(rawID string, s, e int) error {
		if _, tracked := pins[sanitizeText(rawID)]; !tracked {
			return nil
		}
		id, baseURL, env, eligible, err := providerSummary(rawID, body[s:e])
		if err != nil {
			return err
		}
		if eligible {
			present[id] = providerPin{BaseURL: baseURL, Env: env}
		}
		return nil
	})
	if err != nil {
		return 0, nil, err
	}
	count := 0
	var held []string
	for id, pin := range pins {
		got, ok := present[id]
		if !ok {
			continue
		}
		if got.BaseURL != pin.BaseURL || !slices.Equal(got.Env, pin.Env) {
			held = append(held, id)
		}
		count++
	}
	sort.Strings(held)
	return count, held, nil
}

func spansFromObject(data []byte, baseOff int64) (map[string]providerSpan, error) {
	spans := make(map[string]providerSpan)
	err := scanObjectMembers(data, func(key string, s, e int) error {
		spans[sanitizeText(key)] = providerSpan{rawKey: key, off: baseOff + int64(s), size: int64(e - s)}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return spans, nil
}

func spansFromRawBody(raw []byte) (map[string]providerSpan, error) {
	return spansFromObject(raw, 0)
}

// spansFromCacheEnvelope indexes the nested "body" object in marshaled cache
// file bytes with absolute file offsets.
func spansFromCacheEnvelope(rawFile []byte) (map[string]providerSpan, error) {
	bodyOff, bodyEnd, err := findEnvelopeBodyOffsets(rawFile)
	if err != nil {
		return nil, err
	}
	return spansFromObject(rawFile[bodyOff:bodyEnd], int64(bodyOff))
}

func findEnvelopeBodyOffsets(rawFile []byte) (int, int, error) {
	var bodyStart, bodyEnd int
	found := false
	err := scanObjectMembers(rawFile, func(key string, s, e int) error {
		if key == "body" {
			bodyStart, bodyEnd = s, e
			found = true // last wins, matching encoding/json duplicate key behavior
		}
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	if !found {
		return 0, 0, fmt.Errorf("catalog: cache envelope has no body")
	}
	return bodyStart, bodyEnd, nil
}

func canonicalBodyForCache(body []byte) ([]byte, error) {
	var compacted bytes.Buffer
	if err := json.Compact(&compacted, body); err != nil {
		return nil, err
	}
	return json.Marshal(json.RawMessage(compacted.Bytes()))
}

func buildCacheEnvelope(body []byte, fetchedAt time.Time, etag, lastModified string) (*cacheEnvelope, error) {
	canonical, err := canonicalBodyForCache(body)
	if err != nil || len(canonical) == 0 {
		return nil, &Error{Code: "catalog_invalid", Message: "catalog payload is not valid JSON"}
	}
	sum := sha256.Sum256(canonical)
	return &cacheEnvelope{
		Version:      cacheVersion,
		FetchedAt:    fetchedAt.UnixMilli(),
		ETag:         etag,
		LastModified: lastModified,
		Digest:       hex.EncodeToString(sum[:]),
		Body:         json.RawMessage(canonical),
	}, nil
}

// decodeCacheEnvelope validates envelope syntax and SHA-256 digest. For v2 it
// slices body directly out of rawFile without copying.
func decodeCacheEnvelope(path string) (*decodedCache, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Size() > maxCacheBytes {
		return nil, fmt.Errorf("catalog: cache is %d bytes, above the %d cap", info.Size(), maxCacheBytes)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if !json.Valid(raw) {
		return nil, fmt.Errorf("catalog: cache envelope is not JSON")
	}
	var version int
	var fetchedAt int64
	var etag, lastModified, digest string
	var bodyStart, bodyEnd int
	bodyFound := false
	err = scanObjectMembers(raw, func(key string, s, e int) error {
		val := raw[s:e]
		var uerr error
		switch key {
		case "version":
			uerr = json.Unmarshal(val, &version)
		case "fetchedAt":
			uerr = json.Unmarshal(val, &fetchedAt)
		case "etag":
			uerr = json.Unmarshal(val, &etag)
		case "lastModified":
			uerr = json.Unmarshal(val, &lastModified)
		case "digest":
			uerr = json.Unmarshal(val, &digest)
		case "body":
			bodyStart, bodyEnd = s, e
			bodyFound = true
		}
		return uerr
	})
	if err != nil {
		return nil, fmt.Errorf("catalog: cache envelope field invalid: %w", err)
	}
	if !bodyFound {
		return nil, fmt.Errorf("catalog: cache envelope has no body")
	}
	out := &decodedCache{
		meta: cacheMeta{
			etag: etag, lastModified: lastModified,
			digest: digest, fetchedAt: time.UnixMilli(fetchedAt),
		},
		version: version,
		bodyOff: -1,
	}
	switch version {
	case 1:
		var bodyStr string
		if err := json.Unmarshal(raw[bodyStart:bodyEnd], &bodyStr); err != nil || bodyStr == "" {
			return nil, fmt.Errorf("catalog: cache envelope body is invalid")
		}
		out.body = []byte(bodyStr)
	case cacheVersion:
		out.body = raw[bodyStart:bodyEnd]
		out.bodyOff = bodyStart
		if len(out.body) == 0 {
			return nil, fmt.Errorf("catalog: cache envelope body is empty")
		}
	default:
		return nil, fmt.Errorf("catalog: cache envelope has an unsupported version")
	}
	sum := sha256.Sum256(out.body)
	if hex.EncodeToString(sum[:]) != digest {
		return nil, fmt.Errorf("catalog: cache digest does not match its body")
	}
	return out, nil
}

// loadValidatedCache validates the cache body via strict JSON syntax and pin
// summary without building Model structs, and returns metadata and the
// byte-span index into the on-disk cache file. Valid v1 caches are upgraded.
func (c *catalogStore) loadValidatedCache(pins map[string]providerPin) (cacheMeta, map[string]providerSpan, []string, error) {
	dc, err := decodeCacheEnvelope(c.cachePath())
	if err != nil {
		return cacheMeta{}, nil, nil, err
	}
	count, held, err := summarizePinsFromRaw(dc.body, pins)
	if err != nil {
		return cacheMeta{}, nil, nil, err
	}
	if count == 0 {
		return cacheMeta{}, nil, nil, errNoTrustedHolder
	}
	if dc.version == 1 {
		v2, err := buildCacheEnvelope(dc.body, dc.meta.fetchedAt, dc.meta.etag, dc.meta.lastModified)
		if err != nil {
			return cacheMeta{}, nil, nil, err
		}
		written, err := c.writeCache(v2)
		if err != nil {
			return cacheMeta{}, nil, nil, err
		}
		spans, err := spansFromCacheEnvelope(written)
		if err != nil {
			return cacheMeta{}, nil, nil, err
		}
		dc.meta.digest = v2.Digest
		return dc.meta, spans, held, nil
	}
	spans, err := spansFromObject(dc.body, int64(dc.bodyOff))
	if err != nil {
		return cacheMeta{}, nil, nil, err
	}
	return dc.meta, spans, held, nil
}

func summarizeRestricted(snapshot *Snapshot, pins map[string]providerPin) (int, []string) {
	if snapshot == nil {
		return 0, nil
	}
	count := 0
	var held []string
	for id, pin := range pins {
		entry, ok := snapshot.Providers[id]
		if !ok {
			continue
		}
		if entry.BaseURL != pin.BaseURL || !slices.Equal(entry.Env, pin.Env) {
			held = append(held, id)
		}
		count++
	}
	sort.Strings(held)
	return count, held
}

// walkProvidersObject is the streaming fallback used only when there is no
// source file (Dir == "" cacheless) or an in-memory gzip fallback is active.
func (c *catalogStore) walkProvidersObject(dec *json.Decoder, want func(string) bool, visit func(Provider) error) error {
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return err
		}
		rawID, _ := keyTok.(string)
		if want != nil && !want(rawID) {
			if err := dec.Decode(&struct{}{}); err != nil {
				return err
			}
			continue
		}
		var rp rawProvider
		if err := dec.Decode(&rp); err != nil {
			return err
		}
		entry, ok := normalizeProvider(rawID, rp)
		if !ok {
			continue
		}
		pin, trusted := c.pins[entry.ID]
		if !trusted {
			continue
		}
		entry.BaseURL = pin.BaseURL
		entry.Env = append([]string(nil), pin.Env...)
		if err := visit(entry); err != nil {
			if errors.Is(err, errStopWalk) {
				return nil
			}
			return err
		}
	}
	_, err := dec.Token()
	return err
}

func (c *catalogStore) walkRawPayload(r io.Reader, want func(string) bool, visit func(Provider) error) error {
	dec := json.NewDecoder(r)
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return &Error{Code: "catalog_invalid", Message: "catalog payload is not valid JSON"}
	}
	return c.walkProvidersObject(dec, want, visit)
}

// readSpansFromOpenFile decodes only the wanted provider byte ranges from f
// via ReadAt. Spans are visited in sorted key order for determinism.
func (c *catalogStore) readSpansFromOpenFile(f *os.File, spans map[string]providerSpan, want func(string) bool, visit func(Provider) error) error {
	for _, id := range sortedKeys(spans) {
		span := spans[id]
		if want != nil && !want(span.rawKey) {
			continue
		}
		if span.size <= 0 || span.size > maxCacheBytes {
			return fmt.Errorf("catalog: invalid provider span size %d", span.size)
		}
		buf := make([]byte, span.size)
		n, err := f.ReadAt(buf, span.off)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if int64(n) != span.size {
			return fmt.Errorf("catalog: short read of provider span (%d of %d bytes)", n, span.size)
		}
		var rp rawProvider
		if err := json.Unmarshal(buf, &rp); err != nil {
			return fmt.Errorf("catalog: decode provider %s: %w", id, err)
		}
		entry, ok := normalizeProvider(span.rawKey, rp)
		if !ok || entry.ID != id {
			continue
		}
		pin, trusted := c.pins[entry.ID]
		if !trusted {
			continue
		}
		entry.BaseURL = pin.BaseURL
		entry.Env = append([]string(nil), pin.Env...)
		if err := visit(entry); err != nil {
			if errors.Is(err, errStopWalk) {
				return nil
			}
			return err
		}
	}
	return nil
}

// walkActiveProviders reads only the requested providers from the active
// source on demand and releases them when returning. Holding RLock during the
// brief file ReadAt keeps path and span index consistent with atomic renames.
func (c *catalogStore) walkActiveProviders(want func(string) bool, visit func(Provider) error) error {
	c.mu.RLock()
	srcPath := c.srcPath
	spans := c.srcSpans
	memGzip := c.memGzip
	var fileErr error
	if srcPath != "" {
		f, err := os.Open(srcPath)
		if err == nil {
			fileErr = c.readSpansFromOpenFile(f, spans, want, visit)
			_ = f.Close()
		} else {
			fileErr = err
		}
	}
	c.mu.RUnlock()
	if srcPath != "" && fileErr == nil {
		return nil
	}

	// Self-contained gzip fallback: cacheless mode (Dir == ""), a cacheless
	// refresh, failed persistence, or an unreadable source file.
	gzData := memGzip
	if len(gzData) == 0 {
		gzData = embeddedSnapshot
	}
	gz, err := gzip.NewReader(bytes.NewReader(gzData))
	if err != nil {
		return fmt.Errorf("catalog: snapshot source is unreadable: %w", err)
	}
	defer func() { _ = gz.Close() }()
	return c.walkRawPayload(gz, want, visit)
}

// findActiveProvider returns one pinned provider from the active source,
// reading only that provider's byte span.
func (c *catalogStore) findActiveProvider(providerID string) (Provider, bool) {
	var found Provider
	ok := false
	_ = c.walkActiveProviders(func(rawID string) bool {
		return rawID == providerID || sanitizeText(rawID) == providerID
	}, func(entry Provider) error {
		if entry.ID == providerID {
			found = entry
			ok = true
			return errStopWalk
		}
		return nil
	})
	return found, ok
}

// activeSnapshotForMatch materializes a transient restricted snapshot for
// matchModel's cross-provider ranking from ReadAt provider spans. The caller
// must not retain it; Service never stores the returned pointer.
func (c *catalogStore) activeSnapshotForMatch() *Snapshot {
	providers := make(map[string]Provider)
	if err := c.walkActiveProviders(nil, func(entry Provider) error {
		providers[entry.ID] = entry
		return nil
	}); err != nil {
		return nil
	}
	return &Snapshot{Providers: providers}
}

// refresh performs one conditional fetch. The parsed snapshot is validated and
// discarded before return; only canonical JSON bytes on disk and a tiny byte
// span index are published for subsequent on-demand reads.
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
	count, held := summarizeRestricted(snapshot, c.pins)
	// snapshot is a local variable never stored on catalogStore: it goes out
	// of scope when refresh returns, so GC is free to reclaim the parsed tree.
	if len(held) > 0 {
		c.logger.Warn("catalog: refresh carried endpoint or credential changes the catalog pin holds",
			"providers", held)
	}
	if count == 0 {
		return false, c.fail(errors.New("catalog has no trusted provider"), "catalog refresh failed")
	}
	newETag, newLastModified := response.Header.Get("ETag"), response.Header.Get("Last-Modified")
	fetchedAt := c.now()
	envelope, err := buildCacheEnvelope(body, fetchedAt, newETag, newLastModified)
	if err != nil {
		return false, c.fail(err, "catalog refresh carried invalid data")
	}

	var (
		srcPath  string
		srcSpans map[string]providerSpan
		memGzip  []byte
	)
	if c.dir != "" {
		written, werr := c.writeCache(envelope)
		if werr != nil {
			c.logger.Warn("catalog: cannot persist the refreshed snapshot", "error", werr)
		} else {
			if spans, serr := spansFromCacheEnvelope(written); serr == nil {
				srcPath = c.cachePath()
				srcSpans = spans
			}
		}
	}
	if srcPath == "" {
		compressed, zerr := gzipBytes(envelope.Body)
		if zerr != nil {
			return false, c.fail(zerr, "catalog refresh could not be cached")
		}
		memGzip = compressed
	}

	c.mu.Lock()
	previousDigest := c.digest
	c.useCache = srcPath != ""
	c.srcPath = srcPath
	c.srcSpans = srcSpans
	c.memGzip = memGzip
	c.etag = newETag
	c.lastModified = newLastModified
	c.digest = envelope.Digest
	c.fetchedAt = time.UnixMilli(envelope.FetchedAt)
	c.lastSuccess = c.fetchedAt
	c.lastError = ""
	c.mu.Unlock()
	same := previousDigest != "" && previousDigest == envelope.Digest
	return !same, nil
}

func gzipBytes(raw []byte) ([]byte, error) {
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(raw); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// fail records a refresh failure without changing the active source.
func (c *catalogStore) fail(err error, message string) error {
	c.mu.Lock()
	c.lastError = message
	c.mu.Unlock()
	return &Error{Code: "catalog_refresh_failed", Message: message + ": " + err.Error()}
}

// markSuccess records a 304 without touching the active source.
func (c *catalogStore) markSuccess(at time.Time, etag, lastModified string) {
	c.mu.Lock()
	c.fetchedAt = at
	c.lastSuccess = at
	c.etag = etag
	c.lastModified = lastModified
	c.lastError = ""
	c.mu.Unlock()
}

// writeCache atomically replaces the cache envelope with 0600 permissions and
// returns the exact marshaled bytes written to disk.
func (c *catalogStore) writeCache(envelope *cacheEnvelope) ([]byte, error) {
	if c.dir == "" {
		return nil, nil
	}
	dir := filepath.Join(c.dir, "catalog")
	raw, err := json.Marshal(envelope)
	if err != nil {
		return nil, err
	}
	if len(raw) > maxCacheBytes {
		return nil, fmt.Errorf("catalog: cache envelope would exceed the %d byte cap", maxCacheBytes)
	}
	path := filepath.Join(dir, cacheFileName)
	if err := writeFileAtomic0600(dir, path, raw); err != nil {
		return nil, err
	}
	return raw, nil
}
