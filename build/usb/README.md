# Kodos unified install USB / ISO

One Alpine-live ISO installs an Alpine, Arch, or Debian target. The ISO carries
a static `kodos` binary, live installer tools, and three staged machine configs
at `/kodos/config`; the target distro is selected at install time. Package
indexes are fetched live, not embedded in the media.

## 1. Build (dev host)

Requirements: `go`, `curl`, `tar`, and `xorriso`. Run from the repository root:

```sh
sh build/usb/mkinstall-iso.sh       # -> build/usb/iso/kodos-install-<rel>.iso
sudo sh build/usb/mkinstall-usb.sh /dev/sdX
STAGE_ONLY=1 sh build/usb/mkinstall-usb.sh
```

`/dev/sdX` is the **whole** USB device; writing it destroys all data and requires
typing the device path again. `STAGE_ONLY=1` only inspects the unified payload.
The ISO is also suitable for VM/CD media and ISO-only writers.

All three configs are staged by the same build. Legacy leading `alpine` or
`arch` builder arguments are ignored; rebuilds are not distro-specific.

## 2. Boot the target

The ISO is isohybrid and boots on BIOS or UEFI firmware. Disable Secure Boot:
the installed system uses the unshimmed GRUB EFI fallback path. Select the USB
or virtual CD in the firmware boot menu. Alpine logs in as `root` without a
password.

The installed target also requires UEFI today; booting the live ISO under legacy
BIOS does not install a BIOS bootloader. The target needs network access to its
configured package mirror.

## 3. Copy and connect the live payload

```sh
D=$(find /media /run/media -maxdepth 4 -name run-install.sh | head -1)
cp -a "${D%/*}" /root/kodos
```

Use `cat /proc/partitions` to identify the target disk. Never select the small
live-media device. The copied payload is writable; `/kodos` on the ISO is not.

The launcher automatically tries carrier-active Ethernet, then Wi-Fi. Wi-Fi
prompts for an SSID and passphrase and keeps the temporary credentials only on
the live system. `--dry-run` skips network setup.

For a config stored elsewhere, connect and start remote handoff without
installing:

```sh
sh /root/kodos/run-install.sh --network-only
# On another host:
scp -r machine-config/ root@<live-ip>:/root/machine-config/
sh /root/kodos/run-install.sh --config /root/machine-config/config.lua
```

`--network-only` brings up networking and live SSH, then exits. Authenticate with
a temporary root password, `LIVE_SSH_AUTHORIZED_KEY`, or
`LIVE_SSH_AUTHORIZED_KEY_FILE`.

## 4. Select and check a config

Select a staged target explicitly:

```sh
sh /root/kodos/run-install.sh --target alpine --dry-run
sh /root/kodos/run-install.sh --target arch --dry-run
sh /root/kodos/run-install.sh --target deb --dry-run
```

These select, respectively:

- `config/alpine-machine.lua`
- `config/arch-machine.lua`
- `config/debian-machine.lua`

With a terminal and no selector, the launcher prompts for Alpine, Arch, or
Debian. Use `--config FILE.lua` instead for a custom or remotely transferred
config. **`--config` and `--target` cannot be combined.** The selected config's
`repos.base.type` remains authoritative for backend setup.

Before installing, check:

- `storage.devices.disk0.device`: the target disk, not the live medium;
- `system.host_name`;
- `repos.base.type` and mirror; Debian also requires `repos.base.suite`;
- partition sizes and any account, network, service, or secret settings.

The staged defaults use GPT, a 512MB ESP, 32GB root, remaining space for home,
and 8GB swap. Adjust them for the actual disk. `--device /dev/sdX` overrides the
configured disk for one run.

Passwords belong in the selected config's sibling `secrets.json`, never in the
Lua config:

```json
{"users.root.hashed_password":"...","users.abuss.hashed_password":"..."}
```

The launcher prompts for a root password when needed; an empty entry leaves the
account locked. Secrets are copied to `/etc/kodos/secrets.json` with mode 0600.

## 5. Dry-run and install

```sh
sh /root/kodos/run-install.sh --target <alpine|arch|deb> --dry-run
sh /root/kodos/run-install.sh --target <alpine|arch|deb>
```

Or replace `--target ...` with `--config /path/to/config.lua`. The installer
passes normal install flags such as `--device`, `--yes`, `--force-wipe`, and
`--dry-run` to `kodos install`. A dry-run generates and locks the full action
plan without writing the target; a real run partitions, formats, mounts,
extracts packages, writes generation 0 and GRUB, and seeds the static manager
binary.

The existing-table guard refuses foreign or half-finished layouts and protects
mounted/swap-active disks. A matching Kodos table is reused and repaired. Use
`--force-wipe` only when intentional: it clears the table and filesystem
signatures, and confirmation requires the device path rather than `yes`.

## 6. First boot and later changes

```sh
reboot                         # remove the install media
kodos status
ls /kod/generation
ls -l /usr/bin/kodos /etc/kodos/secrets.json /etc/kodos/config.lua
```

Edit `/etc/kodos/config.lua`, then use `kodos apply`; `kodos rollback` activates
an earlier generation. The manager is carried between generations as a static
binary. Arch-specific details are in `README-arch.md`; Debian constraints are
in `README-deb.md`.

## Troubleshooting

- Wrong or protected disk: correct `storage.devices.disk0.device` or pass
  `--device`.
- No network: check `ip link`; run `--network-only` to prepare remote access.
- `blkid missing`: the target did not boot the supplied Alpine live ISO.
- Mirror or `lock_drift` error: retry so the live index fetch re-locks current
  package versions.
- Boot stops at GRUB or Secure Boot rejects it: disable Secure Boot and verify
  the target booted the installer in UEFI mode.
