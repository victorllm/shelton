// Package cron implements schedule parsing, job management and the resident
// scheduler described in design.md §14. Execution and delivery are injected by
// the composition root so the package stays independent of agent and gateway
// implementations.
package cron

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"shelton/internal/model"
)

const (
	minEveryInterval = time.Minute
	maxEveryInterval = 365 * 24 * time.Hour
	cronSearchYears  = 5
)

// Schedule is a parsed cron/every/at schedule. Values are immutable and safe
// for concurrent use.
type Schedule struct {
	kind model.CronScheduleKind
	expr string
	loc  *time.Location

	spec *cronSpec

	every      time.Duration
	everyDays  int
	atHour     int
	atMinute   int
	hasAtTime  bool
	oneShotAt  time.Time
	hasOneShot bool
}

// Kind returns the schedule kind.
func (s Schedule) Kind() model.CronScheduleKind { return s.kind }

// Expr returns the original schedule expression.
func (s Schedule) Expr() string { return s.expr }

// Location returns the timezone used for wall-clock calculations.
func (s Schedule) Location() *time.Location { return s.loc }

// ParseSchedule validates a schedule kind and expression and returns the
// parsed form. An empty timezone selects the process local timezone.
func ParseSchedule(kind model.CronScheduleKind, expr, timezone string) (Schedule, error) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return Schedule{}, model.NewError(model.CodeInvalidInput, "cron.schedule", "schedule expression is empty")
	}
	if !kind.Valid() {
		return Schedule{}, model.NewError(model.CodeInvalidInput, "cron.schedule",
			fmt.Sprintf("unsupported schedule kind %q", kind))
	}
	loc, err := parseLocation(timezone)
	if err != nil {
		return Schedule{}, err
	}
	schedule := Schedule{kind: kind, expr: expr, loc: loc, atHour: -1, atMinute: -1}
	switch kind {
	case model.CronScheduleCron:
		spec, err := parseCronSpec(expr)
		if err != nil {
			return Schedule{}, err
		}
		schedule.spec = spec
	case model.CronScheduleEvery:
		if err := schedule.parseEvery(expr); err != nil {
			return Schedule{}, err
		}
	case model.CronScheduleAt:
		at, err := time.Parse(time.RFC3339, expr)
		if err != nil {
			return Schedule{}, model.NewError(model.CodeInvalidInput, "cron.schedule",
				"at schedule must be an RFC3339 timestamp")
		}
		schedule.oneShotAt = at
		schedule.hasOneShot = true
	default:
		return Schedule{}, model.NewError(model.CodeInvalidInput, "cron.schedule",
			fmt.Sprintf("unsupported schedule kind %q", kind))
	}
	return schedule, nil
}

// Next returns the first run strictly after the supplied instant. A one-shot
// schedule whose time has passed returns the zero time.
func (s Schedule) Next(after time.Time) time.Time {
	if s.kind == model.CronScheduleAt {
		if s.hasOneShot && s.oneShotAt.After(after) {
			return s.oneShotAt
		}
		return time.Time{}
	}
	if s.kind == model.CronScheduleEvery {
		if s.hasAtTime {
			return nextDailyAt(after, s.loc, s.everyDays, s.atHour, s.atMinute)
		}
		return after.Add(s.every)
	}
	if s.spec == nil {
		return time.Time{}
	}
	return s.spec.next(after, s.loc)
}

// OneShotAt returns the absolute timestamp of an at schedule.
func (s Schedule) OneShotAt() (time.Time, bool) {
	return s.oneShotAt, s.hasOneShot
}

// DueWithinGrace reports whether scheduled is recent enough to run once on
// startup instead of being recorded as missed.
func DueWithinGrace(scheduled, now time.Time, grace time.Duration) bool {
	if scheduled.IsZero() || scheduled.After(now) {
		return false
	}
	if grace < 0 {
		return false
	}
	return now.Sub(scheduled) <= grace
}

func parseLocation(timezone string) (*time.Location, error) {
	timezone = strings.TrimSpace(timezone)
	if timezone == "" || strings.EqualFold(timezone, "local") {
		return time.Local, nil
	}
	loc, err := time.LoadLocation(timezone)
	if err != nil {
		return nil, model.NewError(model.CodeInvalidInput, "cron.schedule",
			fmt.Sprintf("unknown timezone %q", timezone))
	}
	return loc, nil
}

func (s *Schedule) parseEvery(expr string) error {
	lower := strings.ToLower(strings.Join(strings.Fields(expr), " "))
	if !strings.HasPrefix(lower, "every ") {
		return model.NewError(model.CodeInvalidInput, "cron.schedule",
			"every schedule must look like \"every 2h\" or \"every 1d at 09:00\"")
	}
	rest := strings.TrimSpace(strings.TrimPrefix(lower, "every "))
	atPart := ""
	hasAt := false
	if index := strings.Index(rest, " at "); index >= 0 {
		hasAt = true
		atPart = strings.TrimSpace(rest[index+4:])
		rest = strings.TrimSpace(rest[:index])
	}
	if rest == "" || (hasAt && atPart == "") {
		return model.NewError(model.CodeInvalidInput, "cron.schedule", "every schedule has no interval")
	}
	unit := rest[len(rest)-1]
	number := strings.TrimSpace(rest[:len(rest)-1])
	count, err := strconv.Atoi(number)
	if err != nil || count <= 0 {
		return model.NewError(model.CodeInvalidInput, "cron.schedule",
			"every interval must be a positive integer followed by s, m, h or d")
	}
	var interval time.Duration
	switch unit {
	case 's':
		interval = time.Duration(count) * time.Second
	case 'm':
		interval = time.Duration(count) * time.Minute
	case 'h':
		interval = time.Duration(count) * time.Hour
	case 'd':
		interval = time.Duration(count) * 24 * time.Hour
		s.everyDays = count
	default:
		return model.NewError(model.CodeInvalidInput, "cron.schedule",
			"every interval unit must be s, m, h or d")
	}
	if interval < minEveryInterval {
		return model.NewError(model.CodeInvalidInput, "cron.schedule",
			fmt.Sprintf("every interval must be at least %s", minEveryInterval))
	}
	if interval > maxEveryInterval {
		return model.NewError(model.CodeInvalidInput, "cron.schedule",
			fmt.Sprintf("every interval must be at most %s", maxEveryInterval))
	}
	s.every = interval
	if !hasAt {
		return nil
	}
	if unit != 'd' {
		return model.NewError(model.CodeInvalidInput, "cron.schedule",
			"at time is only supported for daily intervals")
	}
	hour, minute, err := parseClock(atPart)
	if err != nil {
		return err
	}
	s.hasAtTime = true
	s.atHour = hour
	s.atMinute = minute
	return nil
}

func parseClock(value string) (int, int, error) {
	parts := strings.Split(strings.TrimSpace(value), ":")
	if len(parts) != 2 {
		return 0, 0, model.NewError(model.CodeInvalidInput, "cron.schedule",
			"at time must use HH:MM")
	}
	hour, err := strconv.Atoi(parts[0])
	if err != nil || hour < 0 || hour > 23 {
		return 0, 0, model.NewError(model.CodeInvalidInput, "cron.schedule",
			"at hour must be between 00 and 23")
	}
	minute, err := strconv.Atoi(parts[1])
	if err != nil || minute < 0 || minute > 59 {
		return 0, 0, model.NewError(model.CodeInvalidInput, "cron.schedule",
			"at minute must be between 00 and 59")
	}
	return hour, minute, nil
}

// nextDailyAt returns the first HH:MM occurrence strictly after now, then
// advances in whole-day multiples from that local calendar anchor.
func nextDailyAt(after time.Time, loc *time.Location, days, hour, minute int) time.Time {
	if days < 1 {
		days = 1
	}
	local := after.In(loc)
	candidate := time.Date(local.Year(), local.Month(), local.Day(), hour, minute, 0, 0, loc)
	if !candidate.After(local) {
		candidate = candidate.AddDate(0, 0, days)
	}
	for !candidate.After(local) {
		candidate = candidate.AddDate(0, 0, days)
	}
	return candidate
}

type cronSpec struct {
	minute  uint64
	hour    uint64
	day     uint64
	month   uint64
	weekday uint64

	dayStar     bool
	weekdayStar bool
}

func parseCronSpec(expr string) (*cronSpec, error) {
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return nil, model.NewError(model.CodeInvalidInput, "cron.schedule",
			"cron expression must have five fields: minute hour day month weekday")
	}
	minute, _, err := parseCronField(fields[0], 0, 59, nil, false)
	if err != nil {
		return nil, err
	}
	hour, _, err := parseCronField(fields[1], 0, 23, nil, false)
	if err != nil {
		return nil, err
	}
	day, dayStar, err := parseCronField(fields[2], 1, 31, nil, false)
	if err != nil {
		return nil, err
	}
	month, _, err := parseCronField(fields[3], 1, 12, monthNames, false)
	if err != nil {
		return nil, err
	}
	weekday, weekdayStar, err := parseCronField(fields[4], 0, 7, weekdayNames, true)
	if err != nil {
		return nil, err
	}
	// Day-of-week 7 is Sunday in Vixie cron; normalize it to 0.
	if weekday&(1<<7) != 0 {
		weekday |= 1
		weekday &^= 1 << 7
	}
	return &cronSpec{
		minute:      minute,
		hour:        hour,
		day:         day,
		month:       month,
		weekday:     weekday,
		dayStar:     dayStar,
		weekdayStar: weekdayStar,
	}, nil
}

func parseCronField(raw string, min, max int, names map[string]int, allowSeven bool) (uint64, bool, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false, model.NewError(model.CodeInvalidInput, "cron.schedule", "empty cron field")
	}
	star := raw == "*"
	var mask uint64
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return 0, false, model.NewError(model.CodeInvalidInput, "cron.schedule", "empty cron list element")
		}
		step := 1
		rangePart := part
		if slash := strings.Index(part, "/"); slash >= 0 {
			if strings.Count(part, "/") > 1 {
				return 0, false, model.NewError(model.CodeInvalidInput, "cron.schedule",
					fmt.Sprintf("invalid cron step %q", part))
			}
			rangePart = strings.TrimSpace(part[:slash])
			stepText := strings.TrimSpace(part[slash+1:])
			parsed, err := strconv.Atoi(stepText)
			if err != nil || parsed <= 0 {
				return 0, false, model.NewError(model.CodeInvalidInput, "cron.schedule",
					fmt.Sprintf("invalid cron step %q", part))
			}
			step = parsed
		}

		low, high := 0, 0
		switch {
		case rangePart == "*":
			low, high = min, max
		case strings.Contains(rangePart, "-"):
			bounds := strings.SplitN(rangePart, "-", 2)
			parsedLow, err := parseCronValue(bounds[0], names)
			if err != nil {
				return 0, false, err
			}
			parsedHigh, err := parseCronValue(bounds[1], names)
			if err != nil {
				return 0, false, err
			}
			low, high = parsedLow, parsedHigh
		default:
			parsed, err := parseCronValue(rangePart, names)
			if err != nil {
				return 0, false, err
			}
			low = parsed
			high = parsed
			if strings.Contains(part, "/") {
				high = max
			}
		}
		if low < min || high > max || low > high {
			return 0, false, model.NewError(model.CodeInvalidInput, "cron.schedule",
				fmt.Sprintf("cron field %q is out of range", part))
		}
		for value := low; value <= high; value += step {
			bit := value
			if allowSeven && value == 7 {
				bit = 0
			}
			mask |= 1 << uint(bit)
		}
	}
	return mask, star, nil
}

func parseCronValue(raw string, names map[string]int) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, model.NewError(model.CodeInvalidInput, "cron.schedule", "empty cron value")
	}
	if names != nil {
		if value, ok := names[strings.ToUpper(raw)]; ok {
			return value, nil
		}
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return 0, model.NewError(model.CodeInvalidInput, "cron.schedule",
			fmt.Sprintf("invalid cron value %q", raw))
	}
	return value, nil
}

var monthNames = map[string]int{
	"JAN": 1, "FEB": 2, "MAR": 3, "APR": 4, "MAY": 5, "JUN": 6,
	"JUL": 7, "AUG": 8, "SEP": 9, "OCT": 10, "NOV": 11, "DEC": 12,
}

var weekdayNames = map[string]int{
	"SUN": 0, "MON": 1, "TUE": 2, "WED": 3, "THU": 4, "FRI": 5, "SAT": 6,
}

func (c *cronSpec) next(after time.Time, loc *time.Location) time.Time {
	local := after.In(loc)
	day := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
	limit := day.AddDate(cronSearchYears, 0, 0)
	for day.Before(limit) {
		if c.month&(1<<uint(day.Month())) != 0 && c.dayMatches(day) {
			for _, hour := range bitValues(c.hour) {
				for _, minute := range bitValues(c.minute) {
					candidate := time.Date(day.Year(), day.Month(), day.Day(), hour, minute, 0, 0, loc)
					if candidate.After(local) {
						return candidate
					}
				}
			}
		}
		day = day.AddDate(0, 0, 1)
	}
	return time.Time{}
}

func (c *cronSpec) dayMatches(day time.Time) bool {
	domMatch := c.day&(1<<uint(day.Day())) != 0
	dowMatch := c.weekday&(1<<uint(day.Weekday())) != 0
	switch {
	case c.dayStar && c.weekdayStar:
		return true
	case c.dayStar:
		return dowMatch
	case c.weekdayStar:
		return domMatch
	default:
		// Vixie cron matches either restricted field.
		return domMatch || dowMatch
	}
}

func bitValues(mask uint64) []int {
	values := make([]int, 0, 8)
	for index := 0; index < 64; index++ {
		if mask&(1<<uint(index)) != 0 {
			values = append(values, index)
		}
	}
	return values
}
