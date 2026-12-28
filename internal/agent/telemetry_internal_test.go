package agent

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/telemetry"
)

// Deterministic clock test for the single-actor phase stack (no sleeps):
// nested contextBuild -> compaction returns to contextBuild, sibling buckets
// never overlap, and integer ms rounding residual lands in unaccountedMs so the
// seven buckets always sum exactly to total_ms with every bucket >= 0.
func TestExecTracePhaseStackConservesDurationsWithNestedCompaction(t *testing.T) {
	t.Parallel()

	var rootRecord telemetry.SpanRecord
	rec := telemetry.New(telemetry.Options{
		SpanHandler: func(s telemetry.SpanRecord) {
			if s.Name == spanInvokeAgent {
				rootRecord = s
			}
		},
	})
	defer func() { _ = rec.Shutdown(context.Background()) }()

	tr := newExecTrace(rec, "ses_phase_test")
	if tr == nil {
		t.Fatal("newExecTrace returned nil for non-nil recorder")
	}
	tr.setExecutionID("exec_phase_test")
	base := tr.start

	tr.pushPhaseAt(phaseQueue, base)
	tr.popPhaseAt(phaseQueue, base.Add(30*time.Millisecond))

	tr.pushPhaseAt(phaseContextBuild, base.Add(30*time.Millisecond))
	tr.pushPhaseAt(phaseCompaction, base.Add(40*time.Millisecond))
	tr.popPhaseAt(phaseCompaction, base.Add(100*time.Millisecond))
	tr.popPhaseAt(phaseContextBuild, base.Add(130*time.Millisecond))

	tr.pushPhaseAt(phaseModel, base.Add(130*time.Millisecond))
	tr.popPhaseAt(phaseModel, base.Add(230*time.Millisecond))

	tr.pushPhaseAt(phaseRetryBackoff, base.Add(230*time.Millisecond))
	tr.popPhaseAt(phaseRetryBackoff, base.Add(250*time.Millisecond))

	tr.pushPhaseAt(phaseTool, base.Add(250*time.Millisecond))
	tr.popPhaseAt(phaseTool, base.Add(300*time.Millisecond))

	// Mismatched pop for an inactive phase must be a safe no-op.
	tr.popPhaseAt(phaseModel, base.Add(301*time.Millisecond))

	tr.noteTerminal("succeeded", "")
	tr.closeAt(base.Add(350 * time.Millisecond)) // deterministic end: 50ms unaccounted
	tr.close()                                   // idempotent

	wantExact := map[string]int64{
		"artemis.queue_ms":         30,
		"artemis.context_build_ms": 40,
		"artemis.compaction_ms":    60,
		"artemis.model_ms":         100,
		"artemis.retry_backoff_ms": 20,
		"artemis.tool_ms":          50,
	}
	totalMs, err := strconv.ParseInt(rootRecord.Attrs["artemis.total_ms"], 10, 64)
	if err != nil {
		t.Fatalf("total_ms attr missing/unparseable: %v (attrs=%v)", err, rootRecord.Attrs)
	}
	var sum int64
	for key, want := range wantExact {
		got, err := strconv.ParseInt(rootRecord.Attrs[key], 10, 64)
		if err != nil {
			t.Fatalf("%s missing: %v", key, err)
		}
		if got != want {
			t.Errorf("%s = %d, want exact %d", key, got, want)
		}
		sum += got
	}
	unaccounted, err := strconv.ParseInt(rootRecord.Attrs["artemis.unaccounted_ms"], 10, 64)
	if err != nil {
		t.Fatalf("unaccounted_ms missing: %v", err)
	}
	if unaccounted < 0 {
		t.Errorf("unaccounted_ms = %d, want >= 0", unaccounted)
	}
	sum += unaccounted
	if sum != totalMs || totalMs < 300 {
		t.Errorf("bucket sum = %d vs total_ms = %d (want equal and >= 300)", sum, totalMs)
	}
	if rootRecord.Outcome != "succeeded" || rootRecord.ExecutionID != "exec_phase_test" {
		t.Errorf("root outcome/executionID = %q/%q", rootRecord.Outcome, rootRecord.ExecutionID)
	}

	// Nil execTrace methods must all be safe no-ops.
	var nilTrace *execTrace
	nilTrace.pushPhase(phaseModel)
	nilTrace.popPhase(phaseModel)
	nilTrace.beginInbox(context.Background())
	nilTrace.endInbox("succeeded")
	nilTrace.noteTerminal("failed", "x")
	nilTrace.noteInterrupt("user")
	nilTrace.close()
	nilTrace.addContextLoad()
}

// When active-span capacity sheds inbox.wait's span, phaseQueue push must
// still be popped on endInbox (phase bookkeeping cannot depend on span handle).
func TestInboxPhasePoppedWhenSpanShedByCapacity(t *testing.T) {
	t.Parallel()

	rec := telemetry.New(telemetry.Options{MaxActiveSpans: 1, SpanHandler: func(telemetry.SpanRecord) {}})
	defer func() { _ = rec.Shutdown(context.Background()) }()
	tr := newExecTrace(rec, "ses_cap_inbox") // occupies the single active slot
	if tr == nil {
		t.Fatal("newExecTrace nil")
	}
	tr.beginInbox(tr.context(context.Background()))
	if tr.inboxSpan != nil {
		t.Fatal("expected inbox span to be shed by MaxActiveSpans=1 (root occupies slot)")
	}
	tr.endInbox("succeeded")
	if tr.phaseLen != 1 || tr.phases[0] != phaseUnaccounted {
		t.Fatalf("phase stack after endInbox = len %d phases %v, want only bottom phaseUnaccounted", tr.phaseLen, tr.phases[:tr.phaseLen])
	}
	tr.closeAt(tr.start.Add(50 * time.Millisecond))
}

// When root span itself is shed by capacity, turn duration metric is still
// recorded directly (and not double-counted when root span is present).
func TestTurnDurationMetricRecordedWhenRootSpanShed(t *testing.T) {
	t.Parallel()

	rec := telemetry.New(telemetry.Options{MaxActiveSpans: 1, EnableMetrics: true, SpanHandler: func(telemetry.SpanRecord) {}})
	defer func() { _ = rec.Shutdown(context.Background()) }()
	_, occupier := rec.StartRoot(context.Background(), "model.attempt")
	defer occupier.End("succeeded")

	tr := newExecTrace(rec, "ses_cap_root")
	if tr.root != nil {
		t.Fatal("expected root span to be shed when 1 slot already occupied")
	}
	tr.setExecutionID("exec_cap_root")
	tr.closeAt(tr.start.Add(30 * time.Millisecond))

	snap := rec.SnapshotMetrics()
	if !strings.Contains(snap, `artemis_agent_turn_duration_seconds_count{outcome="failed"} 1`) {
		t.Errorf("expected turn duration count 1 (outcome failed default when no terminal noted) even with root span shed:\n%s", snap)
	}
}
