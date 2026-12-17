// Package automation owns scheduled tasks: cron and rule calculation, the
// lifecycle state machine, and the scheduler that dispatches due runs.
package automation

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ErrInvalidSchedule reports a malformed cron expression or custom rule.
var ErrInvalidSchedule = errors.New("automation: invalid schedule")

// ScheduleRule is the authoritative custom repeat rule. CronExpr remains a
// display-compatible backup; the rule drives interval schedules that a
// five-field cron cannot express.
type ScheduleRule struct {
	Unit        string `json:"unit"`
	Interval    int    `json:"interval"`
	Hour        int    `json:"hour"`
	Minute      int    `json:"minute"`
	AnchorAt    int64  `json:"anchorAt"`
	Weekdays    []int  `json:"weekdays,omitempty"`
	MonthDays   []int  `json:"monthDays,omitempty"`
	Months      []int  `json:"months,omitempty"`
	MonthlyMode string `json:"monthlyMode,omitempty"`
}

// ParseRule parses a stored rule JSON document. An empty string means no
// rule.
func ParseRule(raw string) (*ScheduleRule, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var rule ScheduleRule
	if err := json.Unmarshal([]byte(raw), &rule); err != nil {
		return nil, fmt.Errorf("%w: schedule rule: %v", ErrInvalidSchedule, err)
	}
	if err := ValidateRule(&rule); err != nil {
		return nil, err
	}
	return &rule, nil
}

// MarshalRule encodes a rule for storage.
func MarshalRule(rule *ScheduleRule) (string, error) {
	if rule == nil {
		return "", nil
	}
	data, err := json.Marshal(rule)
	if err != nil {
		return "", fmt.Errorf("automation: encode schedule rule: %w", err)
	}
	return string(data), nil
}

// ValidIntervalUnit reports whether unit is a supported repeat unit.
func ValidIntervalUnit(unit string) bool {
	switch unit {
	case "minute", "hourly", "daily", "weekly", "monthly", "yearly":
		return true
	}
	return false
}

// ValidateRule checks the rule's field ranges.
func ValidateRule(rule *ScheduleRule) error {
	if !ValidIntervalUnit(rule.Unit) {
		return fmt.Errorf("%w: unit %q is not supported", ErrInvalidSchedule, rule.Unit)
	}
	if rule.Interval < 1 {
		return fmt.Errorf("%w: interval must be a positive integer", ErrInvalidSchedule)
	}
	if rule.Unit == "monthly" && rule.Interval > 1200 {
		return fmt.Errorf("%w: monthly interval must be at most 1200", ErrInvalidSchedule)
	}
	if rule.Hour < 0 || rule.Hour > 23 {
		return fmt.Errorf("%w: hour must be 0-23", ErrInvalidSchedule)
	}
	if rule.Minute < 0 || rule.Minute > 59 {
		return fmt.Errorf("%w: minute must be 0-59", ErrInvalidSchedule)
	}
	if rule.MonthlyMode != "" && rule.MonthlyMode != "date" && rule.MonthlyMode != "weekday" {
		return fmt.Errorf("%w: monthlyMode must be date or weekday", ErrInvalidSchedule)
	}
	if len(rule.Weekdays) > 0 {
		for _, day := range rule.Weekdays {
			if day < 0 || day > 6 {
				return fmt.Errorf("%w: weekdays must be 0-6", ErrInvalidSchedule)
			}
		}
	}
	if rule.Unit == "weekly" && len(rule.Weekdays) == 0 {
		return fmt.Errorf("%w: weekly rules need weekdays", ErrInvalidSchedule)
	}
	for _, day := range rule.MonthDays {
		if day < 1 || day > 31 {
			return fmt.Errorf("%w: monthDays must be 1-31", ErrInvalidSchedule)
		}
	}
	for _, month := range rule.Months {
		if month < 1 || month > 12 {
			return fmt.Errorf("%w: months must be 1-12", ErrInvalidSchedule)
		}
	}
	return nil
}

// RuleDefinition renders the rule fields that change its schedule, ignoring
// anchorAt so an unchanged edit keeps the original anchor.
func RuleDefinition(rule *ScheduleRule) string {
	if rule == nil {
		return "null"
	}
	queue := func(values []int) []int {
		if len(values) == 0 {
			return nil
		}
		out := append([]int(nil), values...)
		sort.Ints(out)
		return out
	}
	part := []any{rule.Unit, rule.Interval, rule.Hour, rule.Minute,
		queue(rule.Weekdays), queue(rule.MonthDays), queue(rule.Months), rule.MonthlyMode}
	data, _ := json.Marshal(part)
	return string(data)
}

type cronSpec struct {
	minutes       [60]bool
	hours         [24]bool
	doms          [32]bool
	months        [13]bool
	dows          [7]bool
	domRestricted bool
	dowRestricted bool
}

// ValidateCron reports whether expr is a supported five-field cron
// expression in local time.
func ValidateCron(expr string) error {
	_, err := parseCron(expr)
	return err
}

func parseCron(expr string) (*cronSpec, error) {
	parts := strings.Fields(strings.TrimSpace(expr))
	if len(parts) != 5 {
		return nil, fmt.Errorf("%w: cron needs five fields", ErrInvalidSchedule)
	}
	spec := &cronSpec{}
	if err := parseCronField(parts[0], 0, 59, spec.minutes[:]); err != nil {
		return nil, fmt.Errorf("%w: minute: %v", ErrInvalidSchedule, err)
	}
	if err := parseCronField(parts[1], 0, 23, spec.hours[:]); err != nil {
		return nil, fmt.Errorf("%w: hour: %v", ErrInvalidSchedule, err)
	}
	dom, domRestricted, err := parseCronToken(parts[2], 1, 31, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: day of month: %v", ErrInvalidSchedule, err)
	}
	spec.domRestricted = domRestricted
	for _, value := range dom {
		spec.doms[value] = true
	}
	months, _, err := parseCronToken(parts[3], 1, 12, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: month: %v", ErrInvalidSchedule, err)
	}
	for _, value := range months {
		spec.months[value] = true
	}
	dow, dowRestricted, err := parseCronDOW(parts[4])
	if err != nil {
		return nil, fmt.Errorf("%w: day of week: %v", ErrInvalidSchedule, err)
	}
	spec.dowRestricted = dowRestricted
	for _, value := range dow {
		spec.dows[value] = true
	}
	return spec, nil
}

func parseCronField(token string, min, max int, dest []bool) error {
	values, _, err := parseCronToken(token, min, max, nil)
	if err != nil {
		return err
	}
	for _, value := range values {
		if value < min || value > max {
			return fmt.Errorf("value %d out of range %d-%d", value, min, max)
		}
		if value-min < len(dest) {
			dest[value-min] = true
		}
	}
	return nil
}

func parseCronDOW(token string) ([]int, bool, error) {
	if token == "*" || token == "?" {
		return allRange(0, 6), false, nil
	}
	if strings.Contains(token, "#") {
		// A weekday occurrence expression like 1#1; the occurrence index is
		// carried by the authoritative scheduleRule, so validation accepts it.
		head, tail, _ := strings.Cut(token, "#")
		occurrence, err := strconv.Atoi(tail)
		if err != nil || occurrence < 1 || occurrence > 5 {
			return nil, true, fmt.Errorf("invalid weekday occurrence %q", token)
		}
		values, err := parseCronValue(head, 0, 7)
		if err != nil {
			return nil, true, err
		}
		for i, value := range values {
			if value == 7 {
				values[i] = 0
			}
		}
		return values, true, nil
	}
	values, restricted, err := parseCronToken(token, 0, 7, nil)
	if err != nil {
		return nil, true, err
	}
	for i, value := range values {
		if value == 7 {
			values[i] = 0
		}
	}
	return values, restricted, nil
}

func allRange(min, max int) []int {
	out := make([]int, 0, max-min+1)
	for value := min; value <= max; value++ {
		out = append(out, value)
	}
	return out
}

func parseCronValue(token string, min, max int) ([]int, error) {
	value, err := strconv.Atoi(token)
	if err != nil {
		return nil, fmt.Errorf("invalid number %q", token)
	}
	if value < min || value > max {
		return nil, fmt.Errorf("value %d out of range %d-%d", value, min, max)
	}
	return []int{value}, nil
}

// parseCronToken parses one comma-separated cron field. It returns the
// matching values and whether the field restricts the domain.
func parseCronToken(token string, min, max int, _ []int) ([]int, bool, error) {
	if token == "*" || token == "?" {
		return allRange(min, max), false, nil
	}
	restricted := true
	seen := map[int]bool{}
	var values []int
	for _, piece := range strings.Split(token, ",") {
		piece = strings.TrimSpace(piece)
		if piece == "" {
			return nil, true, fmt.Errorf("empty list item")
		}
		step := 1
		body := piece
		if strings.Contains(piece, "/") {
			head, tail, _ := strings.Cut(piece, "/")
			n, err := strconv.Atoi(tail)
			if err != nil || n < 1 {
				return nil, true, fmt.Errorf("invalid step in %q", piece)
			}
			step = n
			body = head
		}
		start, end := min, max
		switch {
		case body == "*" || body == "?":
			// Full range with optional step.
		case strings.Contains(body, "-"):
			head, tail, _ := strings.Cut(body, "-")
			from, err := strconv.Atoi(head)
			if err != nil {
				return nil, true, fmt.Errorf("invalid range start in %q", piece)
			}
			to, err := strconv.Atoi(tail)
			if err != nil {
				return nil, true, fmt.Errorf("invalid range end in %q", piece)
			}
			if from < min || to > max || from > to {
				return nil, true, fmt.Errorf("range %q out of bounds %d-%d", body, min, max)
			}
			start, end = from, to
			if body != token || step != 1 {
				restricted = true
			}
		default:
			value, err := strconv.Atoi(body)
			if err != nil {
				return nil, true, fmt.Errorf("invalid value %q", body)
			}
			if value < min || value > max {
				return nil, true, fmt.Errorf("value %d out of range %d-%d", value, min, max)
			}
			start, end = value, value
			if step > 1 {
				end = max
			}
		}
		for value := start; value <= end; value += step {
			if !seen[value] {
				seen[value] = true
				values = append(values, value)
			}
		}
	}
	if len(values) == 0 {
		return nil, true, fmt.Errorf("field matches nothing")
	}
	return values, restricted, nil
}

// NextCron computes the first matching time strictly after from.
func NextCron(expr string, from time.Time) (time.Time, bool) {
	spec, err := parseCron(expr)
	if err != nil {
		return time.Time{}, false
	}
	loc := time.Local
	base := from.In(loc)
	start := time.Date(base.Year(), base.Month(), base.Day(), base.Hour(), base.Minute(), 0, 0, loc).Add(time.Minute)
	end := start.AddDate(8, 0, 0)
	for day := start; !day.After(end); {
		date := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, loc)
		if spec.months[int(date.Month())] && spec.dayMatches(date) {
			startHour, startMinute := 0, 0
			if date.Year() == start.Year() && date.YearDay() == start.YearDay() {
				startHour, startMinute = start.Hour(), start.Minute()
			}
			for hour := startHour; hour < 24; hour++ {
				if !spec.hours[hour] {
					continue
				}
				minuteStart := 0
				if hour == startHour {
					minuteStart = startMinute
				}
				for minute := minuteStart; minute < 60; minute++ {
					if spec.minutes[minute] {
						return time.Date(date.Year(), date.Month(), date.Day(), hour, minute, 0, 0, loc), true
					}
				}
			}
		}
		next := date.AddDate(0, 0, 1)
		if next.Year() > end.Year() || (next.Year() == end.Year() && next.YearDay() > end.YearDay()) {
			break
		}
		day = next
	}
	return time.Time{}, false
}

func (c *cronSpec) dayMatches(date time.Time) bool {
	dom := c.doms[int(date.Day())] || !c.domRestricted
	dow := c.dows[int(date.Weekday())] || !c.dowRestricted
	switch {
	case c.domRestricted && c.dowRestricted:
		return dom && dow
	case c.domRestricted:
		return dom
	case c.dowRestricted:
		return dow
	default:
		return true
	}
}

// NextSchedule computes the next trigger for a task. A rule takes precedence;
// otherwise the cron expression drives the schedule. The result is a Unix
// millisecond timestamp strictly after fromMs.
func NextSchedule(rule *ScheduleRule, cronExpr string, fromMs int64) (int64, bool) {
	if rule != nil {
		if next, ok := nextRule(rule, fromMs); ok {
			return next, true
		}
		return 0, false
	}
	next, ok := NextCron(cronExpr, time.UnixMilli(fromMs))
	if !ok {
		return 0, false
	}
	return next.UnixMilli(), true
}

func localTime(ms int64) time.Time { return time.UnixMilli(ms).In(time.Local) }

func atTime(date time.Time, hour, minute int) time.Time {
	return time.Date(date.Year(), date.Month(), date.Day(), hour, minute, 0, 0, time.Local)
}

func firstWeekdayOfMonth(year int, month time.Month, weekday int) time.Time {
	first := time.Date(year, month, 1, 0, 0, 0, 0, time.Local)
	offset := (weekday - int(first.Weekday()) + 7) % 7
	return time.Date(year, month, 1+offset, 0, 0, 0, 0, time.Local)
}

// nextRule ports ZCode's computeScheduleRuleNextRunAt semantics, using local
// calendar time.
func nextRule(rule *ScheduleRule, fromMs int64) (int64, bool) {
	interval := rule.Interval
	if interval < 1 {
		interval = 1
	}
	anchor := localTime(rule.AnchorAt)

	switch rule.Unit {
	case "minute":
		step := int64(interval) * 60_000
		steps := (fromMs-rule.AnchorAt)/step + 1
		if steps < 1 {
			steps = 1
		}
		return rule.AnchorAt + steps*step, true
	case "hourly":
		base := time.Date(anchor.Year(), anchor.Month(), anchor.Day(), anchor.Hour(), rule.Minute, 0, 0, time.Local)
		step := int64(interval) * 60 * 60 * 1000
		steps := int64(0)
		if baseMs := base.UnixMilli(); fromMs >= baseMs {
			steps = (fromMs-baseMs)/step + 1
		}
		return base.UnixMilli() + steps*step, true
	case "daily":
		start := time.Date(anchor.Year(), anchor.Month(), anchor.Day(), 0, 0, 0, 0, time.Local)
		for index := 0; index < 36_600; index++ {
			date := start.AddDate(0, 0, index*interval)
			candidate := atTime(date, rule.Hour, rule.Minute).UnixMilli()
			if candidate > fromMs {
				return candidate, true
			}
		}
		return 0, false
	case "weekly":
		anchorWeek := time.Date(anchor.Year(), anchor.Month(), anchor.Day(), 0, 0, 0, 0, time.Local)
		anchorWeek = anchorWeek.AddDate(0, 0, -((int(anchorWeek.Weekday()) + 6) % 7))
		weekdays := append([]int(nil), rule.Weekdays...)
		if len(weekdays) == 0 {
			weekdays = []int{1}
		}
		sort.Ints(weekdays)
		for week := 0; week < 5_220; week += interval {
			for _, weekday := range weekdays {
				dayOffset := (weekday + 6) % 7
				date := anchorWeek.AddDate(0, 0, week*7+dayOffset)
				candidate := atTime(date, rule.Hour, rule.Minute).UnixMilli()
				if candidate > fromMs {
					return candidate, true
				}
			}
		}
		return 0, false
	case "monthly":
		for offset := 0; offset <= 1_200; offset += interval {
			monthStart := time.Date(anchor.Year(), anchor.Month()+time.Month(offset), 1, 0, 0, 0, 0, time.Local)
			var candidates []time.Time
			if rule.MonthlyMode == "weekday" {
				weekday := 1
				if len(rule.Weekdays) > 0 {
					weekday = rule.Weekdays[0]
				}
				candidates = append(candidates, firstWeekdayOfMonth(monthStart.Year(), monthStart.Month(), weekday))
			} else {
				days := append([]int(nil), rule.MonthDays...)
				if len(days) == 0 {
					days = []int{1}
				}
				sort.Ints(days)
				for _, day := range days {
					date := time.Date(monthStart.Year(), monthStart.Month(), day, 0, 0, 0, 0, time.Local)
					if date.Month() == monthStart.Month() {
						candidates = append(candidates, date)
					}
				}
			}
			for _, date := range candidates {
				candidate := atTime(date, rule.Hour, rule.Minute).UnixMilli()
				if candidate > fromMs {
					return candidate, true
				}
			}
		}
		return 0, false
	default: // yearly
		targetMonth := anchor.Month()
		if len(rule.Months) > 0 && rule.Months[0] >= 1 && rule.Months[0] <= 12 {
			targetMonth = time.Month(rule.Months[0])
		}
		targetDay := anchor.Day()
		if len(rule.MonthDays) > 0 {
			targetDay = rule.MonthDays[0]
		}
		for offset := 0; offset < 400; offset += interval {
			date := time.Date(anchor.Year()+offset, targetMonth, targetDay, 0, 0, 0, 0, time.Local)
			if date.Month() != targetMonth {
				continue
			}
			candidate := atTime(date, rule.Hour, rule.Minute).UnixMilli()
			if candidate > fromMs {
				return candidate, true
			}
		}
		return 0, false
	}
}

// InferMinuteIntervalRule turns a display cron like "*/10 * * * *" into an
// anchored minute rule, so a "every 10 minutes" task starts counting from its
// creation instead of the next wall-clock multiple.
func InferMinuteIntervalRule(cronExpr string, anchorAt int64) *ScheduleRule {
	parts := strings.Fields(strings.TrimSpace(cronExpr))
	if len(parts) != 5 || !strings.HasPrefix(parts[0], "*/") ||
		parts[1] != "*" || parts[2] != "*" || parts[3] != "*" || parts[4] != "*" {
		return nil
	}
	interval, err := strconv.Atoi(strings.TrimPrefix(parts[0], "*/"))
	if err != nil || interval < 1 || interval > 59 {
		return nil
	}
	anchor := localTime(anchorAt)
	return &ScheduleRule{
		Unit: "minute", Interval: interval, Hour: anchor.Hour(), Minute: anchor.Minute(),
		AnchorAt: anchorAt,
	}
}

// BuildIntervalScheduleRule builds the authoritative schedule rule for an
// "every N minutes/hours/days/weeks/months/years" carrier. The compatible
// cron's time and day fields supply the rule's display slots; the interval
// itself is carried by the rule rather than a cron step.
func BuildIntervalScheduleRule(unit string, interval int, cronExpr string, anchorAt int64) (*ScheduleRule, error) {
	if err := ValidateCron(cronExpr); err != nil {
		return nil, err
	}
	if interval < 1 || interval > 200 {
		return nil, fmt.Errorf("%w: interval must be 1-200", ErrInvalidSchedule)
	}
	anchor := localTime(anchorAt)
	parts := strings.Fields(strings.TrimSpace(cronExpr))
	minute := anchor.Minute()
	hour := anchor.Hour()
	monthDays := []int{anchor.Day()}
	months := []int{int(anchor.Month())}
	weekdays := []int{1}
	if len(parts) == 5 {
		if values := parseCronNumberList(parts[0], 0, 59); len(values) > 0 {
			minute = values[0]
		}
		if values := parseCronNumberList(parts[1], 0, 23); len(values) > 0 {
			hour = values[0]
		}
		if values := parseCronNumberList(parts[2], 1, 31); len(values) > 0 {
			monthDays = values
		}
		if values := parseCronNumberList(parts[3], 1, 12); len(values) > 0 {
			months = values
		}
		if values := parseCronNumberList(parts[4], 0, 7); len(values) > 0 {
			for i, value := range values {
				if value == 7 {
					values[i] = 0
				}
			}
			weekdays = values
		}
	}
	var rule *ScheduleRule
	switch unit {
	case "minute":
		rule = &ScheduleRule{Unit: "minute", Interval: interval, Hour: anchor.Hour(), Minute: anchor.Minute(), AnchorAt: anchorAt}
	case "hourly":
		rule = &ScheduleRule{Unit: "hourly", Interval: interval, Hour: 0, Minute: minute, AnchorAt: anchorAt}
	case "daily":
		rule = &ScheduleRule{Unit: "daily", Interval: interval, Hour: hour, Minute: minute, AnchorAt: anchorAt}
	case "weekly":
		rule = &ScheduleRule{Unit: "weekly", Interval: interval, Hour: hour, Minute: minute, Weekdays: weekdays, AnchorAt: anchorAt}
	case "monthly":
		rule = &ScheduleRule{Unit: "monthly", Interval: interval, Hour: hour, Minute: minute, MonthDays: monthDays, MonthlyMode: "date", AnchorAt: anchorAt}
	case "yearly":
		rule = &ScheduleRule{Unit: "yearly", Interval: interval, Hour: hour, Minute: minute, Months: months, MonthDays: monthDays, AnchorAt: anchorAt}
	default:
		return nil, fmt.Errorf("%w: unit %q is not supported", ErrInvalidSchedule, unit)
	}
	if err := ValidateRule(rule); err != nil {
		return nil, err
	}
	return rule, nil
}

func parseCronNumberList(token string, min, max int) []int {
	if token == "*" || token == "?" || strings.Contains(token, "/") || strings.Contains(token, "#") {
		return nil
	}
	var values []int
	for _, piece := range strings.Split(token, ",") {
		value, err := strconv.Atoi(strings.TrimSpace(piece))
		if err != nil || value < min || value > max {
			continue
		}
		values = append(values, value)
	}
	return values
}
