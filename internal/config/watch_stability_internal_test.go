package config

import "testing"

// TestWatchStabilityNeverRefreshesTransientIntermediates proves the debounce
// tracker promotes a changed fingerprint only after it survives one full
// debounce window unchanged, so truncate-then-write intermediates seen for
// less than a window never reach refresh/publish. Pure tick table, no sleeps.
func TestWatchStabilityNeverRefreshesTransientIntermediates(t *testing.T) {
	t.Parallel()

	const (
		stable1 = "fp-model-v1"
		stable2 = "fp-model-v2"
		stable3 = "fp-model-v3"
		emptyA  = "fp-empty-truncate-a"
		emptyB  = "fp-empty-truncate-b"
	)
	s := watchStability{candidates: map[string]string{}}
	committed := stable1

	steps := []struct {
		name       string
		fp         string
		wantReady  bool
		wantWait   bool
		wantCommit string
	}{
		{"empty caught at first tick is only a candidate", emptyA, false, true, stable1},
		{"revert to committed clears candidate without refresh", stable1, false, false, stable1},
		{"another transient candidate recorded", emptyB, false, true, stable1},
		{"changing candidate before window restarts window", emptyA, false, true, stable1},
		{"real edit replaces pending candidate", stable2, false, true, stable1},
		{"unchanged across full window promotes edit", stable2, true, false, stable2},
		{"new transient after commit stays uncommitted", emptyB, false, true, stable2},
		{"unrelated follow-up replaces candidate", stable3, false, true, stable2},
	}
	for i, st := range steps {
		ready, wait := s.check("", st.fp, committed, true)
		if ready != st.wantReady || wait != st.wantWait {
			t.Fatalf("step %d (%s): check(%q) = (ready=%v, wait=%v), want (%v, %v)",
				i, st.name, st.fp, ready, wait, st.wantReady, st.wantWait)
		}
		if ready {
			committed = st.fp
		}
		if committed != st.wantCommit {
			t.Fatalf("step %d (%s): committed = %q, want %q", i, st.name, committed, st.wantCommit)
		}
	}
}

// TestWatchStabilityForgetDropsPendingCandidate proves an unwatched/reconciled
// key cannot reuse a stale candidate fingerprint from before forget.
func TestWatchStabilityForgetDropsPendingCandidate(t *testing.T) {
	t.Parallel()

	s := watchStability{candidates: map[string]string{}}
	if ready, wait := s.check("ws", "cand", "committed", true); ready || !wait {
		t.Fatalf("first observation = (%v, %v), want (false, true)", ready, wait)
	}
	s.forget("ws")
	if ready, wait := s.check("ws", "cand", "committed", true); ready || !wait {
		t.Fatalf("after forget = (%v, %v), want (false, true) (stale candidate must not promote)", ready, wait)
	}
}
