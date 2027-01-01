# Kodos bare-metal install

Build one Kodos install ISO, boot its Alpine live environment, and choose Alpine,
Arch, or Debian as the target. This runbook covers the combined workflow; target
notes live in `build/usb/README.md`, `build/usb/README-arch.md`, and
`build/usb/README-deb.md`.

## 1. One media build

Requirements on the dev host: `go`, `curl`, `tar`, and `xorriso`.

```sh
sh build/usb/mkinstall-iso.sh
# or write the resulting ISO to a whole USB device:
sudo sh build/usb/mkinstall-usb.sh /dev/sdX
# inspect without touching a device:
STAGE_ONLY=1 sh build/usb/mkinstall-usb.sh
```

The ISO is `build/usb/iso/kodos-install-<alpine-rel>.iso`. `/dev/sdX` must be the
whole USB disk; it is erased after a second explicit confirmation. The payload
contains the static binary, live-tool APKs, and all three configs:

- `config/alpine-machine.lua`
- `config/arch-machine.lua`
- `config/debian-machine.lua`

No target package-index snapshots are shipped. Legacy leading `alpine` or
`arch` builder arguments are accepted but do not create a different ISO.

## 2. Boot and copy the payload

The image is isohybrid. It can boot under BIOS or UEFI, but installed targets are
UEFI-only in v1, use the unshimmed GRUB EFI fallback, and therefore require
Secure Boot to be disabled. The Alpine live console logs in as root with no
password.

Copy the ISO9660 payload to writable live storage:

```sh
D=$(find /media /run/media -maxdepth 4 -name run-install.sh | head -1)
cp -a "${D%/*}" /root/kodos
```

Identify the target with `cat /proc/partitions` (and later `lsblk` once live
tools are installed). Never select the small boot-media device. The target needs
network access to its distro mirror.

## 3. Network and remote config transfer

A normal run tries Ethernet first and then prompts for Wi-Fi. To connect only,
start SSH, and transfer a host config without beginning installation:

```sh
sh /root/kodos/run-install.sh --network-only
```

Supply a temporary root password, `LIVE_SSH_AUTHORIZED_KEY`, or
`LIVE_SSH_AUTHORIZED_KEY_FILE`. From another machine:

```sh
scp -r machine-config/ root@<live-ip>:/root/machine-config/
sh /root/kodos/run-install.sh --config /root/machine-config/config.lua
```

`--network-only` cannot be combined with `--dry-run`.

## 4. Choose the target config

Use one of the staged target selectors:

```sh
sh /root/kodos/run-install.sh --target alpine --dry-run
sh /root/kodos/run-install.sh --target arch --dry-run
sh /root/kodos/run-install.sh --target deb --dry-run
```

Without `--target` or `--config`, an interactive terminal prompts for the three
targets. Non-interactive use must explicitly select one. An external config uses:

```sh
sh /root/kodos/run-install.sh --config /path/to/config.lua --dry-run
```

`--config` and `--target` are invalid together. `--target` only picks a staged
file; the config's own `repos.base.type` is authoritative:

| target | file | `repos.base.type` | package source |
|--------|------|--------------------|----------------|
| Alpine | `alpine-machine.lua` | `"apk"` | Alpine main/community |
| Arch | `arch-machine.lua` | `"arch"` | Arch core/extra |
| Debian | `debian-machine.lua` | `"deb"` | Debian `testing` |

Check every selected config before install:

- `storage.devices.disk0.device` is the real whole disk;
- `system.host_name` is correct;
- mirror, repository type, and (for Debian) suite are correct;
- partition sizes fit the disk;
- users, services, locale, and target network settings are intended;
- secrets are in a sibling `secrets.json`, never committed into the Lua config.

The staged ext4 defaults allocate a 512MB ESP, 32GB root, 8GB swap, and the
remaining space to home. For a one-run disk override, pass `--device /dev/sdX`.

A secrets file uses entries such as:

```json
{"users.root.hashed_password":"...","users.abuss.hashed_password":"..."}
```

The installer installs it as `/etc/kodos/secrets.json` with mode 0600. If it must
prompt instead, an empty password leaves that account locked.

## 5. Dry-run and install

```sh
sh /root/kodos/run-install.sh --target alpine --dry-run
sh /root/kodos/run-install.sh --target alpine

# Or choose arch/deb, or use --config FILE.lua.
```

The dry-run fetches and locks live indexes, prints the action plan, and writes
nothing. The real command runs `kodos install`: storage preparation, base
package extraction, config rendering, generation 0, GRUB, binary and secrets
installation. The launcher equips only the Alpine live host; target packages
are never installed with `apk`, `pacman`, `apt`, or `dpkg` on that host.

Forwarded install flags include:

| flag | purpose |
|------|---------|
| `--config DIR\|FILE.lua` | use a custom config |
| `--device /dev/sdX` | override `disk0.device` for this run |
| `--root DIR` | choose the scratch target root |
| `--binary PATH` | choose the manager binary to seed |
| `--yes` | skip normal confirmation |
| `--force-wipe` | deliberately clear a foreign table and filesystem signatures |
| `--dry-run` | resolve and plan without writing |

A matching Kodos partition table is kept and its filesystems are repaired. A
foreign or partial table is refused; an active swap or mounted partition on the
selected disk is also refused. `--force-wipe` intentionally bypasses the table
refusal and requires typing the device path at confirmation.

If a rolling mirror changes between index fetch and package fetch, the
fail-closed lock rejects the mismatch. Retry the command to fetch and lock a
fresh index. Arch additionally falls back to `archive.archlinux.org` for a
vanished pinned package.

## 6. Target-specific notes

### Alpine

The staged config uses `repos.base.type = "apk"`, a live Alpine mirror, OpenRC,
`linux-lts`, and a trimmed mkinitfs configuration. See `build/usb/README.md`.

### Arch

The staged config uses systemd, NetworkManager, SSH, and Arch `core`+`extra`.
Live btrfs-module preparation applies only to a config that needs it. See
`build/usb/README-arch.md` for mirror and self-update details.

### Debian

The staged config uses `https://deb.debian.org/debian`, suite `testing`, and
components `main`, `contrib`, `non-free`, and `non-free-firmware`. Debian v1 is
amd64 only, UEFI-only, and requires a remote package-index fetch; local Debian
index mode is not supported. See `build/usb/README-deb.md`.

## 7. First boot and day-2 management

```sh
reboot                         # remove the install media
kodos status
ls /kod/generation
ls -l /usr/bin/kodos /etc/kodos/secrets.json /etc/kodos/config.lua
```

For Arch, also check `systemctl status NetworkManager ssh`; for Debian, check
the same services and `uname -m` is `x86_64`.

```sh
vi /etc/kodos/config.lua
kodos apply --dry-run
kodos apply
kodos status
kodos rollback
```

`/root` and `/home` persist independently of generation switches. `kodos apply`
builds and activates a new system generation but does not self-update the
manager binary; the active binary is carried into new generations. Replace it
from fresh media, or use Arch `kodos selfupdate` after that target has Git and
Go available.

## 8. Troubleshooting

- Wrong/protected device: correct the config or pass `--device`.
- `blkid missing`: boot the supplied Alpine standard-based ISO.
- No network: run `--network-only`, then inspect `ip link` / `iw dev` and the
  remote SSH handoff.
- `lock_drift` or unresolved package: rerun to fetch current indexes and lock
  again; confirm the configured mirror and, for Debian, suite.
- GRUB/Secure Boot failure: disable Secure Boot and use UEFI firmware for the
  installed target.
- Custom config with target selection: remove one selector; `--config` and
  `--target` cannot be combined.
