# A throwaway NixOS machine that runs guest.sh from the shared directory as an
# ordinary user, writes its exit code there and powers off.
{ nixpkgs }:
(nixpkgs.lib.nixosSystem {
  system = "x86_64-linux";
  modules = [
    (
      { pkgs, modulesPath, ... }:
      {
        imports = [ "${modulesPath}/virtualisation/qemu-vm.nix" ];
        system.stateVersion = "26.05";
        nix.settings.experimental-features = [
          "nix-command"
          "flakes"
        ];
        environment.systemPackages = [ pkgs.git ];
        users.users.dev.isNormalUser = true;
        virtualisation = {
          graphics = false;
          cores = 2;
          memorySize = 4096;
          diskSize = 20480;
          # The guest has its own store and fetches the toolchain itself.
          useNixStoreImage = true;
          writableStore = true;
          writableStoreUseTmpfs = false;
        };
        # The VM module drops the read-only store mount of a normal install.
        boot.nixStoreMountOpts = nixpkgs.lib.mkOverride 0 [
          "ro"
          "nodev"
          "nosuid"
        ];
        systemd.services.check = {
          wantedBy = [ "multi-user.target" ];
          after = [ "network-online.target" ];
          wants = [ "network-online.target" ];
          path = [ "/run/current-system/sw" ];
          serviceConfig.Type = "oneshot";
          script = ''
            status=0
            ${pkgs.util-linux}/bin/runuser -l dev -c 'bash /tmp/shared/guest.sh' > /tmp/shared/guest.log 2>&1 || status=$?
            echo "$status" > /tmp/shared/status
            systemctl poweroff
          '';
        };
      }
    )
  ];
}).config.system.build.vm
