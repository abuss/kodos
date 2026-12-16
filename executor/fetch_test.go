package main

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestFetchMissingConcurrent (#34): fetchMissing must overlap mirror
// round-trips (bounded: <= fetchParallel in flight), and every package must
// still land complete in the store. Fails against the old serial loop
// (max concurrent = 1).
func TestFetchMissingConcurrent(t *testing.T) {
	pkg := fixturePkgTzst(t)
	sum := sha256.Sum256(pkg)

	var mu sync.Mutex
	cur, maxConc := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		cur++
		if cur > maxConc {
			maxConc = cur
		}
		mu.Unlock()
		time.Sleep(100 * time.Millisecond) // make overlap observable
		mu.Lock()
		cur--
		mu.Unlock()
		w.Write(pkg)
	}))
	defer srv.Close()
	oldBase := archArchiveBase
	archArchiveBase = srv.URL
	t.Cleanup(func() { archArchiveBase = oldBase })

	pins := map[string]pkgPin{}
	resolved := map[string]string{}
	for i := 1; i <= 8; i++ {
		name := fmt.Sprintf("pkg%02d", i)
		pins[name] = pkgPin{Version: "1.0-1", Checksum: hex.EncodeToString(sum[:]), Repo: "core", Arch: "x86_64"}
		resolved[name] = "1.0-1"
	}
	root := t.TempDir()
	e := &executor{s: &system{chroot: root}, arch: "x86_64",
		meta: &metadata{Distro: "arch", Generation: 0, Packages: pins}}
	e.mirror = srv.URL
	e.branches = []string{"core"}

	if err := e.fetchMissing(resolved); err != nil {
		t.Fatal(err)
	}
	if maxConc < 2 {
		t.Errorf("fetches stayed serial: max concurrent = %d", maxConc)
	}
	if maxConc > fetchParallel {
		t.Errorf("unbounded fan-out: max concurrent = %d > fetchParallel = %d", maxConc, fetchParallel)
	}
	for i := 1; i <= 8; i++ {
		name := fmt.Sprintf("pkg%02d", i)
		if _, err := os.Stat(filepath.Join(root, "kod", "store", name, "1.0-1", "usr", "bin", "hello")); err != nil {
			t.Errorf("store entry for %s missing: %v", name, err)
		}
	}
}

// TestFetchMissingErrorIntact (#34): a hard fetch error must name the
// package, leave NO store dir for the failed package, and leave every
// store dir that does exist complete (the partial store stays valid).
func TestFetchMissingErrorIntact(t *testing.T) {
	pkg := fixturePkgTzst(t)
	sum := sha256.Sum256(pkg)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "flaky") {
			http.Error(w, "boom", 500)
			return
		}
		w.Write(pkg)
	}))
	defer srv.Close()
	oldBase := archArchiveBase
	archArchiveBase = srv.URL
	t.Cleanup(func() { archArchiveBase = oldBase })

	pins := map[string]pkgPin{}
	resolved := map[string]string{}
	names := []string{"pkgflaky"}
	for i := 1; i <= 8; i++ {
		names = append(names, fmt.Sprintf("pkg%02d", i))
	}
	for _, name := range names {
		pins[name] = pkgPin{Version: "1.0-1", Checksum: hex.EncodeToString(sum[:]), Repo: "core", Arch: "x86_64"}
		resolved[name] = "1.0-1"
	}
	root := t.TempDir()
	e := &executor{s: &system{chroot: root}, arch: "x86_64",
		meta: &metadata{Distro: "arch", Generation: 0, Packages: pins}}
	e.mirror = srv.URL
	e.branches = []string{"core"}

	if err := e.fetchMissing(resolved); err == nil || !strings.Contains(err.Error(), "pkgflaky") {
		t.Fatalf("flaky fetch must error naming the package, got: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "kod", "store", "pkgflaky")); !os.IsNotExist(err) {
		t.Errorf("failed package left a store dir behind: %v", err)
	}
	// every store dir that DOES exist is complete (Review Focus: partial
	// store stays valid)
	ents, _ := os.ReadDir(filepath.Join(root, "kod", "store"))
	for _, ent := range ents {
		if _, err := os.Stat(filepath.Join(root, "kod", "store", ent.Name(), "1.0-1", "usr", "bin", "hello")); err != nil {
			t.Errorf("store entry %s is half-unpacked", ent.Name())
		}
	}
}

// TestFetchMissingAbortNote (#34 review): when the pool aborts early, the
// operator must SEE that the remaining packages were deliberately skipped —
// a progress line stopping at "fetch 3/8" followed by silence looks like
// the rest vanished. The error must still reach the caller.
func TestFetchMissingAbortNote(t *testing.T) {
	pkg := fixturePkgTzst(t)
	sum := sha256.Sum256(pkg)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "flaky") {
			http.Error(w, "boom", 500)
			return
		}
		w.Write(pkg)
	}))
	defer srv.Close()
	oldBase := archArchiveBase
	archArchiveBase = srv.URL
	t.Cleanup(func() { archArchiveBase = oldBase })

	pins := map[string]pkgPin{}
	resolved := map[string]string{}
	for _, name := range []string{"pkg01", "pkg02", "pkg03", "pkgflaky"} {
		pins[name] = pkgPin{Version: "1.0-1", Checksum: hex.EncodeToString(sum[:]), Repo: "core", Arch: "x86_64"}
		resolved[name] = "1.0-1"
	}
	root := t.TempDir()
	e := &executor{s: &system{chroot: root}, arch: "x86_64",
		meta: &metadata{Distro: "arch", Generation: 0, Packages: pins}}
	e.mirror = srv.URL
	e.branches = []string{"core"}

	oldOut := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	fetchErr := e.fetchMissing(resolved) // all workers finish before this returns
	w.Close()
	os.Stdout = oldOut
	out, _ := io.ReadAll(r)

	if fetchErr == nil {
		t.Fatal("flaky fetch must still return the error to the caller")
	}
	if !strings.Contains(string(out), "fetch aborted after") {
		t.Errorf("abort must print a done/total note so skipped packages are visible; stdout was:\n%s", out)
	}
}

// bluez ships /etc/bluetooth mode 0555: an unprivileged unpacker must not
// be locked out of the subtree mid-walk. Dir modes are still applied in
// full — just after the last byte is written.
func TestUnpackTarStreamReadOnlyDir(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root: write permission below is not representative")
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	// dir entry BEFORE its file: the mode is the trap
	if err := tw.WriteHeader(&tar.Header{Name: "etc/bluetooth", Typeflag: tar.TypeDir, Mode: 0o555}); err != nil {
		t.Fatal(err)
	}
	body := "InputEnable=yes\n"
	if err := tw.WriteHeader(&tar.Header{Name: "etc/bluetooth/input.conf", Mode: 0o644, Size: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	tw.Close()

	dst := t.TempDir()
	t.Cleanup(func() { os.Chmod(filepath.Join(dst, "etc", "bluetooth"), 0o755) }) // unblock TempDir cleanup
	if err := unpackTarStream(bytes.NewReader(buf.Bytes()), dst, "bluetooth"); err != nil {
		t.Fatalf("unpack through a 0555 dir: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dst, "etc", "bluetooth", "input.conf"))
	if err != nil || string(got) != body {
		t.Errorf("input.conf = %q err=%v", got, err)
	}
	fi, err := os.Stat(filepath.Join(dst, "etc", "bluetooth"))
	if err != nil || fi.Mode().Perm() != 0o555 {
		t.Errorf("0555 dir mode not restored: %v %v", fi, err)
	}
}

// TestFetchDatedRungReplay (#103 PR 2): with a lock's replay date set, a
// fetch that misses the mirror AND the blob rungs replays from ALA's dated
// tree, walking back from the archive date until a day serves the package.
func TestFetchDatedRungReplay(t *testing.T) {
	pkg := fixturePkgTzst(t)
	sum := sha256.Sum256(pkg)
	// exact tree-form dated path: date walked back one day, pin's repo,
	// os/<dirArch>, full pinned filename.
	wantPath := "/repos/2026/12/14/core/os/x86_64/hello-1.0-1-x86_64.pkg.tar.zst"

	var mu sync.Mutex
	var dated []string // every /repos/ request path, in order
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/repos/") {
			mu.Lock()
			dated = append(dated, r.URL.Path)
			mu.Unlock()
		}
		if r.URL.Path == wantPath {
			w.Write(pkg)
			return
		}
		http.NotFound(w, r) // mirror, blob, other dates and repos all miss
	}))
	defer srv.Close()
	oldBase := archArchiveBase
	archArchiveBase = srv.URL
	t.Cleanup(func() { archArchiveBase = oldBase })

	pins := map[string]pkgPin{
		"hello": {Version: "1.0-1", Checksum: hex.EncodeToString(sum[:]), Repo: "core", Arch: "x86_64"},
	}
	root := t.TempDir()
	e := &executor{s: &system{chroot: root}, arch: "x86_64",
		meta:       &metadata{Distro: "arch", Generation: 0, Packages: pins},
		replayDate: "2026-12-15"}
	e.mirror = srv.URL
	// branches list extra first; the pin's repo (core) must still lead the
	// dated rungs.
	e.branches = []string{"extra", "core"}

	if err := e.fetchMissing(map[string]string{"hello": "1.0-1"}); err != nil {
		t.Fatalf("dated replay failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "kod", "store", "hello", "1.0-1", "usr", "bin", "hello")); err != nil {
		t.Errorf("store entry missing: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	// exact date first, pin's repo before other branches within each date,
	// walk-back reaching D-1 where the package is served.
	wantOrder := []string{
		"/repos/2026/12/15/core/os/x86_64/hello-1.0-1-x86_64.pkg.tar.zst",
		"/repos/2026/12/15/extra/os/x86_64/hello-1.0-1-x86_64.pkg.tar.zst",
		"/repos/2026/12/14/core/os/x86_64/hello-1.0-1-x86_64.pkg.tar.zst",
	}
	if !reflect.DeepEqual(dated, wantOrder) {
		t.Errorf("dated requests = %v, want %v", dated, wantOrder)
	}
}

// TestFetchDatedRungShaMismatch: dated bytes that fail the sha256 pin are
// fatal — no half-extracted store entry (same M4 rule as the mirror rung).
func TestFetchDatedRungShaMismatch(t *testing.T) {
	pkg := fixturePkgTzst(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/repos/") {
			w.Write(pkg)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	oldBase := archArchiveBase
	archArchiveBase = srv.URL
	t.Cleanup(func() { archArchiveBase = oldBase })

	pins := map[string]pkgPin{
		"hello": {Version: "1.0-1", Checksum: strings.Repeat("0", 64), Repo: "core", Arch: "x86_64"},
	}
	root := t.TempDir()
	e := &executor{s: &system{chroot: root}, arch: "x86_64",
		meta:       &metadata{Distro: "arch", Generation: 0, Packages: pins},
		replayDate: "2026-12-15"}
	e.mirror = srv.URL
	e.branches = []string{"core"}

	err := e.fetchMissing(map[string]string{"hello": "1.0-1"})
	if err == nil || !strings.Contains(err.Error(), "hello") {
		t.Fatalf("sha mismatch must error naming the package, got: %v", err)
	}
	if _, serr := os.Stat(filepath.Join(root, "kod", "store", "hello")); !os.IsNotExist(serr) {
		t.Errorf("failed fetch left a store dir behind: %v", serr)
	}
}

// TestFetchNoReplayDateNoDatedTraffic: an unlocked host (no replay date)
// must NEVER touch /repos/ — zero dated traffic, zero behavior change.
func TestFetchNoReplayDateNoDatedTraffic(t *testing.T) {
	pkg := fixturePkgTzst(t)

	var mu sync.Mutex
	reposHits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/repos/") {
			mu.Lock()
			reposHits++
			mu.Unlock()
			w.Write(pkg)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	oldBase := archArchiveBase
	archArchiveBase = srv.URL
	t.Cleanup(func() { archArchiveBase = oldBase })

	pins := map[string]pkgPin{
		"hello": {Version: "1.0-1", Checksum: func() string { s := sha256.Sum256(pkg); return hex.EncodeToString(s[:]) }(), Repo: "core", Arch: "x86_64"},
	}
	root := t.TempDir()
	e := &executor{s: &system{chroot: root}, arch: "x86_64",
		meta: &metadata{Distro: "arch", Generation: 0, Packages: pins}} // no replayDate
	e.mirror = srv.URL
	e.branches = []string{"core"}

	if err := e.fetchMissing(map[string]string{"hello": "1.0-1"}); err == nil {
		t.Fatal("fetch must fail: mirror/blob miss and dated rungs are inert")
	}
	mu.Lock()
	defer mu.Unlock()
	if reposHits != 0 {
		t.Errorf("unlocked host touched /repos/ %d times", reposHits)
	}
}
