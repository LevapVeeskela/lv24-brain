// Package datasetdir writes and reads a training dataset (spec S6) as a local
// directory: the dataset.Writer and dataset.Reader of the CLI.
//
// A build is staged in a sibling directory <out>.tmp-<random> and renamed to
// <out> by Commit, so a failed build (Abort) leaves nothing behind and can be
// rerun into the same place. Each file is written to a temporary name and
// renamed on Close; Abort on a file removes it. Reading never follows a
// symbolic link or junction inside the dataset directory.
package datasetdir

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/app/dataset"
)

var (
	// ErrInsideDataDir is returned when the output directory is the brain
	// data directory or lies inside it (spec S6 §5: datasets are artifacts,
	// not content).
	ErrInsideDataDir = errors.New("dataset output must be outside the data directory")
	// ErrNotEmpty is returned when the output directory exists and holds
	// files.
	ErrNotEmpty = errors.New("dataset output directory is not empty")
	// ErrLink is returned when a dataset path crosses a symbolic link,
	// junction or other non-regular entry.
	ErrLink = errors.New("dataset path is a link or not a regular file")
)

var (
	_ dataset.Writer    = (*Dir)(nil)
	_ dataset.Committer = (*Dir)(nil)
	_ dataset.Reader    = (*Dir)(nil)
	_ dataset.Lister    = (*Dir)(nil)
)

// CheckOutside fails with ErrInsideDataDir when out is the data directory or
// inside it. It compares final paths: every existing ancestor of out (out
// included) is compared with the data directory by file identity, which
// catches symbolic links, junctions, case differences and other spellings of
// the same directory; then the cleaned paths are compared. A path whose
// relation cannot be decided (a UNC path on another volume name, a data
// directory that cannot be read) counts as inside: the check fails closed.
func CheckOutside(dataDir, out string) error {
	data, err := canonical(dataDir)
	if err != nil {
		return err
	}
	target, err := canonical(out)
	if err != nil {
		return err
	}
	dataInfo, statErr := os.Stat(data)
	if statErr == nil {
		for p := target; ; {
			if info, err := os.Stat(p); err == nil && os.SameFile(info, dataInfo) {
				return ErrInsideDataDir
			}
			parent := filepath.Dir(p)
			if parent == p {
				break
			}
			p = parent
		}
	}
	rel, err := filepath.Rel(data, target)
	if err != nil {
		if statErr != nil || isUNC(data) || isUNC(target) {
			return ErrInsideDataDir
		}
		return nil // different drives, identity already compared
	}
	if rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
		return ErrInsideDataDir
	}
	return nil
}

// canonical strips the Windows extended-length prefix, makes the path
// absolute and resolves the links of its longest existing prefix.
func canonical(p string) (string, error) {
	switch {
	case strings.HasPrefix(p, `\\?\UNC\`):
		p = `\\` + p[len(`\\?\UNC\`):]
	case strings.HasPrefix(p, `\\?\`), strings.HasPrefix(p, `\\.\`):
		p = p[len(`\\?\`):]
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", fmt.Errorf("datasetdir: resolve %q: %w", p, err)
	}
	var tail []string
	cur := abs
	for {
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(append([]string{real}, tail...)...), nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs, nil
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
	}
}

func isUNC(p string) bool { return strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, "//") }

// Dir is a dataset directory, staged while it is written.
type Dir struct {
	root    string
	staging string
}

// Create prepares a new dataset at root: root must not exist or be an empty
// directory. Files are written into a staging directory next to root until
// Commit.
func Create(root string) (*Dir, error) {
	info, err := os.Lstat(root)
	switch {
	case err == nil:
		if !info.IsDir() {
			return nil, fmt.Errorf("datasetdir: %s exists and is not a directory", root)
		}
		entries, readErr := os.ReadDir(root)
		if readErr != nil {
			return nil, fmt.Errorf("datasetdir: read %s: %w", root, readErr)
		}
		if len(entries) > 0 {
			return nil, ErrNotEmpty
		}
	case !errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("datasetdir: stat %s: %w", root, err)
	}
	parent := filepath.Dir(filepath.Clean(root))
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return nil, fmt.Errorf("datasetdir: create %s: %w", parent, err)
	}
	staging, err := os.MkdirTemp(parent, filepath.Base(filepath.Clean(root))+".tmp-*")
	if err != nil {
		return nil, fmt.Errorf("datasetdir: stage %s: %w", root, err)
	}
	return &Dir{root: root, staging: staging}, nil
}

// Open opens an existing dataset directory for reading.
func Open(root string) *Dir { return &Dir{root: root} }

// Commit publishes the staged dataset at root.
func (d *Dir) Commit() error {
	if d.staging == "" {
		return errors.New("datasetdir: nothing staged")
	}
	info, err := os.Lstat(d.root)
	switch {
	case err == nil:
		if !info.IsDir() {
			return fmt.Errorf("datasetdir: %s exists and is not a directory", d.root)
		}
		if err := os.Remove(d.root); err != nil {
			return fmt.Errorf("datasetdir: replace %s: %w", d.root, err)
		}
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("datasetdir: stat %s: %w", d.root, err)
	}
	if err := os.Rename(d.staging, d.root); err != nil {
		return fmt.Errorf("datasetdir: publish %s: %w", d.root, err)
	}
	d.staging = ""
	return nil
}

// Abort removes everything staged; root is left as it was.
func (d *Dir) Abort() error {
	if d.staging == "" {
		return nil
	}
	err := os.RemoveAll(d.staging)
	d.staging = ""
	return err
}

// validName checks a dataset path: slash-separated, relative, clean.
func validName(name string) bool {
	clean := path.Clean(name)
	return name != "" && !path.IsAbs(name) && clean == name && clean != ".." &&
		!strings.HasPrefix(clean, "../") && !strings.ContainsAny(name, `\:`)
}

// Create implements dataset.Writer.
func (d *Dir) Create(name string) (io.WriteCloser, error) {
	if d.staging == "" {
		return nil, errors.New("datasetdir: not open for writing")
	}
	if !validName(name) {
		return nil, fmt.Errorf("datasetdir: invalid dataset path %q", name)
	}
	target := filepath.Join(d.staging, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), "."+filepath.Base(target)+".tmp-*")
	if err != nil {
		return nil, err
	}
	return &atomicFile{File: tmp, target: target}, nil
}

// Open implements dataset.Reader. Every component of the path below the
// dataset root must be a plain directory or a regular file.
func (d *Dir) Open(name string) (io.ReadCloser, error) {
	if !validName(name) {
		return nil, fmt.Errorf("datasetdir: invalid dataset path %q", name)
	}
	parts := strings.Split(name, "/")
	cur := d.root
	for i, part := range parts {
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if err != nil {
			return nil, err
		}
		last := i == len(parts)-1
		if (last && !info.Mode().IsRegular()) || (!last && !info.IsDir()) {
			return nil, fmt.Errorf("%w: %s", ErrLink, name)
		}
	}
	return os.Open(cur)
}

// List implements dataset.Lister: the regular files under dir, recursive,
// as slash paths relative to the root. Links are listed (as names) but not
// followed, so Inspect reports them.
func (d *Dir) List(dir string) ([]string, error) {
	if !validName(dir) {
		return nil, fmt.Errorf("datasetdir: invalid dataset path %q", dir)
	}
	base := filepath.Join(d.root, filepath.FromSlash(dir))
	var out []string
	err := filepath.WalkDir(base, func(p string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(d.root, p)
		if err != nil {
			return err
		}
		out = append(out, filepath.ToSlash(rel))
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	sort.Strings(out)
	return out, err
}

type atomicFile struct {
	*os.File
	target string
	done   bool
}

// Close publishes the file under its name.
func (f *atomicFile) Close() error {
	if f.done {
		return nil
	}
	f.done = true
	name := f.File.Name()
	if err := f.File.Sync(); err != nil {
		_ = f.File.Close()
		_ = os.Remove(name)
		return err
	}
	if err := f.File.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, f.target); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

// Abort implements dataset.FileAborter: the temporary file is removed and
// nothing is published.
func (f *atomicFile) Abort() error {
	if f.done {
		return nil
	}
	f.done = true
	name := f.File.Name()
	_ = f.File.Close()
	return os.Remove(name)
}
