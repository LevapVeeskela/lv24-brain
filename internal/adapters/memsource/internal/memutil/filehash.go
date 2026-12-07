package memutil

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"

	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// StoreFile is one file of a store to fingerprint: Name is the relative,
// slash-separated name that enters the hash; Path is where the file is.
type StoreFile struct {
	Name string
	Path string
}

// HashFiles returns the lower-case hex SHA-256 of a set of files: the names
// sorted, then every name, then every size, then every content, each part
// followed by a NUL byte. A file that is not regular, is replaced, or changes
// size while it is hashed fails the call. It reads only and honours ctx.
// Errors name the base name only.
func HashFiles(ctx context.Context, files []StoreFile) (string, error) {
	sorted := append([]StoreFile(nil), files...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	sizes := make([]int64, len(sorted))
	for i, file := range sorted {
		info, err := regularFile(file.Path)
		if err != nil {
			return "", err
		}
		sizes[i] = info.Size()
	}
	hash := sha256.New()
	for _, file := range sorted {
		writePart(hash, file.Name)
	}
	for _, size := range sizes {
		writePart(hash, strconv.FormatInt(size, 10))
	}
	for i, file := range sorted {
		if err := hashContent(ctx, hash, file.Path, sizes[i]); err != nil {
			return "", err
		}
		_, _ = hash.Write([]byte{0})
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// FingerprintSQLite hashes the main file of a SQLite database under its base
// name. It refuses a database with side files (ErrSideFiles and
// ports.ErrStoreInUse), like OpenSQLite, because the main file alone would
// not be its state.
func FingerprintSQLite(ctx context.Context, path string) (string, error) {
	isSQLite, err := IsSQLite(path)
	if err != nil {
		return "", err
	}
	if !isSQLite {
		return "", fmt.Errorf("%w: %q", ErrNotSQLite, filepath.Base(path))
	}
	if err := checkSideFiles(path); err != nil {
		return "", fmt.Errorf("%w: %w", ports.ErrStoreInUse, err)
	}
	sum, err := HashFiles(ctx, []StoreFile{{Name: filepath.Base(path), Path: path}})
	if err != nil {
		return "", err
	}
	if err := checkSideFiles(path); err != nil {
		return "", fmt.Errorf("%w: %w: %q got side files; retry", ports.ErrStoreInUse, ErrChanged, filepath.Base(path))
	}
	return sum, nil
}

func writePart(w io.Writer, part string) {
	_, _ = io.WriteString(w, part)
	_, _ = w.Write([]byte{0})
}

func regularFile(path string) (os.FileInfo, error) {
	base := filepath.Base(path)
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("%q is not accessible: %w", base, causeOf(err))
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%q is not a regular file", base)
	}
	return info, nil
}

// hashContent copies exactly size bytes of path into w and fails when the
// file is shorter, longer, or replaced.
func hashContent(ctx context.Context, w io.Writer, path string, size int64) error {
	base := filepath.Base(path)
	info, err := regularFile(path)
	if err != nil {
		return err
	}
	if info.Size() != size {
		return fmt.Errorf("%w: %q; retry", ErrChanged, base)
	}
	file, same, err := OpenSame(path, info)
	if err != nil {
		return fmt.Errorf("open %q: %w", base, causeOf(err))
	}
	defer func() { _ = file.Close() }()
	if !same {
		return fmt.Errorf("%w: %q was replaced; retry", ErrChanged, base)
	}
	if _, err := io.CopyN(w, ctxReader{ctx: ctx, r: file}, size); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("%w: %q; retry", ErrChanged, base)
		}
		return fmt.Errorf("read %q: %w", base, causeOf(err))
	}
	var extra [1]byte
	if n, _ := file.Read(extra[:]); n > 0 {
		return fmt.Errorf("%w: %q; retry", ErrChanged, base)
	}
	return nil
}

// ctxReader stops a long copy when ctx ends.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
