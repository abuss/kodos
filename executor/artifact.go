// artifact.go — #105: user-vouched sha256-pinned local/URL binaries staged
// like packages (see spec; zero provenance: the config's sha IS the contract).
package main

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// artifactVersion is the store/pin version key: the declared label if any,
// else derived from the pin itself — the sha IS the version (#105).
func artifactVersion(version, sha256hex string) string {
	if version != "" {
		return version
	}
	return "sha-" + sha256hex[:12]
}

// cleanupArtifact deletes the partial version entry, then the name dir if it
// went empty — sibling versions of the same name stay untouched.
func cleanupArtifact(storeDir, name, entry string) {
	os.RemoveAll(entry)
	os.Remove(entry + ".pin-sha")
	os.Remove(filepath.Join(storeDir, name)) // only succeeds when empty
}

// maxArtifactBytes caps one streamed artifact: the tar.gz entry guard is
// relative (100x the archive), so raw downloads need an absolute floor —
// no legitimate tool is multiple GiB, and the sha check only runs after
// the full stream lands.
const maxArtifactBytes = 10 << 30

// copyLimited streams src to dst with a hard cap of limit bytes: the dest
// never grows past limit, even to discover the excess.
func copyLimited(dst io.Writer, src io.Reader, limit int64) (int64, error) {
	n, err := io.Copy(dst, io.LimitReader(src, limit))
	if err != nil {
		return n, err
	}
	if extra, _ := io.Copy(io.Discard, io.LimitReader(src, 1)); extra > 0 {
		return limit, fmt.Errorf("stream exceeds %d-byte cap", limit)
	}
	return n, nil
}

// fetchArtifact stages one artifact into the store at
// <storeDir>/<name>/<version>/usr/bin/<name>, mode 0755. A real existing
// entry is a store hit: never refetched, even if the source changed
// underneath (force = delete the store entry, the documented AUR escape).
// The bytes are streamed through sha256 and verified BEFORE landing; any
// failure removes the partial entry — mismatch or unreachable src is a
// hard error naming name and src, never apply-continue. It returns the
// sha256 of the fetched bytes; sha256hex "" skips the check (opt-in
// latest, #104 — the computed sha becomes the pin). #104: a src ending in
// .tar.gz/.tgz verifies the ARCHIVE bytes, then extracts entryPath (or the
// root entry named name) into the store contract path.
func fetchArtifact(storeDir, name, version, src, sha256hex, entryPath string) (string, error) {
	entry := filepath.Join(storeDir, name, version)
	if isRealDir(entry) {
		return "", nil
	}
	final := filepath.Join(entry, "usr", "bin", name)
	// Resolve local symlinks up front: errors then name the file actually
	// read, and archive detection sees the real suffix.
	if !strings.HasPrefix(src, "http://") && !strings.HasPrefix(src, "https://") {
		if resolved, err := filepath.EvalSymlinks(src); err == nil {
			src = resolved
		}
	}
	// path is only meaningful for tar.gz sources: pairing it with a raw
	// src means the author expected extraction — error, never ignore.
	archive := isTarGZ(src)
	if entryPath != "" && !archive {
		return "", fmt.Errorf("artifact %s: path given but %s is not a tar.gz", name, src)
	}

	var rc io.ReadCloser
	switch {
	case strings.HasPrefix(src, "http://"), strings.HasPrefix(src, "https://"):
		resp, err := getRetry(httpsClient(60*time.Second), src)
		if err != nil {
			return "", fmt.Errorf("artifact %s: %s: %w", name, src, err)
		}
		if resp.StatusCode != 200 {
			resp.Body.Close()
			return "", fmt.Errorf("artifact %s: %s: HTTP %d", name, src, resp.StatusCode)
		}
		rc = resp.Body
	default:
		f, err := os.Open(src)
		if err != nil {
			return "", fmt.Errorf("artifact %s: %s: %w", name, src, err)
		}
		rc = f
	}
	defer rc.Close()

	// raw sources stream straight to the final path; archives land in a
	// sibling tmp and are extracted, so a bad tarball never masquerades
	// as a stored binary.
	tmp := filepath.Join(entry, "usr", "bin", "."+name+".tmp")
	if archive {
		tmp = filepath.Join(entry, "."+name+".archive.tmp")
	}
	if err := os.MkdirAll(filepath.Dir(tmp), 0o755); err != nil {
		cleanupArtifact(storeDir, name, entry)
		return "", fmt.Errorf("artifact %s: %w", name, err)
	}
	if archive {
		if err := os.MkdirAll(filepath.Dir(final), 0o755); err != nil {
			cleanupArtifact(storeDir, name, entry)
			return "", fmt.Errorf("artifact %s: %w", name, err)
		}
	}
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		cleanupArtifact(storeDir, name, entry)
		return "", fmt.Errorf("artifact %s: %w", name, err)
	}
	h := sha256.New()
	if _, err := copyLimited(io.MultiWriter(f, h), rc, maxArtifactBytes); err != nil {
		f.Close()
		cleanupArtifact(storeDir, name, entry)
		return "", fmt.Errorf("artifact %s: %s: read: %w", name, src, err)
	}
	if err := f.Close(); err != nil {
		cleanupArtifact(storeDir, name, entry)
		return "", fmt.Errorf("artifact %s: %w", name, err)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if sha256hex != "" && !strings.EqualFold(got, sha256hex) {
		cleanupArtifact(storeDir, name, entry)
		return "", fmt.Errorf("artifact %s: sha256 mismatch for %s: got %s, config pins %s",
			name, src, got, sha256hex)
	}
	if archive {
		if err := extractTarGZ(tmp, final, name, entryPath); err != nil {
			cleanupArtifact(storeDir, name, entry)
			return "", err
		}
		if err := os.Remove(tmp); err != nil {
			cleanupArtifact(storeDir, name, entry)
			return "", fmt.Errorf("artifact %s: %w", name, err)
		}
		return got, nil
	}
	if err := os.Rename(tmp, final); err != nil {
		cleanupArtifact(storeDir, name, entry)
		return "", fmt.Errorf("artifact %s: %w", name, err)
	}
	if err := os.Chmod(final, 0o755); err != nil {
		cleanupArtifact(storeDir, name, entry)
		return "", fmt.Errorf("artifact %s: %w", name, err)
	}
	return got, nil
}

// fetchLatestTag resolves the newest release tag of owner/repo through the
// GitHub API (KODOS_GITHUB_API seam, also the GHES knob).
func fetchLatestTag(client *http.Client, apiBase, owner, repo string) (string, error) {
	apiURL := fmt.Sprintf("%s/repos/%s/%s/releases/latest", apiBase, url.PathEscape(owner), url.PathEscape(repo))
	resp, err := getRetry(client, apiURL)
	if err != nil {
		return "", fmt.Errorf("artifact release %s/%s: %w", owner, repo, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("artifact release %s/%s: releases/latest: HTTP %d", owner, repo, resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("artifact release %s/%s: releases/latest: read: %w", owner, repo, err)
	}
	tag, err := parseLatestRelease(body)
	if err != nil {
		return "", fmt.Errorf("artifact release %s/%s: %w", owner, repo, err)
	}
	return tag, nil
}

// stageArtifact stages one decoded artifacts stanza into storeDir and
// returns its pin: Repo "github" for release stanzas, "artifact" for raw
// src. Release tag absent = opt-in latest: resolved now, loudly marked
// UNPINNED (no #103 lock roll yet). label: declared version, else tag.
func stageArtifact(storeDir string, a artifactSpec) (pkgPin, error) {
	src, sha, label, repo := a.Src, a.Sha256, a.Version, "artifact"
	if a.Release != nil {
		rel := *a.Release // local copy: never mutate the caller's spec
		repo = "github"
		base := os.Getenv("KODOS_GITHUB_BASE")
		if base == "" {
			base = "https://github.com"
		}
		if rel.Tag == "" {
			apiBase := os.Getenv("KODOS_GITHUB_API")
			if apiBase == "" {
				apiBase = "https://api.github.com"
			}
			tag, err := fetchLatestTag(httpsClient(60*time.Second), apiBase, rel.Owner, rel.Repo)
			if err != nil {
				return pkgPin{}, err
			}
			rel.Tag = tag
			fmt.Printf("WARNING: artifact %s @ %s is UNPINNED: no #103 lock roll; delete the store entry to re-fetch\n", a.Name, tag)
		}
		src = releaseAssetURL(rel, base)
		if label == "" {
			label = rel.Tag
		}
	}
	ver := artifactVersion(label, sha)
	// The archive sha actually verified is recorded beside the store entry:
	// re-pinning a different sha under the same version key is a hard error,
	// never old bytes stamped with a fresh pin.
	entry := filepath.Join(storeDir, a.Name, ver)
	pinSHA := entry + ".pin-sha"
	if isRealDir(entry) {
		if b, err := os.ReadFile(pinSHA); err == nil {
			stored := strings.TrimSpace(string(b))
			if sha != "" && !strings.EqualFold(stored, sha) {
				return pkgPin{}, fmt.Errorf("artifact %s @ %s: config now pins %s but the store holds %s: delete the store entry to re-fetch",
					a.Name, ver, sha, stored)
			}
			if sha == "" {
				sha = stored // opt-in re-apply: keep the verified checksum honest
			}
		}
	}
	got, err := fetchArtifact(storeDir, a.Name, ver, src, sha, a.Path)
	if err != nil {
		return pkgPin{}, err
	}
	if got != "" {
		if err := os.WriteFile(pinSHA, []byte(got), 0o644); err != nil {
			return pkgPin{}, fmt.Errorf("artifact %s: record verified sha: %w", a.Name, err)
		}
	}
	if sha == "" {
		sha = got // opt-in: the fetched bytes' sha becomes the pin
	}
	return pkgPin{Version: ver, Checksum: sha, Repo: repo}, nil
}

// parseGitRepo splits a git.stanza repo field ("github:owner/repo") into
// owner and repo. The host is named explicitly in the config; only github
// exists for now (validate.lua says the same thing to users).
func parseGitRepo(s string) (owner, repo string, err error) {
	scheme, rest, ok := strings.Cut(s, ":")
	if !ok || scheme == "" {
		return "", "", fmt.Errorf("git.repo: missing host prefix (use github:owner/repo)")
	}
	if scheme != "github" {
		return "", "", fmt.Errorf("git.repo: unsupported host %q: only github for now", scheme)
	}
	if owner, repo, ok = strings.Cut(rest, "/"); !ok || owner == "" || repo == "" {
		return "", "", fmt.Errorf("git.repo: malformed %q (want github:owner/repo)", s)
	}
	return owner, repo, nil
}

// artifactSpecFrom decodes one install_artifacts payload map. The pairing
// guards mirror validate.lua's check_artifacts: defense in depth, the Lua
// gate is what users actually see.
func artifactSpecFrom(m map[string]any) (artifactSpec, error) {
	a := artifactSpec{Name: field(m, "name"), Version: field(m, "version"),
		Src: field(m, "src"), Sha256: field(m, "sha256"), Path: field(m, "path")}
	if rm, ok := m["git"].(map[string]any); ok {
		owner, repo, perr := parseGitRepo(field(rm, "repo"))
		if perr != nil {
			return a, fmt.Errorf("install_artifacts: %s: %v", a.Name, perr)
		}
		a.Release = &artifactRelease{Owner: owner, Repo: repo,
			Tag: field(rm, "tag"), Asset: field(rm, "asset")}
	}
	switch {
	case a.Name == "":
		return a, fmt.Errorf("install_artifacts: name required")
	case a.Release != nil && a.Src != "":
		return a, fmt.Errorf("install_artifacts: %s: exactly one of src or git is required", a.Name)
	case a.Release != nil:
		if (a.Release.Tag == "") != (a.Sha256 == "") {
			return a, fmt.Errorf("install_artifacts: %s: git tag and sha256 must both be present (pinned) or both absent (opt-in latest)", a.Name)
		}
		if a.Release.Asset == "" {
			return a, fmt.Errorf("install_artifacts: %s: git asset required", a.Name)
		}
	case a.Src == "" || a.Sha256 == "":
		return a, fmt.Errorf("install_artifacts: name/src/sha256 required, got %q %q %q", a.Name, a.Src, a.Sha256)
	}
	return a, nil
}

// installArtifacts is the system-stream handler for install_artifacts (rank
// 8, beside install_aur_packages). Like pinAur it stamps BOTH meta.Packages
// and the live resolved closure — createGeneration's set comes from
// resolved, so this is what makes artifact bytes generation content.
// Unlike pinAur's silent guard, a name collision with a real pin is a hard
// error: last-write-wins would drop one of the two pins.
func (e *executor) installArtifacts(act map[string]any) error {
	list, _ := act["artifacts"].([]any)
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		a, err := artifactSpecFrom(m)
		if err != nil {
			return err
		}
		name := a.Name
		// "artifact"/"github" pins are this handler's own provenance badges:
		// only real repo pins collide.
		if pin, pinned := e.meta.Packages[name]; pinned && pin.Repo != "artifact" && pin.Repo != "github" {
			return fmt.Errorf("install_artifacts: %s is already pinned from repo %q version %s: "+
				"the artifact stanza collides (rename one)", name, pin.Repo, pin.Version)
		}
		// #103: a locked re-apply pre-populates meta.Packages from the lock.
		// Own-badge pin + store entry present -> the lock IS the resolution:
		// stamp it, skip fetch and the UNPINNED warning entirely.
		if pin, locked := e.meta.Packages[name]; locked &&
			(pin.Repo == "artifact" || pin.Repo == "github") &&
			isRealDir(filepath.Join(e.s.store(), name, pin.Version)) {
			if e.resolved != nil {
				e.resolved[name] = pin.Version
			}
			fmt.Printf("artifact %s %s (user-vouched, sha256-pinned)\n", name, pin.Version)
			continue
		}
		pin, err := stageArtifact(e.s.store(), a)
		if err != nil {
			return err
		}
		if e.meta.Packages == nil {
			e.meta.Packages = map[string]pkgPin{}
		}
		e.meta.Packages[name] = pin
		if e.resolved != nil {
			e.resolved[name] = pin.Version
		}
		fmt.Printf("artifact %s %s (user-vouched, sha256-pinned)\n", name, pin.Version)
	}
	return nil
}

// ---- #104: GitHub release stanzas: URL building, tar.gz staging, latest ----

// artifactRelease names a GitHub release asset instead of a raw src URL.
type artifactRelease struct {
	Owner, Repo, Tag, Asset string
}

// artifactSpec is one artifacts stanza after payload decode: exactly one of
// Src/Release is set; with Release, Tag+Sha256 pair or both stay absent
// (opt-in latest, resolved at apply time).
type artifactSpec struct {
	Name, Version, Src, Sha256, Path string
	Release                          *artifactRelease
}

func releaseAssetURL(r artifactRelease, base string) string {
	return fmt.Sprintf("%s/%s/%s/releases/download/%s/%s",
		base, url.PathEscape(r.Owner), url.PathEscape(r.Repo),
		url.PathEscape(r.Tag), url.PathEscape(r.Asset))
}

// isTarGZ: the extension IS the format (spec: no format field).
func isTarGZ(path string) bool {
	p := strings.ToLower(path)
	return strings.HasSuffix(p, ".tar.gz") || strings.HasSuffix(p, ".tgz")
}

// extractTarGZ extracts one regular-file entry from archive to dest. entry
// names it exactly; empty entry means the root entry named <name>. Tar names
// are compared with any leading "./" stripped.
func extractTarGZ(archive, dest, name, entry string) error {
	f, err := os.Open(archive)
	if err != nil {
		return fmt.Errorf("artifact: %s: %w", archive, err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("artifact: %s: gzip: %w", archive, err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	want := strings.TrimPrefix(entry, "./")
	if entry == "" {
		want = name
	}
	archiveSize := int64(0)
	if fi, err := f.Stat(); err == nil {
		archiveSize = fi.Size()
	}
	var names []string
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("artifact: %s: tar: %w", archive, err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		names = append(names, hdr.Name)
		if strings.TrimPrefix(hdr.Name, "./") != want {
			continue
		}
		// zip-bomb floor (ponytail ratio, not quota machinery): a legitimate
		// compressed binary stays under ~10x the archive; a claimed 100MB
		// entry in a 150-byte download does not.
		if hdr.Size > 100*archiveSize {
			return fmt.Errorf("artifact: %s: entry %s claims %d bytes against a %d-byte archive",
				archive, hdr.Name, hdr.Size, archiveSize)
		}
		// Land atomically: an interrupted extraction must never leave a
		// truncated file that the next apply reads as a store hit.
		tmpDest := dest + ".extract.tmp"
		out, err := os.OpenFile(tmpDest, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
		if err != nil {
			return fmt.Errorf("artifact: %w", err)
		}
		if _, err := io.Copy(out, tr); err != nil {
			out.Close()
			os.Remove(tmpDest)
			return fmt.Errorf("artifact: %s: extract %s: %w", archive, hdr.Name, err)
		}
		if err := out.Close(); err != nil {
			os.Remove(tmpDest)
			return fmt.Errorf("artifact: %w", err)
		}
		if err := os.Chmod(tmpDest, 0o755); err != nil {
			os.Remove(tmpDest)
			return fmt.Errorf("artifact: %w", err)
		}
		return os.Rename(tmpDest, dest)
	}
	return fmt.Errorf("artifact: no executable entry %q in %s (contents: %s; point path = ... at one)",
		want, archive, strings.Join(names, ", "))
}

// parseLatestRelease picks tag_name out of a /releases/latest API body.
func parseLatestRelease(body []byte) (string, error) {
	var v struct {
		TagName string `json:"tag_name"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return "", fmt.Errorf("releases/latest: %w", err)
	}
	if v.TagName == "" {
		return "", fmt.Errorf("releases/latest: no tag_name in response")
	}
	return v.TagName, nil
}
