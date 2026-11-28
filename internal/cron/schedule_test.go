package cron

import (
	"testing"
	"time"

	"shelton/internal/model"
)

func mustTime(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatalf("parse %q: %v", value, err)
	}
	return parsed
}

func TestParseAndNext(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		kind     model.CronScheduleKind
		expr     string
		timezone string
		after    string
		want     string
	}{
		{
			name: "step every fifteen minutes", kind: model.CronScheduleCron, expr: "*/15 * * * *",
			timezone: "UTC", after: "2026-01-01T00:07:30Z", want: "2026-01-01T00:15:00Z",
		},
		{
			name: "next is strictly after", kind: model.CronScheduleCron, expr: "*/15 * * * *",
			timezone: "UTC", after: "2026-01-01T00:15:00Z", want: "2026-01-01T00:30:00Z",
		},
		{
			name: "weekday range", kind: model.CronScheduleCron, expr: "0 9 * * MON-FRI",
			timezone: "UTC", after: "2026-01-02T10:00:00Z", want: "2026-01-05T09:00:00Z",
		},
		{
			name: "weekday names are case insensitive", kind: model.CronScheduleCron, expr: "0 0 * * sat,sun",
			timezone: "UTC", after: "2026-01-02T01:00:00Z", want: "2026-01-03T00:00:00Z",
		},
		{
			name: "sunday as seven", kind: model.CronScheduleCron, expr: "0 0 * * 7",
			timezone: "UTC", after: "2026-01-01T00:00:00Z", want: "2026-01-04T00:00:00Z",
		},
		{
			name: "day of month only", kind: model.CronScheduleCron, expr: "0 0 15 * *",
			timezone: "UTC", after: "2026-01-02T00:00:00Z", want: "2026-01-15T00:00:00Z",
		},
		{
			// Vixie cron matches either field when day-of-month and
			// day-of-week are both restricted.
			name: "day or weekday", kind: model.CronScheduleCron, expr: "0 0 1 * MON",
			timezone: "UTC", after: "2026-01-02T00:00:00Z", want: "2026-01-05T00:00:00Z",
		},
		{
			name: "month name", kind: model.CronScheduleCron, expr: "0 0 1 JAN *",
			timezone: "UTC", after: "2025-12-31T12:00:00Z", want: "2026-01-01T00:00:00Z",
		},
		{
			name: "list", kind: model.CronScheduleCron, expr: "5,10 * * * *",
			timezone: "UTC", after: "2026-01-01T00:06:00Z", want: "2026-01-01T00:10:00Z",
		},
		{
			name: "hour range with step", kind: model.CronScheduleCron, expr: "0 9-17/4 * * *",
			timezone: "UTC", after: "2026-01-01T09:00:00Z", want: "2026-01-01T13:00:00Z",
		},
		{
			name: "leap day", kind: model.CronScheduleCron, expr: "0 0 29 2 *",
			timezone: "UTC", after: "2026-01-01T00:00:00Z", want: "2028-02-29T00:00:00Z",
		},
		{
			name: "impossible date has no next", kind: model.CronScheduleCron, expr: "0 0 30 2 *",
			timezone: "UTC", after: "2026-01-01T00:00:00Z",
		},
		{
			name: "timezone wall clock", kind: model.CronScheduleCron, expr: "0 9 * * *",
			timezone: "America/New_York", after: "2026-01-01T00:00:00Z", want: "2026-01-01T14:00:00Z",
		},
		{
			name: "every seconds", kind: model.CronScheduleEvery, expr: "every 90s",
			after: "2026-01-01T00:00:00Z", want: "2026-01-01T00:01:30Z",
		},
		{
			name: "every normalizes case", kind: model.CronScheduleEvery, expr: "Every 2H",
			after: "2026-01-01T00:00:00Z", want: "2026-01-01T02:00:00Z",
		},
		{
			name: "daily at", kind: model.CronScheduleEvery, expr: "every 1d at 09:00",
			timezone: "UTC", after: "2026-01-01T08:00:00Z", want: "2026-01-01T09:00:00Z",
		},
		{
			name: "daily at strictly after", kind: model.CronScheduleEvery, expr: "every 1d at 09:00",
			timezone: "UTC", after: "2026-01-01T09:00:00Z", want: "2026-01-02T09:00:00Z",
		},
		{
			name: "every two days at", kind: model.CronScheduleEvery, expr: "every 2d at 09:00",
			timezone: "UTC", after: "2026-01-01T10:00:00Z", want: "2026-01-03T09:00:00Z",
		},
		{
			name: "daily at timezone", kind: model.CronScheduleEvery, expr: "every 1d at 09:00",
			timezone: "America/New_York", after: "2026-01-01T00:00:00Z", want: "2026-01-01T14:00:00Z",
		},
		{
			name: "one shot future", kind: model.CronScheduleAt, expr: "2026-01-02T03:04:05Z",
			after: "2026-01-01T00:00:00Z", want: "2026-01-02T03:04:05Z",
		},
		{
			name: "one shot equal has no next", kind: model.CronScheduleAt, expr: "2026-01-02T03:04:05Z",
			after: "2026-01-02T03:04:05Z",
		},
		{
			name: "one shot past has no next", kind: model.CronScheduleAt, expr: "2026-01-02T03:04:05Z",
			after: "2026-01-03T00:00:00Z",
		},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if test.timezone == "America/New_York" {
				if _, err := time.LoadLocation(test.timezone); err != nil {
					t.Skipf("timezone data unavailable: %v", err)
				}
			}
			schedule, err := ParseSchedule(test.kind, test.expr, test.timezone)
			if err != nil {
				t.Fatalf("ParseSchedule() error = %v", err)
			}
			if schedule.Kind() != test.kind {
				t.Errorf("Kind() = %q, want %q", schedule.Kind(), test.kind)
			}
			if schedule.Expr() != test.expr {
				t.Errorf("Expr() = %q, want %q", schedule.Expr(), test.expr)
			}
			got := schedule.Next(mustTime(t, test.after))
			if test.want == "" {
				if !got.IsZero() {
					t.Fatalf("Next() = %v, want zero", got)
				}
				return
			}
			if !got.Equal(mustTime(t, test.want)) {
				t.Fatalf("Next() = %v, want %v", got, mustTime(t, test.want))
			}
		})
	}
}

func TestParseScheduleErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		kind     model.CronScheduleKind
		expr     string
		timezone string
	}{
		{name: "empty expression", kind: model.CronScheduleCron, expr: "   "},
		{name: "invalid kind", kind: model.CronScheduleKind("weekly"), expr: "0 * * * *"},
		{name: "unknown timezone", kind: model.CronScheduleCron, expr: "0 * * * *", timezone: "Mars/Olympus"},
		{name: "too few fields", kind: model.CronScheduleCron, expr: "0 * * *"},
		{name: "too many fields", kind: model.CronScheduleCron, expr: "0 0 * * * *"},
		{name: "minute out of range", kind: model.CronScheduleCron, expr: "60 * * * *"},
		{name: "hour out of range", kind: model.CronScheduleCron, expr: "0 24 * * *"},
		{name: "day out of range", kind: model.CronScheduleCron, expr: "0 0 0 * *"},
		{name: "month out of range", kind: model.CronScheduleCron, expr: "0 0 * 13 *"},
		{name: "weekday out of range", kind: model.CronScheduleCron, expr: "0 0 * * 8"},
		{name: "unknown month name", kind: model.CronScheduleCron, expr: "0 0 * JANUARY *"},
		{name: "empty list item", kind: model.CronScheduleCron, expr: "1,,2 * * * *"},
		{name: "reversed range", kind: model.CronScheduleCron, expr: "5-1 * * * *"},
		{name: "zero step", kind: model.CronScheduleCron, expr: "*/0 * * * *"},
		{name: "bad step", kind: model.CronScheduleCron, expr: "*/x * * * *"},
		{name: "multiple slashes", kind: model.CronScheduleCron, expr: "*/2/3 * * * *"},
		{name: "empty every", kind: model.CronScheduleEvery, expr: "every"},
		{name: "every zero", kind: model.CronScheduleEvery, expr: "every 0m"},
		{name: "every too short", kind: model.CronScheduleEvery, expr: "every 30s"},
		{name: "every too long", kind: model.CronScheduleEvery, expr: "every 366d"},
		{name: "every bad unit", kind: model.CronScheduleEvery, expr: "every 1w"},
		{name: "every bad number", kind: model.CronScheduleEvery, expr: "every abch"},
		{name: "at for non daily", kind: model.CronScheduleEvery, expr: "every 1h at 09:00"},
		{name: "at missing clock", kind: model.CronScheduleEvery, expr: "every 1d at"},
		{name: "at bad hour", kind: model.CronScheduleEvery, expr: "every 1d at 24:00"},
		{name: "at bad minute", kind: model.CronScheduleEvery, expr: "every 1d at 09:60"},
		{name: "at missing minute", kind: model.CronScheduleEvery, expr: "every 1d at 09"},
		{name: "at wrong prefix", kind: model.CronScheduleEvery, expr: "daily 1m"},
		{name: "at bad timestamp", kind: model.CronScheduleAt, expr: "tomorrow"},
		{name: "at non RFC3339", kind: model.CronScheduleAt, expr: "2026-01-02 03:04:05"},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if _, err := ParseSchedule(test.kind, test.expr, test.timezone); !model.IsCode(err, model.CodeInvalidInput) {
				t.Fatalf("ParseSchedule() error = %v, want invalid input", err)
			}
		})
	}
}

func TestScheduleEveryBounds(t *testing.T) {
	t.Parallel()
	for _, expr := range []string{"every 1m", "every 60s", "every 365d"} {
		if _, err := ParseSchedule(model.CronScheduleEvery, expr, "UTC"); err != nil {
			t.Errorf("ParseSchedule(%q) error = %v", expr, err)
		}
	}
}

func TestScheduleOneShot(t *testing.T) {
	t.Parallel()
	schedule, err := ParseSchedule(model.CronScheduleAt, " 2026-01-02T03:04:05+02:00 ", "")
	if err != nil {
		t.Fatalf("ParseSchedule() error = %v", err)
	}
	at, ok := schedule.OneShotAt()
	if !ok {
		t.Fatal("OneShotAt() ok = false")
	}
	if want := mustTime(t, "2026-01-02T01:04:05Z"); !at.Equal(want) {
		t.Errorf("OneShotAt() = %v, want %v", at, want)
	}
	if schedule.Expr() != "2026-01-02T03:04:05+02:00" {
		t.Errorf("Expr() = %q", schedule.Expr())
	}

	cronSchedule, err := ParseSchedule(model.CronScheduleCron, "0 * * * *", "UTC")
	if err != nil {
		t.Fatalf("ParseSchedule(cron) error = %v", err)
	}
	if _, ok := cronSchedule.OneShotAt(); ok {
		t.Error("cron schedule reported a one-shot timestamp")
	}
}

func TestDueWithinGrace(t *testing.T) {
	t.Parallel()
	now := mustTime(t, "2026-01-01T12:00:00Z")
	tests := []struct {
		name      string
		scheduled time.Time
		grace     time.Duration
		want      bool
		zero      bool
	}{
		{name: "zero scheduled", zero: true, grace: time.Hour},
		{name: "future scheduled", scheduled: now.Add(time.Minute), grace: time.Hour},
		{name: "within grace", scheduled: now.Add(-30 * time.Minute), grace: time.Hour, want: true},
		{name: "exactly at grace", scheduled: now.Add(-time.Hour), grace: time.Hour, want: true},
		{name: "outside grace", scheduled: now.Add(-time.Hour - time.Second), grace: time.Hour},
		{name: "zero grace exact", scheduled: now, grace: 0, want: true},
		{name: "zero grace late", scheduled: now.Add(-time.Nanosecond), grace: 0},
		{name: "negative grace", scheduled: now.Add(-time.Second), grace: -time.Second},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			scheduled := test.scheduled
			if test.zero {
				scheduled = time.Time{}
			}
			got := DueWithinGrace(scheduled, now, test.grace)
			if got != test.want {
				t.Fatalf("DueWithinGrace() = %v, want %v", got, test.want)
			}
		})
	}
}
