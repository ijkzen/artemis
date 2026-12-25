package state_test

import (
	"context"
	"sync"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// TestCompactionControlSnapshotNeverMixesCommitSnapshots protects the single
// read-transaction contract: while writer transactions atomically move a
// control and its compaction row from pending/running to failed, every
// CompactionControlSnapshot read must observe rows from one commit. A reader
// mixing two autocommit queries can observe control=failed paired with a
// missing compaction row (the read skew behind false compaction.inconsistent).
func TestCompactionControlSnapshotNeverMixesCommitSnapshots(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ws, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, ws.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	const cycles = 60
	controls := make([]string, 0, cycles)
	// Enqueue one control at a time (pending controls coalesce by session).
	var mu sync.Mutex
	errCh := make(chan error, 1)
	fail := func(err error) {
		select {
		case errCh <- err:
		default:
		}
	}

	doneWriting := make(chan struct{})
	var wg sync.WaitGroup
	// Readers hammer snapshots for currently visible control IDs.
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-doneWriting:
					return
				default:
				}
				mu.Lock()
				ids := append([]string(nil), controls...)
				mu.Unlock()
				for _, id := range ids {
					record, ctrl, readErr := store.CompactionControlSnapshot(ctx, id)
					if readErr != nil {
						fail(readErr)
						return
					}
					if ctrl == nil {
						continue
					}
					switch ctrl.State {
					case "failed":
						if record == nil || record.Status != protocol.CompactionStatusFailed {
							fail(&skewError{"control failed without matching failed compaction row", id, ctrl.State, recordStatus(record)})
							return
						}
					case "completed":
						if record == nil || record.Status != protocol.CompactionStatusCompleted {
							fail(&skewError{"control completed without matching completed compaction row", id, ctrl.State, recordStatus(record)})
							return
						}
					}
				}
			}
		}()
	}

	for i := 0; i < cycles; i++ {
		ctrl, err := store.EnqueueSessionCompactionControl(ctx, session.ID, "")
		if err != nil {
			t.Fatalf("Enqueue: %v", err)
		}
		mu.Lock()
		controls = append(controls, ctrl.ID)
		mu.Unlock()
		if _, err := store.BeginCompaction(ctx, session.ID, state.CompactionBeginInput{
			ID: ctrl.ID, Agent: "compaction", Trigger: protocol.CompactionTriggerManual, InputID: ctrl.ID,
		}); err != nil {
			t.Fatalf("BeginCompaction: %v", err)
		}
		if _, err := store.FailCompaction(ctx, session.ID, ctrl.ID, state.CompactionFailInput{
			Trigger: protocol.CompactionTriggerManual, InputID: ctrl.ID,
			ErrorCode: "compaction.failed", ErrorMessage: "template mismatch",
		}); err != nil {
			t.Fatalf("FailCompaction: %v", err)
		}
	}
	close(doneWriting)
	wg.Wait()
	select {
	case err := <-errCh:
		t.Fatalf("snapshot invariant violated: %v", err)
	default:
	}
}

func recordStatus(r *state.Compaction) string {
	if r == nil {
		return "<nil>"
	}
	return string(r.Status)
}

type skewError struct {
	msg, id, ctrlState, recState string
}

func (e *skewError) Error() string {
	return e.msg + ": id=" + e.id + " ctrl=" + e.ctrlState + " record=" + e.recState
}
