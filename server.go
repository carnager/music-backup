package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed web/index.html web/*.css web/*.js
var assets embed.FS

type server struct {
	c        *Config
	ctx      context.Context
	workers  sync.WaitGroup
	schedule []*schedule
	versions map[string]string

	nextMu   sync.Mutex
	next     map[string]*int64
	nextTime time.Time
}

func (c *Config) allowedPrefixes() ([]netip.Prefix, error) {
	if c.AllowedNetworks == "" {
		return nil, nil
	}
	var prefixes []netip.Prefix
	for entry := range strings.SplitSeq(c.AllowedNetworks, ",") {
		p, err := netip.ParsePrefix(strings.TrimSpace(entry))
		if err != nil || p.Addr().Is4In6() {
			return nil, fmt.Errorf("invalid ALLOWED_NETWORKS entry %q, expected IPv4 or IPv6 CIDR", entry)
		}
		prefixes = append(prefixes, p.Masked())
	}
	return prefixes, nil
}

func restrictNetworks(prefixes []netip.Prefix, next http.Handler) http.Handler {
	if len(prefixes) == 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Only trust the TCP peer, never client-supplied forwarding headers.
		if peer, err := netip.ParseAddrPort(r.RemoteAddr); err == nil {
			ip := peer.Addr().Unmap().WithZone("")
			for _, prefix := range prefixes {
				if prefix.Contains(ip) {
					next.ServeHTTP(w, r)
					return
				}
			}
		}
		http.Error(w, "Forbidden", http.StatusForbidden)
	})
}

func cmdServe(c *Config) int {
	prefixes, err := c.allowedPrefixes()
	if err != nil {
		fmt.Fprintln(os.Stderr, "music-backup:", err)
		return 1
	}
	ctx, stop := signalContext()
	defer stop()
	listener, err := net.Listen("tcp", c.Listen)
	if err != nil {
		fmt.Fprintln(os.Stderr, "music-backup:", err)
		return 1
	}
	defer listener.Close()
	s := &server{c: c, ctx: ctx}
	if err := s.initSchedule(time.Now()); err != nil {
		fmt.Fprintln(os.Stderr, "music-backup:", err)
		return 1
	}
	s.versions = toolVersions(ctx)
	mux := http.NewServeMux()
	for route, file := range map[string]string{"/{$}": "index.html", "/app.css": "app.css", "/app.js": "app.js"} {
		mux.HandleFunc("GET "+route, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			http.ServeFileFS(w, r, assets, "web/"+file)
		})
	}
	mux.HandleFunc("POST /api/browse", s.action(s.snapshotContents))
	mux.HandleFunc("POST /api/doctor", s.action(s.diagnose))
	mux.HandleFunc("GET /api/status", s.status)
	mux.HandleFunc("GET /api/browse", s.browse)
	mux.HandleFunc("POST /api/jobs/{job}", s.action(s.startJob))
	mux.HandleFunc("POST /api/stop", s.action(s.stop))
	mux.HandleFunc("POST /api/restore", s.action(s.restore))
	mux.HandleFunc("POST /api/accept", s.action(s.accept))
	mux.HandleFunc("POST /api/snapshots/{id}/clean", s.action(s.markClean))
	mux.HandleFunc("POST /api/unlock", s.action(s.unlock))
	mux.HandleFunc("POST /api/refresh", s.action(s.refresh))

	srv := &http.Server{Handler: restrictNetworks(prefixes, mux), ReadHeaderTimeout: 10 * time.Second}
	go func() { <-ctx.Done(); listener.Close() }()
	s.workers.Go(s.maintain)
	fmt.Fprintf(os.Stderr, "music-backup: page on %s\n", listener.Addr())
	err = srv.Serve(listener)
	stopping := ctx.Err() != nil
	stop()
	srv.Shutdown(context.Background())
	s.workers.Wait()
	if !stopping {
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
		"generated":     time.Now().Unix(),
		"machine":       host,
		"instance":      c.Instance,
		"policy":        c.Policy,
		"requiredMount": c.RequiredMount,
		"library":       c.Music,
		"repository":    c.repositoryLabel(),
		"settings": map[string]any{
			"versions":       s.versions,
			"listen":         c.Listen,
			"passwordSource": c.passwordSource(),
			"stateDir":       c.StateDir,
			"times":          c.Times,
			"rules":          c.Rules,
			"zone":           time.Now().Format("MST (UTC-07:00)"),
			"notifications":  c.Ntfy != "",
			"watcher":        c.StampHost != "",
		},
		"checksums":  c.Checksums,
		"restoreDir": c.RestoreDir,
		"history":    hist,
		"flagged":    flags,
		"snapshots":  snaps,
		"snapshotsListed": map[string]any{
			"time":  cache.Time,
			"error": cache.Error,
		},
		"schedule": c.Schedule,
		"next":     s.nextRuns(),
		"running":  running(c),
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(out)
}

// External timers are optional. Only query them for display.
func (s *server) nextRuns() map[string]*int64 {
	s.nextMu.Lock()
	defer s.nextMu.Unlock()
	if s.c.Schedule == "builtin" {
		next := map[string]*int64{}
		for _, plan := range s.schedule {
			t := plan.next.Unix()
			next[plan.job] = &t
		}
		return next
	}
	if time.Since(s.nextTime) < time.Minute && s.next != nil {
		return s.next
	}
	ctx, cancel := context.WithTimeout(s.ctx, 2*time.Second)
	defer cancel()
	next := map[string]*int64{}
	for _, job := range []string{"daily", "weekly", "monthly"} {
		out, err := exec.CommandContext(ctx, "systemctl", "--user", "show", "music-backup-"+job+".timer",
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
func (c *Config) inLibrary(path string) (string, error) {
	if path == "" {
		return "", httpError{400, "no file or folder given"}
	}
	path = filepath.Clean(path)
	lib := filepath.Clean(c.Music)
	if path != lib && !strings.HasPrefix(path, lib+"/") {
		return "", httpError{400, path + " is not in the library (" + lib + ")"}
	}
	return path, nil
}

func (s *server) browse(w http.ResponseWriter, r *http.Request) {
	path, err := s.c.inLibrary(r.URL.Query().Get("path"))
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

func (s *server) startJob(r *http.Request) (any, error) {
	job := r.PathValue("job")
	if jobTitles[job] == "" {
		return nil, httpError{404, "no such job"}
	}
	return nil, s.launchJob(job)
}

func (s *server) launchJob(job string) error {
	return s.launch(job, jobTitles[job], func(ctx context.Context, p *Progress) { s.c.runJob(ctx, job, p) })
}

func (s *server) stop(r *http.Request) (any, error) {
	_, err := s.c.requestStop()
	if err != nil {
		return nil, httpError{409, err.Error()}
	}
	return nil, nil
}

// run does an action here, in the background, holding the lock.
func (s *server) run(job, title string, fn func(ctx context.Context, p *Progress) (string, error)) error {
	return s.launch(job, title, func(ctx context.Context, p *Progress) {
		detail, err := fn(ctx, p)
		recordAction(s.c, ctx, p, detail, err)
	})
}

func (s *server) launch(job, title string, fn func(context.Context, *Progress)) error {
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
	p := newProgress(s.c, job, title)
	ctx, cancel := p.cancellable(s.ctx)
	s.workers.Go(func() {
		defer l.Release()
		defer cancel()
		fn(ctx, p)
	})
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
	path, err := s.c.inLibrary(req.Path)
	if err != nil {
		return nil, err
	}
	snap, err := s.knownSnapshot(req.Snapshot)
	if err != nil {
		return nil, err
	}
	if req.Into != "library" && req.Into != "folder" {
		return nil, httpError{400, "into must be library or folder"}
	}
	title := "Restoring " + filepath.Base(path)
	return nil, s.run("restore", title, func(ctx context.Context, p *Progress) (string, error) {
		return s.c.restorePath(ctx, p, snap, path, req.Into == "library")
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
	if err := s.c.checkMount(); err != nil {
		return nil, err
	}
	var req struct {
		Path string `json:"path"`
	}
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	path, err := s.c.inLibrary(req.Path)
	if err != nil {
		return nil, err
	}
	folder := path
	if info, err := os.Stat(path); err == nil && !info.IsDir() {
		folder = filepath.Dir(path)
	}
	return nil, s.run("accept", "Taking in new audio", func(ctx context.Context, p *Progress) (string, error) {
		p.Step("Hashing the new audio of " + filepath.Base(folder))
		sums, flags, _, err := checkAudio(ctx, s.c.Checksums, folder, checkOptions{Workers: s.c.Policy.Workers, MaxMissing: &s.c.Policy.MaxMissing, Accept: true, Progress: func(done, total int) {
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
		if _, err := s.c.restic(ctx, "", []string{"tag", "--add", "ok", "--remove", "audio-changed", "--remove", "unchecked", snap.ID}, nil); err != nil {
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
