package main

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Only expose the selected method. The command, file and credential values
// can all contain secrets.
func (c *Config) passwordSource() string {
	switch {
	case c.ResticEnv["RESTIC_PASSWORD_FILE"] != "":
		return "Password file"
	case c.ResticEnv["RESTIC_PASSWORD_COMMAND"] != "":
		return "Password command"
	case c.ResticEnv["RESTIC_PASSWORD"] != "":
		return "Environment or config"
	default:
		return "No password"
	}
}

func (c *Config) repositoryLabel() string {
	repo := c.ResticEnv["RESTIC_REPOSITORY"]
	if repo == "" {
		return "From repository file"
	}
	if filepath.IsAbs(repo) {
		return repo
	}
	if backend, _, ok := strings.Cut(repo, ":"); ok {
		switch backend {
		case "sftp", "s3", "rest", "b2", "azure", "gs", "swift", "rclone":
			return strings.ToUpper(backend) + " repository"
		default:
			return "Remote repository"
		}
	}
	return "Local repository"
}

func toolVersions(ctx context.Context) map[string]string {
	result := map[string]string{"app": strings.TrimSpace(version)}
	for tool, arg := range map[string]string{"restic": "version", "ffmpeg": "-version", "ssh": "-V"} {
		probe, cancel := context.WithTimeout(ctx, 2*time.Second)
		data, err := exec.CommandContext(probe, tool, arg).CombinedOutput()
		cancel()
		fields := strings.Fields(string(data))
		value := "Unavailable"
		if err == nil && len(fields) > 0 {
			switch {
			case tool == "restic" && len(fields) > 1 && fields[0] == "restic":
				value = fields[1]
			case tool == "ffmpeg" && len(fields) > 2 && fields[0] == "ffmpeg":
				value = fields[2]
			case tool == "ssh" && strings.HasPrefix(fields[0], "OpenSSH_"):
				value = strings.TrimSuffix(strings.TrimPrefix(fields[0], "OpenSSH_"), ",")
			default:
				value = "Installed"
			}
		}
		result[tool] = value
	}
	return result
}
