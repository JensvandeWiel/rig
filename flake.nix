{
  description = "rig: reproducible local environments for Laravel projects";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/025a8f7940ed01c47307b753b14a0d0d148e4e8f";

  outputs =
    { self, nixpkgs }:
    let
      systems = [
        "x86_64-linux"
        "aarch64-linux"
        "aarch64-darwin"
      ];
      forAllSystems = f: nixpkgs.lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});

      # The nilaway in nixpkgs is too old to analyse code built with this Go.
      nilawayFor =
        pkgs:
        pkgs.buildGoModule {
          pname = "nilaway";
          version = "0-unstable-2026-12-23";
          src = pkgs.fetchFromGitHub {
            owner = "uber-go";
            repo = "nilaway";
            rev = "00f5cfdb2c05aea891c2ce57984906bc5e1c03ff";
            hash = "sha256-KFODD+aqv0hEnnCPIIxK21Fi5fHEqZ1iF+halpI+AW8=";
          };
          vendorHash = "sha256-zI8rEKJ6VcVXJ6Oml34cQyM6crkDVYLuaO9FJgWn0Kg=";
          subPackages = [ "cmd/nilaway" ];
          doCheck = false;
        };
    in
    {
      lib.mkToolchain = import ./internal/provider/nix/mktoolchain.nix;

      devShells = forAllSystems (pkgs: {
        default = pkgs.mkShell {
          packages = with pkgs; [
            go
            golangci-lint
            (nilawayFor pkgs)
            govulncheck
            trivy
            gnumake
            jq
          ];
          env = {
            # Tells the Makefile the tools are already on PATH.
            RIG_DEV_SHELL = "1";
            # The toolchain is the one locked here, never one Go downloads.
            GOTOOLCHAIN = "local";
            CGO_ENABLED = "0";
          };
        };
      });
    };
}
