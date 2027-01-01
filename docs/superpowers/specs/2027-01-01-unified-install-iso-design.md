# Unified Multi-Distro Install ISO Design

## Status

Proposed design for review.

## Goal

Build one Kodos install ISO that boots the same Alpine live environment and can install an Alpine, Arch, or Debian target. The target is selected from a staged machine config; the media is not rebuilt per distro.

## Constraints

- Preserve the existing Alpine live ISO as the boot environment.
- Preserve UEFI and BIOS isohybrid behavior.
- Keep target installation through `kodos install`; do not invoke apk, pacman, or apt against the target.
- Keep `--config FILE` as the authoritative automation/remote-config path.
- Do not silently choose a target when multiple staged machine configs exist.
- Keep package/index trust behavior unchanged: target repository indexes are fetched live and pins are SHA-verified.
- The live environment receives only operator/install tooling, never target package ownership.
- Debian v1 remains amd64 and requires a Debian suite.

## Current problem

The USB builder still models `alpine|arch` as separate products. It chooses one config directory, one output ISO name, one package set, and one README before boot. Both products nevertheless use the same Alpine live ISO and the same `run-install.sh`; only the staged target config differs.

A third Debian target would otherwise require another copied builder branch even though the executor already selects the backend from `repos.base.type`.

## Proposed architecture

### One staged payload

`mkinstall-usb.sh` stages one payload:

```text
/kodos/
  bin/kodos
  run-install.sh
  live-ssh.sh
  README.md
  config/
    alpine-machine.lua
    arch-machine.lua
    debian-machine.lua
  repo/x86_64/
    APKINDEX.tar.gz
    live-host .apk files
```

The live-tool set is the union required across the three installer flows:

- `parted`, `util-linux`
- `e2fsprogs`, `btrfs-progs`
- `git`, `openssh`, `wpa_supplicant`

These APKs equip the Alpine live host only.

### Target selection

`run-install.sh` supports deterministic non-interactive selection and a human default:

- `--config FILE` selects an arbitrary local or copied config.
- `--target alpine|arch|deb` selects the corresponding staged `config/*-machine.lua`.
- supplying both `--config` and `--target` is an error, avoiding ambiguous automation.
- with neither, it presents a three-item menu when stdin is a terminal.
- in non-interactive execution with multiple staged configs, it fails with a clear instruction instead of picking the first match.
- `--network-only` remains valid before config selection, because its purpose is to prepare networking/SSH so a config can be copied or cloned.

`repos.base.type` remains the source of truth. The selected filename is only a UX shortcut; the installer checks the parsed type and does not infer behavior solely from the filename.

### Debian media config

Add `build/usb/deb-config/debian-machine.lua` as a minimal standalone Debian testing target:

- `repos.base.type = "deb"`
- `repos.base.suite = "testing"`
- mirror `https://deb.debian.org/debian`
- components `main`, `contrib`, `non-free`, `non-free-firmware`
- GPT + EFI + ext4 root/home + swap
- kernel/default, GRUB EFI, systemd backend
- NetworkManager, SSH, root/install user, sudo
- no AUR or Arch/COSMIC-only assumptions

The larger `example/odin-deb/configuration.lua` is a workstation example, not the generic installer default.

### Build-time behavior

- One output ISO: `build/usb/iso/kodos-install-<alpine-rel>.iso`.
- `mkinstall-usb.sh` accepts a device directly; no distro positional argument is required.
- Compatibility with `mkinstall-usb.sh alpine|arch /dev/...` is temporary and optional during migration; the argument must not alter the payload.
- `mkinstall-iso.sh` builds the unified payload and output.
- Remove the required host pacman `-Sy` oracle. It is not needed for target installation and prevents a distro-neutral image from being built on a non-Arch host. `ARCH_DESC_DIR`/pacman checks do not survive into the unified path.

### Runtime behavior

After media boot and payload copy:

```sh
sh /root/kodos/run-install.sh --network-only
```

brings up Ethernet/Wi-Fi and SSH for remote config transfer. Then:

```sh
sh /root/kodos/run-install.sh --target deb
# or
sh /root/kodos/run-install.sh --config /root/machine-config/configuration.lua
```

The rest of the install flow is unchanged: storage guards, `kodos install`, live index fetch, lock, generation, bootloader, binary seed, sync/unmount.

## Validation and tests

### Shell/media tests

- Unified staging contains all three machine configs and one shared launcher.
- Unified `run-install.sh --target alpine|arch|deb` selects the expected config.
- Combining `--config` with `--target` fails before any network or disk mutation.
- `--config FILE` wins over `--target` or is rejected if both are explicitly contradictory.
- Non-terminal/no selector fails clearly instead of choosing the first file.
- `--network-only` works before a config exists.
- Arch-specific btrfs/live SSH gates derive from `repos.base.type`, not media target.
- Debian dry-run reaches live testing index resolution and stages a complete action stream.
- Alpine and Arch existing media tests continue to pass against the unified stage.
- ISO contains one `/kodos` payload with all three config files.

### Documentation

Update `build/usb/README.md`, `build/usb/README-arch.md`, and `docs/INSTALL.md` to describe one ISO and three selectable targets. Add Debian commands and constraints.

## Out of scope

- Debian AUR support.
- Hermetic/offline repository indexes.
- A separate Debian live ISO.
- Automated secrets transfer; `secrets.json` remains beside the chosen config.
- A graphical installer.

## Risks and mitigations

- **Payload growth from unioned tools:** bounded to a few Alpine live-host APKs; all are build-time cached and already small relative to the ISO.
- **Ambiguous config selection:** fail closed when non-interactive and no selector is supplied.
- **Arch-specific live preparation leaking into Debian:** gate all target behavior by parsed `repos.base.type`.
- **Debian default config drift:** media test performs a real dry-run against testing indexes and pins the expected backend actions.
- **Remote config missing siblings/secrets:** preserve `--config` path semantics and require the config directory’s `secrets.json` when used.
