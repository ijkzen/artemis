package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/ijkzen/artemis/protocol"
)

// Automation lifecycle and dispatch statuses. They mirror the protocol
// schema and the scheduler's state machine.
const (
	AutomationActive    = "active"
	AutomationPaused    = "paused"
	AutomationCompleted = "completed"
	AutomationFailed    = "failed"

	AutomationDispatchIdle             = "idle"
	AutomationDispatchClaimed          = "claimed"
	AutomationDispatchDispatched       = "dispatched"
	AutomationDispatchFailedToDispatch = "failed_to_dispatch"

	AutomationRunTriggerSchedule = "schedule"
	AutomationRunTriggerManual   = "manual"

	AutomationRunOutcomeRunning   = "running"
	AutomationRunOutcomeSucceeded = "succeeded"
	AutomationRunOutcomeFailed    = "failed"
	AutomationRunOutcomeStopped   = "stopped"
)

// MaxAutomations is the number of scheduled tasks one server keeps.
const MaxAutomations = 20

// ErrAutomationLimit reports that the automation create limit is reached.
var ErrAutomationLimit = errors.New("state: automation limit reached")

// Automation is one durable scheduled task. ScheduleRuleJSON is the nullable
// authoritative custom repeat rule, stored as its JSON object.
type Automation struct {
	ID               string
	WorkspaceID      string
	TargetSessionID  string
	Title            string
	Prompt           string
	CronExpr         string
	ScheduleRuleJSON string
	Model            string
	Recurring        bool
	MaxRuns          *int64
	EndAt            *int64
	Enabled          bool
	LifecycleStatus  string
	RunCount         int64
	NextRunAt        *int64
	LastRunAt        *int64
	DispatchStatus   string
	DispatchAttempts int64
	RetryAt          *int64
	LastError        string
	CreatedMs        int64
	UpdatedMs        int64
}

// AutomationRun is one scheduled or manual trigger in a task's history.
type AutomationRun struct {
	RunID          string
	AutomationID   string
	WorkspaceID    string
	Trigger        string
	ScheduledAt    *int64
	DispatchStatus string
	Outcome        string
	SessionID      *string
	Error          string
	Attempts       int64
	CreatedMs      int64
	UpdatedMs      int64
}

const automationSelect = `
	SELECT id, workspace_id, COALESCE(target_session_id, ''), title, prompt, cron_expr,
	       COALESCE(schedule_rule_json, ''), model, recurring, max_runs, end_at,
	       enabled, lifecycle_status, run_count, next_run_at, last_run_at,
	       dispatch_status, dispatch_attempts, retry_at, last_error,
	       created_ms, updated_ms
	FROM automations`

const automationRunSelect = `
	SELECT run_id, automation_id, workspace_id, trigger, scheduled_at,
	       dispatch_status, outcome, session_id, error, attempts, created_ms, updated_ms
	FROM automation_runs`

// CreateAutomation inserts a scheduled task. It enforces the workspace
// reference and the per-server task limit inside the write transaction.
func (s *Store) CreateAutomation(ctx context.Context, a Automation) (*Automation, error) {
	if a.ID == "" {
		a.ID = protocol.NewID(protocol.PrefixAutomation)
	}
	now := nowMs()
	if a.CreatedMs == 0 {
		a.CreatedMs = now
	}
	if a.UpdatedMs == 0 {
		a.UpdatedMs = a.CreatedMs
	}
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		var exists int
		err := w.tx.QueryRowContext(ctx, `SELECT 1 FROM workspaces WHERE id = ?`, a.WorkspaceID).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: workspace %s", ErrNotFound, a.WorkspaceID)
		}
		if err != nil {
			return fmt.Errorf("state: read workspace for automation: %w", err)
		}
		var count int
		if err := w.tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM automations`).Scan(&count); err != nil {
			return fmt.Errorf("state: count automations: %w", err)
		}
		if count >= MaxAutomations {
			return ErrAutomationLimit
		}
		_, err = w.tx.ExecContext(ctx, `
			INSERT INTO automations
				(id, workspace_id, target_session_id, title, prompt, cron_expr, schedule_rule_json, model,
				 recurring, max_runs, end_at, enabled, lifecycle_status, run_count,
				 next_run_at, last_run_at, dispatch_status, dispatch_attempts, retry_at,
				 last_error, created_ms, updated_ms)
			VALUES (?, ?, NULLIF(?, ''), ?, ?, ?, NULLIF(?, ''), ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			a.ID, a.WorkspaceID, a.TargetSessionID, a.Title, a.Prompt, a.CronExpr, a.ScheduleRuleJSON, a.Model,
			boolInt(a.Recurring), nullInt64(a.MaxRuns), nullInt64(a.EndAt), boolInt(a.Enabled),
			a.LifecycleStatus, a.RunCount, nullInt64(a.NextRunAt), nullInt64(a.LastRunAt),
			a.DispatchStatus, a.DispatchAttempts, nullInt64(a.RetryAt), a.LastError,
			a.CreatedMs, a.UpdatedMs)
		if err != nil {
			return fmt.Errorf("state: create automation: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.GetAutomation(ctx, a.ID)
}

// GetAutomation returns one scheduled task by ID.
func (s *Store) GetAutomation(ctx context.Context, id string) (*Automation, error) {
	a, err := scanAutomation(s.Read.QueryRowContext(ctx, automationSelect+` WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: automation %s", ErrNotFound, id)
	}
	if err != nil {
		return nil, err
	}
	return a, nil
}

// ListAutomations returns every scheduled task, newest first.
func (s *Store) ListAutomations(ctx context.Context) ([]Automation, error) {
	rows, err := s.Read.QueryContext(ctx, automationSelect+` ORDER BY created_ms DESC, id DESC`)
	if err != nil {
		return nil, fmt.Errorf("state: list automations: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var list []Automation
	for rows.Next() {
		a, err := scanAutomation(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, *a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: list automations: %w", err)
	}
	return list, nil
}

// ListDueAutomations returns enabled active tasks whose next scheduled run or
// retry is due at now.
func (s *Store) ListDueAutomations(ctx context.Context, now int64) ([]Automation, error) {
	rows, err := s.Read.QueryContext(ctx, automationSelect+`
		WHERE enabled = 1 AND lifecycle_status = 'active' AND (
			(dispatch_status = 'failed_to_dispatch' AND retry_at IS NOT NULL AND retry_at <= ?)
			OR (dispatch_status NOT IN ('failed_to_dispatch', 'claimed') AND next_run_at IS NOT NULL AND next_run_at <= ?)
		)
		ORDER BY COALESCE(retry_at, next_run_at), id`, now, now)
	if err != nil {
		return nil, fmt.Errorf("state: list due automations: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var list []Automation
	for rows.Next() {
		a, err := scanAutomation(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, *a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: list due automations: %w", err)
	}
	return list, nil
}

// UpdateAutomation writes every mutable field of an existing scheduled task.
func (s *Store) UpdateAutomation(ctx context.Context, a *Automation) (*Automation, error) {
	a.UpdatedMs = nowMs()
	result, err := s.DB.ExecContext(ctx, `
		UPDATE automations SET
			target_session_id = NULLIF(?, ''), title = ?, prompt = ?, cron_expr = ?, schedule_rule_json = NULLIF(?, ''),
			model = ?, recurring = ?, max_runs = ?, end_at = ?, enabled = ?,
			lifecycle_status = ?, run_count = ?, next_run_at = ?, last_run_at = ?,
			dispatch_status = ?, dispatch_attempts = ?, retry_at = ?, last_error = ?,
			updated_ms = ?
		WHERE id = ?`,
		a.TargetSessionID, a.Title, a.Prompt, a.CronExpr, a.ScheduleRuleJSON, a.Model, boolInt(a.Recurring),
		nullInt64(a.MaxRuns), nullInt64(a.EndAt), boolInt(a.Enabled), a.LifecycleStatus,
		a.RunCount, nullInt64(a.NextRunAt), nullInt64(a.LastRunAt), a.DispatchStatus,
		a.DispatchAttempts, nullInt64(a.RetryAt), a.LastError, a.UpdatedMs, a.ID)
	if err != nil {
		return nil, fmt.Errorf("state: update automation: %w", err)
	}
	if err := requireRow(result, a.ID); err != nil {
		return nil, err
	}
	return s.GetAutomation(ctx, a.ID)
}

// DeleteAutomation deletes one scheduled task and its run history.
func (s *Store) DeleteAutomation(ctx context.Context, id string) error {
	result, err := s.DB.ExecContext(ctx, `DELETE FROM automations WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("state: delete automation: %w", err)
	}
	return requireRow(result, id)
}

// GetAutomationRun returns one run record by ID.
func (s *Store) GetAutomationRun(ctx context.Context, runID string) (*AutomationRun, error) {
	run, err := scanAutomationRun(s.Read.QueryRowContext(ctx, automationRunSelect+` WHERE run_id = ?`, runID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: automation run %s", ErrNotFound, runID)
	}
	if err != nil {
		return nil, err
	}
	return run, nil
}

// ListAutomationRuns returns one task's runs, newest first.
func (s *Store) ListAutomationRuns(ctx context.Context, automationID string) ([]AutomationRun, error) {
	rows, err := s.Read.QueryContext(ctx, automationRunSelect+`
		WHERE automation_id = ? ORDER BY created_ms DESC, run_id DESC`, automationID)
	if err != nil {
		return nil, fmt.Errorf("state: list automation runs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return scanAutomationRuns(rows)
}

// ListOpenAutomationRuns returns every run still marked running.
func (s *Store) ListOpenAutomationRuns(ctx context.Context) ([]AutomationRun, error) {
	rows, err := s.Read.QueryContext(ctx, automationRunSelect+`
		WHERE outcome = 'running' ORDER BY created_ms, run_id`)
	if err != nil {
		return nil, fmt.Errorf("state: list open automation runs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return scanAutomationRuns(rows)
}

// HasRunningAutomationRun reports whether a task has an active run.
func (s *Store) HasRunningAutomationRun(ctx context.Context, automationID string) (bool, error) {
	var one int
	err := s.Read.QueryRowContext(ctx, `
		SELECT 1 FROM automation_runs
		WHERE automation_id = ? AND outcome = 'running' LIMIT 1`, automationID).Scan(&one)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	default:
		return false, fmt.Errorf("state: check running automation run: %w", err)
	}
}

// InsertAutomationRun records one new run.
func (s *Store) InsertAutomationRun(ctx context.Context, run AutomationRun) (*AutomationRun, error) {
	if run.CreatedMs == 0 {
		run.CreatedMs = nowMs()
	}
	if run.UpdatedMs == 0 {
		run.UpdatedMs = run.CreatedMs
	}
	_, err := s.DB.ExecContext(ctx, `
		INSERT INTO automation_runs
			(run_id, automation_id, workspace_id, trigger, scheduled_at,
			 dispatch_status, outcome, session_id, error, attempts, created_ms, updated_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, NULLIF(?, ''), ?, ?, ?, ?)`,
		run.RunID, run.AutomationID, run.WorkspaceID, run.Trigger, nullInt64(run.ScheduledAt),
		run.DispatchStatus, run.Outcome, nullString(ptrString(run.SessionID)), run.Error,
		run.Attempts, run.CreatedMs, run.UpdatedMs)
	if err != nil {
		return nil, fmt.Errorf("state: insert automation run: %w", err)
	}
	return s.GetAutomationRun(ctx, run.RunID)
}

// UpdateAutomationRun writes the mutable fields of one run record.
func (s *Store) UpdateAutomationRun(ctx context.Context, run *AutomationRun) (*AutomationRun, error) {
	run.UpdatedMs = nowMs()
	result, err := s.DB.ExecContext(ctx, `
		UPDATE automation_runs SET
			dispatch_status = ?, outcome = ?, session_id = NULLIF(?, ''), error = ?,
			attempts = ?, updated_ms = ?
		WHERE run_id = ?`,
		run.DispatchStatus, run.Outcome, nullString(ptrString(run.SessionID)), run.Error,
		run.Attempts, run.UpdatedMs, run.RunID)
	if err != nil {
		return nil, fmt.Errorf("state: update automation run: %w", err)
	}
	if err := requireRow(result, run.RunID); err != nil {
		return nil, err
	}
	return s.GetAutomationRun(ctx, run.RunID)
}

// DeleteAutomationRun deletes one run record belonging to automationID.
func (s *Store) DeleteAutomationRun(ctx context.Context, automationID, runID string) error {
	result, err := s.DB.ExecContext(ctx, `
		DELETE FROM automation_runs WHERE run_id = ? AND automation_id = ?`, runID, automationID)
	if err != nil {
		return fmt.Errorf("state: delete automation run: %w", err)
	}
	return requireRow(result, runID)
}

func scanAutomation(row rowScanner) (*Automation, error) {
	var a Automation
	var scheduleRule, lastError sql.NullString
	var recurring, enabled int
	var maxRuns, endAt, nextRunAt, lastRunAt, retryAt sql.NullInt64
	err := row.Scan(&a.ID, &a.WorkspaceID, &a.TargetSessionID, &a.Title, &a.Prompt, &a.CronExpr,
		&scheduleRule, &a.Model, &recurring, &maxRuns, &endAt,
		&enabled, &a.LifecycleStatus, &a.RunCount, &nextRunAt, &lastRunAt,
		&a.DispatchStatus, &a.DispatchAttempts, &retryAt, &lastError,
		&a.CreatedMs, &a.UpdatedMs)
	if err != nil {
		return nil, err
	}
	a.ScheduleRuleJSON = scheduleRule.String
	a.Recurring = recurring != 0
	a.Enabled = enabled != 0
	a.MaxRuns = int64Ptr(maxRuns)
	a.EndAt = int64Ptr(endAt)
	a.NextRunAt = int64Ptr(nextRunAt)
	a.LastRunAt = int64Ptr(lastRunAt)
	a.RetryAt = int64Ptr(retryAt)
	a.LastError = lastError.String
	return &a, nil
}

func scanAutomationRun(row rowScanner) (*AutomationRun, error) {
	var run AutomationRun
	var scheduledAt, session sql.NullInt64
	var sessionID, outcome, errorText sql.NullString
	err := row.Scan(&run.RunID, &run.AutomationID, &run.WorkspaceID, &run.Trigger,
		&scheduledAt, &run.DispatchStatus, &outcome, &sessionID, &errorText,
		&run.Attempts, &run.CreatedMs, &run.UpdatedMs)
	if err != nil {
		return nil, err
	}
	_ = session
	run.ScheduledAt = int64Ptr(scheduledAt)
	run.Outcome = outcome.String
	if sessionID.Valid {
		run.SessionID = &sessionID.String
	}
	run.Error = errorText.String
	return &run, nil
}

func scanAutomationRuns(rows *sql.Rows) ([]AutomationRun, error) {
	var list []AutomationRun
	for rows.Next() {
		run, err := scanAutomationRun(rows)
		if err != nil {
			return nil, fmt.Errorf("state: read automation run: %w", err)
		}
		list = append(list, *run)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: read automation runs: %w", err)
	}
	return list, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func nullInt64(value *int64) any {
	if value == nil {
		return nil
	}
	return *value
}

func int64Ptr(value sql.NullInt64) *int64 {
	if !value.Valid {
		return nil
	}
	v := value.Int64
	return &v
}

func ptrString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
