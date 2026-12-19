# music-backup

Restic backups for music collections. FFmpeg hashes the audio packets in each
track, so editing tags or replacing cover art leaves the audio checksum intact.

If the audio changes or a track becomes unreadable, music-backup flags it and
still takes a snapshot. Restores default to the latest snapshot with no flagged
tracks. You can review changes and accept deliberate re-rips in the web UI.

## Install

Download a [Linux binary](https://github.com/carnager/music-backup/releases)
(x86_64 or aarch64), or build from source with Go 1.27 or newer.

```sh
go build -o ~/.local/bin/music-backup .
```

Install `restic` and `ffmpeg` on your `PATH`. SFTP and remote monitoring also
need `ssh`.

The Nix flake bundles Restic, FFmpeg and SSH.

```sh
nix run github:carnager/music-backup -- version
nix shell github:carnager/music-backup  # run the commands below in this shell
```

[Docker Compose](docs/deployment.md#docker-compose) · [NixOS](docs/deployment.md#nixos) · [Home Manager](docs/deployment.md#home-manager) · [systemd](docs/deployment.md#systemd)

## First backup

Keep your Restic password in a private file outside the library and checksum
directory. Save a separate copy for recovery.

```sh
music-backup init      # choose a library and an existing or new repository
music-backup doctor    # check the setup and repository access
music-backup now       # check new and modified tracks, then back up
music-backup serve     # run the web UI and built-in scheduler
```

Open <http://127.0.0.1:8098/>. **The web UI has no login.** Keep it on
localhost or [restrict client networks](docs/configuration.md#restrict-web-access) with `ALLOWED_NETWORKS`.

The setup wizard defaults to daily backups, weekly pruning and a monthly
check of every track. Leave `serve` running, or choose `external` during
setup if you already use timers or cron.

## Restore

```sh
music-backup snapshots
music-backup restore "Artist/Album"
music-backup restore --snapshot abc12345 "Artist/Album/01 - Track.flac"
```

Restores go to `~/music-restore/` and preserve the original directory tree.
Use `.` for the whole library. **`--in-place` overwrites files in the library.**

## Reference

- [Configuration and schedules](docs/configuration.md)
- [Mount checks and missing files](docs/configuration.md#library-safeguards)
- [ntfy notifications and missed backups](docs/configuration.md#notifications)
- [Shared repositories and older snapshots](docs/configuration.md#shared-repositories)
- [CLI examples](docs/configuration.md#cli) or `music-backup --help`

[GPL-3.0-only](LICENSE)
