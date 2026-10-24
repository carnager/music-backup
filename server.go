package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed web/index.html
var page []byte

type server struct {
	c *Config

	mu     sync.Mutex
	cancel context.CancelFunc // of the action run here, if any

	nextMu   sync.Mutex
	next     map[string]*int64
	nextTime time.Time
}

func cmdServe(c *Config) int {
	s := &server{c: c}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(page)
	})
	mux.HandleFunc("GET /api/status", s.status)
	mux.HandleFunc("GET /api/browse", s.browse)
	mux.HandleFunc("POST /api/jobs/{job}", s.action(s.startJob))
	mux.HandleFunc("POST /api/stop", s.action(s.stop))
	mux.HandleFunc("POST /api/restore", s.action(s.restore))
	mux.HandleFunc("POST /api/accept", s.action(s.accept))
	mux.HandleFunc("POST /api/snapshots/{id}/clean", s.action(s.markClean))
	mux.HandleFunc("POST /api/unlock", s.action(s.unlock))
	mux.HandleFunc("POST /api/refresh", s.action(s.refresh))

	// The snapshots, listed now and then: each listing asks the repository.
	go func() {
		for {
			if cache, ok := c.snapshots(); !ok || time.Since(time.Unix(cache.Time, 0)) > 6*time.Hour {
				if running(c) == nil {
					ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
					c.refreshSnapshots(ctx)
					cancel()
				}
			}
			time.Sleep(10 * time.Minute)
		}
	}()

	fmt.Fprintf(os.Stderr, "music-backup: page on %s\n", c.Listen)
	if err := http.ListenAndServe(c.Listen, mux); err != nil {
		fmt.Fprintln(os.Stderr, "music-backup:", err)
		return 1
	}
	return 0
}

type httpError struct {
	code int
	msg  string
}

func (e httpError) Error() string { return e.msg }

// action wraps what changes something: asked for by the page only, in JSON,
// which a form on another site cannot send without asking first.
func (s *server) action(fn func(r *http.Request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			w.WriteHeader(http.StatusUnsupportedMediaType)
			json.NewEncoder(w).Encode(map[string]string{"error": "JSON only"})
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			if u, err := url.Parse(origin); err != nil || u.Host != r.Host {
				w.WriteHeader(http.StatusForbidden)
				json.NewEncoder(w).Encode(map[string]string{"error": "from another site"})
				return
			}
		}
		out, err := fn(r)
		if err != nil {
			code := http.StatusInternalServerError
			var he httpError
			if errors.As(err, &he) {
				code = he.code
			}
			w.WriteHeader(code)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		if out == nil {
			out = map[string]bool{"ok": true}
		}
		json.NewEncoder(w).Encode(out)
	}
}

func (s *server) status(w http.ResponseWriter, r *http.Request) {
	c := s.c
	host, _ := os.Hostname()
	cache, _ := c.snapshots()
	snaps := cache.Snapshots
	if snaps == nil {
		snaps = []Snapshot{}
	}
	hist := history(c)
	if len(hist) > 150 {
		hist = hist[len(hist)-150:]
	}
	if hist == nil {
		hist = []json.RawMessage{}
	}
	flags := flagged(c)
	if flags == nil {
		flags = []Flag{}
	}
	out := map[string]any{
		"generated":  time.Now().Unix(),
		"machine":    host,
		"library":    c.Music,
		"repository": c.Repository,
		"checksums":  c.Checksums,
		"restoreDir": c.RestoreDir,
		"history":    hist,
		"flagged":    flags,
		"snapshots":  snaps,
		"snapshotsListed": map[string]any{
			"time":  cache.Time,
			"error": cache.Error,
		},
		"next":    s.nextRuns(),
		"running": running(c),
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(out)
}

// nextRuns asks systemd when the timers fire next.
func (s *server) nextRuns() map[string]*int64 {
	s.nextMu.Lock()
	defer s.nextMu.Unlock()
	if time.Since(s.nextTime) < time.Minute && s.next != nil {
		return s.next
	}
	next := map[string]*int64{}
	for _, job := range []string{"daily", "weekly", "monthly"} {
		out, err := exec.Command("systemctl", "--user", "show", "music-backup-"+job+".timer",
			"-p", "NextElapseUSecRealtime", "-p", "ActiveState", "--timestamp=unix").Output()
		next[job] = nil
		if err != nil {
			continue
		}
		values := map[string]string{}
		for _, line := range strings.Split(string(out), "\n") {
			if k, v, ok := strings.Cut(line, "="); ok {
				values[k] = v
			}
		}
		if values["ActiveState"] != "active" {
			continue
		}
		if t, err := strconv.ParseInt(strings.TrimPrefix(values["NextElapseUSecRealtime"], "@"), 10, 64); err == nil {
			next[job] = &t
		}
	}
	s.next, s.nextTime = next, time.Now()
	return next
}

// inLibrary cleans a path and makes sure it is the library or in it.
func (s *server) inLibrary(path string) (string, error) {
	if path == "" {
		return "", httpError{400, "no file or folder given"}
	}
	path = filepath.Clean(path)
	lib := filepath.Clean(s.c.Music)
	if path != lib && !strings.HasPrefix(path, lib+"/") {
		return "", httpError{400, path + " is not in the library (" + lib + ")"}
	}
	return path, nil
}

func (s *server) browse(w http.ResponseWriter, r *http.Request) {
	path, err := s.inLibrary(r.URL.Query().Get("path"))
	if err != nil {
		path = filepath.Clean(s.c.Music)
	}
	type item struct {
		Name string `json:"name"`
		Dir  bool   `json:"dir"`
	}
	out := struct {
		Path    string `json:"path"`
		Exists  bool   `json:"exists"`
		IsDir   bool   `json:"isDir"`
		Entries []item `json:"entries"`
	}{Path: path, Entries: []item{}}
	if info, err := os.Stat(path); err == nil {
		out.Exists, out.IsDir = true, info.IsDir()
	}
	dir := path
	if out.Exists && !out.IsDir {
		dir = filepath.Dir(path)
	}
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".") {
				continue
			}
			isDir := e.IsDir()
			if e.Type()&os.ModeSymlink != 0 {
				if info, err := os.Stat(filepath.Join(dir, e.Name())); err == nil {
					isDir = info.IsDir()
				}
			}
			if !isDir && !audioExtensions[strings.ToLower(filepath.Ext(e.Name()))] {
				continue
			}
			out.Entries = append(out.Entries, item{e.Name(), isDir})
		}
	}
	sort.SliceStable(out.Entries, func(i, j int) bool {
		a, b := out.Entries[i], out.Entries[j]
		if a.Dir != b.Dir {
			return a.Dir
		}
		return strings.ToLower(a.Name) < strings.ToLower(b.Name)
	})
	if len(out.Entries) > 1000 {
		out.Entries = out.Entries[:1000]
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}

// startJob starts a job's systemd unit, as its timer would: it runs the same
// way, and goes on if the page's server is restarted.
func (s *server) startJob(r *http.Request) (any, error) {
	job := r.PathValue("job")
	if jobTitles[job] == "" {
		return nil, httpError{404, "no such job"}
	}
	if now := running(s.c); now != nil {
		return nil, httpError{409, now.Title + " is under way"}
	}
	out, err := exec.Command("systemctl", "--user", "start", "--no-block", "music-backup-"+job+".service").CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("%s", lastLines(string(out), 2, err.Error()))
	}
	// Until the job holds the lock, the page would see nothing running.
	for i := 0; i < 30 && running(s.c) == nil; i++ {
		time.Sleep(200 * time.Millisecond)
	}
	return nil, nil
}

func (s *server) stop(r *http.Request) (any, error) {
	now := running(s.c)
	if now == nil {
		return nil, httpError{409, "nothing is running"}
	}
	if now.PID == os.Getpid() {
		s.mu.Lock()
		if s.cancel != nil {
			s.cancel()
		}
		s.mu.Unlock()
		return nil, nil
	}
	if now.PID > 0 {
		if err := syscall.Kill(now.PID, syscall.SIGTERM); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

// run does an action here, in the background, holding the lock.
func (s *server) run(job, title string, fn func(ctx context.Context, p *Progress) (string, error)) error {
	l, err := lock(s.c, false)
	if errors.Is(err, errBusy) {
		if now := running(s.c); now != nil {
			return httpError{409, now.Title + " is under way"}
		}
		return httpError{409, "something else is under way"}
	}
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	s.cancel = cancel
	s.mu.Unlock()
	p := newProgress(s.c, job, title)
	go func() {
		defer l.Release()
		defer cancel()
		detail, err := fn(ctx, p)
		e := Entry{Job: job, Detail: detail, Result: "ok"}
		switch {
		case ctx.Err() != nil:
			e.Result = "stopped"
		case err != nil:
			e.Result, e.Error = "failed", err.Error()
		}
		if job != "refresh" {
			record(s.c, e)
		}
		s.mu.Lock()
		s.cancel = nil
		s.mu.Unlock()
	}()
	return nil
}

func decode(r *http.Request, v any) error {
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<16)).Decode(v); err != nil {
		return httpError{400, "bad request: " + err.Error()}
	}
	return nil
}

func (s *server) knownSnapshot(id string) (Snapshot, error) {
	cache, _ := s.c.snapshots()
	for _, snap := range cache.Snapshots {
		if snap.ID == id {
			return snap, nil
		}
	}
	return Snapshot{}, httpError{400, "no snapshot " + id}
}

func (s *server) restore(r *http.Request) (any, error) {
	var req struct {
		Path     string `json:"path"`
		Snapshot string `json:"snapshot"`
		Into     string `json:"into"` // "library" or "folder"
	}
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	path, err := s.inLibrary(req.Path)
	if err != nil {
		return nil, err
	}
	snap, err := s.knownSnapshot(req.Snapshot)
	if err != nil {
		return nil, err
	}
	target := s.c.RestoreDir
	if req.Into == "library" {
		target = "/"
	} else if req.Into != "folder" {
		return nil, httpError{400, "into must be library or folder"}
	}
	name := strings.TrimPrefix(strings.TrimPrefix(path, filepath.Clean(s.c.Music)), "/")
	if name == "" {
		name = "the whole library"
	}
	title := "Restoring " + filepath.Base(path)
	return nil, s.run("restore", title, func(ctx context.Context, p *Progress) (string, error) {
		p.Step("Restoring from the snapshot of " + snapTime(snap))
		n, err := s.c.restore(ctx, p, snap.ID, path, target)
		if err != nil {
			return "", err
		}
		if n == 0 {
			return "", fmt.Errorf("the snapshot of %s has no %s", snapTime(snap), name)
		}
		if target != "/" {
			return fmt.Sprintf("%s (%s) from %s, into %s", name, resticBytes(n), snapTime(snap), filepath.Join(target, path)), nil
		}
		// Put back in place: what was flagged there is checked again.
		p.Step("Checking the restored audio")
		folder := path
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			folder = filepath.Dir(path)
		}
		var force []string
		for _, f := range flagged(s.c) {
			if f.Path == path || strings.HasPrefix(f.Path, path+"/") {
				force = append(force, f.Path)
			}
		}
		_, flags, _, err := checkAudio(ctx, s.c.Checksums, folder, checkOptions{Workers: 2, Force: force, Progress: func(done, total int) {
			p.Update(fmt.Sprintf("%d of %d tracks", done, total), done*100/max(total, 1))
		}})
		if err != nil {
			return "", fmt.Errorf("restored, but the audio could not be checked: %w", err)
		}
		replaceFlagged(s.c, folder, flags)
		detail := fmt.Sprintf("%s (%s) from %s, back into the library", name, resticBytes(n), snapTime(snap))
		if len(flags) > 0 {
			return detail, fmt.Errorf("restored, but %d track(s) are still flagged", len(flags))
		}
		return detail, nil
	})
}

func snapTime(s Snapshot) string {
	if t, err := time.Parse(time.RFC3339Nano, s.Time); err == nil {
		return t.Local().Format("Mon 2 Jan 15:04")
	}
	return s.ID
}

// accept takes in a deliberate re-rip: the folder's new audio becomes what
// is expected.
func (s *server) accept(r *http.Request) (any, error) {
	var req struct {
		Path string `json:"path"`
	}
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	path, err := s.inLibrary(req.Path)
	if err != nil {
		return nil, err
	}
	folder := path
	if info, err := os.Stat(path); err == nil && !info.IsDir() {
		folder = filepath.Dir(path)
	}
	return nil, s.run("accept", "Taking in new audio", func(ctx context.Context, p *Progress) (string, error) {
		p.Step("Hashing the new audio of " + filepath.Base(folder))
		sums, flags, _, err := checkAudio(ctx, s.c.Checksums, folder, checkOptions{Workers: 2, Accept: true, Progress: func(done, total int) {
			p.Update(fmt.Sprintf("%d of %d tracks", done, total), done*100/max(total, 1))
		}})
		if err != nil {
			return "", err
		}
		replaceFlagged(s.c, folder, flags)
		detail := fmt.Sprintf("%s: new audio of %d track(s) taken in", strings.TrimPrefix(folder, filepath.Clean(s.c.Music)+"/"), sums.Changed)
		if len(flags) > 0 {
			return detail, fmt.Errorf("%d track(s) there cannot be read", len(flags))
		}
		return detail, nil
	})
}

func (s *server) markClean(r *http.Request) (any, error) {
	snap, err := s.knownSnapshot(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	return nil, s.run("mark-clean", "Marking a snapshot clean", func(ctx context.Context, p *Progress) (string, error) {
		p.Step("Tagging the snapshot of " + snapTime(snap))
		if _, err := s.c.restic(ctx, "", []string{"tag", "--set", "ok", snap.ID}, nil); err != nil {
			return "", err
		}
		p.Step("Listing the snapshots")
		s.c.refreshSnapshots(ctx)
		return "the snapshot of " + snapTime(snap) + " marked clean", nil
	})
}

func (s *server) unlock(r *http.Request) (any, error) {
	return nil, s.run("unlock", "Clearing stale locks", func(ctx context.Context, p *Progress) (string, error) {
		p.Step("Asking restic to remove stale locks")
		out, err := s.c.restic(ctx, "", []string{"unlock"}, nil)
		return lastLines(out, 1, "stale locks removed"), err
	})
}

func (s *server) refresh(r *http.Request) (any, error) {
	return nil, s.run("refresh", "Listing the snapshots", func(ctx context.Context, p *Progress) (string, error) {
		p.Step("Asking the repository")
		return "", s.c.refreshSnapshots(ctx)
	})
}
