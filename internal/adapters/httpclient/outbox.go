package httpclient

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// FileOutbox is the file-backed outbox of server mode: one JSON file per
// queued request in <config-dir>/outbox/<ulid>.json (spec S1 §6.6).
//
// New files are written atomically (temp file and rename) with mode 0600 in a
// 0700 directory; Update rewrites an existing file in place so it can never
// recreate an entry removed meanwhile. On Windows the modes map only to the read-only attribute;
// privacy comes from the per-user profile ACL, as for machine.json. A file
// holds the request body as sent (already redacted by the use case), the
// idempotency key and a digest of the server URL: never a token or any other
// credential, and never response text.
type FileOutbox struct {
	dir         string
	maxEntries  int
	maxBytes    int64
	maxEntry    int64
	maxRejected int
	staleLock   time.Duration
	now         func() time.Time
}

const (
	// OutboxDirName is the queue directory under the per-user config dir.
	OutboxDirName = "outbox"
	// DefaultOutboxMaxEntries and DefaultOutboxMaxBytes bound the queue.
	DefaultOutboxMaxEntries = 500
	DefaultOutboxMaxBytes   = 20 << 20
	// DefaultOutboxMaxEntryBytes bounds one entry file, written or read.
	DefaultOutboxMaxEntryBytes = 4 << 20
	// DefaultOutboxMaxRejected bounds outbox/rejected/.
	DefaultOutboxMaxRejected = 50
	// DefaultOutboxStaleLock is when a replay claim left by a dead process
	// may be taken over. A replay is bounded well below it.
	DefaultOutboxStaleLock = 5 * time.Minute

	outboxVersion     = 1
	outboxRejectedDir = "rejected"
	outboxLockName    = ".replay.lock"
	// outboxReclaimSuffix names the short-lived guard that serializes the
	// takeover of a stale lock; a guard older than outboxStaleReclaim is
	// left by a dead process and removed.
	outboxReclaimSuffix = ".reclaim"
	outboxStaleReclaim  = time.Minute
	outboxTempPrefix    = ".tmp-"
	outboxRemoveTries   = 20
	outboxRemoveBackoff = 5 * time.Millisecond
	// outboxTempMaxAge is when an abandoned temp file is removed.
	outboxTempMaxAge   = time.Hour
	outboxProjectsName = "projects.json"
	outboxMaxProjects  = 200
	outboxDirMode      = 0o700
	outboxFileMode     = 0o600
)

var (
	_ ports.Outbox         = (*FileOutbox)(nil)
	_ ports.OutboxProjects = (*FileOutbox)(nil)

	outboxKeyPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

	// stampMu and lastStamp keep entry ids strictly increasing within one
	// process, so entries queued in the same millisecond keep their order.
	stampMu   sync.Mutex
	lastStamp time.Time
)

// NewFileOutbox returns the outbox under configDir/outbox with the default
// limits. Nothing is created until the first write.
func NewFileOutbox(configDir string) *FileOutbox {
	return &FileOutbox{
		dir:         filepath.Join(configDir, OutboxDirName),
		maxEntries:  DefaultOutboxMaxEntries,
		maxBytes:    DefaultOutboxMaxBytes,
		maxEntry:    DefaultOutboxMaxEntryBytes,
		maxRejected: DefaultOutboxMaxRejected,
		staleLock:   DefaultOutboxStaleLock,
		now:         time.Now,
	}
}

// Dir is the queue directory.
func (o *FileOutbox) Dir() string { return o.dir }

// outboxFile is the on-disk JSON shape of one entry.
type outboxFile struct {
	Version        int              `json:"version"`
	ID             string           `json:"id"`
	CreatedAt      time.Time        `json:"created_at"`
	Server         string           `json:"server"`
	Method         string           `json:"method"`
	Path           string           `json:"path"`
	Body           json.RawMessage  `json:"body"`
	IdempotencyKey string           `json:"idempotency_key"`
	Kind           ports.OutboxKind `json:"kind"`
	Attempts       int              `json:"attempts"`
	LastError      string           `json:"last_error,omitempty"`
}

func toOutboxFile(entry ports.OutboxEntry) outboxFile {
	return outboxFile{
		Version: outboxVersion, ID: entry.ID, CreatedAt: entry.CreatedAt.UTC(), Server: entry.Server,
		Method: entry.Method, Path: entry.Path, Body: json.RawMessage(entry.Body),
		IdempotencyKey: entry.IdempotencyKey, Kind: entry.Kind, Attempts: entry.Attempts, LastError: entry.LastError,
	}
}

func (f outboxFile) entry() ports.OutboxEntry {
	return ports.OutboxEntry{
		ID: f.ID, CreatedAt: f.CreatedAt, Server: f.Server, Method: f.Method, Path: f.Path,
		Body: []byte(f.Body), IdempotencyKey: f.IdempotencyKey, Kind: f.Kind,
		Attempts: f.Attempts, LastError: f.LastError,
	}
}

// validateNewEntry checks an entry before it is queued: the request must be
// an allowed record create (ports.ValidateOutboxRequest) and the stored
// fields well formed. The id and time are assigned by Enqueue.
func validateNewEntry(entry ports.OutboxEntry) error {
	if err := ports.ValidateOutboxRequest(entry.Method, entry.Path, entry.Kind); err != nil {
		return domain.NewValidationError("outbox.request", err.Error())
	}
	return validateStoredEntry(entry)
}

// validateStoredEntry checks the fields a stored entry needs to be listed.
// Method, path and kind are not checked here: a replay checks them against
// the allow-list and moves a tampered entry to rejected/ instead of leaving
// it in the queue.
func validateStoredEntry(entry ports.OutboxEntry) error {
	switch {
	case strings.TrimSpace(entry.Server) == "":
		return domain.NewValidationError("outbox.server", "is required")
	case !outboxKeyPattern.MatchString(entry.IdempotencyKey):
		return domain.NewValidationError("outbox.idempotency_key", "must be 1-128 characters of [A-Za-z0-9._:-]")
	case len(bytes.TrimSpace(entry.Body)) == 0 || !json.Valid(entry.Body):
		return domain.NewValidationError("outbox.body", "must be a JSON document")
	case entry.Attempts < 0:
		return domain.NewValidationError("outbox.attempts", "must not be negative")
	}
	return nil
}

func (f outboxFile) validate(name string) error {
	if f.Version != outboxVersion {
		return fmt.Errorf("unsupported version %d", f.Version)
	}
	if !domain.IsULID(f.ID) || f.ID+".json" != name {
		return errors.New("id does not match the file name")
	}
	if f.CreatedAt.IsZero() {
		return errors.New("created_at is missing")
	}
	return validateStoredEntry(f.entry())
}

// nextStamp returns a whole-millisecond UTC time strictly after the previous
// one handed out by this process.
func (o *FileOutbox) nextStamp() time.Time {
	stampMu.Lock()
	defer stampMu.Unlock()
	now := o.now().UTC().Truncate(time.Millisecond)
	if !now.After(lastStamp) {
		now = lastStamp.Add(time.Millisecond)
	}
	lastStamp = now
	return now
}

// Enqueue stores a new entry. It assigns the id and creation time, then
// applies the limits: when the queue is full the oldest events entries are
// dropped first, then the oldest entries of any kind. The new entry itself is
// never dropped.
func (o *FileOutbox) Enqueue(entry ports.OutboxEntry) (int, error) {
	if err := validateNewEntry(entry); err != nil {
		return 0, err
	}
	entry.CreatedAt = o.nextStamp()
	id, err := domain.NewULID(entry.CreatedAt)
	if err != nil {
		return 0, err
	}
	entry.ID = id
	raw, err := json.Marshal(toOutboxFile(entry))
	if err != nil {
		return 0, fmt.Errorf("outbox: encode entry: %w", err)
	}
	if limit := min(o.maxEntry, o.maxBytes); int64(len(raw)) > limit {
		return 0, fmt.Errorf("outbox: entry of %d bytes exceeds the entry limit of %d bytes", len(raw), limit)
	}
	if err := os.MkdirAll(o.dir, outboxDirMode); err != nil {
		return 0, fmt.Errorf("outbox: create directory: %w", err)
	}
	dropped, err := o.makeRoom(int64(len(raw)))
	if err != nil {
		return dropped, err
	}
	return dropped, writeAtomic(o.dir, entry.ID+".json", raw)
}

// queuedFile is a queue file seen by the limit check.
type queuedFile struct {
	name string
	size int64
	kind ports.OutboxKind
}

// makeRoom drops old entries until one more entry of size bytes fits. Entries
// of every server count. A file that cannot be removed (another process has
// it open) is skipped; the new entry is still written.
func (o *FileOutbox) makeRoom(size int64) (int, error) {
	files, _, err := o.queuedFiles()
	if err != nil {
		return 0, err
	}
	total := size
	for _, file := range files {
		total += file.size
	}
	if len(files)+1 <= o.maxEntries && total <= o.maxBytes {
		return 0, nil
	}
	for i := range files {
		files[i].kind = o.fileKind(files[i].name)
	}
	dropped := 0
	for _, eventsFirst := range []bool{true, false} {
		for i := range files {
			if len(files)-dropped+1 <= o.maxEntries && total <= o.maxBytes {
				return dropped, nil
			}
			file := &files[i]
			if file.name == "" || (eventsFirst && file.kind != ports.OutboxEvents) {
				continue
			}
			if err := os.Remove(filepath.Join(o.dir, file.name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				continue
			}
			total -= file.size
			file.name = ""
			dropped++
		}
	}
	return dropped, nil
}

// queuedFiles lists the regular queue files (oldest first) with their sizes,
// and separately the queue names that are not regular files (symlinks,
// directories, devices), which are never read.
func (o *FileOutbox) queuedFiles() ([]queuedFile, []string, error) {
	entries, err := os.ReadDir(o.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("outbox: read directory: %w", err)
	}
	var files []queuedFile
	var irregular []string
	for _, entry := range entries {
		if !isQueueFileName(entry.Name()) {
			continue
		}
		if !entry.Type().IsRegular() {
			irregular = append(irregular, entry.Name())
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		files = append(files, queuedFile{name: entry.Name(), size: info.Size()})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].name < files[j].name })
	sort.Strings(irregular)
	return files, irregular, nil
}

func isQueueFileName(name string) bool {
	return strings.HasSuffix(name, ".json") && !strings.HasPrefix(name, ".") && name != outboxProjectsName
}

// Pending reports whether any queue file exists. It reads names only.
func (o *FileOutbox) Pending() (bool, error) {
	files, irregular, err := o.queuedFiles()
	return len(files)+len(irregular) > 0, err
}

// fileKind reads the kind of a queue file; an unreadable file counts as a
// regular entry, so it is dropped with the oldest entries, not first.
func (o *FileOutbox) fileKind(name string) ports.OutboxKind {
	raw, err := o.readRegular(filepath.Join(o.dir, name))
	if err != nil {
		return ""
	}
	var file struct {
		Kind ports.OutboxKind `json:"kind"`
	}
	if json.Unmarshal(raw, &file) != nil {
		return ""
	}
	return file.Kind
}

// List returns the valid entries in creation order and the files it could
// not use. Each file is read once. A corrupt, oversized or non-regular file
// is reported, never removed and never sent. Temp files abandoned for more
// than an hour are removed.
func (o *FileOutbox) List() ([]ports.OutboxEntry, []ports.OutboxProblem, error) {
	o.sweepTemp(o.dir)
	files, irregular, err := o.queuedFiles()
	if err != nil {
		return nil, nil, err
	}
	var entries []ports.OutboxEntry
	var problems []ports.OutboxProblem
	for _, name := range irregular {
		problems = append(problems, ports.OutboxProblem{Name: name, Reason: "not a regular file"})
	}
	for _, file := range files {
		entry, err := o.readEntry(file.name)
		if errors.Is(err, fs.ErrNotExist) {
			continue // removed by a concurrent replay or drop
		}
		if err != nil {
			problems = append(problems, ports.OutboxProblem{Name: file.name, Reason: err.Error()})
			continue
		}
		entries = append(entries, entry)
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if !entries[i].CreatedAt.Equal(entries[j].CreatedAt) {
			return entries[i].CreatedAt.Before(entries[j].CreatedAt)
		}
		return entries[i].ID < entries[j].ID
	})
	return entries, problems, nil
}

func (o *FileOutbox) readEntry(name string) (ports.OutboxEntry, error) {
	raw, err := o.readRegular(filepath.Join(o.dir, name))
	if err != nil {
		return ports.OutboxEntry{}, err
	}
	var file outboxFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return ports.OutboxEntry{}, errors.New("not a valid entry file")
	}
	if err := file.validate(name); err != nil {
		return ports.OutboxEntry{}, err
	}
	return file.entry(), nil
}

// readRegular reads a regular file of at most maxEntry bytes. It refuses a
// symlink or any other non-regular file, also one swapped in between the
// check and the open.
func (o *FileOutbox) readRegular(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	if info.Size() > o.maxEntry {
		return nil, fmt.Errorf("larger than the entry limit of %d bytes", o.maxEntry)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	opened, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(info, opened) {
		return nil, errors.New("file changed while it was read")
	}
	raw, err := io.ReadAll(io.LimitReader(file, o.maxEntry+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > o.maxEntry {
		return nil, fmt.Errorf("larger than the entry limit of %d bytes", o.maxEntry)
	}
	return raw, nil
}

// sweepTemp removes temp files in dir older than outboxTempMaxAge: what a
// writer that died between create and rename left behind.
func (o *FileOutbox) sweepTemp(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), outboxTempPrefix) || !entry.Type().IsRegular() {
			continue
		}
		if info, err := entry.Info(); err == nil && o.now().Sub(info.ModTime()) > outboxTempMaxAge {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
}

// Update rewrites an existing entry (attempt count and last error class) in
// place. It opens the file without O_CREATE, so an entry removed meanwhile
// (sent, rejected or dropped by the limits) is never recreated, whatever the
// timing. A crash during the write can leave the file corrupt; it is then
// reported and skipped like any corrupt file.
func (o *FileOutbox) Update(entry ports.OutboxEntry) error {
	if !domain.IsULID(entry.ID) {
		return domain.NewValidationError("outbox.id", "is not an entry id")
	}
	if err := validateStoredEntry(entry); err != nil {
		return err
	}
	raw, err := json.Marshal(toOutboxFile(entry))
	if err != nil {
		return fmt.Errorf("outbox: encode entry: %w", err)
	}
	path := filepath.Join(o.dir, entry.ID+".json")
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		if err == nil || errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("outbox: update entry: %w", err)
	}
	if _, err := file.WriteAt(raw, 0); err != nil {
		_ = file.Close()
		return fmt.Errorf("outbox: update entry: %w", err)
	}
	if err := file.Truncate(int64(len(raw))); err != nil {
		_ = file.Close()
		return fmt.Errorf("outbox: update entry: %w", err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return fmt.Errorf("outbox: update entry: %w", err)
	}
	return file.Close()
}

// Remove deletes a sent entry; a missing file is not an error.
func (o *FileOutbox) Remove(id string) error {
	if !domain.IsULID(id) {
		return domain.NewValidationError("outbox.id", "is not an entry id")
	}
	if err := os.Remove(filepath.Join(o.dir, id+".json")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("outbox: remove entry: %w", err)
	}
	return nil
}

// Reject moves an entry the server refused to outbox/rejected/, keeping at
// most maxRejected files there (the oldest go first).
func (o *FileOutbox) Reject(entry ports.OutboxEntry) (int, error) {
	if !domain.IsULID(entry.ID) {
		return 0, domain.NewValidationError("outbox.id", "is not an entry id")
	}
	dir := filepath.Join(o.dir, outboxRejectedDir)
	if err := os.MkdirAll(dir, outboxDirMode); err != nil {
		return 0, fmt.Errorf("outbox: create rejected directory: %w", err)
	}
	raw, err := json.Marshal(toOutboxFile(entry))
	if err != nil {
		return 0, fmt.Errorf("outbox: encode entry: %w", err)
	}
	if err := writeAtomic(dir, entry.ID+".json", raw); err != nil {
		return 0, err
	}
	if err := o.Remove(entry.ID); err != nil {
		return 0, err
	}
	o.sweepTemp(dir)
	return trimOldest(dir, o.maxRejected)
}

// trimOldest keeps the newest keep *.json files in dir.
func trimOldest(dir string, keep int) (int, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, fmt.Errorf("outbox: read rejected directory: %w", err)
	}
	var names []string
	for _, entry := range entries {
		if isQueueFileName(entry.Name()) {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	removed := 0
	for len(names)-removed > keep {
		if err := os.Remove(filepath.Join(dir, names[removed])); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return removed, fmt.Errorf("outbox: trim rejected entries: %w", err)
		}
		removed++
	}
	return removed, nil
}

// Lock claims the queue for one replay. The claim is an exclusively created
// lock file holding a random token; it returns ports.ErrOutboxBusy while
// another live process holds it. A claim older than the stale age is taken
// over. The release function removes the lock only while it is still ours.
func (o *FileOutbox) Lock() (func(), error) {
	if err := os.MkdirAll(o.dir, outboxDirMode); err != nil {
		return nil, fmt.Errorf("outbox: create directory: %w", err)
	}
	path := filepath.Join(o.dir, outboxLockName)
	token, err := randomHex(16)
	if err != nil {
		return nil, err
	}
	for attempt := 0; attempt < 2; attempt++ {
		created, err := createExclusiveRetrying(path, []byte(token))
		if err != nil {
			return nil, err
		}
		if created {
			return func() { releaseLock(path, token) }, nil
		}
		if !o.reclaimStaleLock(path) {
			return nil, ports.ErrOutboxBusy
		}
	}
	return nil, ports.ErrOutboxBusy
}

// reclaimStaleLock removes a stale lock and reports whether the caller may
// try to create it again. It never renames: on Windows a rename replaces its
// target, so it could overwrite a third process's fresh lock. The takeover
// runs under a guard file created exclusively, so only one process removes
// the stale lock, and it removes it only while it still holds the content and
// the time it found stale. A fresh lock can only be created after that
// removal, by an exclusive create, so it is never removed here.
func (o *FileOutbox) reclaimStaleLock(path string) bool {
	seen, stale := o.staleLockContent(path)
	if !stale {
		return seen == nil
	}
	guard := path + outboxReclaimSuffix
	token, err := randomHex(16)
	if err != nil {
		return false
	}
	created, err := createExclusive(guard, []byte(token))
	if err != nil {
		return false
	}
	if !created {
		if info, err := os.Lstat(guard); err == nil && o.now().Sub(info.ModTime()) > outboxStaleReclaim {
			// A process died inside the takeover; the next replay retries.
			_ = os.Remove(guard)
		}
		return false
	}
	defer releaseLock(guard, token)
	again, stillStale := o.staleLockContent(path)
	if again == nil && !stillStale {
		return true // gone meanwhile
	}
	if !stillStale || !bytes.Equal(again, seen) {
		return false
	}
	return removeRetrying(path)
}

// removeRetrying removes path, retrying briefly: on Windows a file another
// process has open for reading cannot be deleted for that moment.
func removeRetrying(path string) bool {
	for try := 0; try < outboxRemoveTries; try++ {
		err := os.Remove(path)
		if err == nil || errors.Is(err, fs.ErrNotExist) {
			return true
		}
		time.Sleep(outboxRemoveBackoff)
	}
	return false
}

// staleLockContent returns the content of the lock at path and whether it is
// older than the stale age. A missing lock returns nil content and false.
func (o *FileOutbox) staleLockContent(path string) ([]byte, bool) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false
	}
	if err != nil {
		return []byte{}, false
	}
	content, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false
	}
	if err != nil {
		return []byte{}, false
	}
	return content, o.now().Sub(info.ModTime()) >= o.staleLock
}

func releaseLock(path, token string) {
	if current, err := os.ReadFile(path); err == nil && string(current) == token {
		removeRetrying(path)
	}
}

// createExclusiveRetrying is createExclusive that retries briefly on an
// error other than "exists": on Windows a lock that is being deleted refuses
// a new create with "access denied" for that moment.
func createExclusiveRetrying(path string, content []byte) (bool, error) {
	var err error
	for try := 0; try < outboxRemoveTries; try++ {
		var created bool
		if created, err = createExclusive(path, content); err == nil {
			return created, nil
		}
		time.Sleep(outboxRemoveBackoff)
	}
	return false, err
}

// createExclusive creates path with content unless it exists.
func createExclusive(path string, content []byte) (bool, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, outboxFileMode)
	if errors.Is(err, fs.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("outbox: create lock: %w", err)
	}
	if _, err := file.Write(content); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return false, fmt.Errorf("outbox: write lock: %w", err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return false, fmt.Errorf("outbox: write lock: %w", err)
	}
	return true, nil
}

// writeAtomic writes raw to dir/name through a temp file and a rename.
func writeAtomic(dir, name string, raw []byte) error {
	return writeAtomicAs("outbox", outboxTempPrefix, dir, name, raw)
}

// writeAtomicAs writes raw to dir/name through a temp file named
// tempPrefix*, with user-only permissions; errors start with label.
func writeAtomicAs(label, tempPrefix, dir, name string, raw []byte) error {
	tmp, err := os.CreateTemp(dir, tempPrefix+"*")
	if err != nil {
		return fmt.Errorf("%s: create temp file: %w", label, err)
	}
	tmpName := tmp.Name()
	cleanup := func(err error) error {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("%s: write %s: %w", label, name, err)
	}
	if _, err := tmp.Write(raw); err != nil {
		return cleanup(err)
	}
	if err := tmp.Sync(); err != nil {
		return cleanup(err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("%s: write %s: %w", label, name, err)
	}
	if err := os.Chmod(tmpName, outboxFileMode); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("%s: set permissions on %s: %w", label, name, err)
	}
	if err := os.Rename(tmpName, filepath.Join(dir, name)); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("%s: publish %s: %w", label, name, err)
	}
	return nil
}

func randomHex(n int) (string, error) {
	raw := make([]byte, n)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("outbox: random: %w", err)
	}
	return hex.EncodeToString(raw), nil
}

// projectHint is one remembered checkout -> project resolution.
type projectHint struct {
	Server  string    `json:"server"`
	Path    string    `json:"path"`
	Project string    `json:"project"`
	At      time.Time `json:"at"`
}

type projectHints struct {
	Version int           `json:"version"`
	Hints   []projectHint `json:"hints"`
}

// RememberProject records that path resolved to projectID on server. The
// file keeps the newest outboxMaxProjects hints; an unchanged hint younger
// than a day is not rewritten, so a hook rarely writes it.
func (o *FileOutbox) RememberProject(server, path, projectID string) error {
	if strings.TrimSpace(server) == "" || strings.TrimSpace(path) == "" || strings.TrimSpace(projectID) == "" {
		return domain.NewValidationError("outbox.project", "server, path and project are required")
	}
	hints := o.readHints()
	now := o.now().UTC()
	kept := make([]projectHint, 0, len(hints.Hints)+1)
	for _, hint := range hints.Hints {
		if hint.Server == server && hint.Path == path {
			if hint.Project == projectID && now.Sub(hint.At) < 24*time.Hour {
				return nil
			}
			continue
		}
		kept = append(kept, hint)
	}
	kept = append(kept, projectHint{Server: server, Path: path, Project: projectID, At: now})
	sort.SliceStable(kept, func(i, j int) bool { return kept[i].At.After(kept[j].At) })
	if len(kept) > outboxMaxProjects {
		kept = kept[:outboxMaxProjects]
	}
	raw, err := json.Marshal(projectHints{Version: outboxVersion, Hints: kept})
	if err != nil {
		return fmt.Errorf("outbox: encode project hints: %w", err)
	}
	if err := os.MkdirAll(o.dir, outboxDirMode); err != nil {
		return fmt.Errorf("outbox: create directory: %w", err)
	}
	return writeAtomic(o.dir, outboxProjectsName, raw)
}

// Projects returns the remembered path -> project map for server. A missing
// or unreadable file is an empty map: hints are a convenience.
func (o *FileOutbox) Projects(server string) (map[string]string, error) {
	out := map[string]string{}
	for _, hint := range o.readHints().Hints {
		if hint.Server == server {
			out[hint.Path] = hint.Project
		}
	}
	return out, nil
}

func (o *FileOutbox) readHints() projectHints {
	raw, err := os.ReadFile(filepath.Join(o.dir, outboxProjectsName))
	if err != nil {
		return projectHints{}
	}
	var hints projectHints
	if json.Unmarshal(raw, &hints) != nil || hints.Version != outboxVersion {
		return projectHints{}
	}
	return hints
}
