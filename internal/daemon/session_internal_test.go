package daemon

import (
	"testing"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

func TestToSessionCarriesTheSessionTreeFields(t *testing.T) {
	t.Parallel()

	child := toSession(&state.Session{
		ID:          "ses_child",
		WorkspaceID: "ws_one",
		ParentID:    "ses_parent",
		Directory:   "/work",
		Title:       "inspect",
		AgentID:     "build",
		Depth:       1,
		Status:      state.StatusIdle,
	})
	if parentID, ok := child.ParentID.Get(); !ok || parentID != "ses_parent" {
		t.Errorf("parentID = %v/%v, want ses_parent", parentID, ok)
	}
	if depth, ok := child.Depth.Get(); !ok || depth != 1 {
		t.Errorf("depth = %v/%v, want 1", depth, ok)
	}
	if agentID, ok := child.AgentID.Get(); !ok || agentID != "build" {
		t.Errorf("agentID = %v/%v, want build", agentID, ok)
	}

	root := toSession(&state.Session{
		ID: "ses_root", WorkspaceID: "ws_one", Directory: "/work", AgentID: "build", Status: state.StatusIdle,
	})
	if _, ok := root.ParentID.Get(); ok {
		t.Errorf("root parentID = %+v, want absent", root.ParentID)
	}
	if depth, ok := root.Depth.Get(); !ok || depth != 0 {
		t.Errorf("root depth = %v/%v, want an explicit 0", depth, ok)
	}
}

func TestToInboxItemNamesTheSubagentSource(t *testing.T) {
	t.Parallel()

	item := toInboxItem(&state.InboxItem{
		ID:         "msg_note",
		MessageID:  "msg_note",
		Delivery:   protocol.InboxDeliverySteer,
		State:      protocol.InboxStatePending,
		SourceType: "subagent",
		SourceID:   "ses_child",
	}, "")
	source, ok := item.Source.Get()
	if !ok || source.Type != "subagent" {
		t.Fatalf("source = %+v/%v, want a subagent source", source, ok)
	}
	if id, ok := source.SubagentID.Get(); !ok || id != "ses_child" {
		t.Errorf("subagentID = %v/%v, want ses_child", id, ok)
	}
	if _, ok := source.JobID.Get(); ok {
		t.Errorf("jobID = %+v, want absent for a subagent note", source.JobID)
	}
}
