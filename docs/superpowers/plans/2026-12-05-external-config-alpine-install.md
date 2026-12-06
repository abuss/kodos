# Externalize config + Alpine via `kodos install` Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Remove all configuration from the kodos binary (toolchain-only), move the eszkoz config tree to `example/eszkoz/`, and make the Alpine install media use the first-class `kodos install` command with a standalone config — exactly like Arch.

**Architecture:** The config resolver (`resolveConfig` + `apply` + `generate.lua`) is already uniform and distro-agnostic (monolithic file / `DIR → config.lua` / layers, merged); it is **not** touched. The work is (1) migrating the Alpine media to `kodos install` with a new standalone `alpine-machine.lua`, then (2) moving the embedded config tree out of the binary and repointing every dependent (test suites, drift tool, VM harness) at the external copy. An external config's `require("modules.*")` resolves through `searchDir` (the config's dir), the pattern `test-equivalence.lua` already uses.

**Tech Stack:** Go (executor), Lua (gopher-lua, `go:embed`), POSIX sh (media scripts), `test-alpine-media.sh` / `test-arch-media.sh` / `suitetest` harnesses.

**Spec:** `docs/superpowers/specs/2026-12-05-external-config-alpine-install-design.md`

## Global Constraints

- **No configuration is embedded in the binary.** After the change `//go:embed lua` carries only the toolchain: `generate.lua`, `lockfile.lua`, `userconf.lua`, `backends/`, `resolve.lua`, `validate.lua`, `json.lua`, `kodos.lua`, `prelude.lua`, `alpm.lua`, and the `test-*.lua` harnesses. `system.lua`, `home.lua`, `modules/`, `packages/` must NOT be under `executor/lua/`.
- **Do not modify** `executor/apply.go`, `executor/install.go`, `executor/user.go`, any `*_test.go`, `build/usb/arch-*`, or the toolchain lua files listed above.
- **Resolver contract unchanged:** monolithic file / `DIR → DIR/config.lua` / positional layers, merged by `generate.lua`. No new resolution behavior.
- **Gates green at every task boundary** (some mid-branch tasks transiently break a dependent fixed by a later task; the named gate for each task must pass before committing that task):
  - `cd executor && go build ./... && go vet ./... && go test ./...`
  - `cd executor && go build -o kodos-exec . && ./kodos-exec selftest`
  - `cd executor/lua && ../kodos-exec suitetest` (Lua is `go:embed`-baked — **rebuild `kodos-exec` after every Lua edit before suitetest**).
  - `sh build/usb/test-alpine-media.sh` and `sh build/usb/test-arch-media.sh`.
- Commit per task; never `git commit -a`; the user merges PRs (do not merge).

## Review Focus

Failure modes the spec implies that no single existing test pins; each is added to the owning task below.

1. **External modular config loads through `kodos install`, not just the tests** — `require("modules.*")` must resolve via `searchDir` when the binary runs it. Pinned in Task 2 (dry-run of `kodos install --config example/eszkoz/system.lua`).
2. **Alpine day-2 config loads standalone on the installed box** — the `alpine-machine.lua` landed at `/etc/kodos/config.lua` must `dofile` with no `require("system")`. Pinned in Task 1 (test-alpine-media embeds + dofiles it).
3. **Alpine machine-id is present** — `alpine.lua` has **no** `auto_machine_id`, so the install config must declare `/etc/machine-id` itself. Pinned in Task 1 (IR carries the write_file).
4. **Binary still builds + selftests after the config tree leaves it** — no dangling embedded dependency. Pinned in Task 2 (go build + selftest + suitetest).
5. **The kept launcher responsibilities survive** — `run-install.sh` must still refuse the USB stick it booted from and still equip the live tools. Pinned in Task 1 (test-alpine-media).

---

### Task 1: Alpine media → `kodos install` with a standalone config

Independent of the config-tree move: `alpine-machine.lua` is self-contained, so
this works against the current binary. Brings the Alpine media to Arch parity.

**Files:**
- Create: `build/usb/config/alpine-machine.lua`
- Modify (rewrite): `build/usb/run-install.sh`
- Modify: `build/usb/mkinstall-usb.sh` (instruction echo only, ~line 103)
- Modify (rewrite): `build/usb/test-alpine-media.sh`
- Delete: `build/usb/config/machine.lua`, `build/usb/config/target-config.lua`, `build/usb/config/config.lua`

**Interfaces:**
- Consumes: `kodos install --config FILE --binary PATH --root DIR [flags]` (existing, `cmdInstall`); `arch-run-install.sh` as the launcher template.
- Produces: `build/usb/config/alpine-machine.lua` (standalone config, the media's `--config`); a `run-install.sh` that is a thin launcher.

- [ ] **Step 1: Write `build/usb/config/alpine-machine.lua`** — a self-contained `return { … }` mirroring `arch-machine.lua`'s shape but Alpine. Skeleton (exact values pinned; two items flagged):

```lua
-- build/usb/config/alpine-machine.lua — bare-metal Alpine install config.
-- Standalone (no embedded base): a minimal bootable Alpine, the Alpine twin
-- of arch-machine.lua. Copy the payload to /root/kodos, edit the disk line,
-- run run-install.sh.
local function sibling(rel)
    local self = debug.getinfo(1, "S").source
    self = self:sub(1, 1) == "@" and self:sub(2) or self
    local dir = self:match("^(.*)/[^/]*$") or "."
    local h = io.open(dir .. "/" .. rel)
    if not h then error("alpine-machine: cannot read " .. dir .. "/" .. rel) end
    local s = h:read("*a"); h:close(); return s
end

return {
    repos = { base = { type = "apk",
        mirror = "https://dl-cdn.alpinelinux.org/alpine/v3.24",
        branches = { "main", "community" } } },
    boot = { bootloader = { type = "grub", efi = true, timeout = 5 },
             kernel = { arguments = { "quiet" } } },
    storage = { devices = { disk0 = {
        device = "/dev/sda", type = "gpt", efi = true,
        partitions = {
            { name="boot", size="512MB", type="esp",       filesystem="vfat", mountpoint="/boot", check=false },
            { name="root", size="32GB",  type="linux",     filesystem="ext4", mountpoint="/",     options="noatime" },
            { name="home", size="100%",  type="linux",     filesystem="ext4", mountpoint="/home", options="noatime" },
            { name="swap", size="8GB",   type="linux-swap",filesystem="swap" },
        } } } },
    generations = { storage = "store", root = "/kod", keep = 5 },
    system = { host_name = "kodos-box", timezone = "America/Edmonton",
               keyboard_layout = { layout = "us" }, console_keymap = "us",
               locale = { default = "en_US.UTF-8" }, serial_console = false },
    services = { ssh = { enable = true, permit_root_login = true },
                 networkmanager = { enable = true,
                    connections = { wired = { type = "ethernet" } } } },
    users = {
        root  = { name="Root account", group="root",  home_directory="/root",
                  shell="/bin/ash", create_home=false },
        abuss = { name="Install user", group="wheel", home_directory="/home/abuss",
                  shell="/bin/ash", create_home=true },
    },
    packages = { { repo = "base", name = "sudo" } },
    files = {
        machine_id = { path = "/etc/machine-id", mode = "0444", content = "<MACHINE_ID>" },
        config = { path = "/etc/kodos/config.lua", content = sibling("alpine-machine.lua") },
    },
}
```

  - **`<MACHINE_ID>`:** `alpine.lua` has no `auto_machine_id`, so this must be declared. Verify whether the `{MACHINE_ID}` token expansion (`executor/ops.go`) is distro-agnostic; if yes use `"{MACHINE_ID}\n"`, else use a fixed literal like `arch-machine.lua` does. Record which in the commit.
  - **shell:** Alpine is busybox; `/bin/ash` (or `/bin/sh`). Confirm against `modules/users.lua`'s existing Alpine user shells.

- [ ] **Step 2: Rewrite `build/usb/run-install.sh` as a thin launcher.** Mirror `arch-run-install.sh`. Keep: `PAYLOAD`/`KODOS`/`CFG=$PAYLOAD/config/alpine-machine.lua` resolution; the `blkid` presence check; the apk live-tool equip block (`parted`, `e2fsprogs`, `util-linux`, `btrfs-progs`) from the payload repo + mirror; the "refuse the USB stick we booted from" guard; the secrets prompt. End with:
  `exec "$KODOS" install --config "$CFG" --binary "$KODOS" --root "${TARGET_ROOT:-/mnt/kodos-target}" "$@"`
  Delete: the index-refresh loop, the `--device`/`--force-wipe` `sed`s, the `generate → lockfile → exec` tail, the static-binary seed, secrets staging, `sync`, `umount`, and the manual confirm/disk-guard (all in `cmdInstall`). Update the header comment to say it delegates to `kodos install`.

- [ ] **Step 3: Update `build/usb/mkinstall-usb.sh`** — change the trailing instruction echo `vi /root/kodos/config/machine.lua` → `alpine-machine.lua` (~line 103). The `cp config/*.lua` staging (line 66) needs no change (glob picks up `alpine-machine.lua`).

- [ ] **Step 4: Delete the superseded configs** — `git rm build/usb/config/machine.lua build/usb/config/target-config.lua build/usb/config/config.lua`. Keep `secrets.json`.

- [ ] **Step 5: Rewrite `build/usb/test-alpine-media.sh`** to the `kodos install` path, mirroring `test-arch-media.sh`. Assert:
  - `sh -n` on `mkinstall-usb.sh` + `run-install.sh`;
  - staged payload has `bin/kodos`, `config/alpine-machine.lua`, `repo/x86_64/APKINDEX.tar.gz`, and **no** `machine.lua`/`target-config.lua`;
  - `grep 'install --config "$CFG" --binary "$KODOS"' run-install.sh`;
  - IR from `generate.lua alpine-machine.lua` (standalone, no `system.lua`) has `configure_repos` with `type=="apk"`, a `partition_disk` with partitions `boot root home swap`, and a `write_file` to `/etc/machine-id`;
  - dry-run + `--force-wipe` through the launcher (pass `--apk "$REPO/vm/apk-tools-static"`), `--force-wipe` reaches the stream, default plan never wipes;
  - the embedded `/etc/kodos/config.lua` (from the IR `write_file`) `dofile`s as a table with no `require("system")`;
  - the live-stick refusal still fires (fake `findmnt`/`lsblk`, as `test-arch-media.sh` does).
  Drop the old greps pinned to the previous script internals and the `machine.lua`/`target-config.lua` checks.

- [ ] **Step 6: Run the gates.**
  `sh build/usb/test-alpine-media.sh` → `ok`; `sh build/usb/test-arch-media.sh` → still `ok` (Arch untouched).

- [ ] **Step 7: Commit.** `git add` the new/modified/deleted files only. Message: `feat(usb): Alpine media installs via kodos install with a standalone config`.

---

### Task 2: Move the config tree out of the binary; repoint `suitetest`

**Files:**
- Move: `executor/lua/{system.lua,home.lua}` → `example/eszkoz/`; `executor/lua/modules/` → `example/eszkoz/modules/`; `executor/lua/packages/` → `example/eszkoz/packages/`
- Modify: `executor/lua/test-generate.lua`, `executor/lua/test-merge.lua`, `executor/lua/test-equivalence.lua`

**Interfaces:**
- Consumes: Task 1's standalone-config precedent (a config that does not `require("system")`); `resolve.load(paths)` (`dofile`s + `deep_merge`s each); `runLuaScript`'s `searchDir → package.path` (luaembed.go:222-225).
- Produces: `example/eszkoz/system.lua` (+ `home.lua`, `modules/`, `packages/`) as the external Alpine reference config; `suitetest` passing against it.

- [ ] **Step 1: `git mv` the tree.**
  `git mv executor/lua/system.lua executor/lua/home.lua example/eszkoz/`
  `git mv executor/lua/modules example/eszkoz/modules`
  `git mv executor/lua/packages example/eszkoz/packages`
  (Confirm `example/eszkoz/` has no pre-existing `modules/`/`packages/`/`system.lua` to collide — verified: it does not.)

- [ ] **Step 2: Rebuild + confirm the binary is toolchain-only.**
  `cd executor && go build ./... && go vet ./... && go build -o kodos-exec . && ./kodos-exec selftest`
  Expected: green. (No toolchain file requires the moved modules — verified; only `system.lua` did.) `suitetest` will now FAIL on the three suites below — that is expected until Step 3.

- [ ] **Step 3: Repoint the three suites at the external tree.** In `test-merge.lua`, `test-generate.lua`, `test-equivalence.lua`:
  - Replace the bare `"system.lua"` base reference with `"../../example/eszkoz/system.lua"` (test-merge.lua:5 `resolve.load({...})`; every `run("system.lua")` / `run("system.lua …")` in test-generate.lua; `load_modular`'s `dofile("system.lua")` in test-equivalence.lua).
  - Add, near the top of each, `package.path = "../../example/eszkoz/?.lua;" .. package.path` so the external tree's `require("modules.users")`/`require("home")`/`require("packages.all-packages")` resolve under the chdir-to-`executor/lua` harness (`suitetest` runs with `searchDir=""`). `require("kodos")`/`require("resolve")` still come from the embedded preload.
  - `test-equivalence.lua` now compares two external forms (`../../example/eszkoz/system.lua` vs `../../example/eszkoz/configuration.lua`).

- [ ] **Step 4: Run the gates.** Rebuild `kodos-exec`, then `cd executor/lua && ../kodos-exec suitetest` → all 8 suites PASS. `cd executor && go test ./...` → green.

- [ ] **Step 5: Pin Review Focus #1** — add to `test-alpine-media.sh` (or a one-off check in this task) a dry-run proving the external modular config loads through the binary:
  `./kodos-exec install --config ../../example/eszkoz/system.lua --dry-run --device /dev/nbd99` must reach the plan without a `require`/module error. (Adjust the path to the binary's cwd.)

- [ ] **Step 6: Commit.** `git add -A` the moves + the three test edits. Message: `refactor: move eszkoz config tree out of the binary into example/eszkoz`.

---

### Task 3: Repoint `tools/drift.sh`

**Files:**
- Modify: `tools/drift.sh`

**Interfaces:**
- Consumes: Task 2's `example/eszkoz/system.lua`.
- Produces: drift check green against the external tree.

- [ ] **Step 1: Establish drift.sh's current state first.** Run `sh tools/drift.sh` on the pre-change tree and record which steps pass. NOTE: its `cd $E && lua $t.lua` (line 58) looks for the test suites in `example/eszkoz/` but they live in `executor/lua/`, and `check-packages.lua … system.lua` expects `system.lua` in `$E`. Determine empirically whether drift.sh is currently functional; do not assume.

- [ ] **Step 2: Repoint.** After Task 2, `system.lua` IS in `$E` (`example/eszkoz/`), so the `check-packages.lua … system.lua …` invocations (lines 54, 57, 63) resolve. Fix the `lua $t.lua` suite invocations to run from the dir that actually holds them (`executor/lua/`) or point `LUA_PATH`/paths accordingly, matching whatever Step 1 showed works.

- [ ] **Step 3: Verify.** `sh tools/drift.sh` → no NEW failures vs the Step 1 baseline (network steps may fail offline; judge on the lua/go steps).

- [ ] **Step 4: Commit.** Message: `chore(tools): drift.sh uses the external eszkoz config`.

---

### Task 4: VM harness repoint  *(riskiest — see spec Open question 1)*

**Files:**
- Modify: `vm/run.sh`, `vm/vm-layer.lua`, `vm/guest-config/config.lua`

**Interfaces:**
- Consumes: Task 2's external `example/eszkoz/system.lua`.
- Produces: `vm/run.sh` install + the guest's day-2 `kodos apply` working without an embedded base.

**Decision (choose before implementing; flag at plan review):** the guest config does `require("system")` (guest-config/config.lua:15) and relies on it being embedded. Two ways to restore it:
- **(A) Ship the base into the guest:** `vm-layer.lua`'s `files` section copies `example/eszkoz/{system.lua,home.lua,modules/,packages/}` into the guest's `/etc/kodos/`, so `require("system")`/`require("modules.*")` resolve via `searchDir=/etc/kodos/`. Guest config unchanged.
- **(B) Standalone guest config:** rewrite `vm/guest-config/config.lua` to not `require("system")` (inline or slim the base). Cleaner, no shipped tree, but changes the VM's base content.

- [ ] **Step 1: Fix `vm/run.sh` host-lua generation.** Lines ~167/180 call `lua generate.lua system.lua …` from `executor/lua/`. Point the base at `../../example/eszkoz/system.lua` and export `LUA_PATH` covering `example/eszkoz/` (for `require("modules.*")`) plus `executor/lua/` (for the toolchain `require`s). Confirm `gen_actions` + `relock` produce a valid stream.

- [ ] **Step 2: Fix the guest day-2 config** per the chosen approach (A or B). For (A): extend `vm-layer.lua`'s `files` to ship the base tree; for (B): rewrite `guest-config/config.lua` standalone.

- [ ] **Step 3: Verify.** If a qemu round is runnable, `sh vm/run.sh` install + in-guest `kodos apply --dry-run` must not error on a missing `system` module. If qemu is not available in this environment, at minimum: `sh -n vm/run.sh`, and `dofile`/generate the guest config the same way the harness does to prove it resolves. Record what was actually verified in the commit.

- [ ] **Step 4: Commit.** Message: `fix(vm): harness uses the external eszkoz config (no embedded base)`.

---

### Task 5: Docs

**Files:**
- Modify: `build/usb/README.md`, `docs/INSTALL.md`

**Interfaces:**
- Consumes: Tasks 1-4 outcomes.
- Produces: docs that match the shipped behavior.

- [ ] **Step 1:** `build/usb/README.md` — Alpine flow now `kodos install` via `run-install.sh` + `alpine-machine.lua`; no embedded-base layering; day-2 = `alpine-machine.lua` at `/etc/kodos/config.lua`.
- [ ] **Step 2:** `docs/INSTALL.md` (PR #62) — already describes `kodos install` as distro-neutral; update the Alpine cells that referenced `machine.lua`/`target-config.lua`/the embedded base to `alpine-machine.lua`, and note the config tree now lives in `example/eszkoz/`.
- [ ] **Step 3:** `sh build/usb/test-alpine-media.sh` still green (it greps some docs). Commit: `docs: Alpine media + config locations`.

---

## Self-Review notes

- **Spec coverage:** config-tree move (Task 2), standalone Alpine media (Task 1), resolver untouched (no task — correct), tests repoint (Task 2), test-alpine-media rewrite (Task 1), drift (Task 3), VM (Task 4), docs (Task 5). All spec sections map to a task.
- **Decision points flagged for plan review:** Task 1 `<MACHINE_ID>` token-vs-literal; Task 4 VM approach (A) vs (B); Task 3 drift.sh current state.
- **Order rationale:** Task 1 is independent (standalone config works against the current binary). Task 2's move transiently breaks `suitetest` (fixed same task) and the VM (fixed Task 4).