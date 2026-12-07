package serverrelay

import (
	"math/rand/v2"
	"time"
)

// DefaultScheduleBase is the first reconnect delay: one second.
const DefaultScheduleBase = time.Second

// DefaultScheduleMax is the reconnect delay's cap: thirty seconds.
const DefaultScheduleMax = 30 * time.Second

// schedule is the server leg's reconnect schedule: an exponential delay
// doubling each attempt, capped, with equal jitter — half the value is
// certain, half is spread — so many servers do not reconnect in lockstep.
type schedule struct {
	base    time.Duration
	max     time.Duration
	attempt int
}

func newSchedule(base, max time.Duration) *schedule {
	if base <= 0 {
		base = DefaultScheduleBase
	}
	if max <= 0 {
		max = DefaultScheduleMax
	}
	return &schedule{base: base, max: max}
}

// next returns the delay before the next attempt and advances the schedule.
func (s *schedule) next() time.Duration {
	value := s.base
	for range s.attempt {
		value *= 2
		if value >= s.max {
			value = s.max
			break
		}
	}
	s.attempt++
	if value > s.max {
		value = s.max
	}
	if value <= 0 {
		return 0
	}
	return value/2 + time.Duration(rand.Float64()*float64(value/2))
}

// reset returns the schedule to its first delay.
func (s *schedule) reset() {
	s.attempt = 0
}
