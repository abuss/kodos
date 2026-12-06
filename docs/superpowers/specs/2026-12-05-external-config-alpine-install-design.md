# Externalize all config; install Alpine via `kodos install`

Branch: `feat/alpine-kodos-install`. Docs companion: PR #62 (`docs/INSTALL.md`).

## Problem

kodos supports two distro backends — Alpine (`repos.base.type = "apk"`,
OpenRC) and Arch (`"arch"`, systemd) — but the two install paths diverged:

- **Arch** installs through the first-class `kodos install` command with a
  **standalone, self-contained** config file (`arch-machine.lua`), nothing
  baked into the binary.
- **Alpine** installs through `run-install.sh`, which runs the older explicit
  `generate.lua → lockfile.lua → kodos exec` sequence and layers a thin delta
  (`machine.lua`) over an **embedded base profile** (`system.lua` +
  `modules/` + `packages/` + `home.lua`, the "eszkoz" config compiled into the
  binary via `//go:embed lua`). The day-2 config (`target-config.lua`) does
  `require("system")` to reach that same embedded base.

Two things are wrong with that:

1. **The binary carries a machine's configuration.** `system.lua` is one
   specific system's full config (repos, boot, storage, services, users,
   packages) shipped inside the tool. A declarative system manager should keep
   *all* configuration in external, editable files — as Arch already does.
2. **The two distros behave differently.** `kodos install` is in fact
   distro-neutral (`apply`'s index/lock step branches on `repoType`), but the
   Alpine media never adopted it, so Alpine has no single install command and
   depends on an embedded base Arch does not.

## Goals

- `kodos install` is the one install command for both distros; the Alpine
  media becomes a thin launcher like `arch-run-install.sh`.
- **No configuration is embedded in the binary.** The binary carries the
  toolchain only; every config is an external file.
- The config resolver keeps its existing uniform contract — a **single
  monolithic file**, a **directory** (resolved to its `config.lua`), or
  **layers** that merge — applied identically for both distros.
- Arch and the Go tests are unaffected.

## Non-goals

- No change to `resolveConfig` / `apply` / `generate.lua` merge semantics
  (already correct and distro-agnostic).
- No change to the Arch media, `kodos user`, or any Go test.
- The Alpine media's package set is deliberately an **open question** (below):
  this spec specifies a minimal one mirroring Arch, not a preservation of the
  old COSMIC install.

## Current state — what depends on the embedded config

Verified by grep; the embedded config tree is cleanly separable:

- Only `system.lua` requires `modules.*`, `packages.*`, `home`
  (`system.lua:8,9,46,69,75`). **No embedded toolchain file**
  (`generate`, `lockfile`, `userconf`, `backends/`, `resolve`, `validate`,
  `json`, `kodos`, `prelude`, `alpm`) requires any of them. `prelude.lua`
  requires only `kodos` (a toolchain helper that stays).
- Dependents of the embedded base:
  1. **Alpine media** — `run-install.sh` (`generate.lua system.lua machine.lua`,
     `lockfile.lua … system.lua`), `machine.lua` (delta over the base),
     `target-config.lua` (`require("system")`).
  2. **Lua test suites** (run by `suitetest` with `searchDir=""`, chdir to
     `executor/lua/`): `test-generate.lua`, `test-merge.lua`,
     `test-equivalence.lua` use `system.lua` as the base. The other five
     suites (`test-validate`, `test-userconf`, `test-lock`, `test-arch-lock`,
     `test-prelude`) do not.
  3. **VM harness** — `vm/run.sh` (host `lua generate.lua system.lua …` from
     `executor/lua/`) and `vm/guest-config/config.lua` (`require("system")`,
     shipped into the guest). **The fiddliest dependent.**
  4. **`tools/drift.sh`** — `generate.lua system.lua layers/ci-*.lua …`.
- **Not** dependents: `kodos user` (`userSystemConfigPath =
  /etc/kodos/config.lua`, user.go:24), all Go tests (write their own config
  fixtures), the Arch path.

## Design

### 1. The config tree leaves the binary

Move the eszkoz config tree out of the embedded `lua/` dir:

```
executor/lua/system.lua            -> example/eszkoz/system.lua
executor/lua/home.lua              -> example/eszkoz/home.lua
executor/lua/modules/              -> example/eszkoz/modules/
executor/lua/packages/             -> example/eszkoz/packages/
```

`example/eszkoz/` becomes the **Alpine reference config** — it already holds
the monolithic `configuration.lua` + `layers/`; it now also holds the modular
form, and `test-equivalence.lua` keeps proving the two agree. It is drivable
directly: `kodos install --config example/eszkoz/system.lua`.

The binary (`//go:embed lua`) keeps **toolchain only**: `generate.lua`,
`lockfile.lua`, `userconf.lua`, `backends/`, `resolve.lua`, `validate.lua`,
`json.lua`, `kodos.lua`, `prelude.lua`, `alpm.lua`, and the `test-*.lua`
harnesses.

**Module resolution.** An external config's `require("modules.users")` resolves
through `searchDir` (the config's own dir), which `runLuaScript` already adds
to `package.path` (luaembed.go:222-225). This is the exact pattern
`test-equivalence.lua` already uses (`dofile("../../example/eszkoz/configuration.lua")`).
`require("kodos")`/`require("resolve")` still resolve from the embedded preload.
So `kodos install --config example/eszkoz/system.lua` works with no resolver
change.

### 2. Alpine media ships a standalone minimal config

New `build/usb/config/alpine-machine.lua`, mirroring `arch-machine.lua`'s shape
— a self-contained `return { … }`, no `require("system")`:

- `repos.base = { type = "apk", mirror = dl-cdn 3.24, branches = {main, community} }`
- `boot` (grub efi), `storage` (gpt + esp + ext4 root + home `100%` + swap,
  the eszkoz layout), `generations`, `system` (host_name, locale, keyboard),
  `services` (ssh + networkmanager wired), `users` (root + abuss),
  a minimal `packages` set, and a `files` section carrying `/etc/machine-id`
  and `config = sibling("alpine-machine.lua")` so the **day-2** config is the
  same file landed at `/etc/kodos/config.lua` — exactly like Arch.

It **replaces** `machine.lua` + `target-config.lua` (the delta-over-embedded
pair). Day-2 needs no separate file.

`build/usb/config/` is reduced to `{ alpine-machine.lua, secrets.json }`; the
stray `config.lua` (eszkoz monolithic, but `type = "arch"` — unused by this
flow) is deleted. `mkinstall-usb.sh:66` stages `config/*.lua` by glob, so
`alpine-machine.lua` is picked up automatically; only its trailing instruction
echo (`machine.lua`) needs the new name.

### 3. `run-install.sh` becomes a thin launcher

Mirror `arch-run-install.sh`. It keeps only what the live media must do and
delegates the rest to `kodos install`:

- **Keep:** payload/`blkid` presence checks; the apk live-tool equip
  (`parted`, `e2fsprogs`, `util-linux`, `btrfs-progs`) from the payload repo +
  mirror; the "refuse the USB stick we booted from" guard; the secrets prompt.
- **Delegate:** `exec "$KODOS" install --config "$CFG" --binary "$KODOS"
  --root "${TARGET_ROOT:-/mnt/kodos-target}" "$@"`.

**Dropped** (all subsumed by `cmdInstall`/`apply`): the index-refresh loop
(`apply` fetches indexes live from the mirror), the `--device` `sed`, the
`--force-wipe` `sed`, the `generate → lockfile → exec` tail, the static-binary
seed, secrets staging, `sync`, and `umount`. Confirmation, the in-use-disk
guard, device retarget, and wipe are already typed inside `cmdInstall`.

### 4. Resolver: no change

`resolveConfig` (file / `DIR → DIR/config.lua`) + `apply` (`entry + layers →
generate.lua`, which `dofile`s and `deep_merge`s each) already implement the
monolithic / directory / layers contract with merge, distro-agnostically. This
change adds nothing to it; it just finally feeds it an Alpine config.

### 5. Tests, tooling, and the VM harness repoint at the external tree

- **`suitetest` suites** (`test-generate`, `test-merge`, `test-equivalence`):
  reference `../../example/eszkoz/system.lua` instead of the embedded
  `system.lua`. Because `suitetest` runs with `searchDir=""`, each test must
  put the example dir on `package.path` (e.g.
  `package.path = "../../example/eszkoz/?.lua;" .. package.path`) so the
  external tree's `require("modules.*")` resolves under the chdir-to-`lua/`
  harness. `test-equivalence` compares the two external forms
  (`system.lua` vs `configuration.lua`).
- **`test-alpine-media.sh`**: rewritten to the `kodos install` path, mirroring
  `test-arch-media.sh` — assert the launcher delegates to
  `kodos install --config --binary`; generate the IR from the standalone
  `alpine-machine.lua` alone; dry-run + `--force-wipe` through the launcher
  (passing `--apk` to the static apk-tools); drop the greps pinned to the old
  script internals (old lines 47, 60-80) and the `machine.lua`/`target-config.lua`
  staged-file checks.
- **`tools/drift.sh`**: `system.lua` → `../../example/eszkoz/system.lua` (or
  the appropriate relative path from its cwd).
- **VM harness** (most involved): `vm/run.sh` host-lua calls and
  `vm/guest-config/config.lua`'s `require("system")` must reach the external
  tree. Host-lua needs `LUA_PATH` pointed at `example/eszkoz/` (plus
  `executor/lua/` for the toolchain `require`s); the guest config must become
  self-contained or ship the base beside it. If this proves disproportionate,
  it may be split into a follow-up — see Open questions.

## Files touched

| File | Change |
|------|--------|
| `executor/lua/{system.lua,home.lua,modules/,packages/}` | **move** → `example/eszkoz/` |
| `build/usb/config/alpine-machine.lua` | **new** standalone minimal config |
| `build/usb/config/{machine.lua,target-config.lua,config.lua}` | **delete** |
| `build/usb/run-install.sh` | **rewrite** as thin `kodos install` launcher |
| `build/usb/mkinstall-usb.sh` | instruction echo `machine.lua` → `alpine-machine.lua` |
| `build/usb/test-alpine-media.sh` | rewrite to the `kodos install` path |
| `executor/lua/test-{generate,merge,equivalence}.lua` | repoint at external `system.lua` + `package.path` |
| `tools/drift.sh` | repoint at external `system.lua` |
| `vm/run.sh`, `vm/guest-config/config.lua` | repoint / de-`require("system")` (see Open questions) |
| `build/usb/README.md`, `docs/INSTALL.md` | Alpine flow now `kodos install` |

**Untouched:** `executor/apply.go`, `executor/install.go`, `executor/user.go`,
all `*_test.go`, `build/usb/arch-*`, `executor/lua/{generate,lockfile,userconf,
backends/,resolve,validate,json,kodos,prelude,alpm}.lua`.

## Verification

Gates (must stay green):

1. `cd executor && go build ./... && go vet ./... && go test ./...`
2. `./kodos-exec selftest`
3. Rebuild the binary (Lua is `go:embed`-baked) then `./kodos-exec suitetest`
   from `executor/lua` — the three repointed suites must pass against the
   external tree.
4. `sh build/usb/test-alpine-media.sh` — stages the payload, generates the IR
   from `alpine-machine.lua`, dry-runs + force-wipe through the new launcher.
5. `sh build/usb/test-arch-media.sh` — unchanged, must still pass (Arch
   untouched).
6. Manual: `kodos install --config example/eszkoz/system.lua --dry-run`
   resolves the external modular config (proves `require("modules.*")` via
   `searchDir`).

## Open questions / risks

1. **VM harness scope.** `vm/run.sh` (host-lua) and `vm/guest-config/config.lua`
   (`require("system")`, shipped to the guest) are the fiddliest dependents —
   host-lua needs `LUA_PATH` juggling and the guest config needs to stop
   requiring the embedded base. If this balloons, split the VM repoint into a
   follow-up and land the media + tests + drift first. **Decision needed.**
2. **Alpine media package set.** `arch-machine.lua` is a deliberately minimal
   "bootable systemd + GRUB" machine. The old Alpine media installed a COSMIC
   desktop (via `machine.lua` + the eszkoz base). The new standalone
   `alpine-machine.lua` is specified as **minimal** (mirroring Arch); the full
   desktop lives on as `example/eszkoz/system.lua`. Confirm the media should be
   minimal rather than preserving the COSMIC install.
3. **`indexes/` snapshots.** `mkinstall-usb.sh` still stages
   `indexes/{main,community}-324.apkindex`, which the new flow no longer reads
   (`apply` fetches live). Left in place (harmless, and
   `test-alpine-media.sh` checks them); can be dropped later.

## Rollout

Single branch `feat/alpine-kodos-install`, one PR. Order: move the config tree
→ add `alpine-machine.lua` → rewrite `run-install.sh` → repoint tests/drift →
(VM per decision) → docs. Gates above at each step.