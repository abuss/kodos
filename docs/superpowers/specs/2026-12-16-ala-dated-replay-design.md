# ALA dated-index replay (issue #103, PR 2): rebuild locked applies from the archive

Date: 2026-12-16
Status: approved design, pending spec review
Scope: PR 2 of 2. Builds on PR 1 (merged as `4b592e3`): the lockfile
lifecycle (`kodos lock record/update/unlock`, strict roll-forward apply).

## Problem

PR 1 made applies reproducible: the lock pins the whole closure
(name → version + sha256 + repo badge) and a locked apply reproduces it
exactly. But *fetching* pinned bytes still relies on a chain that ends at
the per-package blob archive (`archive.archlinux.org/packages/<letter>/…`,
`executor/main.go:931`). That archive is keyed only by
name-version-arch and has known gaps (removals, renames), and the lock
never records *which day* its closure came from — so a store-empty machine
re-applying months later has no authoritative "repo state of day X" to ask
for. ALA keeps exactly that: dated full repo snapshots
(`archive.archlinux.org/repos/…`) going back to 2013.

Field-verified 2026-12-16 against the live archive:

- The dated tree is a byte-identical mirror snapshot with the SAME filename
  layout as live mirrors: `repos/YYYY/MM/DD/<repo>/os/x86_64/<name>-<ver>-<pkgArch>.pkg.tar.zst`
  (confirmed via `core.db`'s `%FILENAME%` = `bash-5.3.20-1-x86_64.pkg.tar.zst`,
  and that exact URL serving 200 at the 2026-12-15 path).
- Import lag is under a day (the 15-Dec snapshot existed on 16-Dec evening);
  no gap days in the current month; year dirs back to 2013.
- Directory listings hide package files — but filenames are deterministic
  from lock fields, so no index parsing is ever needed.

So the whole feature is one more URL rung, with the lock's sha256 pins as
the only trust anchor. No pacman, no GPG-on-old-material, no new trust
decision (trust chain unchanged: `executor/archpkg.go:15-17`).

## Goals

- A locked apply on a store-empty machine rebuilds its closure from ALA's
  dated snapshots when the mirror and blob rungs fail.
- The lock is self-contained: it carries its own replay date
  (`archive_date`), independent of a possibly-GC'd generation file.
- Failure stays loud and bounded: every tried dated URL is named in the
  final error; no silent live fallback, ever.

## Non-goals (deferred, explicitly)

- **Index parsing / provenance verification** (checking a pin was published
  in its repo on the recorded date): filenames are deterministic and bytes
  are sha256-gated, so parsing the dated sync DB buys nothing here.
- **Debian / `snapshot.debian.org` mapping**: noted for the future Debian
  backend (#12) — Debian's equivalent is stronger (every published `.deb`
  archived since 2005, dated apt sources, `check-valid-until=no` instead of
  keyring questions). When #12 exists, the same lock lifecycle + dated-rung
  pattern applies with a Debian-local replay source. Nothing built now.
- **apk lock consumption**, **user-level locks** (already deferred in PR 1).
- **`/repos/last/` alias semantics**: replay must be date-pinned to the
  lock, not the archive's head.
- **Forward date walk**: the closure demonstrably existed on the recorded
  date, so older snapshots are strictly safer than newer ones (a rotation
  can't un-serve a file the lock pinned from that day).
- Config knobs for the date or walk-back window.

## Design

### Lock format: `archive_date`

One new *optional* field on `lockFile` (`executor/lockcmd.go:25-33`);
schema_version stays 1 (additive, no migration):

```json
"archive_date": "2026-12-15"
```

Semantics: the UTC calendar date (`YYYY-MM-DD`) on which the closure last
existed in the live repos as kodos knew them.

- `lock update` → the date part of `now` (the same timestamp that becomes
  `recorded_at`; the index was live-resolved today).
- `lock record` → the date part of the *generation's* `timestamp`
  (`ir.go:45` — the true "existed" date; `recorded_at` can postdate a
  rotation). Generation JSON without a timestamp → fall back to
  `recorded_at`'s date.
- Pre-PR2 locks (field absent) → fall back to `recorded_at`'s date via one
  accessor: `replayDate()` = `archive_date` if set, else `recorded_at[:10]`
  if it parses as a real date, else `""` (rungs inert — never fabricate a
  date from garbage).
- Validation in `loadLockFile` (`lockcmd.go:53-69`): if present, the field
  must parse as a real `YYYY-MM-DD` date — malformed is a hard error, same
  fail-closed policy as schema_version/kind.
- `archive_date` lives ONLY in `lock.json` — not in generation manifests,
  not in the status line, not in the lock diff output.

### Dated replay rungs (fetch chain)

In `fetchUnpackArch` (`executor/main.go:905-931`), AFTER the existing
`/packages/` blob rung fails (blob archive is cumulative and canonical;
dated rungs only fill its gaps — zero extra cost on the happy path):

- URL shape: `archArchiveBase` (same host, `archpkg.go:28`) +
  `/repos/YYYY/MM/DD/<repo>/os/<dirArch>/<name>-<version>-<pkgArch>.pkg.tar.zst`
  — literally `archPkgURL(base+"/repos/Y/M/D", repo, dirArch, name,
  version, pkgArch)` (`archpkg.go:22-24`): the dated tree needs no new URL
  code, only a dated prefix.
- Date walk-back: the exact replay date, then up to 7 days earlier (8
  dated dates total; covers the ~1-day import lag and any gap day).
- Repo order within each date: the pin's repo badge first, then the other
  branches in mirror order — mirroring the existing mirror rung.
- Loop order: outer = dates (descending), inner = repos.
- Every candidate goes through the SAME sha256 verification and the SAME
  loud final error, which already lists every attempted URL.
- `ponytail:` worst case is 8 dates × N repos of 404s on total failure —
  bounded, error-path only; no caching of "date missing" knowledge.

### Plumbing

`apply` loads the lock at `apply.go:422`. When a lock is present, the
executor carries the resolved replay date (one string field set at
lock-load time: `lf.replayDate()`); every fetch path without a loaded lock
leaves it empty. `fetchUnpackArch` fires dated rungs only when it is
non-empty — so:

- Locked apply → dated rungs active (this is the whole point).
- Unlocked apply / generation rollback without a lock → today's chain,
  unchanged.
- AUR/artifact pins (no repo badge) → no dated rungs; store-cache-only,
  unchanged.

### Failure semantics

| Situation | Behavior |
|---|---|
| No lock file | Today's chain, unchanged (dated rungs inert) |
| Lock + store hit | Unchanged — no network at all |
| Lock + store miss | store → mirror → blob → dated (walk-back) → loud fatal naming every URL incl. dated ones |
| Dated bytes arrive, sha256 mismatch | Fatal, same as today (dated snapshots are immutable; mismatch = wrong file) |
| Malformed `archive_date` in lock.json | Fatal at load (fail closed, like schema/kind) |
| Lock without `archive_date` (pre-PR2) | Falls back to `recorded_at`'s date |
| Replay date empty (no usable date at all) | Dated rungs inert; today's behavior |
| Closure resolved early-UTC against a mirror that rotated later the same day; today's ALA snapshot lacks the pin | Dated rung 404s, walk-back covers it; if the pin was *added* that same day, the error names every tried date — re-run `lock update` after the archive catches up |

## Testing

All Go-side; this PR touches no Lua.

- `executor/lockcmd_test.go`: `lock update` writes `archive_date` =
  today; `lock record` takes the generation timestamp's date, and falls
  back to `recorded_at`'s when the generation has none; `loadLockFile`
  rejects malformed `archive_date` (bad shape, impossible date);
  `replayDate()` fallback ladder.
- New dated-URL tests (`executor/archpkg_test.go` patterns): the builder
  emits the exact tree-form string; the walk-back produces D..D-7 in
  order; repo order puts the pin's repo first.
- Chain-order test (httptest, `archArchiveBase` overridden — it is already
  a `var`): mirror 404 → blob 404 → dated 200 with correct bytes → store
  entry written, sha256 verified; dated bytes with wrong sha → fatal
  naming URLs; NO lock → the dated server is never touched (request
  counter).
- Full gates: `go test .`, `go vet`, gofmt on touched files, the lua
  suites (expected unchanged), `unshare -r ./kodos-exec selftest`.

## Documentation

- `docs/CONFIGURATION.md`: extend "Reproducible applies (lockfile)" —
  dated replay semantics, `archive_date`, walk-back window, and the
  remaining AUR store-cache-only gap.
- `NEXT.md`: the PR 2 backlog note is done; apk consumption note stays.
- `README.md`: unchanged (no new commands).

## Implementation anchors (file:line, verified 2026-12-16 @ 4b592e3)

- `executor/apply.go:422` tryLoadLock; `:443-447` consume-mode lock args
- `executor/main.go:678`, `:709` fetchMissing call sites; `:781`
  fetchMissing; `:905-931` fetchUnpackArch (URL assembly `:926-931`)
- `executor/archpkg.go:22-24` archPkgURL; `:28-33` archArchiveBase +
  archArchiveURL (base is a `var` — test-overridable)
- `executor/lockcmd.go:25-33` lockFile; `:53-69` loadLockFile validation;
  `:198-208` lockRecord generation parse; `:303-315` lockUpdate lf build
- `executor/ir.go:15-20` pkgPin; `:45` metadata Timestamp
- `executor/manage.go:197` status lock line (unchanged)