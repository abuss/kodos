package main

import (
	"fmt"
	"os"
	"path/filepath"
)

// userKodosDir returns the user-level Kodos configuration directory,
// $HOME/.kodos, or an error if HOME is not set.
func userKodosDir() (string, error) {
	home := os.Getenv("HOME")
	if home == "" {
		return "", fmt.Errorf("user: HOME is not set")
	}
	return filepath.Join(home, ".kodos"), nil
}
