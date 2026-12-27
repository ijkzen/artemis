package clientcore_test

import (
	"testing"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/protocol"
)

// TestSettingsInvalidationEventsAdvanceOnlyTheirStamps proves sessionless
// invalidation events are not dropped by the sessionless guard: each reaches
// its own stamp, calls core.changed so shells repaint, and leaves unrelated
// domain stamps alone.
func TestSettingsInvalidationEventsAdvanceOnlyTheirStamps(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	core, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	if server.DevicesStamp() != 0 || server.CredentialsStamp() != 0 || server.AutomationsStamp() != 0 {
		t.Fatalf("settings stamps started nonzero: dev=%d cred=%d auto=%d",
			server.DevicesStamp(), server.CredentialsStamp(), server.AutomationsStamp())
	}

	revBefore := core.Revision()
	fake.publish(controlEvent(protocol.EventDevicesChanged, protocol.DevicesChangedData{DeviceID: "dev_1"}, ""))
	awaitCore(t, func() bool { return server.DevicesStamp() == 1 }, "devices stamp to advance")
	if core.Revision() <= revBefore {
		t.Error("devices.changed did not bump core revision to repaint open settings")
	}
	if server.CredentialsStamp() != 0 || server.ConfigStamp() != 0 {
		t.Errorf("devices.changed touched other domain stamps: cred=%d cfg=%d",
			server.CredentialsStamp(), server.ConfigStamp())
	}

	fake.publish(controlEvent(protocol.EventCredentialsChanged,
		protocol.CredentialsChangedData{Scope: "providers", ID: "openai"}, ""))
	awaitCore(t, func() bool { return server.CredentialsStamp() == 1 }, "credentials stamp to advance")

	fake.publish(controlEvent(protocol.EventAutomationsChanged, protocol.AutomationsChangedData{}, ""))
	awaitCore(t, func() bool { return server.AutomationsStamp() == 1 }, "automations stamp to advance")

	fake.publish(controlEvent(protocol.EventConfigUpdated,
		protocol.ConfigUpdatedData{Revision: "cfg_live", Scope: "global"}, ""))
	awaitCore(t, func() bool { return server.ConfigStamp() == 1 }, "config stamp to advance")
}

// TestWorkspaceStampAdvancesOnCoarseLifecycleOnly proves workspace overview
// refetch triggers on session/job/execution counts and never on token-stream
// deltas, so an active agent turn cannot turn live counters into per-frame
// GET /overview storms.
func TestWorkspaceStampAdvancesOnCoarseLifecycleOnly(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	before := server.WorkspaceStamp()
	fake.publish(controlEvent(protocol.EventToolProgress,
		protocol.ToolProgressData{ToolCallID: "call_1", Tool: "bash"}, protocol.ID(testSession)))
	fake.publish(controlEvent(protocol.EventMessageDelta,
		protocol.MessageDeltaData{}, protocol.ID(testSession)))
	// A coarse execution event after those deltas must bump the stamp once,
	// proving the earlier deltas had arrived (were reduced) without bumping.
	fake.publish(controlEvent(protocol.EventExecutionStarted,
		protocol.ExecutionStartedData{}, protocol.ID(testSession)))
	awaitCore(t, func() bool { return server.WorkspaceStamp() == before+1 },
		"workspace stamp to advance only on the coarse execution event")
}

// TestFeedOutageAndRecoveryInvalidatesSettingsStamps proves the reconnect
// guarantee: transient invalidations missed during an SSE outage are not
// replayed, so reaching StateLive from a lost state bumps every settings
// stamp once and forces open pages to refetch.
func TestFeedOutageAndRecoveryInvalidatesSettingsStamps(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	core, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	devBefore := server.DevicesStamp()
	cfgBefore := server.ConfigStamp()
	autoBefore := server.AutomationsStamp()
	credBefore := server.CredentialsStamp()

	fake.failEverything()
	awaitCore(t, func() bool {
		return hasKind(core.Attention(), clientcore.AttentionConnectionLost)
	}, "the outage to lose the connection")
	fake.recover()
	awaitCore(t, func() bool {
		return server.DevicesStamp() > devBefore &&
			server.ConfigStamp() > cfgBefore &&
			server.AutomationsStamp() > autoBefore &&
			server.CredentialsStamp() > credBefore
	}, "recovery to invalidate all settings stamps")
}
