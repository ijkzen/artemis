package agent_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// Prebuilt read-only TextDelta events shared read-only across ops (readStream
// never mutates *provider.TextDelta). Provider never retains request messages.
var (
	deltaBenchOnce sync.Once
	deltaBenchEvts []*provider.TextDelta
	deltaBenchSHA  map[int][32]byte
)

func ensureDeltaBenchEvents() {
	deltaBenchOnce.Do(func() {
		deltaBenchEvts = make([]*provider.TextDelta, 10_000)
		for i := 0; i < 10_000; i++ {
			deltaBenchEvts[i] = &provider.TextDelta{Text: fmt.Sprintf("%07d ", i)} // 8 bytes per chunk
		}
		deltaBenchSHA = make(map[int][32]byte, 2)
		for _, n := range []int{5_000, 10_000} {
			var b []byte
			for i := 0; i < n; i++ {
				b = append(b, deltaBenchEvts[i].Text...)
			}
			deltaBenchSHA[n] = sha256.Sum256(b)
		}
	})
}

type deltaBenchStream struct {
	events  []*provider.TextDelta
	n       int
	idx     int
	burst   int // deltas per 1ms tick; <=0 unpaced burst
	ticker  *time.Ticker
	tickRem int
	finish  provider.Event
	sentFin bool
}

func (s *deltaBenchStream) Next(ctx context.Context) (provider.Event, error) {
	if s.idx >= s.n {
		if !s.sentFin {
			s.sentFin = true
			return s.finish, nil
		}
		return nil, io.EOF
	}
	if s.burst > 0 {
		if s.tickRem <= 0 {
			select {
			case <-s.ticker.C:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			s.tickRem = s.burst
		}
		s.tickRem--
	}
	ev := s.events[s.idx]
	s.idx++
	return ev, nil
}

func (s *deltaBenchStream) Close() error {
	if s.ticker != nil {
		s.ticker.Stop()
	}
	return nil
}

type fixedDeltaProvider struct {
	n     int
	burst int
}

func (p *fixedDeltaProvider) Stream(_ context.Context, _ provider.Request) (provider.Stream, error) {
	var ticker *time.Ticker
	if p.burst > 0 {
		ticker = time.NewTicker(time.Millisecond)
	}
	return &deltaBenchStream{
		events: deltaBenchEvts, n: p.n, burst: p.burst, ticker: ticker,
		finish: &provider.Finish{Reason: "stop"},
	}, nil
}

type deltaTurnResult struct {
	turnWallMS           float64 // startNS -> max doneNS among non-dropped fast readers (wake to execution.succeeded)
	deltaEventsPerSub    float64 // mean delta event count per non-dropped fast reader
	deltaJSONBytesPerSub float64
	firstDeltaMS         float64 // mean delay from start to first client-visible message.delta
	fastNonDropped       int
	slowDropped          bool
	hashMismatches       int
	lateDeltas           int // message.delta events observed after message.completed (must be 0)
}

// measureOneDeltaTurn runs ONE independent turn on a fresh session on shared
// rt/store. Entire call is measured by outer benchmark timer when used there;
// inner turnWallMS isolates wake -> execution.succeeded. Readers run real
// protocol.DecodeEventData on each event (client decode included).
func measureOneDeltaTurn(tb testing.TB, store *state.Store, wsID string, rt *agent.Runtime, n, subs int) deltaTurnResult {
	tb.Helper()
	ensureDeltaBenchEvents()
	ctx := context.Background()
	sess, err := store.CreateSession(ctx, wsID, "")
	if err != nil {
		tb.Fatalf("CreateSession: %v", err)
	}

	fastSubs := make([]*state.Subscription, 0, subs)
	for i := 0; i < subs; i++ {
		fastSubs = append(fastSubs, store.SubscribeSession(sess.ID))
	}
	slowSub := store.SubscribeSession(sess.ID)

	startCh := make(chan struct{})
	startNSPtr := new(int64) // written once before close(startCh), read-only after
	resCh := make(chan deltaTurnReader, subs)
	for _, sub := range fastSubs {
		s := sub
		go func() {
			<-startCh
			startNS := *startNSPtr
			rctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			defer cancel()
			var out deltaTurnReader
			var textBuf []byte
			completedSeen := false
			for {
				ev, ok := s.Recv(rctx)
				if !ok {
					out.dropped = true
					resCh <- out
					return
				}
				switch ev.Type {
				case protocol.EventMessageDelta:
					d, err := protocol.DecodeEventData(ev.Type, ev.Version, ev.Data)
					if err != nil {
						out.dropped = true
						resCh <- out
						return
					}
					if out.events == 0 {
						out.firstDeltaMS = float64(time.Now().UnixNano()-startNS) / 1e6
					}
					out.events++
					out.bytes += len(ev.Data)
					textBuf = append(textBuf, d.(*protocol.MessageDeltaData).Text...)
					if completedSeen {
						out.lateDeltas++
					}
				case protocol.EventMessageCompleted:
					completedSeen = true
				case protocol.EventExecutionSucceeded:
					out.doneNS = time.Now().UnixNano()
					out.textHash = sha256.Sum256(textBuf)
					resCh <- out
					return
				}
			}
		}()
	}

	*startNSPtr = time.Now().UnixNano()
	close(startCh)
	if _, _, err := store.AdmitPrompt(ctx, sess.ID,
		state.Prompt{Text: "delta fanout bench prompt", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit); err != nil {
		tb.Fatalf("AdmitPrompt: %v", err)
	}
	rt.Wake(ctx, sess.ID, sess.WorkspaceID)

	var res deltaTurnResult
	wantSHA := deltaBenchSHA[n]
	var maxDoneNS int64
	var evSum, byteSum, firstSum float64
	for i := 0; i < subs; i++ {
		r := <-resCh
		if r.dropped {
			continue
		}
		res.fastNonDropped++
		evSum += float64(r.events)
		byteSum += float64(r.bytes)
		firstSum += r.firstDeltaMS
		res.lateDeltas += r.lateDeltas
		if r.textHash != wantSHA {
			res.hashMismatches++
		}
		if r.doneNS > maxDoneNS {
			maxDoneNS = r.doneNS
		}
	}
	if res.fastNonDropped > 0 {
		d := float64(res.fastNonDropped)
		res.deltaEventsPerSub = evSum / d
		res.deltaJSONBytesPerSub = byteSum / d
		res.firstDeltaMS = firstSum / d
		res.turnWallMS = float64(maxDoneNS-*startNSPtr) / 1e6
	}
	select {
	case <-slowSub.Dropped():
		res.slowDropped = true
	default:
	}
	for _, s := range fastSubs {
		s.Close()
	}
	slowSub.Close()
	return res
}

type deltaTurnReader struct {
	events, bytes int
	textHash      [32]byte
	firstDeltaMS  float64
	doneNS        int64
	dropped       bool
	lateDeltas    int
}

type deltaFanoutCell struct {
	name        string // sub-benchmark name (may contain / segments)
	window      time.Duration
	subscribers int
	n           int
	burst       int
}

func deltaFanoutCells() []deltaFanoutCell {
	var cells []deltaFanoutCell
	windows := []struct {
		label string
		w     time.Duration
	}{
		{"off", -1},
		{"16ms", 16 * time.Millisecond},
		{"30ms", 30 * time.Millisecond},
		{"50ms", 50 * time.Millisecond},
		{"100ms", 100 * time.Millisecond},
	}
	// Parameter sweep at subscribers=8 across medium (5k) and high (50k target) rates.
	for _, rate := range []struct {
		label string
		n     int
		burst int
	}{{"rate5k", 5_000, 5}, {"rate50k", 10_000, 50}} {
		for _, w := range windows {
			cells = append(cells, deltaFanoutCell{
				name: "sweep/" + rate.label + "/window=" + w.label, window: w.w, subscribers: 8, n: rate.n, burst: rate.burst,
			})
		}
	}
	// Fanout scaling across subscribers 1 / 8 / 64 comparing off vs ZCode-30ms profile.
	for _, w := range []struct {
		label string
		w     time.Duration
	}{{"off", -1}, {"30ms", 30 * time.Millisecond}} {
		for _, subs := range []int{1, 8, 64} {
			cells = append(cells, deltaFanoutCell{
				name: fmt.Sprintf("fanout/window=%s/subs=%d", w.label, subs), window: w.w, subscribers: subs, n: 5_000, burst: 5,
			})
		}
	}
	return cells
}

// BenchmarkRuntimeDeltaFanout measures P2-6 delta coalescing parameters and fan
// out across subscribers 1/8/64 with a real Runtime, real broker transient
// fan-out and real Subscription readers running protocol.DecodeEventData.
// Each cell uses one shared store and one Runtime (window fixed per cell) and
// fresh sessions per turn. Default thresholds 4096 bytes / 128 events.
func BenchmarkRuntimeDeltaFanout(b *testing.B) {
	for _, cell := range deltaFanoutCells() {
		cell := cell
		b.Run(cell.name, func(b *testing.B) {
			ctx := context.Background()
			store, err := state.Open(ctx, b.TempDir())
			if err != nil {
				b.Fatalf("state.Open: %v", err)
			}
			defer func() { _ = store.Close() }()
			// Register a real workspace directory under b.TempDir().
			wsPath := b.TempDir()
			ws, err := store.RegisterWorkspace(ctx, wsPath)
			if err != nil {
				b.Fatalf("RegisterWorkspace: %v", err)
			}
			model := &fixedDeltaProvider{n: cell.n, burst: cell.burst}
			toolRT := tool.NewRuntime(tool.Options{Tools: []tool.Tool{}, Gate: allowAll{}})
			rt := agent.New(store, agent.Options{
				Provider:         model,
				Tools:            toolRT,
				Model:            "bench/delta",
				DeltaBatchWindow: cell.window,
				Logger:           benchDiscardLogger,
				// Telemetry intentionally nil: variable is delta fan-out, not spans.
			})
			rt.Start(ctx)
			defer func() {
				shCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				_ = rt.Shutdown(shCtx)
			}()

			turnWalls := make([]float64, b.N)
			var evPerSubSum, bytesPerSubSum, firstDMSum, slowDropN float64

			b.StopTimer()
			b.ResetTimer()
			b.StartTimer()
			for i := 0; i < b.N; i++ {
				res := measureOneDeltaTurn(b, store, ws.ID, rt, cell.n, cell.subscribers)
				// Hard invariants per turn:
				if res.hashMismatches != 0 || res.lateDeltas != 0 || res.fastNonDropped == 0 {
					b.Fatalf("cell %s turn %d lost/corrupted/late delta delivery: %+v", cell.name, i, res)
				}
				turnWalls[i] = res.turnWallMS
				evPerSubSum += res.deltaEventsPerSub
				bytesPerSubSum += res.deltaJSONBytesPerSub
				firstDMSum += res.firstDeltaMS
				if res.slowDropped {
					slowDropN++
				}
			}
			b.StopTimer()

			denom := float64(b.N)
			p50, p95 := percentilePairExt(turnWalls)
			b.ReportMetric(p50, "turn_wall_p50_ms")
			b.ReportMetric(p95, "turn_wall_p95_ms")
			b.ReportMetric(evPerSubSum/denom, "delta_events_per_sub_mean")
			b.ReportMetric(bytesPerSubSum/denom, "delta_json_bytes_per_sub_mean")
			b.ReportMetric(firstDMSum/denom, "first_delta_ms_mean")
			b.ReportMetric(slowDropN/denom, "slow_subscriber_drop_rate")
			meanTurnSec := p50 / 1000.0
			if meanTurnSec > 0 {
				// SSE delta frame rate served per subscriber over turn window.
				b.ReportMetric((evPerSubSum/denom)/meanTurnSec, "delta_frames_per_s_p50turn")
			}
		})
	}
}
