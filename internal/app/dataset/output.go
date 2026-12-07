package dataset

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
)

// Paths of a dataset directory, slash-separated and relative to its root.
const (
	PathManifest    = "manifest.json"
	PathCard        = "DATASET_CARD.md"
	PathScrubReport = "scrub-report.json"
	PathTrain       = "data/train.jsonl"
	PathValidation  = "data/validation.jsonl"
	PathRejected    = "data/rejected.jsonl"
)

// Writer creates the files of one dataset. name is a slash-separated path
// relative to the dataset root (see the Path constants). The local CLI writes
// a directory (package internal/adapters/datasetdir); the server writes under its data volume.
// Each file is closed before the next is created.
type Writer interface {
	Create(name string) (io.WriteCloser, error)
}

// FileAborter is the optional capability of a file returned by
// Writer.Create: Abort discards what was written instead of publishing it.
// A build calls Abort, not Close, on a file whose writing failed.
type FileAborter interface {
	Abort() error
}

// Committer is the optional capability of a Writer that stages a dataset and
// publishes it as a whole. A build calls Commit after the manifest is written
// and Abort when it fails after the first Create, so a failed build leaves
// nothing behind and can be rerun into the same place.
type Committer interface {
	Commit() error
	Abort() error
}

// Reader opens the files of a produced dataset for Inspect.
type Reader interface {
	Open(name string) (io.ReadCloser, error)
}

// Lister is the optional capability of a Reader that lists the files under a
// directory of the dataset (slash-separated paths relative to the root,
// recursive). Inspect uses it to report files the manifest does not list.
type Lister interface {
	List(dir string) ([]string, error)
}

// FileEntry is one file of a dataset as the manifest records it.
type FileEntry struct {
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
	Lines  int    `json:"lines"`
}

// hashingWriter counts and hashes what it passes through.
type hashingWriter struct {
	dst   io.Writer
	sum   hash.Hash
	bytes int64
	lines int
}

func newHashingWriter(dst io.Writer) *hashingWriter {
	return &hashingWriter{dst: dst, sum: sha256.New()}
}

func (w *hashingWriter) Write(p []byte) (int, error) {
	n, err := w.dst.Write(p)
	w.sum.Write(p[:n])
	w.bytes += int64(n)
	w.lines += bytes.Count(p[:n], []byte{'\n'})
	return n, err
}

func (w *hashingWriter) entry(path string) FileEntry {
	return FileEntry{Path: path, Bytes: w.bytes, SHA256: hex.EncodeToString(w.sum.Sum(nil)), Lines: w.lines}
}

// writeFile creates one file, lets fill write it and returns its entry.
func writeFile(out Writer, path string, fill func(io.Writer) error) (FileEntry, error) {
	f, err := out.Create(path)
	if err != nil {
		return FileEntry{}, fmt.Errorf("dataset: create %s: %w", path, err)
	}
	hw := newHashingWriter(f)
	if err := fill(hw); err != nil {
		if aborter, ok := f.(FileAborter); ok {
			_ = aborter.Abort()
		} else {
			_ = f.Close()
		}
		return FileEntry{}, fmt.Errorf("dataset: write %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return FileEntry{}, fmt.Errorf("dataset: close %s: %w", path, err)
	}
	return hw.entry(path), nil
}

// hashReader hashes a stream completely.
func hashReader(r io.Reader, path string) (FileEntry, error) {
	hw := newHashingWriter(io.Discard)
	if _, err := io.Copy(hw, r); err != nil {
		return FileEntry{}, err
	}
	return hw.entry(path), nil
}
