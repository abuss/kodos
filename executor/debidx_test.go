package main

import (
	"bytes"
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
