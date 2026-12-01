package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
