package main

import (
	"testing"
	"time"
)

func TestRecurrence(t *testing.T) {
	start := time.Date(2026, 1, 31, 20, 0, 0, 0, time.UTC)
	for label, want := range map[string]string{
		"Monday, Thu at 03:30":   "2026-02-02 03:30",
		"sat,sun at 20:00":       "2026-02-01 20:00",
		"weekdays at 08:00":      "2026-02-02 08:00",
		"daily at 20:01":         "2026-01-31 20:01",
		"every day at 00:00":     "2026-02-01 00:00",
		"monthly on 31 at 10:00": "2026-03-31 10:00",
	} {
		r, err := parseRecurrence(label)
		if err != nil {
			t.Fatal(label, err)
		}
		if got := r.after(start, time.Time{}).Format("2006-01-02 15:04"); got != want {
			t.Errorf("%s: got %s, want %s", label, got, want)
		}
	}
	for _, label := range []string{"", "every 0 days at 12:00", "monthly on 32 at 00:00", "Mon, at 00:00", "Sun at 24:00", "daily at 3:00", "Mon, F at 02:00", "off at 00:00"} {
		if _, err := parseRecurrence(label); err == nil {
			t.Errorf("accepted %q", label)
		}
	}
}

func TestCustomSchedule(t *testing.T) {
	c := testConfig(t, "SCHEDULE=builtin\nDAILY_AT=invalid\nBACKUP_SCHEDULE=\"every 3 days at 03:30\"\nPRUNE_SCHEDULE=OFF\nCHECK_SCHEDULE=off")
	start := time.Date(2026, 1, 31, 20, 0, 0, 0, time.UTC)
	s := &server{c: c}
	if err := s.initSchedule(start); err != nil {
		t.Fatal(err)
	}
	first := time.Date(2026, 2, 1, 3, 30, 0, 0, time.UTC)
	if got := s.nextRuns(); len(got) != 1 || *got["daily"] != first.Unix() {
		t.Fatal(got)
	}
	later := first.AddDate(0, 0, 7)
	s = &server{c: c}
	if err := s.initSchedule(later); err != nil {
		t.Fatal(err)
	}
	p := s.schedule[0]
	if !p.next.Equal(first) || !p.rule.after(later, p.next).Equal(first.AddDate(0, 0, 9)) {
		t.Fatal("lost interval across downtime")
	}
	c.Rules["daily"] = "off"
	if err := s.initSchedule(later); err != nil || len(s.schedule) != 0 {
		t.Fatal("disable", err)
	}
	c.Rules["daily"] = "every 3 days at 03:30"
	if err := s.initSchedule(later); err != nil || !s.schedule[0].next.After(later) {
		t.Fatal("re-enable", err)
	}
	c.Rules["daily"] = "monday"
	if err := c.validateSchedule(); err == nil {
		t.Fatal("invalid rule accepted")
	}
}
