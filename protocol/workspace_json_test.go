package protocol_test

import (
	"encoding/json"
	"testing"

	"github.com/go-faster/jx"

	"github.com/ijkzen/artemis/protocol"
)

// TestWorkspaceEventDataStandardJSONMatchesWire protects the server's event
// payload path (encoding/json.Marshal of EventData values) and client
// DecodeEventData: both with Model set and unset must round-trip, and older
// JSON without `model` must still decode.
func TestWorkspaceEventDataStandardJSONMatchesWire(t *testing.T) {
	t.Parallel()
	base := protocol.Workspace{
		ID: "ws_1", Root: "/repo", Name: "repo", Revision: 1, Created: 1,
		Roots: []protocol.WorkspaceRoot{
			{Root: "/extra", IsPrimary: false},
			{Root: "/repo", IsPrimary: true},
		},
		PrimaryRootStatus: protocol.NewOptWorkspacePrimaryRootStatus(protocol.WorkspacePrimaryRootStatusAvailable),
		NameOverridden:    protocol.NewOptBool(false),
	}
	for _, model := range []string{"", "provider/model#high"} {
		w := base
		if model != "" {
			w.Model = protocol.NewOptString(model)
		}
		createdRaw, err := json.Marshal(protocol.WorkspaceCreatedData{Workspace: w})
		if err != nil {
			t.Fatalf("json.Marshal WorkspaceCreatedData: %v", err)
		}
		decodedC, err := protocol.DecodeEventData(protocol.EventWorkspaceCreated, protocol.EventVersion1, createdRaw)
		if err != nil {
			t.Fatalf("DecodeEventData created after json.Marshal (model %q): %v (json %s)", model, err, createdRaw)
		}
		if got := decodedC.(*protocol.WorkspaceCreatedData).Workspace; len(got.Roots) != 2 || got.Roots[0].Root != "/extra" || !got.Roots[1].IsPrimary || got.PrimaryRootStatus.Or("") != protocol.WorkspacePrimaryRootStatusAvailable {
			t.Errorf("created round trip roots/status lost: %+v", got.Roots)
		}
		if got := decodedC.(*protocol.WorkspaceCreatedData).Workspace; got.Model.Or("") != model || got.Root != w.Root {
			t.Errorf("created round trip workspace = %+v, want model %q", got, model)
		}

		updatedRaw, err := json.Marshal(protocol.WorkspaceUpdatedData{Workspace: w})
		if err != nil {
			t.Fatalf("json.Marshal WorkspaceUpdatedData: %v", err)
		}
		decodedU, err := protocol.DecodeEventData(protocol.EventWorkspaceUpdated, protocol.EventVersion1, updatedRaw)
		if err != nil {
			t.Fatalf("DecodeEventData updated after json.Marshal (model %q): %v (json %s)", model, err, updatedRaw)
		}
		if got := decodedU.(*protocol.WorkspaceUpdatedData).Workspace; got.Model.Or("") != model || got.Root != w.Root {
			t.Errorf("updated round trip workspace = %+v, want model %q", got, model)
		}
	}

	// Legacy JSON with no `model` field still decodes.
	const innerLegacy = `{"id":"ws_1","root":"/repo","name":"repo","revision":1,"created":1}`
	legacy := `{"workspace":` + innerLegacy + `}`
	var decoded protocol.WorkspaceUpdatedData
	if err := json.Unmarshal([]byte(legacy), &decoded); err != nil {
		t.Fatalf("standard json.Unmarshal legacy workspace.updated: %v", err)
	}
	if decoded.Workspace.Model.Or("") != "" {
		t.Errorf("legacy workspace model = %q, want empty", decoded.Workspace.Model.Or(""))
	}
	var wireCheck protocol.Workspace
	if err := wireCheck.Decode(jx.DecodeBytes([]byte(innerLegacy))); err != nil || wireCheck.Model.Or("") != "" {
		t.Errorf("wire Decode legacy workspace = %+v (%v)", wireCheck, err)
	}
}
