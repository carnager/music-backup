package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// os/exec copies stderr concurrently with our stdout scanner.
type resticLog struct {
	mu  sync.Mutex
	dst io.Writer
}

func (l *resticLog) Write(data []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.dst.Write(data)
}

func (c *Config) passwordless() bool {
	env := c.ResticEnv
	return env["RESTIC_PASSWORD"] == "" && env["RESTIC_PASSWORD_FILE"] == "" && env["RESTIC_PASSWORD_COMMAND"] == ""
}

func (c *Config) resticCommand(ctx context.Context, args ...string) *exec.Cmd {
	if c.passwordless() {
		args = append([]string{"--insecure-no-password"}, args...)
	}
	cmd := exec.CommandContext(ctx, "restic", args...)
	cmd.Env = os.Environ()
	for key, value := range c.ResticEnv {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	// Asked to stop, restic is interrupted, so it can release its lock.
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 30 * time.Second

	return cmd
}

// Only Restic exit code 10 means the repository is missing. Never infer
// absence from backend diagnostics, which may also contain credentials.
func (c *Config) ensureRepository(ctx context.Context) error {
	if err := c.checkMount(); err != nil {
		return err
	}
	if c.passwordless() {
		return fmt.Errorf("repository initialization requires a Restic password, set RESTIC_PASSWORD_FILE")
	}
	err := c.resticCommand(ctx, "--no-lock", "--no-cache", "cat", "config").Run()
	if err == nil {
		return nil
	}
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 10 {
		return fmt.Errorf("cannot open Restic repository: %w", err)
	}
	if err := c.resticCommand(ctx, "init").Run(); err != nil {
		return fmt.Errorf("restic init failed: %w", err)
	}
	return nil
}

// restic is run as a program; its log goes to a file in the state folder.
func (c *Config) restic(ctx context.Context, logName string, args []string, onLine func(line []byte)) (string, error) {
	cmd := c.resticCommand(ctx, args...)
	var logBuf bytes.Buffer
	var logFile io.Writer = &logBuf
	if logName != "" {
		if f, err := os.Create(c.state(logName)); err == nil {
			defer f.Close()
			logFile = io.MultiWriter(&logBuf, f)
		}
	}
	cmd.Stderr = &resticLog{dst: logFile}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("restic: %w", err)
	}
	scan := bufio.NewScanner(stdout)
	scan.Buffer(make([]byte, 1<<20), 1<<24)
	for scan.Scan() {
		line := scan.Bytes()
		if onLine != nil && len(line) > 0 && (line[0] == '{' || line[0] == '[') {
			onLine(line)
		} else {
			cmd.Stderr.Write(append(line, '\n'))
		}
	}
	if scan.Err() != nil {
		stdout.Close()
	}
	err = cmd.Wait()
	if ctx.Err() != nil {
		return logBuf.String(), ctx.Err()
	}
	if scan.Err() != nil {
		return logBuf.String(), fmt.Errorf("reading restic output: %w", scan.Err())
	}
	if err != nil {
		return logBuf.String(), fmt.Errorf("%s", lastLines(logBuf.String(), 3, err.Error()))
	}
	return logBuf.String(), nil
}

func lastLines(text string, n int, fallback string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	if s := strings.TrimSpace(strings.Join(lines, "\n")); s != "" {
		return s
	}
	return fallback
}

// Backup is what a backup did, as the history keeps it.
type Backup struct {
	Files     map[string]int `json:"files,omitempty"`
	Added     string         `json:"added,omitempty"`
	AddedB    int64          `json:"addedBytes"`
	Processed string         `json:"processed,omitempty"`
	Took      string         `json:"took,omitempty"`
	Snapshot  string         `json:"snapshot,omitempty"`
}

func (c *Config) instanceTag() string { return "music-backup:" + c.Instance }

func (c *Config) backup(ctx context.Context, p *Progress, tag string, paths []string) (*Backup, error) {
	args := []string{"backup", "--json", "--compression", "off", "--host", "music-library", "--tag", tag, "--tag", c.instanceTag()}
	args = append(args, paths...)
	var summary struct {
		FilesNew, FilesChanged, FilesUnmodified int
		DataAdded, TotalBytesProcessed          int64
		TotalDuration                           float64
		SnapshotID                              string
	}
	var got bool
	_, err := c.restic(ctx, "backup.log", args, func(line []byte) {
		var m map[string]any
		if json.Unmarshal(line, &m) != nil {
			return
		}
		switch m["message_type"] {
		case "status":
			pct, _ := m["percent_done"].(float64)
			done, _ := m["files_done"].(float64)
			total, _ := m["total_files"].(float64)
			p.Update(fmt.Sprintf("%s of %s files looked at", thousands(int64(done)), thousands(int64(total))), int(pct*100))
		case "summary":
			var s struct {
				FilesNew            int     `json:"files_new"`
				FilesChanged        int     `json:"files_changed"`
				FilesUnmodified     int     `json:"files_unmodified"`
				DataAdded           int64   `json:"data_added"`
				TotalBytesProcessed int64   `json:"total_bytes_processed"`
				TotalDuration       float64 `json:"total_duration"`
				SnapshotID          string  `json:"snapshot_id"`
			}
			if json.Unmarshal(line, &s) == nil {
				summary.FilesNew, summary.FilesChanged, summary.FilesUnmodified = s.FilesNew, s.FilesChanged, s.FilesUnmodified
				summary.DataAdded, summary.TotalBytesProcessed = s.DataAdded, s.TotalBytesProcessed
				summary.TotalDuration, summary.SnapshotID = s.TotalDuration, s.SnapshotID
				got = true
			}
		}
	})
	if !got {
		return nil, err
	}
	b := &Backup{
		Files:     map[string]int{"new": summary.FilesNew, "changed": summary.FilesChanged, "unmodified": summary.FilesUnmodified},
		Added:     resticBytes(summary.DataAdded),
		AddedB:    summary.DataAdded,
		Processed: resticBytes(summary.TotalBytesProcessed),
		Took:      resticDuration(summary.TotalDuration),
		Snapshot:  shortID(summary.SnapshotID),
	}
	return b, err
}

// restore puts path back from a snapshot into target ("/" for in place),
// and says how many bytes that was; restic's file counts include folders.
func (c *Config) restore(ctx context.Context, p *Progress, snapshot, path, target string) (int64, error) {
	args := []string{"restore", snapshot, "--json", "--target", target, "--include", escapePattern(path)}
	var total int64
	_, err := c.restic(ctx, "restore.log", args, func(line []byte) {
		var m struct {
			Type     string  `json:"message_type"`
			Percent  float64 `json:"percent_done"`
			Done     int64   `json:"bytes_restored"`
			Skipped  int64   `json:"bytes_skipped"`
			AllBytes int64   `json:"total_bytes"`
		}
		if json.Unmarshal(line, &m) != nil {
			return
		}
		switch m.Type {
		case "status":
			p.Update(fmt.Sprintf("%s of %s", resticBytes(m.Done+m.Skipped), resticBytes(m.AllBytes)), int(m.Percent*100))
		case "summary":
			total = m.Done + m.Skipped
		}
	})
	return total, err
}

// escapePattern keeps restic's --include from reading a "[Live]" in a folder
// name as a pattern.
func escapePattern(path string) string {
	var b strings.Builder
	for _, r := range path {
		if strings.ContainsRune(`*?[]\`, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// Snapshot is one kept snapshot, for the page.
type Snapshot struct {
	ID    string   `json:"id"`
	Time  string   `json:"time"`
	Host  string   `json:"host"`
	Tags  []string `json:"tags"`
	Bytes int64    `json:"bytes"`
	Added int64    `json:"added"`
}

func (c *Config) cacheScope() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join([]string{c.ResticEnv["RESTIC_REPOSITORY"], c.ResticEnv["RESTIC_REPOSITORY_FILE"], c.Music, c.Checksums, c.Instance}, "\x00"))))
}

// Legacy snapshots had a single status tag and no instance identifier.
func (c *Config) matchesSnapshot(host string, paths, tags []string) bool {
	if host != "music-library" || len(paths) != 2 || !slices.Contains(paths, c.Music) || !slices.Contains(paths, filepath.Dir(c.Checksums)) {
		return false
	}
	if slices.Contains(tags, c.instanceTag()) {
		return true
	}
	return len(tags) == 1 && (tags[0] == "ok" || tags[0] == "audio-changed" || tags[0] == "unchecked")
}

type snapshotCache struct {
	Scope     string     `json:"scope"`
	Time      int64      `json:"time"`
	Error     string     `json:"error,omitempty"`
	Snapshots []Snapshot `json:"snapshots"`
}

func (c *Config) listSnapshots(ctx context.Context) ([]Snapshot, error) {
	list := []Snapshot{}
	out := &bytes.Buffer{}
	_, err := c.restic(ctx, "", []string{"snapshots", "--json", "--host", "music-library", "--path", c.Music, "--path", filepath.Dir(c.Checksums)}, func(line []byte) { out.Write(line) })
	if err != nil {
		return nil, err
	}
	var raw []struct {
		ID       string   `json:"id"`
		Paths    []string `json:"paths"`
		Time     string   `json:"time"`
		Hostname string   `json:"hostname"`
		Tags     []string `json:"tags"`
		Summary  struct {
			Bytes int64 `json:"total_bytes_processed"`
			Added int64 `json:"data_added"`
		} `json:"summary"`
	}
	if err = json.Unmarshal(out.Bytes(), &raw); err != nil {
		return nil, err
	}
	for _, s := range raw {
		if !c.matchesSnapshot(s.Hostname, s.Paths, s.Tags) {
			continue
		}
		list = append(list, Snapshot{ID: s.ID, Time: s.Time, Host: s.Hostname, Tags: s.Tags, Bytes: s.Summary.Bytes, Added: s.Summary.Added})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Time > list[j].Time })
	return list, nil
}

// refreshSnapshots lists the snapshots and keeps the list for the page.
func (c *Config) refreshSnapshots(ctx context.Context) error {
	list, err := c.listSnapshots(ctx)
	cache := snapshotCache{Scope: c.cacheScope(), Time: time.Now().Unix(), Snapshots: list}
	if err != nil {
		cache.Error = err.Error()
		// What was listed before stays shown.
		if old, ok := c.snapshots(); ok {
			cache.Snapshots = old.Snapshots
		}
	}
	data, _ := json.Marshal(cache)
	tmp := c.state("snapshots.json.partial")
	if os.WriteFile(tmp, data, 0o644) == nil {
		os.Rename(tmp, c.state("snapshots.json"))
	}
	return err
}

func (c *Config) snapshots() (snapshotCache, bool) {
	var cache snapshotCache
	data, err := os.ReadFile(c.state("snapshots.json"))
	if err != nil || json.Unmarshal(data, &cache) != nil || cache.Scope != c.cacheScope() {
		return snapshotCache{}, false
	}
	return cache, true
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// resticBytes writes sizes as restic does: "115.463 MiB".
func resticBytes(n int64) string {
	units := []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB"}
	v := float64(n)
	i := 0
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.3f %s", v, units[i])
}

func resticDuration(seconds float64) string {
	s := int(seconds + .5)
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

func thousands(n int64) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
