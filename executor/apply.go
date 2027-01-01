package main

// kodos apply: the machine manages ITSELF. The compiled pipeline of
// generate --inplace + lockfile (vm/run.sh's install flow minus partitioning):
// resolve config -> actions stream -> fetch ALL repo indexes live -> lock
// closure -> write actions+lock under <root>/kod/actions -> exec against root.
// Every fetch completes before any write/exec happens (Review Focus 1);
// config errors name the exact path tried (Review Focus 2).

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// resolveConfig maps the CLI arg to (absolute entry file, its dir).
// DIR -> DIR/config.lua; a .lua file -> itself; "" -> /etc/kodos/config.lua.
// Error text always names the exact path that was tried.
func resolveConfig(arg string) (string, string, error) {
	if arg == "" {
		arg = "/etc/kodos/config.lua" // installed-machine default
	}
	fi, err := os.Stat(arg)
	if err != nil {
		return "", "", fmt.Errorf("config not found: %s", arg)
	}
	entry := arg
	if fi.IsDir() {
		entry = filepath.Join(arg, "config.lua")
		if _, err := os.Stat(entry); err != nil {
			return "", "", fmt.Errorf("config not found: %s", entry)
		}
	} else if !strings.HasSuffix(entry, ".lua") {
		return "", "", fmt.Errorf("config file must be *.lua: %s", entry)
	}
	// absolute: runLuaScript chdirs to the embedded lua dir, so the entry
	// path handed to generate.lua/lockfile.lua must not be relative
	abs, err := filepath.Abs(entry)
	if err != nil {
		return "", "", err
	}
	return abs, filepath.Dir(abs), nil
}

// localRepoRef is one file:// repos entry from the configure_repos action.
type localRepoRef struct{ name, url, src string }

// chooseIndexFetch decides which index fetcher apply runs from the
// configure_repos repo type. All fetchers also serve local repos where
// supported: apk via APKINDEX paths, arch via ALPM DBs under
// <url>/<name>/os/<arch>/ (see build/mkarchrepo.sh — self-hosted kodos).
// deb indexes are remote-only in PR 1 (streamIndexes rejects its local
// repos loudly). Anything else is rejected before any fetch happens.
func chooseIndexFetch(repoType string, localRepos []localRepoRef) (string, error) {
	switch repoType {
	case "apk":
		return "apk", nil
	case "arch":
		return "arch", nil
	case "deb":
		return "deb", nil
	default:
		return "", fmt.Errorf("apply: unsupported repo type %q", repoType)
	}
}

// repoStream is everything the index fetchers need from the
// configure_repos action (apply step 2; shell.go reuses it for its own
// repo access). suite/components are deb-only; branches are apk/arch-only.
type repoStream struct {
	mirror               string
	branches, components []string
	repoType, suite      string
	localRepos           []localRepoRef
}

// reposFromStream pulls the fetch inputs out of the configure_repos action.
func reposFromStream(af actionsFile) (repoStream, error) {
	var rs repoStream
	for _, act := range af.Actions {
		if field(act, "op") != "configure_repos" {
			continue
		}
		rs.mirror = field(act, "mirror")
		rs.branches = strList(act, "branches")
		rs.components = strList(act, "components")
		rs.repoType = field(act, "type")
		rs.suite = field(act, "suite")
		if rlist, _ := act["repos"].([]any); rlist != nil {
			for _, r := range rlist {
				m, _ := r.(map[string]any)
				lr := localRepoRef{name: field(m, "name"), url: field(m, "url")}
				lr.src, _ = m["src"].(string)
				rs.localRepos = append(rs.localRepos, lr)
			}
		}
		break
	}
	// deb indexes come from <mirror>/dists/<suite>/<component>/... — no
	// branch list; every other type needs one.
	if rs.mirror == "" || (rs.repoType != "deb" && len(rs.branches) == 0) {
		return repoStream{}, fmt.Errorf("no configure_repos op (or no mirror/branches) in the generated stream")
	}
	return rs, nil
}

// streamIndexes fetches every index snapshot for a generated stream into
// tmp (apply step 3; shell reuses it for floating -p resolves). A failed
// fetch returns before any other side effect ran.
func streamIndexes(rs repoStream, tmp string) ([]string, error) {
	kind, err := chooseIndexFetch(rs.repoType, rs.localRepos)
	if err != nil {
		return nil, err
	}
	var indexes []string
	switch kind {
	case "arch":
		indexes, err = fetchArchIndexes(rs.mirror, rs.branches, "x86_64", tmp)
		// local arch repos: same ALPM layout, branch dir = entry name;
		// appended last so "first index wins" keeps the mirror authoritative.
		for _, lr := range rs.localRepos {
			if err != nil {
				break
			}
			base := lr.url
			if lr.src != "" {
				base = "file://" + lr.src
			}
			var extra []string
			extra, err = fetchArchIndexes(base, []string{lr.name}, "x86_64", tmp)
			indexes = append(indexes, extra...)
		}
	case "deb":
		// PR 1: remote mirrors only; local file:// deb repos are a loud
		// fatal, not a silent skip
		if len(rs.localRepos) > 0 {
			return nil, fmt.Errorf("deb: local file:// repos are not supported yet")
		}
		indexes, err = fetchDebIndexes(rs.mirror, rs.suite, rs.components, tmp)
	default:
		indexes, err = fetchIndexes(rs.mirror, rs.branches, rs.localRepos, tmp)
	}
	if err != nil {
		return nil, err
	}
	return indexes, nil
}

// fetchIndexes fetches every repo index into tmp and returns the paths in
// lockfile.lua's order (https branches first, local repos last — first
// index wins = repo priority). It fails naming the exact URL/path, and
// writes nothing outside tmp: apply calls it before any other side effect.
func fetchIndexes(mirror string, branches []string, localRepos []localRepoRef, tmp string) ([]string, error) {
	var out []string
	client := &http.Client{Timeout: 2 * time.Minute}
	for _, br := range branches {
		url := fmt.Sprintf("%s/%s/x86_64/APKINDEX.tar.gz", mirror, br)
		resp, err := getRetry(client, url)
		if err != nil {
			return nil, fmt.Errorf("fetch index %s: %w", url, err)
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return nil, fmt.Errorf("fetch index %s: HTTP %d", url, resp.StatusCode)
		}
		blob, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("fetch index %s: %w", url, err)
		}
		dst := filepath.Join(tmp, br+".apkindex")
		if err := extractAPKINDEX(blob, dst); err != nil {
			return nil, fmt.Errorf("fetch index %s: %w", url, err)
		}
		out = append(out, dst)
	}
	for _, lr := range localRepos {
		// src (host-abs, from generator provenance) when declared; else the
		// raw file:// url path (Task 7-style host-absolute test repos).
		base := lr.src
		if base == "" {
			base = strings.TrimPrefix(lr.url, "file://")
		}
		idx := filepath.Join(base, "x86_64", "APKINDEX.tar.gz")
		if _, err := os.Stat(idx); err != nil {
			return nil, fmt.Errorf("local repo %s index: %s: %w", lr.name, idx, err)
		}
		out = append(out, idx) // lockfile.lua consumes .tar.gz paths directly
	}
	return out, nil
}

// extractAPKINDEX pulls the APKINDEX member out of an APKINDEX.tar.gz blob.
func extractAPKINDEX(blob []byte, dst string) error {
	gz, err := gzip.NewReader(bytes.NewReader(blob))
	if err != nil {
		return fmt.Errorf("not a gzip: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return fmt.Errorf("no APKINDEX member in tar.gz")
		}
		if err != nil {
			return err
		}
		if hdr.Name == "APKINDEX" && hdr.Typeflag == tar.TypeReg {
			data, err := io.ReadAll(tr)
			if err != nil {
				return err
			}
			return os.WriteFile(dst, data, 0o600)
		}
	}
}

// nextGeneration = max numeric generation dir + 1; never reuses numbers.
// Missing/empty gens dir -> 0; non-contiguous ok; the current alias is
// skipped (a symlink: ReadDir Lstats, so its IsDir() is false).
func nextGeneration(genDir string) (int, error) {
	ents, err := os.ReadDir(genDir)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	max := 0
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		if n, err := strconv.Atoi(e.Name()); err == nil && n+1 > max {
			max = n + 1
		}
	}
	return max, nil
}

// splitPositional lifts the first positional arg (DIR|FILE.lua for apply, N
// for rollback) out of args: Go's flag parser stops at the first non-flag,
// but the documented form puts flags AFTER that arg. It is value-aware — a
// declared non-boolean flag consumes its value, so "rollback -root DIR" (no
// N) is not misread as N="DIR".
func splitPositional(fs *flag.FlagSet, args []string) (string, []string) {
	pos := ""
	rest := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			rest = append(rest, a)
			f := fs.Lookup(strings.TrimLeft(a, "-"))
			if f != nil && !strings.Contains(a, "=") && !isBoolValue(f.Value) && i+1 < len(args) {
				i++
				rest = append(rest, args[i])
			}
			continue
		}
		if pos == "" {
			pos = a
			continue
		}
		rest = append(rest, a)
	}
	return pos, rest
}

func isBoolValue(v flag.Value) bool {
	bv, ok := v.(interface{ IsBoolFlag() bool })
	return ok && bv.IsBoolFlag()
}

// parseApplyArgs splits the apply CLI (the DIR|FILE arg is lifted by
// splitPositional). Anything left over is a stray positional (or a flag that
// landed after it): fail closed instead of silently dropping it — that
// hazard meant a mutating apply against /.
// layers: extra positional args are config LAYER files (system.lua-style
// split configs and runtime payload overrides: last layer wins), passed
// straight to generate.lua and lockfile.lua, which already take them.
func parseApplyArgs(args []string) (arg string, dryRun bool, root, apkBin string, layers []string, err error) {
	fs := flag.NewFlagSet("apply", flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprintln(fs.Output(), "usage: kodos apply [DIR|FILE.lua] [layer.lua ...] [--dry-run]") }
	fs.BoolVar(&dryRun, "dry-run", false, "run generate+lock, print the plan, change nothing")
	fs.StringVar(&root, "root", "/", "target root filesystem (test passthrough, mirrors exec)")
	fs.StringVar(&apkBin, "apk", "apk", "apk binary for closure resolution (test passthrough)")
	arg, flagArgs := splitPositional(fs, args)
	if err := fs.Parse(flagArgs); err != nil {
		return "", false, "", "", nil, err
	}
	if arg != "" {
		layers = fs.Args() // any further positionals are config layers
		for _, l := range layers {
			if strings.HasPrefix(l, "-") {
				// fail closed: a flag dragged in behind a layer was once
				// silently dropped, turning a planned apply into a
				// mutating one against the default root.
				return "", false, "", "", nil, fmt.Errorf("apply: unexpected argument: %s (flags go before the positional config/layers)", l)
			}
		}
	}
	return arg, dryRun, root, apkBin, layers, nil
}

func cmdApply(args []string) error {
	arg, dryRun, root, apkBin, layers, err := parseApplyArgs(args)
	if err != nil {
		return err
	}
	return apply(applyOpts{config: arg, dryRun: dryRun, root: root, apkBin: apkBin, layers: layers, inplace: true})
}

// applyOpts bundles the pipeline knobs; only apply's own path uses the
// zero-value defaults (inplace, no install extras).
type applyOpts struct {
	config  string   // DIR|FILE.lua entry point ("" = /etc/kodos/config.lua)
	dryRun  bool
	root    string
	apkBin  string
	layers  []string // extra config layers, last wins (media overrides)
	device  string   // install --device retarget ("" = none)
	inplace bool     // strip storage ops (installed machine)
	wipe    bool     // install --force-wipe: partition_disk wipe=true
}

// apply runs the full pipeline. inplace: an installed machine re-runs the
// stream without storage ops (generate.lua --inplace); install passes
// false to get the full partition/format stream, exactly like the old
// run-install.sh calling generate.lua plain. device ("" = no override) is
// the install --device rewrite: every "/dev/<cfgdev>" path in the actions
// stream (device, partitions, embedded fstab content) is retargeted to it
// — the typed equivalent of run-install.sh's sed, word-safe (#10).
func apply(o applyOpts) error {
	configArg, dryRun, root, apkBin, device := o.config, o.dryRun, o.root, o.apkBin, o.device
	entry, confDir, err := resolveConfig(configArg)
	if err != nil {
		return err
	}
	for i, l := range o.layers { // runLuaScript chdirs: layers must be absolute too
		if o.layers[i], err = filepath.Abs(l); err != nil {
			return err
		}
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	// KODOS_APK for lockfile.lua's closure solver: resolve to an absolute
	// path (runLuaScript chdirs; io.open there is relative to the lua dir).
	apkAbs := ""
	if abs, err := filepath.Abs(apkBin); err == nil && lexists(abs) {
		apkAbs = abs
	} else if p, err := exec.LookPath(apkBin); err == nil && filepath.IsAbs(p) {
		apkAbs = p
	}

	// 1. actions stream (config dir on the Lua module path via searchDir)
	genArgs := []string{entry}
	if o.inplace {
		genArgs = append(genArgs, "--inplace")
	}
	genArgs = append(genArgs, o.layers...)
	actionsOut, err := runLuaScript("generate.lua", genArgs, confDir)
	if err != nil {
		return fmt.Errorf("generate: %w", err)
	}
	var af actionsFile
	if err := json.Unmarshal([]byte(actionsOut), &af); err != nil {
		return fmt.Errorf("parse generate output: %w", err)
	}

	// install --device (#10): retarget the stream's storage ops before
	// anything (indexes, staging, exec) sees them. Word-safe replacement
	// keeps /dev/sdab-style names intact.
	if device != "" {
		from := ""
		for _, act := range af.Actions {
			if field(act, "op") == "partition_disk" {
				from = field(act, "device")
				break
			}
		}
		if from == "" {
			return fmt.Errorf("install: --device %s given but the config stream has no partition_disk op to retarget", device)
		}
		actionsOut, err = rewriteDevices(actionsOut, from, device)
		if err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(actionsOut), &af); err != nil {
			return fmt.Errorf("parse rewritten actions: %w", err)
		}
	}

	// install --force-wipe (#10): tag the partition_disk op so the executor
	// clears the table + signatures first. Generated streams never carry
	// the field, so a day-2 apply can never wipe a table (same guard the
	// media script's sed hack relied on — here it is typed).
	if o.wipe {
		hit := false
		for _, act := range af.Actions {
			if field(act, "op") == "partition_disk" {
				act["wipe"] = true
				hit = true
			}
		}
		if !hit {
			return fmt.Errorf("install: --force-wipe but the config stream has no partition_disk op")
		}
		b, err := json.Marshal(af)
		if err != nil {
			return fmt.Errorf("install --force-wipe: %w", err)
		}
		actionsOut = string(b)
	}

	// 2. the configure_repos action carries mirror/branches/repos (#6 always present; emitted after the mounts)
	rs, err := reposFromStream(af)
	if err != nil {
		return err
	}

	// 3. ALL index fetching happens here, before any other side effect
	// (Review Focus 1): a failed fetch = error + temp cleanup, nothing else ran.
	tmp, err := os.MkdirTemp("", "kodos-apply-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	// #103: a lock file at <root>/kod/lock.json is the per-host opt-in to
	// strict roll-forward: no index fetch, no solver — the lock IS the
	// closure. Absent lock = today's live-resolve behavior, unchanged.
	lf, err := tryLoadLock(rootAbs)
	if err != nil {
		return err // malformed lock: fail closed before any side effect
	}
	var indexes []string
	if lf == nil {
		indexes, err = streamIndexes(rs, tmp)
		if err != nil {
			return err
		}
	}

	// 4. generation number: max existing + 1, never reused
	gen, err := nextGeneration(filepath.Join(rootAbs, "kod", "generation"))
	if err != nil {
		return err
	}

	// 5. lock the closure against exactly these index snapshots — or
	// reproduce the recorded one (--consume; drift fails closed in lua)
	var lockArgs []string
	if lf == nil {
		lockArgs = append([]string{strconv.Itoa(gen)}, indexes...)
	} else {
		lockArgs = []string{strconv.Itoa(gen), "--consume", lockPathFor(rootAbs)}
	}
	lockArgs = append(lockArgs, "--", entry)
	lockArgs = append(lockArgs, o.layers...)
	if lf == nil && apkAbs != "" {
		os.Setenv("KODOS_APK", apkAbs)
		defer os.Unsetenv("KODOS_APK")
	}
	lockOut, err := runLuaScript("lockfile.lua", lockArgs, confDir)
	if err != nil {
		return fmt.Errorf("lock: %w", err)
	}

	if dryRun {
		printPlan(actionsOut, lockOut, gen, rootAbs)
		return nil
	}

	// 6. stage actions+lock under the target root (brief said 0600 dir; a
	// dir needs its x bit, so 0700 dir + 0600 files — deliberate deviation)
	actionsDir := filepath.Join(rootAbs, "kod", "actions")
	if err := os.MkdirAll(actionsDir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(actionsDir, 0o700); err != nil { // pre-existing wider dir gets tightened
		return err
	}
	staged := []struct{ label, path, content string }{
		{"stage actions", filepath.Join(actionsDir, fmt.Sprintf("actions-%d.json", gen)), actionsOut},
		{"stage generation", filepath.Join(actionsDir, fmt.Sprintf("generation-%d.json", gen)), lockOut},
	}
	for _, s := range staged {
		if err := os.WriteFile(s.path, []byte(s.content), 0o600); err != nil {
			return fmt.Errorf("%s: %w", s.label, err)
		}
		if err := os.Chmod(s.path, 0o600); err != nil { // re-runs keep old modes otherwise
			return fmt.Errorf("%s: %w", s.label, err)
		}
	}
	fmt.Printf("apply: generation %d staged in %s (actions-%d.json, generation-%d.json, 0600)\n",
		gen, actionsDir, gen, gen)

	// 7. execute in place
	execArgs := []string{"-actions", staged[0].path, "-metadata", staged[1].path,
		"-root", rootAbs, "-apk", apkBin}
	if secrets := filepath.Join(confDir, "secrets.json"); lexists(secrets) {
		execArgs = append(execArgs, "-secrets", secrets)
	}
	if err := cmdExec(execArgs); err != nil {
		return fmt.Errorf("exec: %w", err)
	}
	return nil
}

// printPlan summarizes generate+lock output for --dry-run: zero filesystem
// mutation beyond the temp dir (which apply's defer already removed).
func printPlan(actionsOut, lockOut string, gen int, root string) {
	var af actionsFile
	var lock metadata
	if err := json.Unmarshal([]byte(actionsOut), &af); err != nil {
		fmt.Printf("DRY-RUN: actions unparsable: %v\n", err)
		return
	}
	if err := json.Unmarshal([]byte(lockOut), &lock); err != nil {
		fmt.Printf("DRY-RUN: lock unparsable: %v\n", err)
		return
	}
	fmt.Printf("DRY-RUN plan: next generation %d, %d actions, %d packages locked\n",
		gen, len(af.Actions), len(lock.Packages))
	ops := make([]string, len(af.Actions))
	for i, a := range af.Actions {
		ops[i] = field(a, "op")
		if ops[i] == "partition_disk" && a["wipe"] == true {
			ops[i] = "partition_disk(wipe)" // install --force-wipe is visible in the plan
		}
		if ops[i] == "configure_repos" {
			branchLabel := strings.Join(strList(a, "branches"), " ")
			if field(a, "type") == "deb" {
				branchLabel = field(a, "suite")
			}
			fmt.Printf("  repos: %s %s (%s)\n", field(a, "type"), field(a, "mirror"), branchLabel)
		}
	}
	show := ops
	if len(show) > 6 {
		show = append(append(append([]string{}, ops[:3]...), "..."), ops[len(ops)-3:]...)
	}
	fmt.Printf("  stream: %s\n", strings.Join(show, " -> "))

	// added/removed vs the current generation's manifest, if readable
	var curNames map[string]bool
	if target, err := os.Readlink(filepath.Join(root, "kod", "generation", "current")); err == nil {
		if _, convErr := strconv.Atoi(filepath.Base(target)); convErr == nil { // strict: "2abc" is not gen 2
			var cur metadata
			p := filepath.Join(root, "kod", "generation", filepath.Base(target), "generation.json")
			if err := json.Unmarshal(mustRead(p), &cur); err == nil {
				curNames = map[string]bool{}
				for name := range cur.Packages {
					curNames[name] = true
				}
			}
		}
	}
	if curNames == nil {
		fmt.Printf("  packages: %d (no readable current generation to diff against)\n", len(lock.Packages))
		return
	}
	var added, removed []string
	for name := range lock.Packages {
		if !curNames[name] {
			added = append(added, name)
		}
	}
	for name := range curNames {
		if _, ok := lock.Packages[name]; !ok {
			removed = append(removed, name)
		}
	}
	fmt.Printf("  vs current gen: +%d/-%d packages\n", len(added), len(removed))
	for _, list := range [][]string{added, removed} {
		if len(list) > 0 && len(list) <= 12 {
			fmt.Printf("    %s\n", strings.Join(list, " "))
		}
	}
}

func mustRead(p string) []byte {
	b, _ := os.ReadFile(p)
	return b
}
