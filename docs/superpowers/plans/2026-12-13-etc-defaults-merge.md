# Etc-defaults merge Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `configure_service` settings become a line-level patch onto the package's pristine `/etc` file from the store, so package baseline lines (openssh `Subsystem sftp internal-sftp`) survive, and arch seed-time conflict files get `.pacnew` naming.

**Architecture:** The store already holds each package's pristine `etc/` tree; `configureService` (ops.go) fetches it, merges the declared settings over it (drop active lines of declared keys, append rendered settings), and writes the merged file where it writes today. `seedEtc` downstream is untouched except its hardcoded `.apknew` conflict extension becomes distro-aware.

**Tech Stack:** Go (executor), Lua (config layer IR emitter), existing test harnesses (`files_test.go` executor-over-tempdir, `tzstFixture`, suitetest for lua).

**Spec:** `docs/superpowers/specs/2026-12-13-etc-defaults-merge-design.md`

## Global Constraints

- No new dependencies; stdlib only. `go vet ./...` and `go test ./...` must stay green.
- Settings key rendering stays exactly `settingsKey` (snake_case → CamelCase, ops.go:427).
- No-baseline behavior must be byte-identical to today's whole-file render.
- Never fail an apply on baseline lookup errors (spec, Error handling).
- Do NOT touch the user's uncommitted WIP files (`example/eszkoz/packages/all-packages.lua`, `example/user/config.lua`, `hosts/new/*`, `build/*`, `test-hosts.sh`, untracked dirs); never `git add -A`, never `reset --hard`.
- Gates: `cd executor && go vet ./... && go test -count=1 ./...`; `go build -o kodos-exec . && ./kodos-exec selftest | tail -1`; `cd lua && KODOS_INPROCESS=1 ../kodos-exec suitetest` (test-equivalence fails on user's dirty WIP — pre-existing, not this branch).

## Review Focus

- `settings_file` outside `/etc/` (e.g. home-dir writers from #47): treated as no-baseline, whole-file behavior — pinned in Task 2.
- Package listed in the action but absent from `e.resolved`/`e.meta.Packages` (or store entry lacks the file): no baseline, no error, whole-file behavior — pinned in Task 2.
- Active baseline line of a declared key that is indented (`  Port 2244`): still recognized and dropped — pinned in Task 1.
- Baseline without trailing newline: merged output ends with exactly one `\n` — pinned in Task 1.
- Declared key that also appears commented (`#Port 22`): comment survives, only active occurrences replaced — pinned in Task 1.

---

### Task 1: mergeEtcFile pure function

**Files:**
- Create: `executor/etcmerge.go`
- Test: `executor/etcmerge_test.go`

**Interfaces:**
- Consumes: nothing.
- Produces: `type etcSetting struct{ Key, Line string }` and `func mergeEtcFile(baseline string, settings []etcSetting) string` — used by Task 2. `Key` is the canonical (CamelCase) token; `Line` is the full rendered line.

- [ ] **Step 1: Write failing tests** in `etcmerge_test.go`:
  - `TestMergeEtcFileKeepsUnrelatedReplacesDeclared`: baseline = `"#Port 22\nPort 2244\n#PermitRootLogin prohibit-password\nSubsystem sftp internal-sftp\n"`; settings = `{{"Port","Port 22"}, {"PermitRootLogin","PermitRootLogin no"}}`. Assert output contains `Subsystem sftp internal-sftp`, contains `#Port 22` and `#PermitRootLogin prohibit-password`, does NOT contain a line equal to `Port 2244`, and contains `Port 22` and `PermitRootLogin no`.
  - `TestMergeEtcFileIndentedActiveLine`: baseline contains `"  Port 2244\n"` → same drop rule applies (leading whitespace ignored for first-token match).
  - `TestMergeEtcFileReplacesAllOccurrences`: baseline with two `ListenAddress` lines → neither survives; one appended.
  - `TestMergeEtcFileTrailingNewline`: baseline `"# x"` (no trailing newline) + empty settings → output `"# x\n"` exactly.
- [ ] **Step 2: Run to verify FAIL** — `cd executor && go test ./... -run TestMergeEtcFile`; expect undefined: mergeEtcFile.
- [ ] **Step 3: Implement** `etcmerge.go`: the struct + function above. Algorithm: split baseline on `\n`; for each line, if `strings.TrimSpace(line)` does not start with `#` and its first field (`strings.Fields`[0]) equals any `Key` → drop; else keep. Append each `Line` in order; join + single trailing `\n`. One comment: `// ponytail: Include directives are not followed — Arch's shipped sshd_config has none; descent would turn this merge into a parser.`
- [ ] **Step 4: Run tests, verify PASS** — same command.
- [ ] **Step 5: Commit** — `git add executor/etcmerge.go executor/etcmerge_test.go && git commit -m "executor: etc baseline merge function (#100)"`

### Task 2: configureService baseline lookup + generate.lua packages

**Files:**
- Modify: `executor/ops.go` (`configureService`, ~1560-1588; `settingsKey` at 427)
- Modify: `executor/lua/generate.lua:410-411` (the `configure_service` act)
- Test: `executor/etcmerge_test.go` (append integration tests)
- Test: `executor/lua/test-generate.lua` (add pin near line 70)

**Interfaces:**
- Consumes: `mergeEtcFile`/`etcSetting` from Task 1; `e.resolved map[string]string` and `e.meta.Packages map[string]pkgPin` (populated by install_packages, rank 8 < 16); `e.s.store()`; `filesExec` harness (files_test.go:9).
- Produces: `configure_service` action gains `packages = s.packages` (lua list of distro pkg names); `func (e *executor) etcBaseline(file string, names []string) string` in ops.go.

- [ ] **Step 1: Write failing integration tests** appended to `etcmerge_test.go`, using the `filesExec`-style harness (build `&executor{s: &system{chroot: root, Distro: "arch"}, meta: &metadata{Distro: "arch", Packages: map[string]pkgPin{"openssh": {Version: "9.9p1-1"}}}}`):
  - `TestConfigureServiceMergesBaseline`: seed `root/kod/store/openssh/9.9p1-1/etc/ssh/sshd_config` with the openssh-shaped baseline from Task 1's test; act = `{"name":"ssh","settings_file":"/etc/ssh/sshd_config","settings":{"permit_root_login":false,"port":22},"packages":["openssh"]}`; call `e.configureService(act)`. Assert live `root/etc/ssh/sshd_config` contains `Subsystem sftp internal-sftp`, `PermitRootLogin no`, `Port 22`, and lacks the active `Port 2244`.
  - `TestConfigureServiceNoBaselineFallback`: same act but no store entry → live file byte-equals today's render (`PermitRootLogin no\nPort 22\n` order by sorted keys; assert exact bytes).
  - `TestConfigureServiceBaselineOutsideEtc`: `settings_file="/home/u/.zshrc"`, a store entry containing `etc/home/u/.zshrc` must NOT be consulted → whole-file render.
- [ ] **Step 2: Run, verify FAIL** — `go test ./... -run TestConfigureService` (merge tests fail: current writer clobbers).
- [ ] **Step 3: Implement** in ops.go:
  - `etcBaseline(file, names)`: return `""` unless `strings.HasPrefix(file, "/etc/")`; `rel := strings.TrimPrefix(file, "/etc/")`; for each name in sorted `names`, version from `e.resolved[name]`, falling back to `e.meta.Packages[name].Version`; read `filepath.Join(e.s.store(), name, ver, "etc", rel)`; return first successful read; any miss → continue. Never returns an error.
  - In `configureService`: build `[]etcSetting` (Key = `settingsKey(k)`, Line = existing rendered `key value`) in the existing sorted-key order; `base := e.etcBaseline(file, strList(act, "packages"))`; if `base != ""` write `mergeEtcFile(base, settings)` via the same `e.writeFileTo(file, ..., 0o644)`, else the existing render path unchanged.
- [ ] **Step 4: Implement lua emitter** — `generate.lua:410-411`: add `packages = s.packages` to the act table.
- [ ] **Step 5: Add lua IR pin** in `test-generate.lua` next to the existing sshd asserts (~:70): after running, `assert(pos(out, '"packages": "openssh"') or pos(out, '"packages":"openssh"'), "configure_service carries the owning package for baseline lookup")` — adjust to the actual json encoding emitted (print the action if unsure); suitetest must then pass.
- [ ] **Step 6: Run Go tests + suitetest, verify PASS** — `go test ./... && (cd lua && KODOS_INPROCESS=1 ../kodos-exec suitetest)`.
- [ ] **Step 7: Commit** — `git add executor/ops.go executor/lua/generate.lua executor/etcmerge_test.go executor/lua/test-generate.lua && git commit -m "executor: configure_service merges settings onto the package baseline (#100)"`

### Task 3: seedEtc distro-aware conflict extension

**Files:**
- Modify: `executor/store.go:420` (the hardcoded `fmt.Sprintf("%s.apknew-%d", ...)`)
- Test: `executor/store_test.go` (append)

**Interfaces:**
- Consumes: `system.Distro` (store.go:27); existing `seedEtc` contract.
- Produces: arch seed-time conflict files named `<base>.pacnew-N`; apk unchanged. Reuses the same switch wording as `installEtc` (store.go:630-632).

- [ ] **Step 1: Write failing test** `TestSeedEtcArchConflictPacnew` in `store_test.go`, mirroring the existing seedEtc fixture pattern (store_test.go:16) but constructing a true seed-time conflict: previous gen's `etc_default/foo` baseline `old`, previous gen's `etc_store/foo` edit `edited`, new store default `new`; `Distro: "arch"`; run seedEtc. Assert `etc_default/foo.pacnew-1` exists with content `new` and NO `foo.apknew-1` exists anywhere.
- [ ] **Step 2: Run, verify FAIL** — `go test ./... -run TestSeedEtcArchConflict`; expects missing `.pacnew-1`.
- [ ] **Step 3: Implement** — at store.go:420 swap the hardcoded format for the same extension choice `installEtc` uses (`ext := ".apknew"; if s.Distro == "arch" { ext = ".pacnew" }`), keep everything else identical.
- [ ] **Step 4: Run full Go suite, verify PASS** — `go vet ./... && go test -count=1 ./...` (existing `.apknew` pins in selftest/`TestEtcConflictNames` must stay green).
- [ ] **Step 5: Commit** — `git add executor/store.go executor/store_test.go && git commit -m "executor: seedEtc conflict files use .pacnew naming on arch (#100)"`

### Task 4: gate + push + PR

**Files:** none (verification + delivery only).

- [ ] **Step 1: Full gate** — `cd executor && go vet ./... && go test -count=1 ./...` ok; `go build -o kodos-exec . && ./kodos-exec selftest | tail -1` PASS; `cd lua && KODOS_INPROCESS=1 ../kodos-exec suitetest` green (test-equivalence pre-existing failure on user's dirty WIP only); `unshare -r ./kodos-exec selftest-hook-ns | tail -1` PASS.
- [ ] **Step 2: Scope audit** — `git status --short`: staged history touches only `executor/etcmerge*.go`, `executor/ops.go`, `executor/store*.go`, `executor/lua/generate.lua`, `executor/lua/test-generate.lua`, docs; user WIP still dirty-uncommitted.
- [ ] **Step 3: Push + PR** — `git push -u origin feat/etc-defaults`; `gh pr create --repo abuss/kodos --base main --title "Settings writers merge onto package etc defaults (#100)"` with body: one-paragraph problem (whole-file writers quarantine package baselines; sshd Subsystem sftp victim), the three changes (baseline merge in configure_service, packages in the action, seedEtc .pacnew naming), acceptance note for odin (merged sshd_config has Subsystem + overrides; sftp works without -O; re-apply idempotent). Then VERIFY with `gh pr list --repo abuss/kodos --head feat/etc-defaults --state all` and report the real URL. Do NOT merge (user merges).
