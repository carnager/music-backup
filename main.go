// SPDX-License-Identifier: GPL-3.0-only

// music-backup backs up a music library with restic, after checking that
// no track's audio changed, and shows how it goes on a web page.
package main

import (
	_ "embed"
	"fmt"
	"os"
	"strings"
)

//go:embed VERSION
var version string

const usage = `usage: music-backup COMMAND

  daily          check the audio of new and changed tracks, then back up
  weekly         prune old snapshots: 7 daily, 8 weekly, 24 monthly kept
  monthly        check every track's audio, and read 5% of the backup back
  serve          the web page, from which all of this can be done
  watch          on another machine: say when no good backup came for two days
  checksums update|verify [-j N] [--accept] LIST FOLDER
                 the audio checksums on their own
  version        print the version

Settings: ~/.config/music-backup/config (KEY=value), the ntfy token in
~/.config/music-backup/ntfy-token.`

// configFor loads the settings and stops when one the command needs is missing.
func configFor(keys ...string) *Config {
	c := loadConfig()
	if err := c.require(keys...); err != nil {
		fmt.Fprintln(os.Stderr, "music-backup:", err)
		os.Exit(2)
	}
	return c
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	cmd := os.Args[1]
	if cmd != "checksums" && len(os.Args) > 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	switch cmd {
	case "daily", "weekly", "monthly":
		os.Exit(cmdJob(configFor("MUSIC", "RESTIC_REPOSITORY"), cmd))
	case "serve":
		os.Exit(cmdServe(configFor("MUSIC", "RESTIC_REPOSITORY")))
	case "watch":
		os.Exit(cmdWatch(configFor("NTFY")))
	case "checksums":
		os.Exit(cmdChecksums(os.Args[2:]))
	case "version", "--version":
		fmt.Println(strings.TrimSpace(version))
	case "-h", "--help", "help":
		fmt.Println(usage)
	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
}
