# Configuration

`music-backup init` writes `~/.config/music-backup/config` (mode `0600`) and
refuses to overwrite it. You can also create the file by hand or set the
same keys in the environment. File values take precedence. Restart `serve`
after changes.

```sh
MUSIC=/mnt/nas/music
REQUIRED_MOUNT=/mnt/nas
RESTIC_REPOSITORY=sftp:backuphost:restic-music
RESTIC_PASSWORD_FILE=~/.config/music-backup/restic-password
SCHEDULE=builtin
```

The paths below use the default XDG directories. The CLI and web service
need the same account, environment and XDG directories to share state.

## Repository

Set `RESTIC_REPOSITORY` or `RESTIC_REPOSITORY_FILE`. Restic inherits backend
credentials from the environment and accepts `RESTIC_*` entries in the config.
The standalone `restic` command reads only its own settings.

Use `RESTIC_PASSWORD_FILE`, `RESTIC_PASSWORD_COMMAND` or `RESTIC_PASSWORD`.
With none set, music-backup passes `--insecure-no-password` for existing
passwordless repositories. Enter `none` in the wizard for these.

`RESTIC_FEATURES` defaults to `device-id-for-hardlinks` to avoid recording
device number changes after a remount.

## Files and web UI

| Key | Default | Purpose |
| --- | --- | --- |
| `MUSIC` | Required | Absolute path to the music library |
| `INSTANCE` | `default` | Collection name in snapshot tags, the UI and alerts |
| `CHECKSUMS` | `~/.local/share/audio-checksums/music.jsonl` | Absolute path to the audio checksum list |
| `RESTORE_DIR` | `~/music-restore` | Destination for separate restores |
| `LISTEN` | `127.0.0.1:8098` | Web UI address |
| `ALLOWED_NETWORKS` | Unset | Comma-separated client networks allowed to use the web UI and API |
| `PAGE_URL` | `http://<hostname>:<port>/` | Link in notifications |

**Restic backs up the entire directory containing `CHECKSUMS`.** Give it a
dedicated directory. Keep passwords and tokens elsewhere.

History, logs, the job lock and schedules live in `~/.local/state/music-backup`.

| Web UI | |
| --- | --- |
| Overview | Backup health, flagged tracks, 60 days of history and upcoming jobs |
| Activity | Filter runs, expand a job for its log, start a full check or prune snapshots |
| Restore | Browse a snapshot or search file and folder names, including deleted tracks |
| Settings | Inspect configuration and tool versions, or run `doctor` |

Search includes subfolders and returns up to 500 matches. Open a folder to
restore it or select an individual file. Restoring to a separate folder is
the default. In-place restores require confirmation.

### Restrict web access

To accept connections from the local machine and a trusted LAN, adjust the
subnet for your network and restart `serve`.

```sh
LISTEN=0.0.0.0:8098
ALLOWED_NETWORKS=192.168.1.0/24,127.0.0.1/32,::1/128
```

Use literal IPv4 or IPv6 CIDRs. Use `/32` for one IPv4 address or `/128`
for one IPv6 address. Include loopback explicitly if you need local access.
An unset or empty list disables filtering. Invalid entries prevent startup
and fail the listener check in `music-backup doctor`.

Clients outside the list receive HTTP 403. The server checks the direct
connection and ignores forwarding headers. If a proxy or container network
rewrites client addresses, restrict access there too. Allowing a proxy's
address grants access to everyone who can reach the UI through it.

**The UI has no login.** Anyone allowed through can run backups and restores.

## Schedule and retention

`SCHEDULE=builtin` runs jobs inside `serve`. The wizard and NixOS module use
this by default. Omitting `SCHEDULE` from a hand-written config selects
`external` for cron or systemd. Disable existing timers before switching to
the built-in scheduler.

| Job | Built-in schedule (local time) | Default policy |
| --- | --- | --- |
| `daily` or `now` | Every day, `DAILY_AT=03:30` | Check new and modified tracks with `HASH_WORKERS=2`, then back up |
| `weekly` | Sunday, `WEEKLY_AT=05:00` | `KEEP_DAILY=7`, `KEEP_WEEKLY=8`, `KEEP_MONTHLY=24` |
| `monthly` | First of the month, `MONTHLY_AT=06:00` | Check every track and read `CHECK_PERCENT=5` percent of the repository |

Times use `HH:MM`. Set a retention count to zero to disable that category.
At least one must stay positive. Valid ranges are 1–256 hash workers and
1–100 percent for repository checks.

Jobs run one at a time. The scheduler catches up once per overdue job after
downtime. Manual runs leave the schedule unchanged. Closing the browser
leaves jobs running. Stopping `serve` cancels jobs it started.

### Custom schedules

Override any job independently in the config file or environment. For
Docker Compose, put the same three schedule variables in `.env`.
Restart `serve` or recreate the container to apply changes.

```sh
SCHEDULE=builtin
BACKUP_SCHEDULE="Mon, Thu at 03:30"
PRUNE_SCHEDULE="Sunday at 05:00"
CHECK_SCHEDULE="monthly on 1 at 06:00"
```

All three settings accept the same case-insensitive formats in server local time.

| Example | When it runs |
| --- | --- |
| `daily at 03:30` | Every day |
| `weekdays at 03:30` | Monday through Friday |
| `Monday, Thursday at 03:30` | Selected days, using full names or three-letter abbreviations |
| `every 3 days at 03:30` | At the next 03:30, then every third calendar day (intervals from 1 to 365 days) |
| `monthly on 15 at 06:00` | On that day of each month (1–31), skipping months without that date |
| `off` | Manual runs only |

Each schedule overrides its corresponding `*_AT` setting. Omit it to keep
the original timing. Changing a schedule starts it in the future. After
downtime, an unchanged interval catches up once and keeps its original dates.

The separate `music-backup watch` command still alerts after 48 hours
without a successful backup, even when backups are intentionally farther apart.

## Library safeguards

- `REQUIRED_MOUNT` checks that the specified Linux mount point exists and
  contains the library. It cannot verify the device or share mounted there.
- `MAX_MISSING_PERCENT=30` stops a scan if more than 30% of previously
  tracked paths disappear. Renames count as removals. The checksum list
  stays intact and the daily backup stops before upload.
- For an intentional reorganization, check the mount and run
  `music-backup now --allow-deletions` once. Missing or empty libraries
  and directory traversal errors still stop the backup.

## Shared repositories

**Upgrade all writers before sharing a repository.** Older versions can
prune snapshots across collections.

Give each collection a unique, stable `INSTANCE`. Weekly pruning selects
the `music-backup:<instance>` tag, the `music-library` host and both backup
paths (library and checksum directory). Changing the name or paths changes
which snapshots music-backup sees. Earlier snapshots remain in Restic.

Legacy snapshots with the original host, matching paths and a single audio
status tag remain available for restore. Automatic pruning skips them.

Data checks, space reclamation and stale lock removal affect the entire
repository. Use separate repositories for separate trust boundaries.
For concurrent instances, use distinct XDG config, data and state directories,
restore directories and listeners. The NixOS module sets up separate state
automatically.

## Notifications

Set `NTFY` to an ntfy topic URL. `NTFY_TOKEN_FILE` defaults to
`~/.config/music-backup/ntfy-token`. Without a topic, messages go to stderr.

Routine successes and changes to tags or cover art alone are silent.

| Job | Alert | Priority |
|---|---|---|
| Daily or monthly | The library is empty or inaccessible, or the mount check fails. | High |
| Daily or monthly | Audio has changed or a track is unreadable. | High |
| Daily | The checksum check stops the backup or Restic fails to back up the library. | High |
| Daily | The backup succeeds but writing the remote timestamp fails. | Low |
| Weekly | Restic fails to remove old snapshots or prune the repository. | High |
| Monthly | The Restic repository check fails. | High |
| Watcher | The last successful backup timestamp is missing or more than 48 hours old. | High |

Audio alerts include up to five track paths. The daily job still takes a
snapshot and tags it `audio-changed`.

### Missed backups

For missed-backup alerts, set `STAMP_HOST` to a second machine reachable
over SSH. Each successful backup writes `STAMP_FILE` there (default
`music-backup/last-good`, relative to the remote home). Set `NTFY` on that
machine and schedule `music-backup watch` daily. The watcher checks the
timestamp each time it runs and repeats the alert until it sees a recent backup.

## CLI

For unattended setup, omit `--create-repository` if the repository already exists.

```sh
music-backup init --music /mnt/music --repository /mnt/backup/music \
  --password-file "$HOME/.config/music-backup/restic-password" \
  --instance albums --schedule builtin --create-repository
```

These commands accept `--json`. Put flags before the restore path.

```sh
music-backup doctor
music-backup status --json
music-backup history --limit 10    # 0 for all retained entries
music-backup snapshots
music-backup restore "Artist/Album"
music-backup stop
```

`doctor` opens the repository read-only with a 30-second timeout. It exits
with 1 for failed checks and 0 for warnings alone. It doesn't test repository
writes or confirm that a scheduler is running.

`status` and `history` read local state. `snapshots` and `restore` query
Restic and require the job lock. `stop` cancels the current job, including
one started through the web UI.

`restore` accepts a path relative to `MUSIC` or an absolute path inside it.
A separate restore of `/mnt/music/song.flac` goes to
`~/music-restore/mnt/music/song.flac` by default. If no clean snapshot
exists, use `--snapshot` with a full ID or unique prefix.
**`--in-place` overwrites library files** and rechecks the restored audio.

To check audio independently of Restic, use a separate checksum list.
Use `--accept` only after verifying a deliberate change.

```sh
music-backup checksums update -j 2 LIST FOLDER
music-backup checksums verify LIST FOLDER
```
