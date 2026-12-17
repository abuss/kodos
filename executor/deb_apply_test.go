package main

// TestDebApplyBootstrap: the PR-1 acceptance proof — a deb generation
// applies end to end against an httptest mirror into an EMPTY temp root
// (bootstrap shape): generate.lua proves the deb stream shape, lockfile.lua
// locks the synthetic closure, and cmdExec runs the deb actions against the
// mirror. Kept in its own file (plan Task 7 allowed the split from
// debidx_test.go's unit scope).
//
// The stream omits the device-level ops (partition/format/mount,
// install_bootloader) and configure_locale: the former need real block
// devices, the latter's locale-gen activation hook needs an executable
// target shell a synthetic closure cannot ship. Those paths are pinned by
// their unit tests (files_test.go gates, TestFetchUnpackDeb, apply-level
// suites); everything PR 1 wires for deb — index shape, resolver closure,
// sha-gated fetch/unpack, sources.list, generation create+activate — runs
// here.

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDebApplyBootstrap(t *testing.T) {
	// Fixtures: ktest-base carries etc/hello plus the checkGenRunnable pair
	// (bin/sh, sbin/init — Lstat only, contents irrelevant); ktest-dep
	// carries a marker. Both at pool paths under the mirror.
	base := makeDebFixture(t, "gz",
		debFile{"bin/sh", "sh-stub\n"}, debFile{"sbin/init", "init-stub\n"})
	dep := makeDebFixture(t, "gz", debFile{"etc/dep-marker", "dep-0.5\n"})
	baseSum, depSum := sha256.Sum256(base), sha256.Sum256(dep)

	basePath := "pool/main/k/ktest-base/ktest-base_1.0_amd64.deb"
	depPath := "pool/main/k/ktest-dep/ktest-dep_0.5_amd64.deb"
	pkgs := fmt.Sprintf(`Package: ktest-base
Version: 1.0
Filename: %s
SHA256: %s
Depends: ktest-dep (>= 0.5)

Package: ktest-dep
Version: 0.5
Filename: %s
SHA256: %s
`, basePath, hex.EncodeToString(baseSum[:]), depPath, hex.EncodeToString(depSum[:]))

	// Mini mirror: gzipped Packages at the canonical index path (the test
	// hands lockfile.lua the plain file, test-deb.lua convention) and the
	// .deb fixtures at their pool paths.
	mux := http.NewServeMux()
	mux.HandleFunc("/debian/dists/trixie/main/binary-amd64/Packages.gz", func(w http.ResponseWriter, r *http.Request) {
		gz := gzip.NewWriter(w)
		gz.Write([]byte(pkgs))
		gz.Close()
	})
	mux.HandleFunc("/debian/"+basePath, func(w http.ResponseWriter, r *http.Request) { w.Write(base) })
	mux.HandleFunc("/debian/"+depPath, func(w http.ResponseWriter, r *http.Request) { w.Write(dep) })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	mirror := srv.URL + "/debian"

	// Minimal deb config + synthetic index in a temp dir.
	confDir := t.TempDir()
	cfgPath := filepath.Join(confDir, "system.lua")
	os.WriteFile(cfgPath, []byte(`return {
    repos = { base = { type = "deb", mirror = "`+mirror+`", suite = "trixie" } },
    boot = { bootloader = { type = "grub", efi = true, timeout = 5 } },
    system = { host_name = "debtest", locale = { default = "C.UTF-8" } },
    generations = { storage = "store", root = "/kod" },
    storage = { devices = { disk0 = { device = "/dev/nbd0", type = "gpt", efi = true,
        partitions = {
            { name = "boot", size = "512MB", type = "esp", filesystem = "vfat",
              mountpoint = "/boot", check = false },
            { name = "root", size = "100%", type = "linux", filesystem = "ext4",
              mountpoint = "/" } } } } },
    packages = { { repo = "base", name = "ktest-base" } },
}
`), 0o644)
	idxPath := filepath.Join(confDir, "Packages")
	os.WriteFile(idxPath, []byte(pkgs), 0o644)

	// generate.lua: the deb stream shape — suite/components ride
	// configure_repos (Task 2), default components applied.
	genOut, err := runLuaScript("generate.lua", []string{cfgPath}, confDir)
	if err != nil {
		t.Fatalf("generate.lua: %v", err)
	}
	var gen actionsFile
	if err := json.Unmarshal([]byte(genOut), &gen); err != nil {
		t.Fatalf("generate.lua output not actions JSON: %v\n%s", err, genOut)
	}
	if gen.Distro != "deb" {
		t.Fatalf("distro = %q, want deb", gen.Distro)
	}
	var sawRepos, sawInstall, sawCreate, sawActivate bool
	for _, a := range gen.Actions {
		switch a["op"] {
		case "configure_repos":
			sawRepos = true
			if a["type"] != "deb" || a["suite"] != "trixie" {
				t.Errorf("configure_repos deb fields = %v/%v, want deb/trixie", a["type"], a["suite"])
			}
			if comp, _ := a["components"].([]any); len(comp) == 0 {
				t.Error("configure_repos: no components (backend.default_components must apply)")
			}
		case "install_packages":
			sawInstall = true
		case "create_generation":
			sawCreate = true
		case "activate_generation":
			sawActivate = true
		}
	}
	if !sawRepos || !sawInstall || !sawCreate || !sawActivate {
		t.Fatalf("stream missing ops: repos=%v install=%v create=%v activate=%v",
			sawRepos, sawInstall, sawCreate, sawActivate)
	}

	// lockfile.lua (-noboot keeps the closure to the config's own packages):
	// the generation JSON is cmdExec's metadata.
	lockOut, err := runLuaScript("lockfile.lua",
		[]string{"0", "-noboot", idxPath, "--", cfgPath}, confDir)
	if err != nil {
		t.Fatalf("lockfile.lua: %v", err)
	}

	// cmdExec: deb actions (TestCmdExecLockGate pattern) + that metadata +
	// an EMPTY temp root (bootstrap shape).
	root := t.TempDir()
	actionsPath := filepath.Join(root, "actions.json")
	os.WriteFile(actionsPath, []byte(`{"schema_version":1,"distro":"deb","actions":[
		{"op":"configure_repos","type":"deb","mirror":"`+mirror+`","suite":"trixie","components":["main","contrib"]},
		{"op":"install_packages","names":["ktest-base"]},
		{"op":"create_generation","packages":["ktest-base"],"root":"/kod","generations_keep":5},
		{"op":"activate_generation"}
	]}`), 0o644)
	metadataPath := filepath.Join(root, "generation.json")
	os.WriteFile(metadataPath, []byte(lockOut), 0o644)

	old := os.Stdout
	rp, wp, perr := os.Pipe()
	if perr != nil {
		t.Fatal(perr)
	}
	os.Stdout = wp
	execErr := cmdExec([]string{"-actions", actionsPath, "-metadata", metadataPath, "-root", root})
	wp.Close()
	os.Stdout = old
	out, _ := io.ReadAll(rp)
	if execErr != nil {
		t.Fatalf("cmdExec: %v\n--- stdout ---\n%s", execErr, out)
	}
	if !strings.Contains(string(out), "1 requested -> 2 pinned") {
		t.Errorf("resolved-count line must name the closure size (2):\n%s", out)
	}

	// etc/hello extracted: store dst and the generation dst (seedEtc).
	for _, p := range []string{
		filepath.Join(root, "kod/store/ktest-base/1.0/etc/hello"),
		filepath.Join(root, "kod/generation/0/etc/hello"),
	} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("missing %s: %v", p, err)
		}
	}
	// sources.list carries the deb line.
	want := "deb " + mirror + " trixie main contrib\n"
	if got, err := os.ReadFile(filepath.Join(root, "etc/apt/sources.list")); err != nil || string(got) != want {
		t.Errorf("sources.list = %q (err %v), want %q", got, err, want)
	}
	// Activation flipped current (chroot-absolute target).
	if tgt, err := os.Readlink(filepath.Join(root, "kod/generation/current")); err != nil || tgt != "/kod/generation/0" {
		t.Errorf("current link = %q (err %v), want /kod/generation/0", tgt, err)
	}
}
