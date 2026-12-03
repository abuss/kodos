package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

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
