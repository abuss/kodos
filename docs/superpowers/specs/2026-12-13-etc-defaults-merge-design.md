# Spec: settings writers merge onto package etc defaults (#100)

Date: 2026-12-13 · Status: approved in conversation · Branch: feat/etc-defaults

## Problem

Package-provided `/etc` state is unpacked and seeded correctly, but the
settings writers (`configure_service`) replace whole files before seeding,
so the package baseline is quarantined and the effective config loses
everything the writer does not render.

Traced end-to-end (all current):

1. Arch/apk package tars are unpacked verbatim into the store, `etc/`
   included (`unpackTarStream`, `main.go:998`; pinned by
   `TestUnpackArchStream`).
2. `create_generation` seeds `etc_default/` (pristine) + `etc_store/`
   (working copies) from the store (`seedEtc`, `store.go:312`).
3. But `configure_service` (rank 16, before create at 18) renders the
   settings map as the **entire** settings file into live `/etc`
   (`configureService`, `ops.go:1560` — `writeFileTo`).
4. `seedEtc` live-wins (`store.go:396-402`) then files that rendered
   file as a "local edit": the stripped kodos file wins everywhere; the
   package default survives only in `etc_default` plus a conflict
   sidecar.

Observed consequence on odin: the openssh baseline carries
`Subsystem sftp internal-sftp`; the 3-line rendered sshd_config loses it;
scp over sftp dies (`-O` fallback needed). Same class applies to every
backend `settings_file`. Separately: `seedEtc` hardcodes the conflict
extension `.apknew` (`store.go:420`) even on arch, while `installEtc`
correctly switches to `.pacnew` (`store.go:630`).

## Decision (scope)

Fix the class where kodos whole-file settings writers clobber package
etc state: **settings become a line-level patch onto the package's
pristine file**. Explicitly out of scope: arch `BACKUP`/%config db
parsing, seedEtc bootstrap/live-wins rework, conflict-noise reduction,
`Include`-directive descent. (#103 territory for pinning concerns.)

## Design

### 1. Baseline plumbing

- `generate.lua` emits `packages = s.packages` in the
  `configure_service` action (the backend registry already maps service →
  packages, e.g. `ssh = { packages = { "openssh" }, settings_file =
  "/etc/ssh/sshd_config" }`).
- `configureService` resolves each package name through the plan pins
  (`ir.go:44 Packages map[string]pkgPin`) to
  `kod/store/<pkg>/<ver>/etc<settings_file>`; first hit in sorted package
  order is the baseline.
- **No baseline → byte-identical to today's whole-file render.** This
  leaves home-dir settings writers (zshrc/bashrc/ssh config, no package
  baseline) unchanged for free.

### 2. Merge semantics (`executor/etcmerge.go`, pure function)

Inputs: pristine baseline text; declared settings keys (already sorted;
rendered via existing `settingsKey` CamelCase mapping) with their
`key value` lines.

- For each declared key: drop baseline **active** lines whose first
  token equals the canonical key. Comment lines (`#...`, including
  commented defaults) survive.
- All occurrences of a declared key are replaced (correct for
  repeatable keys like `ListenAddress`).
- Result: filtered baseline + declared lines appended + final newline.
  Remove-then-append is load-bearing: sshd takes the **first valid**
  match, so an appended override would be silently beaten by an
  uncommented upstream default.
- `Include` directives are not followed — `ponytail:` comment; Arch's
  shipped sshd_config contains none; descent would turn a merge into a
  config parser.
- Deterministic output (sorted keys), because output feeds hardlink/equiv
  comparisons.
- Idempotent across re-applies: the baseline is always the store copy,
  never the live file.

### 3. seedEtc conflict naming (root-cause ride-along)

`store.go:420` uses the same distro switch `installEtc` has
(`arch → .pacnew`, apk → `.apknew`). One branch.

### 4. Downstream interaction — deliberately none

The merged file flows through existing `seedEtc` live-wins as a
legitimate "edited" state. On a later package-version bump the normal
edited-conffile rule applies: merged content kept, new default parked as
`.pacnew-N`. That is pacman-like behavior obtained for free; no seedEtc
changes beyond §3.

## Error handling

- Baseline read failure — store entry missing, package not in the plan
  pins, or the entry lacks the file: treat as no baseline (current
  behavior), never fail the apply.
- Settings render errors unchanged (booleans/ints/strings, existing code).

## Testing

- Merge-fn unit tests: `Subsystem` line kept; active `Port` /
  `PermitRootLogin` replaced (commented ones untouched); repeatable key
  all-occurrences replaced; commented lines untouched; deterministic
  ordering; empty baseline passthrough shape.
- `configureService` integration: `tzstFixture` fake openssh with
  `etc/ssh/sshd_config` + settings map → merged file lands in live root;
  store-missing-package fallback keeps whole-file behavior.
- Arch seed-conflict naming pinned `.pacnew` (extend `TestEtcConflictNames`
  area or a seedEtc test).
- `test-generate.lua` pin updated for the added `packages` field.
- Existing selftest + store/files etc tests must pass untouched (they pin
  the merge machinery this design does not change).

## Acceptance (odin)

After an arch apply: live `/etc/ssh/sshd_config` contains the declared
overrides **and** the openssh baseline (incl. `Subsystem sftp
internal-sftp`); `sftp`/`scp` work without `-O`; re-apply is idempotent.
