# Generic package hook/scriptlet replay (Arch), and user-level replay

Closes #81 (replay items only; carve-outs filed at spec commit).

## Problem

kodos installs Arch packages by fetch-and-extract (no pacman), so two
things Arch packages rely on never run:

1. **`.install` scriptlets** — e.g. ca-certificates-mozilla's
   `post_install` (runs `update-ca-trust`).
2. **alpm transaction hooks** — `/usr/share/libalpm/hooks/*.hook` +
   `/usr/share/libalpm/scripts/*`: glib-compile-schemas, gdk-pixbuf
   loader cache, icon-theme caches, desktop/mime dbs, sysusers, tmpfiles.

The executor today papers over this with a **hardcoded list** of replay
commands in `activate_generation` (main.go ~380-495). The list grows by
field report each time (odin 2026-11-26/27, and 2026-12-10: `SKIP dconf:
gsettings: No schemas installed` ×35).

Separately, **user-level applies run none of it**: the replays live in
the system chroot path only, so a `kodos user apply` that installs glib2
reproduces the dconf case even on a system that is fine.

## Why generic replay (and not the alternatives)

- **Target-matched replay (pacman fidelity)**: parse each package's
  `.MTREE`, regex-match hook Targets, run matched hooks only. Adds a
  manifest parser AND is wrong for this model: every apply builds a
  FRESH generation, so every cache is missing and every rebuild hook
  must run regardless of "targets changed". Unconditional is the honest
  emulation of alpm's `Type=transactions` end-of-transaction sweep.
- **Grow the curated list + status warnings**: that is the treadmill
  being closed.

Trust model is unchanged: hooks and scriptlets are signed-repo payloads
extracted from verified packages — the same trust extraction already
places.

Format facts (verified against a live 2026 package): `.pkg.tar.zst` is
a FLAT zstd tar — `.PKGINFO`/`.MTREE`/`.INSTALL`/payload all top-level
members — so `.INSTALL` lands at `store/<pkg>/<ver>/.INSTALL`, exactly
where `runPostInstalls` already looks for Alpine `.pre-install`/
`.post-install`.

## Design

### 1. Arch `.INSTALL` replay (system, create time)

`runPostInstalls` (ops.go) already sweeps Alpine scriptlets chrooted
into the raw gen tree (mounts, staging under `<gen>/tmp`, busybox
first). Extend the sweep: for each package, if `store/<pkg>/<ver>/.INSTALL`
exists, stage it plus a generated dispatch trailer —

```sh
. /tmp/.kodos-install-<pkg>.sh
if type pre_install  >/dev/null 2>&1; then pre_install  '<pkgver-rel>'; fi
if type post_install >/dev/null 2>&1; then post_install '<pkgver-rel>'; fi
```

`.INSTALL` files are function libraries (no self-exec); pacman sources
them and calls the functions, and so do we. `$1` is the full
`pkgver-rel` from `toInstall[p]` (the store key; scriptlets version-
compare it for migration guards). Always `*_install`, never `*_upgrade`:
kodos reruns everything into a fresh generation — there is no upgrade
in this model.

Scriptlets assume CWD is the install root: `archlinux-keyring`'s uses
root-RELATIVE paths (`usr/bin/pacman-key`, `etc/pacman.d/…`), and the
existing staging runs inside the chroot with `/` as CWD, so they resolve
correctly. The keyring guard (`if [ -x usr/bin/pacman-key ]`) makes it a
no-op here — pacman is never installed — which is the common pattern:
scriptlets self-skip when their tool is absent.

### 2. alpm hook sweep (system, activate time)

In `activate_generation` (arch branch, after the /usr bind exists): glob
`<chroot>/usr/share/libalpm/hooks/*.hook`, sort by filename (alpm order;
`NN-` prefixes first), parse the file, run each `[Action] Exec=` line
with the existing `chrootSh`. Exec is written ABSOLUTE as shipped
(`/usr/bin/glib-compile-schemas /usr/share/glib-2.0/schemas`) — pass it
to `sh -c` unchanged (verified against glib2 2.90.2, gdk-pixbuf2 2.44.8,
shared-mime-info 2.5.1, desktop-file-utils 0.29, ca-certificates-utils,
systemd 262.2, mkinitcpio 42.2, 2026-12).

Two filters, both load-bearing (verified against real hooks):

1. **Operation filter.** Run a hook only if some `[Trigger]` block in it
   declares `Operation = Install` (or `Upgrade`). The cache builders
   list `Install`+`Upgrade`+`Remove` in ONE trigger, while the
   destructive `*-remove-*.hook` family (`glib-remove-compiled-schemas`,
   `gdk-pixbuf-remove-loaders-cache`, `60-mkinitcpio-remove`, …) triggers
   on Remove ALONE and its `Exec` is `rm --force` of the very cache the
   sweep builds. Unfiltered, the sweep would delete what it just built.
2. **Skip table.** `Exec` containing `systemd-sysusers`,
   `systemd-tmpfiles`, `systemctl`, `systemd-hook sysusers` or
   `systemd-hook tmpfiles`. The sysusers/tmpfiles pair is curated below
   (match the payload, not the hook filename — systemd's hooks call the
   shared `usr/share/libalpm/scripts/systemd-hook <op>` wrapper);
   `systemctl` needs a live PID1 and can never work in the activation
   chroot (kodos owns unit state via `enable_service`).

`NeedsTargets` hooks (mkinitcpio) read their targets on stdin: with no
stdin they no-op, which is exactly what we want — kernel/initramfs stays
on `install_bootloader`'s own mkinitcpio path (`archboot.go`).

Unconditional execution otherwise (see Why above). This REPLACES the
hardcoded block for: ca-trust (`40-update-ca-trust.hook` in
ca-certificates-utils — NOT a scriptlet, p11-kit's `.INSTALL` only
enables a user socket), schemas, pixbuf, desktop db, mime db. It also
gains coverage kodos never had: `gio-querymodules`, gtk3 immodules,
gtk4 querymodules, `systemd-hwdb --usr update`, journalctl catalog.

Kept explicitly outside the sweep: (a) the sysusers hard-fail +
tmpfiles-with-restricted-prefixes pair — boot-critical, deliberately NOT
warning-tolerant, and the hook's bare `systemd-tmpfiles --create` is
broader than the curated `--prefix=/run --prefix=/var`; (b) the
icon-theme cache loop — NO 2026 package ships an icon-cache hook
(verified: gtk3, gtk4, adwaita-icon-theme, hicolor-icon-theme), so that
one stays curated with a comment saying so.

Ordering matches alpm: scriptlets run at create time (during "unpack"),
hooks at activate time (end of transaction).

### 3. User-level replay

In `user.go`, after farm activation (`activateUserUsr`) and **before
`runUserSettings`** — the SKIP-dconf-35 case is settings running before
schemas were ever compiled. NOT a generic sweep: hook `Exec` arguments
carry absolute system paths (`/usr/share/glib-2.0/schemas`) and
unprivileged rebasing them is guesswork. Replay the idempotent
user-safe command set, every path resolved under the user tree root
(`$HOME/.local/usr`, i.e. that tree IS the profile's `/usr`), tools
looked up by absolute path inside the tree (no PATH dependency), run
unprivileged:

- `bin/glib-compile-schemas share/glib-2.0/schemas` (dir present)
- `bin/gtk-update-icon-cache` per `share/icons/*/` holding `index.theme`
- `bin/update-desktop-database share/applications`
- `bin/update-mime-database share/mime` (`PKGSYSTEM_ENABLE_FSYNC=0`)

`gdk-pixbuf-query-loaders` is deliberately NOT in the set: the cache
path it writes and the loader paths it records are compiled into the
binary as `/usr/lib/…`, so a user-tree cache is unreachable — that is
exactly the user-level ceiling the user-install spec documents ("apps
with absolute data lookups … need a system install"). It stays
system-side only.

**Prerequisite (found while planning):** compiling user-tree schemas is
inert unless GLib can see the tree. GLib walks `$XDG_DATA_HOME/glib-2.0/schemas`
plus `$XDG_DATA_DIRS/glib-2.0/schemas`, and kodos sets neither for the
user tree. So the profile gains

```
XDG_DATA_DIRS=$HOME/.local/usr/share:/usr/local/share:/usr/share
```

in `~/.kodos/environment` — keeping GLib's own defaults appended, or
system schemas stop resolving and the CURRENT working case regresses —
and the same variable is set in the apply process before the replay and
before `runUserSettings`, so `gsettings` in the same apply already sees
the freshly compiled schemas.

`ponytail:` marks the upgrade path — generic sweep with per-tree
argument rebasing — if the set outgrows itself.

No user-level `.INSTALL` replay: every field report so far is a cache
rebuild.

## Error policy

- `.INSTALL` replay: **hard-fail**, exactly like Alpine scriptlets
  today — a failed scriptlet means the generation is incomplete; don't
  boot it. Per-instance relaxation only after a field report proves it
  needed.
- Hook sweep: unparseable hook file → `WARNING: hook <name>: parse ...`
  and skip; Exec failure (incl. missing binary) → `WARNING: hook
  <name>: ... (continuing)`. The sweep never fails an apply.
- User replay: tool not in the user tree → silent no-op (the `command
  -v ... || skip` pattern); present-but-failing → WARNING.

## Testing

- Pure-parser unit tests: `.hook` bytes → Exec vectors (multi-`Exec`,
  multi-`[Trigger]`, comments, Remove-only hooks excluded,
  Install+Upgrade+Remove-in-one-trigger hooks INCLUDED, skip table,
  filename sort); `.INSTALL` → dispatch script composition (function
  guards, quoted version).
- Extend the `selftest-hook-ns` harness (real chroot under `unshare -r`)
  with an arch-shaped store entry whose `.INSTALL` `post_install` writes
  a marker containing `$1`, plus fixture hooks
  `usr/share/libalpm/hooks/{00-first,90-second,remove-only,broken}.hook`
  → both good hooks ran (markers), order held, remove-only hook did NOT
  run, broken hook warned-and-skipped.
- User-tree test: temp tree + stub executables under `bin/` logging
  their argv → each replay command invoked with tree-root paths; absent
  tool skipped silently; failing stub warns and the apply continues.
- IR/plan untouched (replay is an executor side effect, not an action):
  equivalence/generate suites stay green. `go test ./...`, Lua suites,
  drift as usual.
- Manual acceptance (odin): arch apply → `gschemas.compiled` present in
  the gen tree; `kodos user apply` → the 35 `SKIP dconf` lines gone
  with no manual workaround.

## Out of scope (filed as issues)

- etc-defaults decision (sshd `Subsystem sftp` case) — reproduce first,
  then decide executor-replay vs config-owned files.
- Missing-`sudo` "no privilege path" status warning.
- Hook Target matching; user-level `.INSTALL` replay; any Alpine
  behavior change.
