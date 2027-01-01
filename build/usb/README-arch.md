# Arch target notes

The Arch target uses the same unified ISO and launcher documented in
`README.md`. Do not build an Arch-specific ISO. Select the staged config at
install time:

```sh
sh /root/kodos/run-install.sh --target arch --dry-run
sh /root/kodos/run-install.sh --target arch
```

This selects `config/arch-machine.lua`; use `--config /path/to/config.lua` instead
for a custom config. Do not combine `--config` with `--target`.

## Config checks

- `storage.devices.disk0.device` names the real target disk.
- `system.host_name` is correct.
- `repos.base.type` is `arch`, and `repos.base.mirror` points to a reachable
  Arch mirror. The staged config uses `core` and `extra`.
- The mkinitcpio config omits `autodetect`, so initramfs modules describe the
target rather than the live build host.

## Build and network behavior

The live host is still Alpine. The payload's APKs provide partitioning and
filesystem tools; a current live kernel module is added only when the selected
config needs btrfs. Package databases are fetched live from the configured
Arch mirror during lock generation. Pacman is not a runtime target installer,
and no Arch index snapshots are shipped.

For remote config transfer, use the common handoff:

```sh
sh /root/kodos/run-install.sh --network-only
scp -r machine-config/ root@<live-ip>:/root/machine-config/
sh /root/kodos/run-install.sh --config /root/machine-config/config.lua
```

`--network-only` brings up Ethernet or Wi-Fi and SSH. `SKIP_SSHD=1` can suppress
SSH during a normal run.

## Install and first boot

```sh
sh /root/kodos/run-install.sh --target arch --dry-run
sh /root/kodos/run-install.sh --target arch
reboot
kodos status
systemctl status NetworkManager ssh
```

The install uses UEFI GRUB with the unshimmed fallback path, so Secure Boot must
remain off. A real install partitions and formats the disk, locks against live
`core`/`extra` indexes, renders generation 0, and writes the static manager and
secrets sidecar. Use `--force-wipe` only for a deliberately replaced foreign
partition table.

Arch package downloads verify SHA256 and retry a vanished pinned file from
`archive.archlinux.org`. If the archive also fails, rerun: the installer fetches
fresh indexes and re-locks. For slow downloads, one run may use
`KODOS_PKG_FETCH_TIMEOUT=45m`.

On the target, keep `ca-certificates` in the config as the HTTPS-mirror
prerequisite: `kodos apply` fetches the configured live indexes and builds a new
generation. Arch also supports `kodos selfupdate` after Git and Go are available
on the target; otherwise replace `/usr/bin/kodos` from fresh media.
The active binary is carried into later generations and rollbacks.

## Troubleshooting

- `x509: certificate signed by unknown authority`: replace an old binary from
  fresh media; current builds embed the CA set.
- `fetch ...: HTTP 404`: retry the automatic archive fallback or rerun to
  re-lock.
- No network: use `ip link` / `iw dev`; the install requires the Arch mirror.
- GRUB stops at boot: verify Secure Boot is off and the install used UEFI.
- Serial boot needs the staged `console=ttyS0,115200 console=tty0` arguments.
