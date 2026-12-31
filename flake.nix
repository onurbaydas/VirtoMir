{
  description = "Command-line client and MCP server of VirtoMir, a web panel for KVM, other hypervisors and servers";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixpkgs-unstable";

  # The released binary (static, checked against its checksum); packaging/nix/release.json is
  # written by scripts/pin-packages.py for every release.
  outputs = { self, nixpkgs }:
    let
      release = builtins.fromJSON (builtins.readFile ./packaging/nix/release.json);
      each = f: builtins.mapAttrs (system: file: f nixpkgs.legacyPackages.${system} file) release.systems;
    in
    {
      packages = each (pkgs: file: rec {
        default = virtomir;
        virtomir = pkgs.stdenvNoCC.mkDerivation {
          pname = "virtomir";
          inherit (release) version;
          src = pkgs.fetchurl { inherit (file) url sha256; };
          dontUnpack = true;
          nativeBuildInputs = [ pkgs.installShellFiles ];
          installPhase = ''
            runHook preInstall
            install -Dm755 $src $out/bin/virtomir
            for shell in bash zsh fish; do $out/bin/virtomir completion $shell >virtomir.$shell; done
            installShellCompletion virtomir.bash virtomir.fish --zsh --name _virtomir virtomir.zsh
            runHook postInstall
          '';
          meta = {
            description = "Command-line client and MCP server of the VirtoMir virtualization panel";
            homepage = "https://github.com/onurbaydas/VirtoMir";
            license = pkgs.lib.licenses.agpl3Plus;
            mainProgram = "virtomir";
          };
        };
      });
    };
}
