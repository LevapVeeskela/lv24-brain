// Package memutil holds the rules the store sources of the memory family
// share with the reference source memory-jsonl: the title rule, label and
// author normalisation, time parsing, id validation, path checks, vector
// settings and checkpoint encoding. It is internal to internal/adapters/memsource
// and holds no I/O beyond the read-only SQLite open in sqlite.go.
package memutil

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

const (
	// DefaultReadLimit applies when ReadRequest.Limit <= 0.
	DefaultReadLimit = 100
	// MaxReadLimit bounds the items of one batch.
	MaxReadLimit = 500
	// MaxTitleRunes caps the item title (the memory-jsonl norm).
	MaxTitleRunes = 120
	// MaxLabels caps the labels of one item.
	MaxLabels = 32
	// MaxLabelBytes matches the domain tag limit.
	MaxLabelBytes = 256
	// MaxAuthorRunes caps the author.
	MaxAuthorRunes = 200
	// MaxKeyBytes caps a foreign id or change key a cursor may hold; it is
	// the external id length limit. Longer values are skipped and counted,
	// so row content can never push a checkpoint over its size limit.
	MaxKeyBytes = 1024
	// MaxSeen caps the fingerprints a cursor keeps for its boundary key.
	MaxSeen = 256
	// fingerprintHex is the length of one fingerprint (8 bytes in hex).
	fingerprintHex = 16
	// unixMillisThreshold separates numeric seconds from milliseconds.
	unixMillisThreshold = 1e12
)

// ReadLimit normalises ReadRequest.Limit into 1..MaxReadLimit.
func ReadLimit(limit int) int {
	if limit <= 0 {
		return DefaultReadLimit
	}
	return min(limit, MaxReadLimit)
}

// OneLine replaces control characters with spaces, collapses whitespace and
// caps the result at limit runes on a rune boundary.
func OneLine(value string, limit int) string {
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, value)
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	if utf8.RuneCountInString(cleaned) <= limit {
		return cleaned
	}
	return strings.TrimSpace(string([]rune(cleaned)[:limit]))
}

// Title is the family title rule: the metadata title, else the first
// non-empty text line, else the whole text, one line of at most
// MaxTitleRunes runes.
func Title(metaTitle, text string) string {
	if title := OneLine(metaTitle, MaxTitleRunes); title != "" {
		return title
	}
	for _, line := range strings.Split(text, "\n") {
		if title := OneLine(line, MaxTitleRunes); title != "" {
			return title
		}
	}
	return OneLine(text, MaxTitleRunes)
}

// Author normalises an author to one line of at most MaxAuthorRunes runes.
func Author(value string) string { return OneLine(value, MaxAuthorRunes) }

// Labels trims, de-duplicates in order and caps the labels; a label that is
// empty or longer than MaxLabelBytes is dropped.
func Labels(values ...string) []string {
	seen := map[string]struct{}{}
	var labels []string
	for _, value := range values {
		label := OneLine(value, MaxLabelBytes)
		if label == "" || len(label) > MaxLabelBytes {
			continue
		}
		if _, ok := seen[label]; ok {
			continue
		}
		seen[label] = struct{}{}
		labels = append(labels, label)
		if len(labels) == MaxLabels {
			break
		}
	}
	return labels
}

// SplitList splits a comma separated label list.
func SplitList(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// URL returns raw when it is an absolute http(s) URL, else "".
func URL(raw string) string {
	url := strings.TrimSpace(raw)
	if url == "" || domain.ValidateSourceURL("memory.url", url) != nil {
		return ""
	}
	return url
}

// timeLayouts are the text forms ParseTime accepts besides Unix numbers.
var timeLayouts = []string{
	time.RFC3339Nano,
	"2006-01-02 15:04:05.999999999Z07:00",
	"2006-01-02T15:04:05.999999999",
	"2006-01-02 15:04:05.999999999",
	"2006-01-02",
}

// ParseTime accepts RFC 3339, SQLite's "YYYY-MM-DD HH:MM:SS[.fff]" (UTC), a
// date, or a Unix time in seconds or milliseconds; anything else is unknown
// (zero).
func ParseTime(raw string) time.Time {
	text := strings.TrimSpace(raw)
	if text == "" {
		return time.Time{}
	}
	for _, layout := range timeLayouts {
		if parsed, err := time.Parse(layout, text); err == nil {
			return parsed.UTC()
		}
	}
	if value, err := strconv.ParseFloat(text, 64); err == nil {
		return UnixTime(value)
	}
	return time.Time{}
}

// UnixTime converts seconds or milliseconds since the epoch; out-of-range
// values are unknown (zero).
func UnixTime(value float64) time.Time {
	if value <= 0 || value > 1e15 {
		return time.Time{}
	}
	if value >= unixMillisThreshold {
		return time.UnixMilli(int64(value)).UTC()
	}
	return time.Unix(int64(value), 0).UTC()
}

// ExternalID builds "<provider>:<collection>:<foreign id>". It reports false
// for a blank foreign id, one with control characters, or a result that
// fails domain.ValidateExternalID.
func ExternalID(provider, collection, foreign string) (string, bool) {
	if strings.TrimSpace(foreign) == "" || strings.IndexFunc(foreign, unicode.IsControl) >= 0 {
		return "", false
	}
	id := provider + ":" + collection + ":" + foreign
	if domain.ValidateExternalID(provider+".id", id) != nil {
		return "", false
	}
	return id, true
}

// ShortHash is the first n hex digits of sha256(value).
func ShortHash(value string, n int) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])[:n]
}

// SanitizeName keeps [a-z0-9._-] of the lower-cased name, maps other runes
// to '-', collapses dashes and caps the result at 64 bytes; an empty result
// is "default". It is the collection rule of memory-jsonl.
func SanitizeName(raw string) string {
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

// PathKind selects what AbsolutePath accepts.
type PathKind int

const (
	// RegularFile accepts a regular file.
	RegularFile PathKind = iota
	// Directory accepts a directory.
	Directory
)

// AbsolutePath validates one configured path: absolute, without NUL,
// existing, not a symbolic link and of the wanted kind. The error names the
// setting and the base name only.
func AbsolutePath(field, raw string, kind PathKind) (string, error) {
	entry := strings.TrimSpace(raw)
	switch {
	case entry == "":
		return "", domain.NewValidationError(field, "is required")
	case strings.ContainsRune(entry, 0):
		return "", domain.NewValidationError(field, "must not contain NUL")
	case !filepath.IsAbs(entry):
		return "", domain.NewValidationError(field, "must be an absolute path")
	}
	path := filepath.Clean(entry)
	info, err := os.Lstat(path)
	if err != nil {
		return "", domain.NewValidationError(field, fmt.Sprintf("%q is not accessible", filepath.Base(path)))
	}
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		return "", domain.NewValidationError(field, fmt.Sprintf("%q is a symbolic link; give the target path", filepath.Base(path)))
	case kind == Directory && !info.IsDir():
		return "", domain.NewValidationError(field, fmt.Sprintf("%q is not a directory", filepath.Base(path)))
	case kind == RegularFile && !info.Mode().IsRegular():
		return "", domain.NewValidationError(field, fmt.Sprintf("%q is not a regular file", filepath.Base(path)))
	}
	return path, nil
}

// OpenSame opens path and reports false, with the file closed, when the
// opened file is not the one info (from Lstat) describes: the path was
// swapped between the check and the open.
func OpenSame(path string, info os.FileInfo) (*os.File, bool, error) {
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

// ParseSpace reads the vector settings "model", "metric" (cosine|dot|l2,
// default cosine) and "normalised" (true|false). Without a model the space
// is the zero value; Dim is 1 as a placeholder the caller replaces with the
// dimension found in the data.
func ParseSpace(provider string, settings map[string]string) (domain.VectorSpace, error) {
	model := strings.TrimSpace(settings["model"])
	metric := domain.VectorMetric(strings.ToLower(strings.TrimSpace(settings["metric"])))
	if metric == "" {
		metric = domain.VectorMetricCosine
	}
	if !metric.Valid() {
		return domain.VectorSpace{}, domain.NewValidationError(provider+".metric", "must be cosine, dot or l2")
	}
	normalised := false
	switch strings.ToLower(strings.TrimSpace(settings["normalised"])) {
	case "", "false":
	case "true":
		normalised = true
	default:
		return domain.VectorSpace{}, domain.NewValidationError(provider+".normalised", "must be true or false")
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

// EncodeCheckpoint marshals cursor into a checkpoint of stream.
func EncodeCheckpoint(stream string, version int, cursor any) (domain.Checkpoint, error) {
	data, err := json.Marshal(cursor)
	if err != nil {
		return domain.Checkpoint{}, fmt.Errorf("encode checkpoint: %w", err)
	}
	checkpoint := domain.Checkpoint{Stream: stream, Version: version, Data: data}
	if err := checkpoint.Validate(); err != nil {
		return domain.Checkpoint{}, err
	}
	return checkpoint, nil
}

// DecodeCheckpoint loads the checkpoint of stream into out. It reports false
// when there is none; a wrong version or undecodable data is a validation
// error under field.
func DecodeCheckpoint(stored map[string]domain.Checkpoint, stream string, version int, field string, out any) (bool, error) {
	checkpoint, ok := stored[stream]
	if !ok {
		return false, nil
	}
	if checkpoint.Stream != stream || checkpoint.Version != version {
		return false, domain.NewValidationError(field, "unsupported stream or version")
	}
	if err := json.Unmarshal(checkpoint.Data, out); err != nil {
		return false, domain.NewValidationError(field, "is invalid")
	}
	return true, nil
}

// ValidText reports text that can be a body: not blank, valid UTF-8, no NUL.
func ValidText(text string) bool {
	return strings.TrimSpace(text) != "" && utf8.ValidString(text) && !strings.ContainsRune(text, 0)
}

// Fingerprint identifies an item's emitted content: its external id and
// content hash, 8 bytes in hex.
func Fingerprint(item domain.Item) string {
	return ShortHash(item.Ref.ExternalID+"\x00"+item.ComputeHash(), fingerprintHex)
}

// SeenHas reports whether seen, a concatenation of fingerprints, holds fp.
func SeenHas(seen, fp string) bool {
	for index := 0; index+fingerprintHex <= len(seen); index += fingerprintHex {
		if seen[index:index+fingerprintHex] == fp {
			return true
		}
	}
	return false
}

// SeenAdd appends fp to seen unless it is there or seen holds MaxSeen
// fingerprints (an item past the cap is simply emitted again on resume; its
// hash is unchanged, so the host drops it).
func SeenAdd(seen, fp string) string {
	if len(seen) >= MaxSeen*fingerprintHex || SeenHas(seen, fp) {
		return seen
	}
	return seen + fp
}
