//go:build !windows

package saves

import (
	"os"
	"path/filepath"
)

// These stand-ins exist for development and tests only.
func protect(b []byte) ([]byte, error)   { return append([]byte("dev:"), b...), nil }
func unprotect(b []byte) ([]byte, error) { return b[min(4, len(b)):], nil }
func processes() ([]string, error)       { return nil, nil }

// SetStartup does nothing outside Windows.
func SetStartup(bool) error { return nil }

// SystemRoots returns the folders templates refer to.
func SystemRoots(steamDir, gameDir string) Roots {
	h, _ := os.UserHomeDir()
	return Roots{"steam": {steamDir}, "game": {gameDir}, "userprofile": {h}, "appdata": {filepath.Join(h, "AppData", "Roaming")},
		"localappdata": {filepath.Join(h, "AppData", "Local")}, "documents": {filepath.Join(h, "Documents")}, "uid": steamUsers(steamDir, "")}
}

func startupShortcut() string { return "" }
