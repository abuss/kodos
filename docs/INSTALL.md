# Kodos bare-metal install (Alpine & Arch targets)

End-to-end fresh install of a Kodos-managed system on bare metal, from a dev
host to a bootable target. Kodos supports **two distro backends**; the target's
distro is declared **once**, in the config, as `repos.base.type`:

| `repos.base.type` | backend | package source | init system |
|-------------------|---------|----------------|-------------|
| `"apk"`   | `backends/alpine.lua` | Alpine `main`+`community` (apkindex) | OpenRC |
| `"arch"`  | `backends/arch.lua`   | pacman `core`+`extra` (`desc` records) | systemd |

**Both distros install with the same command set.** `kodos install` is
distro-neutral: it wraps `apply`, and `apply`'s index/lock step branches on
`repoType` — `arch` → pacman `desc` indexes, otherwise Alpine `APKINDEX`
indexes (`apply.go:105-129`, `336-437`). ONE media launcher is staged on
BOTH sticks — `run-install.sh`, which detects the target from the payload's
`config/*-machine.lua` — and calls
`kodos install --config <machine.lua> --binary …`; the Alpine script was
migrated off the older explicit `generate.lua → lockfile.lua → kodos exec`
sequence on 2026-12-05.

The **live install host is the Alpine 3.24 standard ISO for BOTH targets.** The
install payload grafted read-only at `/kodos` carries a static `kodos` binary,
the machine config, and live-tool apks — no index snapshots (the executor
fetches them live). Nothing
package-related runs on the live stick except Alpine `apk` (host tooling only);
the target installs by extracting packages directly, never via pacman/apk.

Worked examples below:
- **Alpine target** — the reference media (`build/usb/`), standalone config.
- **Arch target** — **odin** (btrfs pool), standalone config.

> Companion READMEs (also burn onto the sticks): `build/usb/README.md` (Alpine)
> and `build/usb/README-arch.md` (Arch). This is the combined runbook.

---

## 0. What "installed" means (same for both distros)

A Kodos install builds a **read-only generation** (`/kod/generation/0`) from a
declarative Lua config: packages extracted by the executor, config files
rendered, GRUB written. `/etc` is live and mutable. After install the machine
self-manages: edit the config, `kodos apply` builds + activates generation N,
`kodos rollback` flips back. `/root` and `/home` are persistent directories,
not per-generation copies. There is no `kodos.apk`/`kodos` package and **no
self-update on Alpine**: `kodos` is a static `/usr/bin/kodos` carried into every
generation; replace it from fresh media to upgrade the manager itself. (Arch
targets additionally support `kodos selfupdate` — rebuild from git on the
target; see build/usb/README-arch.md.)

---

## 1. Pick the target, then build its media (dev host)

Both builders run from the repo root and build the `kodos` binary themselves
(`CGO_ENABLED=0 go build ./executor`). One script stages both targets,
`mkinstall-usb.sh [alpine|arch]`, feeding one shared ISO builder; only the
staged payload (the config) differs; neither ships index snapshots.

**Alpine target:**

```sh
sh build/usb/mkinstall-usb.sh /dev/sdX          # whole stick, ERASED
sh build/usb/mkinstall-iso.sh                   # ISO only -> build/usb/iso/kodos-install-<rel>.iso
STAGE_ONLY=1 sh build/usb/mkinstall-usb.sh      # inspect payload only
```

**Arch target:** runs host `pacman -Sy` once as a build-time DB **sanity
check** (the trust oracle; its output is verified, never shipped). On a
non-pacman dev host, point `ARCH_DESC_DIR` at known `desc` snapshots from a
pacman machine to skip the oracle.

```sh
sudo sh build/usb/mkinstall-usb.sh arch /dev/sdX                    # root pacman available
ARCH_DESC_DIR=/tmp/opencode/arch sh build/usb/mkinstall-usb.sh arch /dev/sdX   # no pacman host
ARCH_DESC_DIR=/tmp/opencode/arch TARGET=arch sh build/usb/mkinstall-iso.sh      # ISO only
ARCH_DESC_DIR=/tmp/opencode/arch STAGE_ONLY=1 sh build/usb/mkinstall-usb.sh arch
```

`/dev/sdX` is the **whole** USB stick (`lsblk`) — erased, and the script makes
you re-type the device name before `dd`.

`ARCH_MIRROR=...` changes only the **build-time** desc source; the target's
mirror is `repos.base.mirror` in the config. `ALPINE_REL=...` overrides the
cached Alpine ISO version.

**Payload contents (read-only at `/kodos`):**

- `bin/kodos` — the static binary; the same file lands as `/usr/bin/kodos`
  on both flows (via `kodos install --binary`).
- Alpine: `config/alpine-machine.lua` (+ `secrets.json` when shipped), `repo/x86_64/*.apk`, `run-install.sh`.
- Arch: `config/arch-machine.lua`, `repo/x86_64/*.apk` (parted/util-linux/e2fsprogs/btrfs-progs), `run-install.sh`, `arch-live-ssh.sh`.
No `indexes/`: both media lock against indexes `kodos install` fetches LIVE.

The `repo/x86_64/*.apk` live-tool apks (`parted`, `util-linux`, `e2fsprogs`,
`btrfs-progs`) equip the **Alpine live host** for the executor's storage ops;
they are never installed on the target.

---

## 2. Boot the target from the stick (both)

Isohybrid ISO: **BIOS or UEFI**.

- **Disable Secure Boot** — installed GRUB uses `grub-install --removable` (the
  unshimmed EFI fallback), which Secure Boot refuses. (UEFI-booted machines
  only: the installed system gets no BIOS bootloader.)
- Firmware boot menu (F12/F8/Esc), pick the stick.
- Alpine live logs in as **root, no password**, on the console.
- **Wired Ethernet** — the live stick won't join Wi-Fi, and the install must
  reach the distro mirror (Alpine `dl-cdn` or the Arch mirror).

---

## 3. Bring up the payload + network (on the live stick, both)

```sh
ifconfig eth0 up && udhcpc -i eth0      # or: setup-alpine (defaults, "None" for disk)
# Alpine payload:
D=$(find /media /run/media -maxdepth 4 -name run-install.sh | head -1)
# Arch payload:
D=$(find /media /run/media -maxdepth 4 -name run-install.sh | head -1)
D=${D%/*}; cp -a "$D" /root/kodos
```

The live auto-mounts its boot media (`/media/<devname>` on a stick,
`/media/cdrom` for CD/VM) — no manual `mount`.

Arch media can bring up live SSH for remote driving:

```sh
sh /root/kodos/arch-live-ssh.sh     # root/abuss, PermitRootLogin yes (throwaway LAN stick)
```

`run-install.sh` starts this automatically on the Arch target unless
`SKIP_SSHD=1`. (The Alpine flow does not auto-start sshd; run `apk add
openssh` + `sshd` by hand if needed.)

---

## 4. Configure the machine

Check **every time**:

- **the disk**: `storage.devices.disk0.device = "/dev/sda"` — the machine's real
  disk, **never** the USB stick (~small in `/proc/partitions`; the installer
  double-checks and refuses). Identify disks with `cat /proc/partitions` on the
  live (`lsblk` isn't there until the installer installs util-linux).
  `--device /dev/sdX` overrides for one run.
- **`system.host_name`**.
- **`repos.base.type` + mirror** — this is the distro switch (`"apk"` vs
  `"arch"`). Alpine base default `https://dl-cdn.alpinelinux.org/alpine/v3.24`;
  Arch base default `https://mirror.rackspace.com/archlinux` (`core`+`extra`).

Both flows assemble the config the **same way**: one self-contained FILE fed
to the first-class `kodos install` command.

### 4a. Alpine target — standalone config

`build/usb/config/alpine-machine.lua` is one self-contained `return { ... }`
(`repos.base.type="apk"`, the gpt+esp/root/home/swap layout, users, and
`files`: the `/etc/machine-id` declaration — Alpine has no backend
auto-emit — the mkinitfs kms-trim, plus the day-2 config embed with its
sibling beside it). `run-install.sh` is a thin launcher (finds the payload,
equips the live host's tools, handles the secrets prompt, refuses the stick
it booted from) and calls:

```
kodos install --config alpine-machine.lua --binary <payload kodos> --root /mnt/kodos-target [flags]
```

There is no embedded base profile anymore: the binary ships only the Lua
toolchain. The full eszkoz desktop tree lives in `example/eszkoz/` and is
used as an ordinary config (`kodos install --config example/eszkoz/system.lua`
— modular `system.lua` + `modules/` + `packages/`, or the monolithic
`configuration.lua`; its parts resolve from the config's own directory).

### 4b. Arch target — standalone monolithic config

`build/usb/arch-config/arch-machine.lua` is one self-contained `return { ... }`
(no layer over the Alpine base). `run-install.sh` calls the first-class
command:

```
kodos install --config arch-machine.lua --binary <payload kodos> --root /mnt/kodos-target [flags]
```

### 4c. Storage layouts (either distro)

**ext4 (reference `arch-machine.lua` / Alpine base):** GPT + ESP + fixed root +
`/home` at `100%` + swap:

```lua
storage = { devices = { disk0 = {
    device = "/dev/sda", type = "gpt", efi = true,
    partitions = {
        { name="boot",  size="512MB", type="esp",        filesystem="vfat", mountpoint="/boot", check=false },
        { name="root",  size="32GB",  type="linux",      filesystem="ext4", mountpoint="/" },
        { name="home",  size="100%",  type="linux",      filesystem="ext4", mountpoint="/home", options="noatime" },
        { name="swap",  size="8GB",   type="linux-swap", filesystem="swap" },
    },
}}}
```

(`100%` = remaining; fixed sizes after it are deducted. The Alpine base profile
fixed parts are 512MB + 32GB + 8GB ≈ 41GB, so the Alpine target disk must be
≥ ~42GB unless you adjust them.)

**btrfs pool (odin):** one pool, `@` (root; `/kod` lives inside) + `@home`, no
fixed root-vs-home wall. `root` is `100%` and **last** so the pool takes the
whole remainder:

```lua
storage = { devices = { disk0 = {
    device = "/dev/sda", type = "gpt", efi = true,
    partitions = {
        { name="boot", size="512MB", type="esp", filesystem="vfat", mountpoint="/boot", check=false },
        { name="swap", size="8GB",   type="linux-swap", filesystem="swap" },   -- hibernation
        { name="root", size="100%",  type="linux", filesystem="btrfs", mountpoint="/",
          options="compress=zstd,noatime", subvol="@",
          subvolumes = { { name="@home", mountpoint="/home", options="compress=zstd,noatime" } } },
    },
}}}
```

The Alpine live host needs the btrfs **kernel driver** (userspace `mkfs.btrfs`
is not enough); `run-install.sh` apks the `linux-<variant>` module package
matching `uname -r` if `modprobe btrfs` fails, and adds `btrfs-progs`.

### 4d. Auto vs declared: machine-id and config.lua (backend-dependent)

| | Alpine (`apk`) | Arch (`arch`) |
|---|---|---|
| `/etc/machine-id` | **declared** by the config/base (no backend auto-emit) | **auto-emitted** by the backend (`arch.lua M.auto_machine_id`); config-declared wins. The executor keeps the target's existing valid 32-hex id, else `crypto/rand` 16-byte hex (`{MACHINE_ID}` resolved at apply time) |
| `/etc/kodos/config.lua` | **auto-staged** by `kodos install` (single FILE config). `alpine-machine.lua` also self-ships its own `files` embed: `/etc/kodos/config.lua` + the sibling `/etc/kodos/alpine-machine.lua` its `sibling()` calls read on day 2 | **auto-staged** by `kodos install` (single FILE config). Layered/DIR configs still embed their own |

So: machine-id auto-emit is a **backend** fact — omit it on Arch, declare it on
Alpine. config.lua auto-stage is a **command** fact — `kodos install` stages a
single-FILE config for either distro; a layered/DIR config embeds its own.

### 4e. Passwords / secrets (both)

Never in the config. Either let the installer prompt (root password → hashed
with `openssl passwd -6`, written to a 0600 `secrets.json`; empty password =
account **locked**, not passwordless), or ship `config/secrets.json` beside the
config:

```json
{ "users.root.hashed_password": "...", "users.abuss.hashed_password": "..." }
```

The installer reads it automatically and stages it into the target at
`/etc/kodos/secrets.json` (0600). Wi-Fi for the installed machine: add a
NetworkManager `connections` entry with `psk = { secret = "wifi.x.psk" }` and
put that psk in the same secrets.json.

---

## 5. Install

### Alpine target

```sh
sh /root/kodos/run-install.sh --dry-run     # prints the plan, writes nothing
sh /root/kodos/run-install.sh               # type `yes`, then install
```

`run-install.sh` is a thin launcher: it finds/copies the payload, equips the
Alpine LIVE HOST (parted/mkfs/lsblk/btrfs-progs via apk — host tools only,
never the target), prompts for passwords into `config/secrets.json`, then
`exec`s the first-class `kodos install --config <payload config> --binary
<payload kodos>`. The index fetch, generate→lock→exec sequence, disk guards,
confirmation and binary seeding all happen INSIDE `kodos install` (it fetches
the apk indexes LIVE from the mirror; the media ships no snapshots).
Supports `--dry-run --yes --force-wipe --device /dev/sdX`.

> The same `kodos install` command works directly on any Alpine host:
> `kodos install --config <alpine.lua> --binary <kodos>` drives the apk
> backend through `apply`. `run-install.sh` only adds what booted media
> must do itself (payload copy, live-host packages, password prompt).

### Arch target

```sh
sh /root/kodos/run-install.sh --dry-run
sh /root/kodos/run-install.sh          # type `yes`; add --force-wipe for foreign tables
```

`run-install.sh` is a thin launcher (finds the payload, equips the live
host incl. the btrfs kernel module, starts live sshd, prompts secrets) that runs
`kodos install --config ... --binary ... --root ... "$@"`. Install command
surface:

| Flag | Meaning |
|------|---------|
| `--config DIR\|FILE.lua` | machine config; a DIR resolves to `DIR/config.lua` + layers |
| `[layer.lua ...]` | positional extra config layers |
| `--device /dev/sdX` | retarget `disk0.device` for one run |
| `--root DIR` | scratch mount root for the target (default `/mnt/kodos-target`) |
| `--binary PATH` | file to install as the target's `/usr/bin/kodos` |
| `--apk PATH` | apk binary for live-host tool staging (default `apk`) |
| `--yes` | skip the confirmation |
| `--force-wipe` | clear the table + every FS signature first (see below) |
| `--dry-run` | generate + lock + plan; write nothing |

### Partition-table safety (both)

The flow never rewrites a table it did not write. A disk whose table isn't
exactly the config's layout (wrong count, or partitions not named
`boot`/`root`/`home`/`swap`) is **refused**; a disk whose own partition is
mounted or is active swap is refused outright (protects the stick you booted
from). A kodos table that already matches is kept and its filesystems
fsck-repaired, not reformatted — fix the config and re-run. To install over a
foreign/half-done table add **`--force-wipe`**: it clears the table and every
filesystem signature before writing the layout, and the confirmation then makes
you **type the device path** instead of `yes`. Only installers can wipe; a day-2
`kodos apply` never carries `--force-wipe`.

### Lock drift (both)

Rolling mirrors move. Arch: if the mirror drops a pinned filename, the executor
retries it on `archive.archlinux.org` and still verifies SHA256; the live
installer also refreshes the desc/index before locking. If both fail, rebuild
media on a pacman host — the lock is fail-closed by design.

---

## 6. First boot + checks (both)

```sh
reboot          # pull the stick; GRUB entry "Kodos generation 0" boots
```

```sh
kodos status                    # GENERATION 0 + package count
ls /kod/generation
ls -l /usr/bin/kodos /etc/kodos/secrets.json /etc/kodos/config.lua
# Alpine: uname -r = linux-lts version; ls -l /kod/generation/0/boot/initramfs-lts ≈ 20-30MB
# Arch:   systemctl status NetworkManager ssh
kodos rollback && kodos status  # those files must survive a generation flip
```

---

## 7. Day-2 self-management (both)

```sh
vi /etc/kodos/config.lua
kodos apply            # Alpine: re-lock vs live main/community; Arch: fetch live core/extra over HTTPS
kodos status
kodos rollback
```

- **No self-update.** `kodos apply` rebuilds the *system* generation, not
  `/usr/bin/kodos`; apply carries the active binary into every new generation.
- Arch package fetch verifies SHA256 and falls back to `archive.archlinux.org`.
  Current builds embed the Mozilla CA set, so HTTPS mirrors validate without an
  on-disk bundle (older Arch binaries predating that fix fail with a TLS `x509`
  error → replace the binary from fresh media).
- Unchanged config → `+0/-0 packages` (a no-op until you edit something).

---

## 8. Quick worked recaps

**Alpine target** (reference media):
```sh
sh build/usb/mkinstall-usb.sh /dev/sdX
# on stick:
ifconfig eth0 up && udhcpc -i eth0
D=$(find /media /run/media -maxdepth 4 -name run-install.sh | head -1); cp -a "${D%/*}" /root/kodos
vi /root/kodos/config/alpine-machine.lua   # host_name + the /dev/sdX line
sh /root/kodos/run-install.sh --dry-run
sh /root/kodos/run-install.sh
# reboot -> kodos status
```

**Arch target (odin, btrfs):**
```sh
ARCH_DESC_DIR=/tmp/opencode/arch sh build/usb/mkinstall-usb.sh arch /dev/sdX
# on stick:
ifconfig eth0 up && udhcpc -i eth0
D=$(find /media /run/media -maxdepth 4 -name run-install.sh | head -1); cp -a "${D%/*}" /root/kodos
sh /root/kodos/arch-live-ssh.sh
# config: btrfs @/@home pool, disk0.device = the SATA SSD (/dev/sda),
#         host_name odin, sshd password auth on. (Arch: machine-id + single-file
#         config.lua can be omitted — both auto.)
sh /root/kodos/run-install.sh --dry-run
sh /root/kodos/run-install.sh          # --force-wipe if a foreign table is on the disk
# reboot -> kodos status (gen 0); kodos apply now resolves /etc/kodos/config.lua
```

---

## 9. Troubleshooting

Full lists in `build/usb/README.md` and `build/usb/README-arch.md`. Common to
both:

- `... is the USB stick this script runs from` / `$DEV is not a block device` —
  wrong disk in the config; pick the machine's own disk (`cat /proc/partitions`)
  or pass `--device`.
- `ERROR: blkid missing` — you booted something that is **not** the Alpine
  standard stick.
- No network — `ip link` then `udhcpc -i <iface>`; the install needs the mirror.
- `lock_drift` / unresolved package — stale index; refresh (Alpine refreshes
  automatically on current media) or rebuild media.
- Boot stops at GRUB / `start_image() ... LOAD_ERROR` — Secure Boot still on,
  GRUB on a non-removable path, or the initramfs is too big for the firmware
  (drop `kms` on Alpine / trim modules).
