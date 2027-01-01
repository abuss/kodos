# Debian target notes

The Debian target uses the same unified Alpine-live ISO documented in
`README.md`. Select the staged Debian config at install time:

```sh
sh /root/kodos/run-install.sh --target deb --dry-run
sh /root/kodos/run-install.sh --target deb
```

`--target deb` selects `config/debian-machine.lua`. For an external config use
`--config /path/to/config.lua`; `--config` and `--target` are mutually exclusive.
A Debian target remains identified by `repos.base.type = "deb"`, not by the
filename alone.

## Repository and v1 scope

The staged config uses:

- mirror `https://deb.debian.org/debian`;
- suite `testing`;
- components `main`, `contrib`, `non-free`, and `non-free-firmware`;
- Debian's `linux-image-amd64` kernel package;
- UEFI GRUB and an x86_64/amd64 target.

Debian v1 is **amd64 only** and uses a required suite name. Package indexes and
packages are fetched remotely during install; local Debian mirrors/index paths
are not supported in this v1 flow. The live ISO remains Alpine and never runs
apt or dpkg as the target installer. The executor extracts and assembles the
deb packages directly. A separate Debian live ISO is not part of this design.

## Live tools and network

The Alpine live payload provides partitioning, filesystem, and networking tools.
The Debian ext4 profile does not use the Arch-only btrfs preparation path. The
target needs working network access to the Debian mirror; the launcher tries
Ethernet first, then prompts for Wi-Fi.

For remote config transfer:

```sh
sh /root/kodos/run-install.sh --network-only
# From another host:
scp -r machine-config/ root@<live-ip>:/root/machine-config/
sh /root/kodos/run-install.sh --config /root/machine-config/config.lua
```

`--network-only` starts live SSH without selecting a target or invoking the
installer. Use an authorized key or a temporary password for that live session.

## Check the config before install

Review the copied `debian-machine.lua` every time:

- set `storage.devices.disk0.device` to the real target disk, never the USB/CD;
- adjust the 512MB ESP, 32GB root, remaining home, and 8GB swap if needed;
- confirm `system.host_name`;
- retain or deliberately change `repos.base.mirror`, `suite`, and `components`;
- check NetworkManager, SSH, users, locale, keyboard, and timezone;
- retain `boot.bootloader.efi = true` and disable Secure Boot on the target;
- keep account hashes in the sibling `secrets.json`, not in the Lua file.

`--device /dev/sdX` can override the configured disk for one run. `/dev/sdX`
must be a whole target disk with enough space for the selected layout.

## Dry-run and install

```sh
sh /root/kodos/run-install.sh --target deb --dry-run
sh /root/kodos/run-install.sh --target deb
```

The dry-run must fetch the testing indexes, print the resolved packages and the
Debian/testing repository line, and generate GRUB and package actions without
writing to the target. It must not execute apt or dpkg on the live host.

The real run performs the common partition and generation flow, then installs
the static `/usr/bin/kodos`. After reboot, verify:

```sh
kodos status
ls -l /usr/bin/kodos /etc/kodos/config.lua /etc/kodos/secrets.json
uname -m                         # x86_64
systemctl status NetworkManager ssh
```

Add `--force-wipe` only when intentionally replacing a foreign partition table;
the confirmation requires the device path. On day 2, edit
`/etc/kodos/config.lua`, run a dry `kodos apply`, then `kodos apply`.

## Current limitations

- amd64/x86_64 only;
- remote Debian package indexes only (including no v1 local-index mode);
- `suite` is required;
- UEFI GRUB only, with Secure Boot disabled;
- no separate Debian live image or target package-manager handoff;
- rolling `testing` package sets require live re-locking when the mirror moves.
