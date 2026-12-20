package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testConfig(t *testing.T, settings string) *Config {
	t.Helper()
	dir := t.TempDir()
	for _, k := range []string{"XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_DATA_HOME", "HOME"} {
		t.Setenv(k, dir)
	}
	for _, k := range []string{"BACKUP_SCHEDULE", "PRUNE_SCHEDULE", "CHECK_SCHEDULE", "RESTIC_PASSWORD", "RESTIC_PASSWORD_FILE", "RESTIC_PASSWORD_COMMAND", "RESTIC_REPOSITORY_FILE", "NTFY", "STAMP_HOST", "CHECKSUMS", "REQUIRED_MOUNT", "INSTANCE", "KEEP_DAILY", "KEEP_WEEKLY", "KEEP_MONTHLY", "CHECK_PERCENT", "HASH_WORKERS", "MAX_MISSING_PERCENT", "NTFY_TOKEN_FILE"} {
		t.Setenv(k, "")
	}
	t.Setenv("MUSIC", dir+"/library")
	t.Setenv("RESTIC_REPOSITORY", dir+"/repo")
	if err := os.Mkdir(dir+"/music-backup", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir+"/music-backup/config", []byte(settings), 0600); err != nil {
		t.Fatal(err)
	}
	// The only executable available to the server is a local stub.
	if err := os.WriteFile(dir+"/restic", []byte(`#!/bin/sh
echo "$*|$RESTIC_PASSWORD_FILE|$RESTIC_PASSWORD|$RESTIC_FEATURES|$BACKEND_TOKEN" >> "$HOME/calls"
echo '[]'
`), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	return loadConfig()
}

func TestResticEnvironment(t *testing.T) {
	for _, tc := range []struct{ settings, key, value, want string }{
		{"", "RESTIC_PASSWORD_FILE", "", "--insecure-no-password snapshots|||custom|token"},
		{"RESTIC_PASSWORD_FILE=~/key", "RESTIC_PASSWORD_FILE", "ignored", "snapshots|$HOME/key||custom|token"},
		{"RESTIC_PASSWORD=abc$xyz", "RESTIC_PASSWORD", "", "snapshots||abc$xyz|custom|token"},
		{"", "RESTIC_PASSWORD_COMMAND", "get-key", "snapshots|||custom|token"},
		{"", "RESTIC_PASSWORD_FILE", "/key", "snapshots|/key||custom|token"},
	} {
		t.Run(tc.key+tc.value, func(t *testing.T) {
			testConfig(t, tc.settings)
			t.Setenv(tc.key, tc.value)
			t.Setenv("RESTIC_FEATURES", "custom")
			t.Setenv("BACKEND_TOKEN", "token")
			c := loadConfig()
			if _, err := c.restic(t.Context(), "", []string{"snapshots"}, nil); err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(home() + "/calls")
			if err != nil || strings.TrimSpace(string(b)) != strings.ReplaceAll(tc.want, "$HOME", home()) {
				t.Fatalf("%q %v", b, err)
			}
		})
	}
}

func TestWebJob(t *testing.T) {
	c := testConfig(t, "")
	s := &server{c: c, ctx: t.Context()}
	r := httptest.NewRequest("POST", "/api/jobs/weekly", nil)
	r.SetPathValue("job", "weekly")
	if _, err := s.startJob(r); err != nil {
		t.Fatal(err)
	}
	s.workers.Wait()
	var e Entry
	if h := history(c); len(h) != 1 || json.Unmarshal(h[0], &e) != nil || e.Job != "weekly" || e.Result != "ok" {
		t.Fatalf("history %s", h)
	}
	if err := s.launch("test", "test", func(ctx context.Context, p *Progress) { <-ctx.Done() }); err != nil {
		t.Fatal(err)
	}
	_, err := s.startJob(r)
	var he httpError
	if !errors.As(err, &he) || he.code != 409 {
		t.Fatalf("expected busy, got %v", err)
	}
	if _, err := s.stop(r); err != nil {
		t.Fatal(err)
	}
	s.workers.Wait()
	if running(c) != nil {
		t.Fatal("still running")
	}
}

func TestSchedule(t *testing.T) {
	c := testConfig(t, "SCHEDULE=builtin\nDAILY_AT=04:30\nWEEKLY_AT=05:00\nMONTHLY_AT=06:00")
	start := time.Date(2026, 1, 31, 20, 0, 0, 0, time.UTC)
	s := &server{c: c, ctx: t.Context()}
	if err := s.initSchedule(start); err != nil {
		t.Fatal(err)
	}
	next := s.nextRuns()
	for job, hour := range map[string]int{"daily": 4, "weekly": 5, "monthly": 6} {
		minute := 0
		if job == "daily" {
			minute = 30
		}
		if *next[job] != time.Date(2026, 2, 1, hour, minute, 0, 0, time.UTC).Unix() {
			t.Errorf("%s next %v", job, time.Unix(*next[job], 0))
		}
	}
	later := start.AddDate(0, 0, 3)
	s = &server{c: c, ctx: t.Context()}
	if err := s.initSchedule(later); err != nil {
		t.Fatal(err)
	}
	l, err := lock(c, false)
	if err != nil {
		t.Fatal(err)
	}
	s.runDue(later)
	l.Release()
	if len(history(c)) != 0 || *s.nextRuns()["daily"] != *next["daily"] {
		t.Fatal("busy occurrence lost")
	}
	for range 4 {
		s.runDue(later)
		s.workers.Wait()
	}
	if len(history(c)) != 3 {
		t.Fatalf("catch-up history %s", history(c))
	}
	c.Times["weekly"] = "25:01"
	if err := (&server{c: c}).initSchedule(later); err == nil {
		t.Fatal("accepted invalid time")
	}
}

func TestFirstScanWithoutAudio(t *testing.T) {
	dir := t.TempDir()
	list := filepath.Join(dir, "checksums", "list")
	if _, _, _, err := checkAudio(t.Context(), list, dir, checkOptions{Workers: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(list); err != nil {
		t.Fatal(err)
	}
}

func TestGuardsPreserveChecksums(t *testing.T) {
	c := testConfig(t, "MAX_MISSING_PERCENT=30")
	if err := os.Mkdir(c.Music, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c.Music, "cover.jpg"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(c.Music, "gone.flac")
	if err := saveList(c.Checksums, map[string]listEntry{path: {Path: path, Audio: "expected"}}); err != nil {
		t.Fatal(err)
	}
	p := newProgress(c, "daily", "test")
	c.RequiredMount = c.Music
	if err := c.daily(t.Context(), p, &Entry{}); err == nil || !strings.Contains(err.Error(), "not mounted") {
		t.Fatalf("missing mount: %v", err)
	}
	c.RequiredMount = "/"
	if err := c.daily(t.Context(), p, &Entry{}); err == nil || !strings.Contains(err.Error(), "1 of 1") {
		t.Fatalf("missing files: %v", err)
	}
	if _, err := os.Stat(home() + "/calls"); !os.IsNotExist(err) {
		t.Fatal("restic ran despite guard")
	}
	if list, err := loadList(c.Checksums); err != nil || list[path].Audio != "expected" {
		t.Fatalf("baseline lost: %v %v", list, err)
	}
	c.Policy.MaxMissing = 100
	if err := c.daily(t.Context(), p, &Entry{}); err != nil {
		t.Fatal(err)
	}
	if list, err := loadList(c.Checksums); err != nil || len(list) != 0 {
		t.Fatalf("intentional deletion not accepted: %v %v", list, err)
	}
}

func TestInvalidPolicy(t *testing.T) {
	for _, settings := range []string{"KEEP_DAILY=-1", "KEEP_DAILY=0\nKEEP_WEEKLY=0\nKEEP_MONTHLY=0", "HASH_WORKERS=0", "CHECK_PERCENT=101", "MAX_MISSING_PERCENT=oops", "INSTANCE=bad,tag", "REQUIRED_MOUNT=relative"} {
		t.Run(settings, func(t *testing.T) {
			c := testConfig(t, settings)
			if err := c.require("MUSIC"); err == nil {
				t.Fatal("invalid configuration accepted")
			}
		})
	}
}
