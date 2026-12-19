package main

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Exercise real backup, corruption detection, restore and pruning. Never
// inherit the developer's repository, authentication or notification setup.
func TestResticRoundTrip(t *testing.T) {
	for _, tool := range []string{"restic", "ffmpeg"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s unavailable", tool)
		}
	}
	for _, pair := range os.Environ() {
		key, _, _ := strings.Cut(pair, "=")
		if strings.HasPrefix(key, "RESTIC_") {
			t.Setenv(key, "")
			os.Unsetenv(key)
		}
	}
	dir := t.TempDir()
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(key, dir)
	}
	for _, key := range []string{"ALLOWED_NETWORKS", "STAMP_HOST", "NTFY", "REQUIRED_MOUNT", "CHECKSUMS", "NTFY_TOKEN_FILE"} {
		t.Setenv(key, "")
	}
	t.Setenv("MUSIC", filepath.Join(dir, "music"))
	t.Setenv("RESTIC_REPOSITORY", filepath.Join(dir, "repo"))
	t.Setenv("RESTIC_PASSWORD", "local integration test")
	t.Setenv("INSTANCE", "albums")
	t.Setenv("RESTORE_DIR", filepath.Join(dir, "restore"))
	t.Setenv("LISTEN", "127.0.0.1:8098")
	t.Setenv("SCHEDULE", "external")
	t.Setenv("KEEP_DAILY", "1")
	t.Setenv("KEEP_WEEKLY", "0")
	t.Setenv("KEEP_MONTHLY", "0")
	t.Setenv("MAX_MISSING_PERCENT", "30")
	t.Setenv("HASH_WORKERS", "1")
	t.Setenv("CHECK_PERCENT", "100")
	c := loadConfig()
	if err := c.require("MUSIC", "RESTIC_REPOSITORY"); err != nil {
		t.Fatal(err)
	}
	run := func(name string, args ...string) []byte {
		t.Helper()
		out, err := exec.CommandContext(t.Context(), name, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v: %s", name, args, err, out)
		}
		return out
	}
	if err := c.ensureRepository(t.Context()); err != nil {
		t.Fatal(err)
	}
	before := run("restic", "cat", "config")
	if err := c.ensureRepository(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, run("restic", "cat", "config")) {
		t.Fatal("repository changed on restart")
	}
	if err := os.Mkdir(c.Music, 0700); err != nil {
		t.Fatal(err)
	}
	track := filepath.Join(c.Music, "song [live].flac")
	synth := func(freq string) {
		run("ffmpeg", "-v", "error", "-y", "-f", "lavfi", "-i", "sine=duration=0.1:frequency="+freq, track)
	}
	synth("440")
	runCLI(t, c, 0, "doctor", "--json")
	wrong := loadConfig()
	wrong.ResticEnv["RESTIC_PASSWORD"] = "wrong-password"
	if err := wrong.ensureRepository(t.Context()); err == nil || !strings.Contains(err.Error(), "cannot open") {
		t.Fatalf("wrong password should fail the probe: %v", err)
	}
	if out := runCLI(t, wrong, 1, "doctor", "--json"); strings.Contains(out, "wrong-password") || !strings.Contains(out, "cannot open repository") {
		t.Fatal(out)
	}
	original, err := os.ReadFile(track)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	p := newProgress(c, "daily", "test")
	var first Entry
	if err := c.daily(ctx, p, &first); err != nil {
		t.Fatal(err)
	}
	other := *c
	other.Instance = "concerts"
	paths := []string{c.Music, filepath.Dir(c.Checksums)}
	foreign, err := other.backup(ctx, p, "ok", paths)
	if err != nil {
		t.Fatal(err)
	}
	run("restic", "backup", "--host", "music-library", "--tag", "ok", paths[0], paths[1])
	synth("880")
	var second Entry
	if err := c.daily(ctx, p, &second); err != nil {
		t.Fatal(err)
	}
	if len(second.Flagged) != 1 || second.Flagged[0].Kind != "changed" {
		t.Fatalf("expected changed audio: %+v", second)
	}
	if err := c.refreshSnapshots(ctx); err != nil {
		t.Fatal(err)
	}
	cache, ok := c.snapshots()
	if !ok || len(cache.Snapshots) != 3 {
		t.Fatalf("expected two own snapshots and legacy: %+v", cache)
	}
	if _, ok := other.snapshots(); ok {
		t.Fatal("cache crossed instances")
	}
	for _, s := range cache.Snapshots {
		if shortID(s.ID) == foreign.Snapshot {
			t.Fatal("foreign snapshot listed")
		}
	}
	// Browsing a snapshot must find files even after the live album is removed.
	saved := filepath.Join(dir, "moved.flac")
	if err := os.Rename(track, saved); err != nil {
		t.Fatal(err)
	}
	s := &server{ctx: ctx, c: c}
	for _, query := range []string{"", "LiVe", "absent"} {
		body, _ := json.Marshal(map[string]string{"snapshot": cache.Snapshots[0].ID, "path": c.Music, "query": query})
		req := httptest.NewRequest("POST", "/api/browse", bytes.NewReader(body))
		w := httptest.NewRecorder()
		req.Header.Set("Content-Type", "application/json")
		s.action(s.snapshotContents)(w, req)
		var got snapshotListing
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil {
			t.Fatal(w.Body.String())
		}
		if query == "absent" {
			if len(got.Entries) != 0 {
				t.Fatal(got)
			}
		} else if len(got.Entries) != 1 || got.Entries[0].Path != track || got.Entries[0].Type != "file" {
			t.Fatalf("unexpected snapshot contents: %+v", got)
		}
	}
	if err := os.Rename(saved, track); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "restore")
	if out := runCLI(t, c, 0, "snapshots", "--json"); strings.Contains(out, foreign.Snapshot) || !strings.Contains(out, first.Backup.Snapshot) {
		t.Fatal(out)
	}
	runCLI(t, c, 0, "restore", "--json", "--snapshot", first.Backup.Snapshot, filepath.Base(track))
	if current, err := os.ReadFile(track); err != nil || bytes.Equal(original, current) {
		t.Fatal("side restore overwrote the library")
	}
	restored, err := os.ReadFile(filepath.Join(target, track))
	if err != nil || !bytes.Equal(original, restored) {
		t.Fatalf("restore mismatch: %v", err)
	}
	// Marking a snapshot clean must preserve its ownership tag.
	r := httptest.NewRequest("POST", "/", nil)
	for _, snap := range cache.Snapshots {
		if shortID(snap.ID) == second.Backup.Snapshot {
			r.SetPathValue("id", snap.ID)
		}
	}
	if _, err := s.markClean(r); err != nil {
		t.Fatal(err)
	}
	s.workers.Wait()
	cache, _ = c.snapshots()
	if len(cache.Snapshots) != 3 || !slices.Contains(cache.Snapshots[0].Tags, c.instanceTag()) || !slices.Contains(cache.Snapshots[0].Tags, "ok") {
		t.Fatalf("clean tags: %+v", cache)
	}
	runCLI(t, c, 0, "restore", "--in-place", "--snapshot", first.Backup.Snapshot, track)
	if current, err := os.ReadFile(track); err != nil || !bytes.Equal(original, current) {
		t.Fatal("in-place restore failed")
	}
	if err := c.monthly(ctx, p, &Entry{}); err != nil {
		t.Fatal(err)
	}
	if err := c.weekly(ctx, p); err != nil {
		t.Fatal(err)
	}
	var all []struct {
		ID string `json:"short_id"`
	}
	if err := json.Unmarshal(run("restic", "snapshots", "--json"), &all); err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 {
		t.Fatalf("expected one own, one foreign and one legacy snapshot, got %v", all)
	}
	for _, s := range all {
		if s.ID == first.Backup.Snapshot {
			t.Fatal("obsolete own snapshot survived")
		}
	}
}
