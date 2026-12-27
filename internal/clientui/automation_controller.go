package clientui

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clienttext"
)

// AutomationsController owns the scheduled-task views' state for both shells.
// Network calls run off the UI thread and report back through repaint, the
// shell's main-thread repaint callback. List, history, and notice state is
// guarded by mu; the edit form lives on the UI thread alone.
type AutomationsController struct {
	mu      sync.Mutex
	server  *clientcore.ServerCore
	repaint func()
	onOpen  func(sessionID, workspaceID string)
	onClose func()

	view         string // "list" or "edit"
	tab          string // "settings" or "history"
	statusFilter string
	automations  []clientcore.Automation
	loading      bool
	loaded       bool
	loadErr      string
	refreshing   bool
	listGate     clientcore.FetchGate
	runsStamp    int64
	operation    string
	busy         map[string]bool
	runs         map[string]automationRunsState
	runNowBusy   map[string]bool
	models       []ModelOption
	modelsTried  bool
	modelsErr    string

	notice      string
	noticeError bool
	noticeSeq   uint64
	noticeTimer *time.Timer

	pendingBaseline *automationSavedBaseline
	pendingReset    bool

	deleteOpen   bool
	deleteID     string
	deleteTitle  string
	discardOpen  bool
	historyToken uint64

	// form is UI-thread state: the text inputs bind its fields directly.
	form AutomationForm
}

type automationSavedBaseline struct {
	title, prompt, model, cron, ruleDef, maxRuns string
	endAt                                        *int64
	recurring                                    bool
}

type automationRunsState struct {
	loading bool
	loaded  bool
	runs    []clientcore.AutomationRun
	err     string
}

// AutomationForm is the create/edit page's draft state.
type AutomationForm struct {
	EditingID   string
	Title       string
	Prompt      string
	Model       string
	WorkspaceID string
	Builder     CronBuilderState
	Removed     bool
	EndAt       *int64
	Recurring   bool
	MaxRuns     string
	AnchorAt    int64

	TitleTouched  bool
	PromptTouched bool
	ModelTouched  bool
	ScheduleDirty bool

	Validation map[string]bool
	Touched    map[string]bool

	// Editing mirror of the stored task's status and schedule for dirty checks.
	OriginalTitle   string
	OriginalPrompt  string
	OriginalModel   string
	OriginalCron    string
	OriginalRuleDef string
	OriginalEndAt   *int64
	OriginalRecur   bool
	OriginalMaxRuns string

	EditLifecycle string
	EditEnabled   bool
	EditTitle     string
	EditPrompt    string
	StoredRule    *clientcore.AutomationScheduleRule

	// Dialog state for the custom repeat modal.
	CustomOpen      bool
	CustomInterval  string
	CustomUnit      string
	CustomWeekdays  []int
	CustomMonthDays []int
	CustomMonthly   string
	CustomMonth     int
	CustomEnds      bool
	CustomEndDate   string
	CustomError     bool

	RunsPage int

	// Open popover state for the calendar/end-date picker.
	EndOpen      bool
	EndYear      int
	EndMonth     int
	WeekdayOpen  bool
	TimeOpen     bool
	MonthDayOpen bool
	FreqOpen     bool
}

// NewAutomationsController builds an empty controller.
func NewAutomationsController(repaint func()) *AutomationsController {
	return &AutomationsController{
		repaint: repaint, busy: map[string]bool{}, runs: map[string]automationRunsState{},
		runNowBusy: map[string]bool{}, view: "list", tab: "settings", statusFilter: "all",
	}
}

// SetCallbacks sets the shell's navigation callbacks: opening a history row's
// session, and leaving the list (mobile back).
func (a *AutomationsController) SetCallbacks(onOpenSession func(sessionID, workspaceID string), onClose func()) {
	a.mu.Lock()
	a.onOpen = onOpenSession
	a.onClose = onClose
	a.mu.Unlock()
}

// SetRepaint replaces the shell's repaint callback.
func (a *AutomationsController) SetRepaint(repaint func()) {
	a.mu.Lock()
	a.repaint = repaint
	a.mu.Unlock()
}

func (a *AutomationsController) signal() {
	a.mu.Lock()
	repaint := a.repaint
	a.mu.Unlock()
	if repaint != nil {
		repaint()
	}
}

// SetServer switches the active server; a different server resets the view.
func (a *AutomationsController) SetServer(server *clientcore.ServerCore) {
	a.mu.Lock()
	if a.server == server {
		a.mu.Unlock()
		return
	}
	a.server = server
	a.automations = nil
	a.loaded = false
	a.loading = false
	a.loadErr = ""
	a.models = nil
	a.modelsTried = false
	a.modelsErr = ""
	a.runs = map[string]automationRunsState{}
	a.listGate = a.listGate.Reset()
	a.runsStamp = 0
	a.view = "list"
	a.tab = "settings"
	a.historyToken++
	a.editModeResetLocked()
	a.mu.Unlock()
}

// editModeResetLocked clears the edit form; callers hold mu or the UI thread.
func (a *AutomationsController) editModeResetLocked() {
	a.form = AutomationForm{}
}

// Open shows the list for server and starts a fresh load.
func (a *AutomationsController) Open(server *clientcore.ServerCore) {
	a.SetServer(server)
	a.mu.Lock()
	a.view = "list"
	a.tab = "settings"
	a.statusFilter = "all"
	a.historyToken++
	a.mu.Unlock()
	a.Refresh()
}

// Refresh reloads the task list on demand (manual refresh or own action),
// still single-flighted through listGate.
func (a *AutomationsController) Refresh() {
	a.mu.Lock()
	server := a.server
	if server == nil {
		a.mu.Unlock()
		return
	}
	gate, tok, start := a.listGate.BeginForce(server.AutomationsStamp())
	if !start {
		a.mu.Unlock()
		return
	}
	a.listGate = gate
	a.refreshing = true
	a.loading = !a.loaded
	a.loadErr = ""
	a.mu.Unlock()
	a.launchListFetch(server, tok)
}

// EnsureFresh checks server.AutomationsStamp during render. It silently
// reloads the task list (and open run history) when the feed reported
// automations.changed or a feed reconnect, without touching the edit form
// or clearing the rows already on screen.
func (a *AutomationsController) EnsureFresh() {
	a.mu.Lock()
	server := a.server
	if server == nil {
		a.mu.Unlock()
		return
	}
	stamp := server.AutomationsStamp()
	gate, tok, start := a.listGate.Begin(stamp)
	if start {
		a.listGate = gate
		a.refreshing = true
		a.loading = !a.loaded
		a.loadErr = ""
	}
	view, tab, editing, runsStamp := a.view, a.tab, a.form.EditingID, a.runsStamp
	a.mu.Unlock()
	if start {
		a.launchListFetch(server, tok)
	}
	if view == "edit" && tab == "history" && editing != "" && runsStamp != stamp {
		a.loadRuns(editing)
	}
}

func (a *AutomationsController) launchListFetch(server *clientcore.ServerCore, tok clientcore.FetchToken) {
	a.signal()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		list, err := server.ListAutomations(ctx)
		a.mu.Lock()
		g, apply := a.listGate.Done(tok)
		a.listGate = g
		if !apply {
			a.refreshing = a.listGate.InFlight
			a.mu.Unlock()
			return
		}
		if a.server != server {
			a.refreshing = false
			a.loading = false
			a.mu.Unlock()
			return
		}
		a.refreshing = false
		a.loading = false
		if err != nil {
			a.loadErr = err.Error()
		} else {
			a.automations = list
			a.loaded = true
		}
		a.mu.Unlock()
		a.signal()
	}()
}

// List returns the current tasks.
func (a *AutomationsController) List() []clientcore.Automation {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]clientcore.Automation(nil), a.automations...)
}

// Find returns one task from the loaded list.
func (a *AutomationsController) Find(id string) (clientcore.Automation, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, task := range a.automations {
		if string(task.ID) == id {
			return task, true
		}
	}
	return clientcore.Automation{}, false
}

func (a *AutomationsController) snapshot() automationListSnapshot {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := automationListSnapshot{
		view: a.view, tab: a.tab, statusFilter: a.statusFilter,
		loading: a.loading, loaded: a.loaded, loadErr: a.loadErr,
		refreshing: a.refreshing, operation: a.operation,
		notice: a.notice, noticeErr: a.noticeError,
		deleteOpen: a.deleteOpen, deleteID: a.deleteID, deleteTitle: a.deleteTitle,
		discardOpen: a.discardOpen, modelsErr: a.modelsErr,
		automations: append([]clientcore.Automation(nil), a.automations...),
		models:      append([]ModelOption(nil), a.models...),
	}
	return s
}

type automationListSnapshot struct {
	view, tab, statusFilter string
	loading, loaded         bool
	loadErr                 string
	refreshing              bool
	operation               string
	notice                  string
	noticeErr, deleteOpen   bool
	deleteID, deleteTitle   string
	discardOpen             bool
	modelsErr               string
	automations             []clientcore.Automation
	models                  []ModelOption
}

// OpenCreate enters the create page.
func (a *AutomationsController) OpenCreate(workspaceID, defaultTitle string) {
	now := clientcore.AutomationNow()
	state := DefaultAutomationBuilder()
	a.mu.Lock()
	server := a.server
	a.view = "edit"
	a.tab = "settings"
	a.historyToken++
	a.pendingBaseline = nil
	a.pendingReset = false
	a.mu.Unlock()
	a.form = AutomationForm{
		Title: defaultTitle, WorkspaceID: workspaceID, Builder: state, Removed: true,
		Recurring: true, MaxRuns: "1", AnchorAt: now,
		Validation: map[string]bool{}, Touched: map[string]bool{},
		EditLifecycle: "active", EditEnabled: true,
	}
	_ = server
	a.ensureModels()
	a.clearNotice()
}

// OpenEdit enters the edit page for one task.
func (a *AutomationsController) OpenEdit(task clientcore.Automation) {
	rule := automationRule(&task)
	builder := InitialAutomationBuilder(task.CronExpr, rule)
	now := clientcore.AutomationNow()
	anchor := now
	if rule != nil && rule.AnchorAt > 0 {
		anchor = rule.AnchorAt
	}
	maxRuns := ""
	if value, ok := task.MaxRuns.Get(); ok {
		maxRuns = itoa64(value)
	}
	endAt := optInt64(task.EndAt)
	cron := task.CronExpr
	a.form = AutomationForm{
		RunsPage:  1,
		EditingID: string(task.ID), Title: task.Title, Prompt: task.Prompt,
		Model: task.Model, WorkspaceID: string(task.WorkspaceID), Builder: builder,
		Removed: false, EndAt: endAt, Recurring: task.Recurring, MaxRuns: maxRuns,
		AnchorAt: anchor, Validation: map[string]bool{}, Touched: map[string]bool{},
		OriginalTitle: task.Title, OriginalPrompt: task.Prompt, OriginalModel: task.Model,
		OriginalCron: cron, OriginalRuleDef: scheduleRuleDefinition(rule),
		OriginalEndAt: cloneInt64Ptr(endAt), OriginalRecur: task.Recurring,
		OriginalMaxRuns: maxRuns,
		EditLifecycle:   string(task.LifecycleStatus), EditEnabled: task.Enabled,
		EditTitle: task.Title, EditPrompt: task.Prompt, StoredRule: rule,
	}
	a.mu.Lock()
	a.view = "edit"
	a.tab = "settings"
	a.historyToken++
	a.pendingBaseline = nil
	a.pendingReset = false
	a.mu.Unlock()
	a.ensureModels()
	a.loadRuns(string(task.ID))
	a.clearNotice()
}

func automationRule(task *clientcore.Automation) *clientcore.AutomationScheduleRule {
	rule, ok := task.ScheduleRule.Get()
	if !ok {
		return nil
	}
	out := &clientcore.AutomationScheduleRule{
		Unit: string(rule.Unit), Interval: rule.Interval, Hour: rule.Hour,
		Minute: rule.Minute, AnchorAt: rule.AnchorAt,
		Weekdays:  append([]int(nil), rule.Weekdays...),
		MonthDays: append([]int(nil), rule.MonthDays...),
		Months:    append([]int(nil), rule.Months...),
	}
	if mode, ok := rule.MonthlyMode.Get(); ok {
		out.MonthlyMode = string(mode)
	}
	return out
}

func scheduleRuleDefinition(rule *clientcore.AutomationScheduleRule) string {
	if rule == nil {
		return "null"
	}
	var b strings.Builder
	b.WriteString(rule.Unit)
	b.WriteByte('|')
	b.WriteString(itoa(rule.Interval))
	b.WriteByte('|')
	b.WriteString(itoa(rule.Hour))
	b.WriteByte('|')
	b.WriteString(itoa(rule.Minute))
	b.WriteByte('|')
	b.WriteString(itoaList(rule.Weekdays))
	b.WriteByte('|')
	b.WriteString(itoaList(rule.MonthDays))
	b.WriteByte('|')
	b.WriteString(itoaList(rule.Months))
	b.WriteByte('|')
	mode := rule.MonthlyMode
	if mode == "" {
		mode = "date"
	}
	b.WriteString(mode)
	return b.String()
}

func (a *AutomationsController) clearNotice() {
	a.mu.Lock()
	if a.noticeTimer != nil {
		a.noticeTimer.Stop()
		a.noticeTimer = nil
	}
	a.notice = ""
	a.noticeError = false
	a.mu.Unlock()
}

func (a *AutomationsController) setNotice(text string, isErr bool) {
	a.mu.Lock()
	a.notice = text
	a.noticeError = isErr
	a.noticeSeq++
	seq := a.noticeSeq
	if a.noticeTimer != nil {
		a.noticeTimer.Stop()
	}
	a.noticeTimer = time.AfterFunc(4*time.Second, func() {
		a.mu.Lock()
		if a.noticeSeq == seq {
			a.notice = ""
		}
		a.mu.Unlock()
		a.signal()
	})
	a.mu.Unlock()
	a.signal()
}

// EnsureModels fetches the catalog once per server.
func (a *AutomationsController) ensureModels() {
	a.mu.Lock()
	server := a.server
	if server == nil || a.modelsTried {
		a.mu.Unlock()
		return
	}
	a.modelsTried = true
	a.modelsErr = ""
	a.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		list, err := server.Connection().Models(ctx, "", true)
		a.mu.Lock()
		if a.server != server {
			a.mu.Unlock()
			return
		}
		if err != nil {
			a.modelsTried = false
			a.modelsErr = err.Error()
			a.mu.Unlock()
			a.signal()
			return
		}
		options := make([]ModelOption, 0, len(list.Models))
		for _, model := range list.Models {
			levels := make([]string, 0, len(model.Variants))
			for _, variant := range model.Variants {
				levels = append(levels, variant.ID)
			}
			options = append(options, ModelOption{
				Reference: model.ID, Title: model.Name, Levels: levels,
				Unavailable: !model.Available, Reason: model.Reason.Or(""),
				ProviderID: model.ProviderID, Context: model.Limits.Context,
			})
		}
		a.models = options
		a.modelsErr = ""
		a.mu.Unlock()
		a.signal()
	}()
}

// RetryModels retries a failed catalog fetch.
func (a *AutomationsController) RetryModels() {
	a.mu.Lock()
	a.modelsTried = false
	a.modelsErr = ""
	a.mu.Unlock()
	a.ensureModels()
}

// Back leaves the edit page, asking before discarding a changed draft.
func (a *AutomationsController) Back() {
	a.mu.Lock()
	view := a.view
	server := a.server
	onClose := a.onClose
	a.mu.Unlock()
	if view != "edit" {
		if onClose != nil {
			onClose()
		}
		return
	}
	if a.formEditing() && a.formDirty() {
		a.mu.Lock()
		a.discardOpen = true
		a.mu.Unlock()
		return
	}
	a.mu.Lock()
	a.view = "list"
	a.discardOpen = false
	a.historyToken++
	a.mu.Unlock()
	if server != nil && a.form.EditingID != "" {
		a.Refresh()
	}
}

// CancelDiscard closes the discard confirmation.
func (a *AutomationsController) CancelDiscard() {
	a.mu.Lock()
	a.discardOpen = false
	a.mu.Unlock()
}

// ConfirmDiscard drops the draft and returns to the list.
func (a *AutomationsController) ConfirmDiscard() {
	a.mu.Lock()
	a.discardOpen = false
	a.view = "list"
	a.historyToken++
	a.mu.Unlock()
	a.Refresh()
}

func (a *AutomationsController) formEditing() bool { return a.form.EditingID != "" }

func (a *AutomationsController) formDirty() bool {
	f := &a.form
	if !a.formEditing() {
		return false
	}
	if strings.TrimSpace(f.Title) != strings.TrimSpace(f.OriginalTitle) ||
		strings.TrimSpace(f.Prompt) != strings.TrimSpace(f.OriginalPrompt) ||
		f.Model != f.OriginalModel ||
		f.Recurring != f.OriginalRecur ||
		(!f.Recurring && strings.TrimSpace(f.MaxRuns) != strings.TrimSpace(f.OriginalMaxRuns)) ||
		!int64PtrsEqual(f.EndAt, f.OriginalEndAt) {
		return true
	}
	ruleDef := "null"
	if !f.Removed {
		if rule := ScheduleRuleFromBuilder(f.Builder, f.AnchorAt); rule != nil {
			ruleDef = scheduleRuleDefinition(rule)
		}
	}
	cron := ""
	if !f.Removed {
		cron = BuildCronExpr(f.Builder)
	}
	return cron != f.OriginalCron || ruleDef != f.OriginalRuleDef
}

func (a *AutomationsController) requiredErrors() []string {
	var errs []string
	f := &a.form
	if strings.TrimSpace(f.Title) == "" {
		errs = append(errs, "title")
	}
	if f.Removed {
		errs = append(errs, "schedule")
	}
	if strings.TrimSpace(f.Prompt) == "" {
		errs = append(errs, "prompt")
	}
	return errs
}

// submitForm validates and saves the draft. It reports whether the save was
// accepted; the async completion updates the view.
func (a *AutomationsController) submitForm(returnToList bool, then func()) {
	a.mu.Lock()
	server := a.server
	if server == nil {
		a.mu.Unlock()
		return
	}
	if a.operation != "" {
		a.mu.Unlock()
		return
	}
	errs := a.requiredErrors()
	f := &a.form
	if len(errs) > 0 {
		if f.Validation == nil {
			f.Validation = map[string]bool{}
		}
		for _, field := range errs {
			f.Validation[field] = true
		}
		a.mu.Unlock()
		a.signal()
		return
	}
	rule := ScheduleRuleFromBuilder(f.Builder, f.AnchorAt)
	var maxRuns *int64
	if !f.Recurring {
		value := strings.TrimSpace(f.MaxRuns)
		if value == "" {
			value = "1"
		}
		var parsed int64
		for _, r := range value {
			if r < '0' || r > '9' {
				a.mu.Unlock()
				a.setNotice(messageFromKey("automations.form.maxRuns.invalid"), true)
				return
			}
			parsed = parsed*10 + int64(r-'0')
			if parsed > 1_000_000 {
				break
			}
		}
		if parsed < 1 {
			parsed = 1
		}
		maxRuns = &parsed
	}
	input := clientcore.AutomationInput{
		WorkspaceID: f.WorkspaceID, Title: strings.TrimSpace(f.Title),
		Prompt: strings.TrimSpace(f.Prompt), CronExpr: BuildCronExpr(f.Builder),
		Model: f.Model, Recurring: f.Recurring, MaxRuns: maxRuns,
		EndAt: f.EndAt, ScheduleRule: rule,
	}
	editingID := f.EditingID
	if editingID == "" {
		a.operation = "create"
	} else {
		a.operation = "update"
		ruleDef := "null"
		if input.ScheduleRule != nil {
			ruleDef = scheduleRuleDefinition(input.ScheduleRule)
		}
		saved := automationSavedBaseline{
			title: input.Title, prompt: input.Prompt, model: input.Model,
			cron: input.CronExpr, ruleDef: ruleDef, maxRuns: strings.TrimSpace(f.MaxRuns),
			endAt: input.EndAt, recurring: input.Recurring,
		}
		a.pendingBaseline = &saved
	}
	a.mu.Unlock()
	a.signal()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		var err error
		if editingID == "" {
			_, err = server.CreateAutomation(ctx, input)
		} else {
			_, err = server.UpdateAutomation(ctx, editingID, input)
		}
		a.mu.Lock()
		if a.server != server {
			a.mu.Unlock()
			return
		}
		a.operation = ""
		if err != nil {
			a.pendingBaseline = nil
		}
		a.mu.Unlock()
		if err != nil {
			key := "automations.error.create"
			if editingID != "" {
				key = "automations.error.update"
			}
			if strings.Contains(err.Error(), "automation_limit_reached") {
				key = "automations.error.createLimit"
			}
			a.setNotice(messageArgsKey(key, map[string]any{"limit": 20}), true)
			return
		}
		if returnToList {
			a.mu.Lock()
			a.view = "list"
			a.mu.Unlock()
		}
		a.Refresh()
		if returnToList {
			a.signal()
		}
		if then != nil {
			then()
		}
	}()
}

// Submit saves the draft and returns to the list on success.
func (a *AutomationsController) Submit() {
	a.submitForm(true, nil)
}

// SaveAndRun saves an existing task and dispatches a manual run.
func (a *AutomationsController) SaveAndRun() {
	if !a.formEditing() {
		return
	}
	id := a.form.EditingID
	title := a.form.Title
	a.submitForm(false, func() {
		// The save's form values are the task's new values; update the
		// baseline so leaving right after does not prompt to discard.
		a.mu.Lock()
		server := a.server
		a.mu.Unlock()
		if server != nil {
			a.runNowID(server, id, title)
		}
	})
}

// RunNow dispatches one task immediately from the list or edit actions.
func (a *AutomationsController) RunNow(task clientcore.Automation) {
	a.mu.Lock()
	server := a.server
	a.mu.Unlock()
	if server == nil {
		return
	}
	a.runNowID(server, string(task.ID), task.Title)
}

func (a *AutomationsController) runNowID(server *clientcore.ServerCore, id, title string) {
	a.mu.Lock()
	if a.runNowBusy[id] {
		a.mu.Unlock()
		return
	}
	a.runNowBusy[id] = true
	a.mu.Unlock()
	a.signal()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		status, err := server.RunAutomationNow(ctx, id)
		a.mu.Lock()
		delete(a.runNowBusy, id)
		same := a.server == server
		a.mu.Unlock()
		if !same {
			return
		}
		switch {
		case err != nil:
			a.setNotice(messageFromKey("automations.runNowFailed"), true)
		case status == "duplicate":
			a.setNotice(messageFromKey("automations.runNowAlreadyRunning"), false)
		default:
			a.setNotice(messageFromKey("automations.runNowQueued"), false)
			a.Refresh()
		}
	}()
}

// Toggle pauses or resumes one task.
func (a *AutomationsController) Toggle(task clientcore.Automation) {
	a.mu.Lock()
	server := a.server
	if server == nil || a.busy[string(task.ID)] {
		a.mu.Unlock()
		return
	}
	a.busy[string(task.ID)] = true
	a.mu.Unlock()
	a.signal()
	id := string(task.ID)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		updated, err := server.SetAutomationEnabled(ctx, id, !task.Enabled)
		a.mu.Lock()
		delete(a.busy, id)
		same := a.server == server
		if err == nil && same {
			a.updateAutomationLocked(updated)
		}
		a.mu.Unlock()
		if !same {
			return
		}
		if err != nil {
			a.setNotice(messageFromKey("automations.error.toggle"), true)
			return
		}
		a.Refresh()
	}()
}

// Restart restarts a failed task.
func (a *AutomationsController) Restart(task clientcore.Automation) {
	a.mu.Lock()
	server := a.server
	if server == nil || a.busy[string(task.ID)] {
		a.mu.Unlock()
		return
	}
	a.busy[string(task.ID)] = true
	a.mu.Unlock()
	a.signal()
	id := string(task.ID)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		updated, err := server.RestartAutomation(ctx, id)
		a.mu.Lock()
		delete(a.busy, id)
		same := a.server == server
		if err == nil && same {
			a.updateAutomationLocked(updated)
		}
		a.mu.Unlock()
		if !same {
			return
		}
		if err != nil {
			a.setNotice(messageFromKey("automations.error.restart"), true)
			return
		}
		a.Refresh()
	}()
}

// applyPendingBaseline applies a completed save to the edit form's dirty
// baseline on the UI thread before the next frame draws.
func (a *AutomationsController) applyPendingBaseline() {
	a.mu.Lock()
	saved := a.pendingBaseline
	a.pendingBaseline = nil
	reset := a.pendingReset
	a.pendingReset = false
	a.mu.Unlock()
	if reset {
		a.form = AutomationForm{}
	}
	if saved == nil {
		return
	}
	f := &a.form
	f.OriginalTitle = saved.title
	f.OriginalPrompt = saved.prompt
	f.OriginalModel = saved.model
	f.OriginalCron = saved.cron
	f.OriginalRuleDef = saved.ruleDef
	f.OriginalMaxRuns = saved.maxRuns
	f.OriginalEndAt = cloneInt64Ptr(saved.endAt)
	f.OriginalRecur = saved.recurring
	f.TitleTouched = false
	f.PromptTouched = false
	f.ModelTouched = false
	f.ScheduleDirty = false
	f.Touched = map[string]bool{}
}

func (a *AutomationsController) updateAutomationLocked(updated *clientcore.Automation) {
	if updated == nil {
		return
	}
	for i := range a.automations {
		if a.automations[i].ID == updated.ID {
			a.automations[i] = *updated
			return
		}
	}
	a.automations = append([]clientcore.Automation{*updated}, a.automations...)
}

// RequestDelete opens the delete confirmation for one task.
func (a *AutomationsController) RequestDelete(task clientcore.Automation) {
	a.mu.Lock()
	a.deleteID = string(task.ID)
	a.deleteTitle = task.Title
	a.deleteOpen = true
	a.mu.Unlock()
}

// CancelDelete closes the delete confirmation.
func (a *AutomationsController) CancelDelete() {
	a.mu.Lock()
	a.deleteOpen = false
	a.mu.Unlock()
}

// ConfirmDelete deletes the pending task.
func (a *AutomationsController) ConfirmDelete() {
	a.mu.Lock()
	server := a.server
	id := a.deleteID
	title := a.deleteTitle
	a.deleteOpen = false
	if server == nil || id == "" || a.busy[id] {
		a.mu.Unlock()
		return
	}
	a.busy[id] = true
	a.mu.Unlock()
	a.signal()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		err := server.DeleteAutomation(ctx, id)
		a.mu.Lock()
		delete(a.busy, id)
		same := a.server == server
		if err == nil && same {
			filtered := a.automations[:0]
			for _, task := range a.automations {
				if string(task.ID) != id {
					filtered = append(filtered, task)
				}
			}
			a.automations = filtered
			if a.view == "edit" && a.form.EditingID == id {
				a.view = "list"
				a.historyToken++
				a.pendingReset = true
			}
		}
		a.mu.Unlock()
		if !same {
			return
		}
		if err != nil {
			_ = title
			a.setNotice(messageFromKey("automations.error.delete"), true)
			return
		}
		a.Refresh()
	}()
}

// SelectTab switches the edit page's settings/history tab.
func (a *AutomationsController) SelectTab(tab string) {
	a.mu.Lock()
	a.tab = tab
	editing := a.form.EditingID
	a.mu.Unlock()
	if tab == "history" && editing != "" {
		a.loadRuns(editing)
		a.scheduleHistoryPoll(editing)
	}
	if tab != "history" {
		a.mu.Lock()
		a.historyToken++
		a.mu.Unlock()
	}
}

func (a *AutomationsController) scheduleHistoryPoll(id string) {
	a.mu.Lock()
	a.historyToken++
	token := a.historyToken
	a.mu.Unlock()
	var poll func()
	poll = func() {
		timer := time.AfterFunc(5*time.Second, func() {
			a.mu.Lock()
			active := a.historyToken == token && a.tab == "history" && a.form.EditingID == id
			a.mu.Unlock()
			if !active {
				return
			}
			a.loadRuns(id)
			poll()
		})
		a.mu.Lock()
		if a.historyToken != token {
			timer.Stop()
		}
		a.mu.Unlock()
	}
	poll()
}

// loadRuns fetches one task's run history.
func (a *AutomationsController) loadRuns(id string) {
	a.mu.Lock()
	server := a.server
	if server == nil || id == "" {
		a.mu.Unlock()
		return
	}
	entry := a.runs[id]
	if entry.loading {
		a.mu.Unlock()
		return
	}
	entry.loading = true
	a.runs[id] = entry
	a.runsStamp = server.AutomationsStamp()
	a.mu.Unlock()
	a.signal()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		runs, err := server.ListAutomationRuns(ctx, id)
		a.mu.Lock()
		if a.server != server {
			a.mu.Unlock()
			return
		}
		entry := a.runs[id]
		entry.loading = false
		if err != nil {
			entry.err = err.Error()
		} else {
			entry.loaded = true
			entry.err = ""
			entry.runs = runs
		}
		a.runs[id] = entry
		a.mu.Unlock()
		a.signal()
	}()
}

// Runs returns one task's run history entry.
func (a *AutomationsController) Runs(id string) automationRunsState {
	a.mu.Lock()
	defer a.mu.Unlock()
	entry := a.runs[id]
	entry.runs = append([]clientcore.AutomationRun(nil), entry.runs...)
	return entry
}

// DeleteRun deletes one history row.
func (a *AutomationsController) DeleteRun(automationID, runID string) {
	a.mu.Lock()
	server := a.server
	a.mu.Unlock()
	if server == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := server.DeleteAutomationRun(ctx, automationID, runID); err != nil {
			a.setNotice(err.Error(), true)
			return
		}
		a.loadRuns(automationID)
	}()
}

// OpenSession opens the session a run produced.
func (a *AutomationsController) OpenSession(sessionID, workspaceID string) {
	a.mu.Lock()
	open := a.onOpen
	a.mu.Unlock()
	if open != nil {
		open(sessionID, workspaceID)
	}
}

// Busy reports whether an operation is in flight for a task.
func (a *AutomationsController) Busy(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.busy[id] || a.runNowBusy[id]
}

// Operation reports the page's create/update operation marker.
func (a *AutomationsController) Operation() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.operation
}

// Notice returns the current inline notice.
func (a *AutomationsController) Notice() (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.notice, a.noticeError
}

// UpdateFilter changes the list's status filter.
func (a *AutomationsController) UpdateFilter(filter string) {
	a.mu.Lock()
	a.statusFilter = filter
	a.mu.Unlock()
}

// IsList reports whether the controller shows the list.
func (a *AutomationsController) IsList() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.view != "edit"
}

func messageFromKey(key string) string { return clienttext.MsgNow(key, nil) }

func messageArgsKey(key string, args map[string]any) string {
	return clienttext.MsgNow(key, args)
}

func itoaList(values []int) string {
	sorted := append([]int(nil), values...)
	sortInts(sorted)
	parts := make([]string, len(sorted))
	for i, value := range sorted {
		parts[i] = itoa(value)
	}
	return strings.Join(parts, ",")
}

func optInt64(opt interface{ Get() (int64, bool) }) *int64 {
	if value, ok := opt.Get(); ok {
		return &value
	}
	return nil
}

func cloneInt64Ptr(value *int64) *int64 {
	if value == nil {
		return nil
	}
	v := *value
	return &v
}

func int64PtrsEqual(a, b *int64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
