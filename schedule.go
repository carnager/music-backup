package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

// Each job keeps one outstanding occurrence across restarts. A new or
// changed schedule starts in the future, including for destructive pruning.
type schedule struct {
	job, at, path string
	next          time.Time
	rule          recurrence
}

func (p *schedule) save() error {
	tmp := p.path + ".tmp"
	if err := os.WriteFile(tmp, []byte(fmt.Sprintf("%s %d\n", p.at, p.next.Unix())), 0644); err != nil {
		return err
	}
	return os.Rename(tmp, p.path)
}

func (c *Config) validateSchedule() error {
	_, err := c.plans()
	return err
}

func (c *Config) plans() ([]*schedule, error) {
	switch c.Schedule {
	case "external":
		return nil, nil
	case "builtin":
	default:
		return nil, errors.New("SCHEDULE must be builtin or external")
	}
	var plans []*schedule
	for _, job := range []string{"daily", "weekly", "monthly"} {
		if c.Rules[job] == "off" {
			continue
		}
		rule, err := parseRecurrence(c.scheduleLabel(job))
		if err != nil {
			if c.Rules[job] == "" {
				return nil, fmt.Errorf("invalid %s time %q, expected HH:MM", job, c.Times[job])
			}
			return nil, fmt.Errorf("invalid %s: %w", scheduleKeys[job], err)
		}
		// Preserve legacy HH:MM state keys and keep the saved key one token.
		key := c.Times[job]
		if c.Rules[job] != "" {
			key = strings.ReplaceAll(strings.ToLower(c.Rules[job]), " ", "_")
		}
		plans = append(plans, &schedule{job: job, at: key, path: c.state(job + ".next"), rule: rule})
	}
	return plans, nil
}

func (s *server) initSchedule(now time.Time) error {
	plans, err := s.c.plans()
	if err != nil || s.c.Schedule == "external" {
		return err
	}
	for job, rule := range s.c.Rules {
		if rule == "off" {
			// Re-enabling a job must not replay runs from its disabled period.
			if err := os.Remove(s.c.state(job + ".next")); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	for _, p := range plans {
		data, err := os.ReadFile(p.path)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		var at string
		var stamp int64
		if _, err := fmt.Sscan(string(data), &at, &stamp); err == nil && at == p.at && stamp > 0 {
			p.next = time.Unix(stamp, 0)
		} else {
			p.next = p.rule.after(now, p.next)
			if err := p.save(); err != nil {
				return err
			}
		}
	}
	s.schedule = plans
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
		p.next = p.rule.after(now, p.next)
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
