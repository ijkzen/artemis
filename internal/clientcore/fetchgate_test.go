package clientcore_test

import (
	"testing"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// TestFetchGateSerializesBurstWithoutOverlapOrRollback protects the
// single-flight invariant behind live settings refresh: a burst of feed
// stamps while a read is out must not open concurrent reads, and the read
// started for the latest stamp still lands last.
func TestFetchGateSerializesBurstWithoutOverlapOrRollback(t *testing.T) {
	t.Parallel()

	var g clientcore.FetchGate
	g1, tok1, start := g.Begin(0)
	if !start {
		t.Fatal("initial Begin did not start the first fetch")
	}
	g = g1

	// Stamps advance 3 times while the first read is in flight: none starts
	// a second read.
	for _, stamp := range []int64{1, 2, 3} {
		var started bool
		g, _, started = g.Begin(stamp)
		if started {
			t.Fatalf("stamp %d started an overlapping fetch while InFlight", stamp)
		}
	}

	// The first read completes and may apply; next Begin immediately owes
	// one follow-up for the stamp that arrived mid-flight (3, not 0).
	next, apply := g.Done(tok1)
	if !apply || next.InFlight {
		t.Fatalf("Done of current generation = apply %v, gate %+v", apply, next)
	}
	g = next
	g, tok2, start := g.Begin(3)
	if !start || tok2.Stamp != 3 {
		t.Fatalf("post-completion Begin = start %v tok %+v, want follow-up at stamp 3", start, tok2)
	}
	if _, _, again := g.Begin(3); again {
		t.Fatal("duplicate Begin at the in-flight stamp started a second read")
	}
	if _, apply2 := g.Done(tok2); !apply2 {
		t.Fatal("follow-up Done was rejected")
	}
}

// TestFetchGateErrorSettlesAndManualResetRetries proves an error does not
// loop per frame: after Done the same stamp is fresh until the server moves
// the stamp or the user forces a refresh.
func TestFetchGateErrorSettlesAndManualResetRetries(t *testing.T) {
	t.Parallel()

	var g clientcore.FetchGate
	g, tok, _ := g.BeginForce(7)
	g, apply := g.Done(tok)
	if !apply {
		t.Fatal("settled fetch should allow applying its error outcome")
	}
	if _, _, start := g.Begin(7); start {
		t.Fatal("same stamp re-triggered a fetch after completion (hot retry loop)")
	}
	g, tokManual, start := g.BeginForce(7)
	if !start {
		t.Fatal("manual BeginForce at the same stamp did not start a fetch")
	}
	// Coalesces a second manual click while the manual fetch is out.
	if _, _, start := g.BeginForce(7); start {
		t.Fatal("second manual click opened a concurrent fetch")
	}
	if _, apply := g.Done(tokManual); !apply {
		t.Fatal("manual fetch Done was rejected")
	}
}

// TestFetchGateResetInvalidatesInFlightResult proves a pre-reset read cannot
// clobber a post-reset read's InFlight flag or apply its stale payload, even
// when the pre-reset read lands last.
func TestFetchGateResetInvalidatesInFlightResult(t *testing.T) {
	t.Parallel()

	var m map[string]clientcore.FetchGate
	tokA, _ := clientcore.BeginFetchGate(&m, "srv", 1)
	clientcore.ResetFetchGate(&m, "srv")
	tokB, startB := clientcore.BeginFetchGate(&m, "srv", 2)
	if !startB {
		t.Fatal("fetch after Reset did not start")
	}
	// Old read A lands while new read B is in flight: rejected, and B stays
	// InFlight.
	if clientcore.DoneFetchGate(&m, "srv", tokA) {
		t.Fatal("pre-reset read A applied its stale payload")
	}
	if _, _, start := m["srv"].Begin(2); start {
		t.Fatal("completion of pre-reset read A cleared read B's InFlight flag")
	}
	if !clientcore.DoneFetchGate(&m, "srv", tokB) {
		t.Fatal("read B's completion was rejected")
	}

	// Whole-map reset (page re-entry) discards an old completion and never
	// lets a nil-map completion panic.
	tokC, _ := clientcore.BeginFetchGate(&m, "srv", 5)
	clientcore.ResetFetchGates(&m)
	if clientcore.DoneFetchGate(&m, "srv", tokC) {
		t.Fatal("pre-ResetFetchGates read applied after map reset")
	}
	var nilMap map[string]clientcore.FetchGate
	if clientcore.DoneFetchGate(&nilMap, "srv", tokC) {
		t.Fatal("nil map DoneFetchGate reported apply")
	}
}
