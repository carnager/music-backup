package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func (c *Config) restoreTarget() (string, error) {
	target := filepath.Clean(c.RestoreDir)
	if !filepath.IsAbs(target) || target == "/" {
		return "", fmt.Errorf("RESTORE_DIR must be an absolute directory other than /")
	}
	if resolved, err := filepath.EvalSymlinks(target); err == nil && resolved == "/" {
		return "", fmt.Errorf("RESTORE_DIR resolves to /, use a separate restore directory")
	}
	return target, nil
}

func (c *Config) restorePath(ctx context.Context, p *Progress, snap Snapshot, path string, inPlace bool) (string, error) {
	target := "/"
	if inPlace {
		if err := c.checkMount(); err != nil {
			return "", err
		}
	} else {
		var err error
		target, err = c.restoreTarget()
		if err != nil {
			return "", err
		}
	}
	name := strings.TrimPrefix(strings.TrimPrefix(path, filepath.Clean(c.Music)), "/")
	if name == "" {
		name = "the whole library"
	}
	p.Step("Restoring from the snapshot of " + snapTime(snap))
	n, err := c.restore(ctx, p, snap.ID, path, target)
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
	for _, f := range flagged(c) {
		if f.Path == path || strings.HasPrefix(f.Path, path+"/") {
			force = append(force, f.Path)
		}
	}
	_, flags, _, err := checkAudio(ctx, c.Checksums, folder, checkOptions{Workers: c.Policy.Workers, MaxMissing: &c.Policy.MaxMissing, Force: force, Progress: func(done, total int) {
		p.Update(fmt.Sprintf("%d of %d tracks", done, total), done*100/max(total, 1))
	}})
	if err != nil {
		return "", fmt.Errorf("restored, but the audio could not be checked: %w", err)
	}
	replaceFlagged(c, folder, flags)
	detail := fmt.Sprintf("%s (%s) from %s, back into the library", name, resticBytes(n), snapTime(snap))
	if len(flags) > 0 {
		return detail, fmt.Errorf("restored, but %d track(s) are still flagged", len(flags))
	}
	return detail, nil
}
