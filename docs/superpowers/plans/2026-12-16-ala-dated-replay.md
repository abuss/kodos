# ALA dated-index replay Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A locked apply on a store-empty machine rebuilds its closure from ALA's dated repo snapshots when the mirror and per-package blob rungs fail.

**Architecture:** One optional lock field (`archive_date`) + one more URL rung in `fetchUnpackArch`: the dated tree at `archArchiveBase/repos/YYYY/MM/DD/<repo>/os/...` (mirror-identical layout, field-verified 2026-12-16), walking back ≤7 days, pin's repo first. The lock's sha256 pins remain the only trust anchor — no index parsing, no GPG-on-old-material. Rungs are inert unless a lock was loaded; `cmdExec` (the single funnel for apply AND rollback) loads the date via `tryLoadLock(rootAbs)`.

**Tech Stack:** Go (stdlib only — no new dependencies), existing test harness (`fixturePkgTzst`, httptest, `archArchiveBase` override).

**Spec:** `docs/superpowers/specs/2026-12-16-ala-dated-replay-design.md`

## Global Constraints

- Branch: `feat/ala-dated-replay` (based on merged main `4b592e3`). The tree carries ~30 uncommitted USER WIP entries — **never `git add -A`**; stage only the files each task names. No `reset --hard`, no `git stash`.
- Pre-existing gofmt diffs in `store.go`, `apply.go` (applyOpts comment), `install_test.go` — do NOT "fix".
- `test-equivalence` fails on dirty example WIP — documented skip, not a regression.
- Run test commands from `executor/` as bare commands (no shell chaining).
- This PR touches NO Lua. `lua/` is `//go:embed`-ed: `go build -o kodos-exec .` before the suitetest/selftest gates regardless.
- Verbatim strings existing tests depend on must not change: `UNPINNED: no #103 lock roll`, `lock lifecycle is arch-only for now`, `malformed lockfile`, `config requests `, `kodos-lock`.
- New verbatim string pinned by tests: `malformed archive_date` (load-time error).
- Trust model invariant: no fetch lands in the store without sha256 verification; failures are loud, never a silent live fallback.

## Review Focus

The spec implies these input classes / failure modes; each gets its test in the owning task:

1. Hand-edited lock with garbage `archive_date` (`2026-13-01`, `yesterday`, `20260101`) → must fail closed at load, never produce a bogus URL. → Task 1 `TestLockRejectsBadArchiveDate`.
2. Pre-PR2 lock (no `archive_date`) on a store-empty machine → replay date falls back to `recorded_at`'s date; unparseable/absent dates leave rungs inert (never fabricate). → Task 1 `TestReplayDateFallback`, `TestLockRecordNoTimestampFallsBack`.
3. Walk-back across month/year/leap boundaries (`2026-03-02` → `2026-02-28`; `2024-03-01` → `2024-02-29`). → Task 2 `TestAlaDateWalk`.
4. An unlocked host must NEVER touch `/repos/` (no surprise traffic, zero behavior change). → Task 2 `TestFetchNoReplayDateNoDatedTraffic`.
5. Dated bytes that fail sha256 → fatal, no half-extracted store entry (same M4 rule as the mirror rung). → Task 2 `TestFetchDatedRungShaMismatch`.
6. Rollback on a locked host benefits from the same rungs; a malformed lock must not be silently ignored by `cmdExec` (fail closed like apply/status). → Task 3 `TestReplayDateForRoot`.

---

### Task 1: `archive_date` lock field (validation, accessor, write sites)

**Files:**
- Modify: `executor/lockcmd.go` (lockFile struct `:25-33`, loadLockFile `:53-69`, lockRecord `:198-218`, lockUpdate `:303-315`)
- Test: `executor/lockcmd_test.go`

**Interfaces:**
- Consumes: existing `lockFile`, `loadLockFile`, `cmdLock` (PR 1, merged).
- Produces:
  - `lockFile.ArchiveDate string` with json tag `archive_date,omitempty`
  - `func datePart(stamp string) string` — `stamp[:10]` when it parses as `YYYY-MM-DD`, else `""`
  - `func (lf *lockFile) replayDate() string` — `ArchiveDate` if set, else `datePart(RecordedAt)`, else `""`
  - (`replayDateForRoot` lands in Task 3; not here.)

- [ ] **Step 1: Write the failing tests** in `executor/lockcmd_test.go`:

```go
func TestLockRejectsBadArchiveDate(t *testing.T) {
	for _, bad := range []string{"2026-13-01", "2026-02-30", "yesterday", "20260101", "2026-1-5"} {
		dir := t.TempDir()
		path := filepath.Join(dir, "lock.json")
		b, _ := json.Marshal(map[string]any{"schema_version": 1, "kind": "kodos-lock", "archive_date": bad})
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := loadLockFile(path); err == nil || !strings.Contains(err.Error(), "archive_date") {
			t.Errorf("archive_date %q: want error naming archive_date, got %v", bad, err)
		}
	}
}

func TestReplayDateFallback(t *testing.T) {
	cases := []struct{ archive, recorded, want string }{
		{"2026-12-15", "2026-12-16T00:00:00Z", "2026-12-15"},
		{"", "2026-12-15T00:00:00Z", "2026-12-15"}, // pre-PR2 lock
		{"", "garbage", ""},                        // rungs stay inert, never fabricate
		{"", "", ""},
	}
	for _, c := range cases {
		lf := &lockFile{ArchiveDate: c.archive, RecordedAt: c.recorded}
		if got := lf.replayDate(); got != c.want {
			t.Errorf("replayDate(archive=%q recorded=%q) = %q, want %q", c.archive, c.recorded, got, c.want)
		}
	}
}
```

Also extend the existing fixtures/tests:
- `seedLock`: add `ArchiveDate: "2026-12-15"` (covers serialization via `TestLockRoundTrip`'s DeepEqual).
- `TestLockRecordE2E`: add `"timestamp":"2026-11-20T10:00:00Z"` to `genJSON` and assert `lf.ArchiveDate == "2026-11-20"`.
- New `TestLockRecordNoTimestampFallsBack`: same fixture shape as `TestLockRecordE2E` but `genJSON` WITHOUT `"timestamp"` — assert `lf.ArchiveDate == ""` and `lf.replayDate() == lf.RecordedAt[:10]`.

- [ ] **Step 2: Run tests to verify they fail**

Run (from `executor/`): `go test . -run 'TestLock|TestReplayDate' -v`
Expected: build failure — `ArchiveDate`/`replayDate`/`datePart` undefined.

- [ ] **Step 3: Implement in `executor/lockcmd.go`**

- Add to `lockFile` after `RecordedAt`:
  `ArchiveDate string \`json:"archive_date,omitempty"\`` with a one-line comment (PR 2: YYYY-MM-DD the closure came from).
- In `loadLockFile`, after the kind check: if `ArchiveDate != ""`, `time.Parse("2006-01-02", ...)` it; on error return `fmt.Errorf("%s: malformed archive_date %q", path, lf.ArchiveDate)`.
- Add `datePart` and `replayDate` exactly per the Interfaces block (`time` is already imported).
- `lockRecord`: add `Timestamp string \`json:"timestamp"\`` to the gen struct (`:198-201`); set `ArchiveDate: datePart(gen.Timestamp)` on the built lockFile (`""` when the generation has none — `replayDate` falls back at read time).
- `lockUpdate`: set `ArchiveDate: datePart(now)` on the built lockFile (`now` already exists at `:303`).

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test . -run 'TestLock|TestReplayDate|TestFormatLockDiff' -v`
Expected: PASS (all lock tests, old + new).

- [ ] **Step 5: Commit**

```bash
git add executor/lockcmd.go executor/lockcmd_test.go
git commit -m "lock: archive_date field + replayDate accessor (#103 PR 2)"
```

---

### Task 2: dated walk helper + fetch rungs (test-first, unit + chain)

**Files:**
- Modify: `executor/archpkg.go` (after `archArchiveURL`, `:30-33`)
- Modify: `executor/main.go` (executor struct `:40-63`; `fetchUnpackArch` URL assembly, after `:931`)
- Test: `executor/archpkg_test.go` (walk unit), `executor/fetch_test.go` (chain; patterns from `TestFetchMissingConcurrent` — `fixturePkgTzst`, `archArchiveBase` override with `t.Cleanup`, store layout `root/kod/store/<name>/<ver>/usr/bin/hello`)

**Interfaces:**
- Consumes: `lockFile.replayDate()` (Task 1) via the new executor field; `archPkgURL(mirror, repo, dirArch, name, version, pkgArch) string` (`archpkg.go:22-24`); `archArchiveBase` (`archpkg.go:28`, a `var`, test-overridable); existing `repos` ordering in `fetchUnpackArch` (`:910-915` — pin's repo first, then other branches).
- Produces:
  - `const alaWalkBackDays = 7`
  - `func alaDateWalk(replayDate string) []string` — dates descending from `replayDate` inclusive, `alaWalkBackDays+1` entries max; `nil` on unparseable input.
  - `executor.replayDate string` field — empty = dated rungs inert. (The production wiring that SETS it lands in Task 3; tests set it directly.)

- [ ] **Step 1: Write the failing tests**

In `executor/archpkg_test.go`:

```go
func TestAlaDateWalk(t *testing.T) {
	want := []string{"2026-03-02", "2026-03-01", "2026-02-28", "2026-02-27",
		"2026-02-26", "2026-02-25", "2026-02-24", "2026-02-23"}
	if got := alaDateWalk("2026-03-02"); !reflect.DeepEqual(got, want) {
		t.Errorf("alaDateWalk = %v, want %v", got, want)
	}
	if g := alaDateWalk("2024-03-01")[1]; g != "2024-02-29" { // leap day
		t.Errorf("leap walk: %q", g)
	}
	if g := alaDateWalk("2026-01-01")[1]; g != "2025-12-31" { // year boundary
		t.Errorf("year walk: %q", g)
	}
	if alaDateWalk("nonsense") != nil || alaDateWalk("") != nil {
		t.Error("invalid replay date must yield nil (rungs inert)")
	}
}
```

(`reflect` is already imported in archpkg_test.go; add it if not.)

In `executor/fetch_test.go` — three chain tests sharing the fixture skeleton (one package pinned `{Version: "5.3.20-1", Checksum: <sha of fixture>, Repo: "core", Arch: "x86_64"}` in `meta.Packages`, `e := &executor{s: &system{chroot: root}, arch: "x86_64", meta: &metadata{Distro: "arch", Generation: 0, Packages: pins}}`, `e.mirror = srv.URL`, `e.branches = []string{"core"}`, `archArchiveBase` overridden to `srv.URL` with cleanup):

1. `TestFetchDatedRungReplay` — server 200s the fixture ONLY under `/repos/2026-12-14/core/` (hit-counted under a mutex), 404s everything else (mirror, blob, and the newer dated path); `e.replayDate = "2026-12-15"`. `fetchMissing(map[string]string{"bash": "5.3.20-1"})` must succeed, `root/kod/store/bash/5.3.20-1/usr/bin/hello` must exist, and the dated counter ≥1. Pins: blob rung 404s → walk-back reaches D-1 → tree-form dated prefix.
2. `TestFetchDatedRungShaMismatch` — same routing, but the pin's `Checksum` is `strings.Repeat("0", 64)`: `fetchMissing` must error naming `bash`, and `root/kod/store/bash` must NOT exist (M4: no half-extracted entry).
3. `TestFetchNoReplayDateNoDatedTraffic` — server counts every request whose path starts with `/repos/` and serves the fixture only there; `e.replayDate` stays `""`. `fetchMissing` must FAIL (mirror 404s) and the `/repos/` counter must be 0.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test . -run 'TestAlaDateWalk|TestFetchDated|TestFetchNoReplay' -v`
Expected: build failure — `alaDateWalk` undefined (the chain tests would fail on merit too: no rungs exist yet).

- [ ] **Step 3: Implement**

In `executor/archpkg.go`:

```go
// alaWalkBackDays: the exact archive date, then this many days back —
// ALA's import lag is under a day, but a gap day must not end the walk.
const alaWalkBackDays = 7

// alaDateWalk: replay dates from replayDate backwards (inclusive), at most
// alaWalkBackDays+1 entries. Invalid input yields nil (rungs stay inert).
func alaDateWalk(replayDate string) []string {
	d, err := time.Parse("2006-01-02", replayDate)
	if err != nil {
		return nil
	}
	out := make([]string, 0, alaWalkBackDays+1)
	for i := 0; i <= alaWalkBackDays; i++ {
		out = append(out, d.AddDate(0, 0, -i).Format("2006-01-02"))
	}
	return out
}
```

In `executor/main.go`, add the executor field after `localRepos` (`:47`):

```go
	replayDate string // #103 PR 2: lock's archive date (YYYY-MM-DD); empty = dated ALA rungs inert
```

In `fetchUnpackArch`, immediately after the blob-archive append (`:931`):

```go
	// #103 PR 2: dated ALA replay — the lock's archive date and the days
	// before it, pin's repo first. Inert without a loaded lock.
	if e.replayDate != "" {
		for _, d := range alaDateWalk(e.replayDate) {
			prefix := archArchiveBase + "/repos/" + strings.ReplaceAll(d, "-", "/")
			for _, r := range repos {
				urls = append(urls, archPkgURL(prefix, r, e.arch, name, version, pin.Arch))
			}
		}
	}
```

(`repos` — pin's repo first, then other branches — already exists at `:910-915`; `strings` is imported. Dated URLs join the same `tried` list, so the existing loud final error at `:991` names every dated URL automatically.)

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test . -run 'TestAlaDateWalk|TestFetch' -v` then `go test .` and `go vet .`
Expected: PASS; full package green; no vet findings in touched files.

- [ ] **Step 5: Commit**

```bash
git add executor/archpkg.go executor/archpkg_test.go executor/main.go executor/fetch_test.go
git commit -m "fetch: ALA dated replay rungs behind lock replay date (#103 PR 2)"
```

---

### Task 3: cmdExec wiring (apply + rollback funnel)

**Files:**
- Modify: `executor/lockcmd.go` (add `replayDateForRoot` near `tryLoadLock`, `:41-49`)
- Modify: `executor/main.go` (`cmdExec`, after the executor is built at `:296`)
- Test: `executor/lockcmd_test.go`

**Interfaces:**
- Consumes: `tryLoadLock`, `lockFile.replayDate()` (Task 1), `executor.replayDate` (Task 2).
- Produces: `func replayDateForRoot(rootAbs string) (string, error)` — `(lf.replayDate(), nil)` when a lock loads, `("", nil)` when absent, the load error when malformed (fail closed). `cmdExec` sets `e.replayDate` from it, so BOTH `apply` (apply.go:494) and `rollback` (manage.go:420) get dated rungs on locked roots, and a malformed lock is fatal before any action runs.

- [ ] **Step 1: Write the failing test** in `executor/lockcmd_test.go`:

```go
func TestReplayDateForRoot(t *testing.T) {
	dir := t.TempDir()
	got, err := replayDateForRoot(dir) // no lock: inert, not an error
	if err != nil || got != "" {
		t.Fatalf("no lock: (%q, %v), want (\"\", nil)", got, err)
	}
	if err := writeLockFile(lockPathFor(dir), seedLock(t)); err != nil {
		t.Fatal(err)
	}
	if got, err := replayDateForRoot(dir); err != nil || got != "2026-12-15" {
		t.Fatalf("seeded lock: (%q, %v), want (\"2026-12-15\", nil)", got, err)
	}
	// malformed lock fails closed (same policy as apply/status)
	if err := os.WriteFile(lockPathFor(dir), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := replayDateForRoot(dir); err == nil {
		t.Fatal("malformed lock must error, not stay inert")
	}
}
```

(`seedLock` carries `ArchiveDate: "2026-12-15"` from Task 1.)

- [ ] **Step 2: Run test to verify it fails**

Run: `go test . -run TestReplayDateForRoot -v`
Expected: FAIL — `replayDateForRoot` undefined.

- [ ] **Step 3: Implement**

In `executor/lockcmd.go`:

```go
// replayDateForRoot: the lock's replay date for a target root — "" when
// there is no lock, the load error when malformed (fail closed, same
// policy as apply/status).
func replayDateForRoot(rootAbs string) (string, error) {
	lf, err := tryLoadLock(rootAbs)
	if err != nil {
		return "", err
	}
	if lf == nil {
		return "", nil
	}
	return lf.replayDate(), nil
}
```

In `executor/main.go` `cmdExec`, immediately after the executor is built (`:296`) and before the action loop:

```go
	// #103 PR 2: a lock under the target root enables dated ALA replay for
	// fetches (malformed lock fails closed, same policy as apply/status).
	rd, err := replayDateForRoot(rootAbs)
	if err != nil {
		return err
	}
	e.replayDate = rd
```

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test .` and `go vet .`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add executor/lockcmd.go executor/lockcmd_test.go executor/main.go
git commit -m "exec: wire lock replay date into the fetch funnel (#103 PR 2)"
```

---

### Task 4: docs + full gates

**Files:**
- Modify: `docs/CONFIGURATION.md` ("Reproducible applies (lockfile)" section, added by PR 1)
- Modify: `NEXT.md` (PR 2 backlog note)

**Interfaces:**
- Consumes: everything above.
- Produces: docs only.

- [ ] **Step 1: Update `docs/CONFIGURATION.md`** — in the lockfile section, add a short paragraph: locked applies fetch missing pinned bytes from ALA's dated repo snapshots (the lock's `archive_date`, walking back up to 7 days) after the mirror and per-package archive rungs fail; the lock's sha256 remains the only trust anchor; AUR/artifact pins stay store-cache-only (nothing preserves old AUR builds).

- [ ] **Step 2: Update `NEXT.md`** — remove/resolve the "PR 2 (ALA index replay)" backlog note; keep the apk-consumption and user-level-locks notes.

- [ ] **Step 3: Full gates** (from `executor/`):

Run: `go build -o kodos-exec .` → builds
Run: `go test .` → PASS
Run: `go vet .` → clean on touched files
Run: `gofmt -l lockcmd.go archpkg.go main.go fetch_test.go lockcmd_test.go archpkg_test.go` → no output
Run: `./kodos-exec suitetest` → lua suites green in-process (regression; no lua changed)
Run: `unshare -r ./kodos-exec selftest` → PASS

- [ ] **Step 4: Commit**

```bash
git add docs/CONFIGURATION.md NEXT.md
git commit -m "docs: ALA dated replay (#103 PR 2)"
```

- [ ] **Step 5: Push + PR**

```bash
git push -u origin feat/ala-dated-replay
gh pr create --title "ALA dated-index replay (issue #103, PR 2)" --body "<summary: archive_date field, dated rungs behind lock, cmdExec funnel wiring, tests>"
```

The user merges the PR themselves.