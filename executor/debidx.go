package main

// debidx.go — Go side of the deb backend: bytes only (fetch, verify,
// unpack); parsing and closure live in executor/lua/debindex.lua.

import (
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// fetchDebIndexes fetches <mirror>/dists/<suite>/<component>/binary-amd64/
// Packages.gz for every component, gunzips each to <tmp>/Packages-<component>
// (plain text — lockfile.lua consumes it directly) and returns the paths in
// component order. Fails naming the exact URL on 404/short-read; a truncated
// gzip body is an error, never a short index. Components are NOT re-defaulted
// here: generate.lua applies the backend default upstream.
func fetchDebIndexes(mirror, suite string, components []string, tmp string) ([]string, error) {
	client := &http.Client{Timeout: 2 * time.Minute}
	var out []string
	for _, comp := range components {
		url := fmt.Sprintf("%s/dists/%s/%s/binary-amd64/Packages.gz", mirror, suite, comp)
		resp, err := getRetry(client, url)
		if err != nil {
			return nil, fmt.Errorf("fetch index %s: %w", url, err)
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return nil, fmt.Errorf("fetch index %s: HTTP %d", url, resp.StatusCode)
		}
		dst := filepath.Join(tmp, "Packages-"+comp)
		err = gunzipTo(resp.Body, dst)
		resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("fetch index %s: %w", url, err)
		}
		out = append(out, dst)
	}
	return out, nil
}

// gunzipTo writes the gzip-decoded body to dst. A truncated body surfaces
// as an error (io.ErrUnexpectedEOF), never a partial file that reads clean.
func gunzipTo(r io.Reader, dst string) error {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	defer zr.Close()
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, zr); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
