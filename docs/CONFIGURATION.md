# Configuring a system with kodos

A kodos config is a plain Lua table that returns the machine's desired
state. The binary never embeds it: `kodos apply` reads the config, generates
an action stream, locks every package to an exact version, stamps an
immutable generation under `/kod`, and activates it — rollback is a symlink
flip. This guide walks the config tree; the runnable reference is
`example/eszkoz/` (Alpine) and the real hosts are `hosts/new/eszkoz/`.

## Running a config

    kodos apply [DIR|FILE.lua] [layer.lua ...] [--root DIR] [--dry-run]
    kodos install --config FILE.lua --device /dev/sdX [--dry-run]

`apply` with no argument uses `/etc/kodos/config.lua`; a directory
argument resolves to `DIR/config.lua`, a file argument is itself. Extra
arguments are **layers**, merged over the base in order (see
[Layering](#layering)). `--dry-run` prints the action stream without
touching the machine — the first thing to run on a new config.

## Layout

Two equivalent forms (the equivalence suite keeps the example's copies
identical):

- **Modular** — an entry file assembling `require`d parts:

        mymachine/
          system.lua        entry: assembles the table below
          modules/          users.lua, services.lua, filesystems.lua, ...
          packages/         package lists by category (export a flat .all)
          home.lua          per-user environment seed (kodos user apply)
          layers/           machine/user overlays (see Layering)

- **Monolithic** — one `configuration.lua` returning the whole table.

Modular entries make their siblings importable by prepending their own
directory to `package.path` (see the top of `example/eszkoz/system.lua`),
so `require("modules.users")` works from any loader.

## Helpers

The kodos Lua runtime injects four helpers (a bare host `lua` gets them via
`require("kodos")`):

- `base("git", "vim", ...)` — tagged base-repo packages
  (`{repo="base", name="git"}`)
- `aur("pkg", ...)` — AUR packages (Arch only; needs `repos.aur`)
- `flatpak("org.gimp.GIMP", ...)` — Flathub apps (needs `repos.flatpak`)
- `extend(a, b, ...)` — concatenate package lists (additive merging)

Each helper returns a package LIST; combine lists with `extend`.
Everywhere a package list is accepted, entries must be tagged — a bare
string is a schema error.

## The table

### Required sections

    repos = {
        base = {                       -- the distro is declared ONCE, here
            type = "apk",              -- "apk" (Alpine) | "arch" (Arch)
            mirror = "https://dl-cdn.alpinelinux.org/alpine/v3.24",
            branches = { "main", "community" },
        },
    },

`repos.base.type` picks the backend (packages, units, init system). Add
`flatpak`/`aur` repo entries to unlock those helpers.

    boot = {
        bootloader = { type = "grub", efi = true, timeout = 10 },
        kernel = {
            variant = "lts",           -- neutral variant; absent = distro default
            modules = { "virtio_pci" },
            arguments = { "iommu=pt" },
        },
    },

    storage = {
        devices = {
            disk0 = {
                device = "/dev/vda", type = "gpt", efi = true,
                partitions = {
                    { name = "boot", size = "512MB", type = "esp",
                      filesystem = "vfat", mountpoint = "/boot" },
                    { name = "root", size = "100%", type = "linux",
                      filesystem = "ext4", mountpoint = "/" },
                },
            },
        },
        mounts = {
            { source = "server:/exports/archive", type = "nfs",
              mountpoint = "/mnt/archive", options = "ro,vers=4" },
            { source = "//files/share", type = "cifs",
              mountpoint = "/mnt/share", options = "vers=3.0" },
        },
    },

Filesystems: ext4, btrfs, vfat, swap. btrfs subvolumes: `subvol = "@"`
(the partition mounts from that subvolume) and/or `subvolumes =
{ { name = "@home", mountpoint = "/home" } }` (extra mounts of the same
partition). Sizes: absolute (`"8GB"`) or `"100%"` for the remainder.

`storage.mounts` is optional and supports remote `nfs` and `cifs` mounts.
Each entry requires a nonempty, whitespace-free `source`, an absolute,
whitespace-free `mountpoint`, and `type = "nfs"` or `"cifs"`; `options` is
optional. Kodos renders these entries into its managed `/etc/fstab` in
mountpoint/source order. It preserves and deduplicates declared options,
uses `defaults` when `options` is absent, and adds `_netdev,nofail`. For
example, the NFS entry above renders as:

    server:/exports/archive	/mnt/archive	nfs	ro,vers=4,_netdev,nofail	0	0

Network mounts are fstab-only: `kodos apply` does not attempt to mount an
unreachable server. Install the required NFS/CIFS client packages in
`packages` as appropriate for the distro. Credentials-file management and
systemd automount units are not synthesized by this v1 configuration.

    generations = {
        storage = "store",   -- package store + symlink generations
        root = "/kod",       -- /kod/store, /kod/generation, ...
        keep = 5,            -- generations retained (>= 1)
    },

    system = {
        host_name = "mymachine",
        locale = { default = "en_US.UTF-8" },
        timezone = "America/Edmonton",          -- executor adds tzdata
        keyboard_layout = { layout = "us" },
        console_keymap = "us",
        serial_console = false,
    },

### Optional sections

**Packages** — top-level flat tagged list:

    packages = extend(base("git"), base("htop")),

**Services** — NixOS-style; `enable` is required per service, unknown
keys must be scalars (they become settings values). Service names map to
backend registry entries (packages + unit); an unknown key is an escape
hatch: key = unit name.

    services = {
        ssh = { enable = true, permit_root_login = false },
        networkmanager = {
            enable = true,
            connections = {
                home = { type = "wifi", ssid = "homecloud",
                         psk = { secret = "wifi.home.psk" } },
                work = { type = "ethernet",
                         match = { name = "eth0" },
                         ipv4 = { addresses = { "10.0.0.5/24" },
                                  gateway = "10.0.0.1",
                                  dns = { "1.1.1.1" },
                                  domains = { "lab" } } },
            },
        },
    },

Connections are NetworkManager profiles: wifi requires a `psk` secret
reference (a literal string is a schema error — raw secrets are
inexpressible). Without an `ipv4`/`ipv6` block the family is DHCP; a block
switches it to static (`addresses` required, `gateway`/`dns`/`domains`
optional). `match = { name = ... }` or `{ mac = ... }` binds the profile
to a device. Connections only work under an enabled `networkmanager`
service — validate enforces both.

**Users** — accounts plus a per-user environment seed:

    users = {
        abuss = {
            name = "abuss", group = "users",
            shell = "/bin/bash",           -- name its package in system packages
            environment = {               -- seed for `kodos user apply`
                packages = base("bat"),
                files = { gitconfig = { path = ".gitconfig",
                            content = "[user]\n\tname = abuss\n" } },
            },
        },
    },

The environment seed merges with the user's own `~/.config/kodos/config.lua`
(the user config accepts only `packages`, `files`, `fetch`, `repos`,
`config`, `artifacts` — see the root README). Environment packages are NOT
installed by system `apply`; the user level owns them.

**Files** — managed single-file writes (generic `write_file` actions):

    files = {
        motd = { path = "/etc/motd", content = "welcome\n", mode = "0644" },
        -- src names a file relative to the declaring layer; bytes ship
        -- base64 through the IR, so binary payloads survive
    },

`path` must be target-root-absolute; `mode` is an octal string; exactly
one of `content` or `src`. Note `/etc/hosts` and `/etc/os-release` are
managed by kodos itself (see below) — a `files` entry for them overrides
the managed content.

**Identity extras** — in `system`:

- `host_entries = { ["192.168.50.2"] = { "nas.local", "nas" } }` — extra
  `/etc/hosts` lines (the localhost baseline is always written).
- `os_pretty_name` / `os_id` — override `/etc/os-release` (whole-file
  replacement when declared; unset = distro default untouched).

**Desktop** — display manager + enabled desktops (backend-owned package
sets): `desktop = { display_manager = "gdm", desktops = { gnome = {
enable = true } } }`.

**Local repositories** — `repositories = { myrepo = { url =
"file:///srv/repo", src = "/srv/repo" } }` (last-write-wins per name).

**Artifacts** — user-vouched, sha256-pinned binaries: a home for
self-built tools (`install_artifacts`, beside `install_packages`):

    artifacts = {
        { name = "mytool", src = "~/build/mytool",
          sha256 = "3a6f...64 hex..." },
        { name = "corp-agent", src = "https://ci.example.com/agent",
          sha256 = "9b2c...64 hex...", version = "1.4.2" },
    },

`sha256` is mandatory and IS the version: the store dir and lock pin use
the declared `version` label when present, else `sha-` + the first 12
hex chars. `src` must be an `https://` URL, an absolute path, or `~/...`
(a relative path is a validation error). The name must not collide with
any package name — both would be pins in one map. Bytes stream through
sha256 verification BEFORE landing: a mismatch or unreachable src aborts
the apply with no store residue. A declared entry is a store hit — never
refetched, even when the source changed underneath; to refresh, change
the sha256 or delete the store entry (the documented AUR escape). The
same section works in the user config, where artifacts land in
`~/.local/usr/bin` (pins print as `pin name ver [artifact]`).

Instead of `src`, an entry may name a GitHub release asset with `git`;
`repo` carries the host as an explicit `github:` scheme prefix (only
`github:` exists for now — anything else is a validation error), and
`sha256` then pins the ARCHIVE bytes — the number the release's
`checksums.txt` publishes for that asset:

    artifacts = {
        { name = "platypus",
          git = { repo = "github:abuss/platypus",
                  tag = "v0.2.1", asset = "platypus_Linux_x86_64.tar.gz" },
          sha256 = "e8a8...64 hex..." },
    },

The archive is verified before anything lands, then one regular-file
entry is extracted into the same store contract (`usr/bin/<name>`,
0755). By default that entry is the archive-root file named exactly
`<name>`; `path = "sub/dir/tool"` selects a nested entry instead. Only
`.tar.gz`/`.tgz` extract; any other asset stages raw. Omitting BOTH
`tag` and `sha256` opts into resolving GitHub's latest release at apply
time: it prints a loud `UNPINNED` warning — the pin freezes at fetch
(store entries are never refetched) and nothing rolls it yet until
#103 lands — so omit them only on purpose. Release pins print as
`pin name tag [github]`.

## Reproducible applies (lockfile)

`<root>/kod/lock.json` is the whole opt-in: no config key exists, the
file's presence IS the switch. With it, `kodos apply` rolls forward
strictly — no index fetch, no solver: the lock IS the closure and the
apply reproduces its pins exactly. Any drift (config asks for a name the
lock lacks, the lock holds a pin the config no longer requests, or a pin
no longer matches) fails closed with one remediation: `kodos lock update`.
Artifacts ride along — a locked re-apply whose stanza has its own-badge
pin and store entry skips re-fetch and its `UNPINNED` warning entirely.

    kodos lock record [-root DIR]   # stamp the CURRENT generation's closure
    kodos lock update [-root DIR]   # deliberate full re-resolve (installs nothing)
    kodos lock unlock [-root DIR]   # back to live resolve

    $ sudo kodos lock record
    lock: recorded gen 7, 486 pins

    $ sudo kodos lock update
    lock: +2 added, -1 removed, ~3 changed (487 pins)
      added: broot fzf
      removed: nano
      changed: glibc musl

    $ sudo kodos lock unlock
    lock: removed /kod/lock.json

Lock consumption is arch-only for now: an apk host that carries a lock
file fails closed rather than silently falling back to live resolve.

On a store-empty machine a locked apply can still rebuild: when the
mirror and per-package archive rungs miss, fetches replay from ALA's
dated repo snapshots (`archive.archlinux.org/repos/YYYY/MM/DD/`) — the
lock's `archive_date` (written by `lock update`/`lock record`, falling
back to `recorded_at`'s date) walked back up to 7 days. The lock's
sha256 pins remain the only trust anchor; a dated fetch that mismatches
fails closed like any other rung. AUR/artifact pins stay store-cache-only
(nothing preserves old AUR builds).

Deferred: apk lock consumption and user-level locks.

## Layering

Layers are ordinary config tables merged over the base with these rules
(`resolve.deep_merge`):

- **arrays are appended** (`packages`, kernel arguments, partitions lists),
- **dicts merge by key** (`services.<name>`, `users.<name>`,
  `storage.devices.<disk>` — same key extends, never duplicates),
- **scalars override** (`boot.bootloader.timeout = 3`),
- **disable NixOS-style**: `services.printing = { enable = false }`.

A layer only needs the delta:

    -- layers/machine.lua
    return {
        boot = { bootloader = { timeout = 3 } },
        services = {
            printing = { enable = false },
            networkmanager = { connections = {
                home = { type = "wifi", ssid = "homecloud",
                         psk = { secret = "wifi.home.psk" } } } },
        },
        users = { abuss = { shell = "/bin/bash" } },
    }

    kodos apply mymachine/system.lua layers/machine.lua layers/user.lua

Caveat: a layer that declares `connections` must rely on the base (or
itself) enabling the `networkmanager` service — connections under a
disabled or wrongly-named service are a validate error.

## Secrets

Raw secrets are inexpressible in config and never reach the IR. Config
carries references only: `psk = { secret = "wifi.home.psk" }`. The
executor resolves dotted keys from a mode-0600 JSON store passed with
`--secrets FILE` (by default `secrets.json` beside the config):

    { "wifi.home.psk": "correct horse battery staple" }

## Validation

The schema is strict and fail-closed: unknown keys, wrong types, missing
required fields, bare package strings, literal psks, and the networking
guards above all error at generate time — `kodos apply --dry-run` is the
cheap way to check a config before committing to it. Configs are validated
in CI by the Lua suites (`executor/lua/test-validate.lua` seeds typos and
asserts they are caught).

## Where to look

- `example/eszkoz/` — full Alpine profile, modular + monolithic forms;
  `example/eszkoz/README.md` documents its keys in depth
- `example/odin/`, `hosts/new/eszkoz/` — real host configs
- `example/user/config.lua` — the user-level config
- `executor/lua/validate.lua` — the schema itself (authoritative)
- `example/eszkoz/IR.md` — the action stream kodos generates
- `docs/INSTALL.md` — bare-metal install runbook