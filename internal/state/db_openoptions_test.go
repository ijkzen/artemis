package state_test

import (
	"context"
	"database/sql"
	"strings"
	"sync"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
	_ "modernc.org/sqlite"
)

// OpenWithOptions passes writer and reader DSNs (with all state pragmas intact)
// to a custom OpenDB hook, and default Open behavior is unchanged when OpenDB
// is nil.
func TestOpenWithOptionsCustomOpenDBPreservesPragmasAndPools(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var dsns []string
	store, err := state.OpenWithOptions(context.Background(), t.TempDir(), state.OpenOptions{
		OpenDB: func(dsn string) (*sql.DB, error) {
			mu.Lock()
			dsns = append(dsns, dsn)
			mu.Unlock()
			return sql.Open("sqlite", dsn)
		},
	})
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	defer func() { _ = store.Close() }()

	mu.Lock()
	gotDSNs := append([]string(nil), dsns...)
	mu.Unlock()
	if len(gotDSNs) != 2 {
		t.Fatalf("OpenDB called %d times, want 2 (writer + reader)", len(gotDSNs))
	}
	var writerDSN, readerDSN string
	for _, d := range gotDSNs {
		if strings.Contains(d, "mode=ro") {
			readerDSN = d
		} else {
			writerDSN = d
		}
	}
	if writerDSN == "" || readerDSN == "" {
		t.Fatalf("expected one writer DSN and one mode=ro reader DSN, got %q", gotDSNs)
	}
	for _, d := range []string{writerDSN, readerDSN} {
		if !strings.Contains(d, "cache_size%28-8192%29") && !strings.Contains(d, "cache_size(-8192)") {
			t.Errorf("DSN missing state cache_size(-8192) pragma: %s", d)
		}
	}

	var writerCache, readerCache int
	if err := store.DB.QueryRowContext(context.Background(), "PRAGMA cache_size").Scan(&writerCache); err != nil {
		t.Fatalf("writer cache_size query: %v", err)
	}
	if err := store.Read.QueryRowContext(context.Background(), "PRAGMA cache_size").Scan(&readerCache); err != nil {
		t.Fatalf("reader cache_size query: %v", err)
	}
	if writerCache != -8192 || readerCache != -8192 {
		t.Errorf("cache_size = writer %d / reader %d, want -8192/-8192", writerCache, readerCache)
	}

	// Store remains fully operational through the custom pool (schema migrated
	// and queryable).
	if store.SchemaVersion <= 0 {
		t.Errorf("SchemaVersion = %d, want migrations applied", store.SchemaVersion)
	}
}
