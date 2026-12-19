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

  init           set up a new configuration (see init --help)
  ensure-repository  initialize a missing Restic repository using existing settings
  now, daily     check the audio of new and changed tracks, then back up
                 --allow-deletions permits a one-time bulk removal
  weekly         prune this instance’s snapshots using its retention policy
  monthly        check every track's audio, and verify repository data
  serve          the web page, from which all of this can be done
  doctor         check configuration, dependencies, storage and repository access
  status         show progress, last backup and flagged track count
  history        show recent jobs (--limit N, default 20)
  snapshots      list this collection's snapshots from Restic
  restore [--snapshot ID] [--in-place] PATH
                 restore from the latest clean snapshot into RESTORE_DIR by default
  stop           request cancellation of the current job
                 doctor, status, history, snapshots, restore and stop accept --json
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
	switch cmd {
	case "init":
		if err := cmdInit(os.Args[2:], os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "music-backup:", err)
			os.Exit(1)
		}
		return
	case "doctor", "status", "history", "snapshots", "restore", "stop":
		os.Exit(cmdCLI(loadConfig(), cmd, os.Args[2:], os.Stdout, os.Stderr))
	}
	allowDeletions := (cmd == "now" || cmd == "daily") && len(os.Args) == 3 && os.Args[2] == "--allow-deletions"
	if cmd != "checksums" && len(os.Args) > 2 && !allowDeletions {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	switch cmd {
	case "now", "daily", "weekly", "monthly":
		if cmd == "now" {
			cmd = "daily"
		}
		c := configFor("MUSIC", "RESTIC_REPOSITORY")
		if allowDeletions {
			c.Policy.MaxMissing = 100
		}
		os.Exit(cmdJob(c, cmd))
	case "ensure-repository":
		c := configFor("MUSIC", "RESTIC_REPOSITORY")
		ctx, stop := signalContext()
		err := c.ensureRepository(ctx)
		stop()
		if err != nil {
			fmt.Fprintln(os.Stderr, "music-backup:", err)
			os.Exit(1)
		}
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
