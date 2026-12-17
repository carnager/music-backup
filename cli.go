package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

func cmdCLI(c *Config, cmd string, args []string, out, stderr io.Writer) int {
	fs := flag.NewFlagSet("music-backup "+cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "write machine-readable JSON")
	var limit int
	var id string
	var inPlace bool
	if cmd == "history" {
		fs.IntVar(&limit, "limit", 20, "maximum entries, newest first (0 for all)")
	}
	if cmd == "restore" {
		fs.StringVar(&id, "snapshot", "", "snapshot ID or unique prefix (default newest clean snapshot)")
		fs.BoolVar(&inPlace, "in-place", false, "overwrite the selected path in the library")
		fs.Usage = func() { fmt.Fprintln(stderr, "usage: music-backup restore [options] PATH"); fs.PrintDefaults() }
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if limit < 0 || (cmd == "restore" && fs.NArg() != 1) || (cmd != "restore" && fs.NArg() != 0) {
		fs.Usage()
		return 2
	}
	ctx, stop := signalContext()
	defer stop()
	fail := func(err error) int {
		if *asJSON {
			json.NewEncoder(out).Encode(map[string]string{"error": err.Error()})
		} else {
			fmt.Fprintln(stderr, "music-backup:", err)
		}
		return 1
	}
	var result any
	var text strings.Builder
	code := 0
	switch cmd {
	case "doctor":
		checks, ok := c.doctor(ctx)
		result = checks
		for _, check := range checks {
			fmt.Fprintf(&text, "%-5s %-15s %s\n", check.Level, check.Name, check.Detail)
		}
		if !ok {
			code = 1
		}
	case "history":
		rows := history(c)
		slices.Reverse(rows)
		if limit > 0 && len(rows) > limit {
			rows = rows[:limit]
		}
		if rows == nil {
			rows = []json.RawMessage{}
		}
		result = rows
		if len(rows) == 0 {
			text.WriteString("No recorded jobs.\n")
		}
		for _, row := range rows {
			var e Entry
			if json.Unmarshal(row, &e) != nil {
				continue
			}
			fmt.Fprintf(&text, "%s  %-12s %-8s %s\n", localTime(e.Time), e.Job, e.Result, entryDetail(e))
		}
	case "status":
		now := running(c)
		var last *Entry
		rows := history(c)
		for i := len(rows) - 1; i >= 0; i-- {
			var e Entry
			if json.Unmarshal(rows[i], &e) == nil && e.Job == "daily" {
				last = &e
				break
			}
		}
		count := len(flagged(c))
		result = map[string]any{"instance": c.Instance, "library": c.Music, "running": now, "lastBackup": last, "flagged": count, "schedule": c.Schedule}
		fmt.Fprintf(&text, "%s  %s  (%s schedule)\n", c.Instance, c.Music, c.Schedule)
		if now == nil {
			text.WriteString("Idle\n")
		} else {
			fmt.Fprintf(&text, "%s  %s  %s", now.Title, now.Step, now.Detail)
			if now.Percent >= 0 {
				fmt.Fprintf(&text, " %d%%", now.Percent)
			}
			text.WriteByte('\n')
		}
		if last == nil {
			text.WriteString("No recorded backups.\n")
		} else {
			fmt.Fprintf(&text, "Last backup  %s  %s  %s\n", localTime(last.Time), last.Result, entryDetail(*last))
		}
		fmt.Fprintf(&text, "Flagged tracks  %d\n", count)
	case "stop":
		r, err := c.requestStop()
		if err != nil {
			return fail(err)
		}
		result = map[string]string{"stopping": r.Job, "id": r.ID}
		fmt.Fprintf(&text, "Stop requested for %s.\n", r.Job)
	case "snapshots", "restore":
		if err := c.require("MUSIC", "RESTIC_REPOSITORY"); err != nil {
			return fail(err)
		}
		var path string
		title := "Listing snapshots"
		if cmd == "restore" {
			path = fs.Arg(0)
			if path == "" {
				return fail(errors.New("specify a path or . for the entire library"))
			}
			if !filepath.IsAbs(path) {
				path = filepath.Join(c.Music, path)
			}
			var err error
			path, err = c.inLibrary(path)
			if err != nil {
				return fail(err)
			}
			title = "Restoring " + filepath.Base(path)
		}
		l, err := lock(c, false)
		if err != nil {
			return fail(err)
		}
		defer l.Release()
		p := newProgress(c, cmd, title)
		p.Step("Listing snapshots")
		ctx, cancel := p.cancellable(ctx)
		defer cancel()
		list, err := c.listSnapshots(ctx)
		if err != nil {
			return fail(err)
		}
		if cmd == "snapshots" {
			result = list
			if len(list) == 0 {
				text.WriteString("No matching snapshots.\n")
			}
			for _, snap := range list {
				fmt.Fprintf(&text, "%s  %s  %s  %s\n", shortID(snap.ID), snap.Time, resticBytes(snap.Bytes), strings.Join(snap.Tags, ", "))
			}
			break
		}
		snap, err := selectSnapshot(list, id)
		if err != nil {
			return fail(err)
		}
		detail, err := c.restorePath(ctx, p, snap, path, inPlace)
		e := recordAction(c, ctx, "restore", detail, err)
		if err != nil {
			return fail(err)
		}
		result = e
		fmt.Fprintln(&text, detail)
	}
	if *asJSON {
		if err := json.NewEncoder(out).Encode(result); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	} else {
		fmt.Fprint(out, text.String())
	}
	return code
}

func localTime(stamp int64) string { return time.Unix(stamp, 0).Format("2006-01-02 15:04:05") }

func entryDetail(e Entry) string {
	if e.Error != "" {
		return e.Error
	}
	if e.Backup != nil {
		return e.Backup.Snapshot + "  " + e.Backup.Added + " added"
	}
	return e.Detail
}

func selectSnapshot(list []Snapshot, id string) (Snapshot, error) {
	var match *Snapshot
	for i, snap := range list {
		if id == "" {
			if slices.Contains(snap.Tags, "ok") {
				return snap, nil
			}
		} else if strings.HasPrefix(snap.ID, id) {
			if match != nil {
				return Snapshot{}, fmt.Errorf("ambiguous snapshot prefix %q", id)
			}
			match = &list[i]
		}
	}
	if match != nil {
		return *match, nil
	}
	if id == "" {
		return Snapshot{}, errors.New("no clean snapshot available, choose one explicitly with --snapshot")
	}
	return Snapshot{}, fmt.Errorf("no matching snapshot for %q", id)
}
