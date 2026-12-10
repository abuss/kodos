# Network Static Addressing + Identity (#94) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Give kodos configs a declarative path beyond DHCP NM profiles: static ipv4/ipv6 addressing, interface/MAC binding, managed /etc/hosts, and an optional os-release override.

**Architecture:** Config flows Lua→IR→Go unchanged: validate.lua gains schema keys + a semantic guard, generate.lua passes the new connection fields through into the existing `configure_network` action and emits two more `write_file` actions (hosts always, os-release when declared), and Go's `configureNetwork` renders NetworkManager keyfile sections per nm-settings-keyfile(5). No new executor ops, no new deps.

**Tech Stack:** Lua 5.1 (gopher-lua embedded), Go stdlib only, existing test suites (`go test ./...`, `kodos-exec suitetest`).

**Spec:** GitHub issue abuss/kodos#94 (body = scope list 1-5; out-of-scope list honored: no networkd/ifup, no bonds/bridges, no WPA-enterprise).

## Global Constraints

- Keyfile syntax per nm-settings-keyfile(5): static addresses are indexed `address1=`, `address2=`, ...; lists (`dns`, `dns-search`) are semicolon-joined with trailing `;` (docs example style); `[connection] interface-name=` binds by name; type sections (`[802-3-ethernet]`, `[wifi]`) carry `mac-address=` (nmcli's type-specific `mac`).
- DHCP stays the default: no `ipv4`/`ipv6` block → today's `method=auto` output byte-identical.
- Keyfiles stay mode 0600, parent `/etc/NetworkManager/system-connections` 0700, `/etc/NetworkManager` 0755 (existing behavior, pinned by tests).
- psk stays a secret reference only; raw values never reach the IR.
- IR stays deterministic: connection order already sorted in generate.lua; hosts entries sorted by IP key.
- Known pre-existing failure NOT caused by this work: `test-equivalence` (user's uncommitted WIP in example/eszkoz/packages/all-packages.lua). Do not commit the user's dirty files (example/eszkoz/packages/all-packages.lua, hosts/new/eszkoz/modules/filesystems.lua, untracked hosts/new/ai8g etc.).
- Work on a feature branch off `main` (e.g. `feat/network-static-ip`), one commit per task.

## Review Focus

- A config declaring `connections` under a service other than `networkmanager`, or without `enable = true`, converges to keyfiles nobody reads — the guard must fail at validate time (Task 1f).
- `method=manual` with zero addresses is a no-op profile NM accepts silently — schema requires `addresses` when the block exists (Task 1b).
- Typo'd key inside a connection block silently drops a setting — the record walker's unknown-key error must fire (Task 1c).
- Static config on a machine whose NM service isn't in the plan — same failure class as the first line; guard covers it.
- Existing DHCP configs (example/eszkoz machine layer, hosts/new/eszkoz) must render byte-identical keyfiles — pinned by Task 3b.

---

### Task 1: Schema + guard (validate.lua)

**Files:**
- Modify: `executor/lua/validate.lua` (conn_spec ~:120, system record ~:191, semantic checks near the services walk)
- Test: `executor/lua/test-validate.lua` (extend with scratch-layer cases; the `scratch_layer`/`has` helper pattern already exists)

**Interfaces:**
- Produces: schema keys `services.<nm>.connections.<c>.ipv4` / `.ipv6` = record `{ addresses = strlist (required in block), gateway = {optional="string"}, dns = {optional=strlist}, domains = {optional=strlist} }`, `.match` = `{optional = record { name = {optional="string"}, mac = {optional="string"} }}`; `system.host_entries` = `{optional = dict_of strlist}`, `system.os_pretty_name` / `system.os_id` = `{optional="string"}`. Guard errors (exact substrings the tests pin): `"connections are only supported on the networkmanager service"` and `"connections declared but the service is not enabled"`.

- [ ] **Step 1: Write the failing tests** — append to test-validate.lua, using the existing `scratch_layer` helper over `../../example/eszkoz/system.lua`:
  - must_pass: layer adds `services.networkmanager.connections.wired = { type="ethernet", match={name="eth0"}, ipv4={addresses={"10.0.0.5/24"}, gateway="10.0.0.1", dns={"1.1.1.1","8.8.8.8"}, domains={"lab"}}, ipv6={addresses={"fd00::5/64"}} }` and `system.host_entries = { ["192.168.50.2"] = { "nas.local", "nas" } }`, `system.os_pretty_name = "Kodos Test"`, `system.os_id = "kodos-test"`.
  - must_fail `addresses`: ipv4 block without addresses.
  - must_fail `unknown key`: connection with `ipvs = {...}` typo key.
  - must_fail `connections are only supported on the networkmanager service`: connections under `services.ssh`.
  - must_fail `connections declared but the service is not enabled`: a layer whose networkmanager record has connections but the base's enable is overridden false (`services = { networkmanager = { enable = false, connections = {...} } }`).
- [ ] **Step 2: Run to verify RED** — `cd executor/lua && KODOS_INPROCESS=1 ../kodos-exec lua test-validate.lua` (or plain `lua test-validate.lua`); expect FAIL on the first new case (unknown key `ipv4` / missing guard).
- [ ] **Step 3: Implement** in validate.lua: extend conn_spec with ipv4/ipv6/match records; extend the system record with host_entries/os_pretty_name/os_id; add the guard loop over `conf.services` (any record with a non-empty `connections` table must be named `networkmanager` and have `enable == true`).
- [ ] **Step 4: Run to verify GREEN** — same command; whole file passes.
- [ ] **Step 5: Commit** — `git add executor/lua/validate.lua executor/lua/test-validate.lua && git commit -m "validate: static addressing, interface match, hosts/os-release keys (#94)"`

### Task 2: IR generation (generate.lua)

**Files:**
- Modify: `executor/lua/generate.lua` (nets build ~:384-400, derived-files section ~:206)
- Test: `executor/lua/test-generate.lua`

**Interfaces:**
- Consumes: Task 1 schema keys (validated configs only).
- Produces: `configure_network` connection entries now carry optional `ipv4`, `ipv6`, `match` tables verbatim; a `write_file` action for `/etc/hosts` (always, content = `127.0.0.1 localhost\n::1 localhost\n` + one sorted line per host_entries key: `<ip> <name1> <name2>\n`); a `write_file` action for `/etc/os-release` (only when `system.os_pretty_name` or `system.os_id` declared; content lines `NAME="<pretty or id>"`, `ID="<id>"` when declared, `PRETTY_NAME="<pretty>"` when declared).

- [ ] **Step 1: Write the failing tests** — append to test-generate.lua:
  - base run: `pos(base, "/etc/hosts")` and `base:find('127.0.0.1 localhost', 1, true)`; and NOT `base:find("/etc/os-release", 1, true)`.
  - scratch layer (write temp file like test-validate does) over base: static ipv4 + match + host_entries + os fields; run generate with base+layer; assert IR contains `"ipv4"`, `"10.0.0.5/24"`, `"interface"`… exact: `"eth0"`, the hosts line `192.168.50.2 nas.local nas`, and `PRETTY_NAME=\"Kodos Test\"` inside the os-release content (JSON-escaped newline forms per existing assertion style — check how fstab/tmpfs assertions escape).
  - existing machine-layer connections (`out` run) still produce `configure_network` (assert `pos(out, '"configure_network"')` if not already pinned nearby line 104).
- [ ] **Step 2: Run to verify RED** — `KODOS_INPROCESS=1 ../kodos-exec lua test-generate.lua`; expect FAIL on the hosts assertion first.
- [ ] **Step 3: Implement** in generate.lua: pass `ipv4 = c.ipv4, ipv6 = c.ipv6, match = c.match` into the nets entry construction; emit the hosts write_file right after the hostname one; emit os-release write_file after it, guarded on the two optional fields.
- [ ] **Step 4: Run to verify GREEN** — same command passes; also run `KODOS_INPROCESS=1 ../kodos-exec lua test-lock.lua` — wait, test-lock has a pre-existing failure; run test-generate, test-validate, test-merge, test-userconf, test-settings, test-arch-lock, test-prelude (the known-green set).
- [ ] **Step 5: Commit** — `git add executor/lua/generate.lua executor/lua/test-generate.lua && git commit -m "generate: static network passthrough, managed hosts, optional os-release (#94)"`

### Task 3: Keyfile rendering (main.go)

**Files:**
- Modify: `executor/main.go` (`configureNetwork` ~:1116-1170)
- Test: `executor/main_test.go` (CREATE — no main_test.go exists yet)

**Interfaces:**
- Consumes: IR connection entries with optional `ipv4`/`ipv6`/`match` (`map[string]any` after JSON decode; `addresses`/`dns`/`domains` are `[]any` of strings).
- Produces: keyfile content per nm-settings-keyfile(5): `[connection]` gains `interface-name=<name>` when `match.name`; type section (`[802-3-ethernet]` or `[wifi]`) gains `mac-address=<mac>` when `match.mac`; an `ipv4`/`ipv6` block with `method=manual` + `address1..N=` + `gateway=` + `dns=<;>-joined;` + `dns-search=<;>-joined;` when the respective table exists; absent → today's `method=auto`.

- [ ] **Step 1: Write the failing tests** — main_test.go, table-ish explicit cases, `executor{secrets: map[string]string{"wifi.home.psk":"s3cret"}, s: &system{chroot: t.TempDir()}}`:
  - TestConfigureNetworkStaticV4: ethernet conn with ipv4{addresses={"10.0.0.5/24","10.0.0.6/24"}, gateway="10.0.0.1", dns={"1.1.1.1","8.8.8.8"}, domains={"lab"}} + match{name="eth0"} → file contains `method=manual`, `address1=10.0.0.5/24`, `address2=10.0.0.6/24`, `gateway=10.0.0.1`, `dns=1.1.1.1;8.8.8.8;`, `dns-search=lab;`, `interface-name=eth0`; mode 0600.
  - TestConfigureNetworkStaticV6: ipv6{addresses={"fd00::5/64"}, gateway="fd00::1"} → `[ipv6]` `method=manual`, `address1=fd00::5/64`, `gateway=fd00::1`; `[ipv4]` still `method=auto`.
  - TestConfigureNetworkMacBinding: ethernet + match{mac="00:11:22:33:44:55"} → `[802-3-ethernet]` section with `mac-address=00:11:22:33:44:55`.
  - TestConfigureNetworkDHCPUnchanged: no ipv4/ipv6/match → content equals the current template (`[connection]`+id/uuid/type, `[ipv4] method=auto`, `[ipv6] method=auto`) — byte-pinned against the pre-change renderer output for a wifi+psk conn (psk resolved from secrets).
- [ ] **Step 2: Run to verify RED** — `go test -run TestConfigureNetwork ./...`; expect FAIL (static/match assertions; the DHCP test passes immediately — it's a regression pin, allowed).
- [ ] **Step 3: Implement** in configureNetwork: parse the optional tables; build the `[connection]` block with optional interface-name; extend the type-section body with mac-address; replace the hardcoded ipv4/ipv6 template with a per-family renderer (auto vs manual). Keep UUID + file-mode logic untouched.
- [ ] **Step 4: Run to verify GREEN** — `go test -run TestConfigureNetwork ./...` passes; then full `go test ./...`.
- [ ] **Step 5: Commit** — `git add executor/main.go executor/main_test.go && git commit -m "configure_network: static addressing, interface/MAC binding (#94)"`

### Task 4: Docs + full verification

**Files:**
- Modify: `example/eszkoz/README.md` (connections section ~:104)

- [ ] **Step 1: Document** — extend the connections example with ipv4/ipv6/match keys, `system.host_entries`, `system.os_pretty_name`/`os_id`; note the guard (connections require an enabled `networkmanager` service).
- [ ] **Step 2: Full verification** — `cd executor && go test ./...` AND `cd lua && KODOS_INPROCESS=1 ../kodos-exec suitetest` (expect the two known pre-existing failures only: test-equivalence WIP desync; report anything else by name).
- [ ] **Step 3: Commit** — `git add example/eszkoz/README.md && git commit -m "docs: network static addressing + identity keys (#94)"`
