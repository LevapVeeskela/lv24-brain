// Package claudememory implements the claude-memory source: the file-based
// memory directories agent harnesses keep (spec S3 §4.2): an index file
// MEMORY.md plus one Markdown file per fact with YAML frontmatter.
//
// Behavior contract:
//   - Settings: "paths" (required): comma or newline separated absolute
//     memory directories. A symbolic link given as a path is refused. No
//     credentials, no vectors.
//   - Layout: a directory is a memory directory when it holds MEMORY.md or
//     at least one *.md file that starts with a "---" frontmatter block;
//     anything else is refused with ErrUnknownLayout. Directories are read
//     without recursion; symbolic links and non-regular files are skipped;
//     MEMORY.md (case-insensitive) is the index, never a memory.
//   - A directory with more than MaxFilesPerDir *.md files is refused: the
//     checkpoint fingerprints every file and must stay bounded.
//   - Each other *.md file is one memory; its foreign id is the file name
//     without .md (unique in the directory; frontmatter name is a label that
//     need not be unique and may be edited, so it is never the id). %XX
//     escapes in the file name are decoded, so an id can hold characters a
//     file name cannot; two files that decode to one id are both skipped
//     and counted as BadID.
//     Frontmatter keys: description (the title), name (the title when there
//     is no description; else the first body line, the family rule),
//     type or metadata.type (first label), tags and labels (string lists,
//     further labels), created_at and updated_at (RFC 3339, "YYYY-MM-DD
//     HH:MM:SS" or a date). A file without frontmatter is still a memory:
//     its id is the file stem and its whole text the body. The body is the
//     Markdown after the frontmatter, unchanged except that CRLF becomes LF
//     ([[name]] links are kept as written). File modification times are not
//     used: touching a file must not change its item.
//   - Item: kind memory; external id "claude-memory:<collection>:<id>",
//     collection = sanitised directory base name + "-" + 8 hex of
//     sha256(cleaned absolute directory path). ProjectID only when the
//     connection maps exactly one project. No author or URL.
//   - Files over MaxFileBytes, with NUL or invalid UTF-8, with broken
//     frontmatter or an empty body are skipped and counted.
//   - Incremental: a checkpoint per directory keeps an 8-byte fingerprint of
//     (file name, size, modification time) for every file of the last
//     complete pass (at most MaxFilesPerDir, so at most 8 KiB before
//     base64). A file whose fingerprint is unchanged is not read again; a
//     new or changed one is read and emitted. A same-size edit that keeps
//     the modification time is not detected. Deletes are not reported: the
//     fingerprints cannot name the id of a vanished file.
package claudememory

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/internal/memutil"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/markdown"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

const (
	// Name is the registered provider name.
	Name = "claude-memory"
	// IndexFile is the directory index; it is never a memory.
	IndexFile = "MEMORY.md"
	// MaxFilesPerDir bounds the *.md files of one directory.
	MaxFilesPerDir = 1000
	// MaxFileBytes bounds one memory file; larger files are skipped.
	MaxFileBytes = 256 << 10

	checkpointVersion = 1
	probeFiles        = 50
)

// ErrUnknownLayout marks a directory that is not a memory directory.
var ErrUnknownLayout = errors.New("claude-memory: unknown layout")

const supportedLayout = "supported: a memory directory with MEMORY.md and one Markdown file per memory with YAML frontmatter (name, description, metadata.type)"

// Descriptor returns the static provider description.
func Descriptor() domain.SourceDescriptor {
	return domain.SourceDescriptor{
		Provider:    Name,
		DisplayName: "Agent memory folders",
		Capabilities: domain.Capabilities{
			Backfill:    true,
			Incremental: true,
			AuthModes:   []domain.AuthMode{domain.AuthNone},
		},
		DefaultPublish: domain.PublishLocalOnly,
		ConfigFields: []domain.ConfigField{
			{Key: "paths", Label: "Memory folders", Required: true, Help: "Comma or newline separated absolute memory directories (MEMORY.md plus one Markdown file per memory), not recursive."},
		},
		Backends:     []domain.Backend{domain.BackendNative},
		PersonalData: true,
	}
}

// Stats counts what the source read and skipped since it was created.
type Stats struct {
	Files          int `json:"files"`
	Unchanged      int `json:"unchanged"`
	Items          int `json:"items"`
	BadEncoding    int `json:"badEncoding"`
	BadFrontmatter int `json:"badFrontmatter"`
	EmptyBody      int `json:"emptyBody"`
	BadID          int `json:"badId"`
	TooLarge       int `json:"tooLarge"`
	Skipped        int `json:"skipped"`
}

// cursor is the per-directory checkpoint payload.
type cursor struct {
	// Prev holds the sorted fingerprints of the last complete pass.
	Prev string `json:"prev,omitempty"`
	// Cur holds the fingerprints of the pass in progress; Pos is the last
	// file name it handled. Both are empty between passes.
	Cur string `json:"cur,omitempty"`
	Pos string `json:"pos,omitempty"`
}

// Source reads memory directories.
type Source struct {
	connection domain.Connection
	dirs       []string

	mu    sync.Mutex
	stats Stats
}

// NewSource validates the settings; every path must be a directory.
func NewSource(conn domain.Connection, _ func() time.Time) (*Source, error) {
	if err := Descriptor().ValidateConnection(conn); err != nil {
		return nil, err
	}
	var dirs []string
	for _, entry := range strings.FieldsFunc(conn.Settings["paths"], func(r rune) bool { return r == ',' || r == '\n' || r == '\r' }) {
		if strings.TrimSpace(entry) == "" {
			continue
		}
		dir, err := memutil.AbsolutePath("claude-memory.paths", entry, memutil.Directory)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	if len(dirs) == 0 {
		return nil, domain.NewValidationError("claude-memory.paths", "must contain at least one directory")
	}
	sort.Strings(dirs)
	return &Source{connection: conn, dirs: dirs}, nil
}

// CollectionName is the collection of one directory.
func CollectionName(dir string) string {
	return memutil.SanitizeName(filepath.Base(dir)) + "-" + memutil.ShortHash(dir, 8)
}

func streamFor(dir string) string { return Name + "-" + memutil.ShortHash(dir, 16) }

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

// Check lists every directory and verifies its layout.
func (s *Source) Check(ctx context.Context) error {
	for _, dir := range s.dirs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := s.listDir(ctx, dir); err != nil {
			return err
		}
	}
	return nil
}

// memoryFile is one candidate file of a directory.
type memoryFile struct {
	name string
	info os.FileInfo
	// id is the foreign id: the file stem with %XX escapes decoded.
	id string
	// ambiguous marks a file whose id another file of the directory has.
	ambiguous bool
}

// stemID is the foreign id of a file name: the name without .md, with %XX
// escapes decoded so an id may hold characters a file name cannot (/ or :).
// A stem that does not decode to valid UTF-8 is used as written.
func stemID(name string) string {
	stem := strings.TrimSuffix(name, filepath.Ext(name))
	if !strings.Contains(stem, "%") {
		return stem
	}
	decoded, err := url.PathUnescape(stem)
	if err != nil || !utf8.ValidString(decoded) {
		return stem
	}
	return decoded
}

// markAmbiguous sets the ids and flags files whose ids collide (a%3Ab.md
// and a:b.md); both are skipped rather than overwriting each other.
func markAmbiguous(files []memoryFile) {
	owners := make(map[string]int, len(files))
	for index := range files {
		files[index].id = stemID(files[index].name)
		owners[files[index].id]++
	}
	for index := range files {
		files[index].ambiguous = owners[files[index].id] > 1
	}
}

// listDir returns the sorted candidate files and refuses an unknown layout
// or a directory over the file cap.
func (s *Source) listDir(ctx context.Context, dir string) ([]memoryFile, error) {
	listing, err := s.scanDir(ctx, dir)
	if listing.unreadable > 0 {
		s.count(func(st *Stats) { st.Skipped += listing.unreadable })
	}
	if err != nil {
		return nil, err
	}
	return listing.files, nil
}

// dirListing is one listing of a memory directory: the candidate files and
// the number of memory files skipped whole (not regular, no file info).
type dirListing struct {
	files      []memoryFile
	unreadable int
}

// scanDir lists one directory without touching Stats.
func (s *Source) scanDir(ctx context.Context, dir string) (dirListing, error) {
	base := filepath.Base(dir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return dirListing{}, fmt.Errorf("claude-memory read: directory %q: %w", base, errors.Unwrap(err))
	}
	var out dirListing
	hasIndex := false
	for _, entry := range entries {
		name := entry.Name()
		if !strings.EqualFold(filepath.Ext(name), ".md") {
			continue
		}
		if strings.EqualFold(name, IndexFile) {
			hasIndex = true
			continue
		}
		if !entry.Type().IsRegular() {
			out.unreadable++
			continue
		}
		info, err := entry.Info()
		if err != nil {
			out.unreadable++
			continue
		}
		out.files = append(out.files, memoryFile{name: name, info: info})
	}
	if len(out.files) > MaxFilesPerDir {
		return out, fmt.Errorf("claude-memory read: directory %q holds %d memory files, more than the limit of %d", base, len(out.files), MaxFilesPerDir)
	}
	sort.Slice(out.files, func(i, j int) bool { return out.files[i].name < out.files[j].name })
	markAmbiguous(out.files)
	if !hasIndex && !s.anyFrontmatter(ctx, dir, out.files) {
		return out, fmt.Errorf("%w: directory %q has no %s and no Markdown file with frontmatter; %s", ErrUnknownLayout, base, IndexFile, supportedLayout)
	}
	return out, nil
}

// anyFrontmatter reports whether one of the first probeFiles files starts
// with a frontmatter delimiter.
func (s *Source) anyFrontmatter(ctx context.Context, dir string, files []memoryFile) bool {
	for index, file := range files {
		if index == probeFiles || ctx.Err() != nil {
			return false
		}
		data, ok := readBounded(filepath.Join(dir, file.name), file.info, 8)
		if ok && bytes.HasPrefix(bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF}), []byte("---")) {
			return true
		}
	}
	return false
}

// Read returns the next batch. See the package doc.
func (s *Source) Read(ctx context.Context, req ports.ReadRequest) (ports.ReadBatch, error) {
	if err := ctx.Err(); err != nil {
		return ports.ReadBatch{}, err
	}
	if req.Connection.ID != s.connection.ID || req.Connection.Provider != Name {
		return ports.ReadBatch{}, domain.NewValidationError("claude-memory.connection", "does not match source connection")
	}
	limit := memutil.ReadLimit(req.Limit)
	var items []domain.Item
	var checkpoints []domain.Checkpoint
	more := false
	for _, dir := range s.dirs {
		if len(items) >= limit {
			more = true
			break
		}
		result, err := s.readDir(ctx, dir, req.Checkpoints, limit-len(items))
		if err != nil {
			return ports.ReadBatch{}, err
		}
		items = append(items, result.items...)
		if result.checkpoint != nil {
			checkpoints = append(checkpoints, *result.checkpoint)
		}
		if result.more {
			more = true
			break
		}
	}
	sort.Slice(checkpoints, func(i, j int) bool { return checkpoints[i].Stream < checkpoints[j].Stream })
	return ports.ReadBatch{Items: items, Checkpoints: checkpoints, More: more}, nil
}

type dirResult struct {
	items      []domain.Item
	checkpoint *domain.Checkpoint
	more       bool
}

func (s *Source) readDir(ctx context.Context, dir string, stored map[string]domain.Checkpoint, limit int) (dirResult, error) {
	stream := streamFor(dir)
	var previous cursor
	found, err := memutil.DecodeCheckpoint(stored, stream, checkpointVersion, "claude-memory.checkpoint", &previous)
	if err != nil {
		return dirResult{}, err
	}
	prev, err := decodeSet(previous.Prev)
	if err != nil {
		return dirResult{}, err
	}
	cur, err := decodeSet(previous.Cur)
	if err != nil {
		return dirResult{}, err
	}
	files, err := s.listDir(ctx, dir)
	if err != nil {
		return dirResult{}, err
	}
	collection := CollectionName(dir)
	position := previous
	var result dirResult
	for _, file := range files {
		if file.name <= previous.Pos {
			continue
		}
		if err := ctx.Err(); err != nil {
			return dirResult{}, err
		}
		if len(result.items) == limit {
			result.more = true
			break
		}
		fp := fingerprint(file)
		cur = append(cur, fp)
		position.Pos = file.name
		s.count(func(st *Stats) { st.Files++ })
		if _, seen := slices.BinarySearch(prev, fp); seen {
			s.count(func(st *Stats) { st.Unchanged++ })
			continue
		}
		if item, ok := s.readMemory(dir, collection, file); ok {
			result.items = append(result.items, item)
		}
	}
	slices.Sort(cur)
	if result.more {
		position.Cur = encodeSet(cur)
	} else {
		position = cursor{Prev: encodeSet(cur)}
	}
	if found && position == previous {
		return result, nil
	}
	checkpoint, err := memutil.EncodeCheckpoint(stream, checkpointVersion, position)
	if err != nil {
		return dirResult{}, err
	}
	result.checkpoint = &checkpoint
	return result, nil
}

// fingerprint is the first 8 bytes of sha256(name, size, modification time).
func fingerprint(file memoryFile) uint64 {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%d\x00%d", file.name, file.info.Size(), file.info.ModTime().UnixNano()))
	return binary.BigEndian.Uint64(sum[:8])
}

func encodeSet(set []uint64) string {
	if len(set) == 0 {
		return ""
	}
	buf := make([]byte, 8*len(set))
	for index, value := range set {
		binary.BigEndian.PutUint64(buf[index*8:], value)
	}
	return base64.RawStdEncoding.EncodeToString(buf)
}

func decodeSet(raw string) ([]uint64, error) {
	if raw == "" {
		return nil, nil
	}
	buf, err := base64.RawStdEncoding.DecodeString(raw)
	if err != nil || len(buf)%8 != 0 || len(buf) > 8*MaxFilesPerDir {
		return nil, domain.NewValidationError("claude-memory.checkpoint", "is invalid")
	}
	set := make([]uint64, len(buf)/8)
	for index := range set {
		set[index] = binary.BigEndian.Uint64(buf[index*8:])
	}
	slices.Sort(set)
	return set, nil
}

// readBounded reads at most limit bytes of the file info describes, or
// reports false when it is larger, swapped or unreadable.
func readBounded(path string, info os.FileInfo, limit int64) ([]byte, bool) {
	file, same, err := memutil.OpenSame(path, info)
	if err != nil || !same {
		return nil, false
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, limit))
	return data, err == nil
}

// frontmatter is the metadata a memory file may carry.
type frontmatter struct {
	Name        string   `yaml:"name"`
	Description string   `yaml:"description"`
	Type        string   `yaml:"type"`
	Tags        []string `yaml:"tags"`
	Labels      []string `yaml:"labels"`
	CreatedAt   string   `yaml:"created_at"`
	UpdatedAt   string   `yaml:"updated_at"`
	Metadata    struct {
		Type string `yaml:"type"`
	} `yaml:"metadata"`
}

// skip is why Read skips a memory file.
type skip int

const (
	skipNone skip = iota
	skipTooLarge
	skipUnreadable
	skipBadEncoding
	skipBadFrontmatter
	skipEmptyBody
	skipBadID
)

// countSkip adds one skipped file to the counter of its reason.
func countSkip(st *Stats, reason skip) {
	switch reason {
	case skipTooLarge:
		st.TooLarge++
	case skipUnreadable:
		st.Skipped++
	case skipBadEncoding:
		st.BadEncoding++
	case skipBadFrontmatter:
		st.BadFrontmatter++
	case skipEmptyBody:
		st.EmptyBody++
	case skipBadID:
		st.BadID++
	}
}

// readMemory reads and maps one file; false skips it (counted).
func (s *Source) readMemory(dir, collection string, file memoryFile) (domain.Item, bool) {
	item, reason := s.parseMemory(dir, collection, file)
	if reason != skipNone {
		s.count(func(st *Stats) { countSkip(st, reason) })
		return domain.Item{}, false
	}
	s.count(func(st *Stats) { st.Items++ })
	return item, true
}

// parseMemory reads and maps one file without counting.
func (s *Source) parseMemory(dir, collection string, file memoryFile) (domain.Item, skip) {
	if file.info.Size() > MaxFileBytes {
		return domain.Item{}, skipTooLarge
	}
	data, ok := readBounded(filepath.Join(dir, file.name), file.info, MaxFileBytes+1)
	if !ok || len(data) > MaxFileBytes {
		return domain.Item{}, skipUnreadable
	}
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return domain.Item{}, skipBadEncoding
	}
	var meta frontmatter
	body, err := markdown.Parse(data, &meta)
	switch {
	case errors.Is(err, markdown.ErrMissingFrontmatter):
		meta, body = frontmatter{}, strings.ReplaceAll(string(data), "\r\n", "\n")
	case err != nil:
		return domain.Item{}, skipBadFrontmatter
	}
	if !memutil.ValidText(body) {
		return domain.Item{}, skipEmptyBody
	}
	externalID, ok := memutil.ExternalID(Name, collection, file.id)
	if !ok || file.ambiguous {
		return domain.Item{}, skipBadID
	}
	labels := append([]string{meta.Type, meta.Metadata.Type}, meta.Tags...)
	created := memutil.ParseTime(meta.CreatedAt)
	updated := memutil.ParseTime(meta.UpdatedAt)
	if updated.IsZero() {
		updated = created
	}
	item := domain.Item{
		Ref:       domain.ItemRef{ConnectionID: s.connection.ID, ExternalID: externalID},
		Kind:      domain.ItemMemory,
		Title:     memutil.Title(firstNonBlank(meta.Description, meta.Name), body),
		Body:      body,
		Labels:    memutil.Labels(append(labels, meta.Labels...)...),
		CreatedAt: created, UpdatedAt: updated,
	}
	if len(s.connection.Projects) == 1 {
		item.ProjectID = s.connection.Projects[0]
	}
	return item, skipNone
}

func firstNonBlank(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

var _ ports.Source = (*Source)(nil)
