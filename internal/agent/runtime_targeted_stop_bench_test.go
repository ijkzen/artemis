package agent

import (
	"context"
	"math"
	"sort"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// BenchmarkRuntimeTargetedStop measures P2-3 stop latency contracts:
//   - stop/legacy: legacy session-wide Interrupt per fresh running execution.
//   - stop/targeted-match: InterruptExpected with matching exec ID per fresh
//     running execution (same fixture/preparation pattern outside timer).
//   - mismatch/noop: 1000+-style stale targeted Stop on ONE held successor B,
//     run repeatedly inside one timed window; hard non-vacuity asserts zero
//     applied and zero SQL queries issued during the timed window and B never
//     cancelled.
type tsStopFixture struct {
	store   *state.Store
	ws      *state.Workspace
	rt      *Runtime
	model   *holModel
	tap     *benchSQLTap
	session *state.Session // used only by mismatch cell
}

func buildTSStopFixture(tb testing.TB) *tsStopFixture {
	tb.Helper()
	tap := &benchSQLTap{}
	store, ws, s := openIntBenchStore(tb, tb.TempDir(), tap)
	tb.Cleanup(func() { _ = store.Close() })
	model := newHolModel()
	rt := holStartRuntime(tb, store, Options{Provider: model.provider()})
	return &tsStopFixture{store: store, ws: ws, rt: rt, model: model, tap: tap, session: s}
}

type tsStopIter struct {
	fx     *tsStopFixture
	s      *state.Session
	hold   *holHoldState
	sub    *state.Subscription
	execID string
}

type tsStopTimes struct {
	ackMS        float64
	ackToTermMS  float64
	callToTermMS float64
	applied      bool
}

func prepTSStopIter(tb testing.TB, fx *tsStopFixture) *tsStopIter {
	tb.Helper()
	ctx := context.Background()
	s, err := fx.store.CreateSession(ctx, fx.ws.ID, "targeted stop bench")
	if err != nil {
		tb.Fatalf("CreateSession: %v", err)
	}
	hold := fx.model.hold(s.ID)
	sub := fx.store.SubscribeSession(s.ID)
	if _, _, err := fx.store.AdmitPrompt(ctx, s.ID,
		state.Prompt{Text: "stop bench", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit); err != nil {
		_ = storeDel(fx.store, s.ID)
		tb.Fatalf("AdmitPrompt: %v", err)
	}
	fx.rt.Wake(ctx, s.ID, fx.ws.ID)
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	err = holWaitChanErr(cctx, hold.entered, "stop bench model stream entered")
	cancel()
	if err != nil {
		sub.Close()
		_ = storeDel(fx.store, s.ID)
		tb.Fatalf("prep hold entered: %v", err)
	}
	return &tsStopIter{fx: fx, s: s, hold: hold, sub: sub, execID: tsActiveExecID(fx.rt, s.ID)}
}

func storeDel(store *state.Store, id string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return store.DeleteSession(ctx, id)
}

func (it *tsStopIter) cleanup(tb testing.TB) {
	tb.Helper()
	it.fx.model.releaseHold(it.s.ID)
	if it.fx.rt.Active(it.s.ID) {
		it.fx.rt.Interrupt(it.s.ID)
	}
	tsWaitSessionNotActive(tb, it.fx.rt, it.s.ID, 10*time.Second)
	it.sub.Close()
	_ = storeDel(it.fx.store, it.s.ID)
}

func (it *tsStopIter) measure(tb testing.TB, legacy bool) tsStopTimes {
	tb.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	t0 := time.Now()
	applied := false
	if legacy {
		applied = it.fx.rt.Interrupt(it.s.ID)
	} else {
		applied, _ = it.fx.rt.InterruptExpected(it.s.ID, it.execID)
	}
	ackAt := time.Now()
	for {
		ev, ok := it.sub.Recv(ctx)
		if !ok {
			tb.Fatalf("subscription closed before interrupted terminal: %v", ctx.Err())
		}
		if ev.Type == protocol.EventExecutionInterrupted {
			termAt := time.Now()
			ms := func(d time.Duration) float64 { return float64(d.Nanoseconds()) / 1e6 }
			return tsStopTimes{
				ackMS:        ms(ackAt.Sub(t0)),
				ackToTermMS:  ms(termAt.Sub(ackAt)),
				callToTermMS: ms(termAt.Sub(t0)),
				applied:      applied,
			}
		}
	}
}

func BenchmarkRuntimeTargetedStop(b *testing.B) {
	for _, mode := range []string{"legacy", "targeted-match"} {
		mode := mode
		b.Run("stop/"+mode, func(b *testing.B) {
			fx := buildTSStopFixture(b)
			ackS := make([]float64, b.N)
			ackTermS := make([]float64, b.N)
			callTermS := make([]float64, b.N)
			appliedCount := 0

			b.StopTimer()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				it := prepTSStopIter(b, fx)
				b.StartTimer()
				res := it.measure(b, mode == "legacy")
				b.StopTimer()
				it.cleanup(b)
				ackS[i] = res.ackMS
				ackTermS[i] = res.ackToTermMS
				callTermS[i] = res.callToTermMS
				if res.applied {
					appliedCount++
				}
			}
			if appliedCount != b.N {
				b.Fatalf("applied=true in %d/%d stop iterations, want %d/%d", appliedCount, b.N, b.N, b.N)
			}
			a50, a95 := percentilePair(ackS)
			at50, at95 := percentilePair(ackTermS)
			ct50, ct95 := percentilePair(callTermS)
			b.ReportMetric(a50, "ack_p50_ms")
			b.ReportMetric(a95, "ack_p95_ms")
			b.ReportMetric(at50, "ack_to_terminal_p50_ms")
			b.ReportMetric(at95, "ack_to_terminal_p95_ms")
			b.ReportMetric(ct50, "call_to_terminal_p50_ms")
			b.ReportMetric(ct95, "call_to_terminal_p95_ms")
			if sec := b.Elapsed().Seconds(); sec > 0 {
				b.ReportMetric(float64(b.N)/sec, "stops_per_s")
			}
		})
	}

	b.Run("mismatch/noop", func(b *testing.B) {
		fx := buildTSStopFixture(b)
		ctx := context.Background()
		holdB := fx.model.hold(fx.session.ID)
		if _, _, err := fx.store.AdmitPrompt(ctx, fx.session.ID,
			state.Prompt{Text: "live B under stale stops", Delivery: protocol.InboxDeliveryQueue},
			state.DefaultInboxLimit); err != nil {
			b.Fatal(err)
		}
		fx.rt.Wake(ctx, fx.session.ID, fx.ws.ID)
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := holWaitChanErr(cctx, holdB.entered, "mismatch bench B stream hold")
		cancel()
		if err != nil {
			b.Fatalf("mismatch bench setup: %v", err)
		}
		if execID := tsActiveExecID(fx.rt, fx.session.ID); execID == "" {
			b.Fatal("mismatch bench B active exec ID empty")
		}

		ackS := make([]float64, b.N)
		appliedCount := 0
		q0 := fx.tap.queries.Load()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			t0 := time.Now()
			applied, _ := fx.rt.InterruptExpected(fx.session.ID, "ex_stale_expected_target_bench")
			ackS[i] = float64(time.Since(t0).Nanoseconds()) / 1e6
			if applied {
				appliedCount++
			}
		}
		b.StopTimer()
		qDelta := fx.tap.queries.Load() - q0
		if appliedCount != 0 {
			b.Fatalf("mismatch noop reported applied=true on %d/%d iterations, want 0", appliedCount, b.N)
		}
		if qDelta != 0 {
			b.Fatalf("mismatch noop executed %d SQL queries during timed loop, want 0", qDelta)
		}
		select {
		case <-holdB.cancelled:
			b.Fatal("held B was cancelled during mismatch noop benchmark")
		default:
		}

		a50, a95 := percentilePair(ackS)
		sorted := append([]float64(nil), ackS...)
		// Compute nearest-rank p99 without depending on extra helpers.
		p99 := nearestRankTSStop(sorted, 0.99)
		b.ReportMetric(a50, "noop_ack_p50_ms")
		b.ReportMetric(a95, "noop_ack_p95_ms")
		b.ReportMetric(p99, "noop_ack_p99_ms")
		b.ReportMetric(float64(qDelta)/float64(b.N), "sql_queries_per_call")
		if sec := b.Elapsed().Seconds(); sec > 0 {
			b.ReportMetric(float64(b.N)/sec, "noops_per_s")
		}
	})
}

func nearestRankTSStop(vals []float64, q float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	sort.Float64s(vals)
	idx := int(math.Ceil(q*float64(len(vals)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(vals) {
		idx = len(vals) - 1
	}
	return vals[idx]
}

// TestTargetedStopBenchmarkMeasureHelperContract runs the exact benchmark
// helpers under make check (-race) so stop/ack/terminal and noop SQL=0 metrics
// cannot silently measure a broken fixture.
func TestTargetedStopBenchmarkMeasureHelperContract(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{"legacy", "targeted-match"} {
		fx := buildTSStopFixture(t)
		it := prepTSStopIter(t, fx)
		res := it.measure(t, mode == "legacy")
		it.cleanup(t)
		if !res.applied || res.ackMS < 0 || res.callToTermMS < 0 {
			t.Fatalf("mode %s measure result = %+v, want applied=true and non-negative timings", mode, res)
		}
	}

	// Noop measurement path over repeated calls leaves B untouched.
	fx := buildTSStopFixture(t)
	ctx := context.Background()
	holdB := fx.model.hold(fx.session.ID)
	if _, _, err := fx.store.AdmitPrompt(ctx, fx.session.ID,
		state.Prompt{Text: "held B for fixture test", Delivery: protocol.InboxDeliveryQueue},
		state.DefaultInboxLimit); err != nil {
		t.Fatal(err)
	}
	fx.rt.Wake(ctx, fx.session.ID, fx.ws.ID)
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	err := holWaitChanErr(cctx, holdB.entered, "fixture noop B hold")
	cancel()
	if err != nil {
		t.Fatalf("fixture noop setup: %v", err)
	}
	q0 := fx.tap.queries.Load()
	for i := 0; i < 20; i++ {
		applied, _ := fx.rt.InterruptExpected(fx.session.ID, "ex_stale_expected_target_bench")
		if applied {
			t.Fatalf("fixture noop iteration %d applied=true", i)
		}
	}
	if got := fx.tap.queries.Load() - q0; got != 0 {
		t.Fatalf("fixture noop ran %d SQL queries, want 0", got)
	}
}
