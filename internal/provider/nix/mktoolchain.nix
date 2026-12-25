# The toolchain of a rig.lock, for a user's own flake. nixpkgs is fetched at the
# locked revision, whatever nixpkgs that flake has.
{ lockFile, system }:
let
  nix = (builtins.fromJSON (builtins.readFile lockFile)).providers.nix;
  # The same checks rig makes before it puts a lock into Nix code.
  input =
    let
      i = nix.inputs.nixpkgs;
      is = pattern: value: builtins.match pattern value != null;
    in
    assert i.type == "github";
    assert is "[A-Za-z0-9._-]+" i.owner;
    assert is "[A-Za-z0-9._-]+" i.repo;
    assert is "[0-9a-f]{40}" i.rev;
    assert is "sha256-[A-Za-z0-9+/]+=*" i.narHash;
    i;
  nixpkgs = builtins.fetchTree {
    inherit (input)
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
