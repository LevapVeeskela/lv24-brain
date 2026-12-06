// Package memmap holds the item mapping rules shared by the network memory
// sources (qdrant, pgvector and the mem0 preset over them): the external id
// form, the title, author, label, URL and time rules of the memory family
// (the same norms as memory-jsonl and the memtest kit), the mapping of a
// JSON payload object to those fields and the vector settings. It depends on
// the domain only.
package memmap

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

const (
	// MaxTitleRunes caps the item title (the memory family norm).
	MaxTitleRunes = 120
	// MaxLabels caps the labels of one item.
	MaxLabels = 32
	// MaxLabelBytes matches the domain tag limit.
	MaxLabelBytes = 256
	// MaxAuthorRunes caps the mapped author.
	MaxAuthorRunes = 200
	// MaxTextBytes bounds the memory text a network source accepts; a longer
	// text is skipped and counted, never buffered into an item. The host cuts
	// bodies over domain.MaxItemBodyBytes itself.
	MaxTextBytes = 1 << 20
	// MaxKeyBytes bounds a payload key named in a setting.
	MaxKeyBytes = 256

	unixMillisThreshold = 1e12
)

// Fields is the mapped content of one memory.
type Fields struct {
	Text      string
	Title     string
	Author    string
	URL       string
	Labels    []string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// ExternalID builds "<provider>:<collection>:<foreign id>". The foreign id is
// never trimmed: an empty id, an id with surrounding whitespace (" a" and "a"
// would otherwise collapse, and ForeignID could not find it again) or an
// external id that domain.ValidateExternalID refuses (control characters,
// over 1024 bytes) reports false, and the caller counts it as a bad id.
func ExternalID(provider, collection, foreignID string) (string, bool) {
	if foreignID == "" || strings.TrimSpace(foreignID) != foreignID {
		return "", false
	}
	id := provider + ":" + collection + ":" + foreignID
	if domain.ValidateExternalID("memory.id", id) != nil {
		return "", false
	}
	return id, true
}

// ForeignID returns the foreign id part of an external id of the given
// provider and collection, or false when the id belongs elsewhere.
func ForeignID(provider, collection, externalID string) (string, bool) {
	prefix := provider + ":" + collection + ":"
	if !strings.HasPrefix(externalID, prefix) {
		return "", false
	}
	foreign := externalID[len(prefix):]
	if foreign == "" || strings.TrimSpace(foreign) != foreign {
		return "", false
	}
	return foreign, true
}

// Item builds the live item of a memory of conn. The body is the text
// unchanged; the project is set when the connection feeds exactly one.
func Item(conn domain.Connection, externalID string, fields Fields) domain.Item {
	updated := fields.UpdatedAt
	if updated.IsZero() {
		updated = fields.CreatedAt
	}
	item := domain.Item{
		Ref:       domain.ItemRef{ConnectionID: conn.ID, ExternalID: externalID},
		Kind:      domain.ItemMemory,
		Title:     Title(fields.Title, fields.Text),
		Body:      fields.Text,
		URL:       URL(fields.URL),
		Author:    OneLine(fields.Author, MaxAuthorRunes),
		Labels:    Labels(fields.Labels),
		CreatedAt: fields.CreatedAt,
		UpdatedAt: updated,
	}
	if len(conn.Projects) == 1 {
		item.ProjectID = conn.Projects[0]
	}
	return item
}

// TextOK reports a usable memory text: non-blank, valid UTF-8 without NUL and
// at most MaxTextBytes.
func TextOK(text string) bool {
	return strings.TrimSpace(text) != "" && len(text) <= MaxTextBytes && utf8.ValidString(text) && !strings.ContainsRune(text, 0)
}

// Title is the metadata title or the first non-empty text line, one line and
// at most MaxTitleRunes runes.
func Title(title, text string) string {
	if cleaned := OneLine(title, MaxTitleRunes); cleaned != "" {
		return cleaned
	}
	for _, line := range strings.Split(text, "\n") {
		if cleaned := OneLine(line, MaxTitleRunes); cleaned != "" {
			return cleaned
		}
	}
	return OneLine(text, MaxTitleRunes)
}

// URL keeps an absolute http(s) URL without credentials, else "".
func URL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || domain.ValidateSourceURL("memory.url", raw) != nil {
		return ""
	}
	return raw
}

// Labels trims each label to one line, drops empty and over-long ones,
// deduplicates in order and keeps at most MaxLabels.
func Labels(values []string) []string {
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

// ParseTime accepts a JSON RFC 3339 string or a Unix time in seconds or
// milliseconds; anything else is unknown (zero).
func ParseTime(raw json.RawMessage) time.Time {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return time.Time{}
	}
	if raw[0] == '"' {
		var text string
		if json.Unmarshal(raw, &text) != nil {
			return time.Time{}
		}
		return ParseTimeText(text)
	}
	value, err := strconv.ParseFloat(string(raw), 64)
	if err != nil || value <= 0 || value > 1e15 {
		return time.Time{}
	}
	if value >= unixMillisThreshold {
		return time.UnixMilli(int64(value)).UTC()
	}
	return time.Unix(int64(value), 0).UTC()
}

// ParseTimeText parses an RFC 3339 time; a time without a zone offset (as
// Python's isoformat writes for a naive datetime) is read as UTC.
func ParseTimeText(text string) time.Time {
	text = strings.TrimSpace(text)
	if parsed, err := time.Parse(time.RFC3339Nano, text); err == nil {
		return parsed.UTC()
	}
	if parsed, err := time.Parse("2006-01-02T15:04:05.999999999", text); err == nil {
		return parsed.UTC()
	}
	return time.Time{}
}
