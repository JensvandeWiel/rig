# Runs inside the VM, as an ordinary user. See run.sh.
set -euo pipefail

. /etc/os-release
echo "$PRETTY_NAME"
[[ $ID == nixos ]]
[[ $(id -u) != 0 ]]

# A machine on which users can write to the store would prove little.
if touch /nix/store/rig-probe 2>/dev/null; then
  echo "/nix/store is writable" >&2
  exit 1
fi

cd /tmp/shared
RIG_REPO=/tmp/shared/repo RIG_BIN=/tmp/shared/rig ./platform.test -test.v
