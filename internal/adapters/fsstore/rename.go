package fsstore

import (
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// Keep the Windows retry budget at 5+10+...+640 ms, with a real
// attempt after every wait. Readers may release the file in the last interval.
const renameRetries = 8

// Only atomic record replacement may wait up to 3.195 s on Windows.
// Never remove the destination to get past a deny-delete reader.
const tempRenameRetries = 11

// renameFile is os.Rename with a short backoff for transient Windows
// sharing and access errors. Other errors and other OSes fail at once.
func renameFile(from, to string) error {
	return retryRename(renameRetries, func() error { return os.Rename(from, to) })
}

// replaceTempFile publishes a complete file in the same directory. On Windows,
// a reader can allow replacement (FILE_SHARE_DELETE) and still block os.Rename.
// Root.Rename uses POSIX replacement where supported. The existing reader
// retains its snapshot and a reader denying delete still blocks the write.
func replaceTempFile(from, to string) error {
	if runtime.GOOS == "windows" && filepath.Dir(from) == filepath.Dir(to) {
		if root, err := os.OpenRoot(filepath.Dir(to)); err == nil {
			defer root.Close()
			return retryRename(tempRenameRetries, func() error { return root.Rename(filepath.Base(from), filepath.Base(to)) })
		}
	}
	return renameFile(from, to)
}

func retryRename(limit int, rename func() error) error {
	delay := 5 * time.Millisecond
	for retries := 0; ; retries++ {
		err := rename()
		if err == nil || retries == limit || !transientFileError(err) {
			return err
		}
		time.Sleep(delay)
		delay = min(2*delay, 640*time.Millisecond)
	}
}

// removeAttempts bounds retries of a delete that Windows refuses while
// another process (a reader, an indexer, antivirus) still has the file open.
const removeAttempts = 8

// removeFile is os.Remove with a short backoff. On Windows a reader of a lock
// file can make the owner's delete fail with a sharing violation; without the
// retry the lock would outlive its writer and block every other writer, since
// a lock with a live pid is never broken.
func removeFile(path string) error {
	delay := 5 * time.Millisecond
	var err error
	for attempt := 0; attempt < removeAttempts; attempt++ {
		err = os.Remove(path)
		if err == nil || os.IsNotExist(err) {
			return nil
		}
		time.Sleep(delay)
		delay *= 2
	}
	return err
}
