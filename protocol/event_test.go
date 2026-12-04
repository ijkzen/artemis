package protocol_test

import (
	"errors"
	"testing"

	"github.com/ijkzen/artemis/protocol"
)

func TestDecodeEventDataIgnoresUnknownFields(t *testing.T) {
	t.Parallel()

	data := []byte(`{
		"workspaceID": "ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc",
		"directory": "/repo",
		"title": "",
		"futureField": {"nested": [1, 2]}
	}`)
	got, err := protocol.DecodeEventData(protocol.EventSessionCreated, protocol.EventVersion1, data)
	if err != nil {
		t.Fatalf("DecodeEventData: %v", err)
	}
	created, ok := got.(*protocol.SessionCreatedData)
	if !ok {
		t.Fatalf("DecodeEventData returned %T, want *protocol.SessionCreatedData", got)
	}
	want := protocol.SessionCreatedData{
		WorkspaceID: "ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc",
		Directory:   "/repo",
	}
	if *created != want {
		t.Errorf("decoded = %+v, want %+v", *created, want)
	}
}

func TestDecodeEventDataKnownEvents(t *testing.T) {
	t.Parallel()

	renamed, err := protocol.DecodeEventData(protocol.EventSessionRenamed, protocol.EventVersion1, []byte(`{"title":"Refactor"}`))
	if err != nil {
		t.Fatalf("decode session.renamed: %v", err)
	}
	if got, ok := renamed.(*protocol.SessionRenamedData); !ok || got.Title != "Refactor" {
		t.Errorf("session.renamed = %#v, want title Refactor", renamed)
	}

	deleted, err := protocol.DecodeEventData(protocol.EventSessionDeleted, protocol.EventVersion1, []byte(`{}`))
	if err != nil {
		t.Fatalf("decode session.deleted: %v", err)
	}
	if _, ok := deleted.(*protocol.SessionDeletedData); !ok {
		t.Errorf("session.deleted = %T, want *protocol.SessionDeletedData", deleted)
	}

	synced, err := protocol.DecodeEventData(protocol.EventLogSynced, protocol.EventVersion1, []byte(`{"watermark":41}`))
	if err != nil {
		t.Fatalf("decode log.synced: %v", err)
	}
	if got, ok := synced.(*protocol.LogSyncedData); !ok || got.Watermark != 41 {
		t.Errorf("log.synced = %#v, want watermark 41", synced)
	}
}

func TestDecodeEventDataReportsUnknownTypeAndVersion(t *testing.T) {
	t.Parallel()

	_, err := protocol.DecodeEventData("session.future", protocol.EventVersion1, []byte(`{"x":1}`))
	if !errors.Is(err, protocol.ErrUnknownEventType) {
		t.Errorf("unknown type error = %v, want ErrUnknownEventType", err)
	}
	if protocol.UnknownEventVersion("session.future", protocol.EventVersion1) {
		t.Error("an unknown event type is not an unknown version; clients ignore it")
	}

	_, err = protocol.DecodeEventData(protocol.EventSessionRenamed, 2, []byte(`{"title":"x"}`))
	if !errors.Is(err, protocol.ErrUnknownEventVersion) {
		t.Errorf("unknown version error = %v, want ErrUnknownEventVersion", err)
	}
	if !protocol.UnknownEventVersion(protocol.EventSessionRenamed, 2) {
		t.Error("UnknownEventVersion(session.renamed, 2) = false, want true")
	}
	if protocol.UnknownEventVersion(protocol.EventSessionRenamed, protocol.EventVersion1) {
		t.Error("UnknownEventVersion(session.renamed, 1) = true, want false")
	}
}

func TestDecodeEventDataRejectsMalformedJSON(t *testing.T) {
	t.Parallel()

	if _, err := protocol.DecodeEventData(protocol.EventSessionRenamed, protocol.EventVersion1, []byte(`{"title":`)); err == nil {
		t.Error("DecodeEventData accepted truncated JSON")
	}
	if _, err := protocol.DecodeEventData(protocol.EventSessionRenamed, protocol.EventVersion1, []byte(`["not","an","object"]`)); err == nil {
		t.Error("DecodeEventData accepted a non-object payload")
	}
}
