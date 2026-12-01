# Config Prelude (#36) — Implementation Plan

Spec: `docs/superpowers/specs/2026-12-01-config-prelude-design.md`
Origin: GitHub issue abuss/kodos#36.

**Goal:** every lua chunk kodos runs — and every config layer it
dofiles — sees the helper globals `base/flatpak/aur/extend`, so config
files no longer hand-write helper blocks. Along the way the red
`test-equivalence` gate turns fully green via the Split ruling (eszkoz
stays Alpine in both forms; the Arch-enriched monolith becomes the
separate `example/odin` showcase).

**Architecture:** one embedded module `executor/lua/prelude.lua`, run
inside `runLuaScript` (executor/luaembed.go) after `package.preload`
registration and before the entry script. Every lua consumer — apply's
generate/lockfile (`resolve.load`'s dofile), suitetest entries,
`kodos lua`, install-media binaries, `kodos_run` children — funnels
through that one Go function, so media/payload ISOs get the prelude for
free. `kodos.lua` is NOT modified; the prelude re-exports its helpers.

**Branch:** `feat/config-prelude` off main (main = spec commit `93e85a0`).

**Tech stack:** gopher-lua (executor), host lua5.4 for the standalone
suite workflow, no new dependencies.

## Global Constraints

- No new dependencies. `executor/lua/kodos.lua` untouched (helpers
  reused verbatim from it).
- Every task ends green:
  `cd executor && go build ./... && go vet ./... && go test ./... && ./kodos selftest && ./kodos suitetest`
  — EXCEPT that `test-equivalence.lua` stays red until Task 2 (it is the
  known baseline failure). After Task 2 the suite must be **fully green,
  no exceptions** — the baseline-failure carve-out is retired.
- A config that declares its own `local function base(...)` must still
  win (local shadows the prelude global).

## Review Focus

- Prelude chunk runs AFTER the preload loop (it needs
  `require("kodos")`) and before the entry script load.
- `test-prelude.lua` pins all three behaviors: globals exist, a
  dofile'd config sees them, a config-local helper shadows them.
- Host-lua workflow stays runnable: `cd executor/lua && lua
  test-equivalence.lua` must pass after the strip (2-line shim in that
  test).
- The dofile'd path is the real one: apply/lockfile load configs via
  `resolve.load`'s dofile inside a runLuaScript state — that is what the
  prelude must cover, not `require`.
- `example/odin/configuration.lua` must stay Arch+AUR and must NOT
  participate in equivalence (pinned in test-prelude.lua).

---

## Task 1 — Prelude injection + suite pin

**Files:**
- create `executor/lua/prelude.lua`
- create `executor/lua/test-prelude.lua`
- modify `executor/luaembed.go` (in `runLuaScript`)
- modify `executor/main.go` (`cmdSuitetest` suite list)

**Step 1 (RED).** Create the branch, then write `executor/lua/test-prelude.lua`:

```lua
-- test-prelude.lua — pin #36: config-helper globals must exist in every
-- kodos lua state (lua/prelude.lua runs before the entry script), a
-- dofile'd config must see them, and a config-local helper must shadow
-- them. kodos-only: bare host lua has no prelude.
local k = require("kodos")

for _, name in ipairs({ "base", "flatpak", "aur", "extend" }) do
    assert(rawget(_G, name) ~= nil,
        name .. " global missing: prelude did not run")
    assert(rawget(_G, name) == k[name],
        name .. " global is not kodos." .. name)
end

-- bare use inside a config layer (the apply path dofiles configs)
local f = io.open("_scratch_prelude.lua", "w")
f:write('return { packages = extend(base("a"), aur("b")) }\n')
f:close()
local conf = dofile("_scratch_prelude.lua")
io.remove("_scratch_prelude.lua")
assert(#conf.packages == 2 and conf.packages[1].repo == "base"
    and conf.packages[2].repo == "aur",
    "dofile'd config must see prelude globals")

-- a config that defines its own local helper wins
f = io.open("_scratch_shadow.lua", "w")
f:write('local function base(...) return "mine" end\nreturn { b = base("x") }\n')
f:close()
local shadow = dofile("_scratch_shadow.lua")
io.remove("_scratch_shadow.lua")
assert(shadow.b == "mine", "local helper must shadow the prelude global")

print("PASS: config prelude globals")
```

Add the suite entry in `cmdSuitetest` (executor/main.go, list after
`"test-arch-lock.lua",`): `"test-prelude.lua",`.

Run the pin directly (the full suite stops at the first failing entry and
test-equivalence is the known-red baseline, so demo RED on this entry):

```
cd executor && go build -o kodos . && ./kodos lua test-prelude.lua
```

Expect FAIL: `base global missing: prelude did not run`.

**Step 2 (GREEN).** Create `executor/lua/prelude.lua`:

```lua
-- Config prelude (#36): the config-helper globals every config layer may
-- use bare. A config may shadow any of them with a local definition.
local k = require("kodos")
base, flatpak, aur, extend = k.base, k.flatpak, k.aur, k.extend
```

In `runLuaScript` (executor/luaembed.go), insert immediately AFTER the
`package.preload` registration loop (the loop ending
`pt.RawSetString(modname, fn)` / `}`) and before the `os.exit` override
comment:

```go
	// Config prelude (#36): run lua/prelude.lua before the entry script
	// so every script — and every config layer it dofiles — sees the
	// base/flatpak/aur/extend helper globals.
	pre, err := luaFS.ReadFile("lua/prelude.lua")
	if err != nil {
		return "", fmt.Errorf("prelude: %w", err)
	}
	pfn, err := L.Load(strings.NewReader(string(pre)), "@prelude.lua")
	if err != nil {
		return "", fmt.Errorf("compile prelude: %w", err)
	}
	if err := L.CallByParam(lua.P{Fn: pfn, NRet: 0, Protect: true}); err != nil {
		return "", fmt.Errorf("prelude: %w", err)
	}
```

Rebuild; `./kodos lua test-prelude.lua` → PASS. `./kodos suitetest`
still fails at test-equivalence (expected until Task 2); everything else
unchanged.

**Commit:** `lua: config prelude globals (#36)`

---

## Task 2 — Equivalence Split (eszkoz Alpine both forms; odin showcase)

**Files:**
- create `example/odin/configuration.lua` (copy of current
  `example/eszkoz/configuration.lua`, header re-labelled)
- create `example/odin/README.md`
- modify `example/eszkoz/configuration.lua` (undo all 18 drift diffs)
- modify `executor/lua/test-prelude.lua` (showcase pin, 3 lines)

**Step 1 — move the Arch content out.**

```
mkdir example/odin && cp example/eszkoz/configuration.lua example/odin/configuration.lua
```

In the COPY, replace the 5-line header
(`-- Configuration: eszkoz — MONOLITHIC form, DISTRO-NEUTRAL.` through
`-- specific lives in the backend (backends/alpine.lua).`) with:

```lua
-- Configuration: odin — MONOLITHIC form, Arch workstation showcase.
-- The shape of the live odin host (/etc/kodos/config.lua): Arch + AUR,
-- COSMIC desktop. NOT covered by test-equivalence.lua — the eszkoz
-- example is the one with monolithic/modular equivalence.
-- The distro is declared once (repos.base.type); everything else distro-
-- specific lives in the backend (backends/arch.lua).
```

Create `example/odin/README.md`:

```markdown
# odin — Arch workstation example

Monolithic kodos config for a real Arch+AUR desktop (the shape of odin's
live /etc/kodos/config.lua). Helper globals (base/flatpak/aur/extend)
are provided by kodos' config prelude; see `example/eszkoz` for the
modular/monolithic-equivalent Alpine reference example, which
test-equivalence.lua checks.
```

**Step 2 — restore eszkoz mono to Alpine parity.** In
`example/eszkoz/configuration.lua`:

1. repos block: replace
   ```lua
        base = {
            type = "arch",
            mirror = "https://mirror.rackspace.com/archlinux",
        },
        -- AUR packages require explicit repos.aur configuration.
        aur = {
            type = "aur",
            helper = "yay",
        },
   ```
   with the modular values (system.lua:16-20):
   ```lua
        base = {
            type = "apk",
            mirror = "https://dl-cdn.alpinelinux.org/alpine/v3.24",
            branches = { "main", "community" },
        },
   ```
2. locale: `default = "en_CA.UTF-8"` → `"en_US.UTF-8"`; delete the
   `extra = { "en_US.UTF-8", "en_GB.UTF-8" }` line (keep
   `locale = { default = "en_US.UTF-8" }` shape valid).
3. delete the whole `-- ====== DESKTOP ... ======` section (the
   `desktop = { display_manager = "cosmic-greeter", ... }` block) — the
   showcase keeps it.
4. system packages: delete
   `base("wireless-regdb", "intel-ucode"),` and the two comment lines
   above it.
5. user env: replace `packages = extend(base(...15 names...),
   aur("visual-studio-code-bin", "quickemu", "megasync-bin"))` with
   plain `packages = base("neovim", ...same 15 names...)`.

`cd executor/lua && lua test-equivalence.lua` → **PASS** (the test is the
verifier; any residual diff prints as the next FAIL — fix it the same
mirror-the-modular way).

**Step 3 — pin the showcase.** Append to `executor/lua/test-prelude.lua`
before the final print:

```lua
-- the Arch showcase must parse under the prelude and stay Arch+AUR
local odin = dofile("../../example/odin/configuration.lua")
assert(odin.repos.base.type == "arch" and odin.repos.aur.type == "aur",
    "example/odin showcase must stay Arch+AUR")
```

**Step 4 — gates.** Full green for the first time:

```
cd executor && go build -o kodos . && go vet ./... && go test ./... && ./kodos selftest && ./kodos suitetest
```

Expect ALL suites pass — the test-equivalence baseline-failure exception
is now retired.

**Commit:** `example: split eszkoz (Alpine) from odin Arch showcase (#36)`

---

## Task 3 — Strip helper blocks + docs

**Files:**
- modify `example/eszkoz/configuration.lua`, `configuration-test.lua`,
  `configuration-fixed.lua`, `build/usb/config/config.lua`,
  `example/odin/configuration.lua` (all five have the identical block)
- modify `example/eszkoz/README.md` (line 14 claim)
- modify `executor/lua/test-equivalence.lua` (host-lua shim)

**Step 1 (baseline).** Capture stripped-output equivalence proof
(config paths are relative to `executor/lua` — `runLuaScript` chdirs
there; if this command already fails pre-strip for unrelated reasons,
capture the failure output instead — identical before/after is the
invariant):

```
cd executor && ./kodos lua generate.lua ../../build/usb/config/config.lua > /tmp/opencode/cfg-before.txt
```

**Step 2 — strip.** In each of the five config files delete the
`-- LOCAL HELPERS (self-contained; no require())` banner block and the
four `local function extend/base/flatpak/aur` definitions (the run of
lines from the `====` banner through the last `end` before the `--
====... OPERATING SYSTEM CONFIGURATION` banner). Nothing else changes.

**Step 3 — host-lua shim.** In `executor/lua/test-equivalence.lua`,
after the header comment:

```lua
-- #36: kodos injects these via lua/prelude.lua; bare host-lua sets them.
local k = require("kodos")
base, flatpak, aur, extend = k.base, k.flatpak, k.aur, k.extend
```

**Step 4 — docs.** `example/eszkoz/README.md` line 14:

```
| Monolithic | `configuration.lua` (single file; helper globals provided by kodos) |
```

**Step 5 — gates.**

```
cd executor && go build -o kodos . && go vet ./... && go test ./... && ./kodos selftest && ./kodos suitetest
cd executor && ./kodos lua generate.lua ../../build/usb/config/config.lua > /tmp/opencode/cfg-after.txt && diff /tmp/opencode/{cfg-before,cfg-after}.txt
cd executor/lua && lua test-equivalence.lua   # host-lua workflow alive
grep -rn "LOCAL HELPERS" example build        # → no hits
```

Expect: suite fully green; generate output byte-identical before/after
(the strip is a behavioral no-op); host-lua equivalence PASS.

**Commit:** `example,media: drop config helper blocks — prelude provides them (#36)`

---

## Post-merge live (not a PR gate — do after the user merges)

On odin (`ssh abuss@odin`, sudo per-command password): back up
`/etc/kodos/config.lua`, `dry-run`, then strip its helper block, `apply`
→ expect exactly ONE transitional generation (config_hash change by
design), empty package diff; healthy check, then verification comment +
close #36. eszkoz strip deferred to its fleet pass (user decision
2026-12-01).
