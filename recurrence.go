package main

import (
	"errors"
	"strconv"
	"strings"
	"time"
)

var scheduleKeys = map[string]string{
	"daily": "BACKUP_SCHEDULE", "weekly": "PRUNE_SCHEDULE", "monthly": "CHECK_SCHEDULE",
}

func (c *Config) scheduleLabel(job string) string {
	if rule := c.Rules[job]; rule != "" {
		return rule
	}
	prefix := map[string]string{"daily": "Daily", "weekly": "Sunday", "monthly": "Monthly on 1"}
	return prefix[job] + " at " + c.Times[job]
}

type recurrence struct {
	hour, minute int
	days         int
	monthDay     int
	weekdays     [7]bool
}

func parseRecurrence(label string) (recurrence, error) {
	var r recurrence
	invalid := errors.New("expected daily, weekdays, a weekday list, every N days (1–365), or monthly on N (1–31), followed by 'at HH:MM', or off")
	when, at, ok := strings.Cut(strings.ToLower(label), " at ")
	clock, err := time.Parse("15:04", at)
	if !ok || err != nil || len(at) != 5 {
		return r, invalid
	}
	r.hour, r.minute = clock.Hour(), clock.Minute()
	switch {
	case when == "daily" || when == "every day":
		r.days = 1
	case when == "weekdays":
		for d := time.Monday; d <= time.Friday; d++ {
			r.weekdays[d] = true
		}
	case strings.HasPrefix(when, "every ") && strings.HasSuffix(when, " days"):
		r.days, err = strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(when, "every "), " days"))
		if err != nil || r.days < 1 || r.days > 365 {
			return r, invalid
		}
	case strings.HasPrefix(when, "monthly on "):
		r.monthDay, err = strconv.Atoi(strings.TrimPrefix(when, "monthly on "))
		if err != nil || r.monthDay < 1 || r.monthDay > 31 {
			return r, invalid
		}
	default:
		for _, name := range strings.Split(when, ",") {
			name = strings.TrimSpace(name)
			matched := false
			for d := time.Sunday; d <= time.Saturday; d++ {
				full := strings.ToLower(d.String())
				if name == full || name == full[:3] {
					r.weekdays[d] = true
					matched = true
					break
				}
			}
			if !matched {
				return r, invalid
			}
		}
	}
	return r, nil
}

// Anchor multi-day intervals to the scheduled date, even after downtime.
// Use calendar days so a change of UTC offset doesn't shift the local hour.
func (r recurrence) after(now, previous time.Time) time.Time {
	date := now
	step := 1
	if r.days > 1 && !previous.IsZero() {
		date = previous.In(now.Location()).AddDate(0, 0, r.days)
		step = r.days
	}
	// Advance at noon to avoid clock changes around midnight.
	date = time.Date(date.Year(), date.Month(), date.Day(), 12, 0, 0, 0, now.Location())
	for ; ; date = date.AddDate(0, 0, step) {
		if r.days == 0 && date.Day() != r.monthDay && !r.weekdays[date.Weekday()] {
			continue
		}
		t := time.Date(date.Year(), date.Month(), date.Day(), r.hour, r.minute, 0, 0, now.Location())
		if t.After(now) {
			return t
		}
	}
}
