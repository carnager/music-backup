package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

type Policy struct {
	Daily        int `json:"daily"`
	Weekly       int `json:"weekly"`
	Monthly      int `json:"monthly"`
	CheckPercent int `json:"checkPercent"`
	Workers      int `json:"workers"`
	MaxMissing   int `json:"maxMissing"`
}

func readPolicy(get func(string, string) string) (Policy, error) {
	var p Policy
	for _, field := range []struct {
		key                string
		value              *int
		fallback, min, max int
	}{
		{"KEEP_DAILY", &p.Daily, 7, 0, 100000},
		{"KEEP_WEEKLY", &p.Weekly, 8, 0, 100000},
		{"KEEP_MONTHLY", &p.Monthly, 24, 0, 100000},
		{"CHECK_PERCENT", &p.CheckPercent, 5, 1, 100},
		{"HASH_WORKERS", &p.Workers, 2, 1, 256},
		{"MAX_MISSING_PERCENT", &p.MaxMissing, 30, 0, 100},
	} {
		n, err := strconv.Atoi(get(field.key, strconv.Itoa(field.fallback)))
		if err != nil || n < field.min || n > field.max {
			return p, fmt.Errorf("%s must be an integer from %d to %d", field.key, field.min, field.max)
		}
		*field.value = n
	}
	if p.Daily+p.Weekly+p.Monthly == 0 {
		return p, fmt.Errorf("at least one retention count must be positive")
	}
	return p, nil
}

var instanceName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

func (c *Config) checkMount() error {
	if c.RequiredMount == "" {
		return nil
	}
	mount, err := filepath.EvalSymlinks(c.RequiredMount)
	if err != nil {
		return err
	}
	library, err := filepath.EvalSymlinks(c.Music)
	if err != nil {
		return err
	}
	if library != mount && !strings.HasPrefix(library, mount+"/") && mount != "/" {
		return fmt.Errorf("library %s is outside REQUIRED_MOUNT %s", library, mount)
	}
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	// Linux escapes whitespace and backslashes in mountinfo paths.
	escaped := strings.NewReplacer("\\", `\134`, " ", `\040`, "\t", `\011`, "\n", `\012`).Replace(mount)
	for line := range strings.SplitSeq(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) > 4 && fields[4] == escaped {
			return nil
		}
	}
	return fmt.Errorf("required mount %s is not mounted", mount)
}
