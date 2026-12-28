#!/usr/bin/env bash
# Runs the platform test inside a NixOS VM. Needs x86_64 Linux with KVM and Nix.
set -euo pipefail

# Off for now: the VM compiles PHP and FrankenPHP again, which a CI runner has
# neither the disk nor the time for. RIG_NIXOS_VM=1 runs it all the same.
if [[ ${RIG_NIXOS_VM:-} != 1 ]]; then
  echo "skipped: the NixOS VM test is off, set RIG_NIXOS_VM=1 to run it"
  exit 0
fi

cd "$(dirname "${BASH_SOURCE[0]}")/../.."
[[ -w /dev/kvm ]] || {
  echo "/dev/kvm is not writable" >&2
  exit 1
}

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir "$work/share"

nix develop --command env CGO_ENABLED=0 go test -c -tags platform -o "$work/share/platform.test" ./e2e
cp -r e2e/testdata e2e/nixos/guest.sh "$work/share/"
# The test of a fresh clone runs rig itself, and the VM has no Go.
nix develop --command env CGO_ENABLED=0 go build -o "$work/share/rig" ./cmd/rig
# The test of lib.mkToolchain needs the repository itself.
mkdir "$work/share/repo"
git ls-files -z --cached --others --exclude-standard |
  tar --null --files-from=- --create | tar --extract --directory="$work/share/repo"

# The VM is built from the nixpkgs that this repository pins.
nix build --impure --out-link "$work/vm" --expr \
  "import ./e2e/nixos/vm.nix { nixpkgs = (builtins.getFlake \"git+file://$PWD\").inputs.nixpkgs; }"

(cd "$work" && SHARED_DIR=$work/share NIX_DISK_IMAGE=$work/disk.qcow2 \
  timeout 1800 "$work"/vm/bin/run-*-vm >console.log 2>&1) || echo "the VM did not shut down cleanly" >&2

if [[ ! -f $work/share/status ]]; then
  echo "the VM gave no result; the end of its console:" >&2
  tail -n 40 "$work/console.log" >&2
  exit 1
fi
cat "$work/share/guest.log"
exit "$(<"$work/share/status")"
