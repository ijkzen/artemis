package state

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// Invariant: every pooled writer and reader connection carries the bounded
// 8 MiB page cache pragma (not the old 32 MiB ceiling), reader concurrency stays
// 4 connections wide, and idle readers shrink back to at most one warm
// connection so closed pool connections release their SQLite page caches.
func TestSQLitePoolsBoundPageCacheAndShrinkIdleReaders(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "artemisd.db")

	writer, err := openWriter(ctx, path)
	if err != nil {
		t.Fatalf("openWriter: %v", err)
	}
	t.Cleanup(func() { _ = writer.Close() })

	reader, err := openReader(ctx, path)
	if err != nil {
		t.Fatalf("openReader: %v", err)
	}
	t.Cleanup(func() { _ = reader.Close() })

	const wantCacheKiB = -8192
	var writerCache int
	if err := writer.QueryRowContext(ctx, "PRAGMA cache_size").Scan(&writerCache); err != nil {
		t.Fatalf("writer PRAGMA cache_size: %v", err)
	}
	if writerCache != wantCacheKiB {
		t.Errorf("writer cache_size = %d KiB, want %d", writerCache, wantCacheKiB)
	}
	if got := writer.Stats().MaxOpenConnections; got != 1 {
		t.Errorf("writer MaxOpenConnections = %d, want 1", got)
	}

	// Pin 4 distinct reader connections at once: this proves both that all 4
	// slots are usable concurrently and that each individual connection (not
	// only the first pooled one) received the 8 MiB cache_size pragma.
	pinned := make([]*sql.Conn, 0, 4)
	for i := 0; i < 4; i++ {
		conn, err := reader.Conn(ctx)
		if err != nil {
			t.Fatalf("reader.Conn %d: %v", i, err)
		}
		pinned = append(pinned, conn)
	}
	for i, conn := range pinned {
		var cacheSize int
		if err := conn.QueryRowContext(ctx, "PRAGMA cache_size").Scan(&cacheSize); err != nil {
			t.Fatalf("reader conn %d PRAGMA cache_size: %v", i, err)
		}
		if cacheSize != wantCacheKiB {
			t.Errorf("reader conn %d cache_size = %d KiB, want %d", i, cacheSize, wantCacheKiB)
		}
	}
	if got := reader.Stats().InUse; got != 4 {
		t.Errorf("reader InUse with 4 pinned conns = %d, want 4 (concurrency regressed)", got)
	}
	if got := reader.Stats().MaxOpenConnections; got != 4 {
		t.Errorf("reader MaxOpenConnections = %d, want 4", got)
	}

	for i, conn := range pinned {
		if err := conn.Close(); err != nil {
			t.Fatalf("close reader conn %d: %v", i, err)
		}
	}
	// With the old SetMaxIdleConns(4) this stayed 4; with MaxIdleConns(1)
	// database/sql closes excess returned connections synchronously.
	if got := reader.Stats().Idle; got > 1 {
		t.Errorf("reader idle connections after releasing 4 = %d, want <= 1", got)
	}
}
