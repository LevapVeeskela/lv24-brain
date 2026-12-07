package memutil

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"modernc.org/sqlite"
)

var (
	// ErrNotSQLite marks a file without the SQLite 3 header.
	ErrNotSQLite = errors.New("not a SQLite 3 database")
	// ErrSideFiles marks a database with a -wal, -shm or -journal file next
	// to it: a program has it open or did not close it cleanly.
	ErrSideFiles = errors.New("database is in use")
	// ErrChanged marks a database that changed while it was read.
	ErrChanged = errors.New("database changed while it was read")
)

// sqliteMagic is the first 16 bytes of every SQLite 3 database.
var sqliteMagic = []byte("SQLite format 3\x00")

// sideSuffixes are the files SQLite keeps next to a database in use. An
// empty -journal is the one exception (see checkSideFiles).
var sideSuffixes = []string{"-wal", "-shm", "-journal"}

// IsSQLite reports whether the file at path starts with the SQLite 3 header.
func IsSQLite(path string) (bool, error) {
	header, err := readHeader(path, len(sqliteMagic))
	if err != nil {
		return false, err
	}
	return bytes.Equal(header, sqliteMagic), nil
}

// readHeader reads the first size bytes of path. Errors name the base name
// only: the *PathError of the os package carries the whole path.
func readHeader(path string, size int) ([]byte, error) {
	base := filepath.Base(path)
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("%q is not accessible: %w", base, causeOf(err))
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%q is not a regular file", base)
	}
	file, same, err := OpenSame(path, info)
	if err != nil {
		return nil, fmt.Errorf("open %q: %w", base, causeOf(err))
	}
	if !same {
		return nil, fmt.Errorf("%q was replaced while it was opened", base)
	}
	defer func() { _ = file.Close() }()
	header := make([]byte, size)
	n, err := io.ReadFull(file, header)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("read %q: %w", base, causeOf(err))
	}
	return header[:n], nil
}

// causeOf strips the path of an os *PathError and keeps its cause (which
// still matches os.ErrNotExist and the like).
func causeOf(err error) error {
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		return pathErr.Err
	}
	return err
}

// DB is a read-only connection to a foreign SQLite database.
type DB struct {
	*sql.DB
	path      string
	immutable bool
	size      int64
	modTime   time.Time
}

// OpenSQLite opens a foreign database so that nothing is ever written next
// to it:
//
//   - A database with a -wal, -shm or non-empty -journal side file is
//     refused (ErrSideFiles): a program holds it open or crashed mid-write,
//     and reading it in place could make SQLite create, replay or delete
//     those files. The owner closes the program or copies the store. An
//     empty -journal (journal_mode=TRUNCATE leaves one after every commit) is
//     not a hot journal and is accepted. A store in journal_mode=PERSIST (a
//     non-empty journal stays) or one that keeps its -wal after close is
//     refused and must be copied.
//   - A database in rollback-journal mode is opened with mode=ro and
//     query_only: a reader takes shared locks and creates no file.
//   - A database in WAL mode (header bytes 18/19 = 2) without side files was
//     closed cleanly, so the main file holds every change. Opening it even
//     read-only would make SQLite create -wal and -shm, so it is opened with
//     immutable=1 (no locks, no side files) and Stable must be called after
//     the reads: it fails when side files appeared or the file changed.
//
// Errors name the base name only.
func OpenSQLite(ctx context.Context, path string) (*DB, error) {
	base := filepath.Base(path)
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("%q is not accessible: %w", base, causeOf(err))
	}
	header, err := readHeader(path, 100)
	if err != nil {
		return nil, err
	}
	if len(header) < 100 || !bytes.Equal(header[:16], sqliteMagic) {
		return nil, fmt.Errorf("%w: %q", ErrNotSQLite, base)
	}
	if err := checkSideFiles(path); err != nil {
		return nil, err
	}
	wal := header[18] == 2 || header[19] == 2
	db := &DB{path: path, immutable: wal, size: info.Size(), modTime: info.ModTime()}
	connector, err := sqlite.NewConnector(sqliteDSN(path, wal))
	if err != nil {
		return nil, fmt.Errorf("open %q read-only: %w", base, err)
	}
	db.DB = sql.OpenDB(connector)
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := db.verifyQueryOnly(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open %q read-only: %w", base, err)
	}
	return db, nil
}

func (db *DB) verifyQueryOnly(ctx context.Context) error {
	var queryOnly int
	if err := db.QueryRowContext(ctx, "PRAGMA query_only").Scan(&queryOnly); err != nil {
		return err
	}
	if queryOnly != 1 {
		return errors.New("refusing a writable SQLite connection")
	}
	return nil
}

// Stable reports ErrChanged when the database got side files or changed
// size or modification time since it was opened. Sources call it before
// they return a batch read through an immutable connection.
func (db *DB) Stable() error {
	if err := checkSideFiles(db.path); err != nil {
		return fmt.Errorf("%w: %q got side files; retry when the program that writes it is closed", ErrChanged, filepath.Base(db.path))
	}
	info, err := os.Lstat(db.path)
	if err != nil || info.Size() != db.size || !info.ModTime().Equal(db.modTime) {
		return fmt.Errorf("%w: %q; retry", ErrChanged, filepath.Base(db.path))
	}
	return nil
}

func checkSideFiles(path string) error {
	base := filepath.Base(path)
	for _, suffix := range sideSuffixes {
		info, err := os.Lstat(path + suffix)
		if err != nil {
			continue
		}
		if suffix == "-journal" && info.Mode().IsRegular() && info.Size() == 0 {
			// An empty rollback journal is not hot: nothing to replay.
			continue
		}
		return fmt.Errorf("%w: %q has a %q side file, so a program has it open or did not close it cleanly; "+
			"close that program, or copy the database together with its side files to another folder "+
			"(or run PRAGMA wal_checkpoint(TRUNCATE) on a copy) and point \"path\" at the copy",
			ErrSideFiles, base, base+suffix)
	}
	return nil
}

// sqliteDSN builds the URI filename; '%', '?' and '#' in the path are
// escaped so they cannot start URI parameters.
func sqliteDSN(path string, immutable bool) string {
	escaped := strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23").Replace(filepath.ToSlash(path))
	dsn := "file:" + escaped + "?mode=ro"
	if immutable {
		dsn += "&immutable=1"
	}
	return dsn + "&_pragma=query_only(1)"
}

// Column is one column of a table as PRAGMA table_info reports it.
type Column struct {
	Name string
	Type string
	PK   int
}

// TableColumns returns the columns of table keyed by lower-case name. The
// table name is bound as a parameter, never interpolated.
func TableColumns(ctx context.Context, db *sql.DB, table string) (map[string]Column, error) {
	rows, err := db.QueryContext(ctx, "SELECT name, type, pk FROM pragma_table_info(?)", table)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	columns := map[string]Column{}
	for rows.Next() {
		var column Column
		if err := rows.Scan(&column.Name, &column.Type, &column.PK); err != nil {
			return nil, err
		}
		columns[strings.ToLower(column.Name)] = column
	}
	return columns, rows.Err()
}

// QuoteIdent quotes an identifier for SQL. Callers validate names first;
// quoting is the second fence.
func QuoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}
