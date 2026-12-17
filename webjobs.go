package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// These requests return their results directly. Like background jobs, they
// share the lock and can be stopped from another tab or the CLI.
func (s *server) inspect(r *http.Request, job, title string, fn func(context.Context) (any, error)) (any, error) {
	l, err := lock(s.c, false)
	if errors.Is(err, errBusy) {
		return nil, httpError{409, "Another job is running. Try again when it finishes."}
	}
	if err != nil {
		return nil, err
	}
	defer l.Release()
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	p := newProgress(s.c, job, title)
	ctx, done := p.cancellable(ctx)
	defer done()
	return fn(ctx)
}

func (s *server) diagnose(r *http.Request) (any, error) {
	return s.inspect(r, "doctor", "Checking configuration", func(ctx context.Context) (any, error) {
		checks, _ := s.c.doctor(ctx)
		// File errors can contain private credential paths.
		for i, d := range checks {
			if strings.HasPrefix(d.Name, "RESTIC_") && d.Level == "FAIL" {
				checks[i].Detail = "Cannot read the configured file"
			}
		}
		return checks, nil
	})
}

type snapshotItem struct {
	Path string `json:"path"`
	Type string `json:"type"`
	Size int64  `json:"size"`
}

type snapshotListing struct {
	Entries   []snapshotItem `json:"entries"`
	Truncated bool           `json:"truncated"`
}

func (s *server) snapshotContents(r *http.Request) (any, error) {
	var req struct{ Snapshot, Path, Query string }
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	dir, err := s.c.inLibrary(req.Path)
	if err != nil {
		return nil, err
	}
	snap, err := s.knownSnapshot(req.Snapshot)
	if err != nil {
		return nil, err
	}
	query := strings.ToLower(strings.TrimSpace(req.Query))
	return s.inspect(r, "browse", "Reading snapshot", func(ctx context.Context) (any, error) {
		args := []string{"ls", "--json"}
		if query != "" {
			args = append(args, "--recursive")
		}
		args = append(args, snap.ID, dir)
		out := snapshotListing{Entries: []snapshotItem{}}
		var parseErr error
		_, err := s.c.restic(ctx, "", args, func(line []byte) {
			if parseErr != nil || out.Truncated {
				return
			}
			var item snapshotItem
			if parseErr = json.Unmarshal(line, &item); parseErr != nil {
				return
			}
			// Restic also emits the snapshot header and the directory itself.
			if item.Type != "dir" && item.Type != "file" {
				return
			}
			rel, err := filepath.Rel(dir, item.Path)
			if err != nil || rel == "." || !filepath.IsLocal(rel) {
				return
			}
			if query == "" && filepath.Dir(item.Path) != dir {
				return
			}
			if query != "" {
				if !strings.Contains(strings.ToLower(filepath.Base(rel)), query) {
					return
				}
				if len(out.Entries) >= 500 {
					out.Truncated = true
					return
				}
			}
			out.Entries = append(out.Entries, item)
		})
		if err != nil {
			return nil, err
		}
		if parseErr != nil {
			return nil, parseErr
		}
		sort.Slice(out.Entries, func(i, j int) bool {
			a, b := out.Entries[i], out.Entries[j]
			if a.Type != b.Type {
				return a.Type == "dir"
			}
			return strings.ToLower(a.Path) < strings.ToLower(b.Path)
		})
		return out, nil
	})
}
