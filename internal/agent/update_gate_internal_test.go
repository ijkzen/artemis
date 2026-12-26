package agent

import "testing"

func TestPauseIfIdleBlocksActorAdmissionAndRespectsActiveWork(t *testing.T) {
	t.Parallel()
	// Invariant: PauseIfIdle never succeeds while a session execution or
	// manual compaction is open, and once paused startActorMode refuses new
	// actors until UnpauseAdmission reopens admission (idle-gated upgrade).
	r := &Runtime{
		active:          map[string]*activeExecution{},
		compactInflight: map[string]*compactInflightCall{},
	}

	r.active["s1"] = &activeExecution{workspaceID: "w1"}
	if r.PauseIfIdle() || r.paused {
		t.Fatal("PauseIfIdle succeeded with an active session execution")
	}
	delete(r.active, "s1")

	r.compactInflight["c1"] = &compactInflightCall{}
	if r.PauseIfIdle() || r.paused {
		t.Fatal("PauseIfIdle succeeded with an in-process manual compaction")
	}
	delete(r.compactInflight, "c1")

	if !r.PauseIfIdle() || !r.paused {
		t.Fatal("PauseIfIdle failed on an idle runtime")
	}
	if r.startActorMode("s1", "w1", false) {
		t.Fatal("startActorMode started an actor while admission was paused")
	}
	r.UnpauseAdmission()
	if r.paused {
		t.Fatal("UnpauseAdmission left paused flag set")
	}

	r.closed = true
	if r.PauseIfIdle() {
		t.Fatal("PauseIfIdle succeeded on a closed runtime")
	}
}
