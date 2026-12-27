// Package fsstore implements ports.Store over a Markdown data directory.
//
// Layout under the data directory:
//
//	registry.json
//	projects/<id>/state.md
//	projects/<id>/notes/YYYY-MM-DD.md
//	projects/<id>/decisions/YYYY-MM-DD-<slug>.md
//	projects/<id>/attempts/YYYY-MM-DD-<slug>.md
//	projects/<id>/handoffs/YYYY-MM-DD-HHMMSS.md
//	connectors/<connectionID>/items/<40 hex>.md        raw-zone items (items.go)
//	connectors/<connectionID>/checkpoints/<stream>.json source cursors (checkpoints.go)
//
// registry.json keeps the project index (the legacy {"version":1,"projects":[]}
// shape). Every user-facing Markdown file starts with YAML frontmatter carrying
// project_id, kind, updated_at and schema_version. Writes go through a temporary
// file and rename, and record file names use deterministic UTC dates plus
// slugs. A project must exist in the registry before state or knowledge records
// may be written, mirroring the server's foreign keys.
//
// CurrentRevision is a deterministic SHA-256 over relative file paths and
// contents. It excludes the root-level secrets, index and backups directories
// and any .git directory, so unrelated indexes and credentials never affect the
// brain revision. The returned At timestamp is the newest included file
// modification time and is informational only.
//
// Concurrency: every read-modify-write of a shared file (a daily notes file,
// registry.json, the connector run directory) runs under a cross-process lock
// file "<file>.lock" (see lock.go). New record files are published complete:
// the content is written to a hidden ".tmp-" file and hard-linked to its final
// name, which fails if the name is taken, so a crash never leaves a reserved but
// empty record behind. Listing tolerates damaged files: they are skipped and
// reported by Problems (see list.go).
package fsstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/markdown"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

const (
	// SchemaVersion is the newest data schema this adapter writes.
	SchemaVersion = 1

	projectsDir  = "projects"
	stateFile    = "state.md"
	notesDir     = "notes"
	decisionsDir = "decisions"
	attemptsDir  = "attempts"
	handoffsDir  = "handoffs"

	tempFilePrefix   = ".tmp-"
	maxNameAttempts  = 1000
	maxProjectIDSize = 100
)

// Store persists brain records as Markdown files under one data directory.
type Store struct {
	root string
	now  func() time.Time
}

var _ ports.Store = (*Store)(nil)

// New opens a filesystem store rooted at dataDir. The directory and its
// projects subdirectory are created when missing.
func New(dataDir string) (*Store, error) {
	trimmed := strings.TrimSpace(dataDir)
	if trimmed == "" {
		return nil, domain.NewValidationError("fsstore.data_dir", "is required")
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return nil, fmt.Errorf("fsstore: resolve data dir %q: %w", trimmed, err)
	}
	if err := os.MkdirAll(filepath.Join(abs, projectsDir), 0o755); err != nil {
		return nil, fmt.Errorf("fsstore: create data dir: %w", err)
	}
	return &Store{root: abs, now: time.Now}, nil
}

// OpenExisting opens a filesystem store rooted at an existing data
// directory without creating anything: a dataDir without a projects
// directory is a domain.ErrNotFound. Reads through the store never create
// files; a caller that must not write (brain eval --corpus) opens with this.
func OpenExisting(dataDir string) (*Store, error) {
	trimmed := strings.TrimSpace(dataDir)
	if trimmed == "" {
		return nil, domain.NewValidationError("fsstore.data_dir", "is required")
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return nil, fmt.Errorf("fsstore: resolve data dir %q: %w", trimmed, err)
	}
	info, err := os.Stat(filepath.Join(abs, projectsDir))
	if err != nil || !info.IsDir() {
		return nil, fmt.Errorf("fsstore: %s has no %s directory: %w", abs, projectsDir, domain.ErrNotFound)
	}
	return &Store{root: abs, now: time.Now}, nil
}

// Root returns the absolute data directory.
func (s *Store) Root() string {
	return s.root
}

func (s *Store) nowUTC() time.Time {
	clock := s.now
	if clock == nil {
		clock = time.Now
	}
	return clock().UTC().Truncate(time.Second)
}

// revisionAfterWrite computes the revision a write reports. It is a variable so
// a test that publishes thousands of records can skip the whole-tree hash;
// production always uses computeRevisionAfterWrite.
var revisionAfterWrite = (*Store).computeRevisionAfterWrite

func (s *Store) computeRevisionAfterWrite(ctx context.Context) (domain.SyncRevision, error) {
	revision, err := s.CurrentRevision(ctx)
	if err != nil {
		return domain.SyncRevision{}, fmt.Errorf("fsstore: revision after write: %w", err)
	}
	return revision, nil
}

// CurrentRevision hashes the relative path and bytes of every curated data file.
// The value is "sha256:<hex>"; it is stable across runs and operating systems.
// An empty data directory hashes the empty stream and reports a zero At time.
// Temporary and lock files are excluded, so a write in progress does not change
// the revision.
//
// Connector dumps, run records and journals are excluded (see
// isExcludedRootDir), so the cost is O(curated records), not O(all data).
// A per-file digest cache would make it incremental if records grow large.
func (s *Store) CurrentRevision(ctx context.Context) (domain.SyncRevision, error) {
	if err := contextError(ctx); err != nil {
		return domain.SyncRevision{}, err
	}
	type entry struct {
		path    string
		content []byte
		modTime time.Time
	}
	files := make([]entry, 0, 64)
	walkErr := filepath.WalkDir(s.root, func(path string, dirEntry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := contextError(ctx); err != nil {
			return err
		}
		rel, err := filepath.Rel(s.root, path)
		if err != nil {
			return err
		}
		if dirEntry.IsDir() {
			if rel == "." {
				return nil
			}
			if dirEntry.Name() == ".git" || isExcludedRootDir(rel, dirEntry.Name()) || isPromptDir(rel) {
				return fs.SkipDir
			}
			return nil
		}
		if dirEntry.Type()&os.ModeSymlink != 0 || !dirEntry.Type().IsRegular() {
			return nil
		}
		if strings.HasPrefix(dirEntry.Name(), tempFilePrefix) || strings.HasSuffix(dirEntry.Name(), lockFileSuffix) {
			return nil
		}
		content, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		info, err := dirEntry.Info()
		if err != nil {
			return err
		}
		files = append(files, entry{
			path:    filepath.ToSlash(rel),
			content: content,
			modTime: info.ModTime().UTC(),
		})
		return nil
	})
	if walkErr != nil {
		return domain.SyncRevision{}, fmt.Errorf("fsstore: scan data dir: %w", walkErr)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].path < files[j].path })

	hash := sha256.New()
	var latest time.Time
	for _, file := range files {
		fmt.Fprintf(hash, "%s\x00%d\x00", file.path, len(file.content))
		hash.Write(file.content)
		if file.modTime.After(latest) {
			latest = file.modTime
		}
	}
	return domain.SyncRevision{
		Kind:  domain.SyncKindGit,
		Value: "sha256:" + hex.EncodeToString(hash.Sum(nil)),
		At:    latest,
	}, nil
}

func isExcludedRootDir(rel, name string) bool {
	if strings.ContainsRune(rel, os.PathSeparator) || strings.Contains(rel, "/") {
		return false
	}
	switch strings.ToLower(name) {
	// Derived or private data, and high-churn external or activity data
	// (connector dumps and runs, raw-zone items and checkpoints under
	// connectors/<connectionID>/, journals, machine-local proposals, merge
	// manifests): the revision tracks curated knowledge, so a nightly mail
	// sync, a journal line, a digest rerun or a merge manifest does not change
	// it and writes do not rehash every derived file.
	case "secrets", "index", "backups", "mail", "github", "gitlab", "connectors", "journal", "proposals", "merges":
		return true
	default:
		return false
	}
}

// isPromptDir reports whether rel is projects/<id>/prompts. The prompt zone is
// machine-local, so the revision never includes it and a prompt save does not
// make a sync look dirty.
func isPromptDir(rel string) bool {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	return len(parts) == 3 && parts[0] == projectsDir && parts[2] == promptsDirName
}

func (s *Store) projectDir(projectID string) (string, error) {
	if err := validateProjectID(projectID); err != nil {
		return "", err
	}
	dir := filepath.Join(s.root, projectsDir, projectID)
	return s.ensureInsideRoot(dir)
}

func (s *Store) ensureInsideRoot(path string) (string, error) {
	clean := filepath.Clean(path)
	rel, err := filepath.Rel(s.root, clean)
	if err != nil {
		return "", domain.NewValidationError("path", "must stay inside the data directory")
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
		return "", domain.NewValidationError("path", "must stay inside the data directory")
	}
	return clean, nil
}

func validateProjectID(projectID string) error {
	if strings.TrimSpace(projectID) == "" {
		return domain.NewValidationError("project.id", "is required")
	}
	if projectID != strings.TrimSpace(projectID) {
		return domain.NewValidationError("project.id", "must not contain surrounding whitespace")
	}
	if len(projectID) > maxProjectIDSize {
		return domain.NewValidationError("project.id", fmt.Sprintf("must be at most %d bytes", maxProjectIDSize))
	}
	for _, char := range projectID {
		allowed := char >= 'a' && char <= 'z' ||
			char >= 'A' && char <= 'Z' ||
			char >= '0' && char <= '9' ||
			char == '.' || char == '_' || char == '-'
		if !allowed {
			return domain.NewValidationError("project.id", "may contain only letters, digits, dot, underscore and dash")
		}
	}
	first := projectID[0]
	if !(first >= 'a' && first <= 'z' || first >= 'A' && first <= 'Z' || first >= '0' && first <= '9') {
		return domain.NewValidationError("project.id", "must start with a letter or digit")
	}
	if strings.Contains(projectID, "..") {
		return domain.NewValidationError("project.id", "must not contain ..")
	}
	if strings.HasSuffix(projectID, ".") {
		return domain.NewValidationError("project.id", "must not end with a dot")
	}
	if isWindowsReservedName(projectID) {
		return domain.NewValidationError("project.id", "is a reserved file name")
	}
	return nil
}

func isWindowsReservedName(name string) bool {
	base := strings.ToUpper(name)
	if idx := strings.IndexByte(base, '.'); idx >= 0 {
		base = base[:idx]
	}
	switch base {
	case "CON", "PRN", "AUX", "NUL":
		return true
	}
	if len(base) == 4 {
		prefix := base[:3]
		digit := base[3]
		if (prefix == "COM" || prefix == "LPT") && digit >= '1' && digit <= '9' {
			return true
		}
	}
	return false
}

// hardLink creates the final name of a published record. It is a variable so
// tests can simulate a filesystem without hard links.
var hardLink = os.Link

// writeTempFile writes data to a new hidden temporary file in dir, flushes it to
// disk and returns its path. On failure the temporary file is removed.
func writeTempFile(dir string, data []byte) (string, error) {
	temp, err := os.CreateTemp(dir, tempFilePrefix+"*")
	if err != nil {
		return "", fmt.Errorf("fsstore: create temp file in %s: %w", dir, err)
	}
	tempName := temp.Name()
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		_ = os.Remove(tempName)
		return "", fmt.Errorf("fsstore: write temp file: %w", err)
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		_ = os.Remove(tempName)
		return "", fmt.Errorf("fsstore: sync temp file: %w", err)
	}
	if err := temp.Close(); err != nil {
		_ = os.Remove(tempName)
		return "", fmt.Errorf("fsstore: close temp file: %w", err)
	}
	if err := os.Chmod(tempName, 0o644); err != nil {
		_ = os.Remove(tempName)
		return "", fmt.Errorf("fsstore: set file mode: %w", err)
	}
	return tempName, nil
}

// writeFileAtomic replaces path with data through a temporary file and rename.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("fsstore: create directory %s: %w", dir, err)
	}
	tempName, err := writeTempFile(dir, data)
	if err != nil {
		return err
	}
	if err := replaceTempFile(tempName, path); err != nil {
		_ = os.Remove(tempName)
		return fmt.Errorf("fsstore: replace %s: %w", path, err)
	}
	return nil
}

// publishRecordFile creates a new "<base>.md" record in dir, or "<base>-N.md"
// (N from 2) when earlier names are taken, and returns the final name stem.
//
// render receives the candidate stem and returns the complete file content, so
// an ID derived from the stem matches the file name. The content is written to a
// hidden temporary file and hard-linked to the final name. Linking fails when
// the name exists, so each name is claimed exactly once, and the record appears
// complete or not at all: no empty reservation is ever visible to listing.
//
// Filesystems without hard links fall back to an O_EXCL placeholder that is then
// replaced with writeFileAtomic. Listing skips any empty leftover of that path.
func publishRecordFile(dir, base string, render func(stem string) ([]byte, error)) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("fsstore: create directory %s: %w", dir, err)
	}
	for attempt := 1; attempt <= maxNameAttempts; attempt++ {
		stem := base
		if attempt > 1 {
			stem = fmt.Sprintf("%s-%d", base, attempt)
		}
		path := filepath.Join(dir, stem+".md")
		raw, err := render(stem)
		if err != nil {
			return "", err
		}
		tempName, err := writeTempFile(dir, raw)
		if err != nil {
			return "", err
		}
		linkErr := hardLink(tempName, path)
		_ = os.Remove(tempName)
		if linkErr == nil {
			return stem, nil
		}
		if os.IsExist(linkErr) {
			continue
		}
		placeholder, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			if os.IsExist(err) {
				continue
			}
			return "", fmt.Errorf("fsstore: reserve %s: %w", path, err)
		}
		_ = placeholder.Close()
		if err := writeFileAtomic(path, raw); err != nil {
			_ = os.Remove(path)
			return "", err
		}
		return stem, nil
	}
	return "", fmt.Errorf("fsstore: no free record name for %q", base)
}

// publishRecordFileExact creates dir/<id>.md for complete content and fails
// with a typed ErrTargetExists when the name is taken. It never picks a
// numeric suffix: a globally unique id collides only with itself.
func publishRecordFileExact(dir, kind, id string, render func() ([]byte, error)) error {
	raw, err := render()
	if err != nil {
		return err
	}
	return publishRecordBytesExact(dir, kind, id, raw)
}

// publishRecordBytesExact claims dir/<id>.md for content raw. Like
// publishRecordFile it writes a complete temporary file and hard-links it, so
// the record appears whole or not at all; without hard links it reserves the
// name with O_EXCL and replaces the placeholder.
func publishRecordBytesExact(dir, kind, id string, raw []byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("fsstore: create directory %s: %w", dir, err)
	}
	path := filepath.Join(dir, id+".md")
	tempName, err := writeTempFile(dir, raw)
	if err != nil {
		return err
	}
	linkErr := hardLink(tempName, path)
	_ = os.Remove(tempName)
	if linkErr == nil {
		return nil
	}
	if os.IsExist(linkErr) {
		return existingRecordError(kind, id, path)
	}
	placeholder, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if os.IsExist(err) {
			return existingRecordError(kind, id, path)
		}
		return fmt.Errorf("fsstore: reserve %s: %w", path, err)
	}
	_ = placeholder.Close()
	if err := writeFileAtomic(path, raw); err != nil {
		_ = os.Remove(path)
		return err
	}
	return nil
}

// existingRecordError names the record that already occupies path, so a
// restore or a create can tell the user which id was in the way.
func existingRecordError(kind, id, path string) error {
	existingID := id
	if headerID, _, err := readRecordHeader(kind, path); err == nil && headerID != "" {
		existingID = headerID
	}
	return domain.NewTargetExistsError(kind, existingID, path)
}

// reserveRecordFile atomically claims an unused "<base>.md" name in dir and
// returns the reserved path and the final name stem. It leaves an empty file
// behind until the caller replaces it, so it is used only where the content
// cannot be rendered before the name is known (connector runs). Callers must
// remove the reservation on failure.
func reserveRecordFile(dir, base string) (string, string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", fmt.Errorf("fsstore: create directory %s: %w", dir, err)
	}
	for attempt := 1; attempt <= maxNameAttempts; attempt++ {
		name := base
		if attempt > 1 {
			name = fmt.Sprintf("%s-%d", base, attempt)
		}
		path := filepath.Join(dir, name+".md")
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			if os.IsExist(err) {
				continue
			}
			return "", "", fmt.Errorf("fsstore: reserve %s: %w", path, err)
		}
		if err := file.Close(); err != nil {
			_ = os.Remove(path)
			return "", "", fmt.Errorf("fsstore: close reservation %s: %w", path, err)
		}
		return path, name, nil
	}
	return "", "", fmt.Errorf("fsstore: no free record name for %q", base)
}

func contextError(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}

func notFound(kind, id string) error {
	return fmt.Errorf("fsstore: %s %q: %w", kind, id, domain.ErrNotFound)
}

func validateRecordFrontmatter(path string, fm markdown.Frontmatter, wantKind string) error {
	// The legacy Company Brain wrote notes with kind "notes" (plural).
	if wantKind == "note" && fm.Kind == "notes" {
		return nil
	}
	if fm.Kind != "" && fm.Kind != wantKind {
		return domain.NewValidationError("kind", fmt.Sprintf("%s: expected %q, found %q", path, wantKind, fm.Kind))
	}
	if fm.SchemaVersion > SchemaVersion {
		return domain.NewValidationError(
			"schema_version",
			fmt.Sprintf("%s: data schema %d requires a newer engine (this engine supports %d)", path, fm.SchemaVersion, SchemaVersion),
		)
	}
	return nil
}

func checkProjectMatch(path, frontmatterProjectID, expectedProjectID string) error {
	if frontmatterProjectID == "" || expectedProjectID == "" {
		return nil
	}
	if frontmatterProjectID != expectedProjectID {
		return domain.NewValidationError(
			"project_id",
			fmt.Sprintf("%s belongs to project %q, not %q", path, frontmatterProjectID, expectedProjectID),
		)
	}
	return nil
}
