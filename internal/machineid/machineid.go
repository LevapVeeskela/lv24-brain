// Package machineid keeps the stable per-machine id in machine.json in the
// per-user config directory. The id is a ULID created on first use and never
// replaced afterwards; one machine has one id across all data directories.
//
// Creation publishes a fully written temp file with an exclusive hard link.
// On a filesystem without hard links it falls back to an exclusive create of
// machine.json; a reader that meets the file empty or half-written in that
// window retries the read a few times before reporting it as corrupt.
//
// Permissions: the directory is created 0700 and the file 0600. On Unix that
// makes the file private to the user. On Windows Go maps the mode only to the
// read-only attribute; privacy comes from the ACL the file inherits from the
// user profile directory, which is private to the user by default. Nothing
// more is done there.
package machineid

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// FileName is the machine id file in the per-user config directory.
const FileName = "machine.json"

const (
	dirMode  fs.FileMode = 0o700
	fileMode fs.FileMode = 0o600

	// readAttempts and readRetryDelay bound how long a reader waits for a
	// file another process is still writing (exclusive-create fallback).
	readAttempts   = 5
	readRetryDelay = 20 * time.Millisecond
)

// ErrCorrupt marks a machine.json that exists but cannot be used. It is never
// replaced automatically: a new id would split this machine's history.
var ErrCorrupt = errors.New("machine id file is corrupt")

// corruptError is an ErrCorrupt with its reason. Partial marks content that
// may still be being written (empty or not valid JSON), which a reader
// retries; a well-formed file with a bad id is corrupt at once.
type corruptError struct {
	path    string
	reason  string
	partial bool
}

func (e *corruptError) Error() string {
	return fmt.Sprintf("%v: %s: %s; fix or move the file aside to create a new machine id",
		ErrCorrupt, e.path, e.reason)
}

func (e *corruptError) Unwrap() error { return ErrCorrupt }

// fileContent is the JSON shape of machine.json. Unknown fields are ignored.
type fileContent struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
}

// Source resolves the machine id and identity. Every dependency is a field so
// tests inject the directory, clock, id generator and host name.
type Source struct {
	Dir      string
	Now      func() time.Time
	NewID    func(time.Time) (string, error)
	Hostname func() (string, error)
	GOOS     string
	GOARCH   string

	// link publishes the temp file; nil means os.Link. sleep waits between
	// read retries; nil means time.Sleep. Both are test seams.
	link  func(oldname, newname string) error
	sleep func(time.Duration)
}

// New returns a Source for dir with the real clock, ULID generator, host
// name and runtime platform.
func New(dir string) Source {
	return Source{
		Dir:      dir,
		Now:      time.Now,
		NewID:    domain.NewULID,
		Hostname: os.Hostname,
		GOOS:     runtime.GOOS,
		GOARCH:   runtime.GOARCH,
	}
}

// DefaultDir returns <home>/.config/lv24-brain, the per-user directory that
// holds the second config pointer on every OS. It is used instead of
// %APPDATA% on Windows because processes of packaged (MSIX) apps see a
// virtualized %APPDATA%, which would give them a different machine id.
func DefaultDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("machineid: resolve home directory: %w", err)
	}
	return filepath.Join(home, ".config", "lv24-brain"), nil
}

// Path returns the machine.json path.
func (s Source) Path() string {
	return filepath.Join(s.Dir, FileName)
}

// ID returns the machine id, creating machine.json on first use. Two
// processes creating it at once both return the id that won.
func (s Source) ID() (string, error) {
	if s.Dir == "" {
		return "", errors.New("machineid: directory is not set")
	}
	id, err := s.readSettled()
	if err == nil || !errors.Is(err, fs.ErrNotExist) {
		return id, err
	}
	if err := s.create(); err != nil {
		return "", err
	}
	return s.readSettled()
}

// Machine returns this machine's identity. Name is configuredName (machine_id
// from brain.yaml) when it is not blank, else the OS host name.
func (s Source) Machine(configuredName string) (domain.Machine, error) {
	id, err := s.ID()
	if err != nil {
		return domain.Machine{}, err
	}
	name := strings.TrimSpace(configuredName)
	if name == "" {
		host, err := s.Hostname()
		if err != nil {
			return domain.Machine{}, fmt.Errorf("machineid: resolve host name: %w", err)
		}
		name = strings.TrimSpace(host)
	}
	machine := domain.Machine{ID: id, Name: name, OS: s.GOOS, Arch: s.GOARCH}
	if err := machine.Validate(); err != nil {
		return domain.Machine{}, fmt.Errorf("machineid: %w", err)
	}
	return machine, nil
}

// readSettled reads machine.json, retrying up to readAttempts times while the
// content looks partially written. Any other result returns at once.
func (s Source) readSettled() (string, error) {
	for attempt := 1; ; attempt++ {
		id, err := s.read()
		var corrupt *corruptError
		if attempt >= readAttempts || !errors.As(err, &corrupt) || !corrupt.partial {
			return id, err
		}
		s.wait(readRetryDelay)
	}
}

// read loads and checks machine.json. A missing file returns an error that
// wraps fs.ErrNotExist; any unusable content wraps ErrCorrupt.
func (s Source) read() (string, error) {
	path := s.Path()
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("machineid: read %s: %w", path, err)
	}
	if strings.TrimSpace(string(raw)) == "" {
		return "", &corruptError{path: path, reason: "the file is empty", partial: true}
	}
	var content fileContent
	if err := json.Unmarshal(raw, &content); err != nil {
		return "", &corruptError{path: path, reason: fmt.Sprintf("invalid JSON: %v", err), partial: true}
	}
	if !domain.IsULID(content.ID) {
		return "", &corruptError{path: path, reason: fmt.Sprintf("id %q is not a lowercase ULID", content.ID)}
	}
	return content.ID, nil
}

// create writes a new id to a temp file and publishes it with a hard link,
// which fails when machine.json already exists. When the filesystem cannot
// link, it falls back to an exclusive create. A lost race is not an error:
// the caller reads back the winner.
func (s Source) create() error {
	if err := os.MkdirAll(s.Dir, dirMode); err != nil {
		return fmt.Errorf("machineid: create directory %s: %w", s.Dir, err)
	}
	raw, err := s.encodeNew()
	if err != nil {
		return err
	}
	tmpName, err := s.writeTemp(raw)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmpName) }()
	linkErr := s.linkFile(tmpName, s.Path())
	if linkErr == nil || errors.Is(linkErr, fs.ErrExist) {
		return nil
	}
	if err := s.createExclusive(raw); err != nil {
		return fmt.Errorf("machineid: publish %s (link failed: %v): %w", s.Path(), linkErr, err)
	}
	return nil
}

func (s Source) encodeNew() ([]byte, error) {
	now := s.Now().UTC()
	id, err := s.NewID(now)
	if err != nil {
		return nil, fmt.Errorf("machineid: generate id: %w", err)
	}
	raw, err := json.MarshalIndent(fileContent{ID: id, CreatedAt: now}, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("machineid: encode: %w", err)
	}
	return append(raw, '\n'), nil
}

// createExclusive writes raw to a new machine.json. An existing file is a
// lost race, not an error. A failed write removes the partial file so the
// next call can retry.
func (s Source) createExclusive(raw []byte) error {
	path := s.Path()
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, fileMode)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := writeAndClose(file, raw); err != nil {
		_ = os.Remove(path)
		return err
	}
	return nil
}

func (s Source) writeTemp(raw []byte) (string, error) {
	tmp, err := os.CreateTemp(s.Dir, ".machine-*.json")
	if err != nil {
		return "", fmt.Errorf("machineid: create temp file: %w", err)
	}
	name := tmp.Name()
	if err := writeAndClose(tmp, raw); err != nil {
		_ = os.Remove(name)
		return "", fmt.Errorf("machineid: write temp file: %w", err)
	}
	if err := os.Chmod(name, fileMode); err != nil {
		_ = os.Remove(name)
		return "", fmt.Errorf("machineid: set permissions: %w", err)
	}
	return name, nil
}

func (s Source) linkFile(oldname, newname string) error {
	if s.link != nil {
		return s.link(oldname, newname)
	}
	return os.Link(oldname, newname)
}

func (s Source) wait(delay time.Duration) {
	if s.sleep != nil {
		s.sleep(delay)
		return
	}
	time.Sleep(delay)
}

func writeAndClose(file *os.File, raw []byte) error {
	if _, err := file.Write(raw); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}
