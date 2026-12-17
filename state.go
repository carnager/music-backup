package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
)

// One thing at a time touches the backup: a nightly job, a check, a restore.
// Whoever holds the lock describes what it does in running.json.

var errBusy = errors.New("busy")

type Lock struct{ f *os.File }

func lock(c *Config, wait bool) (*Lock, error) {
	f, err := os.OpenFile(c.state("lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	how := syscall.LOCK_EX
	if !wait {
		how |= syscall.LOCK_NB
	}
	if err := syscall.Flock(int(f.Fd()), how); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errBusy
		}
		return nil, err
	}
	return &Lock{f}, nil
}

func (l *Lock) Release() {
	syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN)
	l.f.Close()
}

type StepLog struct {
	Time    int64  `json:"time"`
	Message string `json:"message"`
}

// Running is what is being done now.
type Running struct {
	Steps   []StepLog `json:"steps,omitempty"`
	ID      string    `json:"id"`
	Job     string    `json:"job"`
	Title   string    `json:"title"`
	Step    string    `json:"step"`
	Detail  string    `json:"detail,omitempty"`
	Percent int       `json:"percent"` // -1 when unknown
	Started int64     `json:"started"`
	PID     int       `json:"pid"`
}

// running is what holds the lock, or nil when nothing does.
func running(c *Config) *Running {
	if l, err := lock(c, false); err == nil {
		l.Release()
		return nil
	} else if !errors.Is(err, errBusy) {
		return nil
	}
	var r Running
	data, err := os.ReadFile(c.state("running.json"))
	if err != nil || json.Unmarshal(data, &r) != nil {
		return &Running{Title: "Something", Step: "starting", Percent: -1}
	}
	return &r
}

// Progress keeps running.json current, at most every two seconds.
type Progress struct {
	c    *Config
	mu   sync.Mutex
	r    Running
	last time.Time
}

func newProgress(c *Config, job, title string) *Progress {
	p := &Progress{c: c, r: Running{ID: rand.Text(), Job: job, Title: title, Percent: -1, Started: time.Now().Unix(), PID: os.Getpid()}}
	p.write()
	return p
}

// A stop request targets a single run, never a PID that could be reused or
// belong to the long-lived web server. Both processes share the state dir.
func (c *Config) requestStop() (*Running, error) {
	r := running(c)
	if r == nil {
		return nil, fmt.Errorf("nothing is running")
	}
	if r.ID == "" {
		return nil, fmt.Errorf("job is starting or does not support stop")
	}
	if err := os.WriteFile(c.state("stop"), []byte(r.ID), 0600); err != nil {
		return nil, err
	}
	return r, nil
}

func (p *Progress) cancellable(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	id := p.r.ID
	go func() {
		tick := time.NewTicker(250 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if data, err := os.ReadFile(p.c.state("stop")); err == nil && string(data) == id {
					cancel()
					return
				}
			}
		}
	}()
	return ctx, cancel
}

func (p *Progress) write() {
	data, _ := json.Marshal(p.r)
	tmp := p.c.state("running.json.partial")
	if os.WriteFile(tmp, data, 0o644) == nil {
		os.Rename(tmp, p.c.state("running.json"))
	}
	p.last = time.Now()
}

// Step starts a new step.
func (p *Progress) Step(step string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.r.Steps = append(p.r.Steps, StepLog{time.Now().Unix(), step})
	p.r.Step, p.r.Detail, p.r.Percent = step, "", -1
	p.write()
}

// Update says how far the step is.
func (p *Progress) Update(detail string, percent int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.r.Detail, p.r.Percent = detail, percent
	if time.Since(p.last) > 2*time.Second {
		p.write()
	}
}

// Entry is one line of the history: a job or an action, and how it went.
type Entry struct {
	Steps     []StepLog `json:"steps,omitempty"`
	Time      int64     `json:"time"`
	Job       string    `json:"job"`
	Result    string    `json:"result"` // ok, failed, skipped, stopped
	Detail    string    `json:"detail,omitempty"`
	Error     string    `json:"error,omitempty"`
	Checksums *Sums     `json:"checksums,omitempty"`
	Flagged   []Flag    `json:"flagged,omitempty"`
	Backup    *Backup   `json:"backup,omitempty"`
}

const historyKept = 400

func history(c *Config) []json.RawMessage {
	f, err := os.Open(c.state("history.jsonl"))
	if err != nil {
		return nil
	}
	defer f.Close()
	var all []json.RawMessage
	scan := bufio.NewScanner(f)
	scan.Buffer(make([]byte, 1<<20), 1<<24)
	for scan.Scan() {
		line := strings.TrimSpace(scan.Text())
		if line != "" && json.Valid([]byte(line)) {
			all = append(all, json.RawMessage(line))
		}
	}
	return all
}

func recordAction(c *Config, ctx context.Context, p *Progress, detail string, err error) Entry {
	job := p.r.Job
	e := Entry{Job: job, Steps: p.r.Steps, Detail: detail, Result: "ok", Time: time.Now().Unix()}
	switch {
	case ctx.Err() != nil:
		e.Result = "stopped"
	case err != nil:
		e.Result, e.Error = "failed", err.Error()
	}
	if job != "refresh" {
		record(c, e)
	}
	return e
}

func record(c *Config, e Entry) {
	if e.Time == 0 {
		e.Time = time.Now().Unix()
	}
	data, _ := json.Marshal(e)
	all := append(history(c), data)
	if len(all) > historyKept {
		all = all[len(all)-historyKept:]
	}
	var b strings.Builder
	for _, line := range all {
		b.Write(line)
		b.WriteByte('\n')
	}
	tmp := c.state("history.jsonl.partial")
	if os.WriteFile(tmp, []byte(b.String()), 0o644) == nil {
		os.Rename(tmp, c.state("history.jsonl"))
	}
}

// The files flagged now: set by the nightly and monthly checks, cleared by
// a restore or a re-rip taken in.
func flagged(c *Config) []Flag {
	var flags []Flag
	data, err := os.ReadFile(c.state("flagged.json"))
	if err == nil && json.Unmarshal(data, &flags) == nil {
		return flags
	}
	// Before flagged.json: the last run that looked.
	all := history(c)
	for i := len(all) - 1; i >= 0; i-- {
		var e Entry
		if json.Unmarshal(all[i], &e) == nil && (e.Job == "daily" || e.Job == "monthly") && e.Checksums != nil {
			return e.Flagged
		}
	}
	return nil
}

func setFlagged(c *Config, flags []Flag) {
	if flags == nil {
		flags = []Flag{}
	}
	data, _ := json.Marshal(flags)
	tmp := c.state("flagged.json.partial")
	if os.WriteFile(tmp, data, 0o644) == nil {
		os.Rename(tmp, c.state("flagged.json"))
	}
}

// replaceFlagged puts what a check of one folder found in place of what was
// flagged there before.
func replaceFlagged(c *Config, folder string, found []Flag) {
	var kept []Flag
	for _, f := range flagged(c) {
		if f.Path != folder && !strings.HasPrefix(f.Path, folder+"/") {
			kept = append(kept, f)
		}
	}
	setFlagged(c, append(kept, found...))
}

func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}
