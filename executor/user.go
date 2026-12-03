package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
)

var userSystemConfigPath = "/etc/kodos/config.lua"

type userRepo struct {
	name, repoType, mirror, src string
	branches                    []string
}

type userPackage struct {
	Repo    string `json:"repo"`
	Name    string `json:"name"`
	Version string `json:"version"`
}

type userFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Mode    string `json:"mode"`
}

type userConfig struct {
	Packages []userPackage       `json:"packages"`
	Files    map[string]userFile `json:"files"`
	Repos    []userRepo          `json:"-"`
}

type userRepoJSON struct {
	Name     string   `json:"name"`
	Type     string   `json:"type"`
	Mirror   string   `json:"mirror"`
	Branches []string `json:"branches"`
	Src      string   `json:"src"`
}

func cmdUser(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: kodos user <apply|status|rollback|shell>")
	}
	switch args[0] {
	case "apply":
		return userApply(args[1:])
	case "status", "rollback", "shell":
		return fmt.Errorf("user %s: not implemented", args[0])
	default:
		return fmt.Errorf("unknown user command: %s", args[0])
	}
}

func userApply(args []string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("user: HOME is not set")
	}
	fs := flag.NewFlagSet("user apply", flag.ContinueOnError)
	config := fs.String("config", filepath.Join(home, ".config", "kodos", "config.lua"), "user config file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if len(fs.Args()) != 0 {
		return fmt.Errorf("user apply: unexpected argument: %s", fs.Args()[0])
	}

	systemEntry, systemDir, err := resolveConfig(userSystemConfigPath)
	if err != nil {
		return err
	}
	genOut, err := runLuaScript("generate.lua", []string{systemEntry, "--inplace"}, systemDir)
	if err != nil {
		return fmt.Errorf("generate: %w", err)
	}
	var af actionsFile
	if err := json.Unmarshal([]byte(genOut), &af); err != nil {
		return fmt.Errorf("parse generate output: %w", err)
	}
	mirror, branches, repoType, localRepos, err := reposFromStream(af)
	if err != nil {
		return err
	}

	repoNames := make([]string, 0, len(localRepos))
	for _, repo := range localRepos {
		repoNames = append(repoNames, repo.name)
	}
	repoNamesJSON, err := json.Marshal(repoNames)
	if err != nil {
		return err
	}
	userEntry := *config
	if _, err := os.Stat(userEntry); err != nil {
		if !os.IsNotExist(err) || *config != filepath.Join(home, ".config", "kodos", "config.lua") {
			return fmt.Errorf("config not found: %s", userEntry)
		}
		userEntry = ""
	}
	username := os.Getenv("USER")
	if username == "" {
		username = filepath.Base(home)
	}
	userOut, err := runLuaScript("userconf.lua", []string{systemEntry, userEntry, username, string(repoNamesJSON)}, systemDir)
	if err != nil {
		return fmt.Errorf("user config: %w", err)
	}
	var decoded struct {
		Packages []userPackage       `json:"packages"`
		Files    map[string]userFile `json:"files"`
		Repos    []userRepoJSON      `json:"repos"`
	}
	if err := json.Unmarshal([]byte(userOut), &decoded); err != nil {
		return fmt.Errorf("parse user config: %w", err)
	}
	uc := userConfig{Packages: decoded.Packages, Files: decoded.Files}
	for _, repo := range decoded.Repos {
		uc.Repos = append(uc.Repos, userRepo{name: repo.Name, repoType: repo.Type, mirror: repo.Mirror, branches: repo.Branches, src: repo.Src})
	}

	tmp, err := os.MkdirTemp("", "kodos-user-apply-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	// Same apk-binary resolution as cmdApply/cmdShell: runLuaScript chdirs,
	// so lockfile.lua's relative ../../vm/apk-tools-static default only
	// happens to work next to the dev tree; an installed kodos must lock
	// with the system apk pinned to an absolute path.
	if abs, err := filepath.Abs("apk"); err == nil && lexists(abs) {
		os.Setenv("KODOS_APK", abs)
		defer os.Unsetenv("KODOS_APK")
	} else if p, err := exec.LookPath("apk"); err == nil && filepath.IsAbs(p) {
		os.Setenv("KODOS_APK", p)
		defer os.Unsetenv("KODOS_APK")
	}
	indexes, err := streamIndexes(mirror, branches, repoType, localRepos, tmp)
	if err != nil {
		return err
	}
	extra, err := userIndexes(uc.Repos, tmp)
	if err != nil {
		return err
	}
	indexes = append(indexes, extra...)
	wants := make([]pkgWant, 0, len(uc.Packages))
	for _, pkg := range uc.Packages {
		wants = append(wants, pkgWant{name: pkg.Name, version: pkg.Version})
	}
	pins, err := lockWants(systemEntry, systemDir, indexes, wants)
	if err != nil {
		return err
	}
	for _, pkg := range uc.Packages {
		fmt.Printf("pin %s %s\n", pkg.Name, pins[pkg.Name].Version)
	}
	// Task 5: stamp+activate
	return nil
}

func userIndexes(extra []userRepo, tmp string) ([]string, error) {
	var out []string
	for _, repo := range extra {
		var indexes []string
		var err error
		switch repo.repoType {
		case "arch":
			base, branches := repo.mirror, repo.branches
			if repo.src != "" {
				// local arch repo: ALPM dir under the entry name, like streamIndexes
				base, branches = "file://"+repo.src, []string{repo.name}
			}
			indexes, err = fetchArchIndexes(base, branches, "x86_64", tmp)
		case "apk":
			switch {
			case repo.src != "":
				indexes, err = fetchIndexes("", nil, []localRepoRef{{name: repo.name, src: repo.src}}, tmp)
			case len(repo.branches) == 0:
				return nil, fmt.Errorf("user repo %s: apk repo needs src or branches", repo.name)
			default:
				indexes, err = fetchIndexes(repo.mirror, repo.branches, nil, tmp)
			}
		default:
			return nil, fmt.Errorf("apply: unsupported repo type %q", repo.repoType)
		}
		if err != nil {
			return nil, err
		}
		out = append(out, indexes...)
	}
	return out, nil
}

// linkState describes the state of a symlink in the farm.
type linkState uint8

const (
	linkAbsent linkState = iota
	linkManaged
	linkForeign
)

// farmOp describes the operation to perform on a symlink.
type farmOp uint8

const (
	farmLink farmOp = iota
	farmUnlink
	farmRefuse
)

// farmAction describes a single symlink operation.
type farmAction struct {
	op  farmOp
	rel string
}

// planFarm computes the symlink operations needed to transition from oldFiles
// to newFiles, given the current state of the farm. The result is sorted by rel.
//
// Rules:
// - newFiles rels with linkForeign state yield farmRefuse.
// - newFiles rels with linkAbsent state yield farmLink.
// - oldFiles rels not in newFiles with linkManaged state yield farmUnlink.
// - oldFiles rels not in newFiles with linkForeign state are ignored (never touch user files).
// - oldFiles rels in newFiles (old∩new) are ignored; alias move handles them.
func planFarm(oldFiles, newFiles []string, state map[string]linkState) []farmAction {
	oldSet := make(map[string]bool)
	for _, rel := range oldFiles {
		oldSet[rel] = true
	}

	newSet := make(map[string]bool)
	for _, rel := range newFiles {
		newSet[rel] = true
	}

	var actions []farmAction

	// Process newFiles: link absent, refuse foreign.
	for _, rel := range newFiles {
		s := state[rel]
		switch s {
		case linkAbsent:
			actions = append(actions, farmAction{op: farmLink, rel: rel})
		case linkForeign:
			actions = append(actions, farmAction{op: farmRefuse, rel: rel})
		case linkManaged:
			// Ignore if in both old and new; alias move handles it.
			// If only in new, it's already managed, no action.
		}
	}

	// Process oldFiles: unlink managed rels not in newFiles.
	for _, rel := range oldFiles {
		if newSet[rel] {
			// In both old and new; skip (alias move handles it).
			continue
		}
		s := state[rel]
		if s == linkManaged {
			actions = append(actions, farmAction{op: farmUnlink, rel: rel})
		}
		// linkForeign or linkAbsent: ignore.
	}

	// Sort by rel.
	sort.Slice(actions, func(i, j int) bool {
		return actions[i].rel < actions[j].rel
	})

	return actions
}

// userKodosDir returns the user-level Kodos configuration directory,
// $HOME/.kodos, or an error if HOME is not set.
func userKodosDir() (string, error) {
	home := os.Getenv("HOME")
	if home == "" {
		return "", fmt.Errorf("user: HOME is not set")
	}
	return filepath.Join(home, ".kodos"), nil
}
