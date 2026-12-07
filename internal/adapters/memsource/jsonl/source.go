// Package jsonl implements the memory-jsonl source: a read-only native source
// that imports memories from JSON Lines files (spec S3 §4.2). It is the
// universal bridge of the memory family: any store that can dump one JSON
// object per line can be imported through it.
//
// Behavior contract (format memory-jsonl v1):
//   - Settings: "paths" (required, comma/newline separated files or
//     directories), "model", "metric" (cosine|dot|l2, default cosine) and
//     "normalised" (true|false) describing the vectors in the files. No
//     credentials.
//   - A directory is scanned non-recursively for regular *.jsonl and *.ndjson
//     files (case-insensitive extension). A configured path itself must be a
//     regular file or a directory, never a symlink; symlinks found in a
//     directory are skipped. Files are visited in ascending absolute path order.
//   - Each line is one object {id, text, metadata?, vector?, created_at?,
//     updated_at?, deleted?}. "id" (string or number) and "text" (string) are
//     required; {"id": ..., "deleted": true} is a tombstone, the only way a
//     delete is emitted. Blank lines are ignored. Lines that are not JSON
//     objects, lack id/text, hold NUL or invalid UTF-8, have an overlong id or
//     exceed MaxLineBytes are skipped and counted (Stats), never fatal.
//   - A file whose first ProbeLines non-empty lines (or all of them, when it
//     has fewer) contain no recognised object is refused with ErrUnknownLayout
//     (fail closed: the whole read stops until the file is fixed or removed).
//     The probe state is kept in the file's checkpoint, so a batch that stopped
//     inside the probe resumes it.
//   - Item: kind memory; external id "memory-jsonl:<collection>:<id>", where
//     collection is CollectionName(path): the sanitised file base name without
//     extension (lower case, [a-z0-9._-]) followed by "-<8 hex of
//     sha256(absolute path)>". It depends only on the file's own path, so other
//     files never re-key it; moving or renaming a file makes it a new
//     collection. Title is the metadata title or the first non-empty text line,
//     capped at MaxTitleRunes on a rune boundary. Body is the text as written
//     (a line is at most MaxLineBytes); the host cuts a body over
//     domain.MaxItemBodyBytes and marks it truncated. Metadata keys title,
//     author (or user), tags and labels (lists of strings) and url
//     (http/https only) are mapped; every other key is ignored and never
//     copied into the item.
//   - Checkpoints: one stream per file, "memory-jsonl-<16 hex of
//     sha256(absolute path)>", JSON {"path","offset","size","modTime","head",
//     "tail","probing"?,"probed"?}. A file is unchanged when size and modification time equal the
//     checkpoint and the offset is at the end: nothing is read. Otherwise the
//     sha256 of the first 4 KiB before the offset ("head") and of the 4 KiB
//     ending at the offset ("tail") must still match: then reading continues at
//     the offset (an appended file yields only the new lines). A file shorter
//     than the offset, or whose head or tail changed, was truncated or
//     replaced and is read again from the start; unchanged lines are then
//     no-ops for the host (same Ref and hash). An edit inside the file that
//     keeps both hashed windows is not detected. A final line without a line
//     break is consumed only when it is a complete JSON object, so a line
//     still being written is read on the next run.
//   - Limits: ReadRequest.Limit items per batch (default DefaultReadLimit, at
//     most MaxReadLimit), at most MaxLinesPerRead scanned lines per batch,
//     files larger than MaxFileBytes are skipped. ReadRequest.Since is not
//     applied: offsets already make reruns incremental and dump timestamps are
//     optional.
//   - Vectors never travel in items. The source implements
//     ports.VectorSource: the space is the configured model and metric with
//     the dimension of the vectors found; no model, no vectors or mixed
//     dimensions report the zero space. The vector scan applies the same line
//     rules as Read, and the dimensions of each file are cached by size and
//     modification time.
package jsonl

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

const (
	// Name is the registered provider name.
	Name = "memory-jsonl"

	// DefaultReadLimit applies when ReadRequest.Limit <= 0.
	DefaultReadLimit = 100
	// MaxReadLimit bounds the items of one batch.
	MaxReadLimit = 500
	// MaxLinesPerRead bounds the lines one batch scans, so a file of skipped
	// lines still returns control to the host with an advanced checkpoint.
	MaxLinesPerRead = 10000
	// MaxLineBytes bounds one line; longer lines are skipped, never buffered.
	MaxLineBytes = 1 << 20
	// MaxFileBytes bounds one file; larger files are skipped.
	MaxFileBytes = 1 << 30
	// ProbeLines is how many non-empty lines decide whether a file is JSONL.
	ProbeLines = 5
	// MaxTitleRunes caps the item title.
	MaxTitleRunes = 120

	checkpointVersion = 1
	streamPrefix      = Name + "-"
	hashWindow        = 4096
)

// ErrUnknownLayout marks a file that is not memory-jsonl v1.
var ErrUnknownLayout = errors.New("memory-jsonl: unknown layout")

// Descriptor returns the static provider description. PersonalData is set:
// imported memories routinely hold names and addresses, so the host hashes
// e-mail addresses on ingest as it does for mail and chat.
func Descriptor() domain.SourceDescriptor {
	return domain.SourceDescriptor{
		Provider:    Name,
		DisplayName: "Memory (JSON Lines)",
		Capabilities: domain.Capabilities{
			Backfill:    true,
			Incremental: true,
			Deletes:     true,
			AuthModes:   []domain.AuthMode{domain.AuthNone},
		},
		DefaultPublish: domain.PublishLocalOnly,
		ConfigFields: []domain.ConfigField{
			{Key: "paths", Label: "Files or folders", Required: true, Help: "Comma or newline separated JSONL files or directories (directories: *.jsonl and *.ndjson, not recursive)."},
			{Key: "model", Label: "Vector model", Help: "Embedding model of the vectors in the files; empty means the vector space is unknown."},
			{Key: "metric", Label: "Vector metric", Help: "cosine, dot or l2 (default cosine)."},
			{Key: "normalised", Label: "Unit vectors", Help: "true when the vectors are unit length (default false)."},
		},
		Backends:     []domain.Backend{domain.BackendNative},
		PersonalData: true,
	}
}

// Stats counts what the source read and skipped since it was created. The
// host does not report them yet (spec S3 §4.3 `brain unify report`).
type Stats struct {
	Lines         int `json:"lines"`
	Items         int `json:"items"`
	Tombstones    int `json:"tombstones"`
	InvalidJSON   int `json:"invalidJson"`
	MissingFields int `json:"missingFields"`
	BadEncoding   int `json:"badEncoding"`
	BadID         int `json:"badId"`
	TooLong       int `json:"tooLong"`
	FilesTooLarge int `json:"filesTooLarge"`
	FilesSkipped  int `json:"filesSkipped"`
}

// fileCheckpoint is the per-file cursor stored opaquely by the host.
type fileCheckpoint struct {
	Path    string    `json:"path"`
	Offset  int64     `json:"offset"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"modTime"`
	Head    string    `json:"head"`
	Tail    string    `json:"tail"`
	// Probing and Probed carry the layout probe across batches: Probing is
	// true while no recognised line was seen from the start of the file, and
	// Probed counts the non-empty lines seen meanwhile.
	Probing bool `json:"probing,omitempty"`
	Probed  int  `json:"probed,omitempty"`
}

// Source reads memories from JSON Lines files.
type Source struct {
	connection domain.Connection
	entries    []string // absolute configured paths, sorted
	space      domain.VectorSpace
	now        func() time.Time
	// maxLines bounds the lines one batch scans (MaxLinesPerRead; a test
	// seam).
	maxLines int

	mu    sync.Mutex
	stats Stats
	// dims caches the vector dimensions found in each file, keyed by path
	// and valid while size and modification time are unchanged.
	dims map[string]fileDims
	// vectorScans counts full vector scans of a file (a test seam).
	vectorScans int
}

// NewSource validates the settings and binds the source to the configured
// paths. Every path must exist and be a regular file or a directory.
func NewSource(conn domain.Connection, now func() time.Time) (*Source, error) {
	if err := Descriptor().ValidateConnection(conn); err != nil {
		return nil, err
	}
	entries, err := parsePaths(conn.Settings["paths"])
	if err != nil {
		return nil, err
	}
	space, err := parseSpace(conn.Settings)
	if err != nil {
		return nil, err
	}
	if now == nil {
		now = time.Now
	}
	return &Source{connection: conn, entries: entries, space: space, now: now, maxLines: MaxLinesPerRead, dims: map[string]fileDims{}}, nil
}

// Descriptor returns the provider description.
func (s *Source) Descriptor() domain.SourceDescriptor { return Descriptor() }

// Stats returns a copy of the counters.
func (s *Source) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stats
}

func (s *Source) count(update func(*Stats)) {
	s.mu.Lock()
	update(&s.stats)
	s.mu.Unlock()
}

// Check verifies that every configured path is readable. It reads no line.
func (s *Source) Check(ctx context.Context) error {
	for _, entry := range s.entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := os.Lstat(entry)
		if err != nil {
			return fmt.Errorf("memory-jsonl check: %q is not accessible: %w", entry, err)
		}
		if err := checkReadable(entry, info); err != nil {
			return fmt.Errorf("memory-jsonl check: %q: %w", entry, err)
		}
	}
	return nil
}

func checkReadable(entry string, info os.FileInfo) error {
	if info.IsDir() {
		dir, err := os.Open(entry)
		if err != nil {
			return err
		}
		_, err = dir.Readdirnames(1)
		closeErr := dir.Close()
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		return closeErr
	}
	file, err := os.Open(entry)
	if err != nil {
		return err
	}
	return file.Close()
}

// Read returns the next batch across all candidate files. See the package doc.
func (s *Source) Read(ctx context.Context, req ports.ReadRequest) (ports.ReadBatch, error) {
	if err := ctx.Err(); err != nil {
		return ports.ReadBatch{}, err
	}
	if req.Connection.ID != s.connection.ID || req.Connection.Provider != Name {
		return ports.ReadBatch{}, domain.NewValidationError("memory-jsonl.connection", "does not match source connection")
	}
	files, err := s.listFiles()
	if err != nil {
		return ports.ReadBatch{}, err
	}
	budget := newReadBudget(req.Limit, s.maxLines)
	var checkpoints []domain.Checkpoint
	more := false
	for _, path := range files {
		if budget.exhausted() {
			more = true
			break
		}
		previous, err := loadCheckpoint(req.Checkpoints, streamFor(path))
		if err != nil {
			return ports.ReadBatch{}, err
		}
		result, err := s.readFile(ctx, path, CollectionName(path), previous, budget)
		if err != nil {
			return ports.ReadBatch{}, err
		}
		if result.checkpoint != nil {
			checkpoints = append(checkpoints, *result.checkpoint)
		}
		if result.more {
			more = true
			break
		}
	}
	sort.Slice(checkpoints, func(i, j int) bool { return checkpoints[i].Stream < checkpoints[j].Stream })
	return ports.ReadBatch{Items: budget.items, Checkpoints: checkpoints, More: more}, nil
}

// readBudget is the state of one batch: items collected and lines scanned.
type readBudget struct {
	limit    int
	maxLines int
	lines    int
	items    []domain.Item
}

func newReadBudget(limit, maxLines int) *readBudget {
	if limit <= 0 {
		limit = DefaultReadLimit
	}
	if limit > MaxReadLimit {
		limit = MaxReadLimit
	}
	if maxLines <= 0 || maxLines > MaxLinesPerRead {
		maxLines = MaxLinesPerRead
	}
	return &readBudget{limit: limit, maxLines: maxLines, items: make([]domain.Item, 0, limit)}
}

func (b *readBudget) exhausted() bool {
	return len(b.items) >= b.limit || b.lines >= b.maxLines
}

// listFiles expands the configured entries into sorted, de-duplicated
// candidate files. A configured file that vanished is skipped; a configured
// directory that vanished is an error.
func (s *Source) listFiles() ([]string, error) {
	listing, err := s.scanFiles()
	if err != nil {
		return nil, err
	}
	if skipped := listing.vanished + len(listing.unread); skipped > 0 {
		s.count(func(st *Stats) { st.FilesSkipped += skipped })
	}
	return listing.files, nil
}

// fileListing is one listing of the configured entries: the candidate files,
// the configured files that vanished, and the base names of the memory files
// in a directory that are skipped whole (symlinks, non-regular files).
type fileListing struct {
	files    []string
	vanished int
	unread   []string
}

// scanFiles lists the configured entries without touching Stats.
func (s *Source) scanFiles() (fileListing, error) {
	seen := map[string]struct{}{}
	var out fileListing
	add := func(path string) {
		if _, ok := seen[path]; !ok {
			seen[path] = struct{}{}
			out.files = append(out.files, path)
		}
	}
	for _, entry := range s.entries {
		info, err := os.Lstat(entry)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				out.vanished++
				continue
			}
			return fileListing{}, fmt.Errorf("memory-jsonl read: %q: %w", entry, err)
		}
		if !info.IsDir() {
			add(entry)
			continue
		}
		children, err := os.ReadDir(entry)
		if err != nil {
			return fileListing{}, fmt.Errorf("memory-jsonl read: directory %q: %w", entry, err)
		}
		for _, child := range children {
			if !hasMemoryExtension(child.Name()) {
				continue
			}
			if child.Type()&os.ModeSymlink != 0 || !child.Type().IsRegular() {
				out.unread = append(out.unread, child.Name())
				continue
			}
			add(filepath.Join(entry, child.Name()))
		}
	}
	sort.Strings(out.files)
	return out, nil
}

func hasMemoryExtension(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	return ext == ".jsonl" || ext == ".ndjson"
}

// streamFor names the deterministic per-file stream.
func streamFor(path string) string {
	sum := sha256.Sum256([]byte(path))
	return streamPrefix + hex.EncodeToString(sum[:])[:16]
}

func loadCheckpoint(stored map[string]domain.Checkpoint, stream string) (*fileCheckpoint, error) {
	checkpoint, ok := stored[stream]
	if !ok {
		return nil, nil
	}
	if checkpoint.Stream != stream || checkpoint.Version != checkpointVersion {
		return nil, domain.NewValidationError("memory-jsonl.checkpoint", "unsupported stream or version")
	}
	var cursor fileCheckpoint
	if err := json.Unmarshal(checkpoint.Data, &cursor); err != nil {
		return nil, domain.NewValidationError("memory-jsonl.checkpoint", "is invalid")
	}
	if cursor.Offset < 0 || cursor.Size < 0 {
		return nil, domain.NewValidationError("memory-jsonl.checkpoint", "position is invalid")
	}
	return &cursor, nil
}

func encodeCheckpoint(path string, cursor fileCheckpoint) (domain.Checkpoint, error) {
	data, err := json.Marshal(cursor)
	if err != nil {
		return domain.Checkpoint{}, fmt.Errorf("encode memory-jsonl checkpoint: %w", err)
	}
	return domain.Checkpoint{Stream: streamFor(path), Version: checkpointVersion, Data: data}, nil
}

// CollectionName is the collection of one file: its sanitised base name
// without extension and the first 8 hex digits of the sha256 of path, the
// cleaned absolute path the stream id is derived from. It depends only on the
// file's own path, never on which other files exist, so adding a file never
// re-keys the items of another one; moving or renaming a file makes it a new
// collection.
func CollectionName(path string) string {
	base := filepath.Base(path)
	sum := sha256.Sum256([]byte(path))
	return sanitizeCollection(strings.TrimSuffix(base, filepath.Ext(base))) + "-" + hex.EncodeToString(sum[:])[:8]
}

// sanitizeCollection keeps [a-z0-9._-], maps other runes to '-', collapses
// dashes and caps the name at 64 bytes; an empty result is "default".
func sanitizeCollection(raw string) string {
	var out strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(raw) {
		keep := r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '.' || r == '_'
		switch {
		case keep:
			out.WriteRune(r)
			lastDash = false
		case !lastDash:
			out.WriteByte('-')
			lastDash = true
		}
	}
	name := strings.Trim(out.String(), "-.")
	if len(name) > 64 {
		name = strings.Trim(name[:64], "-.")
	}
	if name == "" {
		return "default"
	}
	return name
}

func parsePaths(raw string) ([]string, error) {
	entries := splitList(raw)
	if len(entries) == 0 {
		return nil, domain.NewValidationError("memory-jsonl.paths", "must contain at least one file or directory")
	}
	paths := make([]string, 0, len(entries))
	for _, entry := range entries {
		if strings.ContainsRune(entry, 0) {
			return nil, domain.NewValidationError("memory-jsonl.paths", "must not contain NUL")
		}
		if !filepath.IsAbs(entry) {
			return nil, domain.NewValidationError("memory-jsonl.paths", fmt.Sprintf("entry %q must be an absolute path", entry))
		}
		abs := filepath.Clean(entry)
		info, err := os.Lstat(abs)
		if err != nil {
			return nil, domain.NewValidationError("memory-jsonl.paths", fmt.Sprintf("entry %q is not accessible: %v", entry, err))
		}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			return nil, domain.NewValidationError("memory-jsonl.paths", fmt.Sprintf("entry %q is a symlink; give the target path", entry))
		case !info.IsDir() && !info.Mode().IsRegular():
			return nil, domain.NewValidationError("memory-jsonl.paths", fmt.Sprintf("entry %q is not a regular file or directory", entry))
		}
		paths = append(paths, abs)
	}
	sort.Strings(paths)
	out := paths[:0]
	for _, path := range paths {
		if len(out) == 0 || out[len(out)-1] != path {
			out = append(out, path)
		}
	}
	return out, nil
}

// parseSpace reads the vector settings. Without a model the space is the
// zero value; the dimension is filled in from the data by VectorSpace.
func parseSpace(settings map[string]string) (domain.VectorSpace, error) {
	model := strings.TrimSpace(settings["model"])
	metric := domain.VectorMetric(strings.ToLower(strings.TrimSpace(settings["metric"])))
	if metric == "" {
		metric = domain.VectorMetricCosine
	}
	if !metric.Valid() {
		return domain.VectorSpace{}, domain.NewValidationError("memory-jsonl.metric", "must be cosine, dot or l2")
	}
	normalised := false
	switch strings.ToLower(strings.TrimSpace(settings["normalised"])) {
	case "", "false":
	case "true":
		normalised = true
	default:
		return domain.VectorSpace{}, domain.NewValidationError("memory-jsonl.normalised", "must be true or false")
	}
	if model == "" {
		return domain.VectorSpace{}, nil
	}
	space := domain.VectorSpace{Model: model, Dim: 1, Metric: metric, Normalised: normalised}
	if err := space.Validate(); err != nil {
		return domain.VectorSpace{}, err
	}
	return space, nil
}

// splitList splits comma/newline separated settings and drops empties.
func splitList(raw string) []string {
	var out []string
	for _, entry := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '\n' || r == '\r' }) {
		if trimmed := strings.TrimSpace(entry); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

var (
	_ ports.Source       = (*Source)(nil)
	_ ports.VectorSource = (*Source)(nil)
)
