package daemon

import (
	"errors"
	"net/http"
	"testing"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/state"
)

// TestRevertErrorMapping pins the wire status and code of every revert guard.
// The runtime tests prove which sentinel each condition produces; this test
// proves the API turns them into the documented 409s.
func TestRevertErrorMapping(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"busy", agent.ErrSessionBusy, http.StatusConflict, "busy"},
		{"crossing compaction", agent.ErrRevertCrossesCompaction, http.StatusConflict, "crossing_compaction"},
		{"active children", agent.ErrActiveChildren, http.StatusConflict, "active_children"},
		{"different stage", agent.ErrRevertStaged, http.StatusConflict, "revert_staged"},
		{"not staged", agent.ErrRevertNotStaged, http.StatusConflict, "revert_not_staged"},
		{"disabled", agent.ErrSnapshotsDisabled, http.StatusConflict, "snapshots_disabled"},
		{"unknown snapshot", agent.ErrSnapshotNotFound, http.StatusNotFound, "snapshot_not_found"},
		{"missing session", state.ErrNotFound, http.StatusNotFound, "session_not_found"},
	}
	handler := &Handler{}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			var api *apierr.Error
			if !errors.As(handler.revertError(test.err), &api) {
				t.Fatalf("revertError(%v) is not an API error", test.err)
			}
			if api.Status != test.status || api.Code != test.code {
				t.Errorf("revertError(%v) = %d %s, want %d %s",
					test.err, api.Status, api.Code, test.status, test.code)
			}
		})
	}
}
