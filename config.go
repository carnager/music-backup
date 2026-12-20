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
	Instance        string
	RequiredMount   string
	Policy          Policy
	policyErr       error
	configErr       error
	Music           string // the library
	Checksums       string // the audio checksum list
	ResticEnv       map[string]string
	Schedule        string
	Times           map[string]string
	Rules           map[string]string
	Ntfy            string // ntfy topic URL
	NtfyToken       string // from NTFY_TOKEN_FILE, or ntfy-token beside the config
	StampHost       string // where a good run leaves its time, for "watch"
	StampFile       string // relative to that host's home
	Listen          string // the web UI
	AllowedNetworks string
	PageURL         string // linked from notifications
	RestoreDir      string // where "restore beside the library" puts files
	StateDir        string // history, logs, lock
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

func configPath() string {
	return filepath.Join(xdg("XDG_CONFIG_HOME", ".config"), "music-backup", "config")
}

func loadConfig() *Config {
	dir := filepath.Dir(configPath())
	values := map[string]string{}
	var configErr error
	if f, err := os.Open(configPath()); err == nil {
		scan := bufio.NewScanner(f)
		lineNo := 0
		for scan.Scan() {
			lineNo++
			line := strings.TrimSpace(scan.Text())
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			line = strings.TrimPrefix(line, "export ")
			key, value, ok := strings.Cut(line, "=")
			if !ok || strings.TrimSpace(key) == "" {
				configErr = fmt.Errorf("invalid config line %d, expected KEY=value", lineNo)
				continue
			}
			value = strings.TrimSpace(value)
			if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
				value = value[1 : len(value)-1]
			}
			values[strings.TrimSpace(key)] = value
		}
		if err := scan.Err(); err != nil {
			configErr = err
		}
		f.Close()
	} else if !os.IsNotExist(err) {
		configErr = err
	}
	get := func(key, fallback string) string {
		if v := values[key]; v != "" {
			return expand(v)
		}
		if v := os.Getenv(key); v != "" {
			return v
		}
		return fallback
	}
	// Keep credentials literal and pass config overrides only to restic.
	resticEnv := map[string]string{}
	for _, pair := range os.Environ() {
		if strings.HasPrefix(pair, "RESTIC_") {
			key, value, _ := strings.Cut(pair, "=")
			resticEnv[key] = value
		}
	}
	for key, value := range values {
		if strings.HasPrefix(key, "RESTIC_") {
			if strings.HasSuffix(key, "_FILE") || key == "RESTIC_REPOSITORY" {
				value = expand(value)
			}
			resticEnv[key] = value
		}
	}
	if _, ok := resticEnv["RESTIC_FEATURES"]; !ok {
		// Remounting the NAS can change device numbers.
		resticEnv["RESTIC_FEATURES"] = "device-id-for-hardlinks"
	}
	host, _ := os.Hostname()
	c := &Config{
		Instance:      get("INSTANCE", "default"),
		RequiredMount: get("REQUIRED_MOUNT", ""),
		Music:         filepath.Clean(get("MUSIC", "")),
		Checksums:     get("CHECKSUMS", filepath.Join(xdg("XDG_DATA_HOME", ".local/share"), "audio-checksums", "music.jsonl")),
		ResticEnv:     resticEnv,
		Schedule:      get("SCHEDULE", "external"),
		Times: map[string]string{
			"daily":   get("DAILY_AT", "03:30"),
			"weekly":  get("WEEKLY_AT", "05:00"),
			"monthly": get("MONTHLY_AT", "06:00"),
		},
		Ntfy:       get("NTFY", ""),
		StampHost:  get("STAMP_HOST", ""),
		StampFile:  get("STAMP_FILE", "music-backup/last-good"),
		Listen:     get("LISTEN", "127.0.0.1:8098"),
		RestoreDir: get("RESTORE_DIR", filepath.Join(home(), "music-restore")),
		StateDir:   filepath.Join(xdg("XDG_STATE_HOME", ".local/state"), "music-backup"),
	}
	// Keep CIDRs literal so an unset variable cannot expand to unrestricted access.
	c.AllowedNetworks = values["ALLOWED_NETWORKS"]
	if c.AllowedNetworks == "" {
		c.AllowedNetworks = os.Getenv("ALLOWED_NETWORKS")
	}
	c.Rules = make(map[string]string)
	for job, key := range scheduleKeys {
		rule := strings.Join(strings.Fields(get(key, "")), " ")
		if strings.EqualFold(rule, "off") {
			rule = "off"
		}
		c.Rules[job] = rule
	}
	c.configErr = configErr
	c.Policy, c.policyErr = readPolicy(get)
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
	if c.configErr != nil {
		return c.configErr
	}
	set := map[string]bool{
		"MUSIC":             c.Music != "" && c.Music != ".",
		"RESTIC_REPOSITORY": c.ResticEnv["RESTIC_REPOSITORY"] != "" || c.ResticEnv["RESTIC_REPOSITORY_FILE"] != "",
		"STAMP_HOST":        c.StampHost != "",
		"NTFY":              c.Ntfy != "",
	}
	var missing []string
	for _, k := range keys {
		if k == "MUSIC" {
			if c.policyErr != nil {
				return c.policyErr
			}
			if !instanceName.MatchString(c.Instance) {
				return fmt.Errorf("invalid INSTANCE %q, use letters, digits, underscores or hyphens", c.Instance)
			}
			if c.RequiredMount != "" && !filepath.IsAbs(c.RequiredMount) {
				return fmt.Errorf("REQUIRED_MOUNT must be an absolute path")
			}
			if set[k] && (!filepath.IsAbs(c.Music) || !filepath.IsAbs(c.Checksums)) {
				return fmt.Errorf("MUSIC and CHECKSUMS must be absolute paths")
			}
		}
		if !set[k] {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing setting: %s", strings.Join(missing, ", "))
	}
	return nil
}

func (c *Config) state(name string) string { return filepath.Join(c.StateDir, name) }
