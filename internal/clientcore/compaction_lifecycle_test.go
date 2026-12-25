package clientcore_test

import (
	"testing"

	"github.com/ijkzen/artemis/protocol"
)

// Durable started/failed lifecycle events keep the client projection's active
// marker and compaction list in sync even without transient stop events.
func TestCoreTracksDurableCompactionLifecycleEvents(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	const cmpID = "cmp_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	fake.publishLog(protocol.ID(testSession), durableEvent(protocol.EventSessionCompactionStarted,
		protocol.SessionCompactionStartedData{
			CompactionID: cmpID, Agent: "compaction", Trigger: protocol.CompactionTriggerManual,
			Recent: "[User]: recent", Model: "p/m", InputID: cmpID, FirstKeptMessageID: testMessage,
		}, protocol.ID(testSession), 1, protocol.EventVersion1))
	awaitCore(t, func() bool {
		p, ok := server.Session(protocol.ID(testSession))
		return ok && p.Compacting != nil && len(p.Compactions) == 1 &&
			p.Compactions[0].Status.Or("") == protocol.CompactionStatusRunning
	}, "running compaction projection")

	fake.publishLog(protocol.ID(testSession), durableEvent(protocol.EventSessionCompactionFailed,
		protocol.SessionCompactionFailedData{
			CompactionID: cmpID, Agent: "compaction", Trigger: protocol.CompactionTriggerManual,
			InputID: cmpID, ErrorCode: "compaction.interrupted", ErrorMessage: "Compaction was interrupted",
		}, protocol.ID(testSession), 2, protocol.EventVersion1))
	awaitCore(t, func() bool {
		p, ok := server.Session(protocol.ID(testSession))
		return ok && p.Compacting == nil && len(p.Compactions) == 1 &&
			p.Compactions[0].Status.Or("") == protocol.CompactionStatusFailed &&
			p.Compactions[0].ErrorCode.Or("") == "compaction.interrupted"
	}, "failed compaction projection")
}
