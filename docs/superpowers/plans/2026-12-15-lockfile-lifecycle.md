# Lockfile lifecycle implementation plan (#103, PR 1)

Spec: `docs/superpowers/specs/2026-12-14-lockfile-lifecycle-design.md`
Branch: `feat/lockfile-lifecycle` (spec commit `2f68a1c` on top of `396b65f`).

## Working rules for the implementer

- **TDD, red first.** Each task: write the failing test, watch it fail, implement, watch it pass, commit. One commit per task, message style `lock: <what>` or `lockfile: <what>`.
- **Never `git add -A`, never stash, never reset --hard.** The tree carries ~30 uncommitted user-WIP entries (`example/eszkoz/packages/all-packages.lua`, `example/user/config.lua`, `hosts/new/**`, root `*.md`, untracked `example/eszkoz/*.lua`, `example/eszkoz/backends/`, `hosts/new/ai8g/`). Stage ONLY the files a task names.
- **A corruption process has repeatedly rewound branch refs and working-tree files.** Before each commit run `git log --oneline -1` and confirm the parent is the commit you expect; if a file you did not touch shows as modified with content reverting merged work, `git checkout HEAD -- <file>` it (verify the diff is a pure revert of merged commits first).
- Verbatim strings tests depend on (do not reword): `LOCK ERROR: lock consumption is arch-only for now`, `LOCK ERROR: config requests `, `LOCK ERROR: config no longer requests `, `LOCK ERROR: lock pins `, `kind": "kodos-lock"`, `UNPINNED`.
- `lua/` is `//go:embed`-ed: after ANY lua edit, `cd executor && go build -o kodos-exec .` before running lua-dependent Go code or the embedded suites. Plain `lua test-validate.lua` works for suites that don't need the `kodos_run` global; `./kodos-exec lua <suite>` (or `suitetest`) for the rest. `test-equivalence` fails on dirty example WIP — pre-existing, skip it.
- Existing gofmt diffs in `store.go`, `apply.go`, `install_test.go` are pre-existing — run `gofmt -l` only on files you touch and fix those.
- Full gates at the end of every task (cheap ones inline, full suite at task end):
  `cd executor && go test . && go vet . && ./kodos-exec suitetest` (suitetest skips nothing; `test-lock` self-skips when `/tmp/opencode/*-324.apkindex` are missing — fine) and `unshare -r ./kodos-exec selftest` before the final push.

## Task 1 — Go lockfile type: load/validate/write

**Files:** `executor/lockcmd.go` (new), `executor/lockcmd_test.go` (new).

Types and functions (exact names):

```go
type lockFile struct {
    SchemaVersion    int              `json:"schema_version"`
    Kind             string           `json:"kind"`
    Distro           string           `json:"distro"`
    SourceGeneration int              `json:"source_generation,omitempty"`
    RecordedAt       string           `json:"recorded_at"`
    Requested        []string         `json:"requested"`
    Packages         map[string]pkgPin `json:"packages"`
}

func lockPathFor(rootAbs string) string // filepath.Join(rootAbs, "kod", "lock.json")

// tryLoadLock: (nil, nil) when the file does not exist; fail-closed on
// unreadable JSON, schema_version != 1, or kind != "kodos-lock".
func tryLoadLock(rootAbs string) (*lockFile, error)

func loadLockFile(path string) (*lockFile, error) // strict decode + the two gates
func writeLockFile(path string, lf *lockFile) error // MarshalIndent("", "  ") + "\n", temp file in same dir + os.Rename, 0644
```

Reuse `pkgPin` from `ir.go` — do NOT redefine it. `readGenPackages` (store.go:1149) is NOT usable for this (it drops checksum/repo/arch); Task 3 decodes pins itself.

**Test (`lockcmd_test.go`)** — table + round-trip, following the plain-`testing` style of `ir_test.go`:

1. Round-trip: write then load equals input (compare `reflect.DeepEqual`).
2. `kind: "kodos-generation"` → error containing `kodos-lock`.
3. `schema_version: 2` → error containing `schema_version`.
4. Malformed JSON → error, not panic.
5. Missing file → `tryLoadLock` returns `(nil, nil)`.
6. Write leaves the file 0644 and valid JSON (re-load).

Red → implement → green → gates → commit `lock: lockFile type — load/validate/atomic write`.

## Task 2 — `lockfile.lua`: `--consume` mode + `requested` in resolve output + `--install-set` mode

**File:** `executor/lua/lockfile.lua`, tests in `executor/lua/test-lock.lua`.

Three additive changes to lockfile.lua:

### 2a. `requested` array in normal resolve output

At the output block (lockfile.lua:277-288) add `requested = <sorted copy of names>`. Sort before encoding (the json encoder preserves array order; `packages` object keys are already sorted by the encoder — that is what makes the output byte-deterministic today; keep that property). `names` comes from `resolve.install_set(conf, backend, noboot)` at :143. No existing key changes; `requested_count` stays.

### 2b. `--install-set` mode (config only, no indexes)

Usage: `lua lockfile.lua --install-set -- <config.lua> [layer.lua ...]`.

- Detect `arg[1] == "--install-set"` before the current `--` separator scan (the sep scan at :63-66 must still work; treat everything between the flag and `--` as absent).
- Reuse the existing conf load + validate + `resolve.backend_for` (:106-112), then print `json.encode({ requested = <sorted install_set names> })` and exit. `resolve.install_set(conf, backend, false)` — boot variant, same as apply.
- **Arch gate lives here** (single source of truth for the record side of the lifecycle): if `backend.name ~= "arch"` print to stderr `LOCK ERROR: lock lifecycle is arch-only for now` and exit 1. (The consume gate below uses its own message: `lock consumption is arch-only for now`.)

### 2c. `--consume <lock.json>` mode

Usage: `lua lockfile.lua <generation> --consume <lock.json> -- <config.lua> [layer.lua ...]`. The flag scan for `--consume` must happen before the index loop (:83-102) so the lock path is never treated as an index.

Behavior, in order (all failures: `LOCK ERROR: ...` to stderr, exit 1):

1. Load conf + validate exactly as normal mode (:106-111); `backend = resolve.backend_for(conf)`.
2. `if backend.name ~= "arch"` → `LOCK ERROR: lock consumption is arch-only for now (run 'kodos lock unlock' to go back to live resolve)`.
3. Read + `json.decode` the lock file; gate: `schema_version == 1`, `kind == "kodos-lock"`, `distro == backend.name` → else `LOCK ERROR: malformed lockfile: <why>`.
4. `names = resolve.install_set(conf, backend, false)` (sorted copy for comparison).
5. Drift checks (all fatal, remediation suffix `(run 'kodos lock update')`):
   - name in config `names` but not in `lock.requested` (set from the array) → `LOCK ERROR: config requests <n> but the lock has no entry (run 'kodos lock update')`;
   - name in `lock.requested` but not in config `names` → `LOCK ERROR: config no longer requests <n> but the lock carries it (run 'kodos lock update')`;
   - exact-version pin mismatch: for each `{repo="base", name, version}` pin in config (reuse the pinset walk at :120-140 — it already collects them), if `lock.packages[name]` exists and its version differs → `LOCK ERROR: lock pins <n>=<lockver> but config pins <n>=<cfgver> (run 'kodos lock update')`; a pinned name missing from `lock.packages` falls out of check 1/2 naturally.
6. Kernel stamp: `kernel_variant, kpkgs = resolve.kernel(conf, backend)`; `kernel = kpkgs and kpkgs[1] and (kpkgs[1] .. "-" .. lock.packages[kpkgs[1]].version) or ""` — same shape as normal mode :283 but read from the lock. (Nothing downstream reads `kernel_variant` from the staged generation JSON — the Go `metadata` struct has no such field — leave it `""`.)
7. Output the SAME generation shape as normal mode: `schema_version=1, kind="kodos-generation", generation=<arg1>, distro, kernel_variant="", kernel=<above>, packages=<lock.packages VERBATIM>, flatpak=resolve.flatpak_plan(conf), locked_count, requested_count, requested`. Flatpak is NOT locked (floating by design) — it is desired-state, echoed from conf like normal mode.

### Tests (test-lock.lua)

The consume/install-set tests need NO index snapshots — restructure the file's top guard so index-missing skips only the index-dependent sections: wrap the existing positive/determinism/negative/local-repo/pin sections in `if have_idx then ... end` (build `have_idx` from the existing `io.open` checks instead of `os.exit(0)`), then append the new unconditional sections.

Scratch fixtures follow the file's existing `_scratch_*.lua` write-then-run-then-remove pattern; `run(...)` already supports both popen and `KODOS_INPROCESS` modes — new tests must use `run`/`pcall(kodos_run, ...)` the same way. Minimal valid config: model it on the smallest config in `test-validate.lua` (distro + one package); do not invent schema.

Cases (each asserts on stderr text via the existing error-capture pattern):

1. **Happy path**: alpine lock whose `requested` + `packages` match a scratch config → output contains `"kind": "kodos-generation"`, every lock package name appears in `packages`, `requested_count` matches. Byte-determinism: run twice, outputs equal.
2. **Add drift**: config requests a name absent from lock → `LOCK ERROR: config requests ` + name.
3. **Remove drift**: lock.requested carries a name the config dropped → `LOCK ERROR: config no longer requests `.
4. **Pin mismatch**: config pins `dummy=9.9-r9`, lock says `1.0-r0` → `LOCK ERROR: lock pins `.
5. **Gates**: alpine config + any lock → `LOCK ERROR: lock consumption is arch-only for now` (the backend gate precedes everything else — assert this on the happy-path lock from case 1). Distro mismatch proper: reuse case 7's scratch ARCH config with a lock whose `distro` is `"alpine"` → `LOCK ERROR: malformed lockfile` (backend gate passes, distro check fires).
6. **Malformed**: `schema_version: 2` lock → `LOCK ERROR: malformed lockfile`; unknown `kind` → same.
7. **install-set**: scratch alpine config → `{"requested":[...]}` JSON contains its packages; scratch arch config → `LOCK ERROR: lock lifecycle is arch-only for now`.
8. **2a regression**: existing index-based happy path still asserts `requested_count` and now also that `requested` is a JSON array (guard: `out:find('"requested": %[%"')`).

Run: `cd executor/lua && lua test-lock.lua` (consume sections run even without indexes) and after `go build`: `./kodos-exec suitetest` won't run test-lock in-process cleanly if it spawns popen — check `luaembed.go:201` handling; the KODOS_INPROCESS path must work for the new sections too (use `run`, which handles both).

Commit `lockfile: --consume mode, --install-set mode, requested in resolve output`.

## Task 3 — `kodos lock record / update / unlock` + dispatch

**Files:** `executor/lockcmd.go` (extend), `executor/lockcmd_test.go` (extend), `executor/main.go` (dispatch + helpText), `executor/lua/test-lock.lua` untouched.

### CLI shape

```
kodos lock record [-root DIR] CONFIG.lua [layer.lua ...]
kodos lock update [-root DIR] CONFIG.lua [layer.lua ...]
kodos lock unlock [-root DIR]
```

`kodos lock` bare or unknown subcommand → usage on stderr, exit 2. Parse flags with `flag.NewFlagSet` exactly like `parseRollbackArgs` (manage.go:494-514): flags before the positional config; leftover positional after the config list is fine (layers).

### record

1. `resolveConfig(configArg)` + absolute layers (same prelude as apply.go:323-331).
2. Run `runLuaScript("lockfile.lua", {"--install-set", "--", entry, layers...}, confDir)` → parse `{"requested":[...]}`; errors (incl. the arch gate) surface as `lock: <err>` via the existing error channel.
3. Current generation: read `<root>/kod/generation/current` (follow the read path `status()`/`manage.go:94-99` uses), then decode `generation/<N>/generation.json` into a local struct `struct { Packages map[string]pkgPin \`json:"packages"\` }`. No current generation → error `lock record: no current generation under <root>/kod/generation`.
4. `writeLockFile(lockPathFor(rootAbs), &lockFile{SchemaVersion: 1, Kind: "kodos-lock", Distro: <from generation.json's distro field>, SourceGeneration: N, RecordedAt: time.Now().UTC().Format(time.RFC3339), Requested: <sorted>, Packages: <gen packages>})`.
5. Print `lock: recorded gen <N>, <len(Packages)> pins`.

### update

Compact mirror of apply's steps 1-5 minus staging/exec (deliberate ~25-line overlap with apply.go rather than refactoring `apply()` — note the alternative in a code comment; ponytail: smallest diff):

1. `resolveConfig` + layers; run `generate.lua` (pure) → `reposFromStream(af)`.
2. `tmp, _ := os.MkdirTemp("", "kodos-lockupdate-")`, `defer os.RemoveAll(tmp)`; `streamIndexes(...)`; `nextGeneration` is NOT needed.
3. `runLuaScript("lockfile.lua", {genPlaceholder... })` — normal resolve mode needs a generation number arg; pass `0` (the output's `generation` field is discarded; the lock never carries it — `SourceGeneration` stays 0/omitted for update).
4. Decode the resolve output into a struct with `Distro string`, `Requested []string`, `Packages map[string]pkgPin`.
5. Gate: `Distro != "arch"` → error `lock update: distro <d> is not arch — lock lifecycle is arch-only for now` (belt-and-braces; the Lua install-set gate already stops record, this stops update).
6. If an old lock exists at the path, compute the diff via `lockDiff(old, new)` (pure function: added/removed/changed name slices) and print counts (exact) + first 20 names per category + `... and N more` when truncated:
   `lock: +3 added, -1 removed, ~5 changed (988 pins)` then the name lines. No old lock → skip diff, print `lock: recorded <ts>, <n> pins (no previous lock)`.
7. `writeLockFile` with `RecordedAt` now UTC, `SourceGeneration` omitted.

### unlock

`os.Remove(lockPathFor(rootAbs))`; `errors.Is(err, fs.ErrNotExist)` → print `lock: none to remove`; success → print `lock: removed <path>`; other errors fatal.

### main.go

Add to the dispatch switch (after `case "rollback"` keeps the table roughly alphabetical-ish; place beside `status`):

```go
case "lock":
    if err := cmdLock(os.Args[2:]); err != nil {
        fmt.Fprintln(os.Stderr, "ERROR:", err)
        os.Exit(1)
    }
```

and one line in `helpText` near the other commands: `lock      record/update/unlock the reproducibility lockfile (#103)`.

### Tests (`lockcmd_test.go`)

- `lockDiff`: seeded old/new package maps → exact added/removed/changed sets; empty old → all added.
- `lockDiff` print truncation: 25 added names → output contains `... and 5 more`.
- **unlock** E2E: temp root with a lock file → removed, second unlock not an error.
- **record** E2E, alpine: scratch config (alpine, one package `dummy` from the vm/repo fixture is NOT needed — record never touches indexes); fabricate `<root>/kod/generation/current` → `generation/3/generation.json` with two pins (one with repo badge, one without) → record → load lock: SourceGeneration 3, Packages DeepEqual the manifest's, Requested from the scratch config via install-set (assert it contains the config's package name), Distro matches the manifest.
- **record arch gate**: scratch ARCH config (`distro = "arch"` — model on whatever `test-arch-lock.lua`/validate fixtures use) → error `lock lifecycle is arch-only for now`.
- update is unit-tested via `lockDiff` only (its fetch path reuses tested machinery); note in the plan-report that E2E update was exercised manually on odin after merge.

Commit `lock: kodos lock record/update/unlock`.

## Task 4 — apply consumes the lock

**File:** `executor/apply.go` (restructure steps 3-5, ~321-440), test in `executor/lockcmd_test.go` (or `apply_test.go` if the harness fits better there).

In `apply(o applyOpts)`, replace the straight-line `streamIndexes` (:418) + lockfile resolve (:430-440) with:

```go
lf, err := tryLoadLock(rootAbs)   // Task 1 helper; (nil,nil) when absent
if err != nil {
    return err                     // malformed lock: fail closed, before any side effect
}
var indexes []string
if lf == nil {
    indexes, err = streamIndexes(mirror, branches, repoType, localRepos, tmp)
    if err != nil {
        return err
    }
}
gen, err := nextGeneration(filepath.Join(rootAbs, "kod", "generation"))
if err != nil {
    return err
}
var lockArgs []string
if lf == nil {
    lockArgs = append([]string{strconv.Itoa(gen)}, indexes...)
} else {
    lockArgs = []string{strconv.Itoa(gen), "--consume", lockPathFor(rootAbs)}
}
lockArgs = append(lockArgs, "--", entry)
lockArgs = append(lockArgs, o.layers...)
if lf == nil && apkAbs != "" {
    os.Setenv("KODOS_APK", apkAbs)
    defer os.Unsetenv("KODOS_APK")
}
lockOut, err := runLuaScript("lockfile.lua", lockArgs, confDir)
if err != nil {
    return fmt.Errorf("lock: %w", err)
}
```

Everything after (dryRun printPlan, staging 0600, cmdExec) is unchanged — lockOut has the identical generation shape. The `--consume` gate ordering guarantees: generate.lua (pure) → tryLoadLock → Lua consume gate/drift checks → only then staging. No lock file → byte-identical behavior to today.

`kodos install` needs no change: fresh target root has no lock file.

### Test

Integration, no network: temp root, write a valid alpine-distro lock via `writeLockFile` (Task 1) whose `requested` does NOT match the example config, then call `apply` with `o = applyOpts{config: "../../example/eszkoz/system.lua", root: tmpRoot, apkBin: "..."}` (mirror `TestParseApplyArgs`/`TestNextGeneration` fixture style; set `o.layers` to the eszkoz layers only if the example requires them — check what `example/eszkoz/system.lua` needs). Expected: error contains `lock consumption is arch-only for now` (eszkoz is alpine) AND `<tmpRoot>/kod/actions` does not exist. Second case: no lock file, `apply` with a nonexistent mirror → error comes from `streamIndexes`, NOT from lock code (guards the unchanged path).

Note: `resolveConfig` may demand the config's directory context — if the example config needs `confDir`, pass what apply's callers pass; follow `cmdApply`'s arg handling.

Commit `lock: apply consumes the lockfile (skip indexes + solver on locked hosts)`.

## Task 5 — artifact short-circuit retires UNPINNED on locked re-applies

**File:** `executor/artifact.go` (`installArtifacts`, :289-321), test in `executor/artifact_test.go`.

In `installArtifacts`, after the collision guard (:303-306) and BEFORE `stageArtifact`, insert:

```go
// #103: a locked re-apply pre-populates meta.Packages from the lock.
// Own-badge pin + store entry present -> the lock IS the resolution:
// stamp it, skip fetch and the UNPINNED warning entirely.
if pin, locked := e.meta.Packages[name]; locked &&
    (pin.Repo == "artifact" || pin.Repo == "github") &&
    isRealDir(filepath.Join(e.s.store(), name, pin.Version)) {
    if e.resolved != nil {
        e.resolved[name] = pin.Version
    }
    fmt.Printf("artifact %s %s (user-vouched, sha256-pinned)\n", name, pin.Version)
    continue
}
```

(Keep the existing collision-guard semantics untouched: non-own-badge pins still error. Missing store entry → fall through to `stageArtifact`, which re-fetches and re-warns — honest.)

### Test (`artifact_test.go`, follow its existing executor-construction harness)

1. Seed `e.meta.Packages["platypus"] = pkgPin{Version: "v0.2.1", Checksum: "<sha>", Repo: "github"}` and create the store dir `<store>/platypus/v0.2.1` (with a `.pin-sha` file, mirroring stageArtifact's layout). Run an `install_artifacts` action for the same stanza WITH a `release.tag` absent... actually simplest: stanza without tag (opt-in latest) → assert output contains NO `UNPINNED`, meta pin unchanged (DeepEqual), resolved stamped. Set `KODOS_GITHUB_API` to a httptest server that FAILS the test if hit — proves no re-resolution.
2. Same but store dir absent → falls through to stageArtifact (assert fetch attempted / warning present, per the existing opt-in-latest test's expectations).
3. Collision guard regression: pin with `Repo: "core"` → still the hard error.

Commit `lock: artifacts short-circuit on their own lock badge (UNPINNED retires on locked re-applies)`.

## Task 6 — `kodos status` lock line

**File:** `executor/manage.go` (`status()`, near the generation output ~:180), test in `executor/manage_test.go`.

After the generation line, read the lock via `tryLoadLock(root)` (errors here are fatal — a corrupt lock must not hide behind status):

- absent → `lock: none (live resolve)`
- present → `lock: <YYYY-MM-DD>, gen <N>, <len(Packages)> pins, <distro>` when `SourceGeneration > 0`, else `lock: <YYYY-MM-DD>, rolled, <len(Packages)> pins, <distro>` (date = first 10 chars of `RecordedAt`).

### Test

Temp root, no lock → output contains `lock: none (live resolve)`; seed a lock via `writeLockFile` → output contains `gen 12, ` and ` pins, arch`; second seed with SourceGeneration 0 → `rolled`. Follow manage_test.go's existing status-test harness (if none exists, call `status(root)` directly and capture stdout like artifact_test captures output).

Commit `lock: status reports the lockfile`.

## Task 7 — docs

**Files:** `docs/CONFIGURATION.md`, `README.md`, `NEXT.md`.

- CONFIGURATION.md: new section "Reproducible applies (lockfile)" — opt-in semantics (file existence), the three commands with example output, drift behavior + the one remediation, what is deferred (apk consumption, ALA dated-index replay, user-level locks). Place beside the artifacts section.
- README.md: command list gains `kodos lock`.
- NEXT.md: backlog note — PR 2: ALA dated-index replay; follow-up: apk lock consumption.
- No tests. Commit `lock: docs (lockfile lifecycle)`.

## Task 8 — full verification + push

1. `cd executor && go build -o kodos-exec . && gofmt -l lockcmd.go lockcmd_test.go apply.go artifact.go manage.go main.go` (expect only pre-existing `apply.go` noise if any — check `git stash`-free: compare against `git show HEAD:executor/apply.go | gofmt -l /dev/stdin`; if apply.go was already unformatted at HEAD, leave it).
2. `go test . -count=1` (full), `go vet .`.
3. `./kodos-exec suitetest` (all embedded lua suites).
4. `unshare -r ./kodos-exec selftest`.
5. `git log --oneline` — confirm the 8 task commits sit on `2f68a1c` with no foreign commits and no WIP files staged (`git status` must still show exactly the user's WIP set).
6. `git push -u origin feat/lockfile-lifecycle` and open the PR (user merges it themselves; do NOT merge).

## Out of scope (do not build)

ALA index replay, apk consumption, user-level locks, `kodos lock status` subcommand (status covers it), lock GC changes, `install` media interaction.