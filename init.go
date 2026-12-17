package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

func cmdInit(args []string, input io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("music-backup init", flag.ContinueOnError)
	fs.SetOutput(out)
	music := fs.String("music", "", "absolute library path")
	repo := fs.String("repository", "", "Restic repository path or backend")
	password := fs.String("password-file", "", "absolute path to an existing Restic password file")
	insecure := fs.Bool("no-password", false, "use an existing passwordless repository")
	schedule := fs.String("schedule", "builtin", "builtin or external")
	instance := fs.String("instance", "default", "stable collection name")
	create := fs.Bool("create-repository", false, "also initialize a new password-protected Restic repository")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("unexpected arguments, see music-backup init --help")
	}
	path := configPath()
	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("%s already exists, leaving it unchanged", path)
	} else if !os.IsNotExist(err) {
		return err
	}
	if len(args) == 0 {
		scan := bufio.NewScanner(input)
		ask := func(label string, value *string) error {
			fmt.Fprint(out, label, " ")
			if !scan.Scan() {
				if err := scan.Err(); err != nil {
					return err
				}
				return errors.New("setup cancelled, incomplete input")
			}
			if v := strings.TrimSpace(scan.Text()); v != "" {
				*value = v
			}
			return nil
		}
		for _, q := range []struct {
			label string
			value *string
		}{
			{"Music library (absolute path):", music},
			{"Restic repository (path or backend):", repo},
			{"Password file (path, or 'none' for an existing passwordless repository):", password},
			{"Instance name [default]:", instance},
			{"Scheduler (builtin or external) [builtin]:", schedule},
		} {
			if err := ask(q.label, q.value); err != nil {
				return err
			}
		}
		if *password == "none" {
			*password = ""
			*insecure = true
		}
		if *password != "" {
			answer := "n"
			if err := ask("Initialize a NEW repository here? [y/N]", &answer); err != nil {
				return err
			}
			*create = strings.EqualFold(answer, "y") || strings.EqualFold(answer, "yes")
		}
	}
	if !instanceName.MatchString(*instance) {
		return errors.New("invalid instance name")
	}
	if *schedule != "external" && *schedule != "builtin" {
		return errors.New("schedule must be builtin or external")
	}
	if *repo == "" || strings.TrimSpace(*repo) != *repo {
		return errors.New("provide a Restic repository")
	}
	if *insecure == (*password != "") {
		return errors.New("choose --password-file or --no-password")
	}
	if *create && *insecure {
		return errors.New("a new repository requires a password file")
	}
	for _, v := range []string{*music, *repo, *password} {
		if strings.ContainsAny(v, "\r\n\x00$") {
			return errors.New("paths and repository must not contain line breaks, NUL or dollar signs")
		}
	}
	*music = expand(*music)
	if !filepath.IsAbs(*music) {
		return errors.New("provide an absolute music library path")
	}
	info, err := os.Stat(*music)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("the music library must be a directory")
	}
	*repo = expand(*repo)
	if !strings.Contains(*repo, ":") && !filepath.IsAbs(*repo) {
		return errors.New("use an absolute path for a local repository")
	}
	if filepath.IsAbs(*repo) {
		if rel, err := filepath.Rel(*music, *repo); err == nil && filepath.IsLocal(rel) {
			return errors.New("keep the repository outside the music library")
		}
	}
	if *password != "" {
		*password = expand(*password)
		if !filepath.IsAbs(*password) {
			return errors.New("provide an absolute password file path")
		}
		info, err := os.Stat(*password)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() == 0 {
			return errors.New("use a non-empty password file")
		}
		realMusic, _ := filepath.EvalSymlinks(*music)
		realPassword, _ := filepath.EvalSymlinks(*password)
		if rel, err := filepath.Rel(realMusic, realPassword); err == nil && filepath.IsLocal(rel) {
			return errors.New("keep the password file outside the music library")
		}
	}
	if os.Getenv("RESTIC_PASSWORD") != "" || os.Getenv("RESTIC_PASSWORD_COMMAND") != "" || os.Getenv("RESTIC_REPOSITORY_FILE") != "" || (*insecure && os.Getenv("RESTIC_PASSWORD_FILE") != "") {
		return errors.New("unset conflicting Restic credentials or repository file before setup")
	}
	var config strings.Builder
	fmt.Fprintf(&config, "MUSIC=\"%s\"\nRESTIC_REPOSITORY=\"%s\"\n", *music, *repo)
	if *password != "" {
		fmt.Fprintf(&config, "RESTIC_PASSWORD_FILE=\"%s\"\n", *password)
	}
	fmt.Fprintf(&config, "INSTANCE=%s\nSCHEDULE=%s\n", *instance, *schedule)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	// Publish only a complete private file. Link fails if another writer won.
	f, err := os.CreateTemp(filepath.Dir(path), ".init-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(config.String())
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Link(f.Name(), path); err != nil {
		return err
	}
	fmt.Fprintln(out, "Wrote", path)
	if *create {
		c := loadConfig()
		if err := c.require("MUSIC", "RESTIC_REPOSITORY"); err != nil {
			return err
		}
		ctx, stop := signalContext()
		defer stop()
		if _, err := c.restic(ctx, "", []string{"init"}, nil); err != nil {
			return fmt.Errorf("configuration saved, restic init failed: %w", err)
		}
		fmt.Fprintln(out, "Initialized the repository.")
	}
	fmt.Fprintln(out, "Run music-backup doctor, then music-backup now.")
	if *schedule == "builtin" {
		fmt.Fprintln(out, "Start music-backup serve for scheduled jobs. Disable any existing timers first.")
	}
	return nil
}
