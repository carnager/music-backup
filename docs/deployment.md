# Deployment

## Docker Compose

From a source checkout, copy [.env.example](https://github.com/carnager/music-backup/blob/main/.env.example) to `.env` and edit the host paths,
UID, GID and time zone. The [Compose service](https://github.com/carnager/music-backup/blob/main/compose.yaml) uses
environment settings, so skip `music-backup init`.

Create the directories and password file before starting. The container
account (default `1000:1000`) needs read access to the library and password
file, and write access to the repository and data directories. Keep the
password file outside all three directories.

```sh
docker compose config --quiet
docker compose build
# Run this line only for a new repository
docker compose run --rm --entrypoint restic music-backup init
docker compose run --rm music-backup doctor
docker compose run --rm music-backup now
docker compose up -d
```

Compose publishes <http://127.0.0.1:8098/> on the host. The listener warning
from `doctor` refers to the address inside the container. The scheduler uses
`TZ` (default UTC).

```sh
docker compose exec music-backup music-backup status
docker compose exec music-backup music-backup restore "Artist/Album"
```

- The library mounts read-only at `/music`. Restores land under
  `DATA_DIR/restore/music/` on the host. In-place restores require a writable mount.
- Keep `DATA_DIR` across upgrades. It holds checksums, history, schedules and logs.
- Check NAS mounts on the host before startup. The container sees only the bind mount.
- When migrating, match the [instance and snapshot paths](configuration.md#shared-repositories).
  The default checksum directory in the container is `/data/.local/share/audio-checksums`.

## NixOS

Add the flake input for NixOS or Home Manager. The flake also provides a
package and an overlay.

```nix
inputs.music-backup.url = "github:carnager/music-backup";
```

Each named instance runs `music-backup serve` as a system service with
built-in scheduling. Use an existing account with access to the library,
secrets and repository. **The web UI has no login and runs as this account.**

```nix
imports = [ inputs.music-backup.nixosModules.default ];

services.music-backup.albums = {
  enable = true;
  user = "media";
  settings = {
    MUSIC = "/srv/albums";
    RESTIC_REPOSITORY = "/backup/albums";
    RESTIC_PASSWORD_FILE = "/run/secrets/albums-password";
    LISTEN = "127.0.0.1:8098";
  };
};
```

The example creates `music-backup-albums.service` with state under
`/var/lib/music-backup-albums/`. For a second collection, use another name
and listener. Renaming an instance starts fresh local state.

Values in `settings` are visible in the Nix store. Use quoted paths to
runtime secret files. For backend credentials, set
`environmentFile = "/run/secrets/restic-backend.env";` alongside `user`.

## Home Manager

Use the [same flake input](#nixos). Home Manager writes the
[configuration](configuration.md) from `settings` and installs user services.

```nix
imports = [ inputs.music-backup.homeManagerModules.default ];

services.music-backup = {
  enable = true;
  ntfyTokenFile = "/run/secrets/ntfy-token";
  settings = {
    MUSIC = "/mnt/music";
    RESTIC_REPOSITORY = "sftp:backuphost:restic-music";
    RESTIC_PASSWORD_FILE = "/run/secrets/restic-password";
    NTFY = "https://ntfy.example.com/music-backup";
    STAMP_HOST = "watcher";
  };
};
```

- Adjust systemd timers with `schedule.daily`, `schedule.weekly` and
  `schedule.monthly`. Set `web.enable = false;` to omit the web service.
- For a single service, set `settings.SCHEDULE = "builtin";` and use the
  [built-in schedule settings](configuration.md#schedule-and-retention).
- On the [monitoring machine](configuration.md#notifications), set
  `services.music-backup.watch.enable = true;` and configure `settings.NTFY`.
  Adjust the timer with `watch.schedule`.

## Automatic repository initialization

Both Nix modules default to `initializeRepository = false;`. To create a
password-protected repository on first use, add one of these settings
alongside the corresponding example above.

```nix
# NixOS, per instance
services.music-backup.albums.initializeRepository = true;

# Home Manager
services.music-backup.initializeRepository = true;
```

Provide the password in advance, for example through `RESTIC_PASSWORD_FILE`.
The service account needs permission to create the repository. NixOS runs
`music-backup ensure-repository` before starting the service. Home Manager
runs it before the web service and scheduled jobs, including when the web
service is disabled. You can also run the command manually with the same
settings. It leaves the music-backup configuration untouched.

The command opens the repository and runs `restic init` only when Restic
reports a missing repository (exit code 10). Other errors, including a
wrong password, stop startup. Leave this option off for passwordless
repositories.

Make sure the backup destination is mounted before startup. A missing
mount or a typo in the path can look like a new repository. For an absolute
`RESTIC_REPOSITORY` path, the NixOS module adds mount dependencies when
initialization is enabled. With Home Manager or `RESTIC_REPOSITORY_FILE`,
arrange destination mounts separately.

## systemd

The [user units](../contrib/systemd/) expect `~/.local/bin/music-backup`.
With `SCHEDULE=builtin`, install only the web service.

```sh
install -Dm644 contrib/systemd/music-backup-web.service ~/.config/systemd/user/music-backup-web.service
systemctl --user daemon-reload
systemctl --user enable --now music-backup-web
```

For separate systemd timers, use `SCHEDULE=external` instead.

```sh
mkdir -p ~/.config/systemd/user
cp contrib/systemd/music-backup-{daily,weekly,monthly,web}.* ~/.config/systemd/user/
systemctl --user daemon-reload
systemctl --user enable --now music-backup-{daily,weekly,monthly}.timer music-backup-web
```

On the monitoring machine, install `music-backup-watch.service` and
`music-backup-watch.timer`, then enable the timer.
