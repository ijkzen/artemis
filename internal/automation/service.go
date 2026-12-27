package automation

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// Service errors.
var (
	// ErrInvalidInput reports a malformed create or update body.
	ErrInvalidInput = errors.New("automation: invalid input")
	// ErrInvalidState reports an operation the task's lifecycle forbids.
	ErrInvalidState = errors.New("automation: invalid state")
	// ErrDispatchFailed reports that a manual dispatch could not create or
	// admit its run.
	ErrDispatchFailed = errors.New("automation: dispatch failed")
)

// RunNowResult distinguishes a queued run from a duplicate request.
type RunNowResult struct {
	Status string
	Run    *state.AutomationRun
}

// Dispatcher creates the session and prompt for one due or manual run.
type Dispatcher interface {
	DispatchAutomation(ctx context.Context, task state.Automation, run state.AutomationRun) (sessionID string, err error)
}

// Options configures a service.
type Options struct {
	Now                 func() time.Time
	TickInterval        time.Duration
	MaxDispatchAttempts int
	Logger              *slog.Logger
}

// Service owns scheduled-task CRUD, lifecycle transitions, and the scheduler
// loop. One service per daemon serializes all writes.
type Service struct {
	store       *state.Store
	dispatcher  Dispatcher
	now         func() time.Time
	log         *slog.Logger
	tickEvery   time.Duration
	maxAttempts int

	mu sync.Mutex
}

// New returns a service over store. dispatcher receives due and manual runs.
func New(store *state.Store, dispatcher Dispatcher, opts Options) *Service {
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	tickEvery := opts.TickInterval
	if tickEvery <= 0 {
		tickEvery = time.Second
	}
	maxAttempts := opts.MaxDispatchAttempts
	if maxAttempts <= 0 {
		maxAttempts = 5
	}
	return &Service{store: store, dispatcher: dispatcher, now: now, log: logger,
		tickEvery: tickEvery, maxAttempts: maxAttempts}
}

// Start runs the scheduler loop until ctx ends.
func (s *Service) Start(ctx context.Context) {
	go func() {
		s.Tick(ctx)
		ticker := time.NewTicker(s.tickEvery)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.Tick(ctx)
			}
		}
	}()
}

// CreateInput is one create request's domain fields.
type CreateInput struct {
	WorkspaceID string
	// TargetSessionID binds the task to an existing session: its runs deliver
	// the prompt into that conversation instead of opening a new session.
	TargetSessionID string
	Title           string
	Prompt          string
	CronExpr        string
	Model           string
	Recurring       bool
	MaxRuns         *int64
	EndAt           *int64
	ScheduleRule    *ScheduleRule
	// RelativeDelayMinutes creates a one-shot task delayMinutes from now,
	// using the host's real clock instead of a model-computed calendar time.
	RelativeDelayMinutes *int64
	// IntervalUnit and Interval carry "every N units" schedules that a
	// five-field cron cannot express.
	IntervalUnit string
	Interval     *int
}

// UpdateInput is one full-replacement update request.
type UpdateInput struct {
	Title        string
	Prompt       string
	CronExpr     string
	Model        string
	Recurring    bool
	MaxRuns      *int64
	EndAt        *int64
	ScheduleRule *ScheduleRule
	// IntervalUnit and Interval switch the task to an authoritative interval
	// schedule anchored at the update time.
	IntervalUnit string
	Interval     *int
}

func cleanDefinition(title, prompt, cronExpr string, recurring bool, maxRuns, endAt *int64, rule *ScheduleRule) (string, string, error) {
	title = strings.TrimSpace(title)
	prompt = strings.TrimSpace(prompt)
	cronExpr = strings.ReplaceAll(strings.TrimSpace(cronExpr), "\t", " ")
	if title == "" {
		return "", "", fmt.Errorf("%w: title is required", ErrInvalidInput)
	}
	if len([]rune(title)) > 200 {
		return "", "", fmt.Errorf("%w: title is too long", ErrInvalidInput)
	}
	if prompt == "" {
		return "", "", fmt.Errorf("%w: prompt is required", ErrInvalidInput)
	}
	if err := ValidateCron(cronExpr); err != nil {
		return "", "", err
	}
	if rule != nil {
		if err := ValidateRule(rule); err != nil {
			return "", "", err
		}
	}
	if recurring && maxRuns != nil {
		return "", "", fmt.Errorf("%w: a repeating task cannot have maxRuns", ErrInvalidInput)
	}
	if maxRuns != nil && *maxRuns < 1 {
		return "", "", fmt.Errorf("%w: maxRuns must be at least 1", ErrInvalidInput)
	}
	if endAt != nil && *endAt <= 0 {
		return "", "", fmt.Errorf("%w: endAt must be a positive timestamp", ErrInvalidInput)
	}
	return title, prompt, nil
}

// buildIntervalCarrier validates the shared interval-carrier fields and builds
// the authoritative rule anchored at now.
func buildIntervalCarrier(unit string, interval *int, cronExpr string, scheduleRule *ScheduleRule,
	recurring bool, maxRuns *int64, now int64) (*ScheduleRule, error) {
	if unit == "" || interval == nil {
		return nil, fmt.Errorf("%w: intervalUnit and interval must be set together", ErrInvalidInput)
	}
	if scheduleRule != nil {
		return nil, fmt.Errorf("%w: interval carrier cannot combine with scheduleRule", ErrInvalidInput)
	}
	if maxRuns != nil {
		return nil, fmt.Errorf("%w: interval carrier is a repeating schedule and cannot use maxRuns", ErrInvalidInput)
	}
	if !recurring {
		return nil, fmt.Errorf("%w: interval carrier requires recurring=true", ErrInvalidInput)
	}
	return BuildIntervalScheduleRule(unit, *interval, cronExpr, now)
}

// normalizeCreateInput translates the relative-delay and interval-carrier
// create forms into the canonical cron expression plus schedule rule. Both
// forms anchor to the host's real clock, never a model-computed clock.
func normalizeCreateInput(in *CreateInput, now int64) error {
	if in.RelativeDelayMinutes != nil {
		delay := *in.RelativeDelayMinutes
		if delay < 1 || delay > 525_600 {
			return fmt.Errorf("%w: delayMinutes must be an integer from 1 to 525600", ErrInvalidInput)
		}
		if strings.TrimSpace(in.CronExpr) != "" || in.ScheduleRule != nil ||
			in.IntervalUnit != "" || in.Interval != nil {
			return fmt.Errorf("%w: a relative delay must omit cron and interval fields", ErrInvalidInput)
		}
		if in.Recurring {
			return fmt.Errorf("%w: a relative delay creates a one-shot task and cannot use recurring=true", ErrInvalidInput)
		}
		if in.MaxRuns != nil {
			return fmt.Errorf("%w: a relative delay runs once and cannot use maxRuns", ErrInvalidInput)
		}
		target := localTime(now).Add(time.Duration(delay) * time.Minute)
		in.CronExpr = fmt.Sprintf("%d %d %d %d *", target.Minute(), target.Hour(), target.Day(), int(target.Month()))
		in.ScheduleRule = &ScheduleRule{
			Unit: "minute", Interval: int(delay), Hour: target.Hour(), Minute: target.Minute(),
			AnchorAt: now,
		}
		in.Recurring = false
		return nil
	}
	if in.IntervalUnit != "" || in.Interval != nil {
		rule, err := buildIntervalCarrier(in.IntervalUnit, in.Interval, in.CronExpr, in.ScheduleRule,
			in.Recurring, in.MaxRuns, now)
		if err != nil {
			return err
		}
		in.ScheduleRule = rule
		in.Recurring = true
		in.MaxRuns = nil
	}
	return nil
}

// normalizeUpdateInput translates the interval update carrier into an
// authoritative rule anchored at the update time. The bool reports that the
// carrier resets the schedule anchor.
func normalizeUpdateInput(in *UpdateInput, now int64) (bool, error) {
	if in.IntervalUnit == "" && in.Interval == nil {
		return false, nil
	}
	rule, err := buildIntervalCarrier(in.IntervalUnit, in.Interval, in.CronExpr, in.ScheduleRule,
		in.Recurring, in.MaxRuns, now)
	if err != nil {
		return false, err
	}
	in.ScheduleRule = rule
	in.Recurring = true
	return true, nil
}

func finiteLimit(recurring bool, maxRuns *int64) (int64, bool) {
	if recurring {
		return 0, false
	}
	if maxRuns != nil {
		return *maxRuns, true
	}
	return 1, true
}

// Create stores one scheduled task and computes its first run.
func (s *Service) Create(ctx context.Context, in CreateInput) (*state.Automation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now().UnixMilli()
	if err := normalizeCreateInput(&in, now); err != nil {
		return nil, err
	}
	if target := strings.TrimSpace(in.TargetSessionID); target != "" {
		session, err := s.store.GetSession(ctx, target)
		if err != nil {
			if errors.Is(err, state.ErrNotFound) {
				return nil, fmt.Errorf("%w: target session does not exist", ErrInvalidInput)
			}
			return nil, err
		}
		if session.WorkspaceID != in.WorkspaceID {
			return nil, fmt.Errorf("%w: target session belongs to another workspace", ErrInvalidInput)
		}
		in.TargetSessionID = target
	}
	title, prompt, err := cleanDefinition(in.Title, in.Prompt, in.CronExpr, in.Recurring, in.MaxRuns, in.EndAt, in.ScheduleRule)
	if err != nil {
		return nil, err
	}
	rule := cloneRule(in.ScheduleRule)
	if rule != nil {
		rule.AnchorAt = now
	} else {
		rule = InferMinuteIntervalRule(in.CronExpr, now)
	}
	ruleJSON, err := MarshalRule(rule)
	if err != nil {
		return nil, err
	}
	next, ok := NextSchedule(rule, in.CronExpr, now)
	a := state.Automation{
		WorkspaceID: in.WorkspaceID, TargetSessionID: in.TargetSessionID,
		Title: title, Prompt: prompt,
		CronExpr: strings.TrimSpace(in.CronExpr), ScheduleRuleJSON: ruleJSON,
		Model: strings.TrimSpace(in.Model), Recurring: in.Recurring,
		MaxRuns: in.MaxRuns, EndAt: in.EndAt, Enabled: true,
		LifecycleStatus: state.AutomationActive, DispatchStatus: state.AutomationDispatchIdle,
	}
	if ok && (in.EndAt == nil || next <= *in.EndAt) {
		a.NextRunAt = &next
	} else {
		a.Enabled = false
		a.LifecycleStatus = state.AutomationCompleted
	}
	created, err := s.store.CreateAutomation(ctx, a)
	if errors.Is(err, state.ErrAutomationLimit) {
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	// A task created from a chat freezes the conversation title to the task
	// title, so a late generated title cannot overwrite it. Best effort: a
	// rename failure must not undo the created automation.
	if created.TargetSessionID != "" && strings.TrimSpace(created.Title) != "" {
		if _, err := s.store.RenameSession(ctx, created.TargetSessionID, created.Title); err != nil {
			s.log.Warn("automation: freeze bound session title", "session", created.TargetSessionID, "error", err)
		}
	}
	s.publishChanged()
	return created, nil
}

// List returns every scheduled task, newest first.
func (s *Service) List(ctx context.Context) ([]state.Automation, error) {
	list, err := s.store.ListAutomations(ctx)
	if err != nil {
		return nil, err
	}
	// Reconcile run outcomes so a task card's latest status is current.
	s.reconcile(ctx)
	return list, nil
}

// Get returns one scheduled task.
func (s *Service) Get(ctx context.Context, id string) (*state.Automation, error) {
	return s.store.GetAutomation(ctx, id)
}

// Update applies a full-replacement edit and recomputes the schedule when it
// changed.
func (s *Service) Update(ctx context.Context, id string, in UpdateInput) (*state.Automation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	existing, err := s.store.GetAutomation(ctx, id)
	if err != nil {
		return nil, err
	}
	now := s.now().UnixMilli()
	reanchor, err := normalizeUpdateInput(&in, now)
	if err != nil {
		return nil, err
	}
	title, prompt, err := cleanDefinition(in.Title, in.Prompt, in.CronExpr, in.Recurring, in.MaxRuns, in.EndAt, in.ScheduleRule)
	if err != nil {
		return nil, err
	}
	oldRule, err := ParseRule(existing.ScheduleRuleJSON)
	if err != nil {
		// A corrupted stored rule must not make the task uneditable; treat it
		// as changed so the submitted definition replaces it.
		oldRule = nil
	}
	cronExpr := strings.TrimSpace(in.CronExpr)
	rule := cloneRule(in.ScheduleRule)
	if rule != nil {
		if !reanchor && oldRule != nil && RuleDefinition(oldRule) == RuleDefinition(rule) &&
			existing.CronExpr == cronExpr {
			rule.AnchorAt = oldRule.AnchorAt
		} else {
			rule.AnchorAt = now
		}
	} else if cronExpr != existing.CronExpr {
		rule = InferMinuteIntervalRule(cronExpr, now)
	}
	ruleJSON, err := MarshalRule(rule)
	if err != nil {
		return nil, err
	}
	scheduleChanged := cronExpr != existing.CronExpr || RuleDefinition(oldRule) != RuleDefinition(rule) || reanchor
	// Only an end-date edit counts as a scheduling change when the end changed.
	endChanged := !int64PtrEqual(existing.EndAt, in.EndAt)
	effectiveScheduleChanged := scheduleChanged || endChanged
	limitsChanged := existing.Recurring != in.Recurring || !int64PtrEqual(existing.MaxRuns, in.MaxRuns)

	next := existing.NextRunAt
	status := existing.LifecycleStatus
	enabled := existing.Enabled
	dispatchStatus := existing.DispatchStatus
	attempts := existing.DispatchAttempts
	lastError := existing.LastError
	var retryAt *int64

	if effectiveScheduleChanged {
		if computed, ok := NextSchedule(rule, cronExpr, now); ok && (in.EndAt == nil || computed <= *in.EndAt) {
			next = &computed
		} else {
			next = nil
		}
		dispatchStatus = state.AutomationDispatchIdle
		attempts = 0
		lastError = ""
	}
	terminal := status == state.AutomationCompleted || status == state.AutomationFailed
	if terminal {
		if effectiveScheduleChanged || limitsChanged {
			if next == nil {
				if computed, ok := NextSchedule(rule, cronExpr, now); ok && (in.EndAt == nil || computed <= *in.EndAt) {
					next = &computed
				}
			}
			limit, finite := finiteLimit(in.Recurring, in.MaxRuns)
			if next == nil || (finite && existing.RunCount >= limit) {
				status = state.AutomationCompleted
				enabled = false
				next = nil
			} else {
				status = state.AutomationActive
				enabled = true
			}
			retryAt = nil
		}
	} else {
		limit, finite := finiteLimit(in.Recurring, in.MaxRuns)
		if finite && existing.RunCount >= limit {
			status = state.AutomationCompleted
			enabled = false
			next = nil
		} else if effectiveScheduleChanged {
			if next == nil {
				status = state.AutomationCompleted
				enabled = false
			} else if enabled {
				status = state.AutomationActive
			} else {
				status = state.AutomationPaused
			}
		}
	}
	updated := *existing
	updated.Title = title
	updated.Prompt = prompt
	updated.CronExpr = cronExpr
	updated.ScheduleRuleJSON = ruleJSON
	updated.Model = strings.TrimSpace(in.Model)
	updated.Recurring = in.Recurring
	updated.MaxRuns = in.MaxRuns
	updated.EndAt = in.EndAt
	updated.Enabled = enabled
	updated.LifecycleStatus = status
	updated.NextRunAt = next
	updated.DispatchStatus = dispatchStatus
	updated.DispatchAttempts = attempts
	updated.RetryAt = retryAt
	updated.LastError = lastError
	updatedTask, err := s.store.UpdateAutomation(ctx, &updated)
	if err != nil {
		return nil, err
	}
	s.publishChanged()
	return updatedTask, nil
}

// SetEnabled pauses or resumes a task.
func (s *Service) SetEnabled(ctx context.Context, id string, enabled bool) (*state.Automation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	existing, err := s.store.GetAutomation(ctx, id)
	if err != nil {
		return nil, err
	}
	if existing.LifecycleStatus == state.AutomationCompleted || existing.LifecycleStatus == state.AutomationFailed {
		return nil, fmt.Errorf("%w: a terminal task cannot be paused or resumed", ErrInvalidState)
	}
	return s.setEnabledLocked(ctx, existing, enabled)
}

func (s *Service) setEnabledLocked(ctx context.Context, existing *state.Automation, enabled bool) (*state.Automation, error) {
	updated := *existing
	updated.Enabled = enabled
	updated.DispatchStatus = state.AutomationDispatchIdle
	updated.DispatchAttempts = 0
	updated.LastError = ""
	updated.RetryAt = nil
	if enabled {
		now := s.now().UnixMilli()
		rule, _ := ParseRule(existing.ScheduleRuleJSON)
		next, ok := NextSchedule(rule, existing.CronExpr, now)
		if ok && (existing.EndAt == nil || next <= *existing.EndAt) {
			updated.LifecycleStatus = state.AutomationActive
			updated.NextRunAt = &next
		} else {
			updated.LifecycleStatus = state.AutomationCompleted
			updated.Enabled = false
			updated.NextRunAt = nil
		}
	} else {
		updated.LifecycleStatus = state.AutomationPaused
		updated.NextRunAt = nil
	}
	updatedTask, err := s.store.UpdateAutomation(ctx, &updated)
	if err != nil {
		return nil, err
	}
	s.publishChanged()
	return updatedTask, nil
}

// Pause pauses an active task, as CronPauseSelf does. A task that is missing
// or no longer active reports false without error.
func (s *Service) Pause(ctx context.Context, id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	existing, err := s.store.GetAutomation(ctx, id)
	if err != nil {
		if errors.Is(err, state.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	if existing.LifecycleStatus != state.AutomationActive || !existing.Enabled {
		return false, nil
	}
	if _, err := s.setEnabledLocked(ctx, existing, false); err != nil {
		return false, err
	}
	return true, nil
}

// Restart returns a failed task to active and recomputes its next run.
func (s *Service) Restart(ctx context.Context, id string) (*state.Automation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	existing, err := s.store.GetAutomation(ctx, id)
	if err != nil {
		return nil, err
	}
	if existing.LifecycleStatus != state.AutomationFailed {
		return nil, fmt.Errorf("%w: only a failed task can be restarted", ErrInvalidState)
	}
	now := s.now().UnixMilli()
	rule, _ := ParseRule(existing.ScheduleRuleJSON)
	next, ok := NextSchedule(rule, existing.CronExpr, now)
	updated := *existing
	updated.Enabled = true
	updated.LifecycleStatus = state.AutomationActive
	updated.DispatchStatus = state.AutomationDispatchIdle
	updated.DispatchAttempts = 0
	updated.LastError = ""
	updated.RetryAt = nil
	if ok && (existing.EndAt == nil || next <= *existing.EndAt) {
		updated.NextRunAt = &next
	} else {
		updated.Enabled = false
		updated.LifecycleStatus = state.AutomationCompleted
		updated.NextRunAt = nil
	}
	updatedTask, err := s.store.UpdateAutomation(ctx, &updated)
	if err != nil {
		return nil, err
	}
	s.publishChanged()
	return updatedTask, nil
}

// Delete removes one task and its run history.
func (s *Service) Delete(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.store.DeleteAutomation(ctx, id); err != nil {
		return err
	}
	s.publishChanged()
	return nil
}

// RunNow dispatches an independent manual run. It never changes the task's
// schedule, run count, enabled flag, or lifecycle.
func (s *Service) RunNow(ctx context.Context, id string) (RunNowResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	task, err := s.store.GetAutomation(ctx, id)
	if err != nil {
		return RunNowResult{}, err
	}
	running, err := s.store.HasRunningAutomationRun(ctx, id)
	if err != nil {
		return RunNowResult{}, err
	}
	if running {
		return RunNowResult{Status: "duplicate"}, nil
	}
	now := s.now().UnixMilli()
	runID := protocol.ManualAutomationRunID(task.ID, protocol.NewID(protocol.PrefixAutomationRun))
	run := state.AutomationRun{
		RunID: runID, AutomationID: task.ID, WorkspaceID: task.WorkspaceID,
		Trigger: state.AutomationRunTriggerManual, DispatchStatus: state.AutomationDispatchClaimed,
		Outcome: state.AutomationRunOutcomeRunning, Attempts: 1, CreatedMs: now, UpdatedMs: now,
	}
	stored, err := s.store.InsertAutomationRun(ctx, run)
	if err != nil {
		return RunNowResult{}, err
	}
	sessionID, dispatchErr := s.dispatch(ctx, *task, *stored)
	if dispatchErr != nil {
		stored.DispatchStatus = state.AutomationDispatchFailedToDispatch
		stored.Outcome = ""
		stored.Error = dispatchErr.Error()
		_, _ = s.store.UpdateAutomationRun(ctx, stored)
		s.publishChanged()
		return RunNowResult{}, fmt.Errorf("%w: %v", ErrDispatchFailed, dispatchErr)
	}
	stored.SessionID = &sessionID
	stored.DispatchStatus = state.AutomationDispatchDispatched
	stored.UpdatedMs = now
	stored, err = s.store.UpdateAutomationRun(ctx, stored)
	if err != nil {
		return RunNowResult{}, err
	}
	// Manual runs only refresh lastRunAt; the cron schedule and counters are
	// untouched.
	update := *task
	update.LastRunAt = &now
	_, _ = s.store.UpdateAutomation(ctx, &update)
	s.publishChanged()
	return RunNowResult{Status: "queued", Run: stored}, nil
}

// ListRuns returns one task's run history, reconciling open runs first.
func (s *Service) ListRuns(ctx context.Context, id string) ([]state.AutomationRun, error) {
	if _, err := s.store.GetAutomation(ctx, id); err != nil {
		return nil, err
	}
	s.mu.Lock()
	changed, _ := s.reconcileLocked(ctx)
	s.mu.Unlock()
	if changed {
		s.publishChanged()
	}
	return s.store.ListAutomationRuns(ctx, id)
}

// DeleteRun deletes one history row from a task.
func (s *Service) DeleteRun(ctx context.Context, automationID, runID string) error {
	if _, err := s.store.GetAutomation(ctx, automationID); err != nil {
		return err
	}
	if err := s.store.DeleteAutomationRun(ctx, automationID, runID); err != nil {
		return err
	}
	s.publishChanged()
	return nil
}

// Tick claims due tasks, dispatches them, and reconciles open runs.
func (s *Service) Tick(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tickLocked(ctx)
}

func (s *Service) tickLocked(ctx context.Context) (changed bool) {
	// Coalesce every write of one scheduler tick into a single invalidation
	// event; an idle tick writes nothing and publishes nothing.
	defer func() {
		if changed {
			s.publishChanged()
		}
	}()
	now := s.now().UnixMilli()
	reconciled, _ := s.reconcileLocked(ctx)
	changed = reconciled
	due, err := s.store.ListDueAutomations(ctx, now)
	if err != nil {
		s.log.Warn("automation: list due tasks", "error", err)
		return changed
	}
	for i := range due {
		if ctx.Err() != nil {
			return changed
		}
		dispatched := s.dispatchDueLocked(ctx, due[i], now)
		changed = changed || dispatched
	}
	return changed
}

func (s *Service) dispatchDueLocked(ctx context.Context, task state.Automation, now int64) (changed bool) {
	if task.NextRunAt == nil {
		return changed
	}
	scheduledAt := *task.NextRunAt
	runID := protocol.AutomationRunID(task.ID, scheduledAt)

	// Claim the automation before dispatching so a concurrent tick cannot
	// claim the same occurrence twice.
	task.DispatchStatus = state.AutomationDispatchClaimed
	task.DispatchAttempts++
	task.RetryAt = nil
	task.UpdatedMs = now
	claimed, err := s.store.UpdateAutomation(ctx, &task)
	if err != nil {
		s.log.Warn("automation: claim task", "automation", task.ID, "error", err)
		return false
	}
	changed = true

	run, err := s.store.GetAutomationRun(ctx, runID)
	if err != nil {
		insert := state.AutomationRun{
			RunID: runID, AutomationID: task.ID, WorkspaceID: task.WorkspaceID,
			Trigger: state.AutomationRunTriggerSchedule, ScheduledAt: &scheduledAt,
			DispatchStatus: state.AutomationDispatchClaimed,
			Outcome:        state.AutomationRunOutcomeRunning, Attempts: claimed.DispatchAttempts,
			CreatedMs: now, UpdatedMs: now,
		}
		run, err = s.store.InsertAutomationRun(ctx, insert)
		if err != nil {
			s.log.Warn("automation: create run record", "automation", task.ID, "error", err)
			return changed
		}
	} else {
		run.DispatchStatus = state.AutomationDispatchClaimed
		run.Outcome = state.AutomationRunOutcomeRunning
		run.Error = ""
		run.Attempts = claimed.DispatchAttempts
		run.UpdatedMs = now
		run, err = s.store.UpdateAutomationRun(ctx, run)
		if err != nil {
			s.log.Warn("automation: reclaim run record", "automation", task.ID, "error", err)
			return changed
		}
	}

	sessionID, dispatchErr := s.dispatch(ctx, *claimed, *run)
	if dispatchErr != nil {
		s.failScheduledLocked(ctx, claimed, run, dispatchErr, now)
		return changed
	}
	run.SessionID = &sessionID
	run.DispatchStatus = state.AutomationDispatchDispatched
	run.Attempts = claimed.DispatchAttempts
	if _, err := s.store.UpdateAutomationRun(ctx, run); err != nil {
		s.log.Warn("automation: complete run record", "automation", task.ID, "error", err)
	}

	next := *claimed
	next.RunCount++
	next.LastRunAt = &now
	next.DispatchStatus = state.AutomationDispatchDispatched
	next.DispatchAttempts = 0
	next.LastError = ""
	next.RetryAt = nil
	limit, finite := finiteLimit(claimed.Recurring, claimed.MaxRuns)
	rule, _ := ParseRule(claimed.ScheduleRuleJSON)
	nextAt, ok := NextSchedule(rule, claimed.CronExpr, now)
	switch {
	case finite && next.RunCount >= limit:
		next.LifecycleStatus = state.AutomationCompleted
		next.Enabled = false
		next.NextRunAt = nil
	case !ok || (claimed.EndAt != nil && nextAt > *claimed.EndAt):
		next.LifecycleStatus = state.AutomationCompleted
		next.Enabled = false
		next.NextRunAt = nil
	default:
		next.NextRunAt = &nextAt
	}
	if _, err := s.store.UpdateAutomation(ctx, &next); err != nil {
		s.log.Warn("automation: advance schedule", "automation", task.ID, "error", err)
	}
	return changed
}

func (s *Service) failScheduledLocked(ctx context.Context, task *state.Automation, run *state.AutomationRun, dispatchErr error, now int64) bool {
	run.DispatchStatus = state.AutomationDispatchFailedToDispatch
	run.Outcome = ""
	run.Error = dispatchErr.Error()
	run.Attempts = task.DispatchAttempts
	_, runErr := s.store.UpdateAutomationRun(ctx, run)
	if runErr != nil {
		s.log.Warn("automation: record failed run", "automation", task.ID, "error", runErr)
	}
	task.LastError = dispatchErr.Error()
	task.DispatchStatus = state.AutomationDispatchFailedToDispatch
	if task.DispatchAttempts >= int64(s.maxAttempts) {
		task.LifecycleStatus = state.AutomationFailed
		task.Enabled = false
		task.NextRunAt = nil
		task.RetryAt = nil
	} else {
		retry := now + int64(time.Duration(1<<uint(min(int(task.DispatchAttempts)-1, 5)))*5*time.Second/time.Millisecond)
		task.RetryAt = &retry
	}
	_, taskErr := s.store.UpdateAutomation(ctx, task)
	if taskErr != nil {
		s.log.Warn("automation: record dispatch failure", "automation", task.ID, "error", taskErr)
	}
	return runErr == nil || taskErr == nil
}

func (s *Service) dispatch(ctx context.Context, task state.Automation, run state.AutomationRun) (string, error) {
	if s.dispatcher == nil {
		return "", errors.New("no automation dispatcher is configured")
	}
	return s.dispatcher.DispatchAutomation(ctx, task, run)
}

// reconcile updates the outcomes of runs whose session execution finished.
// It is safe to call repeatedly; finished runs are not rewritten.
func (s *Service) reconcile(ctx context.Context) {
	s.mu.Lock()
	changed, _ := s.reconcileLocked(ctx)
	s.mu.Unlock()
	if changed {
		s.publishChanged()
	}
}

// reconcileLocked updates the outcomes of runs whose session execution
// finished. It reports whether it wrote any row so callers emit at most one
// invalidation; finished runs are not rewritten.
func (s *Service) reconcileLocked(ctx context.Context) (bool, error) {
	open, err := s.store.ListOpenAutomationRuns(ctx)
	if err != nil {
		return false, err
	}
	changed := false
	now := s.now().UnixMilli()
	for i := range open {
		run := open[i]
		if run.SessionID == nil || *run.SessionID == "" {
			// A run claimed whose dispatch crashed never got a session. Give
			// dispatch a moment, then retire it as a failed dispatch and
			// release the task's claim so the scheduler can retry it.
			if run.DispatchStatus == state.AutomationDispatchClaimed && now-run.UpdatedMs >= 2*60*1000 {
				run.DispatchStatus = state.AutomationDispatchFailedToDispatch
				run.Outcome = ""
				run.Error = "dispatch interrupted"
				if _, uerr := s.store.UpdateAutomationRun(ctx, &run); uerr == nil {
					changed = true
				}
				if task, err := s.store.GetAutomation(ctx, run.AutomationID); err == nil &&
					task.DispatchStatus == state.AutomationDispatchClaimed {
					if run.Trigger == state.AutomationRunTriggerSchedule {
						if s.failScheduledLocked(ctx, task, &run, errors.New("dispatch interrupted"), now) {
							changed = true
						}
					} else {
						task.DispatchStatus = state.AutomationDispatchIdle
						if _, uerr := s.store.UpdateAutomation(ctx, task); uerr == nil {
							changed = true
						}
					}
				}
			}
			continue
		}
		snapshot, err := s.store.SessionState(ctx, *run.SessionID)
		if err != nil {
			if errors.Is(err, state.ErrNotFound) {
				run.Outcome = state.AutomationRunOutcomeStopped
				if _, uerr := s.store.UpdateAutomationRun(ctx, &run); uerr == nil {
					changed = true
				}
			}
			continue
		}
		if snapshot.Execution == nil {
			continue
		}
		switch snapshot.Execution.Status {
		case protocol.ExecutionStatusSucceeded:
			run.Outcome = state.AutomationRunOutcomeSucceeded
		case protocol.ExecutionStatusFailed:
			run.Outcome = state.AutomationRunOutcomeFailed
			message := snapshot.Execution.Message
			if code := snapshot.Execution.Code; code != "" {
				if message != "" {
					message = code + ": " + message
				} else {
					message = code
				}
			}
			run.Error = message
		case protocol.ExecutionStatusInterrupted:
			run.Outcome = state.AutomationRunOutcomeStopped
		default:
			continue
		}
		if _, uerr := s.store.UpdateAutomationRun(ctx, &run); uerr == nil {
			changed = true
		}
	}
	return changed, nil
}

// publishChanged broadcasts one coarse transient invalidation on the global
// feed. PublishTransient never blocks; clients refetch through their own
// single-flight gates.
func (s *Service) publishChanged() {
	s.store.PublishTransient(state.NewTransientEvent(protocol.EventAutomationsChanged, "", "", protocol.EventVersion1, []byte("{}")))
}

func cloneRule(rule *ScheduleRule) *ScheduleRule {
	if rule == nil {
		return nil
	}
	out := *rule
	out.Weekdays = append([]int(nil), rule.Weekdays...)
	out.MonthDays = append([]int(nil), rule.MonthDays...)
	out.Months = append([]int(nil), rule.Months...)
	return &out
}

func int64PtrEqual(a, b *int64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
