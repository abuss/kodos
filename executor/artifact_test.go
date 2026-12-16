package main

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
	if _, err := fetchArtifact(store, "mytool", ver, src, sha, ""); err != nil {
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
	_, err := fetchArtifact(store, "mytool", "v1", src, strings.Repeat("0", 64), "")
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
	if _, err := fetchArtifact(store, "tool", ver, srv.URL, hex.EncodeToString(sum[:]), ""); err != nil {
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
	if _, err := fetchArtifact(store, "mytool", ver, src, sha, ""); err != nil {
		t.Fatal(err)
	}
	// source mutates underneath; the store hit must NOT refetch:
	if err := os.WriteFile(src, []byte("v2-different"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := fetchArtifact(store, "mytool", ver, src, sha, ""); err != nil {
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
	err = extractTarGZ(f.Name(), filepath.Join(dir, "out"), "boom", "")
	if err == nil || !strings.Contains(err.Error(), "claims") {
		t.Fatalf("oversized claimed entry must be refused naming the claim, got %v", err)
	}
}

// ---- #104 Task 3: fetchArtifact archive branch, stageArtifact, latest tag ----

func shaOfFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestFetchArtifactTarGZ(t *testing.T) {
	dir := t.TempDir()
	archive := makeTarGZ(t, dir, map[string]string{"tool": "inner-bytes", "LICENSE": "lic"})
	sha := shaOfFile(t, archive) // the pin covers the ARCHIVE bytes
	store := filepath.Join(dir, "store")
	ver := artifactVersion("", sha)
	if _, err := fetchArtifact(store, "tool", ver, archive, sha, ""); err != nil {
		t.Fatal(err)
	}
	final := filepath.Join(store, "tool", ver, "usr", "bin", "tool")
	b, err := os.ReadFile(final)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "inner-bytes" {
		t.Errorf("stored %q, want inner-bytes", b)
	}
	if st, _ := os.Stat(final); st.Mode().Perm() != 0o755 {
		t.Errorf("mode %v, want 0755", st.Mode().Perm())
	}
	// no archive/tmp leftovers inside the store entry
	filepath.Walk(filepath.Join(store, "tool", ver), func(p string, fi os.FileInfo, err error) error {
		if !fi.IsDir() && filepath.Base(p) != "tool" {
			t.Errorf("leftover in store entry: %s", p)
		}
		return nil
	})
}

func TestFetchArtifactTarGZTampered(t *testing.T) {
	dir := t.TempDir()
	archive := makeTarGZ(t, dir, map[string]string{"tool": "tool-bytes"})
	store := filepath.Join(dir, "store")
	_, err := fetchArtifact(store, "tool", "v1", archive, strings.Repeat("0", 64), "")
	if err == nil {
		t.Fatal("mismatched archive sha must be a hard error")
	}
	if !strings.Contains(err.Error(), "tool") || !strings.Contains(err.Error(), archive) {
		t.Errorf("error must name name+src, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(store, "tool")); !os.IsNotExist(err) {
		t.Errorf("failed fetch must leave no store entry at all")
	}
}

func TestFetchArtifactTarGZEntryPath(t *testing.T) {
	dir := t.TempDir()
	archive := makeTarGZ(t, dir, map[string]string{"tool": "wrong-root", "sub/tool": "nested"})
	sha := shaOfFile(t, archive)
	store := filepath.Join(dir, "store")
	ver := artifactVersion("", sha)
	if _, err := fetchArtifact(store, "tool", ver, archive, sha, "sub/tool"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(store, "tool", ver, "usr", "bin", "tool"))
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "nested" {
		t.Errorf("entryPath selection stored %q, want nested", b)
	}
}

func TestFetchLatestTag(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/o/r/releases/latest" {
			http.Error(w, "unexpected path "+r.URL.Path, 404)
			return
		}
		w.Write([]byte(`{"tag_name":"v9.9.9"}`))
	}))
	defer srv.Close()
	tag, err := fetchLatestTag(httpsClient(5*time.Second), srv.URL, "o", "r")
	if err != nil || tag != "v9.9.9" {
		t.Fatalf("got %q, %v", tag, err)
	}
}

// releaseSrv serves one tar.gz under the download path plus a latest API stub.
func releaseSrv(t *testing.T, archiveBytes []byte) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/o/r/releases/download/v1.2.3/tool_linux.tar.gz", "/o/r/releases/download/v9.9.9/tool_linux.tar.gz":
			w.Write(archiveBytes)
		case "/repos/o/r/releases/latest":
			w.Write([]byte(`{"tag_name":"v9.9.9"}`))
		default:
			http.Error(w, "unexpected path "+r.URL.Path, 404)
		}
	}))
}

func TestStageArtifactPinned(t *testing.T) {
	dir := t.TempDir()
	archive := makeTarGZ(t, dir, map[string]string{"tool": "tool-bytes"})
	archiveBytes, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	srv := releaseSrv(t, archiveBytes)
	defer srv.Close()
	t.Setenv("KODOS_GITHUB_BASE", srv.URL)
	t.Setenv("KODOS_GITHUB_API", srv.URL)
	store := filepath.Join(dir, "store")
	pin, err := stageArtifact(store, artifactSpec{Name: "tool", Sha256: shaOfFile(t, archive),
		Release: &artifactRelease{Owner: "o", Repo: "r", Tag: "v1.2.3", Asset: "tool_linux.tar.gz"}})
	if err != nil {
		t.Fatal(err)
	}
	if pin.Version != "v1.2.3" || pin.Checksum != shaOfFile(t, archive) || pin.Repo != "github" {
		t.Errorf("pin = %+v", pin)
	}
	b, err := os.ReadFile(filepath.Join(store, "tool", "v1.2.3", "usr", "bin", "tool"))
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "tool-bytes" {
		t.Errorf("stored %q", b)
	}
}

func TestStageArtifactOptInLatest(t *testing.T) {
	dir := t.TempDir()
	archive := makeTarGZ(t, dir, map[string]string{"tool": "tool-bytes"})
	archiveBytes, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	srv := releaseSrv(t, archiveBytes)
	defer srv.Close()
	t.Setenv("KODOS_GITHUB_BASE", srv.URL)
	t.Setenv("KODOS_GITHUB_API", srv.URL)
	store := filepath.Join(dir, "store")

	oldOut := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	pin, err := stageArtifact(store, artifactSpec{Name: "tool",
		Release: &artifactRelease{Owner: "o", Repo: "r", Asset: "tool_linux.tar.gz"}})
	w.Close()
	os.Stdout = oldOut
	out, _ := io.ReadAll(r)

	if err != nil {
		t.Fatal(err)
	}
	if pin.Version != "v9.9.9" || pin.Checksum != shaOfFile(t, archive) || pin.Repo != "github" {
		t.Errorf("pin = %+v", pin)
	}
	if !strings.Contains(string(out), "UNPINNED") {
		t.Errorf("opt-in latest must print an UNPINNED warning, got %q", out)
	}
}

func TestInstallArtifactsReleaseStanza(t *testing.T) {
	e, _ := filesExec(t, "arch")
	dir := t.TempDir()
	archive := makeTarGZ(t, dir, map[string]string{"tool": "tool-bytes"})
	archiveBytes, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	srv := releaseSrv(t, archiveBytes)
	defer srv.Close()
	t.Setenv("KODOS_GITHUB_BASE", srv.URL)
	t.Setenv("KODOS_GITHUB_API", srv.URL)
	e.resolved = map[string]string{"glibc": "2.40"}
	act := map[string]any{"artifacts": []any{
		map[string]any{"name": "tool", "sha256": shaOfFile(t, archive), "git": map[string]any{
			"repo": "github:o/r", "tag": "v1.2.3", "asset": "tool_linux.tar.gz"}},
	}}
	if err := e.installArtifacts(act); err != nil {
		t.Fatal(err)
	}
	pin, ok := e.meta.Packages["tool"]
	if !ok {
		t.Fatal("tool not pinned")
	}
	if pin.Repo != "github" || pin.Version != "v1.2.3" {
		t.Errorf("pin = %+v, want github/v1.2.3", pin)
	}
	if e.resolved["tool"] != "v1.2.3" {
		t.Errorf("resolved: %v", e.resolved)
	}
}

// ---- #104 review-fix pass ----

// I1: a failure partway through extraction must leave the previous dest
// bytes intact and no junk next to it: extraction lands atomically.
func TestExtractTarGZAtomicOnFailure(t *testing.T) {
	dir := t.TempDir()
	payload := strings.Repeat("solid-bytes-", 500) // compresses small-ish
	archive := makeTarGZ(t, dir, map[string]string{"tool": payload})
	fi, err := os.Stat(archive)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(archive, fi.Size()/2); err != nil { // interrupted-download shape
		t.Fatal(err)
	}
	dest := filepath.Join(dir, "out")
	if err := os.WriteFile(dest, []byte("previous"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := extractTarGZ(archive, dest, "tool", ""); err == nil {
		t.Fatal("truncated archive must fail the extraction")
	}
	if b, _ := os.ReadFile(dest); string(b) != "previous" {
		t.Errorf("failed extraction clobbered dest to %q", b)
	}
	if left, _ := filepath.Glob(dest + "*"); len(left) != 1 {
		t.Errorf("failed extraction leftovers: %v", left)
	}
}

// I2: re-pinning sha256 under an unchanged version key must be a hard error:
// the stored bytes are NOT what the new sha vouches for.
func TestStageArtifactRepinned(t *testing.T) {
	dir := t.TempDir()
	archive := makeTarGZ(t, dir, map[string]string{"tool": "tool-bytes"})
	archiveBytes, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	srv := releaseSrv(t, archiveBytes)
	defer srv.Close()
	t.Setenv("KODOS_GITHUB_BASE", srv.URL)
	t.Setenv("KODOS_GITHUB_API", srv.URL)
	store := filepath.Join(dir, "store")
	rel := func(sha string) artifactSpec {
		return artifactSpec{Name: "tool", Sha256: sha,
			Release: &artifactRelease{Owner: "o", Repo: "r", Tag: "v1.2.3", Asset: "tool_linux.tar.gz"}}
	}
	if _, err := stageArtifact(store, rel(shaOfFile(t, archive))); err != nil {
		t.Fatal(err)
	}
	_, err = stageArtifact(store, rel(strings.Repeat("0", 64)))
	if err == nil {
		t.Fatal("re-pinning sha under an unchanged tag must be a hard error")
	}
	if !strings.Contains(err.Error(), "delete the store entry") {
		t.Errorf("error must name the escape hatch, got %v", err)
	}
}

// I2 companion: an opt-in store-hit re-apply reads the verified archive sha
// back, so the pin keeps a truthful Checksum without a lockfile.
func TestStageArtifactOptInReapplyChecksum(t *testing.T) {
	dir := t.TempDir()
	archive := makeTarGZ(t, dir, map[string]string{"tool": "tool-bytes"})
	archiveBytes, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	srv := releaseSrv(t, archiveBytes)
	defer srv.Close()
	t.Setenv("KODOS_GITHUB_BASE", srv.URL)
	t.Setenv("KODOS_GITHUB_API", srv.URL)
	store := filepath.Join(dir, "store")
	spec := artifactSpec{Name: "tool",
		Release: &artifactRelease{Owner: "o", Repo: "r", Asset: "tool_linux.tar.gz"}}
	if _, err := stageArtifact(store, spec); err != nil {
		t.Fatal(err)
	}
	pin, err := stageArtifact(store, spec) // store hit
	if err != nil {
		t.Fatal(err)
	}
	if pin.Checksum != shaOfFile(t, archive) {
		t.Errorf("re-applied opt-in pin lost its checksum: %+v", pin)
	}
}

// I3: path only makes sense on tar.gz sources; with anything else it must
// error, not be silently ignored.
func TestFetchArtifactPathNeedsArchive(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "rawbin")
	if err := os.WriteFile(src, []byte("bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(dir, "store")
	_, err := fetchArtifact(store, "tool", "v1", src, shaOfFile(t, src), "sub/tool")
	if err == nil || !strings.Contains(err.Error(), "not a tar.gz") {
		t.Fatalf("path + raw src must error naming the reason, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(store, "tool")); !os.IsNotExist(err) {
		t.Error("failed fetch left store residue")
	}
}

// M3: config strings are escaped into their own URL path segment.
func TestReleaseAssetURLEscaping(t *testing.T) {
	r := artifactRelease{Owner: "org name", Repo: "a/b", Tag: "v1.0 beta", Asset: "my tool.tar.gz"}
	want := "https://github.com/org%20name/a%2Fb/releases/download/v1.0%20beta/my%20tool.tar.gz"
	if got := releaseAssetURL(r, "https://github.com"); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestArtifactSpecFromGuards(t *testing.T) {
	for desc, m := range map[string]map[string]any{
		"both src and git": {"name": "t", "src": "/x", "sha256": strings.Repeat("ab", 32),
			"git": map[string]any{"repo": "github:o/r", "tag": "v1", "asset": "a.tgz"}},
		"tag without sha": {"name": "t", "git": map[string]any{"repo": "github:o/r", "tag": "v1", "asset": "a.tgz"}},
		"sha without tag": {"name": "t", "sha256": strings.Repeat("ab", 32), "git": map[string]any{"repo": "github:o/r", "asset": "a.tgz"}},
		"empty asset":     {"name": "t", "sha256": strings.Repeat("ab", 32), "git": map[string]any{"repo": "github:o/r", "tag": "v1", "asset": ""}},
		"empty owner":     {"name": "t", "sha256": strings.Repeat("ab", 32), "git": map[string]any{"repo": "github:/r", "tag": "v1", "asset": "a.tgz"}},
		"empty repo":      {"name": "t", "sha256": strings.Repeat("ab", 32), "git": map[string]any{"repo": "github:o/", "tag": "v1", "asset": "a.tgz"}},
		"bad host scheme": {"name": "t", "sha256": strings.Repeat("ab", 32), "git": map[string]any{"repo": "gitlab:o/r", "tag": "v1", "asset": "a.tgz"}},
		"no host prefix":  {"name": "t", "sha256": strings.Repeat("ab", 32), "git": map[string]any{"repo": "o/r", "tag": "v1", "asset": "a.tgz"}},
		"neither src/git": {"name": "t", "sha256": strings.Repeat("ab", 32)},
	} {
		if _, err := artifactSpecFrom(m); err == nil {
			t.Errorf("%s: must error", desc)
		}
	}
}

// M5: hostile tarball shapes — a symlink never satisfies the contract, a
// traversal entry writes nothing outside dest.
func TestExtractTarGZHostileEntries(t *testing.T) {
	dir := t.TempDir()
	f, err := os.Create(filepath.Join(dir, "evil.tar.gz"))
	if err != nil {
		t.Fatal(err)
	}
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)
	if err := tw.WriteHeader(&tar.Header{Name: "tool", Typeflag: tar.TypeSymlink,
		Linkname: "/etc/shadow", Mode: 0o777}); err != nil {
		t.Fatal(err)
	}
	if err := tw.WriteHeader(&tar.Header{Name: "../escaped", Typeflag: tar.TypeReg,
		Mode: 0o644, Size: 2}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte("x\n")); err != nil {
		t.Fatal(err)
	}
	if err := tw.WriteHeader(&tar.Header{Name: "tool", Typeflag: tar.TypeReg,
		Mode: 0o644, Size: 5}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte("solid")); err != nil {
		t.Fatal(err)
	}
	tw.Close()
	gw.Close()
	f.Close()

	dest := filepath.Join(dir, "out")
	if err := extractTarGZ(f.Name(), dest, "tool", ""); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dest); string(b) != "solid" {
		t.Errorf("symlink entry must not satisfy the contract: %q", b)
	}
	if _, err := os.Stat(filepath.Join(dir, "escaped")); !os.IsNotExist(err) {
		t.Error("traversal entry wrote outside dest")
	}

	// symlink-only: no regular entry at all — error must list contents
	f2, err := os.Create(filepath.Join(dir, "evil2.tar.gz"))
	if err != nil {
		t.Fatal(err)
	}
	gw2 := gzip.NewWriter(f2)
	tw2 := tar.NewWriter(gw2)
	if err := tw2.WriteHeader(&tar.Header{Name: "tool", Typeflag: tar.TypeSymlink,
		Linkname: "/etc/shadow", Mode: 0o777}); err != nil {
		t.Fatal(err)
	}
	tw2.Close()
	gw2.Close()
	f2.Close()
	if err := extractTarGZ(f2.Name(), filepath.Join(dir, "out2"), "tool", ""); err == nil ||
		!strings.Contains(err.Error(), "contents:") {
		t.Errorf("symlink-only archive must error with the contents listing, got %v", err)
	}
}

// A streamed artifact is capped before it can fill the disk: the cap must
// bite even though sha verification happens only after the full stream.
func TestCopyLimitedCaps(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "out")
	f, err := os.Create(dst)
	if err != nil {
		t.Fatal(err)
	}
	n, err := copyLimited(f, strings.NewReader(strings.Repeat("x", 10)), 4)
	f.Close()
	if err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("10 bytes into a 4-byte cap must error naming the cap, got n=%d err=%v", n, err)
	}
	if n > 4 {
		t.Errorf("copied %d bytes past the 4-byte cap", n)
	}
	if st, _ := os.Stat(dst); st.Size() > 4 {
		t.Errorf("destination grew to %d bytes past the cap", st.Size())
	}
	// under the cap: clean pass-through
	f2, _ := os.Create(filepath.Join(dir, "out2"))
	n2, err2 := copyLimited(f2, strings.NewReader("abc"), 4)
	f2.Close()
	if err2 != nil || n2 != 3 {
		t.Errorf("under-cap copy: n=%d err=%v", n2, err2)
	}
}

// A symlinked local src is resolved before the error is built: the report
// names the file that was actually read, not the link.
func TestFetchArtifactSymlinkSrc(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real-bin")
	if err := os.WriteFile(target, []byte("bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link-bin")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(dir, "store")
	_, err := fetchArtifact(store, "tool", "v1", link, strings.Repeat("0", 64), "")
	if err == nil || !strings.Contains(err.Error(), "real-bin") {
		t.Fatalf("sha mismatch must name the resolved file, got %v", err)
	}
}

// ---- #103 task 5: locked re-applies retire UNPINNED via their own badge ----

// A re-apply whose stanza already has an own-badge pin (artifact/github) AND
// a store entry on disk: the pin IS the resolution — no GitHub API call, no
// UNPINNED warning, pin untouched, resolved stamped.
func TestInstallArtifactsShortCircuit(t *testing.T) {
	e, root := filesExec(t, "arch")
	store := filepath.Join(root, "kod", "store")
	entry := filepath.Join(store, "platypus", "v0.2.1")
	if err := os.MkdirAll(entry, 0o755); err != nil {
		t.Fatal(err)
	}
	sha := strings.Repeat("ab", 32)
	if err := os.WriteFile(entry+".pin-sha", []byte(sha), 0o644); err != nil {
		t.Fatal(err)
	}
	// any hit on this server proves re-resolution happened
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("short-circuit must not hit the GitHub API (%s)", r.URL.Path)
		w.WriteHeader(500)
	}))
	defer srv.Close()
	t.Setenv("KODOS_GITHUB_API", srv.URL)
	t.Setenv("KODOS_GITHUB_BASE", srv.URL)
	pin := pkgPin{Version: "v0.2.1", Checksum: sha, Repo: "github"}
	e.meta.Packages = map[string]pkgPin{"platypus": pin}
	e.resolved = map[string]string{}

	oldOut := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	actErr := e.installArtifacts(map[string]any{"artifacts": []any{
		map[string]any{"name": "platypus", "git": map[string]any{
			"repo": "github:o/r", "asset": "platypus_Linux_x86_64.tar.gz"}},
	}})
	w.Close()
	os.Stdout = oldOut
	out, _ := io.ReadAll(r)

	if actErr != nil {
		t.Fatalf("short-circuit re-apply failed: %v", actErr)
	}
	if strings.Contains(string(out), "UNPINNED") {
		t.Errorf("short-circuit must retire the UNPINNED warning, got %q", out)
	}
	if got := e.meta.Packages["platypus"]; got != pin {
		t.Errorf("pin changed: %+v, want unchanged %+v", got, pin)
	}
	if e.resolved["platypus"] != "v0.2.1" {
		t.Errorf("resolved: %v", e.resolved)
	}
}

// The short-circuit needs the store entry too: pin present but bytes gone
// falls through to stageArtifact, which re-resolves and re-warns (honest).
func TestInstallArtifactsShortCircuitNeedsStoreEntry(t *testing.T) {
	e, root := filesExec(t, "arch")
	dir := t.TempDir()
	archive := makeTarGZ(t, dir, map[string]string{"tool": "tool-bytes"})
	archiveBytes, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	srv := releaseSrv(t, archiveBytes)
	defer srv.Close()
	t.Setenv("KODOS_GITHUB_BASE", srv.URL)
	t.Setenv("KODOS_GITHUB_API", srv.URL)
	e.meta.Packages = map[string]pkgPin{"tool": {Version: "v0.2.1", Repo: "github"}}
	e.resolved = map[string]string{}

	oldOut := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	actErr := e.installArtifacts(map[string]any{"artifacts": []any{
		map[string]any{"name": "tool", "git": map[string]any{
			"repo": "github:o/r", "asset": "tool_linux.tar.gz"}},
	}})
	w.Close()
	os.Stdout = oldOut
	out, _ := io.ReadAll(r)

	if actErr != nil {
		t.Fatalf("fall-through failed: %v", actErr)
	}
	if !strings.Contains(string(out), "UNPINNED") {
		t.Errorf("missing store entry must re-warn UNPINNED, got %q", out)
	}
	if pin := e.meta.Packages["tool"]; pin.Version != "v9.9.9" || pin.Repo != "github" {
		t.Errorf("fall-through did not re-resolve: %+v", pin)
	}
	if _, err := os.Stat(filepath.Join(root, "kod", "store", "tool", "v9.9.9", "usr", "bin", "tool")); err != nil {
		t.Errorf("store entry missing after fall-through: %v", err)
	}
}
