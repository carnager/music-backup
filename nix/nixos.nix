self:
{
  config,
  lib,
  pkgs,
  ...
}:
let
  inherit (lib) mkOption types;
  instances = lib.filterAttrs (_: instance: instance.enable) config.services.music-backup;
  instanceModule = {
    options = {
      enable = lib.mkEnableOption "this music-backup instance";
      initializeRepository = lib.mkEnableOption "initializing a missing password-protected Restic repository before startup";
      user = mkOption {
        type = types.nonEmptyStr;
        description = "Existing account that runs the web page, backups and restores.";
      };
      package = mkOption {
        type = types.package;
        default = self.packages.${pkgs.stdenv.hostPlatform.system}.music-backup;
        defaultText = lib.literalExpression "music-backup.packages.\${system}.music-backup";
        description = "The music-backup package.";
      };
      settings = mkOption {
        type = types.attrsOf (types.either types.str types.int);
        default = { };
        description = ''
          Environment settings for this instance. Set MUSIC and either
          RESTIC_REPOSITORY or RESTIC_REPOSITORY_FILE. These values are
          public in the Nix store. Use runtime file paths for secrets.
        '';
      };
      environmentFile = mkOption {
        type = types.nullOr types.str;
        default = null;
        example = "/run/secrets/restic-backend.env";
        description = "Optional systemd environment file for backend credentials.";
      };
    };
  };
  listen = instance: instance.settings.LISTEN or "127.0.0.1:8098";
  service =
    name: instance:
    let
      unit = "music-backup-${name}";
      state = "/var/lib/${unit}";
      repository = instance.settings.RESTIC_REPOSITORY or "";
    in
    lib.nameValuePair unit {
      description = "Music backup for ${name}";
      wantedBy = [ "multi-user.target" ];
      wants = [ "network-online.target" ];
      after = [ "network-online.target" ];
      unitConfig.RequiresMountsFor = [ instance.settings.MUSIC ]
        ++ lib.optional (instance.initializeRepository && lib.hasPrefix "/" repository) repository;
      environment = lib.mapAttrs (_: toString) instance.settings // {
        INSTANCE = instance.settings.INSTANCE or name;
        SCHEDULE = instance.settings.SCHEDULE or "builtin";
        LISTEN = listen instance;
        XDG_CONFIG_HOME = "${state}/config";
        XDG_DATA_HOME = "${state}/data";
        XDG_STATE_HOME = "${state}/state";
        XDG_CACHE_HOME = "${state}/cache";
        RESTORE_DIR = instance.settings.RESTORE_DIR or "${state}/restore";
      };
      serviceConfig = {
        User = instance.user;
        StateDirectory = unit;
        StateDirectoryMode = "0700";
        WorkingDirectory = state;
        UMask = "0077";
        ExecStart = "${lib.getExe instance.package} serve";
        Restart = "on-failure";
        RestartSec = 5;
        TimeoutStopSec = 90;
      }
      // lib.optionalAttrs instance.initializeRepository {
        ExecStartPre = "${lib.getExe instance.package} ensure-repository";
      }
      // lib.optionalAttrs (instance.environmentFile != null) {
        EnvironmentFile = instance.environmentFile;
      };
    };
in
{
  options.services.music-backup = mkOption {
    type = types.attrsOf (types.submodule instanceModule);
    default = { };
    description = "Named music-backup system services, each with its own scheduler and state.";
  };

  config = {
    assertions = [
      {
        assertion = lib.allUnique (map listen (lib.attrValues instances));
        message = "Each enabled music-backup instance needs a distinct settings.LISTEN address.";
      }
    ]
    ++ lib.mapAttrsToList (name: instance: {
      assertion =
        builtins.match "[a-zA-Z0-9][a-zA-Z0-9_-]*" name != null
        && lib.hasPrefix "/" (instance.settings.MUSIC or "")
        && ((instance.settings ? RESTIC_REPOSITORY) != (instance.settings ? RESTIC_REPOSITORY_FILE));
      message = "services.music-backup.${name} needs a simple instance name, an absolute MUSIC path and exactly one of RESTIC_REPOSITORY or RESTIC_REPOSITORY_FILE.";
    }) instances;
    systemd.services = lib.mapAttrs' service instances;
  };
}
