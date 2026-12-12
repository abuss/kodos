# Generic package hook/scriptlet replay + user-level replay (#81) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Replace kodos' hardcoded list of Arch post-install "hook" commands with a generic replay of what packages actually ship — `.INSTALL` scriptlets and `/usr/share/libalpm/hooks/*.hook` — and give user-level applies the cache rebuilds they currently never run.

**Architecture:** Three independent seams, no IR/generate/Lua changes (replay is an executor side effect, not an action): (1) `runPostInstalls` (ops.go) already sweeps Alpine `.pre-install`/`.post-install` chrooted into the raw gen tree at create time — it gains Arch `.INSTALL`; (2) `activate_generation`'s arch branch (main.go) gains a generic alpm-hook sweep that deletes most of its curated block; (3) `user.go` gains a small parameterized replay before `runUserSettings`, plus `XDG_DATA_DIRS` so the compiled caches are reachable.

**Tech Stack:** Go stdlib only (`path/filepath`, `strings`, `os/exec`, `slices`). Tests: table-driven `go test`, plus the existing `selftest-hook-ns` chroot fixture (`unshare -r`).

**Spec:** `docs/superpowers/specs/2026-12-11-package-hook-replay-design.md` (approved; amended with the real-package findings below). Closes abuss/kodos#81; carve-outs live in #100 (etc defaults) and #101 (sudo warning).

## Global Constraints

- Branch: continue on `feat/hook-replay` (already carries the spec commits). One commit per task.
- **Never commit the user's dirty WIP**: `example/eszkoz/packages/all-packages.lua`, `example/user/config.lua`, `hosts/new/eszkoz/modules/filesystems.lua`, untracked `hosts/new/ai8g/`, `hosts/new/eszkoz/odin.lua`, old plan docs. Never `git reset --hard` without stashing.
- Real-package facts (verified 2026-12-11 against glib2 2.90.2, gdk-pixbuf2 2.44.8, gtk3 3.24.52, gtk4 4.24.2, shared-mime-info 2.5.1, desktop-file-utils 0.29, ca-certificates-utils 20240618, systemd 262.2, mkinitcpio 42.2, archlinux-keyring 20261204, p11-kit 0.26.6):
  - Arch `.pkg.tar.zst` is a FLAT zstd tar: `.PKGINFO`/`.MTREE`/`.BUILDINFO`/`.INSTALL`/payload all top-level. `.INSTALL` therefore already lands at `store/<pkg>/<ver>/.INSTALL`.
  - `[Action] Exec =` values are ABSOLUTE as shipped (`/usr/bin/glib-compile-schemas /usr/share/glib-2.0/schemas`). Do not prepend or normalize anything.
  - Cache rebuilders declare `Operation = Install`, `Upgrade` **and** `Remove` inside ONE `[Trigger]`. The destructive `*-remove-*.hook` family (`glib-remove-compiled-schemas.hook`, `gdk-pixbuf-remove-loaders-cache.hook`, `60-mkinitcpio-remove.hook`, `shared-mime-info-remove-cache.hook`) declares `Operation = Remove` **only**, and its Exec is `rm --force` of the cache the sweep builds. Filtering on "contains Remove" would run the destroyers; filtering on "Remove must be absent" would skip the rebuilders. The rule is: **run iff some Operation is Install or Upgrade.**
  - `NeedsTargets` hooks (mkinitcpio) read targets on stdin; with no stdin they no-op. That is deliberate: kernel/initramfs stays on `install_bootloader`'s own mkinitcpio path (`archboot.go`). Feed nothing on stdin.
  - systemd's hooks Exec `/usr/share/libalpm/scripts/systemd-hook <op>`; the script's `sysusers`/`tmpfiles` branches do NOT self-skip in a chroot, while its live-only branches (`daemon-reload-*`, `udev-reload`, `sysctl`, `binfmt`, `enqueue-marked`) do (`systemd-detect-virt --chroot`). `36-systemd-modules-load.hook` Execs `systemctl` directly and can never work chrooted.
  - NO 2026 package ships an icon-theme-cache hook (checked: gtk3, gtk4, adwaita-icon-theme, hicolor-icon-theme) — the `gtk-update-icon-cache` loop stays curated.
  - Coverage the sweep ADDS (never had before): `gio-querymodules`, gtk3 immodules, gtk4 querymodules, `systemd-hwdb --usr update`, `journalctl --update-catalog`.
- Policy asymmetry is intentional: `.INSTALL` scriptlets **hard-fail** the apply (Alpine parity — a failed scriptlet means an incomplete generation); the hook sweep and the user replay **never** fail an apply (WARNING + continue). Do not unify them.
- Gate commands: `cd executor && go test ./...`; `go build -o kodos-exec . && ./kodos-exec selftest` (runs the hook fixture through `unshare -r`); Lua suites `cd executor/lua && KODOS_INPROCESS=1 ../kodos-exec suitetest`.

## Review Focus

- A hook that triggers only on Remove must NOT run — it deletes `gschemas.compiled`/`loaders.cache`/the mime db. Pinned by fixture (`remove-only.hook` must not create its marker) and by the parser test using the real `glib-remove-compiled-schemas.hook` text.
- Conversely the Install+Upgrade+Remove-in-one-trigger shape must RUN (that is glib2's own compile hook). Both directions pinned in Task 1.
- Exec values contain `=` and globs (`/usr/share/icons/*/`) — split each line on the FIRST `=` only, and run the value through `sh -c` unchanged.
- The sweep must skip `systemd-hook sysusers`, `systemd-hook tmpfiles` and any `systemctl` Exec: sysusers/tmpfiles are curated with different semantics (hard-fail; restricted `--prefix=` set) and `systemctl` has no PID1 to talk to.
- The sweep is chrooted into the live activated root where `/usr` is a bind onto the new gen tree — that is what makes hook writes land in the generation instead of the on-disk farm. It runs on every `activate_generation`, including rollback streams; every action is an idempotent rebuild.
- `.INSTALL` is a function library: calling it directly executes nothing. The staged copy needs the generated dispatch trailer, and `$1` must be the store version key (`pkgver-rel`, e.g. `1:3.24.52-2`).
- `XDG_DATA_DIRS` for the user tree must keep GLib's own defaults (`/usr/local/share:/usr/share`) appended, or the currently-working system-schema case regresses.
- `gdk-pixbuf-query-loaders` is NOT in the user set (compiled-in `/usr/lib/...` cache and loader paths — documented user-level ceiling).

---

### Task 1: alpm hook parser + filters (`alpmhook.go`)

**Files:**
- Create: `executor/alpmhook.go`
- Test: `executor/alpmhook_test.go`

**Interfaces:**
- Produces:
  - `type hookExec struct { name, exec string }` — `name` is the hook file's base name (messages), `exec` the Exec value verbatim.
  - `func parseAlpmHook(content string) (execs []string, installTriggered bool)` — line scanner: blank lines and `#` comments ignored; `[Section]` headers switch sections (`[Trigger]`/`[Action]`, case-insensitive, unknown sections ignored); keys split on the FIRST `=`. In `[Trigger]`, `Operation = <v>`: `install`/`upgrade` (case-insensitive) set `installTriggered`. In `[Action]`, `Exec = <v>` appends to `execs` (order preserved, multiple `[Action]` blocks accumulate). Everything else (`Type`, `Target`, `Path`, `Depends`, `Description`, `When`, `NeedsTargets`) is ignored.
  - `func alpmHookCurated(exec string) bool` — true if `exec` contains any of `systemd-sysusers`, `systemd-tmpfiles`, `systemctl`, `systemd-hook sysusers`, `systemd-hook tmpfiles`.
  - `func collectAlpmHookExecs(hooksDir string) []hookExec` — `filepath.Glob(filepath.Join(hooksDir, "*.hook"))` (Glob returns filename-sorted order, matching alpm's), read each file (read error → `fmt.Printf("WARNING: hook %s: %v (skipping)\n", base, err)` and continue), `parseAlpmHook`; skip whole hook when `!installTriggered`; skip individual Exec when `alpmHookCurated`.

- [ ] **Step 1: Write the failing tests** in `executor/alpmhook_test.go` — table-driven over `parseAlpmHook` with verbatim real hook text, plus a `collectAlpmHookExecs` test over a temp dir:
  - glib2's compile hook (`[Trigger] Type = Path / Operation = Install / Operation = Upgrade / Operation = Remove / Target = usr/share/glib-2.0/schemas/*.xml` + `[Action] … Exec = /usr/bin/glib-compile-schemas /usr/share/glib-2.0/schemas`) → `installTriggered == true`, exactly one exec, value byte-identical.
  - glib2's remove hook (`[Trigger] Type = Package / Operation = Remove / Target = glib2` + `Exec = /usr/bin/rm --force /usr/share/glib-2.0/schemas/gschemas.compiled`) → `installTriggered == false`, so it must never be run.
  - systemd's `36-systemd-modules-load` shape (`Exec = /usr/bin/systemctl --system restart systemd-modules-load.service`) → `alpmHookCurated == true`; same for `/usr/share/libalpm/scripts/systemd-hook sysusers` and `... tmpfiles`.
  - mkinitcpio's install shape (two `[Trigger]` blocks, first with `Operation = Remove`, second with `Install`/`Upgrade`, `NeedsTargets` line in `[Action]`) → runs, one exec.
  - multi-`Exec` file → both execs in file order; Exec value containing `=` (e.g. `Exec = /usr/bin/foo --opt=x /usr/share/x`) keeps the `=`.
  - `collectAlpmHookExecs`: write `90-second.hook`, `00-first.hook`, `remove-only.hook` (Remove-only trigger), `curated.hook` (`systemctl` Exec) into a temp dir → result order is `00-first`, `90-second` with their Execs; `remove-only`/`curated` absent. Unreadable fixture (write `broken.hook` then `os.Chmod(path, 0)`) → still returns the good hooks and does not fail.

- [ ] **Step 2: Run to verify RED** — `cd executor && go test ./... -run 'AlpmHook'`; expect compile failure (undefined functions).
- [ ] **Step 3: Implement** `executor/alpmhook.go`. Header comment: what alpm hooks are, that kodos never runs pacman so nothing else runs them, the two filters with the remove-hook evidence, and the "Exec is absolute as shipped, globs expand under sh -c, NeedsTargets gets no stdin" facts. Keep the scanner ~35 lines.
- [ ] **Step 4: Run to verify GREEN** — `go test ./...` whole package green.
- [ ] **Step 5: Commit** — `git add executor/alpmhook.go executor/alpmhook_test.go && git commit -m "executor: alpm hook parser + Operation/skip filters (#81)"`

### Task 2: sweep runner + chroot fixture

**Files:**
- Modify: `executor/alpmhook.go` (add the runner)
- Modify: `executor/selftest.go` (`selftestHookSweepNS`, append a third sub-fixture after the existing shipped-etc one)

**Interfaces:**
- Consumes: `collectAlpmHookExecs` (Task 1), `e.chrootSh(dir, script)` (ops.go:1106 — `dir != e.s.chroot` skips the mount dance, `cmd.Dir = dir` so `/` and relative paths resolve inside the tree, PATH is the target's own).
- Produces: `func (e *executor) runAlpmHookSweep(dir string)` — collects from `filepath.Join(dir, "usr/share/libalpm/hooks")`, runs each Exec via `e.chrootSh(dir, h.exec)`, on error `fmt.Printf("WARNING: hook %s: %v (continuing)\n", h.name, err)`. Returns nothing: the sweep cannot fail an apply.

- [ ] **Step 1: Write the failing fixture** — in `selftestHookSweepNS`, after the existing `(b)` shipped-etc block, add a `(c)` block in its own `{ }` scope following the same shape: fresh `genDir4 := filepath.Join(chroot, "kod", "generation", "4")` (note: `genDir3`/`e4` names are already taken inside `(b)`'s scope — use 4/5), `mkdir -p` for `bin sbin etc tmp usr/share/libalpm/hooks`, `os.WriteFile(genDir4/bin/busybox, src, 0o755)`, `stageMuslInterp(genDir4)`, `meta4 := &metadata{Generation: 4}`, `e5 := &executor{s: s, meta: meta4, hookRunlevels: map[string]bool{}}`, `toInstall4 := map[string]string{"busybox": "1.0"}`:
  - restore the busybox link hook first (as the `(b)` block does) so `/bin/sh` exists, then `check(e5.runPostInstalls(genDir4, toInstall4) == nil, ...)`.
  - write fixture hooks into `genDir4/usr/share/libalpm/hooks/`:
    - `00-first.hook`: `[Trigger]\nOperation = Install\nTarget = usr/share/first/*\n\n[Action]\nWhen = PostTransaction\nExec = /bin/sh -c 'echo first >> /hookorder'\n`
    - `40-broken.hook`: `[Trigger]\nOperation = Install\n\n[Action]\nExec = /bin/definitely-not-here\n` (must warn and let the sweep CONTINUE past it)
    - `90-second.hook`: same as `00-first` with `Exec = /bin/sh -c 'echo second >> /hookorder'`
    - `remove-only.hook`: `[Trigger]\nType = Package\nOperation = Remove\nTarget = gone\n\n[Action]\nExec = /bin/sh -c 'touch /SHOULD_NOT_EXIST'\n`
    - `curated.hook`: `[Trigger]\nOperation = Install\n\n[Action]\nExec = /usr/bin/systemctl --system restart foo.service\n` (must never execute)
  - `e5.runAlpmHookSweep(genDir4)` (no error return), then assert: `genDir4/hookorder` content is exactly `"first\nsecond\n"` (order held, both ran, the sweep continued past the broken hook), and `genDir4/SHOULD_NOT_EXIST` is absent (Remove-only hook filtered; the curated one is filtered by the same collector test).
- [ ] **Step 2: Run to verify RED** — `cd executor && go build -o kodos-exec . && unshare -r ./kodos-exec selftest-hook-ns`; expect compile failure (no `runAlpmHookSweep`), then after the runner exists: fixture FAIL.
- [ ] **Step 3: Implement** the runner in `alpmhook.go` (doc comment: runs at activate time against the live root whose `/usr` bind points at the new gen tree; never fails an apply).
- [ ] **Step 4: Run to verify GREEN** — `unshare -r ./kodos-exec selftest-hook-ns` prints `PASS:`; also `./kodos-exec selftest` (it re-runs the fixture through `unshare -r`) and `go test ./...` stay green.
- [ ] **Step 5: Commit** — `git add executor/alpmhook.go executor/selftest.go && git commit -m "executor: alpm hook sweep runner + chroot fixture (#81)"`

### Task 3: wire the sweep into `activate_generation` (delete most of the curated block)

**Files:**
- Modify: `executor/main.go` (`case "activate_generation"`, arch block ~:431-495)

**Interfaces:**
- Consumes: `e.runAlpmHookSweep` (Task 2), `e.chrootSh`, `e.s.chroot`.
- Produces: nothing new; the arch activation output gains per-hook tool output (`Compiling GSettings XML schema files...` etc.) and `WARNING: hook <name>: ...` lines on failures.

- [ ] **Step 1: Cut the covered commands.** Delete these from the arch block (the sweep covers them with the packages' own Exec lines): `update-ca-trust` (shipped as `40-update-ca-trust.hook` by ca-certificates-utils — NOT a scriptlet), `glib-compile-schemas`, `gdk-pixbuf-query-loaders --update-cache`, and the last two entries (`update-desktop-database`, `update-mime-database`) of the three-entry `for _, hook := range []struct{ desc, cmd string }` loop.
- [ ] **Step 2: Keep the three curated survivors**, with comments saying why:
  - `systemd-sysusers` (hard-fail `return fmt.Errorf("activate_generation: systemd-sysusers: %w", err)`) and `systemd-tmpfiles --create --prefix=/run --prefix=/var` (WARNING) — boot-critical pair, deliberately not WARNING-tolerant, and the packaged hook runs a broader `--create`.
  - the icon-theme loop as ONE direct `chrootSh` call (drop the `[]struct` loop now that it holds one entry), comment: `// No 2026 Arch package ships an icon-cache hook (gtk3/gtk4/adwaita/hicolor checked), so this one stays curated.`
- [ ] **Step 3: Add the sweep** after them:
  ```go
  // Generic replay of the alpm transaction hooks the packages ship
  // (schemas, mime/desktop dbs, ca trust, gio/gtk module caches, hwdb…):
  // kodos never runs pacman, so nothing else would. Absolute Exec paths,
  // chrooted into the live root (its /usr bind is the new gen tree),
  // idempotent rebuilds, never fatal: a missing cache is a degraded app,
  // not an unbootable machine.
  e.runAlpmHookSweep(e.s.chroot)
  ```
  Keep `locale-gen` where it is (before the pair; hard-fail, needs the live /etc).
- [ ] **Step 4: Verify** — `cd executor && go vet ./... && go test ./...` green; `unshare -r ./kodos-exec selftest-hook-ns` still PASS (the sweep itself is fixture-covered, the wiring is a thin call); `./kodos-exec selftest` green; `cd lua && KODOS_INPROCESS=1 ../kodos-exec suitetest` green (plan output untouched — replay is not an action).
- [ ] **Step 5: Commit** — `git add executor/main.go && git commit -m "executor: generic alpm hook sweep replaces the curated arch replay list (#81)"`

### Task 4: Arch `.INSTALL` scriptlet replay in `runPostInstalls`

**Files:**
- Modify: `executor/ops.go` (`runPostInstalls` ~:1191-1260)
- Modify: `executor/selftest.go` (`selftestHookSweepNS`: add the arch `.INSTALL` assertion to the `(c)` sub-fixture from Task 2)
- Test: `executor/ops_test.go` (append)

**Interfaces:**
- Produces: `func archInstallDispatch(content []byte, version string) []byte` — `.INSTALL` bytes + trailer:
  ```sh

  # kodos: an arch .INSTALL is a function library; pacman sources it and calls
  # the functions with the full pkgver-rel as $1. kodos rebuilds a fresh
  # generation every apply, so the install functions are always the right
  # ones — there is no upgrade in this model.
  for kodos_fn in pre_install post_install; do
  	if command -v "$kodos_fn" >/dev/null 2>&1; then "$kodos_fn" '<version>'; fi
  done
  ```
- Inside `runPostInstalls`: factor the existing "stage at `<gen>/tmp/<name>`, `chrootExecScript`, fall back to `chrootSh`, remove" body into one helper used by BOTH the apk `.pre-install`/`.post-install` loop and the new arch branch, so the exec-with-fallback logic exists once. New branch per package (after the apk kinds loop):
  ```go
  if script := filepath.Join(e.s.store(), p, toInstall[p], ".INSTALL"); lexists(script) {
      content, err := os.ReadFile(script)
      if err != nil {
          return err
      }
      // …stage archInstallDispatch(content, toInstall[p]) as
      // ".kodos-install-<pkg>.sh" through the same helper, print
      // ".install: <pkg>", and on failure return
      // fmt.Errorf(".install %s: %w", p, err) — hard-fail, Alpine parity.
  }
  ```
  No ordering change: the existing busybox-first + sorted-names sweep already covers arch packages (their scriptlets need only `/bin/sh`, and the fallback path provides it).

- [ ] **Step 1: Write the failing tests** in `executor/ops_test.go` — behavioral, no chroot needed (host `/bin/sh` runs the composed script):
  - `post_install() { echo "$1" > "$MARKER"; }` + version `1:3.24.52-2` → write `archInstallDispatch(content, "1:3.24.52-2")` to a temp 0755 file, run `exec.Command("/bin/sh", path)`, assert exit 0 and the marker content is `1:3.24.52-2`.
  - scriptlet defining only `pre_install` → the guard runs it (marker written) and no error.
  - scriptlet defining neither (e.g. only `post_upgrade`) → exit 0, no marker (guards hold).
  - `archInstallDispatch` output starts with the original bytes verbatim (a scriptlet with a `#!/bin/sh` shebang keeps working through `chrootExecScript`).
- [ ] **Step 2: Run to verify RED** — `cd executor && go test ./... -run 'ArchInstall'`; expect compile failure.
- [ ] **Step 3: Implement** `archInstallDispatch` + the `runPostInstalls` branch (helper extraction in the same commit). Update the function's doc comment: it now sweeps Alpine scriptlets AND arch `.INSTALL` libraries, and scriptlets assume CWD is the install root (`archlinux-keyring` uses root-relative paths like `usr/bin/pacman-key`; `chrootSh`/`chrootExecScript` already give `/` as CWD).
- [ ] **Step 4: Add the chroot assertion** — in `selftestHookSweepNS`'s `(c)` block, a store entry at `storeDir/archPkg/2.4.0-1/.INSTALL` (the store path IS `store/<pkg>/<version>`, so the dir name must equal the `toInstall4` value) containing `post_install() { echo "$1" > /etc/installmarker; }`, plus `toInstall4["archPkg"] = "2.4.0-1"` before `runPostInstalls`. Assert `genDir4/etc/installmarker` content is exactly `2.4.0-1` — this pins both the dispatch trailer and the `$1` value (the store version key).
- [ ] **Step 5: Run to verify GREEN** — `go test ./...`; `go build -o kodos-exec . && ./kodos-exec selftest` and `unshare -r ./kodos-exec selftest-hook-ns` both PASS.
- [ ] **Step 6: Commit** — `git add executor/ops.go executor/ops_test.go executor/selftest.go && git commit -m "executor: replay arch .INSTALL scriptlets at create time (#81)"`

### Task 5: user-level replay + XDG_DATA_DIRS

**Files:**
- Modify: `executor/user.go` (new `runUserHookReplay`; call site after `activateUserUsr` ~:622 and before `runUserSettings` ~:658; `environmentLine()` ~:1140)
- Test: `executor/user_test.go` (new `TestRunUserHookReplay`; update `TestEnvironmentLine` ~:1255 expected string)

**Interfaces:**
- Produces:
  - `func runUserHookReplay(usrTree string)` — `usrTree` is `$HOME/.local/usr` (the profile's own `/usr`). One local closure `run(tool string, args ...string)`: skip silently unless `lexists(filepath.Join(usrTree, "bin", tool))`, else `exec.Command` with `cmd.Env = append(os.Environ(), "PKGSYSTEM_ENABLE_FSYNC=0")`; on error `fmt.Printf("WARNING: user hook %s: %v: %s (continuing)\n", tool, err, strings.TrimSpace(string(out)))` from `CombinedOutput`. Never returns an error.
  - The four actions, all paths under `usrTree`, dirs guarded by `lexists`:
    - `bin/glib-compile-schemas` on `share/glib-2.0/schemas`
    - `bin/gtk-update-icon-cache -q <dir>` for each `filepath.Glob(usrTree + "/share/icons/*")` holding `index.theme`
    - `bin/update-desktop-database --quiet <usrTree>/share/applications`
    - `bin/update-mime-database <usrTree>/share/mime`
  - Doc comment carries the two "why not more generic" facts (hook Exec args are absolute `/usr/...` paths; `gdk-pixbuf-query-loaders` excluded: compiled-in cache + loader paths) plus the `ponytail:` upgrade path (parse the tree's own `usr/share/libalpm/hooks/*.hook` and rewrite absolute args if the set outgrows this).
  - `environmentLine()` gains a fourth line:
    `export XDG_DATA_DIRS="$HOME/.local/usr/share:/usr/local/share:/usr/share${XDG_DATA_DIRS:+:$XDG_DATA_DIRS}"`
  - At the call site, before the replay:
    ```go
    userShare := filepath.Join(home, ".local", "usr", "share")
    xdg := userShare + ":/usr/local/share:/usr/share"
    if old := os.Getenv("XDG_DATA_DIRS"); old != "" {
        xdg += ":" + old
    }
    os.Setenv("XDG_DATA_DIRS", xdg)
    runUserHookReplay(filepath.Join(home, ".local", "usr"))
    ```
    with a comment naming the failure it fixes (odin: `SKIP dconf: No schemas installed` ×35 — settings ran before the schema cache existed, and GLib could not see the user tree at all). GLib's own defaults stay appended, otherwise system schemas stop resolving.

- [ ] **Step 1: Write the failing tests** in `executor/user_test.go`:
  - `TestRunUserHookReplay`: temp `root`; stub tools `root/bin/{glib-compile-schemas,gtk-update-icon-cache,update-desktop-database,update-mime-database}` written as `#!/bin/sh\nprintf '%s %s\n' "<tool>" "$*" >> <abs log path>\n` (0755). Seed `root/share/glib-2.0/schemas`, `root/share/icons/hicolor/index.theme`, `root/share/icons/empty/` (NO index.theme), `root/share/applications`, `root/share/mime`. Call `runUserHookReplay(root)`; assert the log holds the four tool lines with the tree-root paths, and that `gtk-update-icon-cache` ran ONLY for `hicolor`.
  - Absent tool: remove `root/bin/update-mime-database`, re-run, assert no new mime line and (implicitly) no panic.
  - Failing tool: replace the glib stub with `#!/bin/sh\nexit 3\n` and re-run: the remaining hooks still appear in the log (WARNING-tolerant).
  - `TestEnvironmentLine`: add the `XDG_DATA_DIRS` line to the expected string (exact).
- [ ] **Step 2: Run to verify RED** — `cd executor && go test ./... -run 'UserHookReplay|EnvironmentLine'`; expect compile failure / env mismatch.
- [ ] **Step 3: Implement** `runUserHookReplay`, the env lines, and the call site (order: `activateUserUsr` → set `XDG_DATA_DIRS` → replay → flatpak block stays where it is → `runUserSettings`).
- [ ] **Step 4: Run to verify GREEN** — `go test ./...` green, including the user-apply end-to-end tests that pin `~/.kodos/environment` (`user_test.go:939`, `:1543` compare against `environmentLine()`, so they follow automatically).
- [ ] **Step 5: Commit** — `git add executor/user.go executor/user_test.go && git commit -m "user: replay package cache hooks after farm activation, export XDG_DATA_DIRS (#81)"`

### Task 6: full gate, push, PR

- [ ] **Step 1: Full gate** — `cd executor && go vet ./... && go test ./... && go build -o kodos-exec . && ./kodos-exec selftest && unshare -r ./kodos-exec selftest-hook-ns`; `cd lua && KODOS_INPROCESS=1 ../kodos-exec suitetest`. Known pre-existing local-only failure: `test-equivalence` (user's dirty `example/eszkoz/packages/all-packages.lua`) — if it fails, confirm it fails identically on `main` before calling it pre-existing.
- [ ] **Step 2: `git status` audit** — staged diff touches only: `executor/alpmhook*.go`, `executor/main.go`, `executor/ops*.go`, `executor/selftest.go`, `executor/user*.go`, the spec/plan docs. The user's WIP files must still be dirty-and-uncommitted.
- [ ] **Step 3: Push + PR** — `git push -u origin feat/hook-replay`, then `gh pr create --title "Generic package hook/scriptlet replay (#81)" --body "…"` summarizing: scriptlet replay at create time, generic hook sweep at activate (Operation + skip filters), user-level replay + XDG_DATA_DIRS, and `Closes #81`. `gh pr create` output is noisy (event-listen preview) — confirm with `gh pr list --head feat/hook-replay`. Do not merge; the user merges.
- [ ] **Step 4: Manual acceptance (odin, user-driven — record in the PR)** — arch apply: `gschemas.compiled`, `loaders.cache`, `gvfb`-style mime cache and `/etc/ssl/certs/ca-certificates.crt` present in the new gen tree; `kodos user apply`: the 35 `SKIP dconf` lines gone with no manual `glib-compile-schemas` workaround.

## Deferred by design

- Hook Target matching (wrong for the rerun-everything model), user-level `.INSTALL` replay, gdk-pixbuf at user level, Alpine behavior changes, #100 (etc defaults) and #101 (sudo warning).
