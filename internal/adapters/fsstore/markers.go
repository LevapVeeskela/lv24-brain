package fsstore

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Windows errors a read or rename meets while another handle (a writer's rename, an
// indexer, antivirus) has the file open without sharing.
const (
	errorSharingViolation syscall.Errno = 32
	errorLockViolation    syscall.Errno = 33
)

// readAttempts bounds retries of a read Windows refuses for a moment.
const readAttempts = 8

// markerLocks serialises the check-and-write of each marker file within the
// process, across Store instances on the same root. Other processes (CLI,
// MCP server, daemon) are not covered: ensureMarkerFile tolerates them.
var markerLocks sync.Map // markerLockKey(path) -> *sync.Mutex

// markerLockKey names one file however its path is spelled: cleaned, and
// case-folded on Windows, whose file names are case-insensitive.
func markerLockKey(path string) string {
	key := filepath.Clean(path)
	if runtime.GOOS == "windows" {
		key = strings.ToLower(key)
	}
	return key
}

// ensureMarkerFile makes path hold content unless its current content is
// already acceptable by ok. The check reads only; a write goes through
// writeFileAtomic, so readers see the old or the new marker, never a part.
// Writers in this process take turns per path, and a read that Windows
// refuses for a moment (another process replacing or reading the file) is
// retried, so concurrent first writers no longer fail one another. A write
// that fails (another process's rename held the file past the retries) is
// not an error when the file now holds acceptable content: another writer
// did the same work.
func ensureMarkerFile(path string, content []byte, ok func(raw []byte) bool) error {
	lock, _ := markerLocks.LoadOrStore(markerLockKey(path), &sync.Mutex{})
	mutex := lock.(*sync.Mutex)
	mutex.Lock()
	defer mutex.Unlock()
	raw, err := readFileRetry(path)
	if err == nil && ok(raw) {
		return nil
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("check %s: %w", path, err)
	}
	if err := writeFileAtomic(path, content); err != nil {
		if raw, readErr := readFileRetry(path); readErr == nil && ok(raw) {
			return nil
		}
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// readFileRetry is os.ReadFile with a short backoff for transient Windows
// sharing and access errors. Other errors and other OSes fail at once.
func readFileRetry(path string) ([]byte, error) {
	delay := 5 * time.Millisecond
	var raw []byte
	var err error
	for attempt := 0; attempt < readAttempts; attempt++ {
		if raw, err = os.ReadFile(path); err == nil || !transientFileError(err) {
			return raw, err
		}
		if attempt == readAttempts-1 {
			break
		}
		time.Sleep(delay)
		delay *= 2
	}
	return raw, err
}

func transientFileError(err error) bool {
	if runtime.GOOS != "windows" {
		return false
	}
	var errno syscall.Errno
	if errors.As(err, &errno) && (errno == errorSharingViolation || errno == errorLockViolation) {
		return true
	}
	return errors.Is(err, fs.ErrPermission)
}
