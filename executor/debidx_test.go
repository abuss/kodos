package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz"
)

// TestFetchDebIndexes: the mirror serves gzipped synthetic Packages per
// component; fetchDebIndexes must gunzip each to <tmp>/Packages-<component>
// with content identical to the original.
func TestFetchDebIndexes(t *testing.T) {
	synthetic := "Package: ktest-app\nVersion: 1.0\nFilename: pool/k/ktest-app_1.0_amd64.deb\nSHA256: abc\n\n"
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write([]byte(synthetic)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	gz := buf.Bytes()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/debian/dists/trixie/main/binary-amd64/Packages.gz" {
			http.NotFound(w, r)
			return
		}
		w.Write(gz)
	}))
	defer srv.Close()

	tmp := t.TempDir()
	paths, err := fetchDebIndexes(srv.URL+"/debian", "trixie", []string{"main"}, tmp)
	if err != nil {
		t.Fatalf("fetchDebIndexes: %v", err)
	}
	if len(paths) != 1 || paths[0] != filepath.Join(tmp, "Packages-main") {
		t.Fatalf("paths = %v, want [<tmp>/Packages-main]", paths)
	}
	got, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != synthetic {
		t.Fatalf("gunzipped content mismatch: %q", got)
	}
}

// TestFetchDebIndexes404: a component the mirror does not carry must error
// naming the exact URL (Review Focus 2 — never a silently short index).
func TestFetchDebIndexes404(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv.Close()

	_, err := fetchDebIndexes(srv.URL+"/debian", "trixie", []string{"main", "contrib"}, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "/dists/trixie/main/binary-amd64/Packages.gz") {
		t.Fatalf("want error naming the main URL, got %v", err)
	}
}

// TestFetchDebIndexesTruncated: a truncated gzip body must error, never
// yield a partial index.
func TestFetchDebIndexesTruncated(t *testing.T) {
	var full bytes.Buffer
	zw := gzip.NewWriter(&full)
	if _, err := zw.Write([]byte("Package: ktest-app\nVersion: 1.0\n\n")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	truncated := full.Bytes()[:full.Len()/2]

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(truncated)
	}))
	defer srv.Close()

	_, err := fetchDebIndexes(srv.URL+"/debian", "trixie", []string{"main"}, t.TempDir())
	if err == nil {
		t.Fatal("truncated gzip must error, not produce a short index")
	}
}

// TestStreamIndexesDebLocalRepos: deb + file:// local repos is a loud fatal
// in PR 1, not a silent skip.
func TestStreamIndexesDebLocalRepos(t *testing.T) {
	rs := repoStream{mirror: "http://deb.invalid/debian", suite: "trixie",
		components: []string{"main"}, repoType: "deb",
		localRepos: []localRepoRef{{name: "local", url: "file:///somewhere"}}}
	_, err := streamIndexes(rs, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "local file:// repos are not supported yet") {
		t.Fatalf("want local-repos fatal, got %v", err)
	}
}

// debFile/debLink are extra data.tar entries for makeDebFixture.
type debFile struct{ name, body string }
type debLink struct{ name, target string }

// makeDebFixture builds a hand-crafted .deb: an ar archive with
// debian-binary (2.0\n), a stub control.tar.gz, and data.tar.<ext>
// holding etc/hello. ext picks the compressor: "gz", "xz", or "zst".
// extra files are appended to data.tar after etc/hello.
func makeDebFixture(t *testing.T, ext string, extra ...debFile) []byte {
	t.Helper()
	return makeDebFixtureWithLinks(t, ext, nil, extra...)
}

func makeDebFixtureWithLinks(t *testing.T, ext string, links []debLink, extra ...debFile) []byte {
	t.Helper()
	var tarBuf bytes.Buffer
	tw := tar.NewWriter(&tarBuf)
	entries := append([]debFile{{"etc/hello", "hello-deb\n"}}, extra...)
	for _, e := range entries {
		if err := tw.WriteHeader(&tar.Header{Name: e.name, Mode: 0o644, Size: int64(len(e.body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	for _, link := range links {
		if err := tw.WriteHeader(&tar.Header{Name: link.name, Mode: 0o777, Typeflag: tar.TypeSymlink, Linkname: link.target}); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	var comp bytes.Buffer
	switch ext {
	case "gz":
		zw := gzip.NewWriter(&comp)
		zw.Write(tarBuf.Bytes())
		zw.Close()
	case "xz":
		xw, xerr := xz.NewWriter(&comp)
		if xerr != nil {
			t.Fatal(xerr)
		}
		xw.Write(tarBuf.Bytes())
		xw.Close()
	case "zst":
		zw, err := zstd.NewWriter(&comp)
		if err != nil {
			t.Fatal(err)
		}
		zw.Write(tarBuf.Bytes())
		zw.Close()
	default:
		t.Fatalf("unknown ext %q", ext)
	}
	var ctl bytes.Buffer
	cw := gzip.NewWriter(&ctl)
	cw.Write([]byte("stub"))
	cw.Close()

	var ar bytes.Buffer
	ar.WriteString("!<arch>\n")
	add := func(name string, payload []byte) {
		// 60-byte ar header: name/date/uid/gid/mode/size + "`\n" magic
		fmt.Fprintf(&ar, "%-16s%-12s%-6s%-6s%-8s%-10d`\n", name, "D", "0", "0", "0", len(payload))
		ar.Write(payload)
		if len(payload)%2 == 1 {
			ar.WriteByte('\n') // 2-byte alignment padding
		}
	}
	add("debian-binary", []byte("2.0\n"))
	add("control.tar.gz", ctl.Bytes())
	add("data.tar."+ext, comp.Bytes())
	return ar.Bytes()
}

const debFixturePath = "pool/main/f/fakepkg/fakepkg_1:2.0-1_amd64.deb"

// TestFetchUnpackDeb: the epoch filename (raw ':' in the URL path) is
// fetched from the mirror, sha256-verified BEFORE any store mutation, and
// data.tar.<gz|xz|zst> extracts into the store dst identically.
func TestFetchUnpackDeb(t *testing.T) {
	for _, ext := range []string{"gz", "xz", "zst"} {
		deb := makeDebFixture(t, ext)
		sum := sha256.Sum256(deb)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/debian/"+debFixturePath {
				http.NotFound(w, r)
				return
			}
			w.Write(deb)
		}))
		root := t.TempDir()
		e := &executor{s: &system{chroot: root}, arch: "amd64",
			meta: &metadata{Distro: "deb", Generation: 0, Packages: map[string]pkgPin{
				"fakepkg": {Version: "1:2.0-1", Checksum: hex.EncodeToString(sum[:]), Filename: debFixturePath},
			}}}
		e.mirror = srv.URL + "/debian"
		err := e.fetchUnpackDeb("fakepkg", "1:2.0-1")
		srv.Close()
		if err != nil {
			t.Fatalf("%s: %v", ext, err)
		}
		got, rerr := os.ReadFile(filepath.Join(root, "kod/store/fakepkg/1:2.0-1/etc/hello"))
		if rerr != nil {
			t.Fatalf("%s: store content: %v", ext, rerr)
		}
		if string(got) != "hello-deb\n" {
			t.Errorf("%s: got %q, want hello-deb", ext, got)
		}
	}
}

// TestFetchUnpackDebShaMismatch: wrong bytes on the wire -> sha mismatch
// error naming name+version, and the store is untouched (Review Focus 3).
func TestFetchUnpackDebShaMismatch(t *testing.T) {
	deb := makeDebFixture(t, "gz")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(deb)
	}))
	defer srv.Close()
	root := t.TempDir()
	e := &executor{s: &system{chroot: root}, arch: "amd64",
		meta: &metadata{Distro: "deb", Generation: 0, Packages: map[string]pkgPin{
			"fakepkg": {Version: "1:2.0-1", Checksum: strings.Repeat("0", 64), Filename: debFixturePath},
		}}}
	e.mirror = srv.URL + "/debian"
	err := e.fetchUnpackDeb("fakepkg", "1:2.0-1")
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") ||
		!strings.Contains(err.Error(), "fakepkg") {
		t.Fatalf("want checksum mismatch naming fakepkg, got %v", err)
	}
	if _, serr := os.Stat(filepath.Join(root, "kod/store/fakepkg")); !os.IsNotExist(serr) {
		t.Errorf("sha mismatch must not touch the store: %v", serr)
	}
}

// TestFetchUnpackDebNoFilename: a pin without Filename is a loud error.
func TestFetchUnpackDebNoFilename(t *testing.T) {
	e := &executor{s: &system{chroot: t.TempDir()}, arch: "amd64",
		meta: &metadata{Distro: "deb", Generation: 0, Packages: map[string]pkgPin{
			"fakepkg": {Version: "1:2.0-1", Checksum: "abc"},
		}}}
	e.mirror = "http://deb.invalid/debian"
	err := e.fetchUnpackDeb("fakepkg", "1:2.0-1")
	if err == nil || !strings.Contains(err.Error(), "filename") {
		t.Fatalf("want loud no-filename error, got %v", err)
	}
}

// TestUnpackDebStreamRootDirEntry: real Debian packages built with GNU tar
// carry a "./" root directory entry at the head of data.tar (field-verified
// 2026-12-20: base-passwd 3.6.7 and jq 1.7.1-6+deb13u3 both ship one, and
// both died on the walker's prefix check). The walker must accept the root
// entry as the target root — the caller creates dst before unpacking — the
// synthetic fixtures never carried one, which is why the bug shipped.
func TestUnpackDebStreamRootDirEntry(t *testing.T) {
	var data bytes.Buffer
	tw := tar.NewWriter(&data)
	if err := tw.WriteHeader(&tar.Header{Name: "./", Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
		t.Fatal(err)
	}
	body := []byte("hello-deb\n")
	if err := tw.WriteHeader(&tar.Header{Name: "etc/hello", Mode: 0o644, Size: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	var comp bytes.Buffer
	zw := gzip.NewWriter(&comp)
	if _, err := zw.Write(data.Bytes()); err != nil {
		t.Fatal(err)
	}
	zw.Close()
	var ctl bytes.Buffer
	cw := gzip.NewWriter(&ctl)
	if _, err := cw.Write([]byte("stub")); err != nil {
		t.Fatal(err)
	}
	cw.Close()

	var ar bytes.Buffer
	ar.WriteString("!<arch>\n")
	add := func(name string, payload []byte) {
		fmt.Fprintf(&ar, "%-16s%-12s%-6s%-6s%-8s%-10d`\n", name, "D", "0", "0", "0", len(payload))
		ar.Write(payload)
		if len(payload)%2 == 1 {
			ar.WriteByte('\n') // 2-byte alignment padding
		}
	}
	add("debian-binary", []byte("2.0\n"))
	add("control.tar.gz", ctl.Bytes())
	add("data.tar.gz", comp.Bytes())

	dst := t.TempDir()
	if err := unpackDebStream(bytes.NewReader(ar.Bytes()), dst, "rootdir-test"); err != nil {
		t.Fatalf("unpack with a GNU-tar ./ root entry: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dst, "etc", "hello"))
	if err != nil || string(got) != "hello-deb\n" {
		t.Fatalf("etc/hello = %q, %v", got, err)
	}
}

// TestInstallPackagesDeb: the deb install branch treats the pins as the
// resolved set (debindex closure is authoritative) and fetches through
// fetchUnpackDeb into the store.
func TestInstallPackagesDeb(t *testing.T) {
	deb := makeDebFixture(t, "gz")
	sum := sha256.Sum256(deb)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/debian/"+debFixturePath {
			http.NotFound(w, r)
			return
		}
		w.Write(deb)
	}))
	defer srv.Close()
	root := t.TempDir()
	e := &executor{s: &system{chroot: root}, arch: "amd64",
		meta: &metadata{Distro: "deb", Generation: 0, Packages: map[string]pkgPin{
			"fakepkg": {Version: "1:2.0-1", Checksum: hex.EncodeToString(sum[:]), Filename: debFixturePath},
		}}}
	e.mirror = srv.URL + "/debian"
	if err := e.installPackages(map[string]any{"names": []any{"fakepkg"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "kod/store/fakepkg/1:2.0-1/etc/hello")); err != nil {
		t.Errorf("store content missing: %v", err)
	}
}

// TestRenderSourcesList: the pure sources.list renderer (Task 6).
func TestRenderSourcesList(t *testing.T) {
	if got := renderSourcesList("http://m", "trixie", []string{"main", "contrib"}); got != "deb http://m trixie main contrib\n" {
		t.Fatalf("got %q", got)
	}
}

// TestCmdExecDebSourcesList: a deb configure_repos action through the
// cmdExec funnel writes /etc/apt/sources.list in the root (the plan's
// smoke; TestCmdExecLockGate's harness shape).
func TestCmdExecDebSourcesList(t *testing.T) {
	dir := t.TempDir()
	root := t.TempDir()
	actionsPath := filepath.Join(dir, "actions.json")
	metaPath := filepath.Join(dir, "generation.json")
	if err := os.WriteFile(actionsPath,
		[]byte(`{"schema_version":1,"distro":"deb","actions":[`+
			`{"op":"configure_repos","type":"deb","mirror":"http://deb.example/debian",`+
			`"suite":"trixie","components":["main","contrib"]}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(metaPath,
		[]byte(`{"schema_version":1,"generation":1,"distro":"deb"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := cmdExec([]string{"-actions", actionsPath, "-metadata", metaPath, "-root", root}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(root, "etc/apt/sources.list"))
	if err != nil || string(b) != "deb http://deb.example/debian trixie main contrib\n" {
		t.Fatalf("sources.list: %v %q", err, b)
	}
}

// TestDebSnapshotURL: the snapshot rung is derived from the lock's archive
// date — YYYY-MM-DD becomes a YYYYMMDDT000000Z directory under the
// test-overridable debSnapshotBase. Unparseable or empty dates yield no
// rung (the live mirror stays the only source).
func TestDebSnapshotURL(t *testing.T) {
	old := debSnapshotBase
	debSnapshotBase = "https://snapshot.test/archive/debian"
	t.Cleanup(func() { debSnapshotBase = old })

	got, ok := debSnapshotURL("2026-06-15", "pool/main/k/kodos_1.0_amd64.deb")
	want := "https://snapshot.test/archive/debian/20260615T000000Z/pool/main/k/kodos_1.0_amd64.deb"
	if !ok || got != want {
		t.Fatalf("debSnapshotURL = %q, %v; want %q, true", got, ok, want)
	}
	if _, ok := debSnapshotURL("not-a-date", "x.deb"); ok {
		t.Error("unparseable date must yield no rung")
	}
	if _, ok := debSnapshotURL("", "x.deb"); ok {
		t.Error("empty date must yield no rung")
	}
}

// TestFetchUnpackDebTmpLeak: a checksum-valid but corrupt .deb (bad ar
// magic) must fail unpack leaving NO .kodos-tmp scratch behind — the
// structural os.Remove defer has to cover every error path, including the
// rf.Open one that predates the manual-remove discipline.
func TestFetchUnpackDebTmpLeak(t *testing.T) {
	body := []byte("not an ar archive — but the pin's checksum matches it\n")
	sum := sha256.Sum256(body)
	const poolPath = "pool/main/k/ktest-leak_1.0_amd64.deb"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/debian/"+poolPath {
			http.NotFound(w, r)
			return
		}
		w.Write(body)
	}))
	defer srv.Close()
	root := t.TempDir()
	e := &executor{s: &system{chroot: root}, arch: "amd64",
		meta: &metadata{Distro: "deb", Generation: 0, Packages: map[string]pkgPin{
			"ktest-leak": {Version: "1.0", Checksum: hex.EncodeToString(sum[:]), Filename: poolPath},
		}}}
	e.mirror = srv.URL + "/debian"
	if err := e.fetchUnpackDeb("ktest-leak", "1.0"); err == nil {
		t.Fatal("corrupt .deb must fail fetch/unpack")
	}
	ents, rerr := os.ReadDir(e.s.cache())
	if rerr != nil {
		t.Fatalf("cache dir: %v", rerr)
	}
	for _, ent := range ents {
		if strings.HasSuffix(ent.Name(), ".kodos-tmp") {
			t.Errorf("scratch file left behind: %s", ent.Name())
		}
	}

	// checksum mismatch: hard fail, tmp gone
	pin := e.meta.Packages["ktest-leak"]
	pin.Checksum = strings.Repeat("0", 64)
	e.meta.Packages["ktest-leak"] = pin
	if err := e.fetchUnpackDeb("ktest-leak", "1.0"); err == nil {
		t.Fatal("want checksum hard fail")
	}
	ents, rerr = os.ReadDir(e.s.cache())
	if rerr != nil {
		t.Fatalf("cache dir: %v", rerr)
	}
	for _, ent := range ents {
		if strings.HasSuffix(ent.Name(), ".kodos-tmp") {
			t.Errorf("scratch file left behind: %s", ent.Name())
		}
	}
}

// TestParseArSizeCap: a corrupt/hostile ar header claiming a size beyond
// the cap — or negative — must die with a clean "out of range" error
// instead of a giant allocation or a makeslice panic.
func TestParseArSizeCap(t *testing.T) {
	arHeader := func(size string) string {
		return fmt.Sprintf("%-16s%-12s%-6s%-6s%-8s%-10s`\n",
			"debian-binary", "0", "0", "0", "100644", size)
	}
	for _, tc := range []struct{ size, want string }{
		{"9999999999", "out of range"}, // > 1 GiB cap
		{"-5", "out of range"},         // negative: make([]byte, -5) would panic
	} {
		buf := []byte("!<arch>\n" + arHeader(tc.size))
		_, err := parseAr(bytes.NewReader(buf))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("size %q: want error %q, got %v", tc.size, tc.want, err)
		}
	}
}
