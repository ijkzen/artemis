package clientcore_test

import (
	"testing"

	"github.com/ijkzen/artemis/protocol"
)

func TestMessageCreatedCarriesNoticeFieldsIntoProjection(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))

	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	rawMeta, err := protocol.MessageMetadata{"jobID": "job_1", "status": "completed"}.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	fake.publish(durableEvent(protocol.EventMessageCreated,
		protocol.MessageCreatedData{
			MessageID:   testMessage,
			Role:        protocol.MessageRoleUser,
			Text:        "<shell id=\"job_1\" state=\"completed\" command=\"ls\">ok</shell>",
			Notice:      protocol.MessageNoticeJobNotification,
			Description: "ls",
			Metadata:    rawMeta,
		}, protocol.ID(testSession), 1, protocol.EventVersion1))

	awaitCore(t, func() bool {
		projection, _ := server.Session(protocol.ID(testSession))
		if len(projection.Messages) == 0 {
			return false
		}
		m := projection.Messages[0]
		return m.Notice.Or("") == protocol.MessageNoticeJobNotification &&
			m.Description.Or("") == "ls" &&
			m.Metadata.Or(nil)["jobID"] == "job_1"
	}, "the message's notice fields to arrive")

	projection, _ := server.Session(protocol.ID(testSession))
	if got := projection.FirstUserText(); got != "" {
		t.Fatalf("FirstUserText = %q, want empty for notice-only session", got)
	}
}
