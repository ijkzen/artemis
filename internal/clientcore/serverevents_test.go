package clientcore_test

import (
	"testing"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/protocol"
)

// TestServerScopedEventsFeedStamps proves the server-scoped feed events —
// no session attached — feed the marks the shells and the settings pages
// read: the config revision, the MCP activity stamp, and the restart time.
// No projection touches them, and the marks keep their newest value.
func TestServerScopedEventsFeedStamps(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	if server.ConfigRevision() != "" || server.MCPStamp() != 0 || server.RestartedAt() != 0 {
		t.Fatalf("the marks started nonzero: revision %q stamp %d restarted %d",
			server.ConfigRevision(), server.MCPStamp(), server.RestartedAt())
	}

	fake.publish(controlEvent(protocol.EventConfigUpdated,
		protocol.ConfigUpdatedData{Revision: "cfg_2", Scope: "global"}, ""))
	fake.publish(controlEvent(protocol.EventMCPStatus,
		protocol.MCPStatusData{Server: "docs", WorkspaceID: testWorkspace, State: "ready", ToolCount: 2}, ""))
	fake.publish(controlEvent(protocol.EventMCPToolsChanged,
		protocol.MCPToolsChangedData{Server: "docs", Added: []string{"grep"}}, ""))
	fake.publish(controlEvent(protocol.EventServerRestarted, protocol.ServerRestartedData{}, ""))

	awaitCore(t, func() bool {
		return server.ConfigRevision() == "cfg_2" && server.MCPStamp() == 2 && server.RestartedAt() == 1
	}, "the server-scoped marks to land")

	// Each MCP event advances the stamp; the revision keeps the newest and
	// the restart keeps its time.
	fake.publish(controlEvent(protocol.EventMCPResourcesChanged,
		protocol.MCPResourcesChangedData{Server: "docs"}, ""))
	awaitCore(t, func() bool {
		return server.MCPStamp() == 3 && server.ConfigRevision() == "cfg_2" && server.RestartedAt() == 1
	}, "the second MCP event to advance the stamp")
	_ = clientcore.SessionProjection{}
}
