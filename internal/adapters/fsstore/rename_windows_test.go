package fsstore

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestRenameWindowsBusyCodes(t *testing.T) {
	for _, code := range []error{windows.ERROR_ACCESS_DENIED, windows.ERROR_SHARING_VIOLATION, windows.ERROR_LOCK_VIOLATION} {
		if !transientFileError(&os.LinkError{Op: "rename", Err: code}) {
			t.Errorf("did not recognize %v", code)
		}
	}
	for _, code := range []error{windows.ERROR_FILE_NOT_FOUND, windows.ERROR_INVALID_NAME, windows.ERROR_DISK_FULL} {
		if transientFileError(&os.LinkError{Op: "rename", Err: code}) {
			t.Errorf("should not retry %v", code)
		}
	}
}

func TestRenameWindowsContentionOverFinalBackoff(t *testing.T) {
	t.Run("rename", func(t *testing.T) {
		// Release after the old final attempt (635 ms), within its last sleep.
		renameAfterReaderCloses(t, renameFile, 850*time.Millisecond)
	})
	t.Run("atomic record replacement", func(t *testing.T) {
		// A longer reader outlives the ordinary 1.275 s rename budget.
		renameAfterReaderCloses(t, replaceTempFile, 1650*time.Millisecond)
	})
}

func renameAfterReaderCloses(t *testing.T, rename func(string, string) error, hold time.Duration) {
	t.Helper()
	dir := t.TempDir()
	target := filepath.Join(dir, "record.md")
	if err := os.WriteFile(target, []byte("before"), 0o600); err != nil {
		t.Fatal(err)
	}
	from, err := writeTempFile(dir, []byte("after"))
	if err != nil {
		t.Fatal(err)
	}
	reader, err := os.Open(target)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(from, target); !errors.Is(err, windows.ERROR_ACCESS_DENIED) && !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		reader.Close()
		t.Fatalf("expected a Windows reader blocking rename, got %v", err)
	}
	closed := make(chan error, 1)
	time.AfterFunc(hold, func() { closed <- reader.Close() })
	err = rename(from, target)
	if closeErr := <-closed; closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "after" {
		t.Fatalf("new file = %q, %v", data, err)
	}
	if _, err := os.Stat(from); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary path still present: %v", err)
	}
}

func TestRenameWindowsPersistentReaderKeepsOriginal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "record.md")
	if err := os.WriteFile(path, []byte("before"), 0o600); err != nil {
		t.Fatal(err)
	}
	reader, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	err = writeFileAtomic(path, []byte("after"))
	if closeErr := reader.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if !errors.Is(err, windows.ERROR_ACCESS_DENIED) && !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		t.Fatalf("want underlying rename error, got %v", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "before" {
		t.Fatalf("original = %q, %v", data, err)
	}
	if entries, err := os.ReadDir(filepath.Dir(path)); err != nil || len(entries) != 1 {
		t.Fatalf("unexpected temporary files = %v, %v", entries, err)
	}
}

func TestWriteAtomicWindowsSharedReaderKeepsItsSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shared.md")
	if err := os.WriteFile(path, []byte("before"), 0o600); err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(handle)

	if err := writeFileAtomic(path, []byte("after")); err != nil {
		t.Fatal(err)
	}

	var data [16]byte
	var n uint32
	if err := windows.ReadFile(handle, data[:], &n, nil); err != nil || string(data[:n]) != "before" {
		t.Fatalf("existing reader = %q, %v", data[:n], err)
	}
	if current, err := os.ReadFile(path); err != nil || string(current) != "after" {
		t.Fatalf("new reader = %q, %v", current, err)
	}
}
