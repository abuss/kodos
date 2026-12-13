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
	os.Remove(filepath.Join(storeDir, name)) // only succeeds when empty
}

// fetchArtifact stages one artifact into the store at
// <storeDir>/<name>/<version>/usr/bin/<name>, mode 0755. A real existing
// entry is a store hit: never refetched, even if the source changed
// underneath (force = delete the store entry, the documented AUR escape).
// The bytes are streamed through sha256 and verified BEFORE landing; any
// failure removes the partial entry — mismatch or unreachable src is a
// hard error naming name and src, never apply-continue.
func fetchArtifact(storeDir, name, version, src, sha256hex string) error {
	entry := filepath.Join(storeDir, name, version)
	if isRealDir(entry) {
		return nil
	}
	final := filepath.Join(entry, "usr", "bin", name)

	var rc io.ReadCloser
	switch {
	case strings.HasPrefix(src, "http://"), strings.HasPrefix(src, "https://"):
		resp, err := getRetry(httpsClient(60*time.Second), src)
		if err != nil {
			return fmt.Errorf("artifact %s: %s: %w", name, src, err)
		}
		if resp.StatusCode != 200 {
			resp.Body.Close()
			return fmt.Errorf("artifact %s: %s: HTTP %d", name, src, resp.StatusCode)
		}
		rc = resp.Body
	default:
		f, err := os.Open(src)
		if err != nil {
			return fmt.Errorf("artifact %s: %s: %w", name, src, err)
		}
		rc = f
	}
	defer rc.Close()

	tmp := filepath.Join(entry, "usr", "bin", "."+name+".tmp")
	if err := os.MkdirAll(filepath.Dir(tmp), 0o755); err != nil {
		cleanupArtifact(storeDir, name, entry)
		return fmt.Errorf("artifact %s: %w", name, err)
	}
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		cleanupArtifact(storeDir, name, entry)
		return fmt.Errorf("artifact %s: %w", name, err)
	}
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(f, h), rc); err != nil {
		f.Close()
		cleanupArtifact(storeDir, name, entry)
		return fmt.Errorf("artifact %s: %s: read: %w", name, src, err)
	}
	if err := f.Close(); err != nil {
		cleanupArtifact(storeDir, name, entry)
		return fmt.Errorf("artifact %s: %w", name, err)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(got, sha256hex) {
		cleanupArtifact(storeDir, name, entry)
		return fmt.Errorf("artifact %s: sha256 mismatch for %s: got %s, config pins %s",
			name, src, got, sha256hex)
	}
	if err := os.Rename(tmp, final); err != nil {
		cleanupArtifact(storeDir, name, entry)
		return fmt.Errorf("artifact %s: %w", name, err)
	}
	if err := os.Chmod(final, 0o755); err != nil {
		cleanupArtifact(storeDir, name, entry)
		return fmt.Errorf("artifact %s: %w", name, err)
	}
	return nil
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
		name, src, sha := field(m, "name"), field(m, "src"), field(m, "sha256")
		if name == "" || src == "" || sha == "" {
			return fmt.Errorf("install_artifacts: name/src/sha256 required, got %q %q %q", name, src, sha)
		}
		if pin, pinned := e.meta.Packages[name]; pinned && pin.Repo != "artifact" {
			return fmt.Errorf("install_artifacts: %s is already pinned from repo %q version %s: "+
				"the artifact stanza collides (rename one)", name, pin.Repo, pin.Version)
		}
		ver := artifactVersion(field(m, "version"), sha)
		if err := fetchArtifact(e.s.store(), name, ver, src, sha); err != nil {
			return err
		}
		if e.meta.Packages == nil {
			e.meta.Packages = map[string]pkgPin{}
		}
		e.meta.Packages[name] = pkgPin{Version: ver, Checksum: sha, Repo: "artifact"}
		if e.resolved != nil {
			e.resolved[name] = ver
		}
		fmt.Printf("artifact %s %s (user-vouched, sha256-pinned)\n", name, ver)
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
		base, r.Owner, r.Repo, r.Tag, r.Asset)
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
		out, err := os.OpenFile(dest, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
		if err != nil {
			return fmt.Errorf("artifact: %w", err)
		}
		if _, err := io.Copy(out, tr); err != nil {
			out.Close()
			return fmt.Errorf("artifact: %s: extract %s: %w", archive, hdr.Name, err)
		}
		if err := out.Close(); err != nil {
			return fmt.Errorf("artifact: %w", err)
		}
		return os.Chmod(dest, 0o755)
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
