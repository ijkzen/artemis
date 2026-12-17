package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/ijkzen/artemis/internal/automation"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// AutomationService is the scheduled-task domain the Cron tools consult.
// *automation.Service satisfies it.
type AutomationService interface {
	Create(ctx context.Context, input automation.CreateInput) (*state.Automation, error)
	Get(ctx context.Context, id string) (*state.Automation, error)
	List(ctx context.Context) ([]state.Automation, error)
	Update(ctx context.Context, id string, input automation.UpdateInput) (*state.Automation, error)
	Delete(ctx context.Context, id string) error
	Pause(ctx context.Context, id string) (bool, error)
}

// Cron tool names. They mirror ZCode's CronCreate/CronUpdate/CronList/
// CronDelete/CronPauseSelf tools.
const (
	CronCreateName    = "CronCreate"
	CronUpdateName    = "CronUpdate"
	CronListName      = "CronList"
	CronDeleteName    = "CronDelete"
	CronPauseSelfName = "CronPauseSelf"
)

const (
	maxCronPayloadBytes     = 32 << 10
	maxCronTitleRunes       = 200
	maxCronPromptBytes      = 256 << 10
	maxRelativeDelayMinutes = 525_600
	maxCarrierInterval      = 200
	automationLimitValue    = state.MaxAutomations
)

// IsAutomationMutationTool reports whether name creates, changes, or deletes
// an automation. Automated runs cannot call these tools.
func IsAutomationMutationTool(name string) bool {
	switch name {
	case CronCreateName, CronUpdateName, CronDeleteName:
		return true
	}
	return false
}

// CronAutomation is one scheduled task as the Cron tools report it to the
// model. Field names match ZCode's CronAutomation output shape.
type CronAutomation struct {
	AutomationID    string                   `json:"automationId"`
	Title           string                   `json:"title"`
	CronExpr        string                   `json:"cronExpr"`
	Prompt          string                   `json:"prompt"`
	Enabled         bool                     `json:"enabled"`
	LifecycleStatus string                   `json:"lifecycleStatus"`
	NextRunAt       *int64                   `json:"nextRunAt,omitempty"`
	LastRunAt       *int64                   `json:"lastRunAt,omitempty"`
	RunCount        int64                    `json:"runCount"`
	Recurring       bool                     `json:"recurring"`
	MaxRuns         *int64                   `json:"maxRuns,omitempty"`
	ScheduleRule    *automation.ScheduleRule `json:"scheduleRule,omitempty"`
}

func cronAutomationFromState(a *state.Automation) CronAutomation {
	out := CronAutomation{
		AutomationID: a.ID, Title: a.Title, CronExpr: a.CronExpr, Prompt: a.Prompt,
		Enabled: a.Enabled, LifecycleStatus: a.LifecycleStatus,
		NextRunAt: cloneInt64(a.NextRunAt), LastRunAt: cloneInt64(a.LastRunAt),
		RunCount: a.RunCount, Recurring: a.Recurring, MaxRuns: cloneInt64(a.MaxRuns),
	}
	if rule, err := automation.ParseRule(a.ScheduleRuleJSON); err == nil && rule != nil {
		out.ScheduleRule = rule
	}
	return out
}

func cloneInt64(value *int64) *int64 {
	if value == nil {
		return nil
	}
	v := *value
	return &v
}

func decodeCronInput(toolName string, input json.RawMessage, dest any) *Error {
	if len(input) == 0 {
		return invalidInput(toolName, "input must be a JSON object")
	}
	if len(input) > maxCronPayloadBytes {
		return &Error{Type: "content_too_large", Message: "The automation payload is larger than 32 KiB."}
	}
	trimmed := bytes.TrimSpace(input)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return invalidInput(toolName, "input must be a JSON object")
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dest); err != nil {
		return invalidInput(toolName, "%v", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return invalidInput(toolName, "unexpected trailing data")
	}
	return nil
}

func automationToolError(err error) error {
	switch {
	case errors.Is(err, state.ErrAutomationLimit):
		return &Error{
			Type: "tool_error",
			Message: fmt.Sprintf("Scheduled task limit reached (AUTOMATION_CREATE_LIMIT_REACHED): "+
				"at most %d scheduled tasks can be kept, including paused, completed, and failed ones. "+
				"Delete one before creating another.", automationLimitValue),
		}
	case errors.Is(err, automation.ErrInvalidInput), errors.Is(err, automation.ErrInvalidSchedule):
		return &Error{Type: "invalid_tool_input", Message: err.Error()}
	case errors.Is(err, state.ErrNotFound):
		return &Error{Type: "tool_error", Message: "The scheduled task was not found in the current workspace."}
	case errors.Is(err, automation.ErrInvalidState):
		return &Error{Type: "tool_error", Message: err.Error()}
	default:
		return err
	}
}

func cronResultJSON(payload any) (*Result, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encode automation result: %w", err)
	}
	return &Result{
		Content:  []protocol.ToolContentPart{{Type: "text", Text: string(raw)}},
		Metadata: raw,
	}, nil
}

// ---- CronCreate ----

// CronCreate creates a persistent scheduled automation for the current
// workspace. Called from a session it binds the automation to that session.
type CronCreate struct{}

func (*CronCreate) Name() string { return CronCreateName }

func (*CronCreate) Description() string {
	return "Create a persistent scheduled automation in the current workspace. It uses the host's real " +
		"current clock for relative delayMinutes schedules, or a standard 5-field cron expression in the " +
		"user's local timezone (minute hour day-of-month month day-of-week) for an absolute named " +
		"date/time or a recurring schedule, and it survives app restarts. Use this only when the user " +
		"explicitly asks to schedule future automatic work. " +
		"For any schedule expressed as a delay from now ('in 3 minutes' -> delayMinutes=3, 'in 2 hours' -> " +
		"delayMinutes=120, 'later'/'稍后' -> the whole minutes), pass delayMinutes, omit cron, set " +
		"recurring=false, and omit maxRuns; the host anchors to its real clock. A relative one-shot must " +
		"use delayMinutes instead of a self-computed cron or clock time, and never convert to UTC. " +
		"Pin minute, hour, day-of-month, and month in cron only for an absolute wall-clock date the user " +
		"names outright; set recurring=false and omit maxRuns for one-shot tasks. " +
		"For an ordinary calendar schedule use a plain cron such as '0 9 * * 1-5' for weekdays at 09:00. " +
		"For every N minutes/hours/days/weeks/months/years — including every 20 minutes or hourly, even " +
		"when cron could express N — always pass intervalUnit and interval (1-200) together with a legal " +
		"compatible cron whose time/day slots carry the schedule (every 20 minutes -> intervalUnit='minute', " +
		"interval=20, cron='* * * * *'; hourly -> intervalUnit='hourly', interval=1, cron='0 * * * *'); " +
		"never put an out-of-range step in cron. " +
		"Set recurring=false with maxRuns=N for exactly N scheduled runs; recurring=true is indefinite and " +
		"must not combine with maxRuns. Automations persist in the current workspace until the user " +
		"deletes them, are not session-only or auto-deleted, and honor exact user-provided times without " +
		"adding jitter. " +
		"Always set title and preserve the user's natural-language schedule phrase verbatim in it, " +
		"including its timing (for example '每20分钟', '每天早上9点', or 'every Friday'). Write prompt as a " +
		"complete instruction that can run later without unstated context, describing the final work " +
		"directly. Never ask the scheduled run to create, schedule, or configure another automation, and " +
		"never ask it to call CronCreate. If the user describes a condition under which the automation " +
		"should stop, write that stop condition into prompt and tell the run to call CronPauseSelf once " +
		"the condition is met; the run cannot edit or delete the automation itself. " +
		"Do not include workspace paths or identities in the input; the current session workspace is used."
}

func (*CronCreate) InputSchema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "cron": {"type": "string", "minLength": 1, "description": "Standard 5-field cron expression in the user's local timezone: minute hour day-of-month month day-of-week. Required unless delayMinutes is set. Omit for relative delays. Never convert to UTC."},
    "delayMinutes": {"type": ["integer", "null"], "minimum": 1, "maximum": 525600, "description": "For a relative delay from now, the positive delay in whole minutes. Omit cron, set recurring=false, and omit maxRuns; the host computes the target from its real clock."},
    "prompt": {"type": "string", "minLength": 1, "description": "Complete prompt to send at every scheduled fire. Describe the final work directly; never ask the run to create another automation."},
    "title": {"type": "string", "minLength": 1, "maxLength": 200, "description": "Concise automation title preserving the user's natural-language schedule phrase verbatim, including its timing."},
    "recurring": {"type": "boolean", "description": "true (default) repeats until paused or deleted; false creates a finite automation (one shot without maxRuns). Relative delays require false."},
    "maxRuns": {"type": "integer", "minimum": 1, "description": "Maximum successful scheduled dispatch count for recurring=false. Omit for a one-shot automation (defaults to 1)."},
    "intervalUnit": {"type": "string", "enum": ["minute", "hourly", "daily", "weekly", "monthly", "yearly"], "description": "Custom recurring interval unit for every N units. Pair with interval and a legal compatible cron; omit both for ordinary calendar cron schedules."},
    "interval": {"type": "integer", "minimum": 1, "maximum": 200, "description": "Integer interval paired with intervalUnit."}
  },
  "required": ["prompt", "title"]
}`)
}

type cronCreatePayload struct {
	Cron         string `json:"cron"`
	DelayMinutes *int64 `json:"delayMinutes"`
	Prompt       string `json:"prompt"`
	Title        string `json:"title"`
	Recurring    *bool  `json:"recurring"`
	MaxRuns      *int64 `json:"maxRuns"`
	IntervalUnit string `json:"intervalUnit"`
	Interval     *int64 `json:"interval"`
}

func parseCronCreate(input json.RawMessage) (automation.CreateInput, *Error) {
	var payload cronCreatePayload
	if inputErr := decodeCronInput(CronCreateName, input, &payload); inputErr != nil {
		return automation.CreateInput{}, inputErr
	}
	title := strings.TrimSpace(payload.Title)
	prompt := strings.TrimSpace(payload.Prompt)
	switch {
	case title == "":
		return automation.CreateInput{}, invalidInput(CronCreateName, "title is required")
	case utf8.RuneCountInString(title) > maxCronTitleRunes:
		return automation.CreateInput{}, invalidInput(CronCreateName, "title is longer than %d characters", maxCronTitleRunes)
	case prompt == "":
		return automation.CreateInput{}, invalidInput(CronCreateName, "prompt is required")
	case len(prompt) > maxCronPromptBytes:
		return automation.CreateInput{}, &Error{Type: "content_too_large", Message: "The prompt is larger than 256 KiB."}
	}
	create := automation.CreateInput{Title: title, Prompt: prompt}
	recurring := true
	if payload.Recurring != nil {
		recurring = *payload.Recurring
	}
	intervalUnit := strings.TrimSpace(payload.IntervalUnit)

	if payload.DelayMinutes != nil {
		delay := *payload.DelayMinutes
		switch {
		case delay < 1 || delay > maxRelativeDelayMinutes:
			return automation.CreateInput{}, invalidInput(CronCreateName, "delayMinutes must be an integer from 1 to %d", maxRelativeDelayMinutes)
		case strings.TrimSpace(payload.Cron) != "":
			return automation.CreateInput{}, invalidInput(CronCreateName, "a relative delay must omit cron; the host computes the schedule from its real clock")
		case payload.Recurring != nil && *payload.Recurring:
			return automation.CreateInput{}, invalidInput(CronCreateName, "a relative delay creates a one-shot automation and cannot use recurring=true")
		case payload.MaxRuns != nil:
			return automation.CreateInput{}, invalidInput(CronCreateName, "a relative delay runs once and cannot use maxRuns")
		case payload.IntervalUnit != "":
			return automation.CreateInput{}, invalidInput(CronCreateName, "intervalUnit is a recurring carrier and cannot combine with a relative delayMinutes")
		case payload.Interval != nil:
			return automation.CreateInput{}, invalidInput(CronCreateName, "intervalUnit and interval must be set together")
		}
		recurring = false
		delayCopy := delay
		create.RelativeDelayMinutes = &delayCopy
	} else {
		cronExpr := strings.TrimSpace(payload.Cron)
		if cronExpr == "" {
			return automation.CreateInput{}, invalidInput(CronCreateName, "cron is required when delayMinutes is not set")
		}
		if err := automation.ValidateCron(cronExpr); err != nil {
			return automation.CreateInput{}, invalidInput(CronCreateName, "%v", err)
		}
		create.CronExpr = cronExpr
		carrierUnit, carrierInterval, carrierErr := parseIntervalCarrier(CronCreateName, intervalUnit, payload.Interval)
		if carrierErr != nil {
			return automation.CreateInput{}, carrierErr
		}
		if carrierInterval != nil {
			if payload.Recurring != nil && !*payload.Recurring {
				return automation.CreateInput{}, invalidInput(CronCreateName, "intervalUnit is a recurring carrier and requires recurring=true")
			}
			if payload.MaxRuns != nil {
				return automation.CreateInput{}, invalidInput(CronCreateName, "intervalUnit is a recurring carrier and cannot combine with maxRuns")
			}
			recurring = true
			create.IntervalUnit = carrierUnit
			interval := int(*carrierInterval)
			create.Interval = &interval
		}
		if payload.MaxRuns != nil {
			if *payload.MaxRuns < 1 {
				return automation.CreateInput{}, invalidInput(CronCreateName, "maxRuns must be at least 1")
			}
			if recurring {
				return automation.CreateInput{}, invalidInput(CronCreateName, "recurring=true cannot be combined with maxRuns")
			}
		}
	}
	create.Recurring = recurring
	create.MaxRuns = payload.MaxRuns
	return create, nil
}

func validateIntervalUnit(unit string) error {
	if automation.ValidIntervalUnit(unit) {
		return nil
	}
	return fmt.Errorf("intervalUnit %q is not supported", unit)
}

// parseIntervalCarrier validates an optional intervalUnit+interval pair and
// returns the trimmed unit and interval. A nil interval means neither field
// was supplied.
func parseIntervalCarrier(toolName, unit string, interval *int64) (string, *int64, *Error) {
	unit = strings.TrimSpace(unit)
	if unit == "" && interval == nil {
		return "", nil, nil
	}
	if unit == "" || interval == nil {
		return "", nil, invalidInput(toolName, "intervalUnit and interval must be set together")
	}
	if err := validateIntervalUnit(unit); err != nil {
		return "", nil, invalidInput(toolName, "%v", err)
	}
	if *interval < 1 || *interval > maxCarrierInterval {
		return "", nil, invalidInput(toolName, "interval must be an integer from 1 to %d", maxCarrierInterval)
	}
	return unit, interval, nil
}

// guardAutomationMutation rejects the definition-writing tools during a
// scheduled automation turn, including a turn marked without a usable ID.
func guardAutomationMutation(env *Env, toolName string) *Error {
	if env == nil || (!env.AutomationTurn && strings.TrimSpace(env.AutomationID) == "") {
		return nil
	}
	return &Error{
		Type:    "permission_denied",
		Message: toolName + " is not allowed while running a scheduled automation.",
	}
}

// requireAutomations fails closed when no automation service was wired.
func requireAutomations(env *Env) *Error {
	if env != nil && env.Automations != nil {
		return nil
	}
	return &Error{Type: "internal_error", Message: "Scheduled tasks are not available in this build."}
}

func (*CronCreate) Prepare(input json.RawMessage, env *Env) (*Plan, error) {
	if guardErr := guardAutomationMutation(env, CronCreateName); guardErr != nil {
		return nil, guardErr
	}
	create, inputErr := parseCronCreate(input)
	if inputErr != nil {
		return nil, inputErr
	}
	return &Plan{
		Checks: []permission.Check{{Action: permission.ActionAutomationCreate, Resource: "*"}},
		Run: func(ctx context.Context) (*Result, error) {
			if missing := requireAutomations(env); missing != nil {
				return nil, missing
			}
			// A session that already owns a scheduled task cannot create a second
			// one: the conversation stays bound to its one task.
			list, err := env.Automations.List(ctx)
			if err != nil {
				return nil, &Error{
					Type:    "tool_error",
					Message: "Cannot verify whether this session belongs to a scheduled task. Try again later.",
				}
			}
			if env.SessionID != "" {
				for i := range list {
					if list[i].WorkspaceID == env.WorkspaceID && list[i].TargetSessionID == env.SessionID {
						return nil, &Error{
							Type: "tool_error",
							Message: "Cannot create a scheduled task inside a session that already belongs to a scheduled task. " +
								"Ask the user to start a new chat to create another scheduled task.",
						}
					}
				}
			}
			create.WorkspaceID = env.WorkspaceID
			create.TargetSessionID = env.SessionID
			create.Model = env.Model
			created, err := env.Automations.Create(ctx, create)
			if err != nil {
				return nil, automationToolError(err)
			}
			message := fmt.Sprintf("Created automation %s.", created.ID)
			return cronResultJSON(struct {
				Automation CronAutomation `json:"automation"`
				Message    string         `json:"message"`
			}{Automation: cronAutomationFromState(created), Message: message})
		},
	}, nil
}

// ---- CronList ----

// CronList lists the current workspace's scheduled automations.
type CronList struct{}

func (*CronList) Name() string { return CronListName }

func (*CronList) Description() string {
	return "List scheduled automations in the current workspace."
}

func (*CronList) InputSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{}}`)
}

type cronEmptyPayload struct{}

func (*CronList) Prepare(input json.RawMessage, env *Env) (*Plan, error) {
	var payload cronEmptyPayload
	if inputErr := decodeCronInput(CronListName, input, &payload); inputErr != nil {
		return nil, inputErr
	}
	return &Plan{
		Checks: []permission.Check{{Action: permission.ActionAutomationRead, Resource: "*"}},
		Run: func(ctx context.Context) (*Result, error) {
			if missing := requireAutomations(env); missing != nil {
				return nil, missing
			}
			list, err := env.Automations.List(ctx)
			if err != nil {
				return nil, automationToolError(err)
			}
			out := make([]CronAutomation, 0, len(list))
			for i := range list {
				if list[i].WorkspaceID != env.WorkspaceID {
					continue
				}
				out = append(out, cronAutomationFromState(&list[i]))
			}
			return cronResultJSON(struct {
				Automations []CronAutomation `json:"automations"`
			}{Automations: out})
		},
	}, nil
}

// ---- CronUpdate ----

// CronUpdate changes selected fields of an existing scheduled automation.
type CronUpdate struct{}

func (*CronUpdate) Name() string { return CronUpdateName }

func (*CronUpdate) Description() string {
	return "Update selected definition fields of an existing scheduled automation in the current workspace " +
		"while preserving its id and run history. Use CronList first when the automation id is not already " +
		"known; never guess an id. Always pass title on every CronUpdate and rewrite it so it describes the " +
		"task after the update, keeping the user's natural-language schedule phrase consistent with cron; " +
		"for example, changing every 5 minutes to every 6 minutes must also update the title. Apart from the " +
		"required synchronized title, only pass fields the user asked to change; omitted fields preserve " +
		"their existing values. Interpret cron in the user's local timezone using five fields (minute hour " +
		"day-of-month month day-of-week) and never convert to UTC. To create or change every N " +
		"minutes/hours/days/weeks/months/years, pass intervalUnit and interval (1-200) together for every " +
		"N-unit schedule with a legal compatible cron; omit the pair only when preserving or using an " +
		"ordinary calendar cron schedule. Use numeric maxRuns only with recurring=false; setting " +
		"recurring=true clears any old finite limit automatically, and null clears the limit only with " +
		"recurring=true in the same update. Never combine recurring=true with numeric maxRuns. " +
		"CronUpdate cannot change workspace, session binding, model, provider, mode, thought level, run " +
		"count, history, or enabled state. Do not simulate an update by deleting and recreating the " +
		"automation. After a successful update, reply with only a brief confirmation and do not restate " +
		"the automation fields in a fenced code block or simulate a text file because the UI renders the " +
		"updated automation card."
}

func (*CronUpdate) InputSchema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "id": {"type": "string", "minLength": 1, "description": "Automation id returned by CronCreate or CronList."},
    "cron": {"type": "string", "minLength": 1, "description": "Replacement standard 5-field cron expression in the user's local timezone. Omit to preserve the existing schedule."},
    "prompt": {"type": "string", "minLength": 1, "description": "Replacement prompt for future scheduled fires. Omit to preserve the existing prompt."},
    "title": {"type": "string", "minLength": 1, "maxLength": 200, "description": "Required synchronized automation title describing the task after this update, keeping the user's schedule phrase consistent with cron."},
    "recurring": {"type": "boolean", "description": "Replacement recurrence mode: true repeats indefinitely and clears any old finite maxRuns limit; false is finite. Do not combine true with numeric maxRuns."},
    "maxRuns": {"type": ["integer", "null"], "minimum": 1, "description": "Replacement maximum successful scheduled dispatch count for recurring=false. null clears the existing limit and is valid only with recurring=true in the same update."},
    "intervalUnit": {"type": "string", "enum": ["minute", "hourly", "daily", "weekly", "monthly", "yearly"], "description": "Switch this automation to a recurring interval. Pair with interval and a legal compatible cron."},
    "interval": {"type": "integer", "minimum": 1, "maximum": 200, "description": "Integer interval paired with intervalUnit."}
  },
  "required": ["id", "title"]
}`)
}

// optionalInt64 distinguishes an omitted field, an explicit null, and a
// numeric value in CronUpdate's partial payload.
type optionalInt64 struct {
	Set   bool
	Null  bool
	Value int64
}

func (o *optionalInt64) UnmarshalJSON(data []byte) error {
	o.Set = true
	if string(data) == "null" {
		o.Null = true
		return nil
	}
	var value int64
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	o.Value = value
	return nil
}

type cronUpdatePayload struct {
	ID           string        `json:"id"`
	Cron         *string       `json:"cron"`
	Prompt       *string       `json:"prompt"`
	Title        string        `json:"title"`
	Recurring    *bool         `json:"recurring"`
	MaxRuns      optionalInt64 `json:"maxRuns"`
	IntervalUnit string        `json:"intervalUnit"`
	Interval     *int64        `json:"interval"`
}

func parseCronUpdate(input json.RawMessage) (cronUpdatePayload, *Error) {
	var payload cronUpdatePayload
	if inputErr := decodeCronInput(CronUpdateName, input, &payload); inputErr != nil {
		return cronUpdatePayload{}, inputErr
	}
	payload.ID = strings.TrimSpace(payload.ID)
	payload.Title = strings.TrimSpace(payload.Title)
	payload.IntervalUnit = strings.TrimSpace(payload.IntervalUnit)
	switch {
	case payload.ID == "":
		return cronUpdatePayload{}, invalidInput(CronUpdateName, "id is required")
	case payload.Title == "":
		return cronUpdatePayload{}, invalidInput(CronUpdateName, "title is required")
	case utf8.RuneCountInString(payload.Title) > maxCronTitleRunes:
		return cronUpdatePayload{}, invalidInput(CronUpdateName, "title is longer than %d characters", maxCronTitleRunes)
	}
	if payload.Cron != nil {
		value := strings.TrimSpace(*payload.Cron)
		if value == "" {
			return cronUpdatePayload{}, invalidInput(CronUpdateName, "cron cannot be empty")
		}
		if err := automation.ValidateCron(value); err != nil {
			return cronUpdatePayload{}, invalidInput(CronUpdateName, "%v", err)
		}
		payload.Cron = &value
	}
	if payload.Prompt != nil {
		value := strings.TrimSpace(*payload.Prompt)
		if value == "" {
			return cronUpdatePayload{}, invalidInput(CronUpdateName, "prompt cannot be empty")
		}
		if len(value) > maxCronPromptBytes {
			return cronUpdatePayload{}, &Error{Type: "content_too_large", Message: "The prompt is larger than 256 KiB."}
		}
		payload.Prompt = &value
	}
	carrierUnit, carrierInterval, carrierErr := parseIntervalCarrier(CronUpdateName, payload.IntervalUnit, payload.Interval)
	if carrierErr != nil {
		return cronUpdatePayload{}, carrierErr
	}
	payload.IntervalUnit = carrierUnit
	payload.Interval = carrierInterval
	if carrierInterval != nil {
		if payload.Recurring != nil && !*payload.Recurring {
			return cronUpdatePayload{}, invalidInput(CronUpdateName, "intervalUnit is a recurring carrier and cannot combine with recurring=false")
		}
		if payload.MaxRuns.Set && (!payload.MaxRuns.Null || payload.Recurring == nil || !*payload.Recurring) {
			return cronUpdatePayload{}, invalidInput(CronUpdateName, "intervalUnit is a recurring carrier and only allows maxRuns=null with recurring=true")
		}
	}
	if payload.MaxRuns.Set {
		if payload.MaxRuns.Null {
			if payload.Recurring == nil || !*payload.Recurring {
				return cronUpdatePayload{}, invalidInput(CronUpdateName, "clearing maxRuns requires recurring=true in the same update")
			}
		} else {
			if payload.MaxRuns.Value < 1 {
				return cronUpdatePayload{}, invalidInput(CronUpdateName, "maxRuns must be at least 1")
			}
			if payload.Recurring != nil && *payload.Recurring {
				return cronUpdatePayload{}, invalidInput(CronUpdateName, "recurring=true cannot be combined with a numeric maxRuns")
			}
		}
	}
	return payload, nil
}

func (*CronUpdate) Prepare(input json.RawMessage, env *Env) (*Plan, error) {
	if guardErr := guardAutomationMutation(env, CronUpdateName); guardErr != nil {
		return nil, guardErr
	}
	payload, inputErr := parseCronUpdate(input)
	if inputErr != nil {
		return nil, inputErr
	}
	return &Plan{
		Checks: []permission.Check{{Action: permission.ActionAutomationUpdate, Resource: payload.ID}},
		Run: func(ctx context.Context) (*Result, error) {
			if missing := requireAutomations(env); missing != nil {
				return nil, missing
			}
			existing, err := env.Automations.Get(ctx, payload.ID)
			if err != nil {
				if errors.Is(err, state.ErrNotFound) {
					return nil, &Error{Type: "tool_error", Message: fmt.Sprintf("Automation %s was not found in the current workspace.", payload.ID)}
				}
				return nil, automationToolError(err)
			}
			if existing.WorkspaceID != env.WorkspaceID {
				return nil, &Error{Type: "tool_error", Message: fmt.Sprintf("Automation %s was not found in the current workspace.", payload.ID)}
			}
			update, mergeErr := mergeAutomationUpdate(existing, payload)
			if mergeErr != nil {
				return nil, mergeErr
			}
			updated, err := env.Automations.Update(ctx, payload.ID, update)
			if err != nil {
				return nil, automationToolError(err)
			}
			message := fmt.Sprintf("Updated automation %s.", updated.ID)
			return cronResultJSON(struct {
				Automation CronAutomation `json:"automation"`
				Message    string         `json:"message"`
			}{Automation: cronAutomationFromState(updated), Message: message})
		},
	}, nil
}

func mergeAutomationUpdate(existing *state.Automation, payload cronUpdatePayload) (automation.UpdateInput, *Error) {
	cronExpr := existing.CronExpr
	cronChanged := false
	if payload.Cron != nil {
		cronExpr = *payload.Cron
		cronChanged = cronExpr != existing.CronExpr
	}
	prompt := existing.Prompt
	if payload.Prompt != nil {
		prompt = *payload.Prompt
	}
	recurring := existing.Recurring
	if payload.Recurring != nil {
		recurring = *payload.Recurring
	}
	maxRuns := cloneInt64(existing.MaxRuns)
	if payload.MaxRuns.Set {
		if payload.MaxRuns.Null {
			maxRuns = nil
		} else {
			value := payload.MaxRuns.Value
			maxRuns = &value
		}
	} else if payload.Recurring != nil && *payload.Recurring {
		// Switching to an indefinite schedule clears an old finite limit.
		maxRuns = nil
	}
	hasInterval := payload.IntervalUnit != "" || payload.Interval != nil
	if hasInterval {
		recurring = true
		maxRuns = nil
	}
	if recurring && maxRuns != nil {
		return automation.UpdateInput{}, invalidInput(CronUpdateName, "recurring=true cannot be combined with maxRuns")
	}
	rule, parseErr := automation.ParseRule(existing.ScheduleRuleJSON)
	if parseErr != nil {
		rule = nil
	}
	var scheduleRule *automation.ScheduleRule
	switch {
	case hasInterval:
		// The interval carrier is authoritative and service-normalized; no
		// stale stored rule is forwarded.
		scheduleRule = nil
	case cronChanged:
		// A changed cron invalidates the old rule; the service infers a minute
		// anchor when the new expression is */N.
		scheduleRule = nil
	default:
		scheduleRule = rule
	}
	update := automation.UpdateInput{
		Title: payload.Title, Prompt: prompt, CronExpr: cronExpr,
		Model: existing.Model, Recurring: recurring, MaxRuns: maxRuns,
		EndAt: cloneInt64(existing.EndAt), ScheduleRule: scheduleRule,
		IntervalUnit: payload.IntervalUnit,
	}
	if hasInterval {
		interval := int(*payload.Interval)
		update.Interval = &interval
	}
	return update, nil
}

// ---- CronDelete ----

// CronDelete deletes a scheduled automation from the current workspace.
type CronDelete struct{}

func (*CronDelete) Name() string { return CronDeleteName }

func (*CronDelete) Description() string {
	return "Delete a scheduled automation from the current workspace by automation id."
}

func (*CronDelete) InputSchema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "id": {"type": "string", "minLength": 1, "description": "Automation id returned by CronCreate or CronList."}
  },
  "required": ["id"]
}`)
}

type cronDeletePayload struct {
	ID string `json:"id"`
}

func (*CronDelete) Prepare(input json.RawMessage, env *Env) (*Plan, error) {
	if guardErr := guardAutomationMutation(env, CronDeleteName); guardErr != nil {
		return nil, guardErr
	}
	var payload cronDeletePayload
	if inputErr := decodeCronInput(CronDeleteName, input, &payload); inputErr != nil {
		return nil, inputErr
	}
	payload.ID = strings.TrimSpace(payload.ID)
	if payload.ID == "" {
		return nil, invalidInput(CronDeleteName, "id is required")
	}
	return &Plan{
		Checks: []permission.Check{{Action: permission.ActionAutomationDelete, Resource: payload.ID}},
		Run: func(ctx context.Context) (*Result, error) {
			if missing := requireAutomations(env); missing != nil {
				return nil, missing
			}
			existing, err := env.Automations.Get(ctx, payload.ID)
			if err != nil {
				if errors.Is(err, state.ErrNotFound) {
					return deletedAutomationResult(payload.ID, false)
				}
				return nil, automationToolError(err)
			}
			if existing.WorkspaceID != env.WorkspaceID {
				return deletedAutomationResult(payload.ID, false)
			}
			if err := env.Automations.Delete(ctx, payload.ID); err != nil {
				if errors.Is(err, state.ErrNotFound) {
					return deletedAutomationResult(payload.ID, false)
				}
				return nil, automationToolError(err)
			}
			return deletedAutomationResult(payload.ID, true)
		},
	}, nil
}

func deletedAutomationResult(id string, deleted bool) (*Result, error) {
	message := fmt.Sprintf("Automation %s was not found in the current workspace.", id)
	if deleted {
		message = fmt.Sprintf("Deleted automation %s.", id)
	}
	return cronResultJSON(struct {
		Deleted bool   `json:"deleted"`
		ID      string `json:"id"`
		Message string `json:"message"`
	}{Deleted: deleted, ID: id, Message: message})
}

// ---- CronPauseSelf ----

// CronPauseSelf pauses only the automation whose run the model is executing.
type CronPauseSelf struct{}

func (*CronPauseSelf) Name() string { return CronPauseSelfName }

func (*CronPauseSelf) Description() string {
	return "Pause the scheduled automation that triggered the current run so it stops running on schedule " +
		"until the user resumes it. It only targets the automation of this run, takes no input, and cannot " +
		"change the automation definition. Call it only when the stop condition written in the automation " +
		"prompt is met; do not call it to skip a single run, finish the run normally instead. After pausing, " +
		"briefly tell the user the automation was paused and why."
}

func (*CronPauseSelf) InputSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{}}`)
}

func (*CronPauseSelf) Prepare(input json.RawMessage, env *Env) (*Plan, error) {
	automationID := ""
	if env != nil {
		automationID = strings.TrimSpace(env.AutomationID)
	}
	if automationID == "" {
		return nil, &Error{
			Type:    "permission_denied",
			Message: "CronPauseSelf is only available while running a scheduled automation.",
		}
	}
	var payload cronEmptyPayload
	if inputErr := decodeCronInput(CronPauseSelfName, input, &payload); inputErr != nil {
		return nil, inputErr
	}
	return &Plan{
		Checks: []permission.Check{{Action: permission.ActionAutomationPause, Resource: automationID}},
		Run: func(ctx context.Context) (*Result, error) {
			if missing := requireAutomations(env); missing != nil {
				return nil, missing
			}
			existing, err := env.Automations.Get(ctx, automationID)
			paused := false
			if err == nil && existing.WorkspaceID == env.WorkspaceID {
				paused, err = env.Automations.Pause(ctx, automationID)
			}
			if err != nil && !errors.Is(err, state.ErrNotFound) {
				return nil, automationToolError(err)
			}
			message := fmt.Sprintf("Automation %s is not active (already paused, completed, failed, or deleted), so nothing changed.", automationID)
			if paused {
				message = fmt.Sprintf("Paused automation %s. It will not run on schedule until the user resumes it.", automationID)
			}
			return cronResultJSON(struct {
				Paused  bool   `json:"paused"`
				ID      string `json:"id"`
				Message string `json:"message"`
			}{Paused: paused, ID: automationID, Message: message})
		},
	}, nil
}
