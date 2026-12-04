package state

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

const (
	// DirMode is the permission mode of the state directory and its
	// subdirectories. It must never grant group or other access.
	DirMode os.FileMode = 0o700
	// FileMode is the permission mode of files the server writes.
	FileMode os.FileMode = 0o600
)

// DefaultDir returns the platform state directory for Artemis. It honours
// ARTEMIS_DATA_DIR first, then the operating system's per-user data location.
func DefaultDir() (string, error) {
	if dir := os.Getenv("ARTEMIS_DATA_DIR"); dir != "" {
		return filepath.Abs(dir)
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("state: locate home directory: %w", err)
	}

	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "artemis"), nil
	case "windows":
		base := os.Getenv("LOCALAPPDATA")
		if base == "" {
			base, err = os.UserConfigDir()
			if err != nil {
				return "", fmt.Errorf("state: locate local app data: %w", err)
			}
		}
		return filepath.Join(base, "artemis"), nil
	default:
		if base := os.Getenv("XDG_DATA_HOME"); base != "" {
			return filepath.Join(base, "artemis"), nil
		}
		return filepath.Join(home, ".local", "share", "artemis"), nil
	}
}

// EnsureDir resolves dir to an absolute path, creates it with DirMode, and
// tightens any broader permissions. It returns the absolute path.
func EnsureDir(dir string) (string, error) {
	if dir == "" {
		return "", fmt.Errorf("state: empty state directory")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("state: resolve state directory: %w", err)
	}
	if err := os.MkdirAll(abs, DirMode); err != nil {
		return "", fmt.Errorf("state: create state directory: %w", err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("state: stat state directory: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("state: %s is not a directory", abs)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		if err := os.Chmod(abs, DirMode); err != nil {
			return "", fmt.Errorf("state: tighten state directory permissions: %w", err)
		}
	}
	return abs, nil
}

// SecureDir tightens dir to DirMode when it grants group or other access.
func SecureDir(dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("state: stat directory: %w", err)
	}
	if info.Mode().Perm()&0o077 == 0 {
		return nil
	}
	if err := os.Chmod(dir, DirMode); err != nil {
		return fmt.Errorf("state: tighten directory permissions: %w", err)
	}
	return nil
}

// SecureFile tightens path to FileMode when it grants group or other access.
func SecureFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("state: stat file: %w", err)
	}
	if info.Mode().Perm()&0o077 == 0 {
		return nil
	}
	if err := os.Chmod(path, FileMode); err != nil {
		return fmt.Errorf("state: tighten file permissions: %w", err)
	}
	return nil
}
