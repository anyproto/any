{
  description = "any dev shell — Go toolchain + runtime deps for the local embedder";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixpkgs-unstable";

  outputs = { self, nixpkgs }:
    let
      systems = [ "x86_64-linux" "aarch64-linux" "aarch64-darwin" ];
      forAll = f: nixpkgs.lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});
      # the packaged binary is Linux only: macOS uses the release archives
      linux = [ "x86_64-linux" "aarch64-linux" ];
    in
    {
      # `nix run github:anyproto/any/<tag or commit> -- <args>` runs that version
      packages = nixpkgs.lib.genAttrs linux (system: rec {
        any = nixpkgs.legacyPackages.${system}.callPackage ./nix/package.nix {
          rev = self.shortRev or self.dirtyShortRev or "dev";
        };
        default = any;
      });

      # `services.any`: the server as a systemd service
      nixosModules.default = { lib, pkgs, ... }: {
        imports = [ ./nix/module.nix ];
        services.any.package = lib.mkDefault self.packages.${pkgs.stdenv.hostPlatform.system}.any;
      };

      devShells = forAll (pkgs: {
        default = pkgs.mkShell {
          packages = with pkgs; [
            go
            gnumake
            curl
            git
          ];

          # The local embedder (index.embedder: local) dlopens prebuilt
          # llama.cpp shared libs via yzma/purego at runtime:
          #  - libffi: required by jupiterrider/ffi on Linux (bundled on macOS)
          #  - libstdc++ / libgomp: NEEDED by the ubuntu-built llama.cpp libs
          shellHook = pkgs.lib.optionalString pkgs.stdenv.isLinux ''
            export LD_LIBRARY_PATH=${pkgs.lib.makeLibraryPath [
              pkgs.libffi
              pkgs.stdenv.cc.cc.lib # libstdc++ + libgomp
            ]}''${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}
          '';
        };
      });
    };
}
