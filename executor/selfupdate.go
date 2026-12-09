package main

// selfupdate.go — kodos selfupdate: the build+publish half of kodos
// updating itself. The install half is already apply itself: packaged
// kodos rides the local file:// repo into every generation (#19), so
// rollback of the binary = activate an older generation. This command
// just chains the manual chore: pull -> go build -> publish to the local
// arch repo -> apply with the freshly built binary.
//
//	kodos selfupdate [--repo DIR] [--out DIR] [apply flags...]

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// findRepoRoot: nearest ancestor of dir holding build/mkarchrepo.sh and
// executor/ (i.e. a kodos source tree). Empty when none matches.
func findRepoRoot(dir string) string {
	for d := dir; ; {
		if lexists(filepath.Join(d, "build", "mkarchrepo.sh")) && lexists(filepath.Join(d, "executor")) {
			return d
		}
		parent := filepath.Dir(d)
		if parent == d {
			return ""
		}
		d = parent
	}
}

func runIn(dir, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr, cmd.Stdin = os.Stdout, os.Stderr, os.Stdin
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %v: %w", name, args, err)
	}
	return nil
}

// invokingHome: $HOME, corrected for the normal kodos entry point,
// `sudo kodos selfupdate`, where HOME flips to /root but the source tree
// and file:// mirror belong to the invoking user.
func invokingHome() string {
	if su := os.Getenv("SUDO_USER"); su != "" && os.Getenv("HOME") == "/root" {
		return filepath.Join("/home", su)
	}
	return os.Getenv("HOME")
}

func cmdSelfUpdate(args []string) error {
	repo, out := "", ""
	rest := []string{}
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--repo":
			i++
			if i >= len(args) {
				return fmt.Errorf("selfupdate: --repo needs a path")
			}
			repo = args[i]
		case "--out":
			i++
			if i >= len(args) {
				return fmt.Errorf("selfupdate: --out needs a path")
			}
			out = args[i]
		default:
			rest = append(rest, args[i]) // passed through to apply
		}
	}
	if repo == "" {
		if wd, err := os.Getwd(); err == nil {
			repo = findRepoRoot(wd)
		}
		if repo == "" {
			repo = filepath.Join(invokingHome(), "Work", "kodos") // odin convention
		}
		if findRepoRoot(repo) == "" {
			return fmt.Errorf("selfupdate: no kodos source tree at %s (build/mkarchrepo.sh + executor/); pass --repo", repo)
		}
	}
	if out == "" {
		out = filepath.Join(invokingHome(), "kodos-repo") // mirror of config's file:// repo
	}

	fmt.Printf("selfupdate: repo %s -> mirror %s\n", repo, out)
	if err := runIn(repo, "git", "pull", "--ff-only", "origin", "main"); err != nil {
		return err
	}
	if err := runIn(filepath.Join(repo, "executor"), "go", "build", "-o", "kodos", "."); err != nil {
		return err
	}
	mirrorDir := filepath.Join(repo, "build", "mkarchrepo.sh")
	os.Setenv("OUTDIR", out)
	if err := runIn(repo, "bash", mirrorDir); err != nil {
		return err
	}

	// Run the apply with the freshly built binary so THIS generation ships
	// the new package.
	newBin := filepath.Join(repo, "executor", "kodos")
	fmt.Printf("selfupdate: applying with %s\n", newBin)
	if err := runIn(repo, newBin, append([]string{"apply"}, rest...)...); err != nil {
		return err
	}
	// Unless config declares kodos as a package from the file:// mirror,
	// carryUnmanagedKodos ships the PREVIOUS live binary into the apply's
	// generation: land the fresh build on the live path so that carry (and
	// every later generation) ships it (#90). temp+rename is COW: the
	// generation-tree entry is replaced, package store hardlinks (the
	// kodos.apk case) are never mutated.
	if err := swapKodosBinary(newBin, "/usr/bin/kodos"); err != nil {
		return fmt.Errorf("selfupdate: %w", err)
	}
	fmt.Printf("selfupdate: %s -> /usr/bin/kodos\n", newBin)
	return nil
}

func swapKodosBinary(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	tmp := dst + ".selfupdate-tmp"
	if err := os.WriteFile(tmp, b, 0o755); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
