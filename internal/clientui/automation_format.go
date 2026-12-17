package clientui

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clienttext"
)

// Scheduled-task presentation helpers: the cron builder, human-readable
// schedule summaries, lifecycle and run status derivation, and local-time
// formatting. They mirror ZCode's settings/automationFormat.ts and
// automationCardSchedule.ts so both shells share one vocabulary.

// Automation frequencies, in the reference's menu order.
var AutomationFrequencies = []string{"hourly", "daily", "weekdays", "weekly", "monthly", "custom"}

// AutomationWeekdayOrder is the weekday display order (Monday first, Sunday
// last), matching the reference's WEEKDAY_ORDER.
var AutomationWeekdayOrder = []int{1, 2, 3, 4, 5, 6, 0}

// AutomationStatusFilters are the list page's status filter pills.
var AutomationStatusFilters = []string{"all", "inProgress", "completed", "failed"}

// CronBuilderState is the schedule editor's live builder state.
type CronBuilderState struct {
	Frequency         string
	Hour              int
	Minute            int
	Weekdays          []int
	DayOfMonth        int
	RawExpr           string
	CustomInterval    int
	CustomUnit        string
	CustomWeekdays    []int
	CustomMonthDays   []int
	CustomMonth       int
	CustomMonthlyMode string
}

func message(c *ui.Context, key string, args map[string]any) string {
	return clienttext.Msg(c, key, args)
}

// DefaultAutomationBuilder is a new task's default schedule: daily at 09:00,
// before the user adds a schedule.
func DefaultAutomationBuilder() CronBuilderState {
	return CronBuilderState{
		Frequency: "daily", Hour: 9, Minute: 0, Weekdays: []int{1}, DayOfMonth: 1,
		RawExpr: "0 9 * * *", CustomInterval: 1, CustomUnit: "daily",
		CustomWeekdays: []int{1}, CustomMonthDays: []int{1},
		CustomMonth: int(time.Now().Month()), CustomMonthlyMode: "date",
	}
}

// InitialAutomationBuilder parses a stored task's schedule into builder state.
// A stored schedule rule wins and opens in custom mode.
func InitialAutomationBuilder(cronExpr string, rule *clientcore.AutomationScheduleRule) CronBuilderState {
	parsed := ParseCronToBuilder(cronExpr)
	if rule == nil {
		return parsed
	}
	month := int(time.UnixMilli(rule.AnchorAt).Month())
	if len(rule.Months) > 0 {
		month = rule.Months[0]
	}
	weekdays := append([]int(nil), rule.Weekdays...)
	if len(weekdays) == 0 {
		weekdays = []int{1}
	}
	monthDays := append([]int(nil), rule.MonthDays...)
	if len(monthDays) == 0 {
		monthDays = []int{1}
	}
	mode := rule.MonthlyMode
	if mode == "" {
		mode = "date"
	}
	parsed.Frequency = "custom"
	parsed.Hour = rule.Hour
	parsed.Minute = rule.Minute
	parsed.CustomInterval = rule.Interval
	parsed.CustomUnit = rule.Unit
	parsed.CustomWeekdays = weekdays
	parsed.CustomMonthDays = monthDays
	parsed.CustomMonth = month
	parsed.CustomMonthlyMode = mode
	return parsed
}

// ScheduleRuleFromBuilder converts custom builder state into the wire rule;
// standard frequencies have no rule.
func ScheduleRuleFromBuilder(state CronBuilderState, anchorAt int64) *clientcore.AutomationScheduleRule {
	if state.Frequency != "custom" {
		return nil
	}
	rule := &clientcore.AutomationScheduleRule{
		Unit: state.CustomUnit, Interval: state.CustomInterval,
		Hour: state.Hour, Minute: state.Minute, AnchorAt: anchorAt,
		Weekdays:    append([]int(nil), state.CustomWeekdays...),
		MonthDays:   append([]int(nil), state.CustomMonthDays...),
		MonthlyMode: state.CustomMonthlyMode,
	}
	if state.CustomUnit == "yearly" {
		rule.Months = []int{state.CustomMonth}
	}
	return rule
}

// IsAutomationFrequency reports whether value is one of the builder's
// frequency keys.
func IsAutomationFrequency(value string) bool {
	for _, known := range AutomationFrequencies {
		if known == value {
			return true
		}
	}
	return false
}

// IsCustomRepeatUnit reports whether value is a valid custom repeat unit.
func IsCustomRepeatUnit(value string) bool {
	switch value {
	case "minute", "hourly", "daily", "weekly", "monthly", "yearly":
		return true
	}
	return false
}

func pad2(value int) string {
	if value < 10 {
		return "0" + strconv.Itoa(value)
	}
	return strconv.Itoa(value)
}

// BuildCronExpr assembles builder state into a five-field cron expression.
func BuildCronExpr(state CronBuilderState) string {
	switch state.Frequency {
	case "hourly":
		return fmt.Sprintf("%d * * * *", state.Minute)
	case "daily":
		return fmt.Sprintf("%d %d * * *", state.Minute, state.Hour)
	case "weekdays":
		return fmt.Sprintf("%d %d * * 1-5", state.Minute, state.Hour)
	case "weekly":
		days := "*"
		if len(state.Weekdays) > 0 {
			sorted := append([]int(nil), state.Weekdays...)
			sortInts(sorted)
			parts := make([]string, len(sorted))
			for i, day := range sorted {
				parts[i] = strconv.Itoa(day)
			}
			days = strings.Join(parts, ",")
		}
		return fmt.Sprintf("%d %d * * %s", state.Minute, state.Hour, days)
	case "monthly":
		return fmt.Sprintf("%d %d %d * *", state.Minute, state.Hour, state.DayOfMonth)
	case "custom":
		interval := state.CustomInterval
		if interval < 1 {
			interval = 1
		}
		switch state.CustomUnit {
		case "minute":
			if interval <= 59 {
				return fmt.Sprintf("*/%d * * * *", interval)
			}
			return "* * * * *"
		case "hourly":
			if interval <= 24 {
				return fmt.Sprintf("%d */%d * * *", state.Minute, interval)
			}
			return fmt.Sprintf("%d * * * *", state.Minute)
		case "daily":
			if interval <= 31 {
				return fmt.Sprintf("%d %d */%d * *", state.Minute, state.Hour, interval)
			}
			return fmt.Sprintf("%d %d * * *", state.Minute, state.Hour)
		case "weekly":
			days := "1"
			if len(state.CustomWeekdays) > 0 {
				parts := make([]string, len(state.CustomWeekdays))
				for i, day := range state.CustomWeekdays {
					parts[i] = strconv.Itoa(day)
				}
				days = strings.Join(parts, ",")
			}
			return fmt.Sprintf("%d %d * * %s", state.Minute, state.Hour, days)
		case "monthly":
			if state.CustomMonthlyMode == "weekday" {
				day := 1
				if len(state.CustomWeekdays) > 0 {
					day = state.CustomWeekdays[0]
				}
				return fmt.Sprintf("%d %d * * %d#1", state.Minute, state.Hour, day)
			}
			days := "1"
			if len(state.CustomMonthDays) > 0 {
				parts := make([]string, len(state.CustomMonthDays))
				for i, day := range state.CustomMonthDays {
					parts[i] = strconv.Itoa(day)
				}
				days = strings.Join(parts, ",")
			}
			return fmt.Sprintf("%d %d %s * *", state.Minute, state.Hour, days)
		default: // yearly
			month := state.CustomMonth
			if month < 1 {
				month = 1
			}
			if month > 12 {
				month = 12
			}
			day := time.Now().Day()
			if len(state.CustomMonthDays) > 0 {
				day = state.CustomMonthDays[0]
			}
			return fmt.Sprintf("%d %d %d %d *", state.Minute, state.Hour, day, month)
		}
	}
	return strings.TrimSpace(state.RawExpr)
}

func sortInts(values []int) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}

// ParseCronToBuilder parses a stored cron expression back into builder state;
// an expression the builder cannot express lands in custom mode.
func ParseCronToBuilder(expr string) CronBuilderState {
	fallback := CronBuilderState{
		Frequency: "custom", Hour: 9, Minute: 0, Weekdays: []int{1}, DayOfMonth: 1,
		RawExpr: expr, CustomInterval: 1, CustomUnit: "daily",
		CustomWeekdays: []int{1}, CustomMonthDays: []int{1},
		CustomMonth: int(time.Now().Month()), CustomMonthlyMode: "date",
	}
	parts := strings.Fields(strings.TrimSpace(expr))
	if len(parts) != 5 {
		return fallback
	}
	min, hr, dom, mon, dow := parts[0], parts[1], parts[2], parts[3], parts[4]
	isNum := func(v string) bool {
		if v == "" {
			return false
		}
		for _, r := range v {
			if r < '0' || r > '9' {
				return false
			}
		}
		return true
	}
	minNum, _ := strconv.Atoi(min)
	hrNum, _ := strconv.Atoi(hr)
	if m := regexStep(min); m > 0 && hr == "*" && dom == "*" && mon == "*" && dow == "*" {
		fallback.Frequency = "custom"
		fallback.CustomInterval = m
		fallback.CustomUnit = "minute"
		return fallback
	}
	if m := regexStep(hr); isNum(min) && m > 0 && dom == "*" && mon == "*" && dow == "*" {
		fallback.Frequency = "custom"
		fallback.Minute = minNum
		fallback.CustomInterval = m
		fallback.CustomUnit = "hourly"
		return fallback
	}
	if m := regexStep(dom); isNum(min) && isNum(hr) && m > 0 && mon == "*" && dow == "*" {
		fallback.Frequency = "custom"
		fallback.Hour = hrNum
		fallback.Minute = minNum
		fallback.CustomInterval = m
		fallback.CustomUnit = "daily"
		return fallback
	}
	if isNum(min) && hr == "*" && dom == "*" && mon == "*" && dow == "*" {
		fallback.Frequency = "hourly"
		fallback.Minute = minNum
		return fallback
	}
	if isNum(min) && isNum(hr) && dom == "*" && mon == "*" && dow == "*" {
		fallback.Frequency = "daily"
		fallback.Hour = hrNum
		fallback.Minute = minNum
		return fallback
	}
	if isNum(min) && isNum(hr) && dom == "*" && mon == "*" && dow == "1-5" {
		fallback.Frequency = "weekdays"
		fallback.Hour = hrNum
		fallback.Minute = minNum
		return fallback
	}
	if isNum(min) && isNum(hr) && dom == "*" && mon == "*" && dow != "*" {
		var days []int
		for _, token := range strings.Split(dow, ",") {
			if d, err := strconv.Atoi(token); err == nil && d >= 0 && d <= 6 {
				days = append(days, d)
			}
		}
		if len(days) > 0 {
			fallback.Frequency = "weekly"
			fallback.Hour = hrNum
			fallback.Minute = minNum
			fallback.Weekdays = days
			return fallback
		}
	}
	if isNum(min) && isNum(hr) && isNum(dom) && isNum(mon) && dow == "*" {
		monthNum, _ := strconv.Atoi(mon)
		dayNum, _ := strconv.Atoi(dom)
		if monthNum >= 1 && monthNum <= 12 {
			fallback.Frequency = "custom"
			fallback.Hour = hrNum
			fallback.Minute = minNum
			fallback.CustomUnit = "yearly"
			fallback.CustomMonth = monthNum
			fallback.CustomMonthDays = []int{dayNum}
			return fallback
		}
	}
	if isNum(min) && isNum(hr) && isNum(dom) && mon == "*" && dow == "*" {
		fallback.Frequency = "monthly"
		fallback.Hour = hrNum
		fallback.Minute = minNum
		dayNum, _ := strconv.Atoi(dom)
		fallback.DayOfMonth = dayNum
		return fallback
	}
	return fallback
}

// regexStep parses the */N token, returning N (0 when the token is not a
// step expression).
func regexStep(token string) int {
	if !strings.HasPrefix(token, "*/") {
		return 0
	}
	value, err := strconv.Atoi(strings.TrimPrefix(token, "*/"))
	if err != nil || value < 1 {
		return 0
	}
	return value
}

func weekdayLabel(c *ui.Context, day int) string {
	return message(c, fmt.Sprintf("automations.weekday.%d", day), nil)
}

// DescribeCronBuilder renders builder state as the schedule's human summary.
func DescribeCronBuilder(c *ui.Context, state CronBuilderState) string {
	clock := pad2(state.Hour) + ":" + pad2(state.Minute)
	switch state.Frequency {
	case "hourly":
		return message(c, "automations.schedule.hourly", map[string]any{"minute": pad2(state.Minute)})
	case "daily":
		return message(c, "automations.schedule.daily", map[string]any{"time": clock})
	case "weekdays":
		return message(c, "automations.schedule.weekdays", map[string]any{"time": clock})
	case "weekly":
		ordered := orderedWeekdays(state.Weekdays)
		labels := make([]string, len(ordered))
		for i, day := range ordered {
			labels[i] = weekdayLabel(c, day)
		}
		return message(c, "automations.schedule.weekly", map[string]any{
			"days": strings.Join(labels, "、"), "time": clock,
		})
	case "monthly":
		return message(c, "automations.schedule.monthly", map[string]any{
			"day": strconv.Itoa(state.DayOfMonth), "time": clock,
		})
	case "custom":
		switch state.CustomUnit {
		case "minute":
			return message(c, "automations.schedule.customMinutes", map[string]any{
				"interval": strconv.Itoa(state.CustomInterval),
			})
		case "hourly":
			return message(c, "automations.schedule.customHourly", map[string]any{
				"interval": strconv.Itoa(state.CustomInterval), "time": pad2(state.Minute),
			})
		case "weekly":
			ordered := orderedWeekdays(state.CustomWeekdays)
			labels := make([]string, len(ordered))
			for i, day := range ordered {
				labels[i] = weekdayLabel(c, day)
			}
			return message(c, "automations.schedule.customWeekly", map[string]any{
				"interval": strconv.Itoa(state.CustomInterval),
				"days":     strings.Join(labels, message(c, "automations.weekday.separator", nil)),
				"time":     clock,
			})
		case "monthly":
			if state.CustomMonthlyMode == "weekday" {
				day := 1
				if len(state.CustomWeekdays) > 0 {
					day = state.CustomWeekdays[0]
				}
				return message(c, "automations.schedule.customMonthlyWeekday", map[string]any{
					"interval": strconv.Itoa(state.CustomInterval),
					"day":      weekdayLabel(c, day), "time": clock,
				})
			}
			days := make([]string, len(state.CustomMonthDays))
			for i, day := range state.CustomMonthDays {
				days[i] = strconv.Itoa(day)
			}
			return message(c, "automations.schedule.customMonthlyDates", map[string]any{
				"interval": strconv.Itoa(state.CustomInterval),
				"days":     strings.Join(days, ", "), "time": clock,
			})
		case "yearly":
			day := 1
			if len(state.CustomMonthDays) > 0 {
				day = state.CustomMonthDays[0]
			}
			return message(c, "automations.schedule.customYearly", map[string]any{
				"interval": strconv.Itoa(state.CustomInterval),
				"month":    strconv.Itoa(state.CustomMonth),
				"day":      strconv.Itoa(day), "time": clock,
			})
		default:
			return message(c, "automations.schedule.custom", map[string]any{
				"interval": strconv.Itoa(state.CustomInterval),
				"unit":     message(c, "automations.customRepeat.unit.day", nil),
				"time":     clock,
			})
		}
	}
	return state.RawExpr
}

func orderedWeekdays(days []int) []int {
	out := make([]int, 0, len(days))
	for _, candidate := range AutomationWeekdayOrder {
		for _, day := range days {
			if day == candidate {
				out = append(out, day)
				break
			}
		}
	}
	return out
}

// DescribeCron renders a cron expression as a human summary when the builder
// recognizes it, else the generic custom label.
func DescribeCron(c *ui.Context, expr string) string {
	normalized := strings.Join(strings.Fields(expr), " ")
	if m := minuteIntervalPattern(normalized); m > 0 {
		return message(c, "automations.schedule.customMinutes", map[string]any{"interval": strconv.Itoa(m)})
	}
	parts := strings.Fields(normalized)
	if len(parts) == 5 && isDigits(parts[0]) && isDigits(parts[1]) && isDigits(parts[2]) && isDigits(parts[3]) && parts[4] == "*" {
		return message(c, "automations.frequency.custom", nil)
	}
	builder := ParseCronToBuilder(normalized)
	if builder.Frequency == "custom" && BuildCronExpr(builder) != normalized {
		return message(c, "automations.frequency.custom", nil)
	}
	return DescribeCronBuilder(c, builder)
}

func minuteIntervalPattern(expr string) int {
	parts := strings.Fields(expr)
	if len(parts) != 5 || !strings.HasPrefix(parts[0], "*/") || parts[1] != "*" || parts[2] != "*" || parts[3] != "*" || parts[4] != "*" {
		return 0
	}
	return regexStep(parts[0])
}

func isDigits(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// DescribeAutomationCardSchedule renders a task card's schedule summary,
// preferring the authoritative rule over the display cron.
func DescribeAutomationCardSchedule(c *ui.Context, cronExpr string, rule *clientcore.AutomationScheduleRule, recurring bool, maxRuns int64) string {
	if !recurring && (maxRuns == 0 || maxRuns <= 1) {
		return message(c, "automations.frequency.custom", nil)
	}
	if rule != nil {
		// Rebuild builder state from the rule's fields without needing a cron
		// expression; the custom branch reads only the custom fields.
		builder := CronBuilderState{
			Frequency: "custom", Hour: rule.Hour, Minute: rule.Minute,
			CustomInterval: rule.Interval, CustomUnit: rule.Unit,
			CustomWeekdays:    append([]int(nil), rule.Weekdays...),
			CustomMonthDays:   append([]int(nil), rule.MonthDays...),
			CustomMonthlyMode: rule.MonthlyMode,
		}
		if len(builder.CustomWeekdays) == 0 {
			builder.CustomWeekdays = []int{1}
		}
		if len(builder.CustomMonthDays) == 0 {
			builder.CustomMonthDays = []int{1}
		}
		if builder.CustomMonthlyMode == "" {
			builder.CustomMonthlyMode = "date"
		}
		builder.CustomMonth = int(time.UnixMilli(rule.AnchorAt).Month())
		if len(rule.Months) > 0 {
			builder.CustomMonth = rule.Months[0]
		}
		return DescribeCronBuilder(c, builder)
	}
	return DescribeCron(c, cronExpr)
}

// AutomationStatus resolves the card and edit page status kind.
func AutomationStatus(lifecycle string, enabled bool) string {
	switch lifecycle {
	case "failed":
		return "failed"
	case "completed":
		return "completed"
	case "paused":
		return "paused"
	}
	if !enabled {
		return "paused"
	}
	return "active"
}

// AutomationHasFailure reports whether the card shows the failure badge.
func AutomationHasFailure(lifecycle, dispatchStatus, lastError string) bool {
	return lifecycle == "failed" || dispatchStatus == "failed_to_dispatch" || strings.TrimSpace(lastError) != ""
}

// AutomationCanRestart reports whether the task offers restart.
func AutomationCanRestart(lifecycle string) bool { return lifecycle == "failed" }

// AutomationCanToggle reports whether the task offers pause/resume.
func AutomationCanToggle(lifecycle string) bool {
	return lifecycle != "completed" && lifecycle != "failed"
}

// AutomationRunStatus resolves a run record's display status.
func AutomationRunStatus(dispatchStatus, outcome string) string {
	if dispatchStatus == "skipped" {
		return "skipped"
	}
	if dispatchStatus == "failed_to_dispatch" {
		return "failed"
	}
	switch outcome {
	case "succeeded":
		return "succeeded"
	case "failed":
		return "failed"
	case "stopped":
		return "stopped"
	default:
		return "running"
	}
}

// AutomationNextRunText returns the card's relative next-run suffix, or "" when
// the timestamp is in the past or missing.
func AutomationNextRunText(c *ui.Context, ts, now int64) string {
	if ts <= 0 || ts <= now {
		return ""
	}
	if ts-now <= 30*24*60*60*1000 {
		return formatRelativeToNow(c, ts, now)
	}
	return FormatDateTime(ts)
}

// FormatRelativeToNow renders a timestamp relative to now in the current
// locale's short form.
func formatRelativeToNow(c *ui.Context, ts, now int64) string {
	diff := ts - now
	future := diff >= 0
	abs := diff
	if abs < 0 {
		abs = -abs
	}
	const minute, hour, day = int64(60_000), int64(60 * 60_000), int64(24 * 60 * 60_000)
	if abs < minute {
		if future {
			return message(c, "automations.time.soon", nil)
		}
		return message(c, "automations.time.justNow", nil)
	}
	var value int64
	var unit string
	switch {
	case abs < hour:
		value = (abs + minute/2) / minute
		unit = "automations.time.minutes"
	case abs < day:
		value = (abs + hour/2) / hour
		unit = "automations.time.hours"
	default:
		value = (abs + day/2) / day
		unit = "automations.time.days"
	}
	amount := message(c, unit, map[string]any{"value": strconv.FormatInt(value, 10)})
	if future {
		return message(c, "automations.time.in", map[string]any{"amount": amount})
	}
	return message(c, "automations.time.ago", map[string]any{"amount": amount})
}

// FormatDateTime renders a Unix-millisecond timestamp as YYYY-MM-DD HH:MM in
// local time.
func FormatDateTime(ts int64) string {
	if ts <= 0 {
		return "-"
	}
	t := time.UnixMilli(ts)
	return fmt.Sprintf("%04d-%02d-%02d %02d:%02d", t.Year(), int(t.Month()), t.Day(), t.Hour(), t.Minute())
}

// FormatDuration renders the elapsed time between two timestamps.
func FormatDuration(start, end int64) string {
	if start <= 0 || end <= 0 || end < start {
		return "-"
	}
	totalSec := (end - start + 500) / 1000
	minutes := totalSec / 60
	seconds := totalSec % 60
	if minutes <= 0 {
		return fmt.Sprintf("%ds", seconds)
	}
	return fmt.Sprintf("%dm %ds", minutes, seconds)
}

// FormatGmtOffset renders the local timezone as GMT+8 or GMT+5:30.
func FormatGmtOffset() string {
	_, offset := time.Now().Zone()
	if offset == 0 {
		return "GMT"
	}
	sign := "+"
	if offset < 0 {
		sign = "-"
		offset = -offset
	}
	hours := offset / 3600
	minutes := (offset % 3600) / 60
	if minutes > 0 {
		return fmt.Sprintf("GMT%s%d:%02d", sign, hours, minutes)
	}
	return fmt.Sprintf("GMT%s%d", sign, hours)
}

// DaysInMonth returns the number of days in a 1-based month (leap-year
// February 29 so every selectable date stays valid).
func DaysInMonth(month int) int {
	switch month {
	case 4, 6, 9, 11:
		return 30
	case 2:
		return 29
	default:
		return 31
	}
}

// FormatMonthDay renders "M 月 D 日" / "M/D" for the yearly picker.
func FormatMonthDay(c *ui.Context, month, day int) string {
	return message(c, "automations.form.schedule.monthDayValue", map[string]any{
		"month": strconv.Itoa(month), "day": strconv.Itoa(day),
	})
}

// FormatDayOfMonth renders the monthly day label.
func FormatDayOfMonth(c *ui.Context, day int) string {
	return message(c, "automations.form.dayOfMonth", map[string]any{"day": strconv.Itoa(day)})
}
