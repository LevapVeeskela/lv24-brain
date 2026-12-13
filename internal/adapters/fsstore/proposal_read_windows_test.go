package fsstore

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestProposalReadRetriesWindowsSharingViolation(t *testing.T) {
	proposal := testProposal("demo")
	path := filepath.Join(t.TempDir(), proposal.ID+proposalFileExt)
	if err := writeProposalFile(path, proposal); err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(path); !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		windows.CloseHandle(handle)
		t.Fatalf("exclusive handle should block an ordinary read, got %v", err)
	}
	closed := make(chan error, 1)
	time.AfterFunc(100*time.Millisecond, func() { closed <- windows.CloseHandle(handle) })
	got, err := readProposalFile(path)
	if closeErr := <-closed; closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil || got.ID != proposal.ID {
		t.Fatalf("proposal after handle release = %q, %v, want %q", got.ID, err, proposal.ID)
	}
}
