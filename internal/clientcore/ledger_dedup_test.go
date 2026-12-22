package clientcore_test

import (
	"testing"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/protocol"
)

// TestServerCoreDeduplicatesStreamsUnderAdversarialDelivery pins the
// ledger's defence against a hostile feed: a durable event replayed with a
// different payload at the same sequence is skipped, a late lower sequence
// is skipped, a forward jump applies and keeps the watermark monotonic, a
// lower sequence never drags the watermark back, and one transient event ID
// applies exactly once — whatever the streams repeat.
func TestServerCoreDeduplicatesStreamsUnderAdversarialDelivery(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	// The baseline event applies and raises the watermark.
	fake.publish(durableEvent(protocol.EventSessionRenamed,
		protocol.SessionRenamedData{Title: "First"}, protocol.ID(testSession), 10, protocol.EventVersion1))
	awaitCore(t, func() bool {
		projection, _ := server.Session(protocol.ID(testSession))
		return projection.Session.Title == "First" && projection.Watermark == 10
	}, "the first rename to apply")

	// The same sequence replayed with a different payload must not apply:
	// the ledger's order, not the payload's content, wins.
	fake.publish(durableEvent(protocol.EventSessionRenamed,
		protocol.SessionRenamedData{Title: "Poison"}, protocol.ID(testSession), 10, protocol.EventVersion1))
	awaitCore(t, func() bool {
		projection, _ := server.Session(protocol.ID(testSession))
		return projection.Session.Title == "First" && projection.Watermark == 10
	}, "the same-sequence replay to be skipped")

	// A late lower sequence is the reconnect's re-delivery, not news.
	fake.publish(durableEvent(protocol.EventSessionRenamed,
		protocol.SessionRenamedData{Title: "Late"}, protocol.ID(testSession), 5, protocol.EventVersion1))
	awaitCore(t, func() bool {
		projection, _ := server.Session(protocol.ID(testSession))
		return projection.Session.Title == "First" && projection.Watermark == 10
	}, "the late lower sequence to be skipped")

	// A forward jump applies: the gap belongs to the ledger sync, and the
	// watermark moves to the applied sequence.
	fake.publish(durableEvent(protocol.EventSessionRenamed,
		protocol.SessionRenamedData{Title: "Second"}, protocol.ID(testSession), 20, protocol.EventVersion1))
	awaitCore(t, func() bool {
		projection, _ := server.Session(protocol.ID(testSession))
		return projection.Session.Title == "Second" && projection.Watermark == 20
	}, "the forward jump to apply and raise the watermark")

	// A sequence under the applied one must not drag the watermark back.
	fake.publish(durableEvent(protocol.EventSessionRenamed,
		protocol.SessionRenamedData{Title: "Backwards"}, protocol.ID(testSession), 15, protocol.EventVersion1))
	awaitCore(t, func() bool {
		projection, _ := server.Session(protocol.ID(testSession))
		return projection.Session.Title == "Second" && projection.Watermark == 20
	}, "the lower sequence to leave the watermark alone")

	// One transient event ID applies exactly once, however often the feed
	// repeats it: the same envelope, byte for byte, must not double the text.
	delta := controlEvent(protocol.EventMessageDelta,
		protocol.MessageDeltaData{MessageID: testMessage, Text: "x"}, protocol.ID(testSession))
	fake.publish(delta)
	awaitCore(t, func() bool {
		projection, _ := server.Session(protocol.ID(testSession))
		return projection.Streaming != nil && projection.Streaming.Text == "x"
	}, "the first delta to open the streaming view")
	fake.publish(delta)
	awaitCore(t, func() bool {
		projection, _ := server.Session(protocol.ID(testSession))
		return projection.Streaming != nil && projection.Streaming.Text == "x"
	}, "the repeated delta to leave one x")
	_ = clientcore.SessionProjection{}
}
