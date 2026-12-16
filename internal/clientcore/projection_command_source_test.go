package clientcore_test

import (
	"testing"

	"github.com/ijkzen/artemis/protocol"
)

// commandSync is one sync whose user message the server expanded from a
// command: the source rides the message itself, so a client that loads a
// finished session still knows the `/cmd` the user typed.
func commandSync(session protocol.ID) *protocol.SessionSync {
	sync := emptySync(session)
	sync.Messages = []protocol.Message{{
		ID:     protocol.ID(testMessage),
		Role:   protocol.MessageRoleUser,
		Text:   "review the changes",
		Status: protocol.MessageStatusComplete,
		Source: protocol.NewOptString("review"),
	}}
	return sync
}

// TestProjectionJoinsACommandSourceFromSync proves the sync's message
// source reaches the projection: the transcript's badge reads it for a
// session the client loaded after the fact.
func TestProjectionJoinsACommandSourceFromSync(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), commandSync(protocol.ID(testSession)))

	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))
	awaitCore(t, func() bool {
		projection, _ := server.Session(protocol.ID(testSession))
		return projection.CommandSources[protocol.ID(testMessage)] == "review"
	}, "the sync's command source to arrive")
}

// TestProjectionKeepsACommandSourceAfterConsumption proves a live command
// prompt's origin outlives the inbox item: message.created carries the
// source, the item's consumption takes the item alone.
func TestProjectionKeepsACommandSourceAfterConsumption(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))

	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	fake.publish(durableEvent(protocol.EventMessageCreated,
		protocol.MessageCreatedData{
			MessageID: testMessage,
			Role:      protocol.MessageRoleUser,
			Text:      "review the changes",
			Source:    "review",
		}, protocol.ID(testSession), 1, protocol.EventVersion1))
	awaitCore(t, func() bool {
		projection, _ := server.Session(protocol.ID(testSession))
		return projection.CommandSources[protocol.ID(testMessage)] == "review"
	}, "the message's command source to arrive")
}
