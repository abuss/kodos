# User-level installation (#14) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) checkboxes syntax for tracking.

**Goal:** `kodos user apply|status|rollback|shell` — declarative per-user package installs + $HOME symlink farm, no root.

**Architecture:** Slim user path (spec approach B): reuse the shipped primitives — `reposFromStream`/`streamIndexes`, lockfile.lua via the scratch-layer trick, `fetchMissing` with the per-user store (PR #45), `currentGeneration`/`generation.json` conventions — rooted at `~/.kodos`. System apply is never touched.

**Tech Stack:** Go (executor/), embedded Lua (executor/lua/), no new dependencies.

**Spec:** `docs/superpowers/specs/2026-12-02-user-level-install-design.md`

## Global Constraints

- No root writes: everything lands in `~/.cache/kodos/**`, `~/.kodos/**`, farm links under `$HOME`.
- Farm conflicts never clobber: refusal + `<rel>.kodosnew` + `REFUSED <rel>` line; apply exits 0.
- User repos are append-only; system indexes fetched first, "first index wins" makes conflicts favor the system.
- `k.aur(...)`/`k.flatpak(...)` tags and a redefined system repo name are named rejections, never silent drops.
- Gates on every task: `cd executor && go build && go vet ./... && go test ./... && ./kodos selftest && ./kodos suitetest` (8/8 PASS expected).
- Commit per task on branch `feat/user-level-install`.

## Review Focus

- Foreign real file at a managed `$HOME/<rel>` → keep the user's file, write `.kodosnew`, print REFUSED, exit 0 (Task 5).
- `current` alias broken (target dir missing) → status/rollback say BROKEN, never guess a generation (Task 1).
- User extra repo carries a name the system repos also carry → system version wins in the lock (Task 4).
- `files.path` escaping $HOME (`../x`, `/x`) → schema error before any write (Task 3).
- No user config AND no system seed for this user → named error, nothing stamped (Task 4).
- `HOME` unset → named error at the first entry point, no `$HOME`-empty paths (Task 4).
- After rollback, `~/.kodos/environment` lists the OLD generation's store paths, not the rolled-forward ones (Task 6).

---

### Task 1: Generalize `currentGeneration` + user paths

**Files:**
- Modify: `executor/manage.go` (`currentGeneration`, ~line 37, and its callers)
- Test: `executor/user_test.go` (new)

**Interfaces:**
- Consumes: nothing new.
- Produces: `func currentGeneration(chroot, genDir string) (n int, why string)` — same semantics; link = `genDir/current`; an ABSOLUTE link target resolves against `chroot` (legacy `/kod/generation/N`), a RELATIVE target against `genDir` (user alias `N`). `func userKodosDir() (string, error)` in user.go stub file — `$HOME/.kodos`, error `"user: HOME is not set"`.

- [ ] **Step 1:** Write `TestCurrentGenerationRelative` + `TestCurrentGenerationLegacyAbsolute` + BROKEN cases in `user_test.go` (temp tree, targets `N` and `/kod/generation/N`), run → FAIL (signature).
- [ ] **Step 2:** Change the signature and both resolution paths; update the call sites (`manage.go` callers pass `filepath.Join(chroot, "kod", "generation")`). Run → PASS, gates green.
- [ ] **Step 3:** Commit `user: generalize currentGeneration for relative alias targets`.

### Task 2: `planFarm` (pure farm planning)

**Files:**
- Create: `executor/user.go` (types + planFarm; cmdUser lands in Task 4)
- Test: `executor/user_test.go`

**Interfaces:**
- Produces:
  ```go
  type linkState uint8
  const (linkAbsent linkState = iota; linkManaged; linkForeign) // managed = symlink whose target starts with ~/.kodos/generation/
  type farmOp uint8
  const (farmLink farmOp = iota; farmUnlink; farmRefuse)
  type farmAction struct{ op farmOp; rel string }
  func planFarm(oldFiles, newFiles []string, state map[string]linkState) []farmAction // sorted by rel; old∩new managed rels get no action (alias move handles them)
  ```
  A `newFiles` rel with `linkForeign` yields `farmRefuse` (caller writes `<rel>.kodosnew` + links nothing). `oldFiles` rels not in `newFiles` with `linkManaged` yield `farmUnlink`; with `linkForeign` — no action (never touch user files).

- [ ] **Step 1:** Table-driven `TestPlanFarm` in `user_test.go`: create links, refuse foreign, unlink stale managed, keep current managed, ignore stale foreign; run → FAIL.
- [ ] **Step 2:** Implement planFarm; run → PASS + gates.
- [ ] **Step 3:** Commit `user: pure farm planner (link/unlink/refuse)`.

### Task 3: `userconf.lua` + user schema validation

**Files:**
- Create: `executor/lua/userconf.lua`
- Modify: `executor/lua/validate.lua` (add `validate.validateUser(env)`)
- Test: `executor/lua/test-userconf.lua` (new, follows test-lock.lua invocation style)

**Interfaces:**
- Produces (consumed by Go in Task 4): `runLuaScript("userconf.lua", []string{systemEntryAbs, userEntryAbsOrEmpty, username, systemRepoNamesJSON}, confDir)` → JSON `{ "packages": [{"repo":"base","name":"sl"}...], "files": {"<key>":{"path":...,"content":...,"mode":...}}, "repos": [{"name","type","mirror","branches":[...],"src"}] }`.
- Semantics: `dofile` system config, take `users[<username>].environment` as seed (missing → empty seed); `dofile` user config (missing file + empty seed → `USER ERROR: no user config (<path>) and no users.<name>.environment seed`). Merge per-key: `packages` user-wins-replaces (both present), `files` dict merged user-wins per key, `repos` dict merged with **collision = error** `"USER ERROR: repos are append-only: cannot redefine <name>"`.
- `validateUser` asserts: `packages` = tagged_list with `repo` NOT `aur`/`flatpak` (`"SCHEMA ERROR: $.packages[i]: aur/flatpak packages are system-level for now"`); `files` record path/content/mode with path relative and no `..` segment (`"SCHEMA ERROR: $.<files.key>.path: must stay inside $HOME"`); `repos` entries apk/arch shape only; unknown top-level keys rejected.

- [ ] **Step 1:** Write `test-userconf.lua` asserts for: seed-only, user-only, user-replaces-seed packages, files merge, repo collision error, path-escape errors, aur/flatpak tag rejection, empty-empty error. Run (luaembed test runner / `./kodos suitetest` wiring — add to the suite list if required) → FAIL.
- [ ] **Step 2:** Implement userconf.lua + validateUser; run → PASS.
- [ ] **Step 3:** Commit `user: userconf.lua merge+validate (append-only repos, home-path rules)`.

### Task 4: `kodos user apply` — resolve (userconf → indexes → lock)

**Files:**
- Modify: `executor/user.go`, `executor/main.go` (`case "user": cmdUser(os.Args[2:])`, helpText entry), `executor/shell.go` (extract the scratch-layer+lock into a shared helper)
- Test: `executor/user_test.go`

**Interfaces:**
- Consumes: Task 1 `userKodosDir()`; Task 3 userconf JSON; existing `reposFromStream`, `streamIndexes`, `resolveConfig`, `pkgPin`.
- Produces:
  ```go
  // shell.go: extracted from cmdShell; cmdShell refactored to call it (no behavior change)
  type pkgWant struct{ name, version string }
  func lockWants(entry, confDir string, indexes []string, wants []pkgWant) (map[string]pkgPin, error)
  // user.go
  type userRepo struct{ name, repoType, mirror, src string; branches []string } // shape mirrors localRepoRef (apply.go) plus mirror/branches
  func cmdUser(args []string) error // sub-dispatch apply|status|rollback|shell
  func userApply(args []string) error // flags: -config FILE.lua (default ~/.config/kodos/config.lua)
  func userIndexes(extra []userRepo, tmp string) ([]string, error) // extra repo indexes appended AFTER system ones; arch: fetchArchIndexes, apk: fetchIndexes, src local repos like streamIndexes
  ```
  This task ends at: pins map resolved + printed (`pin <name> <version>` lines); stamping/activation = Task 5 (guard: after lock, this task's `userApply` returns nil with a `// Task 5: stamp+activate` marker — replaced next task).

- [ ] **Step 1:** Unit tests in `user_test.go`: (a) `TestUserIndexesOrder` — fake system + extra repos → indexes list has system first, extras appended; (b) name-conflict case using the offline `vm/repo` fixture: user extra local repo `src` carries `dummy`, system fixture too → locked pin comes from the SYSTEM fixture (Review Focus); (c) no-config-no-seed → named error string; (d) HOME unset → `userKodosDir` error. Run → FAIL.
- [ ] **Step 2:** Extract `lockWants` from shell.go (cmdShell calls it; run shell unit tests to prove no behavior change), wire userconf.lua + config resolution + userIndexes + lockWants into userApply through the print-pins stage. Run tests → PASS + gates.
- [ ] **Step 3:** Commit `user: user apply resolution path (userconf layers + append-only indexes + lock)`.

### Task 5: Stamp + activate (generation, farm, environment, prune)

**Files:**
- Modify: `executor/user.go`
- Test: `executor/user_test.go`

**Interfaces:**
- Consumes: Task 2 `planFarm`; Task 4 pins; shipped user-store slice (`shellStorePath`, `system{storeDir}`, two-store bin lookup from `shellBinDirs`); `metadata`/`loadMetadata`.
- Produces:
  - `~/.kodos/generation/<N>/generation.json` (metadata: SchemaVersion 1, Generation N, Distro from stream, Packages=pins, KernelArgs=[]) and `~/.kodos/generation/<N>/home/<rel>` files (mode from config, default 0644).
  - alias: `os.Symlink("<N>", ~/.kodos/generation/current)` (relative target; Task 1 resolves it).
  - `func activateFarm(home string, genDir string, old, new []string) (refused []string, err error)` — planFarm + filesystem effects; refuse writes `<home>/<rel>.kodosnew` and prints `REFUSED <rel>`.
  - `~/.kodos/environment`: `export PATH="<bins in sorted manifest order, system-store-first>:$PATH"`.
  - fetch via `fetchMissing` before stamping; prune old generations keeping 5 (ponytail comment: read system `generations.keep` when someone needs it).

- [ ] **Step 1:** Unit tests with temp HOME: stamp gen → alias flips → farm links under fake $HOME; pre-existing foreign real file at managed rel → REFUSED line + `.kodosnew` written + link NOT touched + apply continues (Review Focus); second apply replaces link target; `environment` content lists the two-store-resolved bin paths in sorted order. Run → FAIL.
- [ ] **Step 2:** Implement fetch+stamp+activateFarm+environment+prune inside userApply. Run → PASS + gates.
- [ ] **Step 3:** Integration smoke (plain `abuss`, this box): user config with `k.base("sl")` + one `files` entry + local `src` extra repo serving the `vm/repo` dummy → apply fetches offline dummy + sl from mirror, farm links land under a temp `$HOME` (`HOME=$TESTDIR` run), `environment` PATH correct, `ls /kod` unchanged, zero root writes. Report evidence.
- [ ] **Step 4:** Commit `user: generation stamping, symlink farm activation, environment file`.

### Task 6: `kodos user status` + `kodos user rollback`

**Files:**
- Modify: `executor/user.go`
- Test: `executor/user_test.go`

**Interfaces:**
- Consumes: Task 1 `currentGeneration(userRoot-as-chroot, genDir)`; `loadMetadata`; Task 5 activation pieces.
- Produces: `userStatus` (current gen or BROKEN line, generation list, manifest pins, managed home files list from the gen's `home/` tree), `userRollback(args)` (explicit N or previous readable gen; flip → `activateFarm` → rewrite `environment`).

- [ ] **Step 1:** Unit tests on a temp tree: status prints current + pins; broken alias (`current` → missing dir) → `BROKEN` line, rollback refuses (Review Focus); rollback N flips alias, swaps farm links, `environment` shows the OLD gen's store paths (Review Focus). Run → FAIL.
- [ ] **Step 2:** Implement; run → PASS + gates.
- [ ] **Step 3:** Smoke: apply twice (two files versions), rollback, assert link target + environment swapped back.
- [ ] **Step 4:** Commit `user: status and rollback with farm+environment re-activation`.

### Task 7: `kodos user shell`

**Files:**
- Modify: `executor/user.go`, `executor/shell.go` (extract exec tail), `executor/main.go` (helpText)
- Test: `executor/user_test.go`, existing `shell_test.go`

**Interfaces:**
- Produces:
  ```go
  // shell.go: extracted from cmdShell (PATH prefix + $SHELL default + LookPath + syscall.Exec)
  func execWithBinDirs(bins []string, argv []string) error
  ```
  `userShell`: read current user manifest (BROKEN/absent → named error), bins = two-store lookup over manifest order, `execWithBinDirs`.

- [ ] **Step 1:** Test that `execWithBinDirs` prepends PATH and LookPath resolves a store dir binary (use a fake script in a temp "store" dir). Run → FAIL.
- [ ] **Step 2:** Extract + wire; `kodos user shell -- <tool> --version` smoke using Task 5's applied profile. Run → PASS + gates.
- [ ] **Step 3:** Commit `user: user shell runs the whole profile on PATH`.

### Task 8: Finish: helpText/docs pass, evidence, PR

- [ ] **Step 1:** helpText block for `kodos user ...` matching the spec verbs; shell.go/user.go header comments cross-reference the spec.
- [ ] **Step 2:** Full gates once more on the branch tip; record the smoke evidence (offline fixture apply + REFUSED conflict + rollback + user shell + zero-system-write proof) in the PR body referencing #14 ("full scope now covered except user-level AUR — link the follow-up").
- [ ] **Step 3:** Push branch, open PR; post nothing to #14 until merge (evidence comment on merge day, as usual).
