# music-backup

Backs up a music library with restic, after checking that no track's audio
changed, and shows how it goes on a web page from which everything can be
done. One binary; it runs `restic`, `ffmpeg` and `ssh`.

```
music-backup daily     check the audio of new and changed tracks, then back up
music-backup weekly    prune: 7 daily, 8 weekly, 24 monthly snapshots kept
music-backup monthly   check every track's audio, read 5% of the backup back
music-backup serve     the web page (default 127.0.0.1:8098)
music-backup watch     on another machine: notify when no good backup came for two days
music-backup checksums update|verify [-j N] [--accept] LIST FOLDER
```

The audio checksums hash each file's audio packets with ffmpeg, leaving out
tags and covers: a retag keeps the hash, damaged audio does not. A backup
made while tracks are flagged is tagged `audio-changed`, otherwise `ok`;
restores offer the last `ok` snapshot first.

The page starts the jobs through their systemd units, so a job started there
runs exactly as the timer runs it. Restores, keeping a re-rip, marking a
snapshot clean and clearing stale locks run in the page's server. One thing
runs at a time; the page shows its progress and can stop it.

## Setup

```sh
go build -o ~/.local/bin/music-backup .
cp contrib/systemd/music-backup-{daily,weekly,monthly,web}.* ~/.config/systemd/user/
systemctl --user daemon-reload
systemctl --user enable --now music-backup-{daily,weekly,monthly}.timer music-backup-web
```

On the machine that watches: `music-backup-watch.{service,timer}`.

## Settings

`~/.config/music-backup/config`, `KEY=value` lines:

```sh
MUSIC=/mnt/music
RESTIC_REPOSITORY=sftp:backuphost:restic-music
NTFY=https://ntfy.example.com/music-backup
STAMP_HOST=watcher
```

| Key | |
|---|---|
| `MUSIC` | the library; required |
| `RESTIC_REPOSITORY` | required, here or in the environment |
| `NTFY` | ntfy topic URL; without it, messages only go to the journal. Required for `watch` |
| `STAMP_HOST` | the machine running `watch`, reached by `ssh`; without it no stamp is left |
| `STAMP_FILE` | default `music-backup/last-good`, relative to that machine's home |
| `CHECKSUMS` | default `~/.local/share/audio-checksums/music.jsonl` |
| `LISTEN` | default `127.0.0.1:8098`; `:8098` to open the page to the LAN |
| `PAGE_URL` | default `http://<hostname>:<port>/`, linked from notifications |
| `RESTORE_DIR` | default `~/music-restore` |

The restic repository is used without a password (`--insecure-no-password`).
The ntfy token, if the topic needs one, goes in
`~/.config/music-backup/ntfy-token`. History, logs and the lock are in
`~/.local/state/music-backup`.

The page has no login. It listens on localhost unless `LISTEN` says
otherwise; open it only on a network you trust. Actions only accept JSON
from the page itself.

## License

GPL-3.0, see [LICENSE](LICENSE).
