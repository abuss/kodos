# Config Prelude (#36) — Design

Origin: GitHub issue abuss/kodos#36 (problem statement, proposal, and test
checklist there are accepted as-is; this spec records the decisions the
issue left open). Approved in chat 2026-12-01.

## Decision 1 — injection point: `runLuaScript` boot

A new embedded module `executor/lua/prelude.lua` sets the config-helper
globals:

```lua
local k = require("kodos")
base, flatpak, aur, extend = k.base, k.flatpak, k.aur, k.extend
```

`runLuaScript` (executor/luaembed.go) runs that chunk right after state
setup and before the entry script. Chosen because every lua consumer —
apply's generate/lockfile (the real config-load path via `resolve.load`'s
dofile), suitetest entries, `kodos lua`, install-media binaries — funnels
through that one Go function; "payload ISOs and mirrors get it for free"
is then literally true. Rejected: injecting inside `resolve.load` (misses
`generate.lua:29`'s own dofile loop and test-equivalence's direct
dofiles) and requiring configs to `require("kodos")` themselves
(boilerplate again).

`kodos.lua` is NOT modified. The prelude is 4 lines; no config knob.

Shadowing: a config that declares `local function base(...)` still wins
(lua local-lookup order) — this is the compat story for any config not
yet stripped. A config that assigns the GLOBAL `base = ...` leaks to
later layers in the same state; accepted (issue: "no special case
needed").

## Decision 2 — equivalence drift gets fixed here

`test-equivalence.lua` is the only red gate; its failure IS the drift the
issue predicts: the monolithic example `example/eszkoz/configuration.lua`
is Arch (`repos.base.type = "arch"`, `repos.aur = {type="aur",
helper="yay"}`, `aur(...)` packages) while the modular
`executor/lua/system.lua` + layers are still Alpine (`type = "apk"`, no
aur, stale "(Alpine)" header comments).

Sync direction (user ruling, 2026-12-01, amends the first draft):
**Split — keep both, drop cross-distro equivalence.** The eszkoz example
(modular AND monolithic forms) stays Alpine and stays equivalence-
checked; the Arch-enriched monolithic content moves out of the test's
view into a separate documented showcase, `example/odin/configuration.lua`
(a real Arch+AUR workstation shape — matches odin's live config), which
carries no equivalence obligation.

Concretely: `example/eszkoz/configuration.lua` is restored to Alpine
parity with the modular merge — the drift is 18 diffs, all in the
monolithic file (repos.base arch→apk+dl-cdn+branches, drop `repos.aur`,
drop `desktop` block, drop `locale.extra`, locale.default back to en_US,
drop `base("wireless-regdb","intel-ucode")`, drop the `aur(...)` user
packages). Exit: suitetest fully green — the old "known baseline
failure" is deleted from gate expectations.

## Decision 3 — strip sites and docs

Helper blocks deleted from (all tracked):

- `example/eszkoz/configuration.lua`, `configuration-fixed.lua`,
  `configuration-test.lua`, and the new `example/odin/configuration.lua`
  showcase (copied from the current monolithic file, block stripped too)
- `build/usb/config/config.lua` (alpine install-media config; regenerated
  media inherit the change)
- docs claims: `example/eszkoz/README.md` ("self-contained helpers"),
  `example/eszkoz/PORTABILITY.md` / `IR.md` where they advertise configs
  as self-contained/no-require — reworded to "helper globals are provided
  by kodos; a config may shadow them locally"
- the `-- LOCAL HELPERS` banner inside the stripped files

## Decision 4 — live machines: odin now, eszkoz later

Post-merge on odin: `dry-run` first, then strip the ~30-line helper block
from `/etc/kodos/config.lua`, `kodos apply` → exactly one transitional
generation (config_hash changes by design), package diff empty. eszkoz
gets its strip when it next runs fleet tests (user decision 2026-12-01).

## Testing

1. New suite entry (e.g. `executor/lua/test-prelude.lua`): a config using
   bare `base()/flatpak()` globals produces the identical tagged-list
   table as the inline-helper version; a config defining its own
   `local function base()` shadows the global (one positive + one
   negative fixture, inline in the test).
2. The stripped `test-equivalence.lua` passing IS the byte-identity proof
   for the example (issue checklist item 1).
3. Host-lua workflow `lua test-equivalence.lua` stays runnable: a 2-line
   prelude shim at the top of that test (require("kodos") locals), which
   is harmless when the embedded prelude already set the globals.
4. Live odin check per Decision 4 (post-merge, not a PR gate).

## Out of scope

- Any change to `kodos.lua`'s helper definitions.
- eszkoz live config strip (later fleet pass).
- Hermetic/per-machine prelude variants (YAGNI; the prelude is data-free).
