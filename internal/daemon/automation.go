package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/automation"
	"github.com/ijkzen/artemis/internal/catalog"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// WithAutomations attaches the scheduled-task service.
func WithAutomations(service *automation.Service) HandlerOption {
	return func(h *Handler) { h.automations = service }
}

// automationDispatcher admits a scheduled task's prompt as a fresh session in
// the task's workspace and wakes the runtime.
type automationDispatcher struct {
	store   *state.Store
	runtime *agent.Runtime
	logger  *slog.Logger
}

// DispatchAutomation creates the run's session, pins its model, admits the
// task prompt, and wakes the runtime.
func (d automationDispatcher) DispatchAutomation(ctx context.Context, task state.Automation, _ state.AutomationRun) (string, error) {
	if d.runtime != nil && !d.runtime.Accepting() {
		return "", errors.New("the server is shutting down")
	}
	session, err := d.store.CreateSession(ctx, task.WorkspaceID, task.Title)
	if err != nil {
		return "", fmt.Errorf("create session: %w", err)
	}
	if task.Model != "" {
		if _, err := d.store.SetSessionModel(ctx, session.ID, task.Model); err != nil {
			return "", fmt.Errorf("set session model: %w", err)
		}
	}
	limit := state.DefaultInboxLimit
	if d.runtime != nil {
		limit = d.runtime.InboxLimit()
	}
	if _, _, err := d.store.AdmitPrompt(ctx, session.ID, state.Prompt{
		ClientID: protocol.NewID(protocol.PrefixMessage),
		Text:     task.Prompt,
		Delivery: protocol.InboxDeliveryQueue,
	}, limit); err != nil {
		// Best effort cleanup: the run failed, so no empty session should
		// linger in the sidebar.
		_ = d.store.DeleteSession(ctx, session.ID)
		return "", fmt.Errorf("admit prompt: %w", err)
	}
	if d.runtime != nil {
		d.runtime.Wake(ctx, session.ID, task.WorkspaceID)
	}
	return session.ID, nil
}

// toAutomation maps one stored task to the wire schema.
func toAutomation(a *state.Automation) (*protocol.Automation, error) {
	rule, err := automation.ParseRule(a.ScheduleRuleJSON)
	if err != nil {
		return nil, err
	}
	out := &protocol.Automation{
		ID:               protocol.ID(a.ID),
		WorkspaceID:      protocol.ID(a.WorkspaceID),
		Title:            a.Title,
		Prompt:           a.Prompt,
		CronExpr:         a.CronExpr,
		Model:            a.Model,
		Recurring:        a.Recurring,
		Enabled:          a.Enabled,
		LifecycleStatus:  protocol.AutomationLifecycleStatus(a.LifecycleStatus),
		RunCount:         a.RunCount,
		DispatchStatus:   protocol.AutomationDispatchStatus(a.DispatchStatus),
		DispatchAttempts: a.DispatchAttempts,
		Created:          a.CreatedMs,
		Updated:          a.UpdatedMs,
	}
	if rule != nil {
		out.ScheduleRule = protocol.NewOptAutomationScheduleRule(toScheduleRule(rule))
	}
	if a.MaxRuns != nil {
		out.MaxRuns = protocol.NewOptInt64(*a.MaxRuns)
	}
	if a.EndAt != nil {
		out.EndAt = protocol.NewOptInt64(*a.EndAt)
	}
	if a.NextRunAt != nil {
		out.NextRunAt = protocol.NewOptInt64(*a.NextRunAt)
	}
	if a.LastRunAt != nil {
		out.LastRunAt = protocol.NewOptInt64(*a.LastRunAt)
	}
	if a.RetryAt != nil {
		out.RetryAt = protocol.NewOptInt64(*a.RetryAt)
	}
	if a.LastError != "" {
		out.LastError = protocol.NewOptString(a.LastError)
	}
	return out, nil
}

func toScheduleRule(rule *automation.ScheduleRule) protocol.AutomationScheduleRule {
	out := protocol.AutomationScheduleRule{
		Unit:      protocol.AutomationScheduleRuleUnit(rule.Unit),
		Interval:  rule.Interval,
		Hour:      rule.Hour,
		Minute:    rule.Minute,
		AnchorAt:  rule.AnchorAt,
		Weekdays:  append([]int{}, rule.Weekdays...),
		MonthDays: append([]int{}, rule.MonthDays...),
		Months:    append([]int{}, rule.Months...),
	}
	if rule.MonthlyMode != "" {
		out.MonthlyMode = protocol.NewOptAutomationScheduleRuleMonthlyMode(
			protocol.AutomationScheduleRuleMonthlyMode(rule.MonthlyMode))
	}
	return out
}

func toAutomationRun(run *state.AutomationRun) protocol.AutomationRun {
	out := protocol.AutomationRun{
		RunID:          run.RunID,
		AutomationID:   protocol.ID(run.AutomationID),
		WorkspaceID:    protocol.ID(run.WorkspaceID),
		Trigger:        protocol.AutomationRunTrigger(run.Trigger),
		DispatchStatus: protocol.AutomationRunDispatchStatus(run.DispatchStatus),
		Attempts:       run.Attempts,
		Created:        run.CreatedMs,
		Updated:        run.UpdatedMs,
	}
	if run.ScheduledAt != nil {
		out.ScheduledAt = protocol.NewOptInt64(*run.ScheduledAt)
	}
	if run.Outcome != "" {
		out.Outcome = protocol.NewOptAutomationRunOutcome(protocol.AutomationRunOutcome(run.Outcome))
	}
	if run.SessionID != nil && *run.SessionID != "" {
		out.SessionID = protocol.NewOptID(protocol.ID(*run.SessionID))
	}
	if run.Error != "" {
		out.Error = protocol.NewOptString(run.Error)
	}
	return out
}

func automationScheduleRuleFromProtocol(rule *protocol.AutomationScheduleRule) *automation.ScheduleRule {
	if rule == nil {
		return nil
	}
	out := &automation.ScheduleRule{
		Unit:      string(rule.Unit),
		Interval:  rule.Interval,
		Hour:      rule.Hour,
		Minute:    rule.Minute,
		AnchorAt:  rule.AnchorAt,
		Weekdays:  append([]int(nil), rule.Weekdays...),
		MonthDays: append([]int(nil), rule.MonthDays...),
		Months:    append([]int(nil), rule.Months...),
	}
	if mode, ok := rule.MonthlyMode.Get(); ok {
		out.MonthlyMode = string(mode)
	}
	return out
}

func ptrInt64(opt protocol.OptInt64) *int64 {
	if value, ok := opt.Get(); ok {
		return &value
	}
	return nil
}

func (h *Handler) automationService() (*automation.Service, error) {
	if h.automations == nil {
		return nil, apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
			"automations_unavailable", "scheduled tasks are not available in this build")
	}
	return h.automations, nil
}

func (h *Handler) validateAutomationModel(ctx context.Context, workspaceID, model string) error {
	model = strings.TrimSpace(model)
	if model == "" {
		return nil
	}
	ref, err := catalog.ParseReference(model)
	if err != nil {
		return apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_model_reference", "model must be provider/model#variant")
	}
	if h.models == nil {
		return nil
	}
	if _, _, err := h.models.Lookup(ctx, workspaceID, ref); err != nil {
		var catalogErr *catalog.Error
		if errors.As(err, &catalogErr) {
			return apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
				"model_unavailable", catalogErr.Message)
		}
		return apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"model_unavailable", "model is unavailable")
	}
	return nil
}

func mapAutomationError(err error, notFoundCode, notFoundMessage string) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, state.ErrNotFound):
		return apierr.New(http.StatusNotFound, apierr.TypeNotFound, notFoundCode, notFoundMessage)
	case errors.Is(err, state.ErrAutomationLimit):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"automation_limit_reached", "a server keeps at most 20 scheduled tasks")
	case errors.Is(err, automation.ErrInvalidSchedule), errors.Is(err, automation.ErrInvalidInput):
		return apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_request", err.Error())
	case errors.Is(err, automation.ErrInvalidState):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"invalid_state", err.Error())
	case errors.Is(err, automation.ErrDispatchFailed):
		return apierr.New(http.StatusBadGateway, apierr.TypeUnavailable,
			"dispatch_failed", err.Error())
	}
	return err
}

// ListAutomations implements GET /api/v1/automations.
func (h *Handler) ListAutomations(ctx context.Context) (*protocol.AutomationList, error) {
	service, err := h.automationService()
	if err != nil {
		return nil, err
	}
	list, err := service.List(ctx)
	if err != nil {
		return nil, mapAutomationError(err, "automation_not_found", "scheduled task not found")
	}
	out := &protocol.AutomationList{Items: make([]protocol.Automation, 0, len(list))}
	for i := range list {
		item, err := toAutomation(&list[i])
		if err != nil {
			return nil, err
		}
		out.Items = append(out.Items, *item)
	}
	return out, nil
}

// CreateAutomation implements POST /api/v1/automations.
func (h *Handler) CreateAutomation(ctx context.Context, req *protocol.CreateAutomationRequest) (*protocol.Automation, error) {
	service, err := h.automationService()
	if err != nil {
		return nil, err
	}
	workspaceID := string(req.WorkspaceID)
	if err := h.validateAutomationModel(ctx, workspaceID, req.Model.Or("")); err != nil {
		return nil, err
	}
	var rule *automation.ScheduleRule
	if value, ok := req.ScheduleRule.Get(); ok {
		rule = automationScheduleRuleFromProtocol(&value)
	}
	created, err := service.Create(ctx, automation.CreateInput{
		WorkspaceID:  workspaceID,
		Title:        req.Title,
		Prompt:       req.Prompt,
		CronExpr:     req.CronExpr,
		Model:        req.Model.Or(""),
		Recurring:    req.Recurring,
		MaxRuns:      ptrInt64(req.MaxRuns),
		EndAt:        ptrInt64(req.EndAt),
		ScheduleRule: rule,
	})
	if err != nil {
		if errors.Is(err, state.ErrNotFound) {
			return nil, apierr.New(http.StatusNotFound, apierr.TypeNotFound,
				"workspace_not_found", "workspace not found")
		}
		return nil, mapAutomationError(err, "automation_not_found", "scheduled task not found")
	}
	return toAutomation(created)
}

// GetAutomation implements GET /api/v1/automations/{id}.
func (h *Handler) GetAutomation(ctx context.Context, params protocol.GetAutomationParams) (*protocol.Automation, error) {
	service, err := h.automationService()
	if err != nil {
		return nil, err
	}
	task, err := service.Get(ctx, string(params.ID))
	if err != nil {
		return nil, mapAutomationError(err, "automation_not_found", "scheduled task not found")
	}
	return toAutomation(task)
}

// UpdateAutomation implements PATCH /api/v1/automations/{id}.
func (h *Handler) UpdateAutomation(ctx context.Context, req *protocol.UpdateAutomationRequest, params protocol.UpdateAutomationParams) (*protocol.Automation, error) {
	service, err := h.automationService()
	if err != nil {
		return nil, err
	}
	id := string(params.ID)
	existing, err := service.Get(ctx, id)
	if err != nil {
		return nil, mapAutomationError(err, "automation_not_found", "scheduled task not found")
	}
	model := req.Model.Or("")
	if err := h.validateAutomationModel(ctx, existing.WorkspaceID, model); err != nil {
		return nil, err
	}
	var rule *automation.ScheduleRule
	if value, ok := req.ScheduleRule.Get(); ok {
		rule = automationScheduleRuleFromProtocol(&value)
	}
	updated, err := service.Update(ctx, id, automation.UpdateInput{
		Title:        req.Title,
		Prompt:       req.Prompt,
		CronExpr:     req.CronExpr,
		Model:        model,
		Recurring:    req.Recurring,
		MaxRuns:      ptrInt64(req.MaxRuns),
		EndAt:        ptrInt64(req.EndAt),
		ScheduleRule: rule,
	})
	if err != nil {
		return nil, mapAutomationError(err, "automation_not_found", "scheduled task not found")
	}
	return toAutomation(updated)
}

// DeleteAutomation implements DELETE /api/v1/automations/{id}.
func (h *Handler) DeleteAutomation(ctx context.Context, params protocol.DeleteAutomationParams) error {
	service, err := h.automationService()
	if err != nil {
		return err
	}
	if err := service.Delete(ctx, string(params.ID)); err != nil {
		return mapAutomationError(err, "automation_not_found", "scheduled task not found")
	}
	return nil
}

// SetAutomationEnabled implements POST /api/v1/automations/{id}/enabled.
func (h *Handler) SetAutomationEnabled(ctx context.Context, req *protocol.SetAutomationEnabledRequest, params protocol.SetAutomationEnabledParams) (*protocol.Automation, error) {
	service, err := h.automationService()
	if err != nil {
		return nil, err
	}
	task, err := service.SetEnabled(ctx, string(params.ID), req.Enabled)
	if err != nil {
		return nil, mapAutomationError(err, "automation_not_found", "scheduled task not found")
	}
	return toAutomation(task)
}

// RestartAutomation implements POST /api/v1/automations/{id}/restart.
func (h *Handler) RestartAutomation(ctx context.Context, params protocol.RestartAutomationParams) (*protocol.Automation, error) {
	service, err := h.automationService()
	if err != nil {
		return nil, err
	}
	task, err := service.Restart(ctx, string(params.ID))
	if err != nil {
		return nil, mapAutomationError(err, "automation_not_found", "scheduled task not found")
	}
	return toAutomation(task)
}

// RunAutomationNow implements POST /api/v1/automations/{id}/run.
func (h *Handler) RunAutomationNow(ctx context.Context, params protocol.RunAutomationNowParams) (*protocol.RunAutomationResponse, error) {
	service, err := h.automationService()
	if err != nil {
		return nil, err
	}
	result, err := service.RunNow(ctx, string(params.ID))
	if err != nil {
		return nil, mapAutomationError(err, "automation_not_found", "scheduled task not found")
	}
	out := &protocol.RunAutomationResponse{
		Status: protocol.RunAutomationResponseStatusDuplicate,
	}
	if result.Status == "queued" {
		out.Status = protocol.RunAutomationResponseStatusQueued
		if result.Run != nil {
			out.Run = protocol.NewOptAutomationRun(toAutomationRun(result.Run))
		}
	}
	return out, nil
}

// ListAutomationRuns implements GET /api/v1/automations/{id}/runs.
func (h *Handler) ListAutomationRuns(ctx context.Context, params protocol.ListAutomationRunsParams) (*protocol.AutomationRunList, error) {
	service, err := h.automationService()
	if err != nil {
		return nil, err
	}
	runs, err := service.ListRuns(ctx, string(params.ID))
	if err != nil {
		return nil, mapAutomationError(err, "automation_not_found", "scheduled task not found")
	}
	out := &protocol.AutomationRunList{Items: make([]protocol.AutomationRun, 0, len(runs))}
	for i := range runs {
		out.Items = append(out.Items, toAutomationRun(&runs[i]))
	}
	return out, nil
}

// DeleteAutomationRun implements DELETE /api/v1/automations/{id}/runs/{runID}.
func (h *Handler) DeleteAutomationRun(ctx context.Context, params protocol.DeleteAutomationRunParams) error {
	service, err := h.automationService()
	if err != nil {
		return err
	}
	if err := service.DeleteRun(ctx, string(params.ID), params.RunID); err != nil {
		if errors.Is(err, state.ErrNotFound) {
			// Distinguish a missing task from a missing run for the caller.
			if _, getErr := service.Get(ctx, string(params.ID)); getErr != nil {
				return mapAutomationError(getErr, "automation_not_found", "scheduled task not found")
			}
			return apierr.New(http.StatusNotFound, apierr.TypeNotFound, "run_not_found", "run not found")
		}
		return mapAutomationError(err, "automation_not_found", "scheduled task not found")
	}
	return nil
}
