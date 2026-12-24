package daemon_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/protocol"
)

// Removed revert routes are absent from the generated router: they cannot
// restore worktree files, clear legacy revert_json, or append revert events.
func TestRemovedRevertRoutesAreNotServed(t *testing.T) {
	t.Parallel()

	env := newSnapshotEnv(t, fake.New(fake.Step{Deltas: []string{"answer"}}))
	env.runTurn(t, "hello")
	if _, err := env.store.DB.ExecContext(t.Context(),
		`UPDATE sessions SET revert_json = ? WHERE id = ?`,
		`{"snapshotID":"legacy-snapshot"}`, env.session.ID); err != nil {
		t.Fatalf("seed legacy revert_json: %v", err)
	}
	trackedPath := env.session.Directory + "/tracked.txt"
	if err := os.WriteFile(trackedPath, []byte("user-edit\n"), 0o644); err != nil {
		t.Fatalf("write tracked.txt: %v", err)
	}
	watermark, err := env.store.Watermark(t.Context(), env.session.ID)
	if err != nil {
		t.Fatalf("Watermark: %v", err)
	}

	generated, err := protocol.NewServer(env.handler)
	if err != nil {
		t.Fatalf("protocol.NewServer: %v", err)
	}
	ts := httptest.NewServer(generated)
	t.Cleanup(ts.Close)

	base := ts.URL + "/api/v1/sessions/" + env.session.ID
	for _, tc := range []struct {
		method string
		url    string
	}{
		{http.MethodPost, base + "/revert/stage"},
		{http.MethodPost, base + "/revert/commit"},
		{http.MethodDelete, base + "/revert"},
	} {
		req, err := http.NewRequest(tc.method, tc.url,
			bytes.NewBufferString(`{"snapshotID":"snp_0192f3a0-7b1c-7d2e-8f3a-123456789abc"}`))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", tc.method, tc.url, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound && resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s %s = %d, want 404/405 for an unmounted revert route", tc.method, tc.url, resp.StatusCode)
		}
	}

	data, err := os.ReadFile(trackedPath)
	if err != nil || string(data) != "user-edit\n" {
		t.Errorf("tracked.txt after unmounted route calls = %q, %v; want untouched user edit", data, err)
	}
	afterWatermark, err := env.store.Watermark(t.Context(), env.session.ID)
	if err != nil || afterWatermark != watermark {
		t.Errorf("watermark after unmounted route calls = %d, %v; want %d", afterWatermark, err, watermark)
	}
	if _, err := env.store.StagedRevert(t.Context(), env.session.ID); err != nil {
		t.Errorf("legacy revert_json was modified by unmounted route calls: %v", err)
	}

	syncResp, err := ts.Client().Get(base + "/sync")
	if err != nil {
		t.Fatalf("GET sync: %v", err)
	}
	defer func() { _ = syncResp.Body.Close() }()
	rawSync, err := io.ReadAll(syncResp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(rawSync, &fields); err != nil {
		t.Fatalf("decode sync JSON: %v", err)
	}
	if _, ok := fields["revert"]; ok {
		t.Errorf("sync response still exposes staged revert state: %s", rawSync)
	}
}
