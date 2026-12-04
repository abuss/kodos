# User-level installation (#14) — design

Status: approved in chat 2026-12-02 (approach B: slim user-profile path reusing existing
primitives). First slice (per-user *store* for `kodos shell`) already shipped via PR #45;
this spec covers the rest of #14.

## Goal

A plain user runs kodos without root to declaratively install **packages** and manage
**$HOME config files**, with generations/rollback like the system side. Root's system
config can seed a user's desired state; the user's own file extends/overrides it.

Non-goals (explicit): no user services (the `services`/`dotfiles` sub-shapes stay
aspirational data), no user-level AUR/flatpak in this slice (rejected loudly; user AUR
is a defined follow-up: host-build variant of aur.go #13 — clone+makepkg as the user
under `~/.cache/kodos/aur`, harvest into the user store with the same sha256 pins,
inheriting #13's "makedepends must already be system packages" rule), no per-user
override of the machine's repos (users may only APPEND extra repos, see below), no
user store GC (`~/.cache/kodos` — cache semantics), no `--dry` flag (the farm diff
print covers visibility), no per-binary bin/ symlink farm.

## Shape reuse: `users.<name>.environment`

The repo already declares user environments in this exact shape
(`executor/lua/home.lua`, consumed today only for `create_user` + package folding).
The user config file uses **the same schema**, so the system seed and the user file
are interchangeable data:

```lua
-- ~/.config/kodos/config.lua
local k = require("kodos")            -- same prelude helpers as system configs
return {
    packages = k.base("sl", "fzf"),   -- tagged list, exactly as system configs
    files = {                         -- home-relative, mirrors system files
        gitconfig = { path = ".gitconfig", content = "..." },  -- mode optional, octal string
    },
}
```

User-level validation accepts `packages`, `files`, and **append-only `repos`** (below),
and rejects anything else. `files.path` must be relative to $HOME, must not escape it
(`..`/absolute → schema error, trust-boundary rule).
`k.base(...)`-style tagged lists flow through the existing lock/fetch path unchanged.
`k.aur(...)`/`k.flatpak(...)` tags parse (same tagged shape everywhere) but are
**rejected at user-level lock time** with a clear message ("aur/flatpak packages are
system-level for now") — the mechanism for user-level AUR is the follow-up slice
below, not a silent drop.

### Extra repos (append-only)

A user config may add repos — remote (`type` apk/arch, mirror+branches, same shape as
system repos) or local (`src` dir; relative paths resolve against the user config's
dir via the existing layer-provenance mechanism):

- **Append-only**: a user repo name that collides with any system repo name is a
  validation error ("repos are append-only: cannot redefine <name>"). The machine's
  mirrors/branches stay root's decision.
- **System wins conflicts**: indexes are fetched system-first, user extras appended —
  the existing "first index wins" lock behavior makes a user repo *additive*, never
  an override of a package the system repos also carry.
- Fetch trust is unchanged per repo: signed sync DB → lock pins → sha256 at fetch.
  Entries from a user repo land only in that user's store and profile.
- A user adding a private supply chain is only ever supplying *their own* uid —
  same trust domain as running any program; the system store stays write-protected
  from user apply by the ordinary file permissions.

## Layering (existing mechanism, no new merge code)

`kodos user apply` extracts `users.$(id -un).environment` from the system config
(when present and readable) into a temp seed layer, then merges it with
`~/.config/kodos/config.lua` — user wins per key: **packages merge additively**
(seed first, user appended; on a name collision the user entry replaces the
seed's, so its pin/repo choice wins), `files` merge per entry name, extra
`repos` append on top. Additive packages are safe because seed packages are
already installed system-wide by system apply — mirroring them into the user
profile costs a store entry, never loses a binary. Both layers schema-validated.
The machine's repos/mirrors/branches are read from the system generated stream
exactly like `kodos shell` does (`reposFromStream`).

**Activation is one-directional and never implicit**: system `kodos apply` never
reads, resolves, or activates any user profile — it keeps its current `users.<name>`
behavior (`create_user` + package folding) and never writes under `$HOME` or
`~/.kodos`. A user's profile goes live only when that user runs `kodos user apply`.
(Root-deploys-home mode is deliberately out; the seed layer is how root's intent
reaches the user.)

## Generation layout (`~/.kodos`)

- `~/.kodos/generation/<N>/generation.json` — the lock manifest, same format the
  system side reads.
- `~/.kodos/generation/<N>/home/` — mirror of every managed file (e.g. `home/.gitconfig`).
- `~/.kodos/generation/current` — alias, flipped atomically. One plumbing change:
  `currentGeneration()` resolves targets chroot-absolute (`/kod/generation/N`) only;
  generalize to also resolve targets relative to the generations dir (plain `N` for
  the user alias). 3 call sites; both conventions keep working.
- Packages get **no tree**: PATH entries are store bin dirs (`<store>/<pkg>/<ver>/usr/bin`)
  resolved by the shipped shell-slice lookup (system store first if the entry exists
  there — world-readable — else the per-user store `~/.cache/kodos/store`).

## Activation

1. **Fetch** missing entries via `fetchMissing` with `system{storeDir}` — exactly the
   shipped user-store slice (cache follows the store).
2. **Alias flip** to the new generation.
3. **Farm relink** (the only `$HOME` writes) — plan first, then act:
   - each regular file under the new gen's `home/` → symlink at `$HOME/<rel>`
     (parents `mkdir -p 0755`);
   - old links whose targets point *into* `~/.kodos/generation/` and are absent from
     the new gen → unlink (stow-style uninstall);
   - anything else at `$HOME/<rel>` (foreign real file/dir) → **never clobbered**:
     refusal, managed content written as `<rel>.kodosnew`; the generation still
     activates and apply exits 0, but the summary prints a `REFUSED <rel>` line per
     conflict (loud, visible, recoverable — resolving is the user deleting their
     file and re-applying);
   - shared directories are never deleted.
4. **`~/.kodos/environment`** rewritten: sourceable
   `PATH="<store bin dirs in manifest order>:$PATH"`. Users add
   `. $HOME/.kodos/environment` to their rc.
5. Prune old user generations, keep-count = system `generations.keep` (default 5).
6. Print: fetch list + farm diff (link/refuse/unlink) — every change visible.

Rollback = flip alias → relink → rewrite environment. No refetch (entries persist;
wiping `~/.cache/kodos` is the GC).

## CLI (`user.go`)

- `kodos user apply [-config FILE.lua]` — seed+user layer → generate → lock (existing
  index/lock machinery) → fetch → stamp → activate → print plan.
- `kodos user status` — current gen, generation list, manifest pins, managed home files.
- `kodos user rollback [N]` — previous-bootable default, like system rollback.
- `kodos user shell [cmd]` — exec cmd (default `$SHELL`) with the whole current
  profile's store bin dirs first on PATH (`kodos shell` minus `-p`, reading the user
  gen manifest).
- No `-root` flag: the user tree is always `$HOME/.kodos`.

## Error handling

- Lock failures surface verbatim (same LOCK ERROR semantics, incl. #20 pins).
- Farm conflicts never fail silently: refusal + `.kodosnew` + `REFUSED <rel>` summary
  line (apply itself exits 0 — activation succeeded).
- Everything kodos-user writes: `~/.cache/kodos/**`, `~/.kodos/**`, farm links under
  `$HOME`. No root escalation path exists in this feature.

## Testing

- Unit (TDD, RED first): `planFarm(oldGenFiles, newGenFiles, homeState)` pure function →
  link/unlink/refuse plan (the only genuinely new logic); `currentGeneration`
  generalization (relative `N` + legacy absolute both resolve; broken alias unchanged).
- Lua: `test-validate` user-schema asserts (repo-name collision with system repos
  rejected, `files` path shape/escape rejected, `aur`/`flatpak` tags rejected at user
  level with the named message); layer-precedence assert (user file overrides seed).
- Integration smoke (this dev box, plain `abuss`): apply `sl` + a `files` entry → farm
  link present, environment PATH correct, zero system writes; pre-existing real file →
  `.kodosnew` refusal; rollback swaps farm + PATH; `kodos user shell` runs the store
  binary. Extra-repos case: a local `src` fixture repo (the vm/repo dummy package)
  resolves and fetches fully offline through a user config.
- Gates unchanged: go build/vet/test, `kodos selftest`, `kodos suitetest` 8/8.

## Addendum (2026-12-03): the generation bin farm (`~/.local/usr`)

Decided during live review on odin: user-store binaries get a real tree on
PATH instead of only the environment file, mirroring the system layout.

- Each generation stamps its own `usr/bin/` and `usr/lib/` trees: one symlink
  per entry in each locked package's store bin dirs (`usr/bin`,
  `usr/local/bin`) and lib dirs (`usr/lib`, `usr/lib64`; a lib *directory*
  gets one subtree link). A name carried by two packages: first by sorted
  package name wins per tree, losers get a `NOTE` line. Both trees always
  exist, so the link below never dangles. A full usr mirror is deliberately
  not stamped: the system's full generation trees work because activation
  bind-mounts them at `/usr`, which is root-only, and absolute `/usr/...`
  lookups cannot be redirected from user space anyway — the env-var lines
  below are the user-level mechanism.
- One managed symlink: `~/.local/usr` → `<genRoot>/current/usr`. The alias
  flip retargets the whole bin tree atomically; apply/rollback re-run the
  link step (self-heal). Foreign content at that path is `REFUSED` and never
  touched (no `.kodosnew`: it is a tree, not a file). `~/.local/bin` stays
  entirely the user's — that ownership split is the whole point.
- `~/.kodos/environment` collapses to two static lines
  `export PATH="$HOME/.local/usr/bin${PATH:+:$PATH}"` and
  `export LD_LIBRARY_PATH="$HOME/.local/usr/lib${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}"`
  — it no longer changes across apply/rollback; the alias flip is what
  retargets it. The `${VAR:+...}` guards keep an empty existing var from
  leaving an empty path element (POSIX shells and the dynamic linker both
  read that as the current directory). A missing PATH dir is harmless in
  POSIX shells, so `REFUSED .local/usr` needs no special case.
- `kodos user shell` is unchanged (store bin dirs straight from the manifest:
  it does not depend on the `~/.local/usr` link existing).

Supersedes the environment-file PATH listing described above; everything
else in this spec stands.

## Addendum 2026-12-04 (odin): merged generation trees — the bin/lib farm is retired

Live use broke the symlink farm: `meld` from `~/.local/usr/bin` died with
`ModuleNotFoundError: No module named 'meld'`. Root cause: apps that locate
themselves through `realpath(exe)` — python's `sys.prefix`, `$ORIGIN` sibling
libraries across packages — always resolve a symlink farm into ONE isolated
store entry. meld's modules live in meld's entry, python's prefix in
python's; only a physically merged tree (what the system generation is)
puts them in one place. A odin experiment proved both halves: hardlink-merge
python+meld trees → `import meld.conf` OK; then the `#!/usr/bin/python3`
absolute shebang still pinned the system interpreter → rewriting it to the
generation's python fixed it end-to-end.

Changes, superseding the farm addendum's stamp/PATH details:

- **Single user store.** A user profile ALWAYS fetches into
  `~/.cache/kodos/store` — every pin, declared AND transitive. The
  two-store warm reuse is retired: `/kod` and `/home` are separate
  devices on odin (hardlinks EXDEV), and the merged tree must hardlink
  from one filesystem. Cost: ~1GB re-fetch per profile; home disks have
  the room, /kod (823M on odin) does not.
- **stampUserUsr merges whole `usr/` trees**: walk each pinned entry's
  store `usr/` (sorted by name), `MkdirAll` for dirs (dirs MERGE — the
  python3.14/meld collision becomes a real merge), `os.Link` for files
  (no data duplication), recreate package-internal symlinks verbatim,
  irregular files skipped. FILE collisions stay first-wins by sorted
  name + `NOTE: <pkg> <ver>: usr/<rel> already provided by <pkg>`.
  Hardlink failure (exotic XDG_CACHE_HOME on another device) degrades to
  symlink with one loud NOTE.
- **Shebang rewrite**: regular files in `gen/usr/bin` and
  `gen/usr/local/bin` whose first line is `#!` + an absolute
  `/usr/bin/…` or `/bin/…` interpreter get the interpreter path replaced
  by `<genRoot>/current/usr/bin/<interp>` — only when the profile
  provides that interpreter; `#!/usr/bin/env …` scripts are left alone
  (PATH leads with the farm). The rewrite is a private copy: store
  entries stay pristine and shared.
- **PATH gains `~/.local/usr/local/bin`** (the merged tree keeps the
  original `usr/local/bin` layout instead of folding it into `bin`).
- `kodos user shell` plans the FARM dirs, so shell and login session see
  exactly the same merged tree.

Still unfixable at user level, by design: apps with absolute data lookups
(glib schemas under `/usr/share/glib-2.0/schemas`, node's global
`/usr/lib/node_modules`) — those need a system install. The merged tree
is what makes everything reachable via the profile's own prefix work.

Odin follow-up (same day): the merged tree fixed meld's real class of
breakage — `import meld.conf` works and `sys.prefix` is the farm — but
full launch exposed two more things. First, Arch resolves NOTHING for a
package: a meld profile must declare gtk3, glib2,
gobject-introspection-runtime, python-gobject, pango, cairo,
gdk-pixbuf2, fontconfig, gtksourceview4, python-cairo (gir 1.86 split
the python `gi` bindings into `python-gobject`) exactly like the system
profile does. Second, girepository does NOT search prefix-relative when
libgirepository lives outside /usr, so `~/.kodos/environment` gained a
third static line, `GI_TYPELIB_PATH=$HOME/.local/usr/lib/girepository-1.0`.
With those, meld passes every version check and finally dies on
`Gio.resource_load("/usr/share/meld/org.gnome.Meld.gresource")` — an
absolute path baked into the package's build-time generated `meld.conf`.
That joins the known ceiling list: such paths only work through the
system activation's bind mounts.

## Addendum 2026-12-04 (review round): dependency closure + hardening

The odin note above — "Arch resolves NOTHING for a package" — was wrong:
it was a bug. `lockWants` ran the full closure lock but threw away
everything except the declared names. Fixed: user apply (and `kodos
shell`) now pin and fetch the ENTIRE locked closure, so declaring `meld`
alone pulls gtk3/python-gobject/&c. automatically.

Also from review:
- `kodos user` refuses to run as root: root would route the user store
  at /kod/store (fetch in, prune delete — live system data).
- generations are built under `<n>.staging` and renamed only when
  complete: a failed apply can never leave an activatable half-gen.
- apply/rollback serialize on an flock at `<genRoot>/.lock`.
- `files.path` may not target the machinery itself (`.local/usr`,
  `.kodos` and under, empty); duplicate paths and out-of-range modes
  are errors; the managed `~/.local/usr` link is ONLY an exact link to
  `generation/current/usr` — anything else there is REFUSED.
- user-layer repos with mirror/branches but no `src` are rejected:
  fetch cannot target a remote user repo yet (seed-passthrough repos
  unaffected).
- shebang probing reads 512 bytes, not whole binaries.

Addendum (same round, found on odin): the wants lock must NOT enter
lockfile.lua with the real system config — config layers MERGE package
lists, so that flooded every user closure with the entire system world
(15 declared names locked 697 packages). The lock entry is a minimal
schema-valid stub that only picks the backend. And the wants lock passes
-noboot: lockfile.lua skips the backend base/kernel/bootloader/locale
injections entirely (linux, firmware, base-meta, grub... are dead
weight in a user profile; 300+ MB on arch). Real deps still arrive
through the closure.
