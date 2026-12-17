package clientkit

import (
	"context"
	"net/http"
	"net/url"

	"github.com/ijkzen/artemis/protocol"
)

// The scheduled-task commands. Each mirrors one /api/v1/automations route;
// failures carry the server's typed *APIError.

// ListAutomations reads every scheduled task.
func (c *Connection) ListAutomations(ctx context.Context) (*protocol.AutomationList, error) {
	var out protocol.AutomationList
	if err := c.sendJSON(ctx, http.MethodGet, "/api/v1/automations", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateAutomation creates one scheduled task.
func (c *Connection) CreateAutomation(ctx context.Context, req *protocol.CreateAutomationRequest) (*protocol.Automation, error) {
	var out protocol.Automation
	if err := c.sendJSON(ctx, http.MethodPost, "/api/v1/automations", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpdateAutomation replaces one scheduled task's definition.
func (c *Connection) UpdateAutomation(ctx context.Context, id protocol.ID, req *protocol.UpdateAutomationRequest) (*protocol.Automation, error) {
	var out protocol.Automation
	path := "/api/v1/automations/" + url.PathEscape(string(id))
	if err := c.sendJSON(ctx, http.MethodPatch, path, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteAutomation deletes one scheduled task and its history.
func (c *Connection) DeleteAutomation(ctx context.Context, id protocol.ID) error {
	path := "/api/v1/automations/" + url.PathEscape(string(id))
	return c.sendJSON(ctx, http.MethodDelete, path, nil, nil)
}

// SetAutomationEnabled pauses or resumes one scheduled task.
func (c *Connection) SetAutomationEnabled(ctx context.Context, id protocol.ID, enabled bool) (*protocol.Automation, error) {
	var out protocol.Automation
	path := "/api/v1/automations/" + url.PathEscape(string(id)) + "/enabled"
	req := &protocol.SetAutomationEnabledRequest{Enabled: enabled}
	if err := c.sendJSON(ctx, http.MethodPost, path, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RestartAutomation restarts one failed scheduled task.
func (c *Connection) RestartAutomation(ctx context.Context, id protocol.ID) (*protocol.Automation, error) {
	var out protocol.Automation
	path := "/api/v1/automations/" + url.PathEscape(string(id)) + "/restart"
	if err := c.sendJSON(ctx, http.MethodPost, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RunAutomationNow dispatches an independent manual run.
func (c *Connection) RunAutomationNow(ctx context.Context, id protocol.ID) (*protocol.RunAutomationResponse, error) {
	var out protocol.RunAutomationResponse
	path := "/api/v1/automations/" + url.PathEscape(string(id)) + "/run"
	if err := c.sendJSON(ctx, http.MethodPost, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListAutomationRuns reads one scheduled task's run history.
func (c *Connection) ListAutomationRuns(ctx context.Context, id protocol.ID) (*protocol.AutomationRunList, error) {
	var out protocol.AutomationRunList
	path := "/api/v1/automations/" + url.PathEscape(string(id)) + "/runs"
	if err := c.sendJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteAutomationRun deletes one run history record.
func (c *Connection) DeleteAutomationRun(ctx context.Context, id protocol.ID, runID string) error {
	path := "/api/v1/automations/" + url.PathEscape(string(id)) + "/runs/" + url.PathEscape(runID)
	return c.sendJSON(ctx, http.MethodDelete, path, nil, nil)
}
