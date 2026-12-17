package clientcore

import (
	"context"
	"time"

	"github.com/ijkzen/artemis/protocol"
)

// Automation-facing aliases let both shells read scheduled tasks through
// clientcore without importing protocol (ADR-0007).
type (
	// Automation is one scheduled task.
	Automation = protocol.Automation
	// AutomationRun is one run history record.
	AutomationRun = protocol.AutomationRun
)

// AutomationScheduleRule is the UI's schedule rule draft, converted to the
// wire shape by the core.
type AutomationScheduleRule struct {
	Unit        string
	Interval    int
	Hour        int
	Minute      int
	AnchorAt    int64
	Weekdays    []int
	MonthDays   []int
	Months      []int
	MonthlyMode string
}

// AutomationInput is one create or update submission. WorkspaceID is used by
// CreateAutomation only.
type AutomationInput struct {
	WorkspaceID  string
	Title        string
	Prompt       string
	CronExpr     string
	Model        string
	Recurring    bool
	MaxRuns      *int64
	EndAt        *int64
	ScheduleRule *AutomationScheduleRule
}

func toProtocolScheduleRule(rule *AutomationScheduleRule) *protocol.AutomationScheduleRule {
	if rule == nil {
		return nil
	}
	out := &protocol.AutomationScheduleRule{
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

// ListAutomations reads every scheduled task on the server.
func (s *ServerCore) ListAutomations(ctx context.Context) ([]Automation, error) {
	list, err := s.Connection().ListAutomations(ctx)
	if err != nil {
		return nil, err
	}
	return append([]Automation(nil), list.Items...), nil
}

// CreateAutomation creates one scheduled task.
func (s *ServerCore) CreateAutomation(ctx context.Context, in AutomationInput) (*Automation, error) {
	req := &protocol.CreateAutomationRequest{
		WorkspaceID: protocol.ID(in.WorkspaceID),
		Title:       in.Title,
		Prompt:      in.Prompt,
		CronExpr:    in.CronExpr,
		Recurring:   in.Recurring,
		Model:       protocol.NewOptString(in.Model),
	}
	if in.MaxRuns != nil {
		req.MaxRuns = protocol.NewOptInt64(*in.MaxRuns)
	}
	if in.EndAt != nil {
		req.EndAt = protocol.NewOptInt64(*in.EndAt)
	}
	if in.ScheduleRule != nil {
		req.ScheduleRule = protocol.NewOptAutomationScheduleRule(*toProtocolScheduleRule(in.ScheduleRule))
	}
	return s.Connection().CreateAutomation(ctx, req)
}

// UpdateAutomation replaces one scheduled task's definition.
func (s *ServerCore) UpdateAutomation(ctx context.Context, id string, in AutomationInput) (*Automation, error) {
	req := &protocol.UpdateAutomationRequest{
		Title:     in.Title,
		Prompt:    in.Prompt,
		CronExpr:  in.CronExpr,
		Recurring: in.Recurring,
		Model:     protocol.NewOptString(in.Model),
	}
	if in.MaxRuns != nil {
		req.MaxRuns = protocol.NewOptInt64(*in.MaxRuns)
	}
	if in.EndAt != nil {
		req.EndAt = protocol.NewOptInt64(*in.EndAt)
	}
	if in.ScheduleRule != nil {
		req.ScheduleRule = protocol.NewOptAutomationScheduleRule(*toProtocolScheduleRule(in.ScheduleRule))
	}
	return s.Connection().UpdateAutomation(ctx, protocol.ID(id), req)
}

// DeleteAutomation deletes one scheduled task.
func (s *ServerCore) DeleteAutomation(ctx context.Context, id string) error {
	return s.Connection().DeleteAutomation(ctx, protocol.ID(id))
}

// SetAutomationEnabled pauses or resumes one scheduled task.
func (s *ServerCore) SetAutomationEnabled(ctx context.Context, id string, enabled bool) (*Automation, error) {
	return s.Connection().SetAutomationEnabled(ctx, protocol.ID(id), enabled)
}

// RestartAutomation restarts one failed scheduled task.
func (s *ServerCore) RestartAutomation(ctx context.Context, id string) (*Automation, error) {
	return s.Connection().RestartAutomation(ctx, protocol.ID(id))
}

// RunAutomationNow dispatches a manual run and reports "queued" or
// "duplicate".
func (s *ServerCore) RunAutomationNow(ctx context.Context, id string) (string, error) {
	result, err := s.Connection().RunAutomationNow(ctx, protocol.ID(id))
	if err != nil {
		return "", err
	}
	return string(result.Status), nil
}

// ListAutomationRuns reads one scheduled task's run history.
func (s *ServerCore) ListAutomationRuns(ctx context.Context, id string) ([]AutomationRun, error) {
	list, err := s.Connection().ListAutomationRuns(ctx, protocol.ID(id))
	if err != nil {
		return nil, err
	}
	return append([]AutomationRun(nil), list.Items...), nil
}

// DeleteAutomationRun deletes one run history record.
func (s *ServerCore) DeleteAutomationRun(ctx context.Context, id, runID string) error {
	return s.Connection().DeleteAutomationRun(ctx, protocol.ID(id), runID)
}

// AutomationNow is the Unix millisecond clock automations compute against.
func AutomationNow() int64 { return time.Now().UnixMilli() }
