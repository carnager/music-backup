package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"
)

// Each job keeps one outstanding occurrence across restarts. A new or
// changed schedule starts in the future, including for destructive pruning.
type schedule struct {
	job, at, path string
	next          time.Time
}

func (p *schedule) after(now time.Time) time.Time {
	clock, _ := time.Parse("15:04", p.at)
	for day := 0; ; day++ {
		d := now.AddDate(0, 0, day)
		if p.job == "weekly" && d.Weekday() != time.Sunday || p.job == "monthly" && d.Day() != 1 {
			continue
		}
		t := time.Date(d.Year(), d.Month(), d.Day(), clock.Hour(), clock.Minute(), 0, 0, d.Location())
		if t.After(now) {
			return t
		}
	}
}

func (p *schedule) save() error {
	tmp := p.path + ".tmp"
	if err := os.WriteFile(tmp, []byte(fmt.Sprintf("%s %d\n", p.at, p.next.Unix())), 0644); err != nil {
		return err
	}
	return os.Rename(tmp, p.path)
}

func (c *Config) validateSchedule() error {
	switch c.Schedule {
	case "external":
		return nil
	case "builtin":
	default:
		return errors.New("SCHEDULE must be builtin or external")
	}
	for _, job := range []string{"daily", "weekly", "monthly"} {
		at := c.Times[job]
		if _, err := time.Parse("15:04", at); err != nil || len(at) != 5 {
			return fmt.Errorf("invalid %s time %q, expected HH:MM", job, at)
		}
	}
	return nil
}

func (s *server) initSchedule(now time.Time) error {
	if err := s.c.validateSchedule(); err != nil {
		return err
	}
	if s.c.Schedule == "external" {
		return nil
	}
	for _, job := range []string{"daily", "weekly", "monthly"} {
		p := &schedule{job: job, at: s.c.Times[job], path: s.c.state(job + ".next")}
		data, err := os.ReadFile(p.path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		var at string
		var stamp int64
		if _, err := fmt.Sscan(string(data), &at, &stamp); err == nil && at == p.at && stamp > 0 {
			p.next = time.Unix(stamp, 0)
		} else {
			p.next = p.after(now)
			if err := p.save(); err != nil {
				return err
			}
		}
		s.schedule = append(s.schedule, p)
	}
	return nil
}

func (s *server) runDue(now time.Time) {
	s.nextMu.Lock()
	defer s.nextMu.Unlock()
	for _, p := range s.schedule {
		if p.next.After(now) {
			continue
		}
		if err := s.launchJob(p.job); err != nil {
			var he httpError
			if !errors.As(err, &he) || he.code != 409 {
				fmt.Fprintln(os.Stderr, "music-backup:", err)
			}
			return
		}
		p.next = p.after(now)
		if err := p.save(); err != nil {
			fmt.Fprintln(os.Stderr, "music-backup:", err)
		}
		return
	}
}

func (s *server) maintain() {
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	var check time.Time
	for s.ctx.Err() == nil {
		now := time.Now()
		if len(s.schedule) > 0 {
			s.runDue(now)
		}
		if now.After(check) {
			check = now.Add(10 * time.Minute)
			if cache, ok := s.c.snapshots(); !ok || now.Sub(time.Unix(cache.Time, 0)) > 6*time.Hour {
				s.launch("refresh", "Listing the snapshots", func(ctx context.Context, p *Progress) {
					ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
					defer cancel()
					s.c.refreshSnapshots(ctx)
				})
			}
		}
		select {
		case <-s.ctx.Done():
			return
		case <-tick.C:
		}
	}
}
