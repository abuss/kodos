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

### 2. alpm hook sweep (system, activate time)

In `activate_generation` (arch branch, after the /usr bind exists): glob
`<chroot>/usr/share/libalpm/hooks/*.hook`, sort by filename (alpm order;
`00-` first), parse `[Action] Exec=` lines, run each with the existing
`chrootSh`. Exec binaries are spec-root-relative (`usr/bin/foo`) →
prepend `/`; arguments pass through `sh -c` (globs in Exec lines expand
there, as alpm intends).

Unconditional execution (see Why above). This REPLACES the hardcoded
desktop-cache block: schemas/pixbuf/icons/desktop/mime all ship real
`.hook` files, and ca-trust ships a `.INSTALL` scriptlet (covered by
§1). Kept explicitly outside the sweep: the sysusers hard-fail +
tmpfiles pair — boot-critical, deliberately NOT warning-tolerant — so
the sweep skips hooks whose `Exec` command is `systemd-sysusers` or
`systemd-tmpfiles` (match the binary, not the hook filename: the names
are packager-chosen), with a comment saying why.

Ordering matches alpm: scriptlets run at create time (during "unpack"),
hooks at activate time (end of transaction).

### 3. User-level replay

In `user.go`, after farm activation and **before `runUserSettings`** —
the SKIP-dconf-35 case is settings running before schemas were ever
compiled. NOT a generic sweep: hook `Exec` arguments carry absolute
system paths (`/usr/share/glib-2.0/schemas`) and unprivileged rebasing
them is guesswork. Replay the idempotent user-safe command set
(glib-compile-schemas, gdk-pixbuf-query-loaders, gtk-update-icon-cache,
update-desktop-database, update-mime-database) parameterized to the
user tree root (`~/.local/usr`), run unprivileged.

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
  comments, missing `[Action]`, `/`-normalization, filename sort);
  `.INSTALL` → dispatch script composition (function guards, quoted
  version).
- Extend the `selftest-hook-ns` harness with an arch-shaped fixture
  package: store entry with `.INSTALL` +
  `usr/share/libalpm/hooks/{00-first,90-second,broken}.hook` → both
  good hooks ran (marker files), order held, broken hook warned-and-
  skipped, `.INSTALL` `post_install` ran with the right `$1`.
- User-tree test: temp `~/.local` tree + stub binaries on PATH → each
  replay command invoked against the user tree; absent binary skipped;
  failing stub warns and the apply continues.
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
