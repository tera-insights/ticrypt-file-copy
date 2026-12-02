package copy

import (
	"os"
	"path/filepath"
	"testing"
)

// copyFile copies source to destination with the copier and returns when it is done
func copyFile(t *testing.T, source, destination string) {
	t.Helper()
	progress := make(chan Progress)
	go func() {
		for range progress {
		}
	}()
	if err := NewCopier(source, destination, 1, progress).Copy(Read, Write); err != nil {
		t.Fatal(err)
	}
}

// A copy has the permissions of the original: a drive file only root may read stays so
func TestCopyKeepsTheOriginalsPermissions(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "drive.qcow2")
	if err := os.WriteFile(source, make([]byte, 3<<20+5), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(source, 0o600); err != nil {
		t.Fatal(err)
	}

	// A new file, and one that was already there with other permissions
	existing := filepath.Join(dir, "existing.qcow2")
	if err := os.WriteFile(existing, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, destination := range []string{filepath.Join(dir, "copy.qcow2"), existing} {
		copyFile(t, source, destination)
		info, err := os.Stat(destination)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s: mode %v, want 0600", filepath.Base(destination), info.Mode().Perm())
		}
		if info.Size() != 3<<20+5 {
			t.Errorf("%s: %d bytes", filepath.Base(destination), info.Size())
		}
	}
}
