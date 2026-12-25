# The toolchain of a rig.lock, for a user's own flake. nixpkgs is fetched at the
# locked revision, whatever nixpkgs that flake has.
{ lockFile, system }:
let
  nix = (builtins.fromJSON (builtins.readFile lockFile)).providers.nix;
  nixpkgs = builtins.fetchTree {
    inherit (nix.inputs.nixpkgs)
      type
      owner
      repo
      rev
      narHash
      ;
  };
  pkgs = import nixpkgs.outPath { inherit system; };
  tools = import ./toolchain.nix {
    inherit pkgs;
    inherit (nix) tools;
  };
in
map (tool: tool.package) (builtins.attrValues tools)
