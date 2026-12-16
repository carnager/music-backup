{
  lib,
  buildGoModule,
  makeWrapper,
  restic,
  ffmpeg-headless,
  openssh,
}:
buildGoModule {
  pname = "music-backup";
  version = lib.trim (builtins.readFile ../VERSION);

  src = lib.fileset.toSource {
    root = ./..;
    fileset = lib.fileset.unions [
      ../go.mod
      ../VERSION
      (lib.fileset.fileFilter (f: f.hasExt "go") ./..)
      ../web
      ../contrib
    ];
  };

  # No dependencies outside the standard library.
  vendorHash = null;

  ldflags = [
    "-s"
    "-w"
  ];

  nativeBuildInputs = [ makeWrapper ];

  # restic, ffmpeg and ssh are run as programs. systemctl, which the page
  # starts jobs with, comes from the system: it must match its systemd.
  postInstall = ''
    wrapProgram $out/bin/music-backup \
      --suffix PATH : ${
        lib.makeBinPath [
          restic
          ffmpeg-headless
          openssh
        ]
      }
    for unit in contrib/systemd/*; do
      install -Dm644 "$unit" "$out/lib/systemd/user/$(basename "$unit")"
    done
    substituteInPlace $out/lib/systemd/user/*.service \
      --replace-fail '%h/.local/bin/music-backup' "$out/bin/music-backup"
  '';

  meta = {
    description = "Backs up a music library with restic after checking that no track's audio changed";
    homepage = "https://github.com/carnager/music-backup";
    license = lib.licenses.gpl3Only;
    mainProgram = "music-backup";
    platforms = lib.platforms.linux;
  };
}
