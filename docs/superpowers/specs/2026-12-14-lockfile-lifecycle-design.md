# Lockfile lifecycle (issue #103, PR 1): reproducible applies

Date: 2026-12-14
Status: approved design, pending spec review
Scope: PR 1 of 2. PR 2 (follow-up, separate spec): ALA dated-index replay.

## Problem

On rolling Arch, every `kodos apply` re-resolves the requested package set
against whatever the live mirrors serve today (`streamIndexes` at
`executor/apply.go:418`, closure solve via `executor/lua/lockfile.lua`
invoked at `executor/apply.go:437`). Consequences:

- Re-applying next month silently drifts to different versions than the
  generation being modified.
- Mid-sync mirrors can produce a torn mix (Tuesday glibc + Thursday
  openssl) — the Arch "no partial upgrades" rule violated by accident.
- Rollback to generation N does not honestly reproduce generation N.
- The existing lock (`generation.json` pins) is enforcement-only: version
  mismatch is fatal (`lock drift`, `executor/main.go:693`), absent deps are
  a warning (`executor/main.go:705`) — never a replay source.

The machinery to fix this already exists: the closure is computed and
stamped on every apply (`generation.json`, `schema_version=1`, byte-
deterministic); the store is sha256-verified; the ALA blob fallback for
arch packages is implemented and exercised (`archArchiveURL`,
`executor/main.go:922`). What is missing: persisting the closure as an
input, and making apply consume it.

## Goals

- Reproducibility is opt-in per host: a lock file's existence turns it on;
  no lock file means today's live-resolve behavior, unchanged.
- With a lock, `kodos apply` reproduces the locked closure exactly — no
  live index fetch, no solver run. Faster and offline-friendly (store
  hits + existing ALA blob fallback).
- One honest way to move the lock: `kodos lock update` (deliberate
  re-resolve against live repos, atomic swap, honest diff display).
- Rollback story improves for free: generation N's manifest already is
  its closure; the lock makes the next apply honest about it.
- Retire the UNPINNED artifact warning on locked re-applies
  (`executor/artifact.go:215`).

## Non-goals (deferred, explicitly)

- **ALA dated-index replay** — PR 2, its own spec (signature-expiry
  wrinkle on old snapshots; index fetch is fail-hard today,
  `fetchIndexes`/`fetchArchIndexes` at `executor/apply.go:140-178`).
- **apk lock consumption** — a lock file on an apk host is a loud error,
  never a silent live fallback (eszkoz/moon keep live behavior until a
  follow-up).
- **User-level locks** (`~/.kodos`) — system only in PR 1.
- **`kodos install` interaction** — install media targets a fresh root
  with no lock file, so it live-resolves exactly as today. Unchanged.
- Pruning/GC of lock-referenced store entries — store GC already reads
  generation manifests (`executor/store.go:1147`); the lock does not
  change GC semantics in PR 1.

## Design

### Activation and file

- Path: `<root>/kod/lock.json` (same root as `kod/actions/` and
  `kod/generation/`).
- Existence is the opt-in. No config keys, no schema changes to configs.
- `kodos lock unlock` removes it. No confirmation prompt (the subcommand
  is explicit; the removal is logged).
- Atomic writes everywhere: temp file + `os.Rename`. Mode 0644, matching
  `generation.json` (`executor/main.go:1292`).

### Format

Reuses the established `pkgPin` map shape (`executor/ir.go:15-20`),
versioned like every other kodos artifact:

```json
{
  "schema_version": 1,
  "kind": "kodos-lock",
  "distro": "arch",
  "source_generation": 12,
  "recorded_at": "2026-12-14T00:00:00Z",
  "requested": ["bash", "linux", "..."],
  "packages": {
    "<name>": { "version": "...", "checksum": "...", "repo": "...", "arch": "..." }
  }
}
```

- `packages`: the full closure, verbatim from a generation manifest —
  provenance badges included (`repo` = `core`/`extra`/`aur`/`github`/
  `artifact`). `repo`/`arch` omitempty exactly as in `pkgPin`.
- `requested`: the config's install_set (the ~149 names), NOT the closure
  — this is what makes removal drift detectable without an index (deps
  of still-requested names are covered by `packages` and never compared
  to the request list). Sorted for determinism.
- `source_generation`: set by `lock record` (the stamped generation the
  closure came from); omitted by `lock update` (the closure has not been
  stamped yet — it becomes generation N+1 on the next apply).
- `recorded_at`: RFC3333 UTC, stamped by both record and update.
- Flatpak is excluded: apps are floating state by design
  (`executor/flatpak.go:3-9`); the lock never carries app ids.
- Unknown `schema_version` or `kind`: hard error, fail closed — same
  policy as `loadMetadata` (`executor/ir.go:123`).

### Commands (`kodos lock ...`, new `executor/lockcmd.go`)

Dispatch added at `executor/main.go:133-191`; bare `kodos lock` prints
usage.

- **`kodos lock record`** — freeze the current state, no network, no
  solve. Reads `<root>/kod/generation/current` → `generation/<N>/
  generation.json` (the read path `manage.go:94-99` already uses;
  `readGenPackages` at `store.go:1147` for the packages map), computes
  `requested` from the config via the pure-Lua `resolve.install_set`
  (no index needed — `lockfile.lua:143` semantics), using the same
  entry config + layers `apply` would use. Writes the lock.
  Errors when there is no readable current generation.
- **`kodos lock update`** — deliberate re-roll. Reuses the apply
  resolve machinery minus staging/exec: fetch indexes
  (`streamIndexes`, `apply.go:418`), run `lockfile.lua` in normal
  (resolve) mode against config+layers, write the resulting closure as
  the new lock atomically, print an honest diff versus the previous
  lock: added / removed / version-changed counts (exact) and up to the
  first 20 names per category, the remainder as "... and N more". No
  packages are installed; apply remains the only mutation path. `requested` comes
  from the same resolve pass.
- **`kodos lock unlock`** — remove `<root>/kod/lock.json`, print what
  was removed. Missing file: not an error, say so.

### Apply consumption (arch only)

In `cmdApply` (`executor/apply.go:321`), when `<root>/kod/lock.json`
exists:

1. **Backend gate**: non-arch backend → fatal, before any side effect:
   `lock consumption is arch-only for now — run 'kodos lock unlock' to
   go back to live resolve`. (apk hosts today have no lock files; this
   guard exists so the day one appears, behavior is loud, never a
   silent fallback.)
2. **Skip** `streamIndexes` and the normal lockfile.lua resolve — no
   network, no solver.
3. Invoke `lockfile.lua` in a new `--consume <lock.json>` mode instead
   (the invocation shape mirrors `lockArgs` at `apply.go:430-437`).
4. `lockfile.lua --consume` does:
   - Load + validate the lock (schema_version/kind/distro must match
     the backend; anything else → `LOCK ERROR`, fail closed).
   - Compute the config's `install_set` exactly as normal mode does
     (`lockfile.lua:143`).
   - Drift checks, both directions, all fatal with the same remediation
     hint (`run 'kodos lock update'`):
     - config requests a name absent from `lock.requested`/`packages`
       → `config requests %s but the lock has no entry`;
     - config drops a name the lock recorded in `requested` →
       `config no longer requests %s but the lock carries it`;
     - a config version pin disagrees with the lock's version for that
       name → `lock pins %s=%s but config pins %s=%s`.
   - Emit the standard lock JSON (`schema_version=1`,
     `kind="kodos-generation"`, `packages` = the lock's map verbatim)
     so every downstream stage is unchanged code: metadata staging
     (`apply.go:447-469`), `install_packages` expansion (the
     "149 requested -> 987 pinned" step reads `meta.Packages`,
     `main.go:652-675`), fetch (`fetchMissing` + ALA fallback), store,
     generation stamping.
5. No lock file → today's path, byte-for-byte unchanged.

### Artifacts / UNPINNED

Locked applies pre-populate `meta.Packages` from the lock. In
`installArtifacts` (`executor/artifact.go:289`): when the name already
has a pin whose `repo` is this handler's own badge (`artifact`/`github`)
and the store entry for the pinned version exists, stamp the pin from
the lock and skip fetch/resolution entirely — **no UNPINNED warning**.
The warning survives only for genuinely live opt-in-latest resolution
(during a lock-less apply, or the one `lock update` that re-resolves an
artifact with no tag/sha). The existing collision guard
(`artifact.go:303-306`) is untouched.

### Status

`kodos status` (`manage.go`) gains one line:

- lock present: `lock: 2026-12-14 (gen 12, 988 pins, arch)`
- no lock: `lock: none (live resolve)`

### Error handling summary

| Situation | Behavior |
|---|---|
| No lock file | Today's live-resolve path, unchanged |
| Lock + arch apply | Consume mode above |
| Lock + apk apply | Fatal before side effects, remediation named |
| Malformed lock JSON / unknown schema_version/kind | Fatal, fail closed |
| Distro mismatch (lock says alpine, host is arch) | Fatal |
| Config adds a name the lock lacks | Fatal: `run 'kodos lock update'` |
| Config removes a requested name | Fatal: `run 'kodos lock update'` |
| Config version pin disagrees with lock | Fatal: `run 'kodos lock update'` |
| Locked package missing from store | Existing chain: local repos → mirror → ALA blob (`main.go:912-922`); final error lists tried URLs — unchanged |
| `lock record` with no current generation | Fatal, says so |
| `lock unlock` with no lock file | Not an error |

## Testing

- `executor/lua/test-lock.lua`: consume mode — happy path (output
  packages == lock packages verbatim), requested-name-not-in-lock,
  removal drift, pin mismatch, distro mismatch, malformed lock,
  unknown schema_version.
- `executor/lockcmd_test.go` (new): record from a fixture generation
  (current-symlink resolution, missing generation error), update writes
  atomically and its diff display counts match a seeded fixture, unlock
  removes / no-op message.
- Apply-with-lock integration (Go, existing apply test harness):
  lock present → no index fetch happens (test server count), the
  resulting generation manifest equals the lock's packages, drift cases
  fail with the remediation string.
- Artifact short-circuit: locked re-apply with an opt-in-latest artifact
  already in the store → no `UNPINNED` in output, pin stamped from the
  lock (extends `artifact_test.go` patterns).
- Full gates: `go test ./...`, `go vet`, gofmt on touched files, the
  lua suites, `unshare -r ./kodos-exec selftest`.

## Documentation

- `docs/CONFIGURATION.md`: new "Reproducible applies (lockfile)"
  section — opt-in semantics, the three commands, drift behavior, what
  is deferred (apk, ALA index replay, user-level).
- `README.md`: command list gains `kodos lock`.
- `NEXT.md`: backlog note for PR 2 (ALA index replay) and apk
  consumption.

## Implementation anchors (file:line, verified 2026-12-14 @ 396b65f)

- `executor/apply.go:321` apply(); `:418` streamIndexes; `:430-437`
  lockfile.lua invocation + KODOS_APK; `:447-469` staged output
- `executor/main.go:133-191` dispatch; `:652-675` install_packages arch
  path; `:689-707` apk live-resolve drift warning; `:922` ALA fallback
  call; `:1292-1324` stampGeneration
- `executor/lua/lockfile.lua:143` install_set; `:277-288` output JSON
- `executor/ir.go:15-20` pkgPin; `:36-48` metadata; `:123` schema gate
- `executor/artifact.go:196-252` stageArtifact; `:215` UNPINNED
  warning; `:289` installArtifacts; `:303-306` badge collision guard
- `executor/manage.go:94-99` generation read; `:180-185` status table
- `executor/store.go:1147-1160` readGenPackages
- `executor/archpkg.go:28-33` archArchiveBase + URL layout