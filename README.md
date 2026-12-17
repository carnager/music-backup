# music-backup

Backs up a music library with restic, after checking that no track's audio
changed, and shows how it goes on a web page from which everything can be
done. One binary; it runs `restic`, `ffmpeg` and `ssh`.

```
music-backup init      create a private config with guided setup
music-backup now       run the daily backup immediately
music-backup daily     check the audio of new and changed tracks, then back up
music-backup weekly    apply the retention policy to this instance’s snapshots
music-backup monthly   check every track’s audio and verify repository data
music-backup serve     the web page (default 127.0.0.1:8098)
music-backup doctor    check configuration and repository access
music-backup status    show progress, last backup and flagged track count
music-backup history   list recent jobs, newest first
music-backup snapshots list this collection’s snapshots
music-backup restore   recover a track, folder or the entire library
music-backup stop      request cancellation of the current job
music-backup watch     on another machine: notify when no good backup came for two days
music-backup checksums update|verify [-j N] [--accept] LIST FOLDER
music-backup version   print the version
```

The audio checksums hash each file's audio packets with ffmpeg, leaving out
tags and covers: a retag keeps the hash, damaged audio does not. A backup
made while tracks are flagged is tagged `audio-changed`, otherwise `ok`;
restores offer the last `ok` snapshot first.

The page runs jobs directly. The CLI, page and built-in scheduler share
one lock, progress and history. Closing the browser leaves the job running.
Stopping the server cancels jobs it started. CLI jobs run independently.

## One process, no systemd required

Start with `music-backup init`. The wizard asks for your music directory,
Restic repository, password file, instance name and scheduler. Prepare a
private password file outside the library and checksum directory first.
Keep a separate copy of the password so you can recover your backup.
For an existing passwordless repository, enter `none` at the password prompt.

The wizard writes a private config (mode `0600`) under
`$XDG_CONFIG_HOME/music-backup/config`, normally
`~/.config/music-backup/config`. It never overwrites an existing file.
Repository creation is optional and defaults to **no**. The wizard
defaults to built-in scheduling for new setups. Choose `external` to
keep existing timers.

For scripted setup with a **new** repository, use the equivalent flags.
Omit `--create-repository` for an existing repository.

```sh
music-backup init --music /mnt/music --repository /mnt/backup/music \
  --password-file "$HOME/.config/music-backup/restic-password" \
  --instance albums --schedule builtin --create-repository
```

After setup, verify access and make the first backup.

```sh
music-backup doctor
music-backup now
music-backup serve
```

Open <http://127.0.0.1:8098/> and select **Settings** to inspect the
active paths, retention and safety limits, schedule, alerts and tool
versions. The repository status refers to the last snapshot listing.
The panel shows the password source without its value or command.
Restart the service after editing settings.

You can also skip the wizard and supply the settings through the process
environment. A service doesn't automatically see variables exported in your
interactive shell.

With `SCHEDULE=builtin`, backups run daily at 03:30, pruning on Sundays at
05:00 and full checks on the first of each month at 06:00, in local time.
Set `DAILY_AT`, `WEEKLY_AT` and `MONTHLY_AT` to change the times (`HH:MM`).
New schedules start with the next occurrence. After downtime, the server
catches up once per overdue job. Busy jobs wait for the lock. A manual run
doesn't move the schedule.

The default `SCHEDULE=external` leaves scheduling to you. The page can
still start all jobs and displays upcoming systemd user timers if available.
**Disable existing timers or cron jobs before switching to built-in scheduling.**

## Using the CLI

Run these commands as the service account with the same environment and
XDG directories. They work without a web server. All six commands below
accept `--json`. Put flags before the path.

```sh
music-backup doctor
music-backup status --json
music-backup history --limit 10    # 0 shows all retained entries
music-backup snapshots
music-backup restore "Artist/Album/01 - Track.flac"
music-backup stop
```

`doctor` checks settings, dependencies, the library and mount, local write
access, checksum list, listener address and schedule. It opens the repository
read-only with a 30-second timeout. It does not test repository writes or
confirm that a scheduler is running. Failed checks exit with code 1.
Warnings alone exit with code 0.

`status` and `history` read local state. `snapshots` and `restore` query
Restic directly and require the job lock. `stop` targets the current run,
including jobs started by the page. It leaves the server running.

### Restoring files

Paths are relative to `MUSIC` or absolute within it. Use `.` for the whole
library. The default restores the newest clean snapshot under `RESTORE_DIR`,
preserving the absolute directory tree. For example, a track at
`/mnt/music/Artist/song.flac` goes to `~/music-restore/mnt/music/Artist/song.flac`.
If no clean snapshot exists, choose one explicitly with its full ID or a
unique prefix from `music-backup snapshots`.

```sh
music-backup restore --snapshot abc12345 "Artist/Album"
music-backup restore --in-place "Artist/Album/01 - Track.flac"
```

**`--in-place` writes directly into the library** and rechecks the restored
audio. Inspect a separate restore first if you are unsure.

## Protecting your library

With `REQUIRED_MOUNT=/mnt/nas`, the server checks that Linux reports
`/mnt/nas` as a mount point and the library is inside it. This also applies
to in-place restores and accepting re-rips. A mount check cannot identify
which device or network share was mounted there.

Daily and monthly scans compare paths against the previous checksum list.
By default, if more than 30% disappear, the scan stops before updating the list and
the daily backup stops before uploading. Renames count as removals.
After confirming an intentional reorganization, run
`music-backup now --allow-deletions` once with the same settings and
state as the service. This bypasses only the percentage check. A missing
or empty library still stops the backup. Directory traversal errors also
stop the scan. Individual unreadable tracks are flagged as before.

### Sharing a Restic repository

Give each collection a unique, stable `INSTANCE`. New snapshots carry
`music-backup:<instance>` alongside their audio status. Weekly retention
selects that tag, the `music-library` host and both backup paths (library
and checksum directory). Changing the name or paths starts a new snapshot
selection. Earlier snapshots remain in Restic.

**Upgrading** — Older snapshots with the original host, matching paths and
one audio status tag remain visible for restore. They have no instance
identifier, so automatic retention leaves them alone. Review them manually
if you need to reclaim space. Upgrade all writers before sharing a repository
because older releases prune across all collections.

Restic data checks, storage reclamation and stale lock removal operate on
the whole repository. Use separate repositories for separate trust boundaries.
Outside the NixOS module, use separate XDG config, data and state directories
for concurrent instances, plus distinct restore directories and listeners.

## Install

### Release binaries

Static binaries for x86_64 and aarch64 Linux are on the
[releases page](https://github.com/carnager/music-backup/releases), with the
systemd units:

```sh
tar xzf music-backup-v0.1.0-x86_64-linux.tar.gz
cd music-backup-v0.1.0-x86_64-linux
install -Dm755 music-backup ~/.local/bin/music-backup
```

### Docker Compose

From the repository root, copy `.env.example` to `.env` and edit the
paths, time zone and account IDs. Compose uses environment settings, so
skip the wizard. Create the three host directories and the password file
first. Keep them separate. The container account needs read access to
the music and password file, and write access to the repository and data
directories. The default UID and GID are both 1000.

```sh
cp .env.example .env
# Edit .env before continuing.
docker compose config --quiet
docker compose build
# Only for a NEW repository
docker compose run --rm --entrypoint restic music-backup init
docker compose run --rm music-backup doctor
docker compose run --rm music-backup now
docker compose up -d
```

The web UI listens on all interfaces inside the container. Compose
publishes it only on the host's loopback interface at
<http://127.0.0.1:8098/> by default. This is why `doctor` warns about
the listener. The built-in scheduler uses `TZ` (default UTC).
Use the **Settings** panel to check the active time zone.

```sh
docker compose exec music-backup music-backup status
docker compose exec music-backup music-backup restore "Artist/Album"
```

The library is mounted read-only at `/music`. Restores appear under
`DATA_DIR/restore/music/` on the host. In-place restores require a writable
library mount. Keep `DATA_DIR` across upgrades for the checksum list,
history, schedule and logs. A bind mount inside Docker cannot verify that
the expected NAS is mounted on the host. Check that before starting Compose.

When moving an existing installation, keep the same instance and
in-container library and checksum paths to match earlier snapshots.
The example uses `/music` and `/data/.local/share/audio-checksums`.

### Nix

The flake includes the package (with Restic, ffmpeg and ssh on its
path), an overlay, a NixOS module and a Home Manager module.

```nix
# flake.nix
inputs.music-backup.url = "github:carnager/music-backup";
```

#### NixOS system services

Each enabled name creates one system service running `music-backup serve`
with the built-in scheduler. No user login or separate timers are needed.

```nix
imports = [ inputs.music-backup.nixosModules.default ];

services.music-backup = {
  albums = {
    enable = true;
    user = "media";
    settings = {
      MUSIC = "/srv/albums";
      RESTIC_REPOSITORY = "/backup/albums";
      RESTIC_PASSWORD_FILE = "/run/secrets/albums-password";
      LISTEN = "127.0.0.1:8098";
    };
  };
  concerts = {
    enable = true;
    user = "media";
    settings = {
      MUSIC = "/srv/concerts";
      RESTIC_REPOSITORY = "/backup/concerts";
      RESTIC_PASSWORD_FILE = "/run/secrets/concerts-password";
      LISTEN = "127.0.0.1:8099";
      DAILY_AT = "04:30";
    };
  };
};
```

Choose an existing `user` with access to the library, secrets and repository.
In-place restores require write access to the library. You can explicitly set
`user = "root";` when needed. The web UI has no login and runs with that
account's privileges. Keep it on loopback and restrict access to trusted users.

Give each instance a distinct listener. For example,
`music-backup-albums.service` stores its checksums, history, locks, schedule,
cache and default restore directory under `/var/lib/music-backup-albums/`.
Renaming an instance starts fresh local state. Check its logs with
`journalctl -u music-backup-albums`.

Values in `settings` are visible in the Nix store. Use quoted paths to
runtime secret files. For backend credentials, set an instance's
`environmentFile = "/run/secrets/restic-backend.env";` alongside `user`.

#### Home Manager

```nix
# Home Manager: the jobs, their timers and the page, as user services
imports = [ inputs.music-backup.homeManagerModules.default ];
services.music-backup = {
  enable = true;
  ntfyTokenFile = "/run/secrets/ntfy-token";
  settings = {
    MUSIC = "/mnt/music";
    RESTIC_REPOSITORY = "sftp:backuphost:restic-music";
    NTFY = "https://ntfy.example.com/music-backup";
    STAMP_HOST = "watcher";
  };
};

# on the machine that watches
services.music-backup = {
  watch.enable = true;
  settings.NTFY = "https://ntfy.example.com/music-backup";
};
```

`settings` is the config file below, as Nix; set, Home Manager owns the file.
`schedule.daily`, `schedule.weekly`, `schedule.monthly` and
`watch.schedule` move the timers; `web.enable = false` leaves the page out.
Set `settings.SCHEDULE = "builtin";` to install only the web service on
the backup machine. Use the `*_AT` settings above in this mode. Keep
secrets out of the Nix store by setting `settings.RESTIC_PASSWORD_FILE`
to a quoted path such as `"/run/secrets/restic-password"`.

### From source

Go 1.27 or newer:

```sh
go build -o ~/.local/bin/music-backup .
```

### Optional systemd user units

With `SCHEDULE=builtin` in the config, only the web service is needed.

```sh
install -Dm644 contrib/systemd/music-backup-web.service ~/.config/systemd/user/music-backup-web.service
systemctl --user daemon-reload
systemctl --user enable --now music-backup-web
```

For external scheduling with separate timers, use the default settings and run

```sh
mkdir -p ~/.config/systemd/user
cp contrib/systemd/music-backup-{daily,weekly,monthly,web}.* ~/.config/systemd/user/
systemctl --user daemon-reload
systemctl --user enable --now music-backup-{daily,weekly,monthly}.timer music-backup-web
```

On the machine that watches: `music-backup-watch.{service,timer}`. They run
`~/.local/bin/music-backup`.

## Settings

Settings can come from the environment or from
`~/.config/music-backup/config` as `KEY=value` lines. File values take
precedence. Restart `serve` after changing settings.

```sh
MUSIC=/mnt/music
RESTIC_REPOSITORY=sftp:backuphost:restic-music
NTFY=https://ntfy.example.com/music-backup
STAMP_HOST=watcher
```

| Key | |
|---|---|
| `MUSIC` | absolute path to the library, required |
| `INSTANCE` | stable name for snapshot ownership, the page and notifications. Defaults to `default`, or the instance name on NixOS |
| `REQUIRED_MOUNT` | optional absolute Linux mount point containing the library, e.g. `/mnt/nas` |
| `MAX_MISSING_PERCENT` | maximum percentage of tracked audio paths allowed to disappear, default 30 |
| `KEEP_DAILY`, `KEEP_WEEKLY`, `KEEP_MONTHLY` | default 7, 8, 24. Zero disables a category. At least one must be positive |
| `CHECK_PERCENT` | percentage of repository data to read each month, 1–100, default 5 |
| `HASH_WORKERS` | concurrent audio hashes, 1–256, default 2 |
| `RESTIC_REPOSITORY` | repository location, or use `RESTIC_REPOSITORY_FILE` |
| `NTFY` | ntfy topic URL; without it, messages only go to the journal. Required for `watch` |
| `STAMP_HOST` | the machine running `watch`, reached by `ssh`; without it no stamp is left |
| `STAMP_FILE` | default `music-backup/last-good`, relative to that machine's home |
| `NTFY_TOKEN_FILE` | default `~/.config/music-backup/ntfy-token`, read if it exists |
| `CHECKSUMS` | absolute path, default `~/.local/share/audio-checksums/music.jsonl` |
| `LISTEN` | default `127.0.0.1:8098`; `:8098` to open the page to the LAN |
| `PAGE_URL` | default `http://<hostname>:<port>/`, linked from notifications |
| `RESTORE_DIR` | default `~/music-restore` |

Restic inherits the process environment, including backend credentials.
The config also passes `RESTIC_*` keys to Restic. Use one of
`RESTIC_PASSWORD_FILE`, `RESTIC_PASSWORD_COMMAND` or `RESTIC_PASSWORD`.
With none set, existing passwordless repositories continue to work via
`--insecure-no-password`. An explicit `RESTIC_FEATURES` overrides the
default `device-id-for-hardlinks`. The standalone `restic` CLI does
not read the music-backup config.

Keep the checksum list in a dedicated directory. The backup includes
that entire directory alongside the library.

The ntfy token, if the topic needs one, goes in
`~/.config/music-backup/ntfy-token`. History, logs and the lock are in
`~/.local/state/music-backup`.

The page has no login. It listens on localhost unless `LISTEN` says
otherwise; open it only on a network you trust. Actions only accept JSON
from the page itself.

## License

GPL-3.0, see [LICENSE](LICENSE).
