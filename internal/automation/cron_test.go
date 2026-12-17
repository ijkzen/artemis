package automation_test

import (
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/automation"
)

func TestValidateCronAndNextCron(t *testing.T) {
	t.Parallel()
	for _, valid := range []string{
		"0 9 * * *", "30 * * * *", "0 9 * * 1-5", "15 8 * * 1,3,5",
		"0 0 1 * *", "0 0 1 1 *", "*/10 * * * *", "0 9 * * 5#1",
	} {
		if err := automation.ValidateCron(valid); err != nil {
			t.Errorf("ValidateCron(%q) = %v", valid, err)
		}
	}
	for _, invalid := range []string{"", "0 9 * *", "60 9 * * *", "0 24 * * *", "*/0 * * * *", "x 9 * * *"} {
		if err := automation.ValidateCron(invalid); err == nil {
			t.Errorf("ValidateCron(%q) accepted an invalid expression", invalid)
		}
	}
	from := time.Date(2026, time.December, 17, 10, 0, 0, 0, time.Local)
	got, ok := automation.NextCron("0 9 * * *", from)
	if !ok {
		t.Fatal("daily cron found no next run")
	}
	want := time.Date(2026, time.December, 18, 9, 0, 0, 0, time.Local)
	if !got.Equal(want) {
		t.Errorf("next daily = %v, want %v", got, want)
	}
	// Wednesday 2026-12-17 10:00 → Friday is the next weekday at 09:00.
	weekday, ok := automation.NextCron("0 9 * * 1-5", from)
	if !ok || !weekday.Equal(time.Date(2026, time.December, 18, 9, 0, 0, 0, time.Local)) {
		t.Errorf("next weekday = %v, %v", weekday, ok)
	}
	hourly, ok := automation.NextCron("15 * * * *", from)
	if !ok || !hourly.Equal(time.Date(2026, time.December, 17, 10, 15, 0, 0, time.Local)) {
		t.Errorf("next hourly = %v, %v", hourly, ok)
	}
}

func TestNextScheduleRule(t *testing.T) {
	t.Parallel()
	anchor := time.Date(2026, time.December, 17, 10, 7, 0, 0, time.Local)
	now := time.Date(2026, time.December, 17, 10, 7, 30, 0, time.Local)
	minuteRule := &automation.ScheduleRule{
		Unit: "minute", Interval: 10, Hour: 10, Minute: 7, AnchorAt: anchor.UnixMilli(),
	}
	next, ok := automation.NextSchedule(minuteRule, "*/10 * * * *", now.UnixMilli())
	if !ok {
		t.Fatal("minute rule found no next run")
	}
	want := anchor.Add(10 * time.Minute).UnixMilli()
	if next != want {
		t.Errorf("minute next = %v, want %v", time.UnixMilli(next), time.UnixMilli(want))
	}
	weekly := &automation.ScheduleRule{
		Unit: "weekly", Interval: 2, Hour: 9, Minute: 0,
		Weekdays: []int{1, 3}, AnchorAt: anchor.UnixMilli(),
	}
	next, ok = automation.NextSchedule(weekly, "0 9 * * 1,3", now.UnixMilli())
	if !ok {
		t.Fatal("weekly rule found no next run")
	}
	got := time.UnixMilli(next)
	if got.Hour() != 9 || got.Minute() != 0 || (got.Weekday() != time.Monday && got.Weekday() != time.Wednesday) {
		t.Errorf("weekly next = %v, want 09:00 Monday or Wednesday", got)
	}
	if !got.After(now) {
		t.Errorf("weekly next = %v, not after %v", got, now)
	}
}
