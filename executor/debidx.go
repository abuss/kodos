package main

// debidx.go — Go side of the deb backend: bytes only (fetch, verify,
// unpack); parsing and closure live in executor/lua/debindex.lua.

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz"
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

// debSnapshotBase is the snapshot.debian.org archive root — the replay rung
// for pins a rolling mirror has rotated out of pool/. Overridable in tests
// (same precedent as archArchiveBase).
var debSnapshotBase = "https://snapshot.debian.org/archive/debian"

// debSnapshotURL builds the snapshot.debian.org rung for a lock-pinned
// file: the lock's archive date becomes a YYYYMMDDT000000Z directory.
// Unparseable or empty dates yield no rung (ok=false) — defensive; the lock
// loader validates archive_date, so a bad date means live-only.
func debSnapshotURL(replayDate, filename string) (string, bool) {
	d, err := time.Parse("2006-01-02", replayDate)
	if err != nil {
		return "", false
	}
	return fmt.Sprintf("%s/%s/%s", strings.TrimRight(debSnapshotBase, "/"),
		d.Format("20060102T150405Z"), filename), true
}

// fetchUnpackDeb: the pin's Filename+Checksum are the contract — candidate
// rungs, live mirror first, then (only when the lock carries a replay date)
// the snapshot.debian.org rung for that date. The download is sha256-verified
// BEFORE any store mutation; a checksum mismatch is a hard failure (wrong
// bytes never fall through to another source); a non-200 (rotated-out pin,
// snapshot throttle) moves to the next rung; the final error names name,
// version and every tried URL. The epoch filename's raw ':' stays raw —
// legal in URL paths, no re-encoding.
func (e *executor) fetchUnpackDeb(name, version string) error {
	pin, ok := e.meta.Packages[name]
	if !ok || pin.Filename == "" || pin.Checksum == "" {
		return fmt.Errorf("deb fetch %s-%s: no filename/checksum pin", name, version)
	}
	urls := []string{strings.TrimSuffix(e.mirror, "/") + "/" + pin.Filename}
	if e.replayDate != "" {
		if u, ok := debSnapshotURL(e.replayDate, pin.Filename); ok {
			urls = append(urls, u)
		}
	}
	client := httpsClient(pkgFetchTimeout())
	// One deterministic scratch path for every rung; the single deferred
	// remove covers this and every future error path structurally (the
	// rf.Open path once leaked — Review Minor).
	tmp := filepath.Join(e.s.cache(), name+"-"+version+".deb.kodos-tmp")
	defer os.Remove(tmp)
	var lastErr error
	var tried []string
	for _, url := range urls {
		tried = append(tried, url)
		// one retry per URL for transport flakes only; a 404 stays loud.
		resp, err := getRetry(client, url)
		if err != nil {
			lastErr = fmt.Errorf("%s: %w", url, err)
			continue
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			lastErr = fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
			continue
		}
		os.MkdirAll(e.s.cache(), 0o755)
		f, err := os.Create(tmp)
		if err != nil {
			resp.Body.Close()
			return err
		}
		_, err = io.Copy(f, resp.Body)
		resp.Body.Close()
		f.Close()
		if err != nil {
			lastErr = fmt.Errorf("%s: download: %w", url, err)
			continue
		}
		if err := verifySha256(tmp, pin.Checksum); err != nil {
			// wrong bytes never fall through to another source
			return fmt.Errorf("deb fetch %s-%s: %w", name, version, err)
		}
		dst := filepath.Join(e.s.store(), name, version)
		os.RemoveAll(dst) // re-runs must not inherit half-extracted state
		if err := os.MkdirAll(dst, 0o755); err != nil {
			return err
		}
		rf, err := os.Open(tmp)
		if err != nil {
			return err
		}
		err = unpackDebStream(rf, dst, name)
		rf.Close()
		if err != nil {
			// never leave a half-extracted entry warm: the next apply
			// must re-fetch, not stamp a truncated tree (same rule as arch, M4).
			os.RemoveAll(dst)
			return err
		}
		return nil
	}
	return fmt.Errorf("deb fetch %s-%s: %w (tried: %s)", name, version, lastErr, strings.Join(tried, ", "))
}

// arEntry is one ar member: name + raw payload bytes.
type arEntry struct {
	name string
	body []byte
}

// maxArEntrySize: the largest .deb member we'll buffer — real members are
// well under 500 MB; a corrupt/hostile header claiming more (or a negative
// size that would panic make([]byte)) dies here instead.
const maxArEntrySize = 1 << 30

// parseAr reads an ar archive (the .deb container): the "!<arch>\n" magic
// then 60-byte fixed headers — name(16) date(12) uid(6) gid(6) mode(8)
// size(10) magic(2 = "`\n") — payloads followed by one alignment pad byte
// when their size is odd. deb member names are always <= 15 chars, so GNU
// ar's "#1/NN" offset scheme never appears in a .deb.
func parseAr(r io.Reader) ([]arEntry, error) {
	magic := make([]byte, 8)
	if _, err := io.ReadFull(r, magic); err != nil {
		return nil, fmt.Errorf("ar: bad magic: %w", err)
	}
	if string(magic) != "!<arch>\n" {
		return nil, fmt.Errorf("ar: bad magic %q", magic)
	}
	var out []arEntry
	for {
		hdr := make([]byte, 60)
		if _, err := io.ReadFull(r, hdr); err != nil {
			if err == io.EOF {
				break // clean end of archive
			}
			return nil, fmt.Errorf("ar: header: %w", err)
		}
		name := strings.TrimRight(string(hdr[0:16]), " ")
		size, err := parseArInt(hdr[48:58])
		if err != nil {
			return nil, fmt.Errorf("ar: member %s: %w", name, err)
		}
		if size < 0 || size > maxArEntrySize {
			return nil, fmt.Errorf("ar: member %s: size %d out of range (cap %d)", name, size, maxArEntrySize)
		}
		if string(hdr[58:60]) != "`\n" {
			return nil, fmt.Errorf("ar: member %s: bad header magic", name)
		}
		body := make([]byte, size)
		if _, err := io.ReadFull(r, body); err != nil {
			return nil, fmt.Errorf("ar: member %s: payload: %w", name, err)
		}
		if size%2 == 1 {
			io.ReadFull(r, make([]byte, 1)) // alignment pad
		}
		out = append(out, arEntry{name: name, body: body})
	}
	return out, nil
}

func parseArInt(b []byte) (int64, error) {
	n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("bad size %q: %w", string(b), err)
	}
	return n, nil
}

// unpackDebStream extracts a .deb's data.tar.* member into dst: debian-binary
// and control.tar.* are metadata and skipped; the data member is sniffed by
// magic (gz/xz/zst) and unpacked with the same tar walker apk and arch use.
func unpackDebStream(r io.Reader, dst, name string) error {
	entries, err := parseAr(r)
	if err != nil {
		return fmt.Errorf("deb %s: %w", name, err)
	}
	for _, en := range entries {
		if !strings.HasPrefix(en.name, "data.tar") {
			continue
		}
		var dec io.Reader
		switch {
		case bytes.HasPrefix(en.body, []byte{0x1f, 0x8b}): // gzip
			zr, err := gzip.NewReader(bytes.NewReader(en.body))
			if err != nil {
				return fmt.Errorf("deb %s: data.tar: %w", name, err)
			}
			defer zr.Close()
			dec = zr
		case bytes.HasPrefix(en.body, []byte{0xfd, 0x37, 0x7a, 0x58, 0x5a, 0x00}): // xz
			xr, xerr := xz.NewReader(bytes.NewReader(en.body))
			if xerr != nil {
				return fmt.Errorf("deb %s: data.tar: %w", name, xerr)
			}
			dec = xr
		case bytes.HasPrefix(en.body, []byte{0x28, 0xb5, 0x2f, 0xfd}): // zstd
			zd, err := zstd.NewReader(bytes.NewReader(en.body))
			if err != nil {
				return fmt.Errorf("deb %s: data.tar: %w", name, err)
			}
			defer zd.Close()
			dec = zd
		default:
			m := en.body
			if len(m) > 6 {
				m = m[:6]
			}
			return fmt.Errorf("deb %s: data.tar.%s: unknown compression magic % x", name, en.name, m)
		}
		return unpackTarStream(dec, dst, name)
	}
	return fmt.Errorf("deb %s: no data.tar.* member", name)
}
