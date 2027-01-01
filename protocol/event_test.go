package protocol_test

import (
	"errors"
	"reflect"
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

	const sourceID = "ses_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	forked, err := protocol.DecodeEventData(protocol.EventSessionForked, protocol.EventVersion1,
		[]byte(`{"workspaceID":"ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc",`+
			`"directory":"/repo","title":"Fork","agentID":"build",`+
			`"forkedFromSessionID":"`+sourceID+`"}`))
	if err != nil {
		t.Fatalf("decode session.forked: %v", err)
	}
	forkedData, ok := forked.(*protocol.SessionForkedData)
	if !ok || forkedData.ForkedFromSessionID != sourceID || forkedData.Directory != "/repo" ||
		forkedData.Title != "Fork" || forkedData.AgentID != "build" {
		t.Errorf("session.forked = %#v, want the source and the fork's fixed fields", forked)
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

func TestDecodeEventDataConversationEvents(t *testing.T) {
	t.Parallel()

	const messageID = "msg_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	const itemID = "msg_0192f3a0-7b1c-7d2e-8f3a-123456789abd"
	const executionID = "evt_0192f3a0-7b1c-7d2e-8f3a-123456789abe"

	tests := []struct {
		eventType string
		data      string
		want      protocol.EventData
	}{
		{
			eventType: protocol.EventMessageCreated,
			data:      `{"messageID":"` + messageID + `","role":"user","text":"hello","futureField":true}`,
			want: &protocol.MessageCreatedData{
				MessageID: messageID,
				Role:      protocol.MessageRoleUser,
				Text:      "hello",
			},
		},
		{
			eventType: protocol.EventMessageStarted,
			data:      `{"messageID":"` + messageID + `","step":2}`,
			want:      &protocol.MessageStartedData{MessageID: messageID, Step: 2},
		},
		{
			eventType: protocol.EventMessageCompleted,
			data: `{"messageID":"` + messageID + `","text":"hello","usage":{` +
				`"inputTokens":10,"outputTokens":2,"reasoningTokens":0,` +
				`"cacheReadTokens":3,"cacheWriteTokens":0}}`,
			want: &protocol.MessageCompletedData{
				MessageID: messageID,
				Text:      "hello",
				Usage: &protocol.UsageData{
					InputTokens: 10, OutputTokens: 2, CacheReadTokens: 3,
				},
			},
		},
		{
			eventType: protocol.EventMessageDelta,
			data:      `{"messageID":"` + messageID + `","text":"hel"}`,
			want:      &protocol.MessageDeltaData{MessageID: messageID, Text: "hel"},
		},
		{
			eventType: protocol.EventInboxEnqueued,
			data:      `{"itemID":"` + itemID + `","messageID":"` + messageID + `","delivery":"steer"}`,
			want: &protocol.InboxEnqueuedData{
				ItemID: itemID, MessageID: messageID, Delivery: protocol.InboxDeliverySteer,
			},
		},
		{
			eventType: protocol.EventInboxDelivered,
			data:      `{"itemID":"` + itemID + `","executionID":"` + executionID + `"}`,
			want:      &protocol.InboxDeliveredData{ItemID: itemID, ExecutionID: executionID},
		},
		{
			eventType: protocol.EventInboxConsumed,
			data:      `{"itemID":"` + itemID + `"}`,
			want:      &protocol.InboxConsumedData{ItemID: itemID},
		},
		{
			eventType: protocol.EventInboxReset,
			data:      `{"itemID":"` + itemID + `"}`,
			want:      &protocol.InboxResetData{ItemID: itemID},
		},
		{
			eventType: protocol.EventExecutionStarted,
			data:      `{"model":"fake"}`,
			want:      &protocol.ExecutionStartedData{Model: "fake"},
		},
		{
			eventType: protocol.EventExecutionSucceeded,
			data:      `{}`,
			want:      &protocol.ExecutionSucceededData{},
		},
		{
			eventType: protocol.EventExecutionFailed,
			data:      `{"code":"provider_error","message":"provider failed"}`,
			want:      &protocol.ExecutionFailedData{Code: "provider_error", Message: "provider failed"},
		},
		{
			eventType: protocol.EventExecutionInterrupted,
			data:      `{"reason":"inactivity"}`,
			want:      &protocol.ExecutionInterruptedData{Reason: protocol.InterruptReasonInactivity},
		},
		{
			eventType: protocol.EventStepStarted,
			data:      `{"step":1,"messageID":"` + messageID + `"}`,
			want:      &protocol.StepStartedData{Step: 1, MessageID: messageID},
		},
		{
			eventType: protocol.EventStepStarted,
			data: `{"step":2,"messageID":"` + messageID + `",` +
				`"snapshotID":"snp_0192f3a0-7b1c-7d2e-8f3a-123456789ab0",` +
				`"snapshotTreeID":"1111111111111111111111111111111111111111"}`,
			want: &protocol.StepStartedData{
				Step:           2,
				MessageID:      messageID,
				SnapshotID:     "snp_0192f3a0-7b1c-7d2e-8f3a-123456789ab0",
				SnapshotTreeID: "1111111111111111111111111111111111111111",
			},
		},
		{
			eventType: protocol.EventStepEnded,
			data:      `{"step":1}`,
			want:      &protocol.StepEndedData{Step: 1},
		},
		{
			eventType: protocol.EventStepEnded,
			data: `{"step":2,"snapshotID":"snp_0192f3a0-7b1c-7d2e-8f3a-123456789ab0",` +
				`"snapshotTreeID":"2222222222222222222222222222222222222222",` +
				`"snapshotFiles":[{"path":"main.go","status":"modified"},` +
				`{"path":"new.txt","status":"added"}]}`,
			want: &protocol.StepEndedData{
				Step:           2,
				SnapshotID:     "snp_0192f3a0-7b1c-7d2e-8f3a-123456789ab0",
				SnapshotTreeID: "2222222222222222222222222222222222222222",
				SnapshotFiles: []protocol.SnapshotFileData{
					{Path: "main.go", Status: "modified"},
					{Path: "new.txt", Status: "added"},
				},
			},
		},
		{
			eventType: protocol.EventSessionRevertCommitted,
			data: `{"snapshotID":"snp_0192f3a0-7b1c-7d2e-8f3a-123456789ab0","step":2,` +
				`"boundaryEventSeq":17,"lastMessageID":"` + messageID + `",` +
				`"lastMessageMs":1764800000000}`,
			want: &protocol.SessionRevertCommittedData{
				SnapshotID:       "snp_0192f3a0-7b1c-7d2e-8f3a-123456789ab0",
				Step:             2,
				BoundaryEventSeq: 17,
				LastMessageID:    messageID,
				LastMessageMs:    1764800000000,
			},
		},
		{
			eventType: protocol.EventSessionRevertCleared,
			data:      `{"snapshotID":"snp_0192f3a0-7b1c-7d2e-8f3a-123456789ab0"}`,
			want:      &protocol.SessionRevertClearedData{SnapshotID: "snp_0192f3a0-7b1c-7d2e-8f3a-123456789ab0"},
		},
		{
			eventType: protocol.EventSessionSkillActivated,
			data:      `{"skillID":"review","futureField":true}`,
			want:      &protocol.SessionSkillActivatedData{SkillID: "review"},
		},
		{
			eventType: protocol.EventSessionCompacted,
			data: `{"compactionID":"cmp_0192f3a0-7b1c-7d2e-8f3a-123456789abf",` +
				`"agent":"compaction","trigger":"manual","summary":"## Objective\nShip.",` +
				`"firstKeptMessageID":"` + itemID + `","summarizedThroughMessageID":"` + messageID + `",` +
				`"beforeTokens":900,"afterTokens":120}`,
			want: &protocol.SessionCompactedData{
				CompactionID:               "cmp_0192f3a0-7b1c-7d2e-8f3a-123456789abf",
				Agent:                      "compaction",
				Trigger:                    protocol.CompactionTriggerManual,
				Summary:                    "## Objective\nShip.",
				FirstKeptMessageID:         itemID,
				SummarizedThroughMessageID: messageID,
				BeforeTokens:               900,
				AfterTokens:                120,
			},
		},
		{
			eventType: protocol.EventSessionCompacting,
			data:      `{"active":true,"trigger":"manual"}`,
			want:      &protocol.SessionCompactingData{Active: true, Trigger: protocol.CompactionTriggerManual},
		},
		{
			eventType: protocol.EventSessionCompacting,
			data:      `{"active":false}`,
			want:      &protocol.SessionCompactingData{},
		},
		{
			eventType: protocol.EventServerRestarted,
			data:      `{}`,
			want:      &protocol.ServerRestartedData{},
		},
		{
			eventType: protocol.EventMCPStatus,
			data:      `{"server":"docs","workspaceID":"ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc","state":"ready","toolCount":2,"protocolVersion":"2026-07-28"}`,
			want: &protocol.MCPStatusData{
				Server:          "docs",
				WorkspaceID:     "ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc",
				State:           "ready",
				ToolCount:       2,
				ProtocolVersion: "2026-07-28",
			},
		},
		{
			eventType: protocol.EventMCPToolsChanged,
			data:      `{"server":"docs","added":["new_tool"],"removed":["old_tool"],"changed":["search"]}`,
			want: &protocol.MCPToolsChangedData{
				Server:  "docs",
				Added:   []string{"new_tool"},
				Removed: []string{"old_tool"},
				Changed: []string{"search"},
			},
		},
		{
			eventType: protocol.EventMCPResourcesChanged,
			data:      `{"server":"docs"}`,
			want:      &protocol.MCPResourcesChangedData{Server: "docs"},
		},
		{
			eventType: protocol.EventDevicesChanged,
			data:      `{"deviceID":"dev_1"}`,
			want:      &protocol.DevicesChangedData{DeviceID: "dev_1"},
		},
		{
			eventType: protocol.EventCredentialsChanged,
			data:      `{"scope":"providers","id":"openai"}`,
			want:      &protocol.CredentialsChangedData{Scope: "providers", ID: "openai"},
		},
		{
			eventType: protocol.EventAutomationsChanged,
			data:      `{}`,
			want:      &protocol.AutomationsChangedData{},
		},
		{
			eventType: protocol.EventKanbanChanged,
			data:      `{"boardID":"kbd_0192f3a0-7b1c-7d2e-8f3a-123456789abc"}`,
			want:      &protocol.KanbanChangedData{BoardID: "kbd_0192f3a0-7b1c-7d2e-8f3a-123456789abc"},
		},
	}
	for _, tc := range tests {
		got, err := protocol.DecodeEventData(tc.eventType, protocol.EventVersion1, []byte(tc.data))
		if err != nil {
			t.Errorf("decode %s: %v", tc.eventType, err)
			continue
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("decode %s = %#v, want %#v", tc.eventType, got, tc.want)
		}
		if protocol.UnknownEventVersion(tc.eventType, protocol.EventVersion1) {
			t.Errorf("UnknownEventVersion(%s, 1) = true, want false", tc.eventType)
		}
		if !protocol.UnknownEventVersion(tc.eventType, 2) {
			t.Errorf("UnknownEventVersion(%s, 2) = false, want true", tc.eventType)
		}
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

func TestDecodeJobUpdated(t *testing.T) {
	t.Parallel()

	if protocol.EventJobUpdated != "session.job.updated" {
		t.Fatalf("EventJobUpdated = %q, want session.job.updated", protocol.EventJobUpdated)
	}
	data := []byte(`{"jobID":"job_0192f3a0-7b1c-7d2e-8f3a-123456789abc",` +
		`"sessionID":"ses_0192f3a0-7b1c-7d2e-8f3a-123456789abc",` +
		`"status":"running","command":"make test","startedAt":1764800000000}`)
	decoded, err := protocol.DecodeEventData(protocol.EventJobUpdated, protocol.EventVersion1, data)
	if err != nil {
		t.Fatalf("DecodeEventData: %v", err)
	}
	updated, ok := decoded.(*protocol.JobUpdatedData)
	if !ok {
		t.Fatalf("decoded = %T, want *protocol.JobUpdatedData", decoded)
	}
	if updated.Status != "running" || updated.Command != "make test" || updated.StartedAt != 1764800000000 {
		t.Fatalf("decoded = %+v", updated)
	}
}

func TestConfigUpdatedEventDecodes(t *testing.T) {
	t.Parallel()

	if protocol.EventConfigUpdated != "config.updated" {
		t.Fatalf("EventConfigUpdated = %q, want config.updated", protocol.EventConfigUpdated)
	}
	data := []byte(`{
		"revision": "cfg_0123456789abcdef0123456789abcdef",
		"scope": "project",
		"workspaceID": "ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc",
		"diagnostics": [{"severity":"error","code":"config_parse_error","source":"artemis.json","message":"bad"}],
		"futureField": true
	}`)
	decoded, err := protocol.DecodeEventData(protocol.EventConfigUpdated, protocol.EventVersion1, data)
	if err != nil {
		t.Fatalf("decode config.updated: %v", err)
	}
	updated, ok := decoded.(*protocol.ConfigUpdatedData)
	if !ok {
		t.Fatalf("decoded = %T, want *protocol.ConfigUpdatedData", decoded)
	}
	if updated.Revision != "cfg_0123456789abcdef0123456789abcdef" ||
		updated.Scope != "project" ||
		updated.WorkspaceID != "ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc" {
		t.Errorf("config.updated = %+v, want the revision, scope, and workspace", updated)
	}
	if len(updated.Diagnostics) != 1 || updated.Diagnostics[0].Code != "config_parse_error" {
		t.Errorf("diagnostics = %+v, want the parse diagnostic", updated.Diagnostics)
	}
}

func TestTurnEventsCarryThePinnedConfigRevision(t *testing.T) {
	t.Parallel()

	const revision = "cfg_0123456789abcdef0123456789abcdef"
	const itemID = "msg_0192f3a0-7b1c-7d2e-8f3a-123456789abd"
	const executionID = "evt_0192f3a0-7b1c-7d2e-8f3a-123456789abe"

	started, err := protocol.DecodeEventData(protocol.EventExecutionStarted, protocol.EventVersion1,
		[]byte(`{"model":"fake","configRevision":"`+revision+`"}`))
	if err != nil {
		t.Fatalf("decode execution.started: %v", err)
	}
	if got := started.(*protocol.ExecutionStartedData).ConfigRevision; got != revision {
		t.Errorf("execution.started configRevision = %q, want %q", got, revision)
	}

	delivered, err := protocol.DecodeEventData(protocol.EventInboxDelivered, protocol.EventVersion1,
		[]byte(`{"itemID":"`+itemID+`","executionID":"`+executionID+`","configRevision":"`+revision+`"}`))
	if err != nil {
		t.Fatalf("decode inbox.delivered: %v", err)
	}
	if got := delivered.(*protocol.InboxDeliveredData).ConfigRevision; got != revision {
		t.Errorf("inbox.delivered configRevision = %q, want %q", got, revision)
	}
}
