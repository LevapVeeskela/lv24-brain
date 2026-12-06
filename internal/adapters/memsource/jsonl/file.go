package jsonl

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// fileResult is what one file contributed to a batch.
type fileResult struct {
	// checkpoint is nil when the file was not read or nothing changed.
	checkpoint *domain.Checkpoint
	// more is true when the batch budget stopped before the file's end.
	more bool
}

// readFile reads one file from its resume offset into the batch.
func (s *Source) readFile(ctx context.Context, path, collection string, previous *fileCheckpoint, budget *readBudget) (fileResult, error) {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		// Vanished or replaced by a non-file between listing and reading.
		s.count(func(st *Stats) { st.FilesSkipped++ })
		return fileResult{}, nil
	}
	if info.Size() > MaxFileBytes {
		s.count(func(st *Stats) { st.FilesTooLarge++ })
		return fileResult{}, nil
	}
	if previous != nil && previous.Offset == info.Size() && previous.Size == info.Size() && previous.ModTime.Equal(info.ModTime().UTC()) {
		return fileResult{}, nil
	}
	file, same, err := openSame(path, info)
	if err != nil {
		return fileResult{}, fmt.Errorf("memory-jsonl read: open %q: %w", path, err)
	}
	if !same {
		// Swapped for another file between the check and the open.
		s.count(func(st *Stats) { st.FilesSkipped++ })
		return fileResult{}, nil
	}
	defer func() { _ = file.Close() }()

	start, err := resumeOffset(file, info.Size(), previous)
	if err != nil {
		return fileResult{}, fmt.Errorf("memory-jsonl read: %q: %w", path, err)
	}
	scan := newFileScan(s, path, collection, start, previous)
	more, err := scan.run(ctx, file, info.Size(), budget)
	if err != nil {
		return fileResult{}, err
	}
	cursor, err := newCursor(file, path, scan.offset, info)
	if err != nil {
		return fileResult{}, fmt.Errorf("memory-jsonl read: %q: %w", path, err)
	}
	cursor.Probing, cursor.Probed = scan.probing, scan.probed
	if previous != nil && *previous == cursor {
		return fileResult{more: more}, nil
	}
	checkpoint, err := encodeCheckpoint(path, cursor)
	if err != nil {
		return fileResult{}, err
	}
	return fileResult{checkpoint: &checkpoint, more: more}, nil
}

// openSame opens path and reports false, with the file closed, when the
// opened file is not the one info (from Lstat) describes: the path was
// swapped between the check and the open.
func openSame(path string, info os.FileInfo) (*os.File, bool, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	opened, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, false, err
	}
	if !os.SameFile(info, opened) {
		_ = file.Close()
		return nil, false, nil
	}
	return file, true, nil
}

// resumeOffset decides where to continue: at the checkpoint offset when the
// file still holds the same bytes before it, else at the start.
func resumeOffset(file *os.File, size int64, previous *fileCheckpoint) (int64, error) {
	if previous == nil || previous.Offset == 0 || previous.Offset > size {
		return 0, nil
	}
	head, err := hashRange(file, 0, min(previous.Offset, hashWindow))
	if err != nil {
		return 0, err
	}
	tail, err := hashRange(file, max(0, previous.Offset-hashWindow), previous.Offset)
	if err != nil {
		return 0, err
	}
	if head != previous.Head || tail != previous.Tail {
		return 0, nil
	}
	return previous.Offset, nil
}

// newCursor records the position and the hashed windows that prove, on the
// next run, that the bytes before offset did not change.
func newCursor(file *os.File, path string, offset int64, info os.FileInfo) (fileCheckpoint, error) {
	head, err := hashRange(file, 0, min(offset, hashWindow))
	if err != nil {
		return fileCheckpoint{}, err
	}
	tail, err := hashRange(file, max(0, offset-hashWindow), offset)
	if err != nil {
		return fileCheckpoint{}, err
	}
	return fileCheckpoint{
		Path: path, Offset: offset, Size: info.Size(), ModTime: info.ModTime().UTC(),
		Head: head, Tail: tail,
	}, nil
}

// hashRange is the hex sha256 of the bytes [from, to).
func hashRange(file *os.File, from, to int64) (string, error) {
	hasher := sha256.New()
	if to > from {
		if _, err := io.Copy(hasher, io.NewSectionReader(file, from, to-from)); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

// fileScan reads lines of one file into the batch.
type fileScan struct {
	source     *Source
	path       string
	collection string
	offset     int64
	// probing is true while the start of the file has not yet shown one
	// recognised line; probed counts the non-empty lines seen meanwhile.
	probing bool
	probed  int
}

// newFileScan starts a scan at start. From the start of the file the layout
// probe begins afresh; a resumed scan continues the probe stored in the
// checkpoint.
func newFileScan(source *Source, path, collection string, start int64, previous *fileCheckpoint) *fileScan {
	scan := &fileScan{source: source, path: path, collection: collection, offset: start, probing: true}
	if start > 0 && previous != nil {
		scan.probing, scan.probed = previous.Probing, previous.Probed
	}
	return scan
}

// run scans from offset up to the size seen at stat time, so lines appended
// meanwhile wait for the next run. It reports whether the budget stopped it.
func (f *fileScan) run(ctx context.Context, file *os.File, size int64, budget *readBudget) (bool, error) {
	if _, err := file.Seek(f.offset, io.SeekStart); err != nil {
		return false, fmt.Errorf("memory-jsonl read: seek %q: %w", f.path, err)
	}
	reader := newLineReader(io.LimitReader(file, size-f.offset), MaxLineBytes)
	for {
		if budget.exhausted() {
			return f.offset < size, nil
		}
		if budget.lines%256 == 0 {
			if err := ctx.Err(); err != nil {
				return false, err
			}
		}
		line, err := reader.next()
		if errors.Is(err, io.EOF) {
			return false, f.finishProbe()
		}
		if err != nil {
			return false, fmt.Errorf("memory-jsonl read: %q: %w", f.path, err)
		}
		if f.offset == 0 {
			line.data = bytes.TrimPrefix(line.data, utf8BOM)
		}
		if !line.terminated && !completeObject(line.data) {
			// A partial last line may still be written; read it next run.
			return false, f.finishProbe()
		}
		budget.lines++
		f.offset += line.consumed
		if err := f.handle(line, budget); err != nil {
			return false, err
		}
	}
}

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// handle classifies one line, emits its item and runs the layout probe.
func (f *fileScan) handle(line rawLine, budget *readBudget) error {
	parsed := parseLine(line, f.collection)
	f.source.count(func(st *Stats) { parsed.outcome.count(st) })
	if parsed.outcome != outcomeBlank && f.probing {
		f.probed++
		if parsed.outcome.recognised() {
			f.probing = false
		} else if f.probed >= ProbeLines {
			return f.layoutError()
		}
	}
	if parsed.item != nil {
		item := *parsed.item
		item.Ref.ConnectionID = f.source.connection.ID
		if !item.Deleted && len(f.source.connection.Projects) == 1 {
			item.ProjectID = f.source.connection.Projects[0]
		}
		budget.items = append(budget.items, item)
	}
	return nil
}

// finishProbe refuses a file that ended before one recognised line.
func (f *fileScan) finishProbe() error {
	if f.probing && f.probed > 0 {
		return f.layoutError()
	}
	return nil
}

func (f *fileScan) layoutError() error {
	return fmt.Errorf("%w: %q: none of the first %d non-empty lines is a JSON object with \"id\" and \"text\"; "+
		"expected memory-jsonl v1: JSON Lines, one object per line "+
		"{\"id\", \"text\", \"metadata\"?, \"vector\"?, \"created_at\"?, \"updated_at\"?, \"deleted\"?}",
		ErrUnknownLayout, filepath.Base(f.path), f.probed)
}

// rawLine is one line without its terminator.
type rawLine struct {
	data       []byte
	consumed   int64
	terminated bool
	tooLong    bool
}

// lineReader reads lines without ever buffering more than max+2 bytes of one
// line: an overlong line is consumed and reported with tooLong and no data.
type lineReader struct {
	reader *bufio.Reader
	max    int
	buf    []byte
}

func newLineReader(r io.Reader, max int) *lineReader {
	return &lineReader{reader: bufio.NewReaderSize(r, 64<<10), max: max}
}

// next returns the next line or io.EOF when nothing is left.
func (l *lineReader) next() (rawLine, error) {
	l.buf = l.buf[:0]
	var line rawLine
	for {
		chunk, err := l.reader.ReadSlice('\n')
		line.consumed += int64(len(chunk))
		if !line.tooLong {
			if len(l.buf)+len(chunk) > l.max+2 {
				line.tooLong = true
				l.buf = l.buf[:0]
			} else {
				l.buf = append(l.buf, chunk...)
			}
		}
		switch {
		case err == nil:
			line.terminated = true
			return l.finish(line), nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF):
			if line.consumed == 0 {
				return rawLine{}, io.EOF
			}
			return l.finish(line), nil
		default:
			return rawLine{}, err
		}
	}
}

func (l *lineReader) finish(line rawLine) rawLine {
	data := bytes.TrimSuffix(l.buf, []byte("\n"))
	data = bytes.TrimSuffix(data, []byte("\r"))
	if len(data) > l.max {
		line.tooLong = true
	}
	if line.tooLong {
		data = nil
	}
	line.data = data
	return line
}
