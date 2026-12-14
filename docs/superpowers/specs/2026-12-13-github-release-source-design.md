# GitHub release source kind — design (#104)

Date: 2026-12-13 · Branch: `feat/github-release` (stacked on `feat/artifacts`, #105) · Issue: abuss/kodos#104

## Problem

Tools that ship only as GitHub Releases (abuss/platypus, Niko1221/Strata) have no
declarative install path. #105 artifacts close most of the gap but demand a raw
single file: goreleaser-style tarballs are rejected, which forced a
hand-uploaded raw asset as a stopgap for moon. #104 removes that stopgap.

A **release artifact** is an `artifacts` entry that names a GitHub release
instead of a src URL: `{ owner, repo, tag, asset }`. kodos builds the download
URL, verifies the downloaded file's sha256, and (for tar.gz) extracts one
executable into the identical #105 store contract. No building, no signatures;
the sha pin is the contract, exactly as #105.

## Decisions from brainstorming

- Shape: **extend `artifacts` records** with a `release` table — NOT a separate
  `github` section. The issue's "one stanza, reused plumbing" thesis is already
  the artifacts path: schema guards, collision guards, `install_artifacts` op,
  store staging, farm/system pinning all stay.
- Pin posture (user decision): **both** — explicit tag+sha is the default, and
  omitting both is an explicit opt-in "latest" resolution at apply time with a
  loud UNPINNED warning. No generation-time network either way.
- Extraction: **tar.gz only** in v1 (stdlib `archive/tar`+`gzip`; platypus and
  Strata ship tar.gz). zip/xz/AppImage: YAGNI per the issue.
- Both streams (system + user), like #105: staging is shared, so it's free.

## 1. Config surface

```lua
artifacts = {
  -- pinned goreleaser tarball: sha = the checksums.txt number for the asset
  { name = "platypus",
    release = { owner = "abuss", repo = "platypus",
                tag = "v0.2.1", asset = "platypus_Linux_x86_64.tar.gz" },
    sha256 = "e8a8d84c..." },
  -- opt-in latest (UNPINNED until #103 lock roll):
  { name = "strata",
    release = { owner = "Niko1221", repo = "Strata", asset = "strata-linux.tar.gz" } },
  -- entry inside the archive other than root <name>:
  { name = "tool", release = { ... }, sha256 = "...", path = "tool-1.2/bin/tool" },
}
```

- Record schema (validate.lua, both system :279 and user :352 tables): add
  `release` = optional record `{ owner = "string", repo = "string",
  asset = "string", tag = { optional = "string" } }` and
  `path` = optional string. `src`/`sha256` become non-mandatory in the record
  table; their pairing rules move to `check_artifacts` (it already exists for
  exactly this kind of guard).
- `check_artifacts` cross-guards (shared system/user, like #105's):
  - exactly one of `src` or `release` per entry (neither / both = error);
  - with `release`: `tag` and `sha256` must appear **together** — tag-without-sha
    is unresolvable, sha-without-tag is unreachable (the asset URL needs the
    tag). Neither = opt-in latest;
  - `path` requires `release` or an archive-named `src` (advisory only: a raw
    src with `path` errors at fetch time, "path given but src is not a tar.gz").
- `userconf.lua`: `release`/`path` pass through the profile JSON emit untouched
  (whitelist at the artifacts block); `~/` absolutization stays src-only.
- Collisions, name shape, duplicate names: unchanged from #105.

## 2. Generation — pass-through only

`generate.lua:366-376`: copy `release` and `path` into the `install_artifacts`
payload alongside name/src/sha256/version. Generation remains fully offline —
no URL building, no resolution in Lua.

## 3. Executor — `artifact.go`

In `installArtifacts`, per entry:

- **URL**: entry with `release` → `src =
  "https://github.com/{owner}/{repo}/releases/download/{tag}/{asset}"`.
- **Format detection** from the src/asset filename: `.tar.gz` or `.tgz` →
  tar.gz; everything else → raw bytes (today's exact behavior). No `format`
  config field — the extension IS the format (goreleaser/Strata name archives
  conventionally; a lying extension fails at extraction, naming the archive).
- **Verify-then-extract**: the sha256 check pins **the downloaded file** (the
  tarball), matching goreleaser `checksums.txt` — the number a human would
  check. Extraction happens only after the check passes. The extracted binary
  lands at the same store contract: `<store>/<name>/<ver>/usr/bin/<name>`
  mode 0755. Other entries (LICENSE, metadata) are ignored; one artifact = one
  executable (multi-binary archives YAGNI).
- **Entry selection**: `path` names the tar entry exactly (`./`-prefixed forms
  normalized). Without `path`, the entry must be a regular file named `<name>`
  at the archive root (goreleaser default); missing → hard error listing the
  archive's file entries and naming `path` as the escape.
- **Opt-in latest**: with `release` but no tag/sha: GET
  `https://api.github.com/repos/{owner}/{repo}/releases/latest` (same
  httpsClient; GitHub publishes no sha256, so resolution yields the tag, the
  sha is computed from the bytes), build the URL, fetch, and print
  `WARNING: artifact <name> @ <tag> is UNPINNED: no #103 lock roll; delete the
  store entry to re-fetch`. Version key = resolved tag. Store-hit semantics
  then freeze those bytes until the documented force escape (delete the store
  entry). Unauthenticated API rate limit (60/hr) is fine at this volume; no
  auth plumbing.
- **Pin provenance**: `Repo = "github"` when the entry has `release`, else
  `"artifact"` (the #105 spec pre-announced this split; status lines read
  `pin platypus v0.2.1 [github]`).
- Version key: `artifactVersion(tag-or-label, sha)` — unchanged derivation; a
  release entry simply supplies the tag as its version label.

Zip-bomb guard for extraction: cap at "largest extracted entry ≤ downloaded
size"; full quota machinery deferred (#105's download-size-cap ledger item
already covers the fetch side).

## 4. Pinning / ops / ranks — unchanged from #105

`install_artifacts` rank 8; stamps BOTH `e.meta.Packages` and `e.resolved`
(createGeneration's set comes from resolved); same hard collision guard vs real
pins; farm (`stampUserUsr`) and generation (`createGeneration`) need zero
changes — the store layout is identical.

## Error handling

- HTTP failure / non-200 / sha mismatch / unreachable API / release has no such
  asset (404 on the built URL): hard error naming name + URL, apply aborts —
  same posture as #105.
- Archive with no matching entry: hard error listing entries.
- Config mistakes (src+release both, tag xor sha, missing asset) refuse the
  config at validation, before any fetch.

## Out of scope (explicit)

Latest resolution *pinned via #103 lock roll* (#103 doesn't exist; the opt-in
is explicitly the WARNING-flagged preview of it). zip/xz/AppImage formats.
Multi-file installs (configs, share/ trees) — one artifact, one binary.
Checksums.txt parsing (the user copies the one number; parsing it would imply
pinning all assets). Separate `github` section. GitHub auth tokens. System
`status` per-name listing.

## Testing

- Go pure units (`artifact_test.go`): URL builder (tag, asset, special chars);
  format detection (`.tar.gz`/`.tgz` vs raw); extraction fixtures: root
  `<name>` entry, `path=` variant, `./`-normalized entry, missing entry →
  error lists contents, tampered tarball fails sha **before** any file lands;
  `releases/latest` JSON parser (fixture body, missing fields).
- Go stream tests: `installArtifacts` with `release` entry → Repo="github",
  Version=tag; opt-in entry against an `httptest` API + asset server → store
  entry + warning line.
- Lua: test-validate (src-XOR-release, tag+sha pairing, release record shape),
  test-generate (`release`/`path` reach the payload), test-userconf (profile
  JSON carries the stanza).
- User-apply e2e: reuse #105's local-src harness with a local `.tar.gz`
  fixture → farm binary exists, executable, hardlinked into the user store.
- Dogfood follow-up (not a gate): swap moon.lua back to the real tarball pin
  and drop the hand-uploaded raw asset.
- Existing suites stay green (`test-equivalence` pre-existing failure aside).
