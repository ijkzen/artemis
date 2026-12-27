package daemon_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/ijkzen/artemis/internal/childenv"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/logging"
	"github.com/ijkzen/artemis/protocol"
)

// TestCredentialsNeverEnterStateEventsExportsLogsOrChildEnvironments is the
// SEC-1 canary: a credential written through the write-only API lives in the
// credentials table (ADR-0013) and nowhere else — not in another table, the
// event log, an export, a log file, the process environment, or a child
// environment.
func TestCredentialsNeverEnterStateEventsExportsLogsOrChildEnvironments(t *testing.T) {
	const canary = "sk-canary-never-persisted-0123456789"

	stateDir := t.TempDir()
	logPath := filepath.Join(stateDir, "logs", "artemisd.log")
	logWriter, err := logging.Open(logPath, logging.DefaultSegmentBytes, logging.DefaultSegments)
	if err != nil {
		t.Fatalf("logging.Open: %v", err)
	}
	logger := slog.New(slog.NewJSONHandler(logWriter, &slog.HandlerOptions{Level: slog.LevelDebug}))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv, err := daemon.Start(ctx, daemon.Options{
		ConfigHome:         t.TempDir(),
		Home:               t.TempDir(),
		StateDir:           stateDir,
		DisableConfigWatch: true,
		Logger:             logger,
	})
	if err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	token := srv.LocalToken()
	request := func(method, path, body string) (int, []byte) {
		t.Helper()
		req, err := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer func() { _ = resp.Body.Close() }()
		out, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read response: %v", err)
		}
		return resp.StatusCode, out
	}

	status, body := request(http.MethodPut,
		"/api/v1/credentials/providers/openai", `{"value":"`+canary+`"}`)
	if status != http.StatusNoContent {
		t.Fatalf("PUT credential status = %d, want 204 (%s)", status, body)
	}
	status, body = request(http.MethodGet, "/api/v1/credentials/providers/openai", "")
	if status != http.StatusOK {
		t.Fatalf("GET credential status = %d, want 200 (%s)", status, body)
	}
	if strings.Contains(string(body), canary) {
		t.Fatalf("GET credential leaked the value: %s", body)
	}

	workspaceDir := t.TempDir()
	status, body = request(http.MethodPost, "/api/v1/workspaces",
		fmt.Sprintf(`{"root":%q}`, workspaceDir))
	if status != http.StatusCreated {
		t.Fatalf("POST workspace status = %d, want 201 (%s)", status, body)
	}
	var workspace protocol.Workspace
	if err := json.Unmarshal(body, &workspace); err != nil {
		t.Fatalf("decode workspace: %v (%s)", err, body)
	}
	status, body = request(http.MethodPost, "/api/v1/sessions",
		fmt.Sprintf(`{"workspaceID":%q,"title":"canary"}`, workspace.ID))
	if status != http.StatusCreated {
		t.Fatalf("POST session status = %d, want 201 (%s)", status, body)
	}
	var session protocol.Session
	if err := json.Unmarshal(body, &session); err != nil {
		t.Fatalf("decode session: %v (%s)", err, body)
	}
	// Export while the session is idle. Prompt admission wakes the runtime
	// asynchronously, so exporting after a prompt would race the execution and
	// intermittently answer 409 instead of exercising the export path.
	status, export := request(http.MethodGet,
		"/api/v1/sessions/"+string(session.ID)+"/export?includeChildren=true", "")
	if status != http.StatusOK {
		t.Fatalf("export status = %d, want 200", status)
	}
	if bytes.Contains(export, []byte(canary)) {
		t.Fatal("session export contains the credential value")
	}

	// A prompt makes the durable event log carry an execution. Admission only
	// enqueues it; shutdown below stops and flushes the execution, and the
	// state-directory scan covers whatever the runtime wrote.
	status, body = request(http.MethodPost, "/api/v1/sessions/"+string(session.ID)+"/prompt",
		`{"text":"hello from the canary test"}`)
	if status != http.StatusOK {
		t.Fatalf("prompt status = %d, want 200 (%s)", status, body)
	}

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	ts.Close()
	if err := logWriter.Close(); err != nil {
		t.Fatalf("close log: %v", err)
	}

	// The value is present exactly where the design puts it: the credentials
	// table.
	dbPath := filepath.Join(stateDir, "artemisd.db")
	db := openReadOnlyDB(t, dbPath)
	defer func() { _ = db.Close() }()
	var stored string
	if err := db.QueryRow(
		`SELECT value FROM credentials WHERE scope = 'providers' AND id = 'openai'`).Scan(&stored); err != nil {
		t.Fatalf("read the stored credential: %v", err)
	}
	if stored != canary {
		t.Fatalf("stored credential = %q, want the canary", stored)
	}

	// No other table carries the value.
	for _, table := range tablesWithValue(t, db, canary) {
		if table != "credentials" {
			t.Errorf("table %s contains the credential", table)
		}
	}

	// No file outside the database carries it: the database and its WAL are
	// the plaintext store by design.
	for _, path := range scanTree(t, stateDir, canary) {
		if isDatabaseFile(path) {
			continue
		}
		t.Errorf("state file %s contains the credential", path)
	}

	env := childenv.Build(os.Environ(), childenv.Options{})
	joined := strings.Join(env, "\n")
	if strings.Contains(joined, canary) {
		t.Errorf("child environment contains the credential")
	}
	for _, entry := range env {
		if strings.HasPrefix(entry, "ARTEMIS_") {
			t.Errorf("child environment carries %q", strings.SplitN(entry, "=", 2)[0])
		}
	}
	if strings.Contains(strings.Join(os.Environ(), "\n"), canary) {
		t.Error("the server exported the credential value into its own environment")
	}

	// The state directory and the database keep their modes.
	if runtime.GOOS != "windows" {
		for path, want := range map[string]os.FileMode{
			stateDir: 0o700,
			logPath:  0o600,
			dbPath:   0o600,
		} {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatalf("stat %s: %v", path, err)
			}
			if perm := info.Mode().Perm(); perm != want {
				t.Errorf("%s mode = %o, want %o", path, perm, want)
			}
		}
	}
}

// TestServerAdvertisesTheCredentialCapability checks that GET /meta reports
// the credential seam the state database always backs.
func TestServerAdvertisesTheCredentialCapability(t *testing.T) {
	t.Parallel()

	srv := startTestServer(t, daemon.Options{StateDir: t.TempDir()})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	resp, err := http.Get(ts.URL + "/meta")
	if err != nil {
		t.Fatalf("GET /meta: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var meta protocol.Meta
	if err := json.NewDecoder(resp.Body).Decode(&meta); err != nil {
		t.Fatalf("decode meta: %v", err)
	}
	found := false
	for _, capability := range meta.Capabilities {
		if capability == protocol.CapabilityCredentials {
			found = true
		}
	}
	if !found {
		t.Errorf("capabilities = %v, want %s", meta.Capabilities, protocol.CapabilityCredentials)
	}
}

// openReadOnlyDB opens the state database for the canary's SQL checks without
// taking the state-directory lock.
func openReadOnlyDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	if err := db.Ping(); err != nil {
		t.Fatalf("ping database: %v", err)
	}
	return db
}

// tablesWithValue returns every table whose any column contains needle. The
// canary must appear in the credentials table and in no other.
func tablesWithValue(t *testing.T, db *sql.DB, needle string) []string {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan table name: %v", err)
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("list tables: %v", err)
	}
	if err := rows.Close(); err != nil {
		t.Fatalf("close tables: %v", err)
	}

	var hits []string
	for _, table := range tables {
		if tableHasValue(t, db, table, needle) {
			hits = append(hits, table)
		}
	}
	return hits
}

// tableHasValue scans one table for a value, casting every column to text so
// an embedded JSON blob is covered too.
func tableHasValue(t *testing.T, db *sql.DB, table, needle string) bool {
	t.Helper()
	rows, err := db.Query(fmt.Sprintf(`PRAGMA table_info("%s")`, quoteIdentifier(table)))
	if err != nil {
		t.Fatalf("table info %s: %v", table, err)
	}
	var columns []string
	for rows.Next() {
		var (
			cid     int
			name    string
			typ     string
			notNull int
			dflt    any
			pk      int
		)
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			t.Fatalf("scan table info %s: %v", table, err)
		}
		columns = append(columns, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("table info %s: %v", table, err)
	}
	if err := rows.Close(); err != nil {
		t.Fatalf("close table info %s: %v", table, err)
	}
	if len(columns) == 0 {
		return false
	}

	conditions := make([]string, 0, len(columns))
	args := make([]any, 0, len(columns))
	for _, column := range columns {
		conditions = append(conditions, fmt.Sprintf(`CAST("%s" AS TEXT) LIKE ?`, quoteIdentifier(column)))
		args = append(args, "%"+needle+"%")
	}
	var count int
	query := fmt.Sprintf(`SELECT COUNT(*) FROM "%s" WHERE %s`,
		quoteIdentifier(table), strings.Join(conditions, " OR "))
	if err := db.QueryRow(query, args...).Scan(&count); err != nil {
		t.Fatalf("scan table %s: %v", table, err)
	}
	return count > 0
}

// quoteIdentifier doubles embedded quotes inside a double-quoted SQL
// identifier.
func quoteIdentifier(name string) string {
	return strings.ReplaceAll(name, `"`, `""`)
}

// isDatabaseFile reports whether path is the state database or one of its
// journal files, the design's plaintext credential store.
func isDatabaseFile(path string) bool {
	base := filepath.Base(path)
	return base == "artemisd.db" || base == "artemisd.db-wal" || base == "artemisd.db-shm"
}

// scanTree returns every regular file under root that contains needle.
func scanTree(t *testing.T, root, needle string) []string {
	t.Helper()
	var hits []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !entry.Type().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(data, []byte(needle)) {
			hits = append(hits, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scan %s: %v", root, err)
	}
	return hits
}
