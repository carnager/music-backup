package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"
)

// restic is run as a program; its log goes to a file in the state folder.
func (c *Config) restic(ctx context.Context, logName string, args []string, onLine func(line []byte)) (string, error) {
	full := append([]string{"--insecure-no-password"}, args...)
	cmd := exec.CommandContext(ctx, "restic", full...)
	cmd.Env = append(os.Environ(),
		"RESTIC_REPOSITORY="+c.Repository,
		// The NAS mount's device number changes with every mount and every
		// machine; kept out of the snapshots, a remount does not rewrite
		// every folder's record.
		"RESTIC_FEATURES=device-id-for-hardlinks",
	)
	// Asked to stop, restic is interrupted, so it can release its lock.
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 30 * time.Second

	var logBuf bytes.Buffer
	var logFile io.Writer = &logBuf
	if logName != "" {
		if f, err := os.Create(c.state(logName)); err == nil {
			defer f.Close()
			logFile = io.MultiWriter(&logBuf, f)
		}
	}
	cmd.Stderr = logFile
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
			logFile.Write(append(line, '\n'))
		}
	}
	err = cmd.Wait()
	if ctx.Err() != nil {
		return logBuf.String(), ctx.Err()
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

func (c *Config) backup(ctx context.Context, p *Progress, tag string, paths []string) (*Backup, error) {
	args := []string{"backup", "--json", "--compression", "off", "--host", "music-library", "--tag", tag}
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

type snapshotCache struct {
	Time      int64      `json:"time"`
	Error     string     `json:"error,omitempty"`
	Snapshots []Snapshot `json:"snapshots"`
}

// refreshSnapshots lists the snapshots and keeps the list for the page.
func (c *Config) refreshSnapshots(ctx context.Context) error {
	var list []Snapshot
	out := &bytes.Buffer{}
	_, err := c.restic(ctx, "", []string{"snapshots", "--json"}, func(line []byte) { out.Write(line) })
	cache := snapshotCache{Time: time.Now().Unix()}
	if err == nil {
		var raw []struct {
			ID       string   `json:"short_id"`
			Time     string   `json:"time"`
			Hostname string   `json:"hostname"`
			Tags     []string `json:"tags"`
			Summary  struct {
				Bytes int64 `json:"total_bytes_processed"`
				Added int64 `json:"data_added"`
			} `json:"summary"`
		}
		if err = json.Unmarshal(out.Bytes(), &raw); err == nil {
			for _, s := range raw {
				tags := s.Tags
				if tags == nil {
					tags = []string{}
				}
				list = append(list, Snapshot{ID: s.ID, Time: s.Time, Host: s.Hostname, Tags: tags, Bytes: s.Summary.Bytes, Added: s.Summary.Added})
			}
			sort.Slice(list, func(i, j int) bool { return list[i].Time > list[j].Time })
			cache.Snapshots = list
		}
	}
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
	if err != nil || json.Unmarshal(data, &cache) != nil {
		return cache, false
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
