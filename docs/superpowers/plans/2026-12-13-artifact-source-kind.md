# Artifact source kind Implementation Plan (#105)

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Install user-vouched local/URL binaries as sha256-pinned "artifacts" — staged into the ordinary store and pinned like packages — in both the system apply stream and `kodos user apply`.

**Architecture:** Mirrors the AUR pattern (aur.go): the config stanza is the lock (sha256 mandatory, version derived from it), a rank-8 `install_artifacts` op fetches+verifies into `kod/store/<name>/<ver>/usr/bin/<name>` and stamps `meta.Packages`/`resolved` with `Repo:"artifact"` (like `pinAur`, aur.go:362-370), and generation linking (`createGeneration`, store.go:855) / farm stamping (`stampUserUsr`, user.go:950) / prune / rollback stay untouched.

**Tech Stack:** Go (executor), Lua (config schema + IR emitters), existing httpclient.go (`httpsClient`/`getRetry`), existing test harnesses (`filesExec` in files_test.go, user_test.go fixtures, `KODOS_INPROCESS=1 ../kodos-exec lua <suite>.lua`).

**Spec:** `docs/superpowers/specs/2026-12-13-artifact-source-kind-design.md`

## Global Constraints

- No new dependencies; stdlib only. `cd executor && go vet ./... && go test -count=1 ./...` must stay green.
- `sha256` is MANDATORY in every stanza (schema-enforced); mismatch = hard error, never apply-continue.
- `into` accepts only `"bin"` in v1; content path is `usr/bin/<name>`, mode 0755.
- `src` forms: `https://` URL, absolute path, or `~/...` — a relative path is a validation error (deviation from the spec's "config-relative": the emitters do not resolve a config base dir; both layers' paths would be ambiguous).
- No artifact-name *shape* check (spec §1): validate.lua has none for package names either; collision checks cover the real failure mode.
- Never touch the user's uncommitted WIP files (`example/eszkoz/*` forked generate.lua, `example/user/config.lua`, `hosts/new/*`, `build/*`, `test-hosts.sh`, `tools/drift.sh`, `vm/guest-test/*`); never `git add -A`, never `reset --hard`.
- Lua suites: `suitetest` aborts at first failure and `test-equivalence` fails pre-existing on user WIP — run suites individually with `KODOS_INPROCESS=1 ../kodos-exec lua <suite>.lua` from `executor/lua/`.

## Review Focus

- Artifact name colliding with a package name (same config, or with a resolved closure dep): refused loudly, never last-write-wins — pinned in Task 2 (config dup) and Task 3 (closure-pin collision).
- sha256 mismatch or unreachable src: apply aborts and NO partial store entry remains — pinned in Task 1.
- Relative `src = "./mytool"` or `src = "mytool"`: validation error naming the allowed forms — pinned in Task 2 (system) and Task 4 (user profile).
- Re-apply is idempotent: an existing store entry is NOT refetched even when the source file changed underneath it (force = delete the store entry, the documented AUR escape) — pinned in Task 1.
- Declared `version` label vs derived `sha-<12hex>`: store dir and lock pin carry the right one, and `Repo:"artifact"` appears in the pin — pinned in Task 1 (derivation) and Task 3 (stamp).

---

### Task 1: fetchArtifact + artifactVersion (pure staging)

**Files:**
- Create: `executor/artifact.go`
- Test: `executor/artifact_test.go`

**Interfaces:**
- Consumes: nothing (stdlib; `httpsClient`/`getRetry` from httpclient.go:53/68 for URL fetch).
- Produces: `func artifactVersion(version, sha256hex string) string` and `func fetchArtifact(storeDir, name, version, src, sha256hex string) error` — used by Tasks 3 and 4. Layout: `<storeDir>/<name>/<version>/usr/bin/<name>` mode 0755.

- [ ] **Step 1: Write failing tests** in `artifact_test.go`:
  - `TestArtifactVersion`: `artifactVersion("1.4.2", strings.Repeat("ab", 32))` → `"1.4.2"`; `artifactVersion("", "abcd1234efgh...")` → `"sha-"` + first 12 hex chars.
  - `TestFetchArtifactLocal`: temp dir source `[]byte("binary-bytes\n")` with its real sha256 → no error; stored bytes exact; `os.Stat` mode bit `0o111` set (0755).
  - `TestFetchArtifactShaMismatch`: declared sha `"0000..."` → error returned naming the artifact, AND the `<store>/<name>` dir does not exist afterwards (no partial entry).
  - `TestFetchArtifactURL`: `httptest.NewServer` serving `[]byte("payload")`; fetch with its sha → bytes exact (URL needs no TLS: the plain http test server is fine for the unit test; https-only is enforced at validation, not fetch).
  - `TestFetchArtifactSkipExisting`: fetch once; rewrite the local SOURCE file with different bytes (different sha); fetch again with the ORIGINAL sha → no error and stored bytes unchanged (proves the store hit skips refetch).
- [ ] **Step 2: Run to verify FAIL** — `cd executor && go test ./... -run TestFetchArtifact` → undefined: fetchArtifact.
- [ ] **Step 3: Implement** `artifact.go`: `artifactVersion` per above. `fetchArtifact`: store-hit guard = `isRealDir(filepath.Join(storeDir, name, version))` → nil. Else fetch: `strings.HasPrefix(src, "https://")` → `httpsClient(60*time.Second)` + `getRetry`; otherwise `os.Open(src)` directly. Stream to `<storeDir>/<name>/<version>/usr/bin/.<name>.tmp` via `io.Copy` into a `sha256.Hash`, compare `hex` with declared (case-insensitive); mismatch → `os.RemoveAll(entryDir)` + error naming name and src. Rename tmp → `<name>`, `Chmod 0o755`. One header comment: `// artifact.go — #105: user-vouched sha256-pinned local/URL binaries staged` + `// like packages (see spec; zero provenance: the config's sha IS the contract).`
- [ ] **Step 4: Run tests, verify PASS** — same command.
- [ ] **Step 5: Commit** — `git add executor/artifact.go executor/artifact_test.go && git commit -m "executor: sha256-verified artifact staging into the store (#105)"`

### Task 2: system config schema + cross-guards (validate.lua)

**Files:**
- Modify: `executor/lua/validate.lua` (M.schema record at :151; cross-field rules inside `M.validate` at :365)
- Test: `executor/lua/test-validate.lua` (append)

**Interfaces:**
- Consumes: existing `check()` spec kinds (`array_of`, `record`, `optional`).
- Produces: accepted top-level `artifacts` section in system config. Stanza record: `{ name = "string", src = "string", sha256 = "string", version = { optional = "string" }, into = { optional = "string" } }`. Error strings start `$.artifacts`.

- [ ] **Step 1: Write failing tests** in test-validate.lua following the file's existing good/bad config pattern: a config with `artifacts = { { name = "mytool", src = "/home/u/build/mytool", sha256 = <64 hex> } }` validates clean; bad cases each produce ≥1 error containing `artifacts`: missing sha256; sha not 64 lowercase hex; `src = "./rel/path"` (allowed forms: `https://`, `/`, `~/`); `into = "lib"`; artifact name equal to a name in `packages` (`{repo="base", name="mytool"}`).
- [ ] **Step 2: Run to verify FAIL** — `cd executor/lua && KODOS_INPROCESS=1 ../kodos-exec lua test-validate.lua` → schema errors on the GOOD config too (unknown key).
- [ ] **Step 3: Implement** in validate.lua: add `artifacts = { optional = { array_of = <the record above> } }` to M.schema; add a cross-field loop in `M.validate` (pattern: the `repositories` url loop at ~:407) enforcing the sha regex `^%x$` x64, the src prefix forms, `into == "bin"`, and name-collision against `conf.packages` entries AND duplicate artifact names.
- [ ] **Step 4: Run suites, verify PASS** — `test-validate.lua` and `test-generate.lua` green (schema addition must not disturb existing pins).
- [ ] **Step 5: Commit** — `git add executor/lua/validate.lua executor/lua/test-validate.lua && git commit -m "config: artifacts section schema and cross-guards (#105)"`

### Task 3: system stream — emitter + install_artifacts op

**Files:**
- Modify: `executor/lua/generate.lua` (after the aur block at :352-360)
- Modify: `executor/ir.go` (`opRank`, insert `"install_artifacts": 8,` after the `install_aur_packages` line :70)
- Modify: `executor/main.go` (dispatch switch, after `case "install_aur_packages"` ~:483)
- Modify: `executor/artifact.go` (add `installArtifacts`)
- Test: `executor/artifact_test.go` (append), `executor/lua/test-generate.lua` (append pin)

**Interfaces:**
- Consumes: `fetchArtifact`/`artifactVersion` from Task 1; `artifacts` config section from Task 2; `e.s.store()`, `e.meta.Packages`, `e.resolved` semantics from aur.go:362-370 (pinAur).
- Produces: action `install_artifacts`, rank 8, shape `{ artifacts = { {name=, src=, sha256=, version=}... } }` with `src` absolutized (leading `~` expanded via `os.getenv("HOME")` in generate.lua; Task 2 already rejected other forms). Pins stamped as `pkgPin{Version: ver, Checksum: sha, Repo: "artifact"}`; `e.resolved[name] = ver` when non-nil (mirrors pinAur — this is what puts artifacts into the generation via createGeneration's resolved merge, main.go:1240).

- [ ] **Step 1: Write failing Go test** `TestInstallArtifactsStampsPins` in artifact_test.go: `filesExec`-style executor over a temp root; source binary in temp dir with real sha; `act = {"artifacts": []any{map[string]any{"name":"mytool","src":srcPath,"sha256":sha}}}`; call `e.installArtifacts(act)`. Assert: no error; `e.meta.Packages["mytool"]` = pin with `Repo=="artifact"`, `Checksum==sha`, `Version=="sha-"+sha[:12]`; `e.resolved["mytool"]` set; store file bytes+mode under `root/kod/store/mytool/<ver>/usr/bin/mytool`. Plus `TestInstallArtifactsCollision`: `e.meta.Packages["mytool"]` pre-set to a repo="core" pin → `installArtifacts` returns an error naming the collision (NOT silent skip — pinAur's silent guard is wrong for artifacts).
- [ ] **Step 2: Run, verify FAIL** — `go test ./... -run TestInstallArtifacts` → undefined: installArtifacts.
- [ ] **Step 3: Implement**: `func (e *executor) installArtifacts(act map[string]any) error` in artifact.go — decode `act["artifacts"]` as `[]any` of `map[string]any`, per entry: name/src required (error if missing), `ver := artifactVersion(field(m,"version"), sha)`, collision check against existing non-artifact pin → error, `fetchArtifact(e.s.store(), name, ver, src, sha)`, stamp meta+resolved, print `artifact <name> <ver> (user-vouched, sha256-pinned)`. Register rank + dispatch case.
- [ ] **Step 4: Emit in generate.lua** after the aur block: `if conf.artifacts and #conf.artifacts > 0 then act("install_artifacts", { artifacts = <deep-copy with src ~-expanded> }) end`. Add a test-generate.lua pin: an example config gaining an artifacts stanza (extend an existing fixture config in that file, do NOT touch example/ WIP) asserting `'"install_artifacts"'` and `'"/home'`-absolutized or `'~/'.`-expanded src appear in `out`.
- [ ] **Step 5: Run Go tests + `test-generate.lua` + `test-lock.lua`, verify PASS.**
- [ ] **Step 6: Commit** — `git add executor/artifact.go executor/artifact_test.go executor/ir.go executor/main.go executor/lua/generate.lua executor/lua/test-generate.lua && git commit -m "executor: install_artifacts op stages sha-pinned binaries into the generation (#105)"`

### Task 4: user stream — profile section, fetch, farm, badges

**Files:**
- Modify: `executor/lua/userconf.lua` (whitelist :139-142, validation view ~:144-150, JSON emit ~:213)
- Modify: `executor/lua/validate.lua` (user schema at :288-310 — same artifacts record + user-side cross guards incl. collision against profile `packages`)
- Modify: `executor/user.go` (`userArtifact` struct; `userConfig`/decode at :426-435; repo-split area :471-483; fetch area :495-523; pin print :544; `userStatusTo` :720)
- Test: `executor/lua/test-userconf.lua` (append), `executor/user_test.go` (append), `executor/lua/test-validate.lua` (user-side bad stanzas)

**Interfaces:**
- Consumes: `fetchArtifact`/`artifactVersion` (Task 1), `stampUserUsr` (user.go:950, iterates the pins map — merging artifact pins into it is all it needs), `userStore` (user.go:495).
- Produces: profile JSON gains `"artifacts": [ {name,src,sha256,version} ]`; Go `type userArtifact struct { Name, Src, Sha256, Version string }` with those json keys, `Artifacts []userArtifact` on the decoded user config; user pins merged into `pins` with `Repo:"artifact"`; status/apply pin lines become `pin <name> <ver> [artifact]` (badge printed only when `pin.Repo != ""`, aur finally visible too).

- [ ] **Step 1: Write failing userconf pin** in test-userconf.lua: profile with an `artifacts` stanza → emitted JSON contains `artifacts` with the name and an absolutized src; unknown sibling keys still error. In test-validate.lua user side: relative src and missing sha256 rejected with `artifacts` in the message. Run `test-userconf.lua`/`test-validate.lua`, verify FAIL.
- [ ] **Step 2: Implement userconf.lua + validate.lua user schema**: whitelist accepts `artifacts`; validation view includes it (same record/cross rules as Task 2 — factor the shared checker into a local function used by both schemas if cheap); emit `artifacts = #arts > 0 and arts or nil` with `~` expanded. Verify both suites PASS.
- [ ] **Step 3: Write failing Go test** `TestUserApplyArtifactFarmLink` in user_test.go following `TestUserApplyStampActivateFarm`'s fixture pattern (:794): user profile carrying an artifacts stanza pointing at a real temp binary; after userApply assert farm path `usr/bin/<name>` exists in the generation tree (or via the `~/.local/usr` link as that test asserts), pin badge line printed, and profile with artifact name == a profile package name fails apply before fetching. Run, verify FAIL.
- [ ] **Step 4: Implement user.go**: decode `Artifacts`; in the split area artifact entries go directly into `pins` (never `lockWants`) with collision error vs existing names; fetch loop calls `fetchArtifact(userStore, name, ver, art.Src, art.Sha256)` BEFORE `stampUserUsr` (stampUserUsr then hardlinks it for free); pin print gains the `[artifact]` badge (and `userStatusTo` prints `[repo]` whenever Repo != ""). Run suite.
- [ ] **Step 5: Full gate** — `cd executor && go vet ./... && go test -count=1 ./...` and all lua suites individually green.
- [ ] **Step 6: Commit** — `git add executor/lua/userconf.lua executor/lua/validate.lua executor/lua/test-userconf.lua executor/lua/test-validate.lua executor/user.go executor/user_test.go && git commit -m "user: artifacts pin into the farm like any package (#105)"`

### Task 5: gate + push + PR

**Files:** none (verification + delivery only).

- [ ] **Step 1: Full gate** — `go vet ./... && go test -count=1 ./...`; `go build -o kodos-exec . && ./kodos-exec selftest | tail -1`; `unshare -r ./kodos-exec selftest-hook-ns | tail -1`; all lua suites individually (test-equivalence pre-existing failure aside).
- [ ] **Step 2: Scope audit** — `git diff --stat main...HEAD` touches only: `executor/artifact*.go`, `executor/ir.go`, `executor/main.go`, `executor/user*.go`, `executor/lua/{validate,userconf,generate,test-*}.lua`, docs. User WIP still dirty-uncommitted.
- [ ] **Step 3: Push + PR** — `git push -u origin feat/artifacts`; `gh pr create --repo abuss/kodos --base main --title "Artifact source kind: sha256-pinned local/URL binaries (#105)" --body-file <file>`: problem (no declarative home for self-built tools), the three pieces (staging+pin core, system op, user profile section), acceptance note (a declared binary appears at `/usr/bin/<name>` after system apply and at `~/.local/usr/bin/<name>` after user apply; sha mismatch aborts; re-apply idempotent). VERIFY with `gh pr list --repo abuss/kodos --head feat/artifacts --state all` and report the real URL. Do NOT merge (user merges).
