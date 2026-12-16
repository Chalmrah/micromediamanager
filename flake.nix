{
  description = "MicroMediaManager: import anime and series into Sonarr, transcoding H.264 to HEVC";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";

  outputs =
    { self, nixpkgs }:
    let
      system = "x86_64-linux";
      lib = nixpkgs.lib;
      pkgs = nixpkgs.legacyPackages.${system};

      # The CI build stamps `git describe` into buildVersion. A flake has no
      # tags to describe, so the commit stands in for it.
      d = self.lastModifiedDate;
      date = "${builtins.substring 0 4 d}-${builtins.substring 4 2 d}-${builtins.substring 6 2 d}";
      commit = self.shortRev or (lib.removeSuffix "-dirty" (self.dirtyShortRev or "unknown") + "-dirty");

      micromediamanager = pkgs.callPackage (
        {
          buildGoModule,
          makeWrapper,
          runCommand,
          ffmpeg,
          handbrake,
          mkvtoolnix-cli,
        }:
        let
          # MMM runs `handbrakecli`, the Debian/Arch name; nixpkgs ships
          # `HandBrakeCLI`. nixpkgs' HandBrake is built with nv-codec-headers,
          # so nvenc_h265 is there.
          handbrakecli = runCommand "handbrakecli" { } ''
            mkdir -p $out/bin
            ln -s ${lib.getExe handbrake} $out/bin/handbrakecli
          '';
        in
        buildGoModule {
          pname = "micromediamanager";
          version = "0-unstable-${date}";
          src = lib.cleanSource ./.;
          vendorHash = "sha256-SREQbOhrfmYVKCIW9/tJc+ZhkpHxuXgjilDoHx5gNL8=";

          ldflags = [
            "-s"
            "-w"
            "-X main.buildVersion=${commit}"
            "-X main.buildCommit=${commit}"
            "-X main.buildDate=${date}"
          ];

          nativeBuildInputs = [ makeWrapper ];
          # The four tools checkDependencies wants, on PATH, plus the NVIDIA
          # driver's libnvidia-encode, which HandBrake dlopens for NVENC.
          postInstall = ''
            wrapProgram $out/bin/micromediamanager \
              --prefix PATH : ${
                lib.makeBinPath [
                  ffmpeg
                  handbrakecli
                  mkvtoolnix-cli
                ]
              } \
              --suffix LD_LIBRARY_PATH : /run/opengl-driver/lib
          '';

          doInstallCheck = true;
          installCheckPhase = ''
            $out/bin/micromediamanager --version | grep -F ${commit}
          '';

          meta = {
            description = "Import anime and series into Sonarr, transcoding H.264 to HEVC";
            mainProgram = "micromediamanager";
            platforms = lib.platforms.linux;
          };
        }
      ) { };
    in
    {
      packages.${system} = {
        inherit micromediamanager;
        default = micromediamanager;
      };
      checks.${system}.micromediamanager = micromediamanager;
      formatter.${system} = pkgs.nixfmt;
    };
}
