package state

import (
	"context"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/protocol"
)

func openScheduleEligStore(t *testing.T) (*Store, string) {
	t.Helper()
	ctx := context.Background()
	s, err := Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ws, err := s.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	return s, ws.ID
}

func assertScheduleEligMatchesLegacy(t *testing.T, ctx context.Context, s *Store, sessionID string) ScheduleEligibility {
	t.Helper()
	elig, err := s.ReadScheduleEligibility(ctx, sessionID)
	if err != nil {
		t.Fatalf("ReadScheduleEligibility(%s): %v", sessionID, err)
	}
	if gotMove := s.HasSessionMoveControl(ctx, sessionID); gotMove != elig.MoveControl {
		t.Errorf("MoveControl = %v, legacy HasSessionMoveControl = %v", elig.MoveControl, gotMove)
	}
	if gotComp := s.HasPendingSessionCompactionControl(ctx, sessionID); gotComp != elig.CompactionControl {
		t.Errorf("CompactionControl = %v, legacy HasPendingSessionCompactionControl = %v", elig.CompactionControl, gotComp)
	}
	if gotPaused := s.InboxPaused(ctx, sessionID); gotPaused != elig.InboxPaused {
		t.Errorf("InboxPaused = %v, legacy InboxPaused = %v", elig.InboxPaused, gotPaused)
	}
	items, err := s.ListPendingItems(ctx, sessionID)
	if err != nil {
		t.Fatalf("ListPendingItems(%s): %v", sessionID, err)
	}
	wantIDs := make([]string, len(items))
	for i, it := range items {
		wantIDs[i] = it.ID
	}
	if len(elig.PendingItemIDs) != len(wantIDs) {
		t.Fatalf("PendingItemIDs len = %d (%v), want %d (%v)", len(elig.PendingItemIDs), elig.PendingItemIDs, len(wantIDs), wantIDs)
	}
	for i := range wantIDs {
		if elig.PendingItemIDs[i] != wantIDs[i] {
			t.Fatalf("PendingItemIDs order mismatch at %d: got %v want %v", i, elig.PendingItemIDs, wantIDs)
		}
	}
	return elig
}

func admitScheduleEligPrompt(t *testing.T, ctx context.Context, s *Store, sessionID, text string, delivery protocol.InboxDelivery) string {
	t.Helper()
	_, item, err := s.AdmitPrompt(ctx, sessionID,
		Prompt{Text: text, Delivery: delivery}, DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt(%s, %s): %v", sessionID, text, err)
	}
	return item.ID
}

func TestReadScheduleEligibilityMatchesLegacyQueries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("empty and missing sessions", func(t *testing.T) {
		s, wsID := openScheduleEligStore(t)
		sess, err := s.CreateSession(ctx, wsID, "empty")
		if err != nil {
			t.Fatal(err)
		}
		elig := assertScheduleEligMatchesLegacy(t, ctx, s, sess.ID)
		if elig.MoveControl || elig.CompactionControl || elig.InboxPaused || len(elig.PendingItemIDs) != 0 {
			t.Fatalf("fresh session snapshot non-zero: %+v", elig)
		}
		missing := assertScheduleEligMatchesLegacy(t, ctx, s, "ses_nonexistent_schedule_test")
		if missing.MoveControl || missing.CompactionControl || missing.InboxPaused || len(missing.PendingItemIDs) != 0 {
			t.Fatalf("missing session snapshot non-zero: %+v", missing)
		}
	})

	t.Run("queue order across reordered queue and steer items", func(t *testing.T) {
		s, wsID := openScheduleEligStore(t)
		sess, err := s.CreateSession(ctx, wsID, "ordered")
		if err != nil {
			t.Fatal(err)
		}
		id1 := admitScheduleEligPrompt(t, ctx, s, sess.ID, "one", protocol.InboxDeliveryQueue)
		id2 := admitScheduleEligPrompt(t, ctx, s, sess.ID, "two-steer", protocol.InboxDeliverySteer)
		id3 := admitScheduleEligPrompt(t, ctx, s, sess.ID, "three", protocol.InboxDeliveryQueue)
		wantOrder := []string{id3, id1, id2}
		if err := s.ReorderInbox(ctx, sess.ID, wantOrder); err != nil {
			t.Fatalf("ReorderInbox: %v", err)
		}
		elig := assertScheduleEligMatchesLegacy(t, ctx, s, sess.ID)
		for i, want := range wantOrder {
			if elig.PendingItemIDs[i] != want {
				t.Fatalf("explicit order mismatch at %d: got %s want %s (all=%v)", i, elig.PendingItemIDs[i], want, elig.PendingItemIDs)
			}
		}
	})

	t.Run("paused inbox with move and compaction controls independently", func(t *testing.T) {
		for _, mode := range []string{"pause-only", "move-only", "compact-only", "all-three"} {
			s, wsID := openScheduleEligStore(t)
			sess, err := s.CreateSession(ctx, wsID, "modes")
			if err != nil {
				t.Fatal(err)
			}
			itemID := admitScheduleEligPrompt(t, ctx, s, sess.ID, "pending", protocol.InboxDeliveryQueue)
			if mode == "pause-only" || mode == "all-three" {
				if err := s.PauseInbox(ctx, sess.ID, protocol.InboxPauseStopped); err != nil {
					t.Fatalf("PauseInbox: %v", err)
				}
			}
			if mode == "move-only" || mode == "all-three" {
				if _, err := s.PutSessionMoveControl(ctx, sess.ID, t.TempDir(), ""); err != nil {
					t.Fatalf("PutSessionMoveControl: %v", err)
				}
			}
			if mode == "compact-only" || mode == "all-three" {
				if _, err := s.EnqueueSessionCompactionControl(ctx, sess.ID, ""); err != nil {
					t.Fatalf("EnqueueSessionCompactionControl: %v", err)
				}
			}
			elig := assertScheduleEligMatchesLegacy(t, ctx, s, sess.ID)
			wantMove := mode == "move-only" || mode == "all-three"
			wantCompact := mode == "compact-only" || mode == "all-three"
			wantPaused := mode == "pause-only" || mode == "all-three"
			if elig.MoveControl != wantMove || elig.CompactionControl != wantCompact ||
				elig.InboxPaused != wantPaused || len(elig.PendingItemIDs) != 1 || elig.PendingItemIDs[0] != itemID {
				t.Fatalf("mode %s snapshot = %+v, want move=%v compact=%v paused=%v one item", mode, elig, wantMove, wantCompact, wantPaused)
			}
		}
	})

	t.Run("consumed item excluded but non-pending row exists", func(t *testing.T) {
		s, wsID := openScheduleEligStore(t)
		sess, err := s.CreateSession(ctx, wsID, "consumed")
		if err != nil {
			t.Fatal(err)
		}
		consumedID := admitScheduleEligPrompt(t, ctx, s, sess.ID, "will consume", protocol.InboxDeliveryQueue)
		pendingID := admitScheduleEligPrompt(t, ctx, s, sess.ID, "keep pending", protocol.InboxDeliveryQueue)
		err = s.write(ctx, func(wctx context.Context, w *writeTx) error {
			_, err := w.tx.ExecContext(wctx, `UPDATE inbox_items SET state = 'consumed' WHERE id = ?`, consumedID)
			return err
		})
		if err != nil {
			t.Fatalf("mark consumed: %v", err)
		}
		var totalRows int
		if err := s.Read.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM inbox_items WHERE session_id = ?`, sess.ID).Scan(&totalRows); err != nil {
			t.Fatal(err)
		}
		if totalRows != 2 {
			t.Fatalf("fixture non-vacuity: inbox_items rows = %d, want 2", totalRows)
		}
		elig := assertScheduleEligMatchesLegacy(t, ctx, s, sess.ID)
		if len(elig.PendingItemIDs) != 1 || elig.PendingItemIDs[0] != pendingID {
			t.Fatalf("PendingItemIDs = %v, want only %s", elig.PendingItemIDs, pendingID)
		}
	})

	t.Run("SchemaVersion gates 34 and 35 match legacy guards", func(t *testing.T) {
		// Sequential inside parent (no t.Parallel on subtests): mutates only its
		// own store's SchemaVersion field with no background readers.
		s, wsID := openScheduleEligStore(t)
		sess, err := s.CreateSession(ctx, wsID, "gated")
		if err != nil {
			t.Fatal(err)
		}
		itemID := admitScheduleEligPrompt(t, ctx, s, sess.ID, "pending", protocol.InboxDeliveryQueue)
		if _, err := s.PutSessionMoveControl(ctx, sess.ID, t.TempDir(), ""); err != nil {
			t.Fatal(err)
		}
		if _, err := s.EnqueueSessionCompactionControl(ctx, sess.ID, ""); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			version      int64
			wantMove     bool
			wantCompact  bool
			wantArgCount int
		}{
			{version: 34, wantMove: false, wantCompact: false, wantArgCount: 2},
			{version: 35, wantMove: true, wantCompact: false, wantArgCount: 3},
			{version: s.SchemaVersion, wantMove: true, wantCompact: true, wantArgCount: 4},
		} {
			s.SchemaVersion = tc.version
			elig := assertScheduleEligMatchesLegacy(t, ctx, s, sess.ID)
			_, nArgs := buildScheduleEligibilityQuery(tc.version)
			if nArgs != tc.wantArgCount {
				t.Fatalf("schema %d nArgs = %d, want %d", tc.version, nArgs, tc.wantArgCount)
			}
			if elig.MoveControl != tc.wantMove || elig.CompactionControl != tc.wantCompact ||
				len(elig.PendingItemIDs) != 1 || elig.PendingItemIDs[0] != itemID {
				t.Fatalf("schema %d snapshot = %+v, want move=%v compact=%v one item",
					tc.version, elig, tc.wantMove, tc.wantCompact)
			}
		}
	})
}

func TestScheduleEligibilityQueryPlanUsesIndexesAndMarker(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	if ScheduleProbeSQLComment != "/*schedule-elig*/" {
		t.Fatalf("ScheduleProbeSQLComment = %q, expected /*schedule-elig*/ marker shared with benchmark tap", ScheduleProbeSQLComment)
	}

	s, wsID := openScheduleEligStore(t)
	sess, err := s.CreateSession(ctx, wsID, "plan")
	if err != nil {
		t.Fatal(err)
	}
	query, nArgs := buildScheduleEligibilityQuery(s.SchemaVersion)
	if !strings.HasPrefix(query, ScheduleProbeSQLComment+" ") {
		t.Fatalf("query missing marker prefix: %s", query[:min(80, len(query))])
	}
	if strings.Count(query, "UNION ALL") != nArgs-1 {
		t.Fatalf("UNION ALL count = %d, want nArgs-1 = %d", strings.Count(query, "UNION ALL"), nArgs-1)
	}

	args := make([]any, nArgs)
	for i := range args {
		args[i] = sess.ID
	}
	rows, err := s.Read.QueryContext(ctx, "EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN: %v", err)
	}
	defer func() { _ = rows.Close() }()

	var details []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatalf("scan plan row: %v", err)
		}
		details = append(details, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(details) < 4 {
		t.Fatalf("EXPLAIN QUERY PLAN returned %d rows, want >= 4: %v", len(details), details)
	}
	for _, table := range []string{
		"session_move_controls", "session_compaction_controls", "sessions", "inbox_items",
	} {
		searched := false
		for _, d := range details {
			if strings.Contains(d, "SCAN "+table) {
				t.Fatalf("table %s full-scanned in plan (%q); all details: %v", table, d, details)
			}
			if strings.Contains(d, "SEARCH "+table) {
				searched = true
			}
		}
		if !searched {
			t.Fatalf("table %s not index-searched in plan details: %v", table, details)
		}
	}
}
