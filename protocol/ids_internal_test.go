package protocol

import "testing"

// idClock.next is a pure transition, so every path it can take is driven here
// with a synthetic clock rather than waited for.
func TestIDClockOrdersEveryPathItCanTake(t *testing.T) {
	t.Parallel()

	const (
		first   = 1_700_000_000_000
		later   = first + 5
		earlier = first - 3 // the clock stepped back
	)
	full := func(c *idClock) {
		for range maxIDCounter {
			c.next(first, 0)
		}
	}

	t.Run("the first ID takes the clock's millisecond", func(t *testing.T) {
		c := &idClock{}
		if ms, seq := c.next(first, 0xabc); ms != first || seq != 0xabc {
			t.Errorf("next = (%d, %x), want (%d, %x)", ms, seq, first, 0xabc)
		}
	})

	t.Run("IDs inside one millisecond count up", func(t *testing.T) {
		c := &idClock{}
		c.next(first, 0xabc)
		if ms, seq := c.next(first, 0xfff); ms != first || seq != 0xabd {
			t.Errorf("next in the same millisecond = (%d, %x), want (%d, %x): the seed is ignored", ms, seq, first, 0xabd)
		}
	})

	t.Run("a later millisecond restarts from a fresh seed", func(t *testing.T) {
		c := &idClock{}
		c.next(first, 0xabc)
		if ms, seq := c.next(later, 0x123); ms != later || seq != 0x123 {
			t.Errorf("next in a later millisecond = (%d, %x), want (%d, %x)", ms, seq, later, 0x123)
		}
	})

	t.Run("a stepped-back clock never reuses an earlier position", func(t *testing.T) {
		c := &idClock{}
		c.next(first, 0xabc)
		if ms, seq := c.next(earlier, 0x000); ms != first || seq != 0xabd {
			t.Errorf("next after a step back = (%d, %x), want to continue at (%d, %x)", ms, seq, first, 0xabd)
		}
	})

	t.Run("a full counter borrows the next millisecond", func(t *testing.T) {
		c := &idClock{}
		c.next(first, 0)
		full(c)
		if ms, seq := c.next(first, 0xfff); ms != first+1 || seq != 0 {
			t.Errorf("next with a full counter = (%d, %x), want the next millisecond from zero", ms, seq)
		}
		// The clock has not caught up with the borrowed millisecond, so the
		// next ID stays inside it.
		if ms, seq := c.next(first, 0xfff); ms != first+1 || seq != 1 {
			t.Errorf("next in a borrowed millisecond = (%d, %x), want (%d, 1)", ms, seq, first+1)
		}
	})
}
