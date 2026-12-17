{
  description = "music-backup: backs up a music library with restic after checking its audio, with a web page";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";

  outputs =
    { self, nixpkgs }:
    let
      systems = [
        "x86_64-linux"
        "aarch64-linux"
      ];
      forAll = f: nixpkgs.lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});
    in
    {
      packages = forAll (pkgs: rec {
        music-backup = pkgs.callPackage ./nix/package.nix { };
        default = music-backup;
      });

      overlays.default = final: _: { music-backup = final.callPackage ./nix/package.nix { }; };

      nixosModules.default = import ./nix/nixos.nix self;

      checks = forAll (pkgs: {
        nixos = import ./nix/nixos-test.nix { inherit self nixpkgs pkgs; };
      });

      homeManagerModules.default = import ./nix/home-manager.nix self;

      devShells = forAll (pkgs: {
        default = pkgs.mkShell {
          inputsFrom = [ self.packages.${pkgs.stdenv.hostPlatform.system}.music-backup ];
          packages = [
            pkgs.gopls
            pkgs.restic
            pkgs.ffmpeg-headless
          ];
        };
      });

      formatter = forAll (pkgs: pkgs.nixfmt);
    };
}
