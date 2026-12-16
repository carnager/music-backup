package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Config is ~/.config/music-backup/config: KEY=value lines, as the shell
// script before this read them.
type Config struct {
	Music      string // the library
	Checksums  string // the audio checksum list
	Repository string // restic repository
	Ntfy       string // ntfy topic URL
	NtfyToken  string // from NTFY_TOKEN_FILE, or ntfy-token beside the config
	StampHost  string // where a good run leaves its time, for "watch"
	StampFile  string // relative to that host's home
	Listen     string // the web UI
	PageURL    string // linked from notifications
	RestoreDir string // where "restore beside the library" puts files
	StateDir   string // history, logs, lock
}

func home() string {
	if h, err := os.UserHomeDir(); err == nil {
		return h
	}
	return "/"
}

func xdg(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return filepath.Join(home(), fallback)
}

func expand(path string) string {
	if path == "~" {
		return home()
	}
	if strings.HasPrefix(path, "~/") {
		return filepath.Join(home(), path[2:])
	}
	return os.ExpandEnv(path)
}

func loadConfig() *Config {
	dir := filepath.Join(xdg("XDG_CONFIG_HOME", ".config"), "music-backup")
	values := map[string]string{}
	if f, err := os.Open(filepath.Join(dir, "config")); err == nil {
		scan := bufio.NewScanner(f)
		for scan.Scan() {
			line := strings.TrimSpace(scan.Text())
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			line = strings.TrimPrefix(line, "export ")
			key, value, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			value = strings.TrimSpace(value)
			if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
				value = value[1 : len(value)-1]
			}
			values[strings.TrimSpace(key)] = value
		}
		f.Close()
	}
	get := func(key, fallback string) string {
		if v := values[key]; v != "" {
			return expand(v)
		}
		return fallback
	}
	host, _ := os.Hostname()
	c := &Config{
		Music:      filepath.Clean(get("MUSIC", "")),
		Checksums:  get("CHECKSUMS", filepath.Join(xdg("XDG_DATA_HOME", ".local/share"), "audio-checksums", "music.jsonl")),
		Repository: get("RESTIC_REPOSITORY", os.Getenv("RESTIC_REPOSITORY")),
		Ntfy:       get("NTFY", ""),
		StampHost:  get("STAMP_HOST", ""),
		StampFile:  get("STAMP_FILE", "music-backup/last-good"),
		Listen:     get("LISTEN", "127.0.0.1:8098"),
		RestoreDir: get("RESTORE_DIR", filepath.Join(home(), "music-restore")),
		StateDir:   filepath.Join(xdg("XDG_STATE_HOME", ".local/state"), "music-backup"),
	}
	c.PageURL = get("PAGE_URL", "")
	if c.PageURL == "" {
		port := c.Listen[strings.LastIndex(c.Listen, ":")+1:]
		c.PageURL = "http://" + host + ":" + port + "/"
	}
	if token, err := os.ReadFile(get("NTFY_TOKEN_FILE", filepath.Join(dir, "ntfy-token"))); err == nil {
		c.NtfyToken = strings.TrimSpace(string(token))
	}
	os.MkdirAll(c.StateDir, 0o755)
	return c
}

// require says which settings a command needs and are not set.
func (c *Config) require(keys ...string) error {
	set := map[string]bool{
		"MUSIC":             c.Music != "" && c.Music != ".",
		"RESTIC_REPOSITORY": c.Repository != "",
		"STAMP_HOST":        c.StampHost != "",
		"NTFY":              c.Ntfy != "",
	}
	var missing []string
	for _, k := range keys {
		if !set[k] {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("not set in ~/.config/music-backup/config: %s", strings.Join(missing, ", "))
	}
	return nil
}

func (c *Config) state(name string) string { return filepath.Join(c.StateDir, name) }
