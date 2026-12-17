package main

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

func runCLI(t *testing.T, c *Config, want int, cmd string, args ...string) string {
	t.Helper()
	var out, stderr bytes.Buffer
	code := cmdCLI(c, cmd, args, &out, &stderr)
	if code != want {
		t.Fatalf("%s %v returned %d, want %d: %s %s", cmd, args, code, want, out.String(), stderr.String())
	}
	if slices.Contains(args, "--json") && !json.Valid(out.Bytes()) {
		t.Fatalf("invalid JSON: %s", out.String())
	}
	return out.String()
}

func TestCLI(t *testing.T) {
	c := testConfig(t, "SCHEDULE=builtin\nWEEKLY_AT=25:00\nRESTIC_PASSWORD=secret-text")
	report := runCLI(t, c, 1, "doctor", "--json")
	if strings.Contains(report, "secret-text") || !strings.Contains(report, "invalid weekly time") || !strings.Contains(report, "ffmpeg") {
		t.Fatal(report)
	}
	if err := c.validateSchedule(); err == nil {
		t.Fatal("invalid schedule accepted")
	}
	record(c, Entry{Job: "daily", Result: "ok"})
	record(c, Entry{Job: "weekly", Result: "failed", Error: "failure"})
	if out := runCLI(t, c, 0, "history", "--json", "--limit", "1"); !strings.Contains(out, "failure") || strings.Contains(out, "daily") {
		t.Fatal(out)
	}
	if out := runCLI(t, c, 0, "status", "--json"); !strings.Contains(out, "daily") {
		t.Fatal(out)
	}
	runCLI(t, c, 1, "restore", "--json", "../escape")
	runCLI(t, c, 2, "restore")
	runCLI(t, c, 1, "stop", "--json")
	s := &server{ctx: t.Context(), c: c}
	done := make(chan struct{})
	if err := s.launch("test", "test", func(ctx context.Context, p *Progress) { <-ctx.Done(); close(done) }); err != nil {
		t.Fatal(err)
	}
	runCLI(t, c, 0, "stop", "--json")
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("job didn't stop")
	}
	s.workers.Wait()
	if s.ctx.Err() != nil {
		t.Fatal("server stopped")
	}
}

func TestSnapshotChoice(t *testing.T) {
	list := []Snapshot{{ID: "aaa1", Tags: []string{"audio-changed"}}, {ID: "aaa2", Tags: []string{"ok"}}}
	if snap, err := selectSnapshot(list, ""); err != nil || snap.ID != "aaa2" {
		t.Fatal(snap, err)
	}
	if _, err := selectSnapshot(list[:1], ""); err == nil {
		t.Fatal("no clean snapshot")
	}
	if _, err := selectSnapshot(list, "aaa"); err == nil {
		t.Fatal("ambiguous prefix")
	}
	if _, err := selectSnapshot(list, "other"); err == nil {
		t.Fatal("unknown id")
	}
}
