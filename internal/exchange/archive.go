package exchange

import (
	"archive/zip"
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Archives over the server API (S4 §10). The server streams an export as a
// zip written in one pass, records first and manifest.json last, and reads an
// uploaded archive from untrusted input. Both sides use the same files and
// manifest as a local bundle, so `brain import` reads a server export and the
// server reads a local `brain export --out x.zip`.

// Bundle file names.
const (
	ManifestFile   = "manifest.json"
	RecordsFile    = "records.jsonl"
	ProjectsFile   = "projects.jsonl"
	TombstonesFile = "tombstones.jsonl"
)

var (
	// ErrArchiveInvalid wraps every refusal of an archive that is not a
	// complete, consistent LvEF zip: not a zip, truncated, an unsafe or
	// duplicate entry name, a missing or unsupported manifest, a file whose
	// size or SHA-256 does not match the manifest, or a malformed line.
	ErrArchiveInvalid = errors.New("exchange: invalid archive")
	// ErrArchiveTooLarge wraps a refusal because of ArchiveLimits.
	ErrArchiveTooLarge = errors.New("exchange: archive exceeds the limits")
)

// ArchiveLimits bound an archive read from untrusted input.
type ArchiveLimits struct {
	// MaxEntries bounds the zip entries, directories included.
	MaxEntries int
	// MaxEntryBytes bounds one decompressed entry.
	MaxEntryBytes int64
	// MaxTotalBytes bounds every decompressed entry together.
	MaxTotalBytes int64
	// MaxLineBytes bounds one JSONL line.
	MaxLineBytes int
	// MaxRecords bounds the record lines.
	MaxRecords int
}

// The archive limits of the server, shared by both directions: an export
// is written within them (ArchiveWriter cuts it otherwise) and an upload is
// read within them, so every export the server completes imports.
const (
	MaxArchiveEntries         = 16
	MaxArchiveBytes     int64 = 256 << 20 // one entry, and all entries together, decompressed
	MaxArchiveLineBytes       = 4 << 20   // one JSONL line, newline included
	MaxArchiveRecords         = 200000
)

// DefaultArchiveLimits are the server's limits for an export and an upload.
func DefaultArchiveLimits() ArchiveLimits {
	return ArchiveLimits{
		MaxEntries:    MaxArchiveEntries,
		MaxEntryBytes: MaxArchiveBytes,
		MaxTotalBytes: MaxArchiveBytes,
		MaxLineBytes:  MaxArchiveLineBytes,
		MaxRecords:    MaxArchiveRecords,
	}
}

// Bundle is a validated archive.
type Bundle struct {
	Manifest Manifest
	Projects []ProjectEntry
	Records  []RecordEntry
}

// ReadArchive validates and parses a zip archive. Nothing is extracted to
// disk: entries are read through the limits, hashed while they are parsed and
// checked against the manifest, which is required. Entries with a safe name
// that are not bundle files are ignored; an unsafe name refuses the archive.
func ReadArchive(ra io.ReaderAt, size int64, limits ArchiveLimits) (Bundle, error) {
	reader, err := zip.NewReader(ra, size)
	if err != nil {
		return Bundle{}, fmt.Errorf("%w: not a complete zip archive: %v", ErrArchiveInvalid, err)
	}
	if limits.MaxEntries > 0 && len(reader.File) > limits.MaxEntries {
		return Bundle{}, fmt.Errorf("%w: %d entries, at most %d", ErrArchiveTooLarge, len(reader.File), limits.MaxEntries)
	}
	files, err := archiveEntries(reader.File, limits)
	if err != nil {
		return Bundle{}, err
	}
	budget := &readBudget{limits: limits}
	manifestFile, ok := files[ManifestFile]
	if !ok {
		return Bundle{}, fmt.Errorf("%w: %s is missing", ErrArchiveInvalid, ManifestFile)
	}
	manifest, err := readManifest(manifestFile, budget)
	if err != nil {
		return Bundle{}, err
	}
	listed := make(map[string]FileEntry, len(manifest.Files))
	for _, entry := range manifest.Files {
		rel, err := bundleRel(entry.Path)
		if err != nil {
			return Bundle{}, fmt.Errorf("%w: %v", ErrArchiveInvalid, err)
		}
		if _, ok := files[rel]; !ok {
			return Bundle{}, fmt.Errorf("%w: the manifest lists %s but the archive has no such entry", ErrArchiveInvalid, entry.Path)
		}
		listed[rel] = entry
	}
	bundle := Bundle{Manifest: manifest}
	for _, name := range []string{RecordsFile, ProjectsFile, TombstonesFile} {
		file, present := files[name]
		if !present {
			continue
		}
		entry, ok := listed[name]
		if !ok {
			return Bundle{}, fmt.Errorf("%w: %s is not listed in the manifest, so it cannot be verified", ErrArchiveInvalid, name)
		}
		if err := readLines(file, entry, budget, func(line []byte, number int) error {
			return bundle.addLine(name, line, number, limits)
		}); err != nil {
			return Bundle{}, err
		}
	}
	if err := checkCounts(manifest, listed, bundle); err != nil {
		return Bundle{}, err
	}
	return bundle, nil
}

// checkCounts requires the line counts of the manifest to match the files it
// lists, so an archive is complete only as the manifest describes it.
func checkCounts(manifest Manifest, listed map[string]FileEntry, bundle Bundle) error {
	if _, ok := listed[RecordsFile]; ok && manifest.Counts.Records != len(bundle.Records) {
		return fmt.Errorf("%w: %s has %d records, the manifest says %d", ErrArchiveInvalid, RecordsFile, len(bundle.Records), manifest.Counts.Records)
	}
	if _, ok := listed[ProjectsFile]; ok && manifest.Counts.Projects != len(bundle.Projects) {
		return fmt.Errorf("%w: %s has %d projects, the manifest says %d", ErrArchiveInvalid, ProjectsFile, len(bundle.Projects), manifest.Counts.Projects)
	}
	return nil
}

// archiveEntries checks every entry name and declared size and indexes the
// regular files by name.
func archiveEntries(entries []*zip.File, limits ArchiveLimits) (map[string]*zip.File, error) {
	files := make(map[string]*zip.File, len(entries))
	for _, file := range entries {
		name := file.Name
		if strings.HasSuffix(name, "/") && file.UncompressedSize64 == 0 {
			if _, err := bundleRel(strings.TrimSuffix(name, "/")); err != nil {
				return nil, fmt.Errorf("%w: %v", ErrArchiveInvalid, err)
			}
			continue
		}
		if _, err := bundleRel(name); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrArchiveInvalid, err)
		}
		if _, duplicate := files[name]; duplicate {
			return nil, fmt.Errorf("%w: duplicate entry %s", ErrArchiveInvalid, name)
		}
		if limits.MaxEntryBytes > 0 && file.UncompressedSize64 > uint64(limits.MaxEntryBytes) {
			return nil, fmt.Errorf("%w: %s declares %d bytes, at most %d", ErrArchiveTooLarge, name, file.UncompressedSize64, limits.MaxEntryBytes)
		}
		files[name] = file
	}
	return files, nil
}

// readBudget counts decompressed bytes across entries.
type readBudget struct {
	limits ArchiveLimits
	total  int64
}

// open returns the entry contents limited to the per-entry and total budget.
func (b *readBudget) open(file *zip.File) (io.ReadCloser, *budgetReader, error) {
	rc, err := file.Open()
	if err != nil {
		return nil, nil, fmt.Errorf("%w: open %s: %v", ErrArchiveInvalid, file.Name, err)
	}
	return rc, &budgetReader{budget: b, source: rc, name: file.Name}, nil
}

// budgetReader fails once the entry or the archive passes its limit.
type budgetReader struct {
	budget *readBudget
	source io.Reader
	name   string
	read   int64
}

func (r *budgetReader) Read(p []byte) (int, error) {
	n, err := r.source.Read(p)
	r.read += int64(n)
	r.budget.total += int64(n)
	limits := r.budget.limits
	if limits.MaxEntryBytes > 0 && r.read > limits.MaxEntryBytes {
		return n, fmt.Errorf("%w: %s is larger than %d bytes", ErrArchiveTooLarge, r.name, limits.MaxEntryBytes)
	}
	if limits.MaxTotalBytes > 0 && r.budget.total > limits.MaxTotalBytes {
		return n, fmt.Errorf("%w: the archive is larger than %d bytes decompressed", ErrArchiveTooLarge, limits.MaxTotalBytes)
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return n, fmt.Errorf("%w: read %s: %v", ErrArchiveInvalid, r.name, err)
	}
	return n, err
}

func readManifest(file *zip.File, budget *readBudget) (Manifest, error) {
	rc, reader, err := budget.open(file)
	if err != nil {
		return Manifest{}, err
	}
	defer rc.Close()
	raw, err := io.ReadAll(io.LimitReader(reader, 1<<20+1))
	if err != nil {
		return Manifest{}, err
	}
	if len(raw) > 1<<20 {
		return Manifest{}, fmt.Errorf("%w: %s is larger than 1 MiB", ErrArchiveTooLarge, ManifestFile)
	}
	var manifest Manifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return Manifest{}, fmt.Errorf("%w: %s: %v", ErrArchiveInvalid, ManifestFile, err)
	}
	if manifest.Format != "" && manifest.Format != FormatName {
		return Manifest{}, fmt.Errorf("%w: format %q is not %s", ErrArchiveInvalid, manifest.Format, FormatName)
	}
	if err := manifestVersion(manifest); err != nil {
		return Manifest{}, fmt.Errorf("%w: %v", ErrArchiveInvalid, err)
	}
	return manifest, nil
}

// manifestVersion applies the version rule of a local import: formatVersion,
// or version when formatVersion is absent or unsupported.
func manifestVersion(m Manifest) error {
	err := ValidateManifestVersion(m.FormatVersion)
	if err == nil {
		return nil
	}
	if m.Version != "" && ValidateManifestVersion(m.Version) == nil {
		return nil
	}
	return err
}

// readLines streams one JSONL entry through SHA-256, calls visit for every
// non-empty line and checks size and hash against the manifest at the end.
func readLines(file *zip.File, entry FileEntry, budget *readBudget, visit func(line []byte, number int) error) error {
	if strings.TrimSpace(entry.SHA256) == "" {
		return fmt.Errorf("%w: the manifest has no sha256 for %s", ErrArchiveInvalid, entry.Path)
	}
	rc, reader, err := budget.open(file)
	if err != nil {
		return err
	}
	defer rc.Close()
	digest := sha256.New()
	scanner := bufio.NewScanner(io.TeeReader(reader, digest))
	maxLine := budget.limits.MaxLineBytes
	if maxLine <= 0 {
		maxLine = 4 << 20
	}
	scanner.Buffer(make([]byte, 0, 64*1024), maxLine)
	number := 0
	for scanner.Scan() {
		number++
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		if err := visit(line, number); err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return fmt.Errorf("%w: %s line %d is longer than %d bytes", ErrArchiveTooLarge, entry.Path, number+1, maxLine)
		}
		if errors.Is(err, ErrArchiveTooLarge) || errors.Is(err, ErrArchiveInvalid) {
			return err
		}
		return fmt.Errorf("%w: read %s: %v", ErrArchiveInvalid, entry.Path, err)
	}
	return verifyDigest(entry, reader.read, digest)
}

func verifyDigest(entry FileEntry, size int64, digest hash.Hash) error {
	if entry.Bytes != 0 && size != int64(entry.Bytes) {
		return fmt.Errorf("%w: %s is %d bytes, manifest says %d", ErrArchiveInvalid, entry.Path, size, entry.Bytes)
	}
	if got := hex.EncodeToString(digest.Sum(nil)); !strings.EqualFold(got, entry.SHA256) {
		return fmt.Errorf("%w: manifest SHA256 mismatch for %s", ErrArchiveInvalid, entry.Path)
	}
	return nil
}

// addLine decodes one line of a bundle file strictly: an undecodable line
// refuses the archive instead of being skipped.
func (b *Bundle) addLine(name string, line []byte, number int, limits ArchiveLimits) error {
	switch name {
	case RecordsFile:
		if limits.MaxRecords > 0 && len(b.Records) >= limits.MaxRecords {
			return fmt.Errorf("%w: more than %d records", ErrArchiveTooLarge, limits.MaxRecords)
		}
		var entry RecordEntry
		if err := json.Unmarshal(line, &entry); err != nil {
			return fmt.Errorf("%w: %s line %d: %v", ErrArchiveInvalid, name, number, err)
		}
		b.Records = append(b.Records, entry)
	case ProjectsFile:
		var entry ProjectEntry
		if err := json.Unmarshal(line, &entry); err != nil {
			return fmt.Errorf("%w: %s line %d: %v", ErrArchiveInvalid, name, number, err)
		}
		b.Projects = append(b.Projects, entry)
	}
	return nil
}

// ArchiveWriter streams a bundle as a zip in one pass: records.jsonl, then
// projects.jsonl, the empty tombstones.jsonl and manifest.json last, with the
// size and SHA-256 of every file computed while it is written. Only Close
// writes the zip central directory, so an archive cut short (an error, a
// dropped connection) has none and every reader refuses it: a partial export
// can never pass for a complete one.
type ArchiveWriter struct {
	zip     *zip.Writer
	current *archiveFile
	files   []FileEntry
	records int
	stage   int
	limits  ArchiveLimits
	// total counts the decompressed bytes of every file, as a reader's
	// budget does.
	total int64
}

const (
	stageRecords = iota
	stageProjects
	stageClosed
)

type archiveFile struct {
	path   string
	writer io.Writer
	digest hash.Hash
	bytes  int64
	lines  int
}

// NewArchiveWriter starts an archive on w within DefaultArchiveLimits and
// opens records.jsonl.
func NewArchiveWriter(w io.Writer) (*ArchiveWriter, error) {
	return NewArchiveWriterLimits(w, DefaultArchiveLimits())
}

// NewArchiveWriterLimits starts an archive that refuses, with
// ErrArchiveTooLarge, any write that would make it exceed limits, so what it
// completes is always readable by ReadArchive with the same limits.
func NewArchiveWriterLimits(w io.Writer, limits ArchiveLimits) (*ArchiveWriter, error) {
	a := &ArchiveWriter{zip: zip.NewWriter(w), limits: limits}
	if err := a.open(RecordsFile); err != nil {
		return nil, err
	}
	return a, nil
}

func (a *ArchiveWriter) open(path string) error {
	writer, err := a.zip.Create(path)
	if err != nil {
		return err
	}
	a.current = &archiveFile{path: path, writer: writer, digest: sha256.New()}
	return nil
}

func (a *ArchiveWriter) finish() {
	if a.current == nil {
		return
	}
	a.files = append(a.files, FileEntry{
		Path:    a.current.path,
		Bytes:   int(a.current.bytes),
		SHA256:  hex.EncodeToString(a.current.digest.Sum(nil)),
		Entries: a.current.lines,
	})
	a.current = nil
}

func (a *ArchiveWriter) writeLine(v any) error {
	line, err := MarshalLine(v)
	if err != nil {
		return err
	}
	if err := a.reserve(a.current.path, int64(len(line))); err != nil {
		return err
	}
	if _, err := a.current.writer.Write(line); err != nil {
		return err
	}
	a.current.digest.Write(line)
	a.current.bytes += int64(len(line))
	a.current.lines++
	return nil
}

// WriteRecords appends record lines. Entries must already be sorted (project,
// kind, id) and carry their key and content hash (see FinishEntry).
func (a *ArchiveWriter) WriteRecords(entries []RecordEntry) error {
	if a.stage != stageRecords {
		return errors.New("exchange: records after projects")
	}
	for _, entry := range entries {
		if a.limits.MaxRecords > 0 && a.records >= a.limits.MaxRecords {
			return fmt.Errorf("%w: more than %d records", ErrArchiveTooLarge, a.limits.MaxRecords)
		}
		if err := a.writeLine(entry); err != nil {
			return err
		}
		a.records++
	}
	return nil
}

// WriteProjects closes records.jsonl and writes every project line.
func (a *ArchiveWriter) WriteProjects(entries []ProjectEntry) error {
	if a.stage != stageRecords {
		return errors.New("exchange: projects written twice")
	}
	a.finish()
	a.stage = stageProjects
	if err := a.open(ProjectsFile); err != nil {
		return err
	}
	for _, entry := range entries {
		if err := a.writeLine(entry); err != nil {
			return err
		}
	}
	return nil
}

// Close writes the empty tombstones file and the manifest (with the file
// list and the counts filled in) and completes the zip. It returns the
// manifest as written.
func (a *ArchiveWriter) Close(manifest Manifest) (Manifest, error) {
	if a.stage == stageRecords {
		if err := a.WriteProjects(nil); err != nil {
			return Manifest{}, err
		}
	}
	if a.stage != stageProjects {
		return Manifest{}, errors.New("exchange: archive already closed")
	}
	projects := a.current.lines
	a.finish()
	if err := a.open(TombstonesFile); err != nil {
		return Manifest{}, err
	}
	a.finish()
	manifest.Counts.Projects = projects
	manifest.Counts.Records = a.records
	manifest.Files = a.files
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return Manifest{}, err
	}
	raw = append(raw, '\n')
	if err := a.reserve(ManifestFile, int64(len(raw))); err != nil {
		return Manifest{}, err
	}
	writer, err := a.zip.Create(ManifestFile)
	if err != nil {
		return Manifest{}, err
	}
	if _, err := writer.Write(raw); err != nil {
		return Manifest{}, err
	}
	a.stage = stageClosed
	if err := a.zip.Close(); err != nil {
		return Manifest{}, err
	}
	return manifest, nil
}

// Bytes is the decompressed size written so far, every file counted.
func (a *ArchiveWriter) Bytes() int64 { return a.total }

// reserve counts size more bytes of file against the limits: one line, one
// entry and the whole archive. A refused write leaves the archive open but
// unfinished; the caller abandons it.
func (a *ArchiveWriter) reserve(file string, size int64) error {
	limits := a.limits
	if file != ManifestFile && limits.MaxLineBytes > 0 && size > int64(limits.MaxLineBytes) {
		return fmt.Errorf("%w: a line of %s is %d bytes, at most %d", ErrArchiveTooLarge, file, size, limits.MaxLineBytes)
	}
	entry := size
	if a.current != nil && file == a.current.path {
		entry += a.current.bytes
	}
	if limits.MaxEntryBytes > 0 && entry > limits.MaxEntryBytes {
		return fmt.Errorf("%w: %s would pass %d bytes", ErrArchiveTooLarge, file, limits.MaxEntryBytes)
	}
	if limits.MaxTotalBytes > 0 && a.total+size > limits.MaxTotalBytes {
		return fmt.Errorf("%w: the archive would pass %d bytes decompressed", ErrArchiveTooLarge, limits.MaxTotalBytes)
	}
	a.total += size
	return nil
}

// NewManifest returns a manifest for an archive generated by generator
// version, covering projects (["*"] for all) and kinds. Omitted lists the
// record kinds the source holds but the format cannot carry.
func NewManifest(generatorVersion, profile string, projects, kinds, omitted []string, at time.Time) Manifest {
	var manifest Manifest
	manifest.Format = FormatName
	manifest.FormatVersion = FormatVersion
	manifest.Version = FormatVersion
	manifest.Generator.Name = "lv24-brain"
	manifest.Generator.Version = generatorVersion
	manifest.Generator.Profile = profile
	manifest.CreatedAt = at.UTC().Format(time.RFC3339Nano)
	manifest.Source.System = "lv24-brain"
	manifest.Scope.Projects = projects
	manifest.Scope.Kinds = kinds
	manifest.Scope.Omitted = omitted
	manifest.Layout.Compression = "deflate"
	return manifest
}

// FinishEntry sets the key and content hash of a record line.
func FinishEntry(re RecordEntry) RecordEntry {
	re.Key = recordKey(re.ProjectID, re.Kind, re.ID)
	re.ContentHash = contentHashOf(re)
	return re
}

// NoteEntry, DecisionEntry, AttemptEntry, HandoffEntry, StateEntry and
// SessionEntry render a stored record as an export line (key and content
// hash set), exactly as a local export does.
func NoteEntry(n domain.Note) RecordEntry         { return noteToEntry(n) }
func DecisionEntry(d domain.Decision) RecordEntry { return decisionToEntry(d) }
func AttemptEntry(a domain.Attempt) RecordEntry   { return attemptToEntry(a) }
func HandoffEntry(h domain.Handoff) RecordEntry   { return handoffToEntry(h) }
func StateEntry(s domain.State) RecordEntry       { return stateToEntry(s) }
func SessionEntry(s domain.Session) RecordEntry   { return FinishEntry(sessionToEntry(s)) }

// ProjectLine renders a project as a project line.
func ProjectLine(p domain.Project) ProjectEntry { return projectToEntry(p) }

// EntryNote, EntryDecision, EntryAttempt, EntryHandoff and EntryState turn
// a record line back into the domain record a local import would write.
func EntryNote(re RecordEntry) domain.Note         { return entryToNote(re) }
func EntryDecision(re RecordEntry) domain.Decision { return entryToDecision(re) }
func EntryAttempt(re RecordEntry) domain.Attempt   { return entryToAttempt(re) }
func EntryHandoff(re RecordEntry) domain.Handoff   { return entryToHandoff(re) }
func EntryState(re RecordEntry) domain.State       { return entryToState(re) }
