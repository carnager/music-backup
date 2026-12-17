package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

// The audio checksums: each file's audio packets hashed with ffmpeg, leaving
// out tags, covers and container headers. A retag keeps the hash; a changed
// byte of audio does not. The list is a JSON line per file.

var audioExtensions = map[string]bool{
	".flac": true, ".mp3": true, ".ogg": true, ".oga": true, ".opus": true, ".m4a": true,
	".mp4": true, ".aac": true, ".wv": true, ".wav": true, ".aiff": true, ".aif": true,
	".aifc": true, ".ape": true, ".mpc": true, ".tta": true, ".spx": true, ".mka": true,
	".wma": true, ".dsf": true, ".dff": true,
}

type listEntry struct {
	Path  string `json:"path"`
	Size  int64  `json:"size"`
	Mtime int64  `json:"mtime"`
	Audio string `json:"audio"`
}

// Sums is what a checksum run found, as the history keeps it.
type Sums struct {
	Files      int `json:"files"`
	Hashed     int `json:"hashed"`
	New        int `json:"new"`
	Retagged   int `json:"retagged"`
	Gone       int `json:"gone"`
	Changed    int `json:"changed"`
	Unreadable int `json:"unreadable"`
}

// Flag is a file that needs a person: its audio changed, or it cannot be read.
type Flag struct {
	Kind string `json:"kind"` // "changed" or "unreadable"
	Path string `json:"path"`
	Why  string `json:"why,omitempty"`
}

type checkOptions struct {
	Verify     bool     // hash every file, not only new and changed ones
	Accept     bool     // take changed audio into the list
	Force      []string // hash these as well
	Workers    int
	MaxMissing *int // percent of previously tracked paths allowed to disappear
	// Progress is told how many of how many files are hashed.
	Progress func(done, total int)
}

func loadList(path string) (map[string]listEntry, error) {
	kept := map[string]listEntry{}
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return kept, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	scan := bufio.NewScanner(f)
	scan.Buffer(make([]byte, 1<<20), 1<<24)
	for scan.Scan() {
		line := bytes.TrimSpace(scan.Bytes())
		if len(line) == 0 {
			continue
		}
		var e listEntry
		if err := json.Unmarshal(line, &e); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		kept[e.Path] = e
	}
	return kept, scan.Err()
}

func saveList(path string, kept map[string]listEntry) error {
	paths := make([]string, 0, len(kept))
	for p := range kept {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	os.MkdirAll(filepath.Dir(path), 0o755)
	partial := path + ".partial"
	f, err := os.Create(partial)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	for _, p := range paths {
		if err := enc.Encode(kept[p]); err != nil {
			f.Close()
			return err
		}
	}
	if err := w.Flush(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(partial, path)
}

type fileStat struct{ size, mtime int64 }

// audioFiles walks a folder for audio files, skipping hidden ones.
func audioFiles(folder string) (map[string]fileStat, error) {
	found := map[string]fileStat{}
	err := filepath.WalkDir(folder, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if path != folder && strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(name, ".") || !audioExtensions[strings.ToLower(filepath.Ext(name))] {
			return nil
		}
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		found[path] = fileStat{info.Size(), info.ModTime().Unix()}
		return nil
	})
	return found, err
}

// audioHash is the SHA-256 of a file's first audio stream's packets.
func audioHash(ctx context.Context, path string) (string, error) {
	cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-v", "error", "-i", path,
		"-map", "0:a:0", "-c", "copy", "-f", "hash", "-hash", "sha256", "-")
	// Stopped, ffmpeg goes with anything it started.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	text := strings.TrimSpace(out.String())
	if err != nil || !strings.HasPrefix(text, "SHA256=") {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		lines := strings.Split(strings.TrimSpace(errOut.String()), "\n")
		if last := strings.TrimSpace(lines[len(lines)-1]); last != "" {
			return "", fmt.Errorf("%s", last)
		}
		if err != nil {
			return "", fmt.Errorf("ffmpeg: %v", err)
		}
		return "", fmt.Errorf("ffmpeg failed")
	}
	return strings.TrimPrefix(text, "SHA256="), nil
}

// checkAudio hashes a folder's audio against the list and saves the list.
// It returns the counts, the flagged files and a report as text.
func checkAudio(ctx context.Context, listPath, folder string, opt checkOptions) (Sums, []Flag, string, error) {
	var sums Sums
	kept, err := loadList(listPath)
	if err != nil {
		return sums, nil, "", err
	}
	if folder, err = filepath.Abs(folder); err != nil {
		return sums, nil, "", err
	}
	found, err := audioFiles(folder)
	if err != nil {
		return sums, nil, "", err
	}
	if err := ctx.Err(); err != nil {
		return sums, nil, "", err
	}
	forced := map[string]bool{}
	for _, p := range opt.Force {
		forced[p] = true
	}
	previous := 0
	var removed, todo []string
	for p := range kept {
		if strings.HasPrefix(p, folder+"/") {
			previous++
			if _, ok := found[p]; !ok {
				removed = append(removed, p)
			}
		}
	}
	if opt.MaxMissing != nil && len(removed)*100 > previous*(*opt.MaxMissing) {
		return sums, nil, "", fmt.Errorf("%d of %d tracked audio paths are missing (MAX_MISSING_PERCENT=%d). Check the mount and library. For intentional removals run music-backup now --allow-deletions", len(removed), previous, *opt.MaxMissing)
	}
	for p, st := range found {
		e, ok := kept[p]
		if opt.Verify || !ok || forced[p] || e.Size != st.size || e.Mtime != st.mtime {
			todo = append(todo, p)
		}
	}
	sort.Strings(todo)

	type result struct {
		path, digest string
		err          error
	}
	workers := max(1, opt.Workers)
	jobs := make(chan string)
	results := make(chan result)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for p := range jobs {
				d, err := audioHash(ctx, p)
				results <- result{p, d, err}
			}
		}()
	}
	go func() {
		defer close(jobs)
		for _, p := range todo {
			select {
			case jobs <- p:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() { wg.Wait(); close(results) }()

	var changed []string
	var flags []Flag
	dirty := false
	done := 0
	for r := range results {
		if ctx.Err() != nil {
			continue
		}
		done++
		if opt.Progress != nil {
			opt.Progress(done, len(todo))
		}
		st := found[r.path]
		if r.err != nil {
			flags = append(flags, Flag{Kind: "unreadable", Path: r.path, Why: r.err.Error()})
			continue
		}
		entry := listEntry{Path: r.path, Size: st.size, Mtime: st.mtime, Audio: r.digest}
		before, ok := kept[r.path]
		if !ok || before != entry && (before.Audio == r.digest || opt.Accept) {
			dirty = true
		}
		switch {
		case !ok:
			sums.New++
			kept[r.path] = entry
		case before.Audio == r.digest:
			if before.Size != st.size || before.Mtime != st.mtime {
				sums.Retagged++
			}
			kept[r.path] = entry
		default:
			changed = append(changed, r.path)
			if opt.Accept {
				kept[r.path] = entry
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return sums, nil, "", err
	}
	for _, p := range removed {
		delete(kept, p)
	}
	// Written only when something in it changed: unchanged, the backup has
	// nothing new to store for it.
	// Create even an empty first list so its backup path exists.
	if _, err := os.Stat(listPath); dirty || len(removed) > 0 || os.IsNotExist(err) {
		if err := saveList(listPath, kept); err != nil {
			return sums, nil, "", err
		}
	}
	sort.Strings(changed)
	sort.Slice(flags, func(i, j int) bool { return flags[i].Path < flags[j].Path })
	sums.Files, sums.Hashed, sums.Gone = len(found), len(todo), len(removed)
	sums.Changed, sums.Unreadable = len(changed), len(flags)

	var report strings.Builder
	fmt.Fprintf(&report, "%d files, %d hashed: %d new, %d retagged (audio the same), %d gone, %d with changed audio, %d unreadable\n",
		sums.Files, sums.Hashed, sums.New, sums.Retagged, sums.Gone, sums.Changed, sums.Unreadable)
	var all []Flag
	for _, p := range changed {
		suffix := ""
		if opt.Accept {
			suffix = "  (accepted)"
		}
		fmt.Fprintf(&report, "AUDIO CHANGED  %s%s\n", p, suffix)
		if !opt.Accept {
			all = append(all, Flag{Kind: "changed", Path: p})
		}
	}
	for _, f := range flags {
		fmt.Fprintf(&report, "UNREADABLE     %s: %s\n", f.Path, f.Why)
	}
	all = append(all, flags...)
	return sums, all, report.String(), nil
}

// cmdChecksums is "music-backup checksums update|verify LIST FOLDER".
func cmdChecksums(args []string) int {
	usage := "usage: music-backup checksums update|verify [-j N] [--accept] LIST FOLDER"
	opt := checkOptions{Workers: 2}
	var rest []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--accept":
			opt.Accept = true
		case a == "-j" && i+1 < len(args):
			fmt.Sscan(args[i+1], &opt.Workers)
			i++
		default:
			rest = append(rest, a)
		}
	}
	if len(rest) != 3 || (rest[0] != "update" && rest[0] != "verify") {
		fmt.Fprintln(os.Stderr, usage)
		return 2
	}
	opt.Verify = rest[0] == "verify"
	ctx, stop := signalContext()
	defer stop()
	sums, flags, report, err := checkAudio(ctx, rest[1], rest[2], opt)
	if err != nil {
		fmt.Fprintln(os.Stderr, "music-backup:", err)
		return 1
	}
	fmt.Print(report)
	if sums.Changed > 0 && !opt.Accept {
		fmt.Println("Changed audio stays reported until taken in with --accept (after a deliberate re-rip), or restored from a backup.")
	}
	if len(flags) > 0 {
		return 1
	}
	return 0
}
