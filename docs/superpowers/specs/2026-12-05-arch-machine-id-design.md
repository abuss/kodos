# Auto-emit a unique /etc/machine-id (Arch backend)

## Problem

A Kodos generation makes `/etc` **read-only at runtime**, so PID1 cannot
seed `/etc/machine-id` on first boot. `machine-id` is a *runtime-generated*
identity, not a package file, so the store never carries it and the
generation never writes it unless the config explicitly adds a
`files.machine_id` entry.

Consequence (odin field, 2026-12-05): no `/etc/machine-id` →
`/var/lib/dbus/machine-id` is a broken symlink → dbus-broker's forked
broker child ENOENTs on its machine-id read
(`launcher_run_child +344: No such file or directory`) → system bus never
starts → logind `CreateSession` fails → `cosmic-comp` panics
`RuntimeDirNotSet` → `cosmic-greeter` hits start-limit. The whole desktop
chain dies from one missing runtime file.

Today every config must *remember* to add `files.machine_id`. `arch-machine.lua`
and both VM configs do; odin's did not. That is a footgun.

## Why not the obvious fixes

- **Fixed value in every install** (what `arch-machine.lua` does: a literal
  `0a1b...`) is fine for a demo image but wrong for a fleet: every host
  shares one machine-id (journal/peer identity collisions).
- **Random value emitted into the IR each generation** churns on every
  `kodos apply` — the id must be stable machine state, not per-generation
  config.

`machine-id` is *per-host identity*, so it must be resolved at apply time,
idempotently.

## Design (smallest fit: reuse the existing token machinery)

The executor already expands `{UUID:<device>}` tokens in `write_file`
content just before the write runs (`executor/ops.go` `expandUUIDTokens`,
pure + selftested). Add a sibling token `{MACHINE_ID}`.

1. **Backend emits one write_file op** for the Arch backend
   (`executor/lua/backends/arch.lua`), only when the config did not already
   declare a `machine-id` file (config-declared value wins, so
   `arch-machine.lua`'s fixed id and odin's explicit unique id are both
   honoured untouched):

   ```lua
   files.machine_id_auto = {
     path = "/etc/machine-id",
     mode = "0444",
     content = "{MACHINE_ID}\n",
   }
   ```

2. **Executor resolves `{MACHINE_ID}` at apply time** (mirror of
   `expandUUIDTokens`, pure + selftested). Resolution `machineId(rootDir)`:
   - If the target's `<gen-etc>/machine-id` already exists and is valid
     32-hex → return it unchanged (**keep identity, no churn across applies**).
   - Else generate a fresh 32-hex (`/dev/urandom`, same source
     `systemd-machine-id-setup` uses) → written once, stable thereafter.

   `write_file` already lands in the live/generation `/etc`
   (`store.go`/`store_test.go`: bootstrap `write_file` ops land in the root
   `/etc`), so the file is present in the generation before any service
   starts at boot.

Properties: unique per host, stable across applies, survives read-only
runtime `/etc`, no schema addition (it's an ordinary `write_file`), and
config-level overrides still win.

## Scope

- **Arch backend only**, per request. The same `{MACHINE_ID}` helper is
  backend-agnostic and can be wired into the Alpine backend later if Alpine
  bare-metal shows the same gap (dbus-daemon also needs it). Not done now.

## Tests (red first)

- IR generation: Arch config with no explicit machine-id → stream contains a
  `write_file` op for `/etc/machine-id` with content `{MACHINE_ID}`; Arch
  config with an explicit `files.machine_id` → that op is present and the
  auto one is **not** (no double-write / no clobber).
- Pure `expandMachineIdToken`: absent → generates 32-hex; present+valid →
  returns existing byte-for-byte; present+invalid → regenerate. Selftested
  alongside `expandUUIDTokens`.

## Follow-up (not this PR)

Once the backend auto-emits, the explicit `files.machine_id` entries in
`arch-machine.lua`, the VM configs, and odin's seed become redundant and can
be dropped (kept for now since they still work and the fixed demo id is
intentional for images).
