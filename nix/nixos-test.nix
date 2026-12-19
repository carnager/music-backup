{
  self,
  nixpkgs,
  pkgs,
}:
let
  system = nixpkgs.lib.nixosSystem {
    system = pkgs.stdenv.hostPlatform.system;
    modules = [
      self.nixosModules.default
      {
        system.stateVersion = "26.05";
        services.music-backup = {
          albums = {
            enable = true;
            user = "root";
            initializeRepository = true;
            settings = {
              MUSIC = "/srv/albums";
              RESTIC_REPOSITORY = "/backup/albums";
              RESTIC_PASSWORD_FILE = "/run/secrets/albums";
            };
          };
          live = {
            enable = true;
            user = "media";
            environmentFile = "/run/secrets/backend";
            settings = {
              MUSIC = "/srv/live";
              RESTIC_REPOSITORY_FILE = "/run/secrets/live-repo";
              LISTEN = "127.0.0.1:8099";
            };
          };
          inactive.enable = false;
        };
      }
    ];
  };
  inherit (system.config.systemd) services units;
  albums = services.music-backup-albums;
  live = services.music-backup-live;
in
assert !(services ? music-backup-inactive);
assert nixpkgs.lib.hasInfix "/bin/music-backup ensure-repository" units."music-backup-albums.service".text;
assert !(nixpkgs.lib.hasInfix "ensure-repository" units."music-backup-live.service".text);
assert builtins.elem "/backup/albums" albums.unitConfig.RequiresMountsFor;
assert albums.serviceConfig.User == "root";
assert live.serviceConfig.User == "media";
assert live.serviceConfig.EnvironmentFile == "/run/secrets/backend";
assert albums.environment.RESTIC_PASSWORD_FILE == "/run/secrets/albums";
assert albums.environment.INSTANCE == "albums";
assert live.environment.INSTANCE == "live";
assert albums.environment.SCHEDULE == "builtin";
assert albums.environment.LISTEN != live.environment.LISTEN;
assert albums.environment.XDG_STATE_HOME != live.environment.XDG_STATE_HOME;
assert albums.environment.XDG_DATA_HOME != live.environment.XDG_DATA_HOME;
assert albums.environment.RESTORE_DIR != live.environment.RESTORE_DIR;
assert nixpkgs.lib.hasInfix "/bin/music-backup serve" units."music-backup-albums.service".text;
assert nixpkgs.lib.hasInfix "/bin/music-backup serve" units."music-backup-live.service".text;
pkgs.writeText "music-backup-module-test" "ok"
