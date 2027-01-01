package state_test

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/pressly/goose/v3"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

func kanbanPtr[T any](v T) *T { return &v }

func openKanbanStore(t *testing.T) *state.Store {
	t.Helper()
	store, err := state.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func kanbanWorkspace(t *testing.T, store *state.Store) *state.Workspace {
	t.Helper()
	ws, err := store.RegisterWorkspace(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	return ws
}

func kanbanBoard(t *testing.T, store *state.Store, wsID, name string) *state.KanbanBoard {
	t.Helper()
	b, err := store.CreateKanbanBoard(context.Background(), wsID, state.KanbanBoardCreate{Name: name})
	if err != nil {
		t.Fatalf("CreateKanbanBoard(%q): %v", name, err)
	}
	return b
}

func kanbanCard(t *testing.T, store *state.Store, wsID, boardID string, status state.KanbanStatus, title string) *state.KanbanCardMutation {
	t.Helper()
	m, err := store.CreateKanbanCard(context.Background(), wsID, boardID, state.KanbanCardCreate{Status: status, Title: title})
	if err != nil {
		t.Fatalf("CreateKanbanCard(%q, %q): %v", status, title, err)
	}
	return m
}

func cardTitles(cards []state.KanbanCard) []string {
	out := make([]string, len(cards))
	for i, c := range cards {
		out[i] = c.Title
	}
	return out
}

func assertTitles(t *testing.T, cards []state.KanbanCard, want ...string) {
	t.Helper()
	got := cardTitles(cards)
	if len(got) != len(want) {
		t.Fatalf("card titles = %v, want %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("card titles = %v, want %v", got, want)
		}
	}
}

func boardCards(t *testing.T, store *state.Store, wsID, boardID string) ([]state.KanbanCard, *state.KanbanBoard) {
	t.Helper()
	b, cards, err := store.GetKanbanBoard(context.Background(), wsID, boardID)
	if err != nil {
		t.Fatalf("GetKanbanBoard: %v", err)
	}
	return cards, b
}

// Migration 0040 -> 0041 preserves pre-existing workspace rows and creates a
// pre-migration backup; fresh stores land on 41 and both tables are STRICT.
func TestKanbanSchema41MigrationFrom40AndStrictTables(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "artemisd.db")

	entries, err := os.ReadDir("migrations")
	if err != nil {
		t.Fatalf("read migrations dir: %v", err)
	}
	migFS := fstest.MapFS{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		ver, err := strconv.ParseInt(strings.SplitN(entry.Name(), "_", 2)[0], 10, 64)
		if err != nil {
			t.Fatalf("parse migration name %s: %v", entry.Name(), err)
		}
		if ver > 40 {
			continue
		}
		data, err := os.ReadFile(filepath.Join("migrations", entry.Name()))
		if err != nil {
			t.Fatalf("read migration %s: %v", entry.Name(), err)
		}
		migFS[entry.Name()] = &fstest.MapFile{Data: data}
	}

	rawDB, err := sql.Open("sqlite", dbPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("sql.Open raw: %v", err)
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, rawDB, migFS)
	if err != nil {
		_ = rawDB.Close()
		t.Fatalf("goose provider: %v", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		_ = rawDB.Close()
		t.Fatalf("migrate to 40: %v", err)
	}
	if v, err := provider.GetDBVersion(ctx); err != nil || v != 40 {
		_ = rawDB.Close()
		t.Fatalf("pre-upgrade version = %d (%v), want 40", v, err)
	}
	const wsID = "ws_00000000-0000-7000-8000-0000000000aa"
	rootDir := t.TempDir()
	if _, err := rawDB.ExecContext(ctx,
		`INSERT INTO workspaces (id, root, name, created_ms) VALUES (?, ?, 'Pre40 Project', 12345)`, wsID, rootDir); err != nil {
		_ = rawDB.Close()
		t.Fatalf("insert pre-40 workspace: %v", err)
	}
	if _, err := rawDB.ExecContext(ctx,
		`INSERT INTO workspace_roots (workspace_id, root_path, position, is_primary) VALUES (?, ?, 0, 1)`, wsID, rootDir); err != nil {
		_ = rawDB.Close()
		t.Fatalf("insert pre-40 workspace_roots: %v", err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}

	store, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("Open upgraded store: %v", err)
	}
	defer func() { _ = store.Close() }()
	if store.SchemaVersion != 41 || state.LatestSchemaVersion != 41 {
		t.Fatalf("SchemaVersion = %d, LatestSchemaVersion = %d, want 41", store.SchemaVersion, state.LatestSchemaVersion)
	}

	backup := state.NewestBackup(dir)
	if backup == "" {
		t.Fatal("pre-migration backup was not created when upgrading 40 -> 41")
	}
	bdb, err := sql.Open("sqlite", "file:"+backup+"?mode=ro")
	if err != nil {
		t.Fatalf("open backup read-only: %v", err)
	}
	var backupVer int64
	err = bdb.QueryRow(`SELECT MAX(version_id) FROM goose_db_version`).Scan(&backupVer)
	_ = bdb.Close()
	if err != nil || backupVer != 40 {
		t.Fatalf("backup version = %d (%v), want pre-migration 40", backupVer, err)
	}

	ws, err := store.GetWorkspace(ctx, wsID)
	if err != nil || ws.Name != "Pre40 Project" || ws.Root != rootDir {
		t.Fatalf("migrated workspace = %+v, err=%v", ws, err)
	}
	board := kanbanBoard(t, store, wsID, "after upgrade")
	kanbanCard(t, store, wsID, board.ID, state.KanbanStatusTodo, "works")

	for _, table := range []string{"kanban_boards", "kanban_cards"} {
		var ddl string
		if err := store.Read.QueryRow(`SELECT sql FROM sqlite_master WHERE name = ?`, table).Scan(&ddl); err != nil {
			t.Fatalf("read DDL %s: %v", table, err)
		}
		if !strings.Contains(strings.ToUpper(ddl), "STRICT") {
			t.Errorf("table %s DDL is not STRICT: %s", table, ddl)
		}
	}
	if _, err := store.DB.Exec(
		`INSERT INTO kanban_boards (id, workspace_id, name, revision, cards_revision, created_ms, updated_ms)
		 VALUES ('kbd_bad', ?, 'x', 'not-an-int', 1, 1, 1)`, wsID); err == nil {
		t.Fatal("STRICT table accepted non-integer revision")
	}

	// Fresh database opens directly at 41 with zero pre-migration backups.
	freshDir := t.TempDir()
	fresh, err := state.Open(ctx, freshDir)
	if err != nil {
		t.Fatalf("open fresh store: %v", err)
	}
	defer func() { _ = fresh.Close() }()
	if fresh.SchemaVersion != 41 {
		t.Fatalf("fresh SchemaVersion = %d, want 41", fresh.SchemaVersion)
	}
	if got := state.NewestBackup(freshDir); got != "" {
		t.Fatalf("fresh store created unexpected pre-migration backup: %s", got)
	}
}

// Board ownership binds only to stable WorkspaceID: roots edits, primary switch,
// legacy root relocation leave boards/cards untouched; DeleteWorkspace and
// DeleteKanbanBoard cascade-remove rows and duplicate names are allowed.
func TestKanbanDuplicateNamesRootsDecouplingAndCascade(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openKanbanStore(t)
	r1, r2, r3 := t.TempDir(), t.TempDir(), t.TempDir()
	ws, err := store.CreateWorkspace(ctx, state.WorkspaceCreate{Roots: []string{r1, r2}, PrimaryRoot: r1, Name: "proj"})
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	b1 := kanbanBoard(t, store, ws.ID, "2026 December")
	b2 := kanbanBoard(t, store, ws.ID, "2026 December")
	if b1.ID == b2.ID || !strings.HasPrefix(b1.ID, "kbd_") {
		t.Fatalf("board IDs = %q, %q; want distinct kbd_ IDs", b1.ID, b2.ID)
	}
	kanbanCard(t, store, ws.ID, b1.ID, state.KanbanStatusDoing, "c1")
	kanbanCard(t, store, ws.ID, b1.ID, state.KanbanStatusTodo, "c2")
	kanbanCard(t, store, ws.ID, b2.ID, state.KanbanStatusDone, "c3")

	// Roots edit + primary switch.
	_, cur, err := store.UpdateWorkspace(ctx, ws.ID, state.WorkspaceUpdate{
		BaseRevision: ws.Revision,
		Roots:        &[]string{r2, r1},
		PrimaryRoot:  &r2,
	})
	if err != nil {
		t.Fatalf("UpdateWorkspace roots/primary: %v", err)
	}
	// Legacy root relocation.
	newPrimary := r3
	_, cur2, err := store.UpdateWorkspace(ctx, ws.ID, state.WorkspaceUpdate{
		BaseRevision: cur.Revision,
		Root:         &newPrimary,
	})
	if err != nil {
		t.Fatalf("UpdateWorkspace relocate: %v", err)
	}
	wantRoot, err := filepath.EvalSymlinks(r3)
	if err != nil {
		t.Fatal(err)
	}
	if cur2.Root != wantRoot {
		t.Fatalf("relocated workspace root = %q, want %q", cur2.Root, wantRoot)
	}
	gotBoard, cards, err := store.GetKanbanBoard(ctx, ws.ID, b1.ID)
	if err != nil || gotBoard.WorkspaceID != ws.ID {
		t.Fatalf("board after root changes = %+v, %v", gotBoard, err)
	}
	assertTitles(t, cards, "c2", "c1")

	// Cross-workspace board ID must never be visible or deletable via another workspace.
	other := kanbanWorkspace(t, store)
	if _, _, err := store.GetKanbanBoard(ctx, other.ID, b1.ID); !errors.Is(err, state.ErrKanbanBoardNotFound) {
		t.Fatalf("cross-workspace GetKanbanBoard = %v, want ErrKanbanBoardNotFound", err)
	}
	if err := store.DeleteKanbanBoard(ctx, other.ID, b1.ID); !errors.Is(err, state.ErrKanbanBoardNotFound) {
		t.Fatalf("cross-workspace DeleteKanbanBoard = %v, want ErrKanbanBoardNotFound", err)
	}

	// DeleteKanbanBoard cascades its own cards only.
	if err := store.DeleteKanbanBoard(ctx, ws.ID, b2.ID); err != nil {
		t.Fatalf("DeleteKanbanBoard b2: %v", err)
	}
	var b2Cards int
	if err := store.Read.QueryRow(`SELECT COUNT(*) FROM kanban_cards WHERE board_id = ?`, b2.ID).Scan(&b2Cards); err != nil || b2Cards != 0 {
		t.Fatalf("b2 cards after board delete = %d (%v), want 0", b2Cards, err)
	}
	if err := store.DeleteKanbanBoard(ctx, ws.ID, b2.ID); !errors.Is(err, state.ErrKanbanBoardNotFound) {
		t.Fatalf("repeat DeleteKanbanBoard = %v, want ErrKanbanBoardNotFound", err)
	}

	if err := store.DeleteWorkspace(ctx, ws.ID); err != nil {
		t.Fatalf("DeleteWorkspace: %v", err)
	}
	var boardsLeft, cardsLeft int
	if err := store.Read.QueryRow(`SELECT COUNT(*) FROM kanban_boards`).Scan(&boardsLeft); err != nil {
		t.Fatal(err)
	}
	if err := store.Read.QueryRow(`SELECT COUNT(*) FROM kanban_cards`).Scan(&cardsLeft); err != nil {
		t.Fatal(err)
	}
	if boardsLeft != 0 || cardsLeft != 0 {
		t.Fatalf("rows after DeleteWorkspace = boards %d, cards %d; want 0, 0", boardsLeft, cardsLeft)
	}
}

// Loose workspace rejects board creation with ErrWorkspaceManaged; unknown
// workspaces return ErrNotFound from workspace-scoped board/search entry points.
func TestKanbanLooseWorkspaceAndMissingWorkspaceErrors(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openKanbanStore(t)

	// Even before EnsureLooseWorkspace creates the row, the reserved ID is managed.
	if _, err := store.CreateKanbanBoard(ctx, protocol.LooseWorkspaceID, state.KanbanBoardCreate{Name: "loose"}); !errors.Is(err, state.ErrWorkspaceManaged) {
		t.Fatalf("loose CreateKanbanBoard = %v, want ErrWorkspaceManaged", err)
	}
	if _, err := store.EnsureLooseWorkspace(ctx, t.TempDir()); err != nil {
		t.Fatalf("EnsureLooseWorkspace: %v", err)
	}
	if _, err := store.CreateKanbanBoard(ctx, protocol.LooseWorkspaceID, state.KanbanBoardCreate{Name: "loose"}); !errors.Is(err, state.ErrWorkspaceManaged) {
		t.Fatalf("loose CreateKanbanBoard after ensure = %v, want ErrWorkspaceManaged", err)
	}

	missing := "ws_00000000-0000-7000-8000-00000000ffff"
	if _, err := store.CreateKanbanBoard(ctx, missing, state.KanbanBoardCreate{Name: "x"}); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("CreateKanbanBoard missing ws = %v, want ErrNotFound", err)
	}
	if _, _, err := store.ListKanbanBoards(ctx, missing, false, "", 0); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("ListKanbanBoards missing ws = %v, want ErrNotFound", err)
	}
	if _, _, err := store.SearchKanbanCards(ctx, missing, "x", false, "", 0); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("SearchKanbanCards missing ws = %v, want ErrNotFound", err)
	}
	if _, _, err := store.GetKanbanBoard(ctx, missing, "kbd_missing"); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("GetKanbanBoard missing ws = %v, want ErrNotFound", err)
	}
	ws := kanbanWorkspace(t, store)
	if _, err := store.CreateKanbanBoard(ctx, missing, state.KanbanBoardCreate{Name: "  "}); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("missing workspace precedence over name validation = %v, want ErrNotFound", err)
	}
	// Non-loose workspace with valid name succeeds; loose is not listed in project boards.
	if boards, _, err := store.ListKanbanBoards(ctx, ws.ID, true, "", 0); err != nil || boards == nil || len(boards) != 0 {
		t.Fatalf("empty board list = %#v, %v; want non-nil empty", boards, err)
	}
}

// List pagination is keyset (created_ms ASC, id ASC) so identical created_ms
// ties page without duplicates/omissions, and archived filter is respected.
func TestKanbanBoardListFilterPaginationAndCursors(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openKanbanStore(t)
	ws := kanbanWorkspace(t, store)

	// Seed 23 boards directly with colliding created_ms values and known IDs.
	tx, err := store.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantActiveIDs := make([]string, 0)
	wantAllIDs := make([]string, 0)
	archivedIDs := make(map[string]bool)
	baseMs := int64(1_700_000_000_000)
	for i := 0; i < 23; i++ {
		id := fmt.Sprintf("kbd_%04d", i)
		archived := i%3 == 1
		var archAt any
		if archived {
			archAt = baseMs + 100
			archivedIDs[id] = true
		}
		created := baseMs + int64(i/4) // groups of 4 share created_ms
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO kanban_boards (id, workspace_id, name, archived_at, revision, cards_revision, created_ms, updated_ms)
			VALUES (?, ?, ?, ?, 1, 1, ?, ?)`, id, ws.ID, "same-name", archAt, created, created); err != nil {
			_ = tx.Rollback()
			t.Fatalf("seed board %d: %v", i, err)
		}
		wantAllIDs = append(wantAllIDs, id)
		if !archived {
			wantActiveIDs = append(wantActiveIDs, id)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	collectBoardIDs := func(includeArchived bool, limit int) ([]string, error) {
		seen := make(map[string]bool)
		ids := make([]string, 0)
		cursor := ""
		for pages := 0; ; pages++ {
			if pages > 30 {
				return nil, errors.New("pagination did not terminate")
			}
			page, next, err := store.ListKanbanBoards(ctx, ws.ID, includeArchived, cursor, limit)
			if err != nil {
				return nil, err
			}
			if page == nil {
				return nil, errors.New("ListKanbanBoards returned nil slice")
			}
			if next != "" && len(page) == 0 {
				return nil, errors.New("empty page with non-empty cursor")
			}
			for _, b := range page {
				if seen[b.ID] {
					return nil, fmt.Errorf("duplicate board %s across pages", b.ID)
				}
				if !includeArchived && b.ArchivedAt != nil {
					return nil, fmt.Errorf("archived board %s returned with includeArchived=false", b.ID)
				}
				seen[b.ID] = true
				ids = append(ids, b.ID)
			}
			if next == "" {
				return ids, nil
			}
			cursor = next
		}
	}

	gotActive, err := collectBoardIDs(false, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(gotActive) != len(wantActiveIDs) {
		t.Fatalf("active count = %d, want %d", len(gotActive), len(wantActiveIDs))
	}
	for i := range wantActiveIDs {
		if gotActive[i] != wantActiveIDs[i] {
			t.Fatalf("active order mismatch at %d: got %s want %s", i, gotActive[i], wantActiveIDs[i])
		}
	}

	gotAll, err := collectBoardIDs(true, 2)
	if err != nil {
		t.Fatal(err)
	}
	for i := range wantAllIDs {
		if gotAll[i] != wantAllIDs[i] {
			t.Fatalf("all order mismatch at %d: got %s want %s", i, gotAll[i], wantAllIDs[i])
		}
	}
	// Archived set is exactly the 7 archived rows.
	archOnly := 0
	for _, id := range gotAll {
		if archivedIDs[id] {
			archOnly++
		}
	}
	if archOnly != len(archivedIDs) {
		t.Fatalf("archived boards in includeArchived=true = %d, want %d", archOnly, len(archivedIDs))
	}

	// Default limit when <= 0 (50 > 23, single page) and clamp > 200.
	page, next, err := store.ListKanbanBoards(ctx, ws.ID, true, "", 0)
	if err != nil || len(page) != 23 || next != "" {
		t.Fatalf("limit=0 default page = %d items, next=%q, err=%v", len(page), next, err)
	}
	page, next, err = store.ListKanbanBoards(ctx, ws.ID, true, "", 999)
	if err != nil || len(page) != 23 || next != "" {
		t.Fatalf("limit=999 clamp page = %d items, next=%q, err=%v", len(page), next, err)
	}

	// Invalid / malformed cursors.
	for _, bad := range []string{
		"!!!not-base64!!!",
		base64.RawURLEncoding.EncodeToString([]byte("{}")),
		base64.RawURLEncoding.EncodeToString([]byte(`{"c":123}`)),
		base64.RawURLEncoding.EncodeToString([]byte(`{"i":"kbd_x"}`)),
		base64.RawURLEncoding.EncodeToString([]byte(`{"c":1,"i":""}`)),
		base64.RawURLEncoding.EncodeToString([]byte("not json")),
	} {
		if _, _, err := store.ListKanbanBoards(ctx, ws.ID, false, bad, 5); !errors.Is(err, state.ErrKanbanInvalidCursor) {
			t.Errorf("cursor %q error = %v, want ErrKanbanInvalidCursor", bad, err)
		}
	}
}

// Board PATCH rules: rune bounds after TrimSpace, CAS conflict, no-op idempotent
// revision stability, repeated archive stability, archived rename refusal and
// combined unarchive+rename success.
func TestKanbanBoardUpdateCASNoOpArchiveAndValidation(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openKanbanStore(t)
	ws := kanbanWorkspace(t, store)

	for _, badName := range []string{"", "   ", strings.Repeat("名", 121), strings.Repeat("a", 121)} {
		if _, err := store.CreateKanbanBoard(ctx, ws.ID, state.KanbanBoardCreate{Name: badName}); !errors.Is(err, state.ErrKanbanInvalidInput) {
			t.Fatalf("CreateKanbanBoard invalid name len %d = %v, want ErrKanbanInvalidInput", len(badName), err)
		}
	}
	maxName := "  " + strings.Repeat("名", 120) + "  "
	b, err := store.CreateKanbanBoard(ctx, ws.ID, state.KanbanBoardCreate{Name: maxName})
	if err != nil || b.Name != strings.Repeat("名", 120) {
		t.Fatalf("120-rune name create = %+v, %v", b, err)
	}

	// Empty patch rejected.
	if _, err := store.UpdateKanbanBoard(ctx, ws.ID, b.ID, state.KanbanBoardUpdate{BaseRevision: b.Revision}); !errors.Is(err, state.ErrKanbanInvalidInput) {
		t.Fatalf("empty board patch = %v, want ErrKanbanInvalidInput", err)
	}
	// Stale baseRevision rejected even for no-op name.
	if _, err := store.UpdateKanbanBoard(ctx, ws.ID, b.ID, state.KanbanBoardUpdate{BaseRevision: 999, Name: kanbanPtr(b.Name)}); !errors.Is(err, state.ErrKanbanBoardConflict) {
		t.Fatalf("stale board patch = %v, want ErrKanbanBoardConflict", err)
	}

	// No-op rename (identical after trim) keeps revision and updated_ms untouched.
	noop, err := store.UpdateKanbanBoard(ctx, ws.ID, b.ID, state.KanbanBoardUpdate{BaseRevision: 1, Name: kanbanPtr("  " + b.Name + " ")})
	if err != nil || noop.Revision != 1 || noop.UpdatedMs != b.UpdatedMs {
		t.Fatalf("no-op rename = %+v, %v; want unchanged revision/updated_ms", noop, err)
	}

	// Archive -> repeat archive (no-op) -> rename while archived refused -> unarchive+rename allowed.
	arch, err := store.UpdateKanbanBoard(ctx, ws.ID, b.ID, state.KanbanBoardUpdate{BaseRevision: 1, Archived: kanbanPtr(true)})
	if err != nil || arch.ArchivedAt == nil || arch.Revision != 2 || arch.CardsRevision != b.CardsRevision {
		t.Fatalf("archive board = %+v, %v", arch, err)
	}
	repeatArch, err := store.UpdateKanbanBoard(ctx, ws.ID, b.ID, state.KanbanBoardUpdate{BaseRevision: 2, Archived: kanbanPtr(true)})
	if err != nil || repeatArch.Revision != 2 || repeatArch.ArchivedAt == nil || *repeatArch.ArchivedAt != *arch.ArchivedAt || repeatArch.UpdatedMs != arch.UpdatedMs {
		t.Fatalf("repeat archive = %+v, %v; want stable archived_at/revision", repeatArch, err)
	}

	// Archived board also refuses renaming to same-name? Same name is no-op and allowed.
	sameWhileArch, err := store.UpdateKanbanBoard(ctx, ws.ID, b.ID, state.KanbanBoardUpdate{BaseRevision: 2, Name: kanbanPtr(b.Name)})
	if err != nil || sameWhileArch.Revision != 2 {
		t.Fatalf("same-name patch on archived board = %+v, %v", sameWhileArch, err)
	}
	if _, err := store.UpdateKanbanBoard(ctx, ws.ID, b.ID, state.KanbanBoardUpdate{BaseRevision: 2, Name: kanbanPtr("new name")}); !errors.Is(err, state.ErrKanbanBoardArchived) {
		t.Fatalf("rename while archived = %v, want ErrKanbanBoardArchived", err)
	}
	// Invalid name on archived board still fails invalid input and leaves state unchanged.
	if _, err := store.UpdateKanbanBoard(ctx, ws.ID, b.ID, state.KanbanBoardUpdate{BaseRevision: 2, Name: kanbanPtr("   ")}); !errors.Is(err, state.ErrKanbanInvalidInput) {
		t.Fatalf("blank name on archived board = %v, want ErrKanbanInvalidInput", err)
	}
	unarchRenamed, err := store.UpdateKanbanBoard(ctx, ws.ID, b.ID, state.KanbanBoardUpdate{
		BaseRevision: 2, Name: kanbanPtr(" renamed "), Archived: kanbanPtr(false),
	})
	if err != nil || unarchRenamed.ArchivedAt != nil || unarchRenamed.Name != "renamed" || unarchRenamed.Revision != 3 {
		t.Fatalf("unarchive+rename = %+v, %v", unarchRenamed, err)
	}
	// Unarchive alone from active board is a no-op.
	unarchNoop, err := store.UpdateKanbanBoard(ctx, ws.ID, b.ID, state.KanbanBoardUpdate{BaseRevision: 3, Archived: kanbanPtr(false)})
	if err != nil || unarchNoop.Revision != 3 || unarchNoop.ArchivedAt != nil {
		t.Fatalf("archived=false on active board = %+v, %v", unarchNoop, err)
	}
}

// Cross-workspace board and cross-board card IDs return not-found errors and
// never mutate another scope's rows.
func TestKanbanCrossScopeIsolation(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openKanbanStore(t)
	ws1 := kanbanWorkspace(t, store)
	ws2 := kanbanWorkspace(t, store)
	b1 := kanbanBoard(t, store, ws1.ID, "b1")
	b2 := kanbanBoard(t, store, ws2.ID, "b2")
	c1 := kanbanCard(t, store, ws1.ID, b1.ID, state.KanbanStatusTodo, "c1").Card
	_ = kanbanCard(t, store, ws1.ID, b1.ID, state.KanbanStatusTodo, "c2").Card
	cOtherBoard := kanbanCard(t, store, ws2.ID, b2.ID, state.KanbanStatusTodo, "other").Card

	if _, err := store.UpdateKanbanBoard(ctx, ws2.ID, b1.ID, state.KanbanBoardUpdate{BaseRevision: 1, Name: kanbanPtr("hack")}); !errors.Is(err, state.ErrKanbanBoardNotFound) {
		t.Errorf("cross-ws UpdateKanbanBoard = %v, want ErrKanbanBoardNotFound", err)
	}
	if _, err := store.CreateKanbanCard(ctx, ws2.ID, b1.ID, state.KanbanCardCreate{Status: state.KanbanStatusTodo, Title: "x"}); !errors.Is(err, state.ErrKanbanBoardNotFound) {
		t.Errorf("cross-ws CreateKanbanCard = %v, want ErrKanbanBoardNotFound", err)
	}
	if _, err := store.UpdateKanbanCard(ctx, ws1.ID, b1.ID, cOtherBoard.ID, state.KanbanCardUpdate{BaseRevision: 1, Notes: kanbanPtr("hack")}); !errors.Is(err, state.ErrKanbanCardNotFound) {
		t.Errorf("cross-board UpdateKanbanCard = %v, want ErrKanbanCardNotFound", err)
	}
	if _, err := store.UpdateKanbanCard(ctx, ws2.ID, b1.ID, c1.ID, state.KanbanCardUpdate{BaseRevision: 1, Notes: kanbanPtr("hack")}); !errors.Is(err, state.ErrKanbanBoardNotFound) {
		t.Errorf("cross-ws UpdateKanbanCard = %v, want ErrKanbanBoardNotFound", err)
	}
	if _, err := store.MoveKanbanCard(ctx, ws2.ID, b1.ID, c1.ID, state.KanbanCardMove{BaseCardsRevision: 2, Status: state.KanbanStatusDone}); !errors.Is(err, state.ErrKanbanBoardNotFound) {
		t.Errorf("cross-ws MoveKanbanCard = %v, want ErrKanbanBoardNotFound", err)
	}
	if err := store.DeleteKanbanCard(ctx, ws1.ID, b1.ID, cOtherBoard.ID, 1); !errors.Is(err, state.ErrKanbanCardNotFound) {
		t.Errorf("cross-board DeleteKanbanCard = %v, want ErrKanbanCardNotFound", err)
	}

	// Cards in board B cannot be addressed through board A of the same workspace.
	b1b := kanbanBoard(t, store, ws1.ID, "b1b")
	cB := kanbanCard(t, store, ws1.ID, b1b.ID, state.KanbanStatusTodo, "in-b1b").Card
	if err := store.DeleteKanbanCard(ctx, ws1.ID, b1.ID, cB.ID, cB.Revision); !errors.Is(err, state.ErrKanbanCardNotFound) {
		t.Errorf("DeleteKanbanCard wrong board on same ws = %v, want ErrKanbanCardNotFound", err)
	}
	if _, err := store.UpdateKanbanCard(ctx, ws1.ID, b1.ID, cB.ID, state.KanbanCardUpdate{BaseRevision: cB.Revision, Title: kanbanPtr("x")}); !errors.Is(err, state.ErrKanbanCardNotFound) {
		t.Errorf("UpdateKanbanCard wrong board on same ws = %v, want ErrKanbanCardNotFound", err)
	}
}

// New cards insert at top of their status column; field bounds (rune count after
// trim, notes CRLF normalization and 4000 runes) reject without DB changes.
func TestKanbanCardCreateTopInsertAndFieldRules(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openKanbanStore(t)
	ws := kanbanWorkspace(t, store)
	b := kanbanBoard(t, store, ws.ID, "board")

	m1 := kanbanCard(t, store, ws.ID, b.ID, state.KanbanStatusTodo, " first ")
	if m1.Card.Title != "first" || m1.Card.Revision != 1 || m1.CardsRevision != 2 {
		t.Fatalf("first card = %+v, cardsRev=%d", m1.Card, m1.CardsRevision)
	}
	m2 := kanbanCard(t, store, ws.ID, b.ID, state.KanbanStatusTodo, "second")
	m3 := kanbanCard(t, store, ws.ID, b.ID, state.KanbanStatusTodo, "third")
	kanbanCard(t, store, ws.ID, b.ID, state.KanbanStatusDoing, "d1")
	kanbanCard(t, store, ws.ID, b.ID, state.KanbanStatusDone, "done1")
	if m3.Card.Position >= m2.Card.Position || m2.Card.Position >= m1.Card.Position {
		t.Fatalf("top inserts positions not descending in insert order: %q, %q, %q", m3.Card.Position, m2.Card.Position, m1.Card.Position)
	}

	cards, board := boardCards(t, store, ws.ID, b.ID)
	assertTitles(t, cards, "third", "second", "first", "d1", "done1")
	if board.CardsRevision != 6 || board.Revision != 1 {
		t.Fatalf("board after 5 creates: CardsRevision=%d, Revision=%d; want 6, 1", board.CardsRevision, board.Revision)
	}
	positionsByStatus := map[state.KanbanStatus][]string{}
	for _, c := range cards {
		ps := positionsByStatus[c.Status]
		for _, prev := range ps {
			if prev >= c.Position {
				t.Fatalf("positions not strictly ordered in %s: %q then %q", c.Status, prev, c.Position)
			}
		}
		positionsByStatus[c.Status] = append(ps, c.Position)
	}
	if cards[3].Title != "d1" || cards[4].Title != "done1" || cards[3].Status != state.KanbanStatusDoing || cards[4].Status != state.KanbanStatusDone {
		t.Fatalf("fixed column order not respected: %+v", cards)
	}

	// Title bounds and notes normalization.
	maxTitle := strings.Repeat("界", 200)
	if _, err := store.CreateKanbanCard(ctx, ws.ID, b.ID, state.KanbanCardCreate{
		Status: state.KanbanStatusDoing, Title: "  " + maxTitle + " ", Notes: "line1\r\nline2  \r\n  line3",
	}); err != nil {
		t.Fatalf("200-rune multibyte title rejected: %v", err)
	}
	mNC, err := store.CreateKanbanCard(ctx, ws.ID, b.ID, state.KanbanCardCreate{
		Status: state.KanbanStatusDoing, Title: "notes-check", Notes: "a\r\nb\r\nc  d",
	})
	if err != nil || mNC.Card.Notes != "a\nb\nc  d" {
		t.Fatalf("normalized notes = %+v, %v; want %q", mNC, err, "a\nb\nc  d")
	}

	for _, tc := range []state.KanbanCardCreate{
		{Status: "invalid", Title: "ok"},
		{Status: state.KanbanStatusTodo, Title: ""},
		{Status: state.KanbanStatusTodo, Title: " \t\n "},
		{Status: state.KanbanStatusTodo, Title: strings.Repeat("a", 201)},
		{Status: state.KanbanStatusTodo, Title: "ok", Notes: strings.Repeat("笔", 4001)},
	} {
		if _, err := store.CreateKanbanCard(ctx, ws.ID, b.ID, tc); !errors.Is(err, state.ErrKanbanInvalidInput) {
			t.Errorf("invalid card create %+v returned %v, want ErrKanbanInvalidInput", tc.Status, err)
		}
	}
	// Notes exactly 4000 runes allowed.
	notes4000 := strings.Repeat("笔", 3999) + "尾"
	mNotes, err := store.CreateKanbanCard(ctx, ws.ID, b.ID, state.KanbanCardCreate{Status: state.KanbanStatusTodo, Title: "n4000", Notes: notes4000})
	if err != nil || mNotes.Card.Notes != notes4000 {
		t.Fatalf("4000-rune notes create failed: %v", err)
	}
	// Card IDs carry kdc_ prefix.
	if !strings.HasPrefix(m1.Card.ID, "kdc_") {
		t.Fatalf("card ID prefix = %q, want kdc_", m1.Card.ID)
	}
}

// Card PATCH: atomic title+notes+status update bumps card revision once and
// cards_revision only on status change; notes-only edits never bump cards_revision.
func TestKanbanCardUpdateAtomicStatusTextAndVersions(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openKanbanStore(t)
	ws := kanbanWorkspace(t, store)
	b := kanbanBoard(t, store, ws.ID, "board")

	existingDoing := kanbanCard(t, store, ws.ID, b.ID, state.KanbanStatusDoing, "already-doing").Card
	c := kanbanCard(t, store, ws.ID, b.ID, state.KanbanStatusTodo, "start-title").Card

	// Empty patch rejected.
	if _, err := store.UpdateKanbanCard(ctx, ws.ID, b.ID, c.ID, state.KanbanCardUpdate{BaseRevision: c.Revision}); !errors.Is(err, state.ErrKanbanInvalidInput) {
		t.Fatalf("empty card patch = %v, want ErrKanbanInvalidInput", err)
	}
	// Pure title and pure notes edits bump card.revision but not cards_revision.
	mTitle, err := store.UpdateKanbanCard(ctx, ws.ID, b.ID, c.ID, state.KanbanCardUpdate{BaseRevision: 1, Title: kanbanPtr("  retitled ")})
	if err != nil || mTitle.Card.Title != "retitled" || mTitle.Card.Revision != 2 || mTitle.CardsRevision != 3 {
		t.Fatalf("title update = %+v (cardsRev %d), %v", mTitle.Card, mTitle.CardsRevision, err)
	}
	mNotes, err := store.UpdateKanbanCard(ctx, ws.ID, b.ID, c.ID, state.KanbanCardUpdate{BaseRevision: 2, Notes: kanbanPtr("n1\r\nn2")})
	if err != nil || mNotes.Card.Notes != "n1\nn2" || mNotes.Card.Revision != 3 || mNotes.CardsRevision != 3 {
		t.Fatalf("notes update = %+v (cardsRev %d), %v", mNotes.Card, mNotes.CardsRevision, err)
	}
	// No-op notes update (after normalization matches stored value) changes nothing.
	mNoopNotes, err := store.UpdateKanbanCard(ctx, ws.ID, b.ID, c.ID, state.KanbanCardUpdate{BaseRevision: 3, Notes: kanbanPtr("n1\r\nn2")})
	if err != nil || mNoopNotes.Card.Revision != 3 || mNoopNotes.Card.UpdatedMs != mNotes.Card.UpdatedMs || mNoopNotes.CardsRevision != 3 {
		t.Fatalf("no-op notes update bumped versions: %+v, %v", mNoopNotes, err)
	}
	// Invalid status patch rejected without changing card.
	if _, err := store.UpdateKanbanCard(ctx, ws.ID, b.ID, c.ID, state.KanbanCardUpdate{
		BaseRevision: 3, Status: kanbanPtr(state.KanbanStatus("backlog")),
	}); !errors.Is(err, state.ErrKanbanInvalidInput) {
		t.Fatalf("invalid status patch = %v, want ErrKanbanInvalidInput", err)
	}
	// Combined title+notes+status change appends at END of target column, bumps card once and cards_revision once.
	mBoth, err := store.UpdateKanbanCard(ctx, ws.ID, b.ID, c.ID, state.KanbanCardUpdate{
		BaseRevision: 3, Title: kanbanPtr("moved-title"), Notes: kanbanPtr("moved-notes"), Status: kanbanPtr(state.KanbanStatusDoing),
	})
	if err != nil || mBoth.Card.Revision != 4 || mBoth.CardsRevision != 4 {
		t.Fatalf("combined status+text patch = %+v (cardsRev %d), %v", mBoth.Card, mBoth.CardsRevision, err)
	}
	_, board := boardCards(t, store, ws.ID, b.ID)
	if board.CardsRevision != 4 || board.Revision != 1 {
		t.Fatalf("board revisions after status patch = rev %d cardsRev %d, want 1, 4", board.Revision, board.CardsRevision)
	}
	cards, _ := boardCards(t, store, ws.ID, b.ID)
	var doingTitles []string
	for _, dc := range cards {
		if dc.Status == state.KanbanStatusDoing {
			doingTitles = append(doingTitles, dc.Title)
		}
	}
	if len(doingTitles) != 2 || doingTitles[0] != existingDoing.Title || doingTitles[1] != "moved-title" {
		t.Fatalf("doing column after status change = %v, want [%s moved-title] (appended at end)", doingTitles, existingDoing.Title)
	}
	if mBoth.Card.Position <= existingDoing.Position {
		t.Fatalf("appended card position %q not after last target card %q", mBoth.Card.Position, existingDoing.Position)
	}

	// Stale CAS rejected and failed validation leaves status+title unchanged.
	if _, err := store.UpdateKanbanCard(ctx, ws.ID, b.ID, c.ID, state.KanbanCardUpdate{
		BaseRevision: 1, Title: kanbanPtr("nope"), Status: kanbanPtr(state.KanbanStatusDone),
	}); !errors.Is(err, state.ErrKanbanCardConflict) {
		t.Fatalf("stale card update = %v, want ErrKanbanCardConflict", err)
	}
	if _, err := store.UpdateKanbanCard(ctx, ws.ID, b.ID, c.ID, state.KanbanCardUpdate{
		BaseRevision: 4, Title: kanbanPtr("   "), Status: kanbanPtr(state.KanbanStatusDone),
	}); !errors.Is(err, state.ErrKanbanInvalidInput) {
		t.Fatalf("invalid title with status patch = %v, want ErrKanbanInvalidInput", err)
	}
	_, boardAfter := boardCards(t, store, ws.ID, b.ID)
	if boardAfter.CardsRevision != 4 {
		t.Fatalf("failed patch bumped cards_revision to %d, want 4", boardAfter.CardsRevision)
	}
	cardsB, _ := boardCards(t, store, ws.ID, b.ID)
	for _, cc := range cardsB {
		if cc.ID == c.ID && (cc.Status != state.KanbanStatusDoing || cc.Title != "moved-title" || cc.Revision != 4) {
			t.Fatalf("card mutated after rejected updates: %+v", cc)
		}
	}

	// Delete card CAS and cards_revision bump (board.revision untouched).
	if err := store.DeleteKanbanCard(ctx, ws.ID, b.ID, c.ID, 999); !errors.Is(err, state.ErrKanbanCardConflict) {
		t.Fatalf("delete stale card = %v, want ErrKanbanCardConflict", err)
	}
	if err := store.DeleteKanbanCard(ctx, ws.ID, b.ID, c.ID, 4); err != nil {
		t.Fatalf("delete card: %v", err)
	}
	_, boardAfterDel := boardCards(t, store, ws.ID, b.ID)
	if boardAfterDel.CardsRevision != 5 || boardAfterDel.Revision != 1 {
		t.Fatalf("after card delete: rev=%d cardsRev=%d, want 1, 5", boardAfterDel.Revision, boardAfterDel.CardsRevision)
	}
	if err := store.DeleteKanbanCard(ctx, ws.ID, b.ID, c.ID, 4); !errors.Is(err, state.ErrKanbanCardNotFound) {
		t.Fatalf("repeat delete card = %v, want ErrKanbanCardNotFound", err)
	}
}

// Move anchor semantics: cross-column moves resolve BeforeCardID in target column;
// wrong-column/stale/self/nonexistent anchors and stale cards_revision conflict;
// no-op moves do not bump versions.
func TestKanbanMoveAnchorsAndNoOp(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openKanbanStore(t)
	ws := kanbanWorkspace(t, store)
	b := kanbanBoard(t, store, ws.ID, "board")

	// Column order after top-inserts: todo = [t3, t2, t1], doing = [d2, d1].
	t1 := kanbanCard(t, store, ws.ID, b.ID, state.KanbanStatusTodo, "t1").Card
	t2 := kanbanCard(t, store, ws.ID, b.ID, state.KanbanStatusTodo, "t2").Card
	t3 := kanbanCard(t, store, ws.ID, b.ID, state.KanbanStatusTodo, "t3").Card
	d1 := kanbanCard(t, store, ws.ID, b.ID, state.KanbanStatusDoing, "d1").Card
	d2 := kanbanCard(t, store, ws.ID, b.ID, state.KanbanStatusDoing, "d2").Card
	cards, _ := boardCards(t, store, ws.ID, b.ID)
	_ = cards

	// Read current board CardsRevision (5 creates -> 6).
	_, board := boardCards(t, store, ws.ID, b.ID)
	baseCR := board.CardsRevision

	// Cross-column move inserting t2 BEFORE d2 in doing -> doing order [t2, d2, d1].
	m1, err := store.MoveKanbanCard(ctx, ws.ID, b.ID, t2.ID, state.KanbanCardMove{
		BaseCardsRevision: baseCR, Status: state.KanbanStatusDoing, BeforeCardID: kanbanPtr(d2.ID),
	})
	if err != nil {
		t.Fatalf("cross-column move before d2: %v", err)
	}
	if m1.Card.Status != state.KanbanStatusDoing || m1.CardsRevision != baseCR+1 || m1.Card.Revision != t2.Revision+1 {
		t.Fatalf("move result = %+v, %v", m1, err)
	}
	// Verify doing order via column filter in full board detail.
	cards, _ = boardCards(t, store, ws.ID, b.ID)
	var doingIDs []string
	for _, c := range cards {
		if c.Status == state.KanbanStatusDoing {
			doingIDs = append(doingIDs, c.ID)
		}
	}
	wantDoing := []string{m1.Card.ID, d2.ID, d1.ID}
	for i := range wantDoing {
		if doingIDs[i] != wantDoing[i] {
			t.Fatalf("doing order = %v, want %v", doingIDs, wantDoing)
		}
	}

	curCR := m1.CardsRevision
	// Stale baseCardsRevision -> ErrKanbanOrderConflict.
	if _, err := store.MoveKanbanCard(ctx, ws.ID, b.ID, t1.ID, state.KanbanCardMove{
		BaseCardsRevision: baseCR, Status: state.KanbanStatusDoing, BeforeCardID: kanbanPtr(d1.ID),
	}); !errors.Is(err, state.ErrKanbanOrderConflict) {
		t.Fatalf("stale move = %v, want ErrKanbanOrderConflict", err)
	}
	// Anchor from source column (t3 is todo, moving t1 to doing) -> ErrKanbanOrderConflict.
	if _, err := store.MoveKanbanCard(ctx, ws.ID, b.ID, t1.ID, state.KanbanCardMove{
		BaseCardsRevision: curCR, Status: state.KanbanStatusDoing, BeforeCardID: kanbanPtr(t3.ID),
	}); !errors.Is(err, state.ErrKanbanOrderConflict) {
		t.Fatalf("source-column anchor cross move = %v, want ErrKanbanOrderConflict", err)
	}
	// Nonexistent anchor -> ErrKanbanOrderConflict.
	nonexistent := "kdc_00000000-0000-7000-8000-000000000000"
	if _, err := store.MoveKanbanCard(ctx, ws.ID, b.ID, t1.ID, state.KanbanCardMove{
		BaseCardsRevision: curCR, Status: state.KanbanStatusDoing, BeforeCardID: &nonexistent,
	}); !errors.Is(err, state.ErrKanbanOrderConflict) {
		t.Fatalf("nonexistent anchor = %v, want ErrKanbanOrderConflict", err)
	}
	// Self anchor -> ErrKanbanOrderConflict.
	if _, err := store.MoveKanbanCard(ctx, ws.ID, b.ID, t1.ID, state.KanbanCardMove{
		BaseCardsRevision: curCR, Status: state.KanbanStatusTodo, BeforeCardID: kanbanPtr(t1.ID),
	}); !errors.Is(err, state.ErrKanbanOrderConflict) {
		t.Fatalf("self anchor = %v, want ErrKanbanOrderConflict", err)
	}
	// Deleted anchor -> ErrKanbanOrderConflict (d1 deleted then used as before anchor).
	if err := store.DeleteKanbanCard(ctx, ws.ID, b.ID, d1.ID, d1.Revision); err != nil {
		t.Fatalf("delete d1: %v", err)
	}
	_, boardAfterDel := boardCards(t, store, ws.ID, b.ID)
	curCR = boardAfterDel.CardsRevision
	if _, err := store.MoveKanbanCard(ctx, ws.ID, b.ID, t1.ID, state.KanbanCardMove{
		BaseCardsRevision: curCR, Status: state.KanbanStatusDoing, BeforeCardID: kanbanPtr(d1.ID),
	}); !errors.Is(err, state.ErrKanbanOrderConflict) {
		t.Fatalf("deleted anchor = %v, want ErrKanbanOrderConflict", err)
	}
	// Invalid target status -> ErrKanbanInvalidInput (no version bump).
	if _, err := store.MoveKanbanCard(ctx, ws.ID, b.ID, t1.ID, state.KanbanCardMove{
		BaseCardsRevision: curCR, Status: state.KanbanStatus("bad"),
	}); !errors.Is(err, state.ErrKanbanInvalidInput) {
		t.Fatalf("invalid move status = %v, want ErrKanbanInvalidInput", err)
	}

	// Pure no-op position move: t3 is currently immediately before nothing at end?
	// Move t1 (currently after [t3] in todo, since t3 then t1) to before t1's current next? Let's inspect.
	cards, board = boardCards(t, store, ws.ID, b.ID)
	curCR = board.CardsRevision
	var todoCards []state.KanbanCard
	for _, c := range cards {
		if c.Status == state.KanbanStatusTodo {
			todoCards = append(todoCards, c)
		}
	}
	// Move first todo card to BeforeCardID = second todo card -> identical position, no-op.
	beforeID := todoCards[1].ID
	noopMove, err := store.MoveKanbanCard(ctx, ws.ID, b.ID, todoCards[0].ID, state.KanbanCardMove{
		BaseCardsRevision: curCR, Status: state.KanbanStatusTodo, BeforeCardID: &beforeID,
	})
	if err != nil {
		t.Fatalf("no-op move: %v", err)
	}
	if noopMove.Card.Revision != todoCards[0].Revision || noopMove.CardsRevision != curCR || noopMove.Card.Position != todoCards[0].Position || noopMove.Card.UpdatedMs != todoCards[0].UpdatedMs {
		t.Fatalf("no-op move bumped versions: got %+v, want card rev %d cardsRev %d", noopMove.Card, todoCards[0].Revision, curCR)
	}
	// Last todo card moved to end (BeforeCardID=nil) is also a pure no-op.
	lastTodo := todoCards[len(todoCards)-1]
	noopEnd, err := store.MoveKanbanCard(ctx, ws.ID, b.ID, lastTodo.ID, state.KanbanCardMove{
		BaseCardsRevision: curCR, Status: state.KanbanStatusTodo, BeforeCardID: nil,
	})
	if err != nil || noopEnd.CardsRevision != curCR || noopEnd.Card.Revision != lastTodo.Revision {
		t.Fatalf("no-op end move bumped versions: %+v, %v", noopEnd, err)
	}
}

// Archived boards refuse all card writes with ErrKanbanBoardArchived while
// remaining readable and deletable.
func TestKanbanArchivedBoardRefusalsAndUnarchive(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openKanbanStore(t)
	ws := kanbanWorkspace(t, store)
	b := kanbanBoard(t, store, ws.ID, "active")
	c := kanbanCard(t, store, ws.ID, b.ID, state.KanbanStatusTodo, "c1").Card

	arch, err := store.UpdateKanbanBoard(ctx, ws.ID, b.ID, state.KanbanBoardUpdate{BaseRevision: 1, Archived: kanbanPtr(true)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateKanbanCard(ctx, ws.ID, b.ID, state.KanbanCardCreate{Status: state.KanbanStatusTodo, Title: "new"}); !errors.Is(err, state.ErrKanbanBoardArchived) {
		t.Fatalf("create card on archived board = %v, want ErrKanbanBoardArchived", err)
	}
	if _, err := store.UpdateKanbanCard(ctx, ws.ID, b.ID, c.ID, state.KanbanCardUpdate{BaseRevision: c.Revision, Title: kanbanPtr("edit")}); !errors.Is(err, state.ErrKanbanBoardArchived) {
		t.Fatalf("update card on archived board = %v, want ErrKanbanBoardArchived", err)
	}
	if _, err := store.UpdateKanbanCard(ctx, ws.ID, b.ID, c.ID, state.KanbanCardUpdate{BaseRevision: 999, Title: kanbanPtr("edit")}); !errors.Is(err, state.ErrKanbanBoardArchived) {
		t.Fatalf("update archived card with stale CAS = %v, want ErrKanbanBoardArchived (documented order)", err)
	}
	if _, err := store.MoveKanbanCard(ctx, ws.ID, b.ID, c.ID, state.KanbanCardMove{BaseCardsRevision: arch.CardsRevision, Status: state.KanbanStatusDone}); !errors.Is(err, state.ErrKanbanBoardArchived) {
		t.Fatalf("move card on archived board = %v, want ErrKanbanBoardArchived", err)
	}
	if err := store.DeleteKanbanCard(ctx, ws.ID, b.ID, c.ID, c.Revision); !errors.Is(err, state.ErrKanbanBoardArchived) {
		t.Fatalf("delete card on archived board = %v, want ErrKanbanBoardArchived", err)
	}
	// Archived board excluded from default list and default search, included with includeArchived=true.
	list, _, err := store.ListKanbanBoards(ctx, ws.ID, false, "", 0)
	if err != nil || len(list) != 0 {
		t.Fatalf("default list includes archived board: %v (%v)", list, err)
	}
	listAll, _, err := store.ListKanbanBoards(ctx, ws.ID, true, "", 0)
	if err != nil || len(listAll) != 1 {
		t.Fatalf("includeArchived list missing board: %v (%v)", listAll, err)
	}
	hitsExcl, _, err := store.SearchKanbanCards(ctx, ws.ID, "c1", false, "", 0)
	if err != nil || len(hitsExcl) != 0 {
		t.Fatalf("default search matched archived board card: %+v (%v)", hitsExcl, err)
	}
	hitsIncl, _, err := store.SearchKanbanCards(ctx, ws.ID, "c1", true, "", 0)
	if err != nil || len(hitsIncl) != 1 || hitsIncl[0].BoardArchivedAt == nil || hitsIncl[0].BoardName != b.Name {
		t.Fatalf("includeArchived search = %+v (%v), want 1 hit with board facts", hitsIncl, err)
	}

	// Unarchive restores mutability.
	if _, err := store.UpdateKanbanBoard(ctx, ws.ID, b.ID, state.KanbanBoardUpdate{BaseRevision: arch.Revision, Archived: kanbanPtr(false)}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateKanbanCard(ctx, ws.ID, b.ID, c.ID, state.KanbanCardUpdate{BaseRevision: c.Revision, Title: kanbanPtr("editable-again")}); err != nil {
		t.Fatalf("update after unarchive: %v", err)
	}
	// Hard delete of an archived board works.
	arch2, _, err := store.GetKanbanBoard(ctx, ws.ID, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateKanbanBoard(ctx, ws.ID, b.ID, state.KanbanBoardUpdate{BaseRevision: arch2.Revision, Archived: kanbanPtr(true)}); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteKanbanBoard(ctx, ws.ID, b.ID); err != nil {
		t.Fatalf("delete archived board: %v", err)
	}
}

// Two concurrent moves carrying the same baseCardsRevision: BEGIN IMMEDIATE
// serialization lets exactly one commit and rejects the other with order conflict.
func TestKanbanConcurrentMoveSameBaseCardsRevision(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openKanbanStore(t)
	ws := kanbanWorkspace(t, store)
	b := kanbanBoard(t, store, ws.ID, "board")
	c1 := kanbanCard(t, store, ws.ID, b.ID, state.KanbanStatusTodo, "c1").Card
	c2 := kanbanCard(t, store, ws.ID, b.ID, state.KanbanStatusTodo, "c2").Card
	anchor := kanbanCard(t, store, ws.ID, b.ID, state.KanbanStatusDoing, "anchor").Card

	_, board := boardCards(t, store, ws.ID, b.ID)
	baseCR := board.CardsRevision

	start := make(chan struct{})
	var wg sync.WaitGroup
	type moveRes struct {
		m   *state.KanbanCardMutation
		err error
	}
	res := make([]moveRes, 2)
	ids := []string{c1.ID, c2.ID}
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			m, err := store.MoveKanbanCard(ctx, ws.ID, b.ID, ids[i], state.KanbanCardMove{
				BaseCardsRevision: baseCR, Status: state.KanbanStatusDoing, BeforeCardID: kanbanPtr(anchor.ID),
			})
			res[i] = moveRes{m: m, err: err}
		}(i)
	}
	close(start)
	wg.Wait()

	succeeded, conflicted := 0, 0
	loser := -1
	for i, r := range res {
		if r.err == nil {
			succeeded++
		} else if errors.Is(r.err, state.ErrKanbanOrderConflict) {
			conflicted++
			loser = i
		} else {
			t.Fatalf("goroutine %d unexpected error: %v", i, r.err)
		}
	}
	if succeeded != 1 || conflicted != 1 || loser < 0 {
		t.Fatalf("concurrent results = succeeded %d conflicted %d, want 1/1", succeeded, conflicted)
	}

	// Refresh cardsRevision and retry loser -> succeeds deterministically.
	_, board2 := boardCards(t, store, ws.ID, b.ID)
	if board2.CardsRevision != baseCR+1 {
		t.Fatalf("cardsRevision after one move = %d, want %d", board2.CardsRevision, baseCR+1)
	}
	if _, err := store.MoveKanbanCard(ctx, ws.ID, b.ID, ids[loser], state.KanbanCardMove{
		BaseCardsRevision: board2.CardsRevision, Status: state.KanbanStatusDoing, BeforeCardID: kanbanPtr(anchor.ID),
	}); err != nil {
		t.Fatalf("retry after refresh failed: %v", err)
	}
	cards, finalBoard := boardCards(t, store, ws.ID, b.ID)
	var doingOrder []string
	for _, c := range cards {
		if c.Status == state.KanbanStatusDoing {
			doingOrder = append(doingOrder, c.ID)
		}
	}
	// Loser inserted before anchor last, so loser sits right before anchor at index 1.
	if len(doingOrder) != 3 || doingOrder[2] != anchor.ID || doingOrder[1] != ids[loser] {
		t.Fatalf("final doing order = %v, want [winner, loser(%s), anchor]", doingOrder, ids[loser])
	}
	if finalBoard.CardsRevision != baseCR+2 {
		t.Fatalf("final cardsRevision = %d, want %d", finalBoard.CardsRevision, baseCR+2)
	}
}

// A pure notes edit never bumps cards_revision, so an in-flight drag holding the
// pre-edit baseCardsRevision still succeeds after the notes edit commits.
func TestKanbanNotesEditDoesNotBumpCardsRevision(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openKanbanStore(t)
	ws := kanbanWorkspace(t, store)
	b := kanbanBoard(t, store, ws.ID, "board")
	c := kanbanCard(t, store, ws.ID, b.ID, state.KanbanStatusTodo, "task").Card

	_, board := boardCards(t, store, ws.ID, b.ID)
	preEditCardsRev := board.CardsRevision

	notesRes, err := store.UpdateKanbanCard(ctx, ws.ID, b.ID, c.ID, state.KanbanCardUpdate{BaseRevision: c.Revision, Notes: kanbanPtr("updated concurrently")})
	if err != nil || notesRes.CardsRevision != preEditCardsRev {
		t.Fatalf("notes edit cardsRevision = %d (%v), want %d", notesRes.CardsRevision, err, preEditCardsRev)
	}
	// Drag using pre-edit cardsRevision still succeeds and updates status.
	moved, err := store.MoveKanbanCard(ctx, ws.ID, b.ID, c.ID, state.KanbanCardMove{
		BaseCardsRevision: preEditCardsRev, Status: state.KanbanStatusDoing, BeforeCardID: nil,
	})
	if err != nil {
		t.Fatalf("move after concurrent notes edit conflicted: %v", err)
	}
	if moved.Card.Notes != "updated concurrently" || moved.Card.Status != state.KanbanStatusDoing || moved.CardsRevision != preEditCardsRev+1 {
		t.Fatalf("move result did not preserve notes edit: %+v", moved.Card)
	}
}

// Search: rank 0/1/2/3 global order, updated_ms DESC + id DESC tie-break,
// literal % and _ (never wildcards), includeArchived board facts, multi-page
// cursor pagination, and query/includeArchived-bound cursors.
func TestKanbanSearchRanksTieBreakWildcardsFiltersAndCursors(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openKanbanStore(t)
	ws := kanbanWorkspace(t, store)
	b1 := kanbanBoard(t, store, ws.ID, "Alpha Board")
	b2 := kanbanBoard(t, store, ws.ID, "Beta Board")
	bArch := kanbanBoard(t, store, ws.ID, "Archived Board")
	// Seed search fixtures with fixed updated_ms to pin deterministic ordering.
	type seed struct {
		board    *state.KanbanBoard
		title    string
		notes    string
		updatedM int64
	}
	seeds := []seed{
		{b2, "BUG", "also mentions bug", 1000},               // rank 0 (exact after lower)
		{b1, "bug", "exact lowercase", 2000},                 // rank 0, higher updated_ms -> before BUG
		{b1, "bug fix crash", "", 3000},                      // rank 1 (prefix)
		{b2, "fix bug now", "bug", 4000},                     // rank 2 (title substring, notes irrelevant to rank)
		{b1, "crash on startup", "stack has bug here", 5000}, // rank 3 (notes only)
		{b1, "bug", "duplicate tiebreaker", 6000},            // rank 0 with same updated_ms as next -> id DESC decides
		{b2, "bug", "tie partner", 6000},                     // rank 0 same updated_ms
		{bArch, "bug", "archived hit", 7000},                 // rank 0 but on archived board
		{b1, "100% literal", "progress 50% done", 8000},      // % literal target
		{b2, "a_b name", "under_score", 9000},                // _ literal target
		{b1, "100X literal", "unrelated percent", 10000},     // must NOT match % query
		{b1, "aXb name", "other note", 11000},                // must NOT match _ query
		{b1, "unrelated", "nothing here", 12000},             // never matches bug
	}
	cardsCreated := make([]state.KanbanCard, len(seeds))
	for i, s := range seeds {
		m := kanbanCard(t, store, ws.ID, s.board.ID, state.KanbanStatusTodo, s.title)
		// Update notes if non-empty via create? kanbanCard helper only sets title; patch notes when needed.
		if s.notes != "" {
			um, err := store.UpdateKanbanCard(ctx, ws.ID, s.board.ID, m.Card.ID, state.KanbanCardUpdate{BaseRevision: m.Card.Revision, Notes: kanbanPtr(s.notes)})
			if err != nil {
				t.Fatalf("set notes: %v", err)
			}
			m.Card = um.Card
		}
		cardsCreated[i] = m.Card
	}
	// Force exact updated_ms values in one transaction.
	tx, err := store.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i, s := range seeds {
		if _, err := tx.ExecContext(ctx, `UPDATE kanban_cards SET updated_ms = ? WHERE id = ?`, s.updatedM, cardsCreated[i].ID); err != nil {
			_ = tx.Rollback()
			t.Fatalf("set updated_ms: %v", err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	// Archive parent board only after its cards exist (archived boards are read-only for card creates).
	archAt, err := store.UpdateKanbanBoard(ctx, ws.ID, bArch.ID, state.KanbanBoardUpdate{BaseRevision: 1, Archived: kanbanPtr(true)})
	if err != nil {
		t.Fatal(err)
	}
	// Refresh cardsCreated with updated timestamps.
	_, cardsB1, _ := store.GetKanbanBoard(ctx, ws.ID, b1.ID)
	_, cardsB2, _ := store.GetKanbanBoard(ctx, ws.ID, b2.ID)
	_, cardsBA, _ := store.GetKanbanBoard(ctx, ws.ID, bArch.ID)
	byID := map[string]state.KanbanCard{}
	for _, list := range [][]state.KanbanCard{cardsB1, cardsB2, cardsBA} {
		for _, c := range list {
			byID[c.ID] = c
		}
	}
	for i := range cardsCreated {
		cardsCreated[i] = byID[cardsCreated[i].ID]
	}

	// Compute expected active order independently.
	// Rank 0 with includeArchived=false: seeds[1] (2000), and tie pair seeds[5] (6000, id bigger?) vs seeds[6] (6000):
	// higher updated_ms first, then higher id first. Sort expected explicitly:
	// collect all rank 0 active hits and sort by (updated_ms DESC, id DESC).
	rank0IDs := []string{cardsCreated[0].ID, cardsCreated[1].ID, cardsCreated[5].ID, cardsCreated[6].ID}
	// simple insertion sort by updated_ms desc, id desc
	for i := 1; i < len(rank0IDs); i++ {
		for j := i; j > 0; j-- {
			ci, cj := cardsCreatedIndex(cardsCreated, rank0IDs[j-1]), cardsCreatedIndex(cardsCreated, rank0IDs[j])
			if ci.UpdatedMs < cj.UpdatedMs || (ci.UpdatedMs == cj.UpdatedMs && ci.ID < cj.ID) {
				rank0IDs[j-1], rank0IDs[j] = rank0IDs[j], rank0IDs[j-1]
			} else {
				break
			}
		}
	}
	// Expected full active sequence:
	// rank 0: rank0IDs (3 items), rank 1: seeds[2], rank 2: seeds[3], rank 3: seeds[4]
	wantIDs := append([]string{}, rank0IDs...)
	wantIDs = append(wantIDs, cardsCreated[2].ID, cardsCreated[3].ID, cardsCreated[4].ID)

	hits, next, err := store.SearchKanbanCards(ctx, ws.ID, "  BUG  ", false, "", 100)
	if err != nil {
		t.Fatalf("SearchKanbanCards: %v", err)
	}
	if next != "" || hits == nil || len(hits) != len(wantIDs) {
		t.Fatalf("search hits = %d (next=%q, nil=%v), want %d", len(hits), next, hits == nil, len(wantIDs))
	}
	for i, h := range hits {
		if h.Card.ID != wantIDs[i] {
			t.Fatalf("hit %d id = %s, want %s (rank order wrong)", i, h.Card.ID, wantIDs[i])
		}
		wantBoardName := b1.Name
		if h.Card.ID == cardsCreated[0].ID || h.Card.ID == cardsCreated[3].ID || h.Card.ID == cardsCreated[6].ID {
			wantBoardName = b2.Name
		}
		if h.BoardName != wantBoardName || h.BoardArchivedAt != nil {
			t.Fatalf("hit %d board facts = (%q, %v), want (%q, nil)", i, h.BoardName, h.BoardArchivedAt, wantBoardName)
		}
	}
	// Specifically verify updated_ms tie-break pair order at rank 0:
	if cardsCreated[5].UpdatedMs != cardsCreated[6].UpdatedMs {
		t.Fatal("test setup expected equal updated_ms")
	}
	wantFirstID, wantSecondID := cardsCreated[5].ID, cardsCreated[6].ID
	if wantFirstID < wantSecondID {
		wantFirstID, wantSecondID = wantSecondID, wantFirstID
	}
	// They are updated_ms=6000 so they come before 2000 and after? 6000 > 2000 so they lead rank 0.
	if hits[0].Card.ID != wantFirstID || hits[1].Card.ID != wantSecondID {
		t.Fatalf("rank 0 tie-break = [%s, %s], want [%s, %s] (id DESC on equal updated_ms)", hits[0].Card.ID, hits[1].Card.ID, wantFirstID, wantSecondID)
	}

	// Pagination with small page size returns identical sequence with no dup/drop.
	var pagedIDs []string
	cursor := ""
	pages := 0
	for {
		pages++
		if pages > 20 {
			t.Fatal("search pagination did not terminate")
		}
		p, nextCur, err := store.SearchKanbanCards(ctx, ws.ID, "bug", false, cursor, 2)
		if err != nil {
			t.Fatalf("search page: %v", err)
		}
		if p == nil {
			t.Fatal("search page returned nil slice")
		}
		for _, h := range p {
			pagedIDs = append(pagedIDs, h.Card.ID)
		}
		if nextCur == "" {
			break
		}
		cursor = nextCur
	}
	if len(pagedIDs) != len(wantIDs) {
		t.Fatalf("paged hit count = %d, want %d", len(pagedIDs), len(wantIDs))
	}
	for i := range wantIDs {
		if pagedIDs[i] != wantIDs[i] {
			t.Fatalf("paged hit %d = %s, want %s", i, pagedIDs[i], wantIDs[i])
		}
	}

	// includeArchived=true adds archived board card and exposes BoardArchivedAt.
	hitsArch, _, err := store.SearchKanbanCards(ctx, ws.ID, "bug", true, "", 100)
	if err != nil || len(hitsArch) != len(wantIDs)+1 {
		t.Fatalf("includeArchived hits = %d (%v), want %d", len(hitsArch), err, len(wantIDs)+1)
	}
	foundArchHit := false
	for _, h := range hitsArch {
		if h.BoardArchivedAt != nil {
			if *h.BoardArchivedAt != *archAt.ArchivedAt || h.BoardName != bArch.Name {
				t.Fatalf("archived hit board facts = %+v", h)
			}
			foundArchHit = true
		}
	}
	if !foundArchHit {
		t.Fatal("includeArchived=true did not return archived board card")
	}

	// Cursor bound to (trimmed q, includeArchived): reusing with different q or filter -> ErrKanbanInvalidCursor.
	_, cur1, err := store.SearchKanbanCards(ctx, ws.ID, "bug", false, "", 1)
	if err != nil || cur1 == "" {
		t.Fatalf("expected non-empty search cursor, got %q (%v)", cur1, err)
	}
	if _, _, err := store.SearchKanbanCards(ctx, ws.ID, "bug fix", false, cur1, 1); !errors.Is(err, state.ErrKanbanInvalidCursor) {
		t.Fatalf("cursor reused with different q = %v, want ErrKanbanInvalidCursor", err)
	}
	if _, _, err := store.SearchKanbanCards(ctx, ws.ID, "bug", true, cur1, 1); !errors.Is(err, state.ErrKanbanInvalidCursor) {
		t.Fatalf("cursor reused with different includeArchived = %v, want ErrKanbanInvalidCursor", err)
	}
	for _, badCur := range []string{"@@bad@@", base64.RawURLEncoding.EncodeToString([]byte("{}")), base64.RawURLEncoding.EncodeToString([]byte(`{"r":0,"u":1,"i":"kdc_x","q":"wrong"}`))} {
		if _, _, err := store.SearchKanbanCards(ctx, ws.ID, "bug", false, badCur, 2); !errors.Is(err, state.ErrKanbanInvalidCursor) {
			t.Errorf("bad search cursor %q error = %v, want ErrKanbanInvalidCursor", badCur, err)
		}
	}

	// Literal % and _ must not act as SQL wildcards.
	pctHits, _, err := store.SearchKanbanCards(ctx, ws.ID, "%", false, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range pctHits {
		if h.Card.ID != cardsCreated[8].ID {
			t.Fatalf("%% query matched non-literal card %q (notes=%q)", h.Card.Title, h.Card.Notes)
		}
	}
	if len(pctHits) != 1 {
		t.Fatalf("%% query hit count = %d, want 1 (literal %% only)", len(pctHits))
	}
	undHits, _, err := store.SearchKanbanCards(ctx, ws.ID, "_", false, "", 50)
	if err != nil || len(undHits) != 1 || undHits[0].Card.ID != cardsCreated[9].ID {
		t.Fatalf("_ query hits = %+v (%v), want only literal underscore card", undHits, err)
	}
	// Substring 50% in notes matches with rank 3.
	pctNotesHits, _, err := store.SearchKanbanCards(ctx, ws.ID, "50%", false, "", 50)
	if err != nil || len(pctNotesHits) != 1 || pctNotesHits[0].Card.ID != cardsCreated[8].ID {
		t.Fatalf("notes literal 50%% search = %+v (%v), want 1 notes hit", pctNotesHits, err)
	}

	// No-match returns non-nil empty slice; empty query invalid.
	emptyHits, emptyNext, err := store.SearchKanbanCards(ctx, ws.ID, "no-such-substring-xyz", false, "", 10)
	if err != nil || emptyHits == nil || len(emptyHits) != 0 || emptyNext != "" {
		t.Fatalf("empty search result = %#v, %q, %v; want non-nil empty", emptyHits, emptyNext, err)
	}
	for _, badQ := range []string{"", "   \t", strings.Repeat("q", 201)} {
		if _, _, err := store.SearchKanbanCards(ctx, ws.ID, badQ, false, "", 10); !errors.Is(err, state.ErrKanbanInvalidInput) {
			t.Errorf("search q len %d = %v, want ErrKanbanInvalidInput", len(badQ), err)
		}
	}

	// Cross-workspace search isolation: ws2 cards never appear in ws1 search.
	ws2 := kanbanWorkspace(t, store)
	bw2 := kanbanBoard(t, store, ws2.ID, "other-ws-board")
	kanbanCard(t, store, ws2.ID, bw2.ID, state.KanbanStatusTodo, "bug from another workspace")
	isoHits, _, err := store.SearchKanbanCards(ctx, ws.ID, "bug", true, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range isoHits {
		if strings.Contains(h.Card.Title, "another workspace") {
			t.Fatalf("cross-workspace card leaked into search: %+v", h)
		}
	}
}

func cardsCreatedIndex(cards []state.KanbanCard, id string) state.KanbanCard {
	for _, c := range cards {
		if c.ID == id {
			return c
		}
	}
	return state.KanbanCard{}
}

// Public create + random moves produce unique, BINARY-ordered positions that
// match GetKanbanBoard's (status, position, id) ordering.
func TestKanbanPublicMovesProduceUniqueOrderedPositions(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openKanbanStore(t)
	ws := kanbanWorkspace(t, store)
	b := kanbanBoard(t, store, ws.ID, "board")

	created := make([]state.KanbanCard, 0, 40)
	for i := 0; i < 40; i++ {
		m := kanbanCard(t, store, ws.ID, b.ID, state.KanbanStatusTodo, fmt.Sprintf("card-%02d", i))
		created = append(created, m.Card)
	}
	_, board := boardCards(t, store, ws.ID, b.ID)
	cr := board.CardsRevision
	rng := rand.New(rand.NewSource(7))
	statuses := []state.KanbanStatus{state.KanbanStatusTodo, state.KanbanStatusDoing, state.KanbanStatusDone}
	for step := 0; step < 200; step++ {
		target := statuses[rng.Intn(len(statuses))]
		cards, _ := boardCards(t, store, ws.ID, b.ID)
		// Candidate anchors currently in target column.
		var anchors []string
		pick := created[rng.Intn(len(created))].ID
		for _, c := range cards {
			if c.Status == target && c.ID != pick {
				anchors = append(anchors, c.ID)
			}
		}
		var before *string
		if len(anchors) > 0 && rng.Intn(3) != 0 {
			before = kanbanPtr(anchors[rng.Intn(len(anchors))])
		}
		m, err := store.MoveKanbanCard(ctx, ws.ID, b.ID, pick, state.KanbanCardMove{
			BaseCardsRevision: cr, Status: target, BeforeCardID: before,
		})
		if err != nil {
			t.Fatalf("step %d move: %v", step, err)
		}
		cr = m.CardsRevision
	}
	cards, finalB := boardCards(t, store, ws.ID, b.ID)
	if finalB.CardsRevision != cr {
		t.Fatalf("cardsRevision drifted: %d vs %d", finalB.CardsRevision, cr)
	}
	seenPos := map[string]bool{}
	for i := 1; i < len(cards); i++ {
		if cards[i-1].Status == cards[i].Status && cards[i-1].Position >= cards[i].Position {
			t.Fatalf("adjacent positions out of order at %d: %q >= %q", i, cards[i-1].Position, cards[i].Position)
		}
	}
	// Positions are fractional within each column; uniqueness holds per (status, position).
	for _, c := range cards {
		key := string(c.Status) + "\x00" + c.Position
		if seenPos[key] {
			t.Fatalf("duplicate position %q within column %s", c.Position, c.Status)
		}
		seenPos[key] = true
	}

	// Verify raw SQL ORDER BY position COLLATE BINARY on a single status column
	// agrees with GetKanbanBoard's relative order for that status.
	rows, err := store.DB.Query(`SELECT id FROM kanban_cards WHERE board_id = ? AND status = ? ORDER BY position COLLATE BINARY ASC, id ASC`, b.ID, string(state.KanbanStatusTodo))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var rawIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		rawIDs = append(rawIDs, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	var detailIDs []string
	for _, c := range cards {
		if c.Status == state.KanbanStatusTodo {
			detailIDs = append(detailIDs, c.ID)
		}
	}
	if len(rawIDs) != len(detailIDs) {
		t.Fatalf("raw SQL count %d != detail count %d", len(rawIDs), len(detailIDs))
	}
	for i := range rawIDs {
		if rawIDs[i] != detailIDs[i] {
			t.Fatalf("raw SQL order differs from GetKanbanBoard at %d", i)
		}
	}
}
