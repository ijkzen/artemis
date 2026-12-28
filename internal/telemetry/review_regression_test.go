package telemetry_test

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/telemetry"
)

// Concurrent StartSpan and Shutdown must never mutate an Attrs map after it
// was handed to SpanHandler: initial attrs are applied before publication to
// the active table, so Shutdown's abandoned End cannot race applyAttrs.
func TestConcurrentStartSpanDuringShutdownNeverMutatesEmittedAttrs(t *testing.T) {
	t.Parallel()

	for round := 0; round < 30; round++ {
		var mu sync.Mutex
		var got []telemetry.SpanRecord
		var want []map[string]string
		rec := telemetry.New(telemetry.Options{
			QueueCapacity: 256,
			SpanHandler: func(r telemetry.SpanRecord) {
				mu.Lock()
				defer mu.Unlock()
				got = append(got, r)
				want = append(want, maps.Clone(r.Attrs))
			},
		})

		start := make(chan struct{})
		var wg sync.WaitGroup
		for g := 0; g < 8; g++ {
			wg.Add(1)
			go func(g int) {
				defer wg.Done()
				<-start
				for i := 0; i < 80; i++ {
					_, s := rec.StartSpan(context.Background(), "model.attempt",
						telemetry.Str("artemis.model_role", "primary"),
						telemetry.Str("artemis.cause", "initial"),
						telemetry.Int("artemis.step", int64(g*100+i)),
					)
					if s != nil && i%2 == 0 {
						s.End("succeeded")
					}
					// Odd spans intentionally left open so concurrent Shutdown
					// closes them as abandoned mid-start.
				}
			}(g)
		}
		close(start)
		shCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = rec.Shutdown(shCtx)
		cancel()
		wg.Wait()

		mu.Lock()
		for i := range got {
			if !reflect.DeepEqual(got[i].Attrs, want[i]) {
				mu.Unlock()
				t.Fatalf("round %d span %s Attrs mutated after delivery: got %v, want %v", round, got[i].SpanID, got[i].Attrs, want[i])
			}
		}
		mu.Unlock()
	}
}

// Flush(context.Background()) racing Shutdown must never block forever on an
// orphaned barrier left behind after the worker exits. Uses non-expiring
// context.Background() so any orphaned barrier would hang the test timeout.
func TestFlushRacingShutdownWithBackgroundContextNeverHangs(t *testing.T) {
	t.Parallel()

	for round := 0; round < 80; round++ {
		exporter := telemetry.SpanExporterFunc(func(ctx context.Context, _ []telemetry.SpanRecord) error {
			// Hold worker briefly per batch so Shutdown's stopCh races queue items.
			timer := time.NewTimer(200 * time.Microsecond)
			defer timer.Stop()
			select {
			case <-timer.C:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		rec := telemetry.New(telemetry.Options{
			Exporter:      exporter,
			QueueCapacity: 4,
			BatchSize:     1,
			BatchInterval: time.Microsecond,
		})
		// Pre-fill a couple of spans so worker is inside ExportSpans during race.
		for i := 0; i < 3; i++ {
			_, s := rec.StartRoot(context.Background(), "event.append")
			s.End("succeeded")
		}

		done := make(chan struct{})
		go func() {
			defer close(done)
			var fwg sync.WaitGroup
			for f := 0; f < 6; f++ {
				fwg.Add(1)
				go func() {
					defer fwg.Done()
					_ = rec.Flush(context.Background()) // non-expiring caller context
				}()
			}
			shCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = rec.Shutdown(shCtx)
			cancel()
			fwg.Wait()
		}()

		select {
		case <-done:
		case <-time.After(4 * time.Second):
			t.Fatalf("round %d: Flush(context.Background()) hung past 4s during concurrent Shutdown", round)
		}
	}
}

type closeBehaviorExporter struct {
	panicOnClose bool
	errOnClose   error
}

func (*closeBehaviorExporter) ExportSpans(context.Context, []telemetry.SpanRecord) error { return nil }

func (e *closeBehaviorExporter) Close() error {
	if e.panicOnClose {
		panic("close panic")
	}
	return e.errOnClose
}

// Both panic in Exporter.Close and error from Exporter.Close surface from
// Shutdown AND increment export.errors exactly once (not zero, not double).
func TestExporterClosePanicAndErrorCountedOnceInSelfMetrics(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		exp  *closeBehaviorExporter
	}{
		{"close-panic", &closeBehaviorExporter{panicOnClose: true}},
		{"close-error", &closeBehaviorExporter{errOnClose: errors.New("close io failure")}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := telemetry.New(telemetry.Options{Exporter: tc.exp, BatchInterval: time.Millisecond})
			_, s := rec.StartRoot(context.Background(), "event.append")
			s.End("succeeded")
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			err := rec.Shutdown(ctx)
			if err == nil {
				t.Fatal("Shutdown returned nil error despite failing exporter Close")
			}
			snap := rec.SnapshotMetrics()
			if !strings.Contains(snap, "artemis_telemetry_export_errors_total 1") {
				t.Errorf("expected exactly 1 export.errors after Close failure:\n%s", snap)
			}
		})
	}
}
