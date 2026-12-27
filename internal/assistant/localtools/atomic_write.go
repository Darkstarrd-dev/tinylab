package localtools

import (
	"os"
	"path/filepath"
)

// atomicWriteWorkspaceFile writes data to targetPath atomically using a
// same-directory temporary file (Write -> Sync -> Close -> Rename).
// Unlike fsutil.AtomicWrite, any failure unconditionally removes the temporary
// file so user project repositories are never polluted with stray .tmp files.
func atomicWriteWorkspaceFile(targetPath string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(targetPath)
	f, err := os.CreateTemp(dir, ".tinylab-edit-*.tmp")
	if err != nil {
		return err
	}
	tmpName := f.Name()
	cleaned := false
	cleanup := func() {
		if !cleaned {
			cleaned = true
			_ = os.Remove(tmpName)
		}
	}
	defer cleanup()

	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return err
	}
	if len(data) > 0 {
		if _, err := f.Write(data); err != nil {
			_ = f.Close()
			return err
		}
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	// Explicit Close before Rename is mandatory on Windows due to file locking.
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, targetPath); err != nil {
		return err
	}
	cleaned = true
	return nil
}
