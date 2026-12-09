package main

import (
	"strings"
	"testing"
	"time"
)

// `kodos version` must self-identify on sticks/targets where the binary
// cannot be eyeballed against the repo: revision + build (commit) time.
func TestVersionString(t *testing.T) {
	v := versionString()
	for _, want := range []string{"kodos ", "built from ", "go1"} {
		if !strings.Contains(v, want) {
			t.Fatalf("version %q missing %q", v, want)
		}
	}
}

// The Go-embedded vcs.time stamp is UTC ("...Z"); render it in the
// machine's zone with an explicit offset, never ambiguous. Values that
// aren't RFC3339 ("unknown", odd toolchains) pass through untouched.
func TestLocalZoneStamp(t *testing.T) {
	old := time.Local
	defer func() { time.Local = old }()
	loc, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Skip("tzdata missing:", err)
	}
	time.Local = loc
	if got := localZoneStamp("2026-12-09T05:04:16Z"); got != "2026-12-09T14:04:16+09:00" {
		t.Fatalf("localZoneStamp = %q, want the same instant in +09:00", got)
	}
	if got := localZoneStamp("unknown"); got != "unknown" {
		t.Fatalf("unparseable stamp must pass through, got %q", got)
	}
}
