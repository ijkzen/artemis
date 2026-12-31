package agent

import (
	"sync"
	"testing"
	"time"
)

// Invariant: once a parallel group's workers have all finished and its doneCh
// has closed, a later incremental ToolCalls assignment from the still-open model
// stream must start a new group chained after that doneCh instead of reusing the
// closed group (which used to drive pending 0->1 and close doneCh a second time,
// panicking the whole process with "close of closed channel").
func TestToolGroupPlannerClosedGroupIsNeverReopened(t *testing.T) {
	t.Parallel()

	st := &stepTools{}
	planner := newToolGroupPlanner(4, false)
	mu := &st.schedMu

	// First parallel call enters and its fast worker finishes while the model
	// stream has not emitted the next tool call yet (curPlanned=1 < max=4).
	g1 := planner.assign(true, mu)
	st.releaseGroup(g1)
	select {
	case <-g1.doneCh:
	case <-time.After(time.Second):
		t.Fatal("g1 doneCh did not close after last pending worker released")
	}

	// Next parallel call arrives on the same still-open planner stream: it
	// must chain a NEW group rather than reopen g1, and releasing it must not
	// close any doneCh twice.
	g2 := planner.assign(true, mu)
	if g2 == g1 {
		t.Fatal("assign reused a group whose doneCh is already closed")
	}
	if g2.prevDone != g1.doneCh {
		t.Fatal("new group after closed parallel group is not chained after its doneCh")
	}
	// g1's doneCh already closed so g2's worker would proceed immediately.
	select {
	case <-g2.prevDone:
	default:
		t.Fatal("g2.prevDone is not closed even though g1 already finished")
	}
	st.releaseGroup(g2)

	// Double-defer on an already closed group remains a no-op (never panics).
	st.releaseGroup(g1)
	st.releaseGroup(g2)
}

// Invariant: concurrent workers finishing before subsequent calls are assigned
// never race planner group reuse or panic on channel close (stress across many
// interleavings with -race).
func TestToolGroupPlannerConcurrentFinishDuringAssign(t *testing.T) {
	t.Parallel()

	for iter := 0; iter < 200; iter++ {
		st := &stepTools{}
		planner := newToolGroupPlanner(4, false)
		mu := &st.schedMu

		// Model emission order assigns 16 parallel calls, while worker goroutines
		// finish and release concurrently between assignments.
		groups := make([]*toolGroup, 0, 16)
		var wg sync.WaitGroup
		for i := 0; i < 16; i++ {
			g := planner.assign(true, mu)
			groups = append(groups, g)
			wg.Add(1)
			go func(g *toolGroup) {
				defer wg.Done()
				st.releaseGroup(g)
			}(g)
		}
		wg.Wait()

		// Every group must have closed its doneCh exactly once.
		for i, g := range groups {
			select {
			case <-g.doneCh:
			default:
				t.Fatalf("iter %d group %d doneCh not closed after wg.Wait", iter, i)
			}
		}
	}
}
