package main

import (
	"archive/tar"
	"bytes"
	"io"
	"os"
	"testing"

	"github.com/klauspost/compress/zstd"
)

// tzstMember is one file inside a zstd-compressed tar fixture.
type tzstMember struct {
	name    string
	mode    int64
	content string
}

// tzstFixture builds a zstd-compressed tar archive in memory.
func tzstFixture(t *testing.T, members ...tzstMember) []byte {
	t.Helper()
	var raw bytes.Buffer
	zw, err := zstd.NewWriter(&raw)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(zw)
	for _, m := range members {
		if err := tw.WriteHeader(&tar.Header{Name: m.name, Mode: m.mode,
			Size: int64(len(m.content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, m.content); err != nil {
			t.Fatal(err)
		}
	}
	tw.Close()
	zw.Close()
	return raw.Bytes()
}

// writeTzstArtifact writes a tzstFixture to path.
func writeTzstArtifact(t *testing.T, path string, members ...tzstMember) {
	t.Helper()
	if err := os.WriteFile(path, tzstFixture(t, members...), 0o644); err != nil {
		t.Fatal(err)
	}
}
