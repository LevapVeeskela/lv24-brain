package chroma

import (
	"strconv"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/internal/memutil"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// DocumentKey is the metadata key under which Chroma stores the document.
const DocumentKey = "chroma:document"

// LabelRule maps one metadata key to labels.
type LabelRule struct {
	// Key is the metadata key.
	Key string
	// Prefix is put before each label (for example "user:").
	Prefix string
	// Split splits a string value on commas.
	Split bool
}

// Mapping names the metadata keys a source maps to item fields. Every list
// is tried in order and the first non-empty value wins; LabelRules are all
// applied. Keys that are not named are ignored. The read path selects only
// the named keys, so a preset (such as mem0 over Chroma) changes the
// mapping without touching the reader.
type Mapping struct {
	// DocumentKey is the key of the body text (DocumentKey by default).
	DocumentKey string
	TitleKeys   []string
	AuthorKeys  []string
	LabelRules  []LabelRule
	URLKeys     []string
	// CreatedKeys and UpdatedKeys take RFC 3339 / SQLite text or Unix
	// seconds or milliseconds; updated falls back to created.
	CreatedKeys []string
	UpdatedKeys []string
}

// DefaultMapping is the mapping of plain Chroma collections.
func DefaultMapping() Mapping {
	return Mapping{
		DocumentKey: DocumentKey,
		TitleKeys:   []string{"title"},
		AuthorKeys:  []string{"author", "user"},
		LabelRules:  []LabelRule{{Key: "labels", Split: true}, {Key: "tags", Split: true}},
		URLKeys:     []string{"url"},
		CreatedKeys: []string{"created_at"},
		UpdatedKeys: []string{"updated_at"},
	}
}

// Validate checks that the mapping names a document key and no blank key.
func (m Mapping) Validate() error {
	if strings.TrimSpace(m.DocumentKey) == "" {
		return domain.NewValidationError("chroma.mapping", "needs a document key")
	}
	for _, key := range m.keys() {
		if strings.TrimSpace(key) == "" {
			return domain.NewValidationError("chroma.mapping", "has a blank key")
		}
	}
	return nil
}

// keys lists every metadata key the mapping reads, the document first.
func (m Mapping) keys() []string {
	keys := []string{m.DocumentKey}
	keys = append(keys, m.TitleKeys...)
	keys = append(keys, m.AuthorKeys...)
	for _, rule := range m.LabelRules {
		keys = append(keys, rule.Key)
	}
	keys = append(keys, m.URLKeys...)
	keys = append(keys, m.CreatedKeys...)
	return append(keys, m.UpdatedKeys...)
}

// metaValue is one metadata value: a string, or a number.
type metaValue struct {
	text    string
	isText  bool
	number  float64
	isNum   bool
	tooLong bool
}

func (v metaValue) String() string {
	switch {
	case v.isText:
		return v.text
	case v.isNum:
		return strconv.FormatFloat(v.number, 'f', -1, 64)
	}
	return ""
}

func first(meta map[string]metaValue, keys []string) metaValue {
	for _, key := range keys {
		if value, ok := meta[key]; ok && strings.TrimSpace(value.String()) != "" {
			return value
		}
	}
	return metaValue{}
}

func timeOf(value metaValue) time.Time {
	switch {
	case value.isText:
		return memutil.ParseTime(value.text)
	case value.isNum:
		return memutil.UnixTime(value.number)
	}
	return time.Time{}
}

// apply fills the mapped fields of item from meta.
func (m Mapping) apply(item *domain.Item, meta map[string]metaValue) {
	item.Title = memutil.Title(first(meta, m.TitleKeys).String(), item.Body)
	item.Author = memutil.Author(first(meta, m.AuthorKeys).String())
	item.URL = memutil.URL(first(meta, m.URLKeys).String())
	var labels []string
	for _, rule := range m.LabelRules {
		value, ok := meta[rule.Key]
		if !ok {
			continue
		}
		parts := []string{value.String()}
		if rule.Split {
			parts = memutil.SplitList(value.String())
		}
		for _, part := range parts {
			if strings.TrimSpace(part) != "" {
				labels = append(labels, rule.Prefix+strings.TrimSpace(part))
			}
		}
	}
	item.Labels = memutil.Labels(labels...)
	item.CreatedAt = timeOf(first(meta, m.CreatedKeys))
	item.UpdatedAt = timeOf(first(meta, m.UpdatedKeys))
	if item.UpdatedAt.IsZero() {
		item.UpdatedAt = item.CreatedAt
	}
}
