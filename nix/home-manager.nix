self:
{
  config,
  lib,
  pkgs,
  ...
}:
let
  cfg = config.services.music-backup;
  exe = lib.getExe cfg.package;

  settings =
    cfg.settings
    // lib.optionalAttrs (cfg.ntfyTokenFile != null) { NTFY_TOKEN_FILE = cfg.ntfyTokenFile; };
  configText = lib.concatStrings (
    lib.mapAttrsToList (key: value: "${key}=${toString value}\n") settings
  );

  builtinSchedule = (settings.SCHEDULE or "external") == "builtin";
  # Share a single probe if persistent timers and the web service start together.
  repositoryUnits = lib.optional cfg.initializeRepository "music-backup-repository.service";
  job = description: command: {
    Unit = {
      Description = description;
      After = [ "network-online.target" ] ++ repositoryUnits;
      Requires = repositoryUnits;
    };
    Service = {
      Type = "oneshot";
      ExecStart = "${exe} ${command}";
      Nice = 10;
      IOSchedulingClass = "idle";
      # Stopped from the page, restic gets time to release its lock.
      TimeoutStopSec = 60;
    };
  };
  timer = description: onCalendar: extra: {
    Unit.Description = description;
    Timer = {
      OnCalendar = onCalendar;
      Persistent = true;
    }
    // extra;
    Install.WantedBy = [ "timers.target" ];
  };
in
{
  options.services.music-backup = {
    enable = lib.mkEnableOption "the music backup: the daily, weekly and monthly jobs, and the web page";

    initializeRepository = lib.mkEnableOption "initializing a missing password-protected Restic repository before the web service or scheduled jobs";

    package = lib.mkOption {
      type = lib.types.package;
      default = self.packages.${pkgs.stdenv.hostPlatform.system}.music-backup;
      defaultText = lib.literalExpression "music-backup.packages.\${system}.music-backup";
      description = "The music-backup package.";
    };

    settings = lib.mkOption {
      type = lib.types.attrsOf (
        lib.types.oneOf [
          lib.types.str
          lib.types.path
          lib.types.int
        ]
      );
      default = { };
      example = lib.literalExpression ''
        {
          MUSIC = "/mnt/music";
          RESTIC_REPOSITORY = "sftp:backuphost:restic-music";
          NTFY = "https://ntfy.example.com/music-backup";
          STAMP_HOST = "watcher";
          LISTEN = ":8098";
        }
      '';
      description = ''
        ~/.config/music-backup/config, see the README for the keys. If set,
        Home Manager owns the file. It ends up in the Nix store: put the
        ntfy token in `ntfyTokenFile` and use a string path for RESTIC_PASSWORD_FILE.
      '';
    };

    ntfyTokenFile = lib.mkOption {
      type = lib.types.nullOr lib.types.str;
      default = null;
      example = "/run/secrets/ntfy-token";
      description = ''
        File with the ntfy token, read when a notification is sent, not
        copied to the Nix store. Unset, ~/.config/music-backup/ntfy-token is
        used if it exists.
      '';
    };

    web.enable = lib.mkOption {
      type = lib.types.bool;
      default = true;
      description = "Whether to run the web page (`music-backup serve`) with the jobs.";
    };

    schedule = {
      daily = lib.mkOption {
        type = lib.types.str;
        default = "*-*-* 03:30";
        description = "When the daily backup runs (systemd OnCalendar).";
      };
      weekly = lib.mkOption {
        type = lib.types.str;
        default = "Sun *-*-* 05:00";
        description = "When old snapshots are pruned (systemd OnCalendar).";
      };
      monthly = lib.mkOption {
        type = lib.types.str;
        default = "*-*-01 06:00";
        description = "When every track and part of the backup are checked (systemd OnCalendar).";
      };
    };

    watch = {
      enable = lib.mkEnableOption ''
        `music-backup watch`, on the machine named by the backup's
        STAMP_HOST: a notification when no good backup came for two days.
        Needs NTFY in `settings`
      '';
      schedule = lib.mkOption {
        type = lib.types.str;
        default = "*-*-* 12:00";
        description = "When to look (systemd OnCalendar).";
      };
    };
  };

  config = lib.mkIf (cfg.enable || cfg.watch.enable) (
    lib.mkMerge [
      {
        assertions = [
          {
            assertion =
              !cfg.enable
              || (settings ? MUSIC && (settings ? RESTIC_REPOSITORY || settings ? RESTIC_REPOSITORY_FILE));
            message = "services.music-backup: set MUSIC and either RESTIC_REPOSITORY or RESTIC_REPOSITORY_FILE in settings.";
          }
          {
            assertion = !cfg.enable || !builtinSchedule || cfg.web.enable;
            message = "services.music-backup: SCHEDULE=builtin requires web.enable.";
          }
          {
            assertion = !cfg.watch.enable || settings ? NTFY;
            message = "services.music-backup.watch: settings.NTFY must be set.";
          }
        ];

        home.packages = [ cfg.package ];

        xdg.configFile."music-backup/config" = lib.mkIf (settings != { }) { text = configText; };
      }

      (lib.mkIf (cfg.enable && cfg.initializeRepository) {
        systemd.user.services.music-backup-repository = {
          Unit = {
            Description = "Check or initialize the music backup repository";
            After = [ "network-online.target" ];
          };
          Service = {
            Type = "oneshot";
            ExecStart = "${exe} ensure-repository";
          };
        };
      })

      (lib.mkIf (cfg.enable && !builtinSchedule) {
        systemd.user.services = {
          music-backup-daily = job "Music backup: check the audio, then back up" "daily";
          music-backup-weekly = job "Music backup: prune old snapshots" "weekly";
          music-backup-monthly = job "Music backup: check every track and part of the backup" "monthly";
        };
        systemd.user.timers = {
          music-backup-daily = timer "Music backup, every night" cfg.schedule.daily {
            RandomizedDelaySec = "10m";
          };
          music-backup-weekly = timer "Music backup pruning, every Sunday" cfg.schedule.weekly { };
          music-backup-monthly = timer "Music backup check, every month" cfg.schedule.monthly { };
        };
      })

      (lib.mkIf (cfg.enable && cfg.web.enable) {
        systemd.user.services.music-backup-web = {
          Unit = {
            Description = "The music backup's web page";
            After = [ "network-online.target" ] ++ repositoryUnits;
            Requires = repositoryUnits;
          };
          Service = {
            ExecStart = "${exe} serve";
            Restart = "on-failure";
            RestartSec = 5;
          };
          Install.WantedBy = [ "default.target" ];
        };
      })

      (lib.mkIf cfg.watch.enable {
        systemd.user.services.music-backup-watch = {
          Unit.Description = "Say when the music backup has not run";
          Service = {
            Type = "oneshot";
            ExecStart = "${exe} watch";
          };
        };
        systemd.user.timers.music-backup-watch =
          timer "Check the music backup's last good run, daily" cfg.watch.schedule
            { };
      })
    ]
  );
}
