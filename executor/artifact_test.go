package main

import (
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
