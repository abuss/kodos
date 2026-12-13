# Artifact source kind — design (#105)

Date: 2026-12-13 · Branch: `feat/artifacts` · Issue: abuss/kodos#105

## Problem

Tools that need a custom build nobody will package have no declarative home: kodos can install repo packages and AUR builds, but there is no way to say "this binary I built myself (or my CI produced) belongs in my generation/farm, pinned". Today that dead-ends at "must exist on a public repo URL".

An **artifact** is a single file the user vouches for personally — a local path or an https URL — installed sha256-pinned into the ordinary store. Building, build inputs, version discovery, and signature checking are explicitly out of scope: the artifact arrives already built; **sha256 is mandatory and the pin IS the version**.

## Decisions from brainstorming

- Version store key: derived `sha-<first 12 hex of sha256>` unless an optional human `version` label is given.
- Destination surface: `into` accepts only `"bin"` (default) in v1 → content lands at `usr/bin/<name>`.
- Scope: BOTH streams in v1 (user decision, overriding a user-first recommendation): system `apply` into the generation's `/usr/bin`, and `kodos user apply` into the farm (`~/.local/usr/bin`).
- Architecture: mirrors the AUR principle (aur.go): materialize → ordinary store → pin into generation metadata → generation/farm/prune/rollback treat it like any package.

## 1. Config surface

New top-level section, valid in system config AND user profile:

```lua
artifacts = {
  { name = "mytool",     src = "~/build/mytool",                    sha256 = "ab12..." },
  { name = "corp-agent", src = "https://ci.example.com/agent-1.4.2", sha256 = "cd34...",
    version = "1.4.2" },
}
```

- Schema (validate.lua, array-of-records precedent at :188): record with `name` string, `src` string, `sha256` string (MANDATORY — a 64-hex-lowercase pattern check), `version` optional string, `into` optional enum `"bin"`. User profile: same section added to the user schema (validate.lua:288-310), the `userconf.lua:139` consumed-keys whitelist, and the profile JSON emit (userconf.lua:213-221).
- `src` local paths are absolutized by the Lua emitter at emit time (`~` expansion + config-directory relative), so the executor never guesses a base directory. URLs must be `https://`.
- Cross-guard (validate.lua, userconf cross-check precedents at :320-361): an artifact name that also appears in `packages` (system: same config; user: profile `packages`) is a hard validation error — both would become pins in one map. Artifact names reuse the existing package-name shape check.

## 2. Pinning — no live resolution; the config IS the lock

- Pin version = `version` label if declared, else `"sha-" .. first 12 hex of sha256`.
- Pins enter `metadata.Packages` Go-side during install, mirroring `pinAur` (aur.go:362): `e.meta.Packages[name] = pkgPin{Version: ver, Checksum: <config sha256>, Repo: "artifact"}`. `Arch` left empty — `fetchUnpackArch` (main.go:894) is the only Arch-pin consumer and artifacts never route through it.
- Deliberately NOT via lockfile.lua: `install_packages` builds its fetch set from `metadata.Packages` on the arch path (main.go:655), and artifact names must not be in the lockfile's index-locked set — the same reason AUR names stay out until `pinAur` stamps them.
- `repo="artifact"` is the provenance marker in every downstream view (lock JSON, generation.json, rollback diffs). #104 later adds `repo="github"` the same way.

## 3. Fetch + store

Shared Go helper (new file `artifact.go`):

```go
func fetchArtifact(fetchRoot, name, version, src, sha256hex string) error
```

Store hit at `<store>/<name>/<version>/` (real dir) → skip (idempotent re-apply). Otherwise: local `src` = `os.Open`, https URL = existing embedded-CA httpclient (httpclient.go); stream bytes through `sha256`, compare with pin BEFORE landing anything; mismatch or unreachable src = hard error naming name and src (the pin is the contract; no apply-continue). Write to `tmp` under the store entry, rename into place as `<store>/<name>/<ver>/usr/bin/<name>` mode 0755.

- System stream: new op `install_artifacts` at **rank 8** (ir.go opRank:62-80, beside `install_aur_packages`:70; dispatch main.go ~:482). Emitted by generate.lua after `install_packages`/`install_aur_packages` (generate.lua:352-360) carrying `{ name, src, sha256, version, into }` per stanza; handler `installArtifacts` runs the skip-check, stamps `e.meta.Packages` (pinAur mirror), and prints one line per fetched artifact: `artifact <name> <ver> (user-vouched, sha256-pinned)`.
- User stream (`kodos user apply`): artifacts split out in the repo switch (user.go:474) before `lockWants` — they are never index-locked. Pins built directly from the profile stanza. Fetch via `fetchArtifact` against the synthetic executor's per-user store (user.go:504-508 already builds `executor{s: &system{chroot: home, storeDir: userStore}...}`).

## 4. Materialization, removal — existing machinery

- System: `createGeneration` (store.go:855) links each pinned name's store tree into the generation; only filter is `.`/`etc` entries (store.go:883), so `usr/bin/<name>` → `/usr/bin/<name>` with zero changes.
- User: `stampUserUsr` (user.go:950) hardlinks `<userStore>/<name>/<ver>/usr/**` into the farm — same layout, zero changes.
- Remove a stanza → the action/pin disappears → next generation drops the file; store pruning and rollback behave as for any package. Forcing a re-fetch of a same-version artifact = delete the store entry (same as AUR's documented escape).

## 5. Loudness (zero-provenance posture)

- `userStatusTo` (user.go:720): pin lines become `pin <name> <version> [<repo>]` — badges artifacts AND finally aur.
- System `status` stays count-only (no per-name listing exists; not expanding it in v1).
- Apply-time: one `artifact <name> <ver> (user-vouched, sha256-pinned)` line per fetch (system), and the user stream's existing `pin %s %s` line (user.go:544) gains the same ` [artifact]` badge.

## Error handling

- sha256 mismatch, unreachable URL, missing local file, unreadable local file: hard error naming artifact + src; apply aborts. No fallback to live/cached bytes.
- Validation errors (missing sha256, non-https URL, bad `into`, name collision with packages, bad name shape) refuse the config before any fetch.

## Out of scope (explicit)

Building or build inputs; version discovery/auto-update; tar.gz/zip extraction; `into` beyond `"bin"`; signature/attestation verification (cosign/sigstore is a separate decision); GitHub-release discovery (#104); system `status` per-name listing.

## Testing

- Go unit (`artifact_test.go`): fetchArtifact happy local path + mode 0755 + exact bytes; sha mismatch → error and no store entry; URL via `httptest.Server`; skip-on-existing; version derivation (`sha-` default, label override).
- Go stream tests: system `installArtifacts` stamps meta.Packages with Repo="artifact"; user stream end-to-end: profile stanza → fetch into user store → `stampUserUsr` farm link exists and is executable; name-collision config refused.
- Lua pins: test-validate (new section: good stanza passes; missing sha256 / bad into / collision errors), test-generate (`install_artifacts` action emitted with src absolutized), test-userconf (section flows into profile JSON).
- Existing suites stay green (`test-equivalence` pre-existing failure aside).
