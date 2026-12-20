package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type diagnostic struct {
	Level  string `json:"level"`
	Name   string `json:"name"`
	Detail string `json:"detail"`
}

func (c *Config) doctor(ctx context.Context) ([]diagnostic, bool) {
	var checks []diagnostic
	ok := true
	check := func(name, detail string, err error) {
		level := "OK"
		if err != nil {
			ok = false
			level = "FAIL"
			detail = err.Error()
		}
		checks = append(checks, diagnostic{level, name, detail})
	}
	warn := func(name, detail string) { checks = append(checks, diagnostic{"WARN", name, detail}) }
	configErr := c.require("MUSIC", "RESTIC_REPOSITORY")
	check("configuration", "settings valid", configErr)
	tools := []string{"restic", "ffmpeg"}
	if c.StampHost != "" || strings.HasPrefix(c.ResticEnv["RESTIC_REPOSITORY"], "sftp:") {
		tools = append(tools, "ssh")
	}
	for _, tool := range tools {
		path, err := exec.LookPath(tool)
		check(tool, path, err)
	}
	if c.Music != "" && c.Music != "." {
		err := c.checkMount()
		if err == nil {
			var entries []os.DirEntry
			entries, err = os.ReadDir(c.Music)
			if err == nil && len(entries) == 0 {
				err = fmt.Errorf("library is empty, check the mount")
			}
		}
		check("library", c.Music, err)
	}
	check("state", c.StateDir, writableDir(c.StateDir))
	err := writableDir(filepath.Dir(c.Checksums))
	if err == nil {
		_, err = loadList(c.Checksums)
	}
	check("checksums", c.Checksums, err)
	target, err := c.restoreTarget()
	if err == nil {
		err = writableDir(target)
	}
	check("restore", target, err)
	addr, err := net.ResolveTCPAddr("tcp", c.Listen)
	prefixes, networkErr := c.allowedPrefixes()
	unrestricted := len(prefixes) == 0
	for _, p := range prefixes {
		if p.Bits() == 0 {
			unrestricted = true
		}
	}
	switch {
	case networkErr != nil:
		check("listener", "", networkErr)
	case err != nil:
		check("listener", "", err)
	case unrestricted && !addr.IP.IsLoopback():
		warn("listener", "web UI has no login, restrict access to "+c.Listen)
	case len(prefixes) > 0:
		check("listener", fmt.Sprintf("%s allows %v", c.Listen, prefixes), nil)
	default:
		check("listener", c.Listen, nil)
	}
	detail := "external scheduling, verify your timer or cron job"
	if c.Schedule == "builtin" {
		detail = fmt.Sprintf("built in, backup %s, pruning %s, full check %s (requires serve)", c.scheduleLabel("daily"), c.scheduleLabel("weekly"), c.scheduleLabel("monthly"))
	}
	if err := c.validateSchedule(); err != nil {
		check("schedule", "", err)
	} else if c.Schedule == "external" {
		warn("schedule", detail)
	} else {
		check("schedule", detail, nil)
	}
	if c.passwordless() {
		warn("password", "no password configured, using --insecure-no-password")
	}
	for _, key := range []string{"RESTIC_PASSWORD_FILE", "RESTIC_REPOSITORY_FILE"} {
		if path := c.ResticEnv[key]; path != "" {
			f, err := os.Open(path)
			if err == nil {
				f.Close()
			}
			check(key, "readable", err)
		}
	}
	if configErr == nil {
		probe, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		// Suppress raw backend diagnostics because they may include secrets.
		_, err := c.restic(probe, "", []string{"--no-lock", "--no-cache", "cat", "config"}, func([]byte) {})
		if err != nil {
			if probe.Err() != nil {
				err = probe.Err()
			} else {
				err = fmt.Errorf("cannot open repository, check its location, password and backend access")
			}
		}
		check("repository", "opened read-only", err)
	}
	return checks, ok
}

// Test write access without creating the restore tree or a checksum list.
func writableDir(path string) error {
	for {
		info, err := os.Stat(path)
		if err == nil {
			if !info.IsDir() {
				return fmt.Errorf("%s is not a directory", path)
			}
			break
		}
		parent := filepath.Dir(path)
		if !os.IsNotExist(err) || parent == path {
			return err
		}
		path = parent
	}
	f, err := os.CreateTemp(path, ".music-backup-doctor-*")
	if err != nil {
		return err
	}
	f.Close()
	return os.Remove(f.Name())
}
