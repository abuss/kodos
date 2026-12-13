package main

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// #105: artifact staging — the config's sha256 IS the contract.

func TestArtifactVersion(t *testing.T) {
	sha := strings.Repeat("ab", 32)
	if got := artifactVersion("1.4.2", sha); got != "1.4.2" {
		t.Errorf("declared label: got %q, want 1.4.2", got)
	}
	sha = "abcd1234ef01" + strings.Repeat("0", 50)
	if got := artifactVersion("", sha); got != "sha-abcd1234ef01" {
		t.Errorf("derived: got %q, want sha-abcd1234ef01", got)
	}
}

func TestFetchArtifactLocal(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src", "mytool")
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		t.Fatal(err)
	}
	content := []byte("binary-bytes\n")
	sum := sha256.Sum256(content)
	sha := hex.EncodeToString(sum[:])
	if err := os.WriteFile(src, content, 0o644); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(root, "store")
	ver := artifactVersion("", sha)
	if err := fetchArtifact(store, "mytool", ver, src, sha); err != nil {
		t.Fatal(err)
	}
	got := filepath.Join(store, "mytool", ver, "usr", "bin", "mytool")
	b, err := os.ReadFile(got)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != string(content) {
		t.Errorf("stored bytes %q, want %q", b, content)
	}
	st, err := os.Stat(got)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm()&0o111 == 0 {
		t.Errorf("mode %v: not executable", st.Mode())
	}
}

func TestFetchArtifactShaMismatch(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src", "mytool")
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("real"), 0o644); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(root, "store")
	err := fetchArtifact(store, "mytool", "v1", src, strings.Repeat("0", 64))
	if err == nil {
		t.Fatal("sha mismatch must be an error")
	}
	if !strings.Contains(err.Error(), "mytool") {
		t.Errorf("error must name the artifact: %v", err)
	}
	if _, err := os.Stat(filepath.Join(store, "mytool")); err == nil {
		t.Error("no partial store entry may remain after a mismatch")
	}
}

func TestFetchArtifactURL(t *testing.T) {
	payload := []byte("payload")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(payload)
	}))
	defer srv.Close()
	sum := sha256.Sum256(payload)
	store := filepath.Join(t.TempDir(), "store")
	ver := artifactVersion("", hex.EncodeToString(sum[:]))
	if err := fetchArtifact(store, "tool", ver, srv.URL, hex.EncodeToString(sum[:])); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(store, "tool", ver, "usr", "bin", "tool"))
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != string(payload) {
		t.Errorf("stored %q, want %q", b, payload)
	}
}

func TestFetchArtifactSkipExisting(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src", "mytool")
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		t.Fatal(err)
	}
	content := []byte("v1-bytes")
	sum := sha256.Sum256(content)
	sha := hex.EncodeToString(sum[:])
	if err := os.WriteFile(src, content, 0o644); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(root, "store")
	ver := artifactVersion("", sha)
	if err := fetchArtifact(store, "mytool", ver, src, sha); err != nil {
		t.Fatal(err)
	}
	// source mutates underneath; the store hit must NOT refetch:
	if err := os.WriteFile(src, []byte("v2-different"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := fetchArtifact(store, "mytool", ver, src, sha); err != nil {
		t.Fatalf("store hit must be a no-op, got %v", err)
	}
	b, err := os.ReadFile(filepath.Join(store, "mytool", ver, "usr", "bin", "mytool"))
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != string(content) {
		t.Errorf("store entry was refetched: %q", b)
	}
}

func TestInstallArtifactsStampsPins(t *testing.T) {
	e, root := filesExec(t, "arch")
	srcDir := filepath.Join(root, "build")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := []byte("tool-bytes")
	sum := sha256.Sum256(content)
	sha := hex.EncodeToString(sum[:])
	src := filepath.Join(srcDir, "mytool")
	if err := os.WriteFile(src, content, 0o644); err != nil {
		t.Fatal(err)
	}
	e.resolved = map[string]string{"glibc": "2.40"} // post-install_packages state
	act := map[string]any{"artifacts": []any{
		map[string]any{"name": "mytool", "src": src, "sha256": sha},
	}}
	if err := e.installArtifacts(act); err != nil {
		t.Fatal(err)
	}
	pin, ok := e.meta.Packages["mytool"]
	if !ok {
		t.Fatal("mytool not pinned")
	}
	if pin.Repo != "artifact" || pin.Checksum != sha || pin.Version != "sha-"+sha[:12] {
		t.Errorf("pin = %+v", pin)
	}
	if e.resolved["mytool"] != "sha-"+sha[:12] {
		t.Errorf("resolved: %v", e.resolved)
	}
	stored := filepath.Join(root, "kod", "store", "mytool", "sha-"+sha[:12], "usr", "bin", "mytool")
	b, err := os.ReadFile(stored)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != string(content) {
		t.Errorf("stored %q", b)
	}
	if st, _ := os.Stat(stored); st.Mode().Perm()&0o111 == 0 {
		t.Errorf("stored not executable: %v", st.Mode())
	}
}

func TestInstallArtifactsCollision(t *testing.T) {
	e, root := filesExec(t, "arch")
	src := filepath.Join(root, "mytool")
	if err := os.WriteFile(src, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if e.meta.Packages == nil {
		e.meta.Packages = map[string]pkgPin{}
	}
	e.meta.Packages["mytool"] = pkgPin{Version: "1.0", Repo: "core"}
	act := map[string]any{"artifacts": []any{
		map[string]any{"name": "mytool", "src": src, "sha256": strings.Repeat("ab", 32)},
	}}
	err := e.installArtifacts(act)
	if err == nil || !strings.Contains(err.Error(), "mytool") {
		t.Fatalf("collision must be a loud error naming mytool, got %v", err)
	}
}

// ---- #104: release URL, format detection, tar.gz extraction, latest parse ----

func TestReleaseAssetURL(t *testing.T) {
	r := artifactRelease{Owner: "abuss", Repo: "platypus", Tag: "v0.2.1",
		Asset: "platypus_Linux_x86_64.tar.gz"}
	want := "https://github.com/abuss/platypus/releases/download/v0.2.1/platypus_Linux_x86_64.tar.gz"
	if got := releaseAssetURL(r, "https://github.com"); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestIsTarGZ(t *testing.T) {
	for _, s := range []string{"x.tar.gz", "x.TGZ", "x.tgz"} {
		if !isTarGZ(s) {
			t.Errorf("%s must be detected as tar.gz", s)
		}
	}
	for _, s := range []string{"x.txt", "", "x.tar"} {
		if isTarGZ(s) {
			t.Errorf("%s must NOT be detected as tar.gz", s)
		}
	}
	if !isTarGZ("https://h/a/b.tar.gz") { // URLs count: goreleaser assets
		t.Error("tar.gz URL must be detected")
	}
}

func TestParseLatestRelease(t *testing.T) {
	tag, err := parseLatestRelease([]byte(`{"tag_name":"v1.2.3"}`))
	if err != nil || tag != "v1.2.3" {
		t.Errorf("got %q, %v", tag, err)
	}
	if _, err := parseLatestRelease([]byte(`{}`)); err == nil {
		t.Error("missing tag_name must error")
	}
}

// makeTarGZ writes <dir>/fixture.tar.gz holding entries (name -> content).
func makeTarGZ(t *testing.T, dir string, entries map[string]string) string {
	t.Helper()
	f, err := os.Create(filepath.Join(dir, "fixture.tar.gz"))
	if err != nil {
		t.Fatal(err)
	}
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)
	for name, content := range entries {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644,
			Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return f.Name()
}

func TestExtractTarGZ(t *testing.T) {
	dir := t.TempDir()
	archive := makeTarGZ(t, dir, map[string]string{
		"LICENSE":           "license bytes",
		"tool":              "binary-A",
		"tool-1.2/bin/tool": "nested-B",
		"./dotted":          "dotted-C",
	})

	good := func(entry, name, want string) {
		dest := filepath.Join(dir, "dest-"+strings.ReplaceAll(entry+name, "/", "_"))
		if err := extractTarGZ(archive, dest, name, entry); err != nil {
			t.Fatalf("entry=%q name=%q: %v", entry, name, err)
		}
		b, err := os.ReadFile(dest)
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != want {
			t.Errorf("entry=%q got %q, want %q", entry, b, want)
		}
	}
	good("", "tool", "binary-A")                  // root entry named <name>
	good("", "dotted", "dotted-C")                // ./ normalization
	good("tool-1.2/bin/tool", "tool", "nested-B") // path escape

	if err := extractTarGZ(archive, filepath.Join(dir, "nope"), "missing", ""); err == nil {
		t.Fatal("missing entry must error")
	} else if !strings.Contains(err.Error(), "contents:") ||
		!strings.Contains(err.Error(), "path") ||
		!strings.Contains(err.Error(), "LICENSE") {
		t.Errorf("error must list contents and name the path escape, got %v", err)
	}
}

func TestExtractTarGZSizeGuard(t *testing.T) {
	dir := t.TempDir()
	// a ~150-byte archive claiming a 100MB entry: zip-bomb floor must refuse
	// (100x the archive size is the ceiling; see Ruling in the ledger)
	f, err := os.Create(filepath.Join(dir, "bomb.tar.gz"))
	if err != nil {
		t.Fatal(err)
	}
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)
	if err := tw.WriteHeader(&tar.Header{Name: "boom", Mode: 0o755,
		Size: 100 << 20, Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	tw.Close()
	gw.Close()
	f.Close()
	if err := extractTarGZ(f.Name(), filepath.Join(dir, "out"), "boom", ""); err == nil {
		t.Fatal("oversized claimed entry must be refused")
	}
}
