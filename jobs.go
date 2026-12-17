package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// The scheduled jobs, shared by the CLI, scheduler and page:
//
//	daily    new and changed tracks' audio checked, then the backup
//	weekly   old snapshots pruned: 7 daily, 8 weekly, 24 monthly
//	monthly  every track's audio checked again, and 5% of the backup read back

var jobTitles = map[string]string{
	"daily":   "Backing up",
	"weekly":  "Pruning old snapshots",
	"monthly": "Checking everything",
}

func cmdJob(c *Config, job string) int {
	l, err := lock(c, true)
	if err != nil {
		fmt.Fprintln(os.Stderr, "music-backup:", err)
		return 1
	}
	defer l.Release()
	ctx, stop := signalContext()
	defer stop()
	p := newProgress(c, job, jobTitles[job])
	ctx, cancel := p.cancellable(ctx)
	defer cancel()
	return c.runJob(ctx, job, p)
}

func (c *Config) runJob(ctx context.Context, job string, p *Progress) int {
	var err error
	e := Entry{Job: job}
	switch job {
	case "daily":
		err = c.daily(ctx, p, &e)
	case "weekly":
		err = c.weekly(ctx, p)
	case "monthly":
		err = c.monthly(ctx, p, &e)
	}
	switch {
	case errors.Is(err, errSkipped):
		e.Result = "skipped"
	case ctx.Err() != nil:
		e.Result, err = "stopped", nil
	case err != nil:
		e.Result, e.Error = "failed", err.Error()
	default:
		e.Result = "ok"
	}
	e.Steps = p.r.Steps
	record(c, e)
	if ctx.Err() == nil {
		p.Step("Listing the snapshots")
		c.refreshSnapshots(ctx)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "music-backup:", err)
	}
	if e.Result == "ok" || e.Result == "stopped" {
		return 0
	}
	return 1
}

var errSkipped = errors.New("skipped")

// libraryPresent: an unmounted NAS is an empty folder, and a snapshot of it
// would look like a library emptied.
func (c *Config) libraryPresent() bool {
	entries, err := os.ReadDir(c.Music)
	if err == nil && len(entries) > 0 {
		return true
	}
	c.notify("Music backup did not run", c.Music+" is empty or missing: is it mounted?", "high")
	return false
}

func (c *Config) daily(ctx context.Context, p *Progress, e *Entry) error {
	if err := c.checkMount(); err != nil {
		c.notify("Music: mount check failed", err.Error(), "high")
		return err
	}
	if !c.libraryPresent() {
		return errSkipped
	}
	p.Step("Checking the audio of new and changed tracks")
	tag := "ok"
	sums, flags, report, err := checkAudio(ctx, c.Checksums, c.Music, checkOptions{Workers: c.Policy.Workers, MaxMissing: &c.Policy.MaxMissing, Progress: func(done, total int) {
		p.Update(fmt.Sprintf("%s of %s tracks", thousands(int64(done)), thousands(int64(total))), done*100/max(total, 1))
	}})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		os.WriteFile(c.state("checksums.log"), []byte(err.Error()+"\n"), 0o644)
		c.notify("Music: backup stopped", err.Error(), "high")
		return err
	} else {
		os.WriteFile(c.state("checksums.log"), []byte(report), 0o644)
		e.Checksums, e.Flagged = &sums, capFlags(flags)
		setFlagged(c, flags)
		if len(flags) > 0 {
			tag = "audio-changed"
			c.notify("Music: audio changed", c.flagMessage(sums, flags), "high")
		}
	}

	if err := c.checkMount(); err != nil {
		c.notify("Music: mount check failed", err.Error(), "high")
		return err
	}
	p.Step("Uploading the changes to the repository")
	b, err := c.backup(ctx, p, tag, []string{c.Music, filepath.Dir(c.Checksums)})
	e.Backup = b
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		c.notify("Music backup failed", err.Error(), "high")
		return err
	}
	if err := c.stamp(); err != nil {
		c.notify("Music backup ran, but", "its time could not be left on "+c.StampHost+": "+err.Error(), "low")
	}
	return nil
}

func (c *Config) flagMessage(sums Sums, flags []Flag) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d track(s) with changed audio, %d unreadable. The page says what to do.", sums.Changed, sums.Unreadable)
	for i, f := range flags {
		if i == 5 {
			fmt.Fprintf(&b, "\n… and %d more", len(flags)-5)
			break
		}
		b.WriteString("\n" + strings.TrimPrefix(f.Path, c.Music+"/"))
	}
	return b.String()
}

func capFlags(flags []Flag) []Flag {
	if len(flags) > 200 {
		return flags[:200]
	}
	return flags
}

func (c *Config) weekly(ctx context.Context, p *Progress) error {
	p.Step("Deleting snapshots no longer kept")
	// Grouped by what is backed up, not by which machine did: one history.
	_, err := c.restic(ctx, "prune.log", []string{"forget", "--group-by", "paths",
		"--host", "music-library", "--tag", c.instanceTag(), "--path", c.Music, "--path", filepath.Dir(c.Checksums),
		"--keep-daily", strconv.Itoa(c.Policy.Daily), "--keep-weekly", strconv.Itoa(c.Policy.Weekly), "--keep-monthly", strconv.Itoa(c.Policy.Monthly), "--prune"}, nil)
	if err != nil && ctx.Err() == nil {
		c.notify("Music backup: pruning failed", err.Error(), "high")
	}
	return err
}

func (c *Config) monthly(ctx context.Context, p *Progress, e *Entry) error {
	if err := c.checkMount(); err != nil {
		c.notify("Music: mount check failed", err.Error(), "high")
		return err
	}
	if !c.libraryPresent() {
		return errSkipped
	}
	var failed []string
	p.Step("Checking the audio of every track")
	sums, flags, report, err := checkAudio(ctx, c.Checksums, c.Music, checkOptions{Verify: true, Workers: c.Policy.Workers, MaxMissing: &c.Policy.MaxMissing, Progress: func(done, total int) {
		p.Update(fmt.Sprintf("%s of %s tracks", thousands(int64(done)), thousands(int64(total))), done*100/max(total, 1))
	}})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		failed = append(failed, "checksums: "+err.Error())
	} else {
		os.WriteFile(c.state("verify.log"), []byte(report), 0o644)
		e.Checksums, e.Flagged = &sums, capFlags(flags)
		setFlagged(c, flags)
		if len(flags) > 0 {
			c.notify("Music: monthly check found changes", c.flagMessage(sums, flags), "high")
			failed = append(failed, fmt.Sprintf("%d track(s) flagged", len(flags)))
		}
	}
	percent := strconv.Itoa(c.Policy.CheckPercent) + "%"
	p.Step("Reading " + percent + " of the repository")
	if _, err := c.restic(ctx, "check.log", []string{"check", "--read-data-subset=" + percent}, nil); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		c.notify("Music backup: check failed", err.Error(), "high")
		failed = append(failed, err.Error())
	}
	if len(failed) > 0 {
		return errors.New(strings.Join(failed, "\n"))
	}
	return nil
}

// stamp leaves the time of a good run on another machine, which says when
// none has come ("music-backup watch").
func (c *Config) stamp() error {
	if c.StampHost == "" {
		return nil
	}
	host, _ := os.Hostname()
	dir := filepath.Dir(c.StampFile)
	script := fmt.Sprintf("mkdir -p %s && echo %d %s > %s", shellQuote(dir), time.Now().Unix(), shellQuote(host), shellQuote(c.StampFile))
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ssh", "-o", "BatchMode=yes", c.StampHost, script).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s", lastLines(string(out), 2, err.Error()))
	}
	return nil
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// notify sends to ntfy; when it cannot be reached, says so in the journal.
func (c *Config) notify(title, message, priority string) {
	if c.Instance != "default" {
		title = "[" + c.Instance + "] " + title
	}
	if c.Ntfy == "" {
		fmt.Fprintf(os.Stderr, "music-backup: %s: %s\n", title, message)
		return
	}
	req, err := http.NewRequest("POST", c.Ntfy, strings.NewReader(message))
	if err == nil {
		req.Header.Set("Title", title)
		req.Header.Set("Priority", priority)
		req.Header.Set("Tags", "floppy_disk")
		req.Header.Set("Click", c.PageURL)
		if c.NtfyToken != "" {
			req.Header.Set("Authorization", "Bearer "+c.NtfyToken)
		}
		client := &http.Client{Timeout: 20 * time.Second}
		for try := 0; try < 3; try++ {
			var resp *http.Response
			if resp, err = client.Do(req.Clone(context.Background())); err == nil {
				resp.Body.Close()
				if resp.StatusCode < 300 {
					return
				}
				err = fmt.Errorf("ntfy: %s", resp.Status)
			}
			req.Body, _ = req.GetBody()
			time.Sleep(5 * time.Second)
		}
	}
	fmt.Fprintf(os.Stderr, "music-backup: ntfy not reached (%v): %s: %s\n", err, title, message)
}

// cmdWatch runs on the machine the stamp is left on: it says on ntfy when
// the last good backup is more than two days old.
func cmdWatch(c *Config) int {
	path := c.StampFile
	if !filepath.IsAbs(path) {
		path = filepath.Join(home(), path)
	}
	data, _ := os.ReadFile(path)
	fields := strings.Fields(string(data))
	var last int64
	machine := "the backup machine"
	if len(fields) > 0 {
		last, _ = strconv.ParseInt(fields[0], 10, 64)
	}
	if len(fields) > 1 {
		machine = fields[1]
		if os.Getenv("PAGE_URL") == "" {
			c.PageURL = "http://" + machine + ":" + c.Listen[strings.LastIndex(c.Listen, ":")+1:] + "/"
		}
	}
	age := time.Since(time.Unix(last, 0))
	if last > 0 && age <= 48*time.Hour {
		return 0
	}
	message := "No good music backup has ever been recorded here."
	if last > 0 {
		message = fmt.Sprintf("The last good music backup was %d days ago (%s).", int(age.Hours()/24), time.Unix(last, 0).Format("2006-01-02 15:04"))
	}
	c.notify("Music backup missing", message+" Is "+machine+" on? Its page says why.", "high")
	return 0
}
