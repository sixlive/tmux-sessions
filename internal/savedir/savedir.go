// Package savedir creates the save directory and the files in it with
// owner-only permissions. Snapshots record working directories and command
// lines, so nothing in the save dir is readable by other users.
package savedir

import (
	"fmt"
	"os"
)

// Permissions for the save dir and every file in it.
const (
	DirMode  os.FileMode = 0o700
	FileMode os.FileMode = 0o600
)

// Ensure creates dir (and missing parents) with DirMode. An existing
// directory is left as it is.
func Ensure(dir string) error {
	if err := os.MkdirAll(dir, DirMode); err != nil {
		return fmt.Errorf("create save dir: %w", err)
	}
	return nil
}

// OpenFile opens path with flag, creating it with FileMode when flag has
// os.O_CREATE. A file left by an older version with wider permissions is
// tightened to FileMode.
func OpenFile(path string, flag int) (*os.File, error) {
	f, err := os.OpenFile(path, flag, FileMode)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	if err := f.Chmod(FileMode); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("chmod %s: %w", path, err)
	}
	return f, nil
}

// CreateTemp creates a new temp file in dir, as os.CreateTemp does, with
// FileMode.
func CreateTemp(dir, pattern string) (*os.File, error) {
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return nil, fmt.Errorf("create temp file: %w", err)
	}
	if err := f.Chmod(FileMode); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return nil, fmt.Errorf("chmod %s: %w", f.Name(), err)
	}
	return f, nil
}
