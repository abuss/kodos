# Unified Multi-Distro Install ISO Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build one Alpine-live Kodos installer ISO that can install Alpine, Arch, or Debian from an explicitly selected staged or external config.

**Architecture:** Keep the existing Alpine ISO remaster and `kodos install` execution funnel. Unify staging into one payload containing all target configs and the union of live-host tools, add fail-closed target selection to `run-install.sh`, and gate live preparation by the selected config's `repos.base.type`.

**Tech Stack:** POSIX shell, Lua configs, Go kodos executor, xorriso, Alpine APK tooling, existing media test scripts.

**Spec:** `docs/superpowers/specs/2027-01-01-unified-install-iso-design.md`

## Global Constraints

- The boot medium is the existing Alpine 3.24 standard ISO, preserving BIOS/UEFI isohybrid metadata.
- The target is installed only through `kodos install`; target package managers are never run in the live host.
- `repos.base.type` is authoritative for target behavior.
- `--config` and `--target` together are an error.
- A non-interactive run with multiple configs and no selector fails; no first-file fallback.
- Debian v1 is amd64, requires a suite, and uses live package index fetches.

## Review Focus

- Missing staged config for one target must fail before disk/network mutation.
- `--dry-run` must remain non-mutating even with target/network selection flags.
- `--network-only` must exit before any config/disk requirement while retaining remote-config usability.
- Arch-only Btrfs module preparation must never run for Alpine or Debian.
- ISO-only and USB builds must stage identical payload contents.

---

### Task 1: Add Debian installer config and target-selection RED tests

**Files:**
- Create: `build/usb/deb-config/debian-machine.lua`
- Modify: `build/usb/test-live-network.sh`
- Modify: `build/usb/test-alpine-media.sh`

**Interfaces:**
- Consumes: existing config schema and Debian backend in `executor/lua/backends/deb.lua`
- Produces: valid standalone Debian testing config plus failing launcher selection assertions

- [ ] **Step 1: Write the failing launcher tests**

Extend `test-live-network.sh` assertions to require:
- `--target alpine` passes `config/alpine-machine.lua`
- `--target arch` passes `config/arch-machine.lua`
- `--target deb` passes `config/debian-machine.lua`
- `--config X --target deb` exits with `cannot combine --config with --target`
- no selector in a non-terminal process exits with `select a target`

- [ ] **Step 2: Run the focused test and verify it fails**

Run: `sh build/usb/test-live-network.sh`
Expected: FAIL because `run-install.sh` does not parse `--target`.

- [ ] **Step 3: Add `build/usb/deb-config/debian-machine.lua`**

Create a standalone config mirroring `alpine-machine.lua` shape with:
- `repos.base`: `type="deb"`, `mirror="https://deb.debian.org/debian"`, `suite="testing"`, components `main`, `contrib`, `non-free`, `non-free-firmware`
- GRUB EFI, default Debian kernel, standard Intel modules
- GPT layout: boot 512MB vfat, root 32GB ext4, home remainder ext4, swap 8GB
- host name `kodos-debian`, locale `en_US.UTF-8`, UTC, bash root/install user, systemd services
- `sudo` package and `base("network-manager", "openssh-server")` only where not already supplied by services

- [ ] **Step 4: Validate the Debian config emits an IR stream**

Run: `executor/kodos-exec lua generate.lua build/usb/deb-config/debian-machine.lua` (from a built binary)
Expected: JSON actions with distro `deb`, suite `testing`, `install_packages`, and GRUB actions; exit 0.

- [ ] **Step 5: Commit**

```bash
git add build/usb/deb-config/debian-machine.lua build/usb/test-live-network.sh
git commit -m "test(usb): pin unified target selection"
```

### Task 2: Implement fail-closed target selection in the launcher

**Files:**
- Modify: `build/usb/run-install.sh:26-145`
- Test: `build/usb/test-live-network.sh`

**Interfaces:**
- Consumes: staged config directory and `--target/--config` argv
- Produces: `CFG` selected before network-only/config validation; unchanged installer argv minus launcher-only `--target` and `--network-only`

- [ ] **Step 1: Implement argument parsing**

Add `TARGET`, capture `--target VALUE`, strip neither arbitrary arguments nor values. Reject `--config` + `--target`; reject unknown targets; reject `--dry-run --network-only` as existing.

- [ ] **Step 2: Implement config selection**

If `CFG` is set, use it. Else if `TARGET` is set, map to `$PAYLOAD/config/alpine-machine.lua`, `arch-machine.lua`, or `debian-machine.lua` and require it. Else if stdin is a terminal, print menu 1/2/3 and read selection. Else fail with `select a target with --target ... or provide --config ...`.

- [ ] **Step 3: Strip launcher-only flags before `kodos install`**

Build a `KODOS_ARGS` positional list without `--target`, its value, or `--network-only`; preserve `--config`, `--dry-run`, `--device`, all installer flags and layers exactly.

- [ ] **Step 4: Run focused test**

Run: `sh build/usb/test-live-network.sh`
Expected: PASS, including all three target mappings and ambiguity failures.

- [ ] **Step 5: Commit**

```bash
git add build/usb/run-install.sh build/usb/test-live-network.sh
git commit -m "feat(usb): select installer target explicitly"
```

### Task 3: Stage one Alpine/Arch/Debian payload

**Files:**
- Modify: `build/usb/mkinstall-usb.sh`
- Modify: `build/usb/mkinstall-iso.sh`
- Modify: `build/usb/test-alpine-media.sh`
- Modify: `build/usb/test-arch-media.sh`

**Interfaces:**
- Consumes: all three config directories, one live-tool APK set
- Produces: one `$OUT` and one `kodos-install-<rel>.iso`

- [ ] **Step 1: Write failing staging assertions**

In both Alpine and Arch media tests, require one stage contains:
- `config/alpine-machine.lua`
- `config/arch-machine.lua`
- `config/debian-machine.lua`
- one `live-ssh.sh`, unified README, Git/OpenSSH/WPA live APKs.

- [ ] **Step 2: Run media staging tests to verify failure**

Run: `sh build/usb/test-alpine-media.sh`
Expected: FAIL missing Debian config or unified stage expectation.

- [ ] **Step 3: Unify `mkinstall-usb.sh` staging**

Remove `TARGET=alpine|arch` case selection for payload directories. Use one `OUT` (`build/usb/stage`), union live APK list, copy all three config files into `$OUT/config`, copy one unified `live-ssh.sh`, and remove `fetch_arch_dbs` invocation from `stage_payload`.

- [ ] **Step 4: Keep compatibility arguments benign**

Accept but ignore leading `alpine|arch` for existing scripts during migration; the argument must not alter staged contents. Treat no positional selector as the standard command.

- [ ] **Step 5: Unify `mkinstall-iso.sh`**

Remove `TARGET` branch. Build the single stage and output `kodos-install-<rel>.iso`. Preserve any optional explicit output path.

- [ ] **Step 6: Run Alpine and Arch media tests**

Run:
- `sh build/usb/test-alpine-media.sh`
- `ARCH_DESC_DIR=/tmp/opencode/arch sh build/usb/test-arch-media.sh`
Expected: PASS; each test stages the same complete payload and builds an ISO.

- [ ] **Step 7: Commit**

```bash
git add build/usb/mkinstall-usb.sh build/usb/mkinstall-iso.sh build/usb/test-*.sh
git commit -m "feat(usb): stage unified multi-distro media"
```

### Task 4: Gate live behavior by selected config type

**Files:**
- Modify: `build/usb/run-install.sh`
- Test: `build/usb/test-live-network.sh`

**Interfaces:**
- Consumes: selected config file; existing network/bootstrap flow
- Produces: backend-specific live preparation with identical install delegation

- [ ] **Step 1: Add failing backend-gate tests**

Add three synthetic config cases and assert:
- `arch`: Btrfs module/preparation path may run.
- `apk` and `deb`: Btrfs preparation does not run.
- all three: install delegates with the selected config and binary.

- [ ] **Step 2: Implement config type detection**

After `CFG` exists, set `IS_ARCH`, `IS_DEB`, `IS_ALPINE` from `repos.base.type`. Keep Btrfs preparation under `IS_ARCH`; Debian and Alpine use the generic ext4 path unless their config chooses btrfs.

- [ ] **Step 3: Keep SSH target-neutral**

Normal installs may start SSH when requested by the existing live setup policy; `--network-only` is target-neutral and does not require a config.

- [ ] **Step 4: Run focused and media tests**

Run: `sh build/usb/test-live-network.sh`
Then run Alpine and Arch media tests.
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add build/usb/run-install.sh build/usb/test-live-network.sh
git commit -m "refactor(usb): gate live setup by config type"
```

### Task 5: Add Debian installer dry-run verification

**Files:**
- Modify: `build/usb/test-alpine-media.sh` (rename test scope in comments only if desired)

**Interfaces:**
- Consumes: unified staged `debian-machine.lua`, generated `kodos` binary
- Produces: successful Debian testing dry-run evidence

- [ ] **Step 1: Write the Debian media assertion**

Run the staged binary with `kodos lua generate.lua` on the Debian config and assert:
- distro `deb`
- configure_repos suite `testing`
- no AUR `install_aur_packages` action
- kernel/initramfs and GRUB actions exist.

- [ ] **Step 2: Run it RED**

Run the updated media test. Expected: FAIL if Debian config is absent or invalid.

- [ ] **Step 3: Run full Debian dry-run from the staged launcher**

Invoke the staged `run-install.sh --target deb --dry-run` with a scratch root and static/live config.

- [ ] **Step 4: Verify closure and output**

Expected: exit 0, `packages locked` nonzero, `repos: deb`, no package manager tool execution on the target, and output names the testing suite.

- [ ] **Step 5: Commit**

```bash
git add build/usb/test-alpine-media.sh
git commit -m "test(usb): verify Debian target dry-run"
```

### Task 6: Update documentation and final verification

**Files:**
- Modify: `build/usb/README.md`
- Modify: `build/usb/README-arch.md`
- Modify: `docs/INSTALL.md`
- Create: `build/usb/README-deb.md`

**Interfaces:**
- Consumes: unified commands and target selection behavior
- Produces: one-distro-agnostic runbook plus Debian constraints

- [ ] **Step 1: Rewrite build commands**

Replace Alpine/Arch-specific ISO commands with one command and target selection at install time. Document `--target`, `--config`, `--network-only`, remote config transfer, and that `--config` + `--target` is invalid.

- [ ] **Step 2: Add Debian README**

Document Debian testing mirror/suite, UEFI, live tools, network, config checks, dry-run, install, and the v1 amd64/remote-only limitations.

- [ ] **Step 3: Run full verification**

Run:
- `sh -n build/usb/*.sh`
- `sh build/usb/test-live-network.sh`
- `sh build/usb/test-alpine-media.sh`
- `ARCH_DESC_DIR=/tmp/opencode/arch sh build/usb/test-arch-media.sh`
- `cd executor && go test ./... -count=1`
- `git diff --check`
Expected: all pass.

- [ ] **Step 4: Inspect ISO once**

Run `xorriso -indev build/usb/iso/kodos-install-<rel>.iso -find /kodos/config -maxdepth 1` and assert the three machine configs are present.

- [ ] **Step 5: Commit**

```bash
git add build/usb/README.md build/usb/README-arch.md build/usb/README-deb.md docs/INSTALL.md
git commit -m "docs(usb): document unified three-distro installer"
```
