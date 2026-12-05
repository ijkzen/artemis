package protocol_test

import (
	"testing"

	"github.com/ijkzen/artemis/protocol"
)

func TestCompactionTriggerValidation(t *testing.T) {
	t.Parallel()

	for _, trigger := range []protocol.CompactionTrigger{
		protocol.CompactionTriggerAuto,
		protocol.CompactionTriggerOverflow,
		protocol.CompactionTriggerManual,
	} {
		if !trigger.Valid() {
			t.Errorf("Valid(%q) = false, want true", trigger)
		}
	}
	for _, trigger := range []protocol.CompactionTrigger{"", "later", "AUTO"} {
		if trigger.Valid() {
			t.Errorf("Valid(%q) = true, want false", trigger)
		}
	}
}
