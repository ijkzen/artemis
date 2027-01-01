package daemon_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"testing"

	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/protocol"
)

func automationRequest(t *testing.T, client *http.Client, method, endpoint, token string, body any) (*http.Response, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode body: %v", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, endpoint, reader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, endpoint, err)
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	_ = resp.Body.Close()
	return resp, data
}

func TestAutomationAPIAndManualDispatch(t *testing.T) {
	t.Parallel()
	srv := startTestServer(t, daemon.Options{StateDir: t.TempDir(), Listen: "127.0.0.1:0"})
	client := testClient(t)
	base := srv.Endpoint() + "/api/v1"
	token := srv.LocalToken()

	root := t.TempDir()
	resp, body := automationRequest(t, client, http.MethodPost, base+"/workspaces", token,
		&protocol.CreateWorkspaceRequest{Root: protocol.NewOptString(root)})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create workspace = %d %s", resp.StatusCode, body)
	}
	var workspace protocol.Workspace
	if err := json.Unmarshal(body, &workspace); err != nil {
		t.Fatal(err)
	}

	// Create.
	resp, body = automationRequest(t, client, http.MethodPost, base+"/automations", token,
		map[string]any{
			"workspaceID": workspace.ID, "title": "Daily digest", "prompt": "Summarize changes",
			"cronExpr": "0 9 * * *", "recurring": true,
		})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create automation = %d %s", resp.StatusCode, body)
	}
	var created protocol.Automation
	if err := json.Unmarshal(body, &created); err != nil {
		t.Fatal(err)
	}
	if created.Title != "Daily digest" || created.LifecycleStatus != protocol.AutomationLifecycleStatusActive ||
		!created.Enabled || created.NextRunAt.IsSet() == false {
		t.Errorf("created = %+v", created)
	}

	// Invalid schedule is a 400.
	resp, body = automationRequest(t, client, http.MethodPost, base+"/automations", token,
		map[string]any{
			"workspaceID": workspace.ID, "title": "Bad", "prompt": "x",
			"cronExpr": "not a cron", "recurring": true,
		})
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("invalid cron status = %d %s", resp.StatusCode, body)
	}

	// List and get.
	resp, body = automationRequest(t, client, http.MethodGet, base+"/automations", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list = %d %s", resp.StatusCode, body)
	}
	var list protocol.AutomationList
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 || list.Items[0].ID != created.ID {
		t.Errorf("list = %+v", list)
	}

	// Update.
	resp, body = automationRequest(t, client, http.MethodPatch,
		base+"/automations/"+string(created.ID), token,
		map[string]any{
			"title": "Renamed", "prompt": "New prompt", "cronExpr": "0 9 * * 1-5",
			"recurring": true,
		})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("update = %d %s", resp.StatusCode, body)
	}
	var updated protocol.Automation
	if err := json.Unmarshal(body, &updated); err != nil {
		t.Fatal(err)
	}
	if updated.Title != "Renamed" || updated.CronExpr != "0 9 * * 1-5" {
		t.Errorf("updated = %+v", updated)
	}

	// Toggle pause/resume.
	resp, body = automationRequest(t, client, http.MethodPost,
		base+"/automations/"+string(created.ID)+"/enabled", token,
		map[string]any{"enabled": false})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("pause = %d %s", resp.StatusCode, body)
	}
	var paused protocol.Automation
	_ = json.Unmarshal(body, &paused)
	if paused.LifecycleStatus != protocol.AutomationLifecycleStatusPaused || paused.Enabled ||
		paused.NextRunAt.IsSet() {
		t.Errorf("paused = %+v", paused)
	}
	resp, body = automationRequest(t, client, http.MethodPost,
		base+"/automations/"+string(created.ID)+"/enabled", token,
		map[string]any{"enabled": true})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resume = %d %s", resp.StatusCode, body)
	}

	// Manual run dispatches immediately and makes a session with the prompt.
	resp, body = automationRequest(t, client, http.MethodPost,
		base+"/automations/"+string(created.ID)+"/run", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("run now = %d %s", resp.StatusCode, body)
	}
	var runResponse protocol.RunAutomationResponse
	if err := json.Unmarshal(body, &runResponse); err != nil {
		t.Fatal(err)
	}
	if runResponse.Status != protocol.RunAutomationResponseStatusQueued {
		t.Fatalf("run now = %+v", runResponse)
	}
	resp, body = automationRequest(t, client, http.MethodGet, base+"/sessions", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list sessions = %d %s", resp.StatusCode, body)
	}
	var sessions protocol.SessionList
	if err := json.Unmarshal(body, &sessions); err != nil {
		t.Fatal(err)
	}
	if len(sessions.Items) != 1 || sessions.Items[0].Title != "Renamed" {
		t.Fatalf("sessions after manual run = %+v", sessions)
	}
	sessionID := sessions.Items[0].ID
	resp, body = automationRequest(t, client, http.MethodGet,
		base+"/sessions/"+string(sessionID)+"/sync", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("sync = %d %s", resp.StatusCode, body)
	}
	if !bytes.Contains(body, []byte("New prompt")) {
		t.Errorf("session sync lacks the automation prompt: %s", body)
	}
	// A second run while the first is still active (the provider failed fast
	// or is running) either queues or reports duplicate; both are valid here.
	resp, body = automationRequest(t, client, http.MethodPost,
		base+"/automations/"+string(created.ID)+"/run", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("second run now = %d %s", resp.StatusCode, body)
	}

	// History and run deletion.
	resp, body = automationRequest(t, client, http.MethodGet,
		base+"/automations/"+string(created.ID)+"/runs", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("runs = %d %s", resp.StatusCode, body)
	}
	var runs protocol.AutomationRunList
	if err := json.Unmarshal(body, &runs); err != nil {
		t.Fatal(err)
	}
	if len(runs.Items) == 0 {
		t.Fatalf("no run history: %s", body)
	}
	resp, _ = automationRequest(t, client, http.MethodDelete,
		base+"/automations/"+string(created.ID)+"/runs/"+runs.Items[0].RunID, token, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("delete run = %d", resp.StatusCode)
	}

	// Delete the task; a missing task is 404.
	resp, _ = automationRequest(t, client, http.MethodDelete,
		base+"/automations/"+string(created.ID), token, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("delete = %d", resp.StatusCode)
	}
	resp, body = automationRequest(t, client, http.MethodGet,
		base+"/automations/"+string(created.ID), token, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("get after delete = %d %s", resp.StatusCode, body)
	}
	_ = os.ErrNotExist
}
