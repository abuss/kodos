# GitHub Release Source Kind (#104) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Let `artifacts` entries name a GitHub release (`release = {owner, repo, tag, asset}`) instead of a src URL, verifying the tarball's sha256 and extracting the executable into the existing #105 store/farm pipeline.

**Architecture:** Extends the #105 artifacts path — no new section, op, or rank. Lua schema + emitters pass `release`/`path` through untouched; all logic (URL build, tar.gz extraction, opt-in latest resolution) lives Go-side in `artifact.go`, shared by both the system `install_artifacts` handler and `kodos user apply` via one `stageArtifact` orchestrator.

**Tech Stack:** Go stdlib only (`archive/tar`, `compress/gzip`, `encoding/json`, `net/http`); embedded Lua (`lua/` is `//go:embed`-ed — rebuild `kodos-exec` before any `KODOS_INPROCESS=1 ../kodos-exec lua …` run).

**Spec:** `docs/superpowers/specs/2026-12-13-github-release-source-design.md`

## Global Constraints

- No new Go dependencies; stdlib only.
- sha256 pins: 64 lowercase hex chars (unchanged check).
- Store contract unchanged: content lands at `<store>/<name>/<ver>/usr/bin/<name>` mode 0755.
- Provenance badge: `Repo = "github"` for `release` entries, `"artifact"` otherwise; rank 8 and stamping-into-both-maps stay as in #105.
- Test env seams: `KODOS_GITHUB_BASE` (default `https://github.com`) and `KODOS_GITHUB_API` (default `https://api.github.com`), read once per `stageArtifact` call — mirrors the existing `KODOS_APK` seam style and doubles as GitHub-Enterprise support.
- Never stage/commit user WIP paths (`hosts/new/`, `example/eszkoz/*` dirty files, etc.); no `git add -A`.
- Commit style: `artifact|user|docs|spec: … (#104)`.

## Review Focus

1. **Release entry has no `src`** → both Lua emitters must not crash on nil src, and the profile payload must carry `release` (test: Task 1 emit tests).
2. **`tag` without `sha256` (or vice versa) in a release stanza** → validation refuses the config before any network (test: Task 1 pairing tests).
3. **Tampered/re-uploaded tarball** → sha fails on the *archive bytes* before extraction; no store entry at all (test: Task 3 tamper test).
4. **Executable not at archive root named `<name>`** → hard error listing archive entries and naming `path` as the escape (test: Task 2 extract tests + Task 3).
5. **Opt-in latest re-apply** → first fetch wins (store-hit), UNPINNED warning printed once at fetch, never on re-apply (test: Task 3 stage test + Task 4 e2e).

---

### Task 1: Lua schema, pairing guards, emitter pass-through

**Files:**
- Modify: `executor/lua/validate.lua` (system artifacts record :279-283, user artifacts record :352-356, `check_artifacts` :301-330)
- Modify: `executor/lua/generate.lua:366-376`
- Modify: `executor/lua/userconf.lua:217-227`
- Test: `executor/lua/test-validate.lua`, `executor/lua/test-generate.lua`, `executor/lua/test-userconf.lua`

**Interfaces:**
- Consumes: nothing (config side only).
- Produces: payload keys every later task reads — each emitted artifact carries `name`, optional `src`, optional `sha256`, optional `version`, optional `path`, optional `release = { owner, repo, asset, tag? }`. Exactly one of `src`/`release`; with `release`, `tag` and `sha256` both present or both absent.

- [ ] **Step 1: Write failing validate tests** in `test-validate.lua` after the #105 block, reusing the existing `has()`/`must_fail` patterns:

```lua
-- #104: release stanzas
return { artifacts = { { name = "p", sha256 = string.rep("ab", 32),
  release = { owner = "o", repo = "r", tag = "v1", asset = "p_linux.tar.gz" } } } }
-- must pass (no error at $.artifacts)
-- src AND release together, and neither, must both name the pair:
--   "exactly one of src or release"
-- tag xor sha256 must error naming both fields:
--   "tag and sha256 must both be present (pinned) or both absent (opt-in latest)"
-- release without asset: schema "missing required field" at .release.asset
-- src-only entry without sha256 keeps its OLD message verbatim:
--   "$.artifacts[1].sha256: missing required field"
```

- [ ] **Step 2: Run; verify they fail** — `cd executor/lua && lua test-validate.lua` (expect failure on the unknown-key `release` rejection).
- [ ] **Step 3: Implement.** Both artifact record tables become:

```lua
name = "string",
src = { optional = "string" },
sha256 = { optional = "string" },
version = { optional = "string" },
into = { optional = "string" },
path = { optional = "string" },
release = { optional = { record = {
    owner = "string", repo = "string", asset = "string",
    tag = { optional = "string" },
} } } },
```

In `check_artifacts` add, per entry: src/release both-or-neither → `ap .. ": exactly one of src or release is required"`; with release, `(a.tag present) ~= (a.sha256 present)` → `ap .. ".sha256: tag and sha256 must both be present (pinned) or both absent (opt-in latest)"`; src entry (no release) without sha256 → `ap .. ".sha256: missing required field"` (same string the schema emitted before — existing tests must not change).
- [ ] **Step 4: Run; verify pass** — `cd executor/lua && lua test-validate.lua`.
- [ ] **Step 5: Write failing emit tests.** In `test-generate.lua`: a release stanza (no src) must emit an `install_artifacts` action containing `"release"` and `"owner"` and not crash on the nil src; a `path` field passes through. In `test-userconf.lua`: same stanza reaches the profile JSON (`"release"` present, `"owner"` present); existing #105 tests stay green.
- [ ] **Step 6: Run; verify they fail** (`release`/`path` dropped; nil `b.src:sub` crashes).
- [ ] **Step 7: Implement pass-through in both emitters** (`generate.lua:369-373`, `userconf.lua:221-226`): copy `if a.release then b.release = a.release end`, `if a.path then b.path = a.path end`, and guard the tilde expansion: `if b.src and b.src:sub(1, 2) == "~/" then … end`.
- [ ] **Step 8: Run all three lua suites; verify pass** — `cd executor/lua && lua test-validate.lua && lua test-generate.lua && lua test-userconf.lua`.
- [ ] **Step 9: Commit** — `git add executor/lua && git commit -m "artifact: release stanza schema + pairing guards + emit pass-through (#104)"`

### Task 2: Pure Go helpers — URL, format, extraction, API parse

**Files:**
- Modify: `executor/artifact.go`
- Test: `executor/artifact_test.go`

**Interfaces:**
- Consumes: nothing.
- Produces (exact signatures, used by Tasks 3-4):

```go
type artifactRelease struct{ Owner, Repo, Tag, Asset string }
type artifactSpec struct {
    Name, Version, Src, Sha256, Path string
    Release *artifactRelease
}
func releaseAssetURL(r artifactRelease, base string) string
func isTarGZ(path string) bool
func extractTarGZ(archive, dest, name, entry string) error
func parseLatestRelease(body []byte) (string, error)
```

- [ ] **Step 1: Write failing tests.**

```go
// releaseAssetURL: base "https://github.com" + {abuss,platypus,v0.2.1,
//   platypus_Linux_x86_64.tar.gz} == "https://github.com/abuss/platypus/releases/download/v0.2.1/platypus_Linux_x86_64.tar.gz"
// isTarGZ: ".tar.gz", ".TGZ", ".tgz" true; ".txt", "", "x.tar" false
// parseLatestRelease: `{"tag_name":"v1.2.3"}` -> "v1.2.3"; `{}` -> error
```

For `extractTarGZ`, a test-local `makeTarGZ(t, dir, entries map[string]string) string` builds the fixture with `archive/tar`+`compress/gzip` (entries incl. a root `LICENSE` that must never match). Cases:

```go
// root entry "<name>" extracted to dest with exact bytes
// entry "./<name>" matches without entry param (normalization)
// entry param "tool-1.2/bin/tool" selects the nested executable
// no match -> error string contains "contents:" and lists the tar entries,
//   and contains "path" (the escape)
// candidate header size > archive file size -> extraction refused (size guard)
```

- [ ] **Step 2: Run; verify compile failure** — `cd executor && go test -run 'TarGZ|ReleaseURL|LatestRelease' .`
- [ ] **Step 3: Implement** the five units in `artifact.go`. Entry matching: normalize each tar entry name by stripping leading `./`; a candidate matches if (entry param given ? normalized == strings.TrimPrefix(entry, "./") : (no param and normalized == name)); only `tar.TypeReg` files; on no match, `fmt.Errorf("artifact: no executable entry %q in %s (contents: %s; point path = ... at one)", …)`. Size guard (spec §3): refuse to extract a candidate whose tar header size exceeds the archive file's own size — zip-bomb floor without quota machinery.
- [ ] **Step 4: Run; verify pass** — same command, expect PASS.
- [ ] **Step 5: Commit** — `git add executor/artifact.go executor/artifact_test.go && git commit -m "artifact: release URL + tar.gz extraction helpers (#104)"`

### Task 3: fetchArtifact archive branch + `stageArtifact` + system-stream wiring

**Files:**
- Modify: `executor/artifact.go` (`fetchArtifact`, new `stageArtifact`, `installArtifacts`, new `fetchLatestTag`)
- Test: `executor/artifact_test.go`

**Interfaces:**
- Consumes: Task 2's `artifactSpec`, `releaseAssetURL`, `isTarGZ`, `extractTarGZ`, `parseLatestRelease`.
- Produces (Task 4 calls both):

```go
func fetchArtifact(storeDir, name, version, src, sha256hex, entryPath string) error
func stageArtifact(storeDir string, a artifactSpec) (pkgPin, error)
// pkgPin{Version: artifactVersion(label, sha), Checksum: sha, Repo: "github"|"artifact"}
// label: a.Version, else a.Release.Tag (resolved tag when opt-in)
func fetchLatestTag(client *http.Client, apiBase, owner, repo string) (string, error)
```

- [ ] **Step 1: Update existing `fetchArtifact` call sites/tests** to the new `entryPath` param (`""` everywhere); run `cd executor && go test -run Artifact .` — must stay green.
- [ ] **Step 2: Write failing tests** —

```go
// fetchArtifact tar.gz branch: local fixture named x.tar.gz, entryPath "":
//   store entry usr/bin/<name> == inner bytes, mode 0755
// tampered: pin a sha that does not match the ARCHIVE bytes -> error names
//   name+src, and the store entry dir does not exist at all (Review Focus 3)
// entryPath "sub/tool" selects nested entry through fetchArtifact
// fetchLatestTag: httptest server serving {"tag_name":"v9.9.9"}
// stageArtifact pinned: Release{Owner:"o",Repo:"r",Tag:"v1.2.3",Asset:"tool_linux.tar.gz"}
//   with KODOS_GITHUB_BASE/KODOS_GITHUB_API pointed at one httptest server that
//   serves /releases/download/v1.2.3/tool_linux.tar.gz -> pin{Version:"v1.2.3",
//   Checksum:<archive sha>, Repo:"github"}, store file exists
// stageArtifact opt-in (no Tag/Sha256): resolves tag v9.9.9 via /repos/o/r/
//   releases/latest, fetches, pin.Version=="v9.9.9", Checksum==computed sha,
//   prints "UNPINNED" on stdout
```

- [ ] **Step 3: Run; verify fail** — `cd executor && go test -run 'Artifact|Stage|Latest' .`
- [ ] **Step 4: Implement.** In `fetchArtifact`: after the existing streamed sha check, branch on `isTarGZ(src)` — when archive, stream bytes to `<entry>/.<name>.archive.tmp` instead of the final path, then `extractTarGZ(tmp, final, name, entryPath)`, then remove the tmp; raw path stays exactly as today. All failure paths keep `cleanupArtifact`. In `stageArtifact`: release present → read `KODOS_GITHUB_BASE`/`KODOS_GITHUB_API` seams (defaults per spec), opt-in → `fetchLatestTag(httpsClient(60*time.Second), apiBase, …)` + print `WARNING: artifact %s @ %s is UNPINNED: no #103 lock roll; delete the store entry to re-fetch`; build `src` via `releaseAssetURL`; `ver := artifactVersion(label, sha)`; call `fetchArtifact`; return the `pkgPin`.
- [ ] **Step 5: Rewire `installArtifacts`** to parse each payload map into an `artifactSpec` (read `release` as nested `map[string]any` via the existing `field()` helper, `path` likewise), keep the collision guard but treat BOTH `"artifact"` and `"github"` as non-colliding provenances (guard fires only against real repo pins), call `stageArtifact`, and stamp with the returned pin + its `Repo` badge. Print line keeps `artifact <name> <ver>` shape.
- [ ] **Step 6: Add failing system-stream test** (pattern: existing `installArtifacts` tests at artifact_test.go:151): payload with `release` stanza + env seams at httptest → `e.meta.Packages[name].Repo == "github"` and `Version == "v1.2.3"`; a `release` entry with no `src` key must not error on missing src (Review Focus 1's Go half). Run; implement to green.
- [ ] **Step 7: Full Go gate** — `cd executor && gofmt -l . && go vet ./... && go test ./...` (expect green).
- [ ] **Step 8: Commit** — `git add executor && git commit -m "artifact: install_artifacts resolves release stanzas, verifies+extracts tarballs (#104)"`

### Task 4: User-stream wiring (`kodos user apply`) + farm e2e

**Files:**
- Modify: `executor/user.go` (`userArtifact` struct ~:441 area, artifacts loop :550-585)
- Test: `executor/user_test.go`

**Interfaces:**
- Consumes: Task 3's `stageArtifact(storeDir, artifactSpec) (pkgPin, error)`.
- Produces: farm pins badged `[github]` for release entries, `[artifact]` otherwise.

- [ ] **Step 1: Write failing e2e tests** in `user_test.go`, reusing the #105 harness (pattern at :2340-2443):

```go
// local tar.gz src: profile artifacts = { { name = "mytool", src = <fixture .tar.gz>,
//   sha256 = <archive sha> } } -> farm binary <home>/.local/usr/bin/mytool exists,
//   executable, hardlinked to the user store entry; output contains
//   "pin mytool sha-<12> [artifact]"
// release entry: profile artifacts with release = {...asset = "mytool_linux.tar.gz"}
//   + KODOS_GITHUB_BASE/KODOS_GITHUB_API at httptest serving the asset ->
//   farm binary exists; output contains "pin mytool v1.2.3 [github]"
```

- [ ] **Step 2: Run; verify fail** — `cd executor && go test -run 'UserApply.*Artifact' .`
- [ ] **Step 3: Implement.** Extend `userArtifact` with `Path string \`json:"path"\`` and `Release *struct{ Owner, Repo, Tag, Asset string }` (json tags `owner/repo/tag/asset`); in the artifacts loop replace the `name/src/sha256 required` check with `if art.Name == "" || (art.Src == "") == (art.Release == nil) { return fmt.Errorf("user artifacts: exactly one of src or release required for %s", art.Name) }`, build the `artifactSpec`, call `stageArtifact`, and stamp `pins[art.Name] = pin`; replace the hardcoded `fmt.Printf("pin %s %s [artifact]\n", …)` at :583 with the `p.Repo`-badge form (same as the packages loop at :574-578).
- [ ] **Step 4: Run to green** — same command, then `go test ./...` (expect green).
- [ ] **Step 5: Commit** — `git add executor/user.go executor/user_test.go && git commit -m "user: release stanzas pin into the farm like any package (#104)"`

### Task 5: Docs + full-branch gate + dogfood check

**Files:**
- Modify: `docs/CONFIGURATION.md` (the #105 Artifacts section)
- Test: nothing new (gate + smoke)

**Interfaces:**
- Consumes: all prior tasks.
- Produces: user-facing docs; no code.

- [ ] **Step 1: Extend the Artifacts docs block** with: the pinned release stanza (platypus example with tag+asset+sha256, noting sha = the `checksums.txt` number for the asset), the `path` escape for non-root entries, and the opt-in latest form with its explicit UNPINNED/#103 caveat. Rebuild first: `cd executor && go build -o kodos-exec .`
- [ ] **Step 2: Full lua gate from `executor/lua/`** — each of `test-prelude test-merge test-validate test-generate test-userconf test-settings test-lock test-arch-lock` individually (skip `test-equivalence`: pre-existing failure on the user's dirty `example/eszkoz` files).
- [ ] **Step 3: Go gate** — `cd executor && gofmt -l . && go vet ./... && go test ./...`.
- [ ] **Step 4: Dogfood smoke** — temporarily point `/tmp/opencode/moon-dogfood.lua` at a release stanza for platypus (copy of moon.lua with the artifacts stanza swapped to tag `v0.2.1` + tar.gz sha `e8a8d84c…`), generate IR, confirm the `install_artifacts` payload carries `release`; do NOT touch `hosts/new/` (user WIP).
- [ ] **Step 5: Commit** — `git add docs/CONFIGURATION.md && git commit -m "docs: artifacts release stanzas (#104)"`
