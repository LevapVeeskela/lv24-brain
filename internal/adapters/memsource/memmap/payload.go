package memmap

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// LabelKey maps one payload key to a label: a string value v becomes
// Prefix+v (mem0's user_id becomes "user:<id>").
type LabelKey struct {
	Key    string
	Prefix string
}

// PayloadMapping names the keys of a JSON payload object (a Qdrant payload, a
// Postgres JSONB column) that hold the memory fields. Only Text is required.
// Other keys of the payload are ignored and never copied into an item.
type PayloadMapping struct {
	// ID, when set, names a key holding the stable foreign id instead of the
	// store's own record id.
	ID      string
	Text    string
	Title   string
	Author  string
	URL     string
	Labels  string
	Created string
	Updated string
	// LabelKeys add one label per scalar key.
	LabelKeys []LabelKey
}

// Outcome classifies one payload.
type Outcome int

const (
	// OutcomeItem: the payload maps to an item.
	OutcomeItem Outcome = iota
	// OutcomeMissingText: the text key is absent, not a string or blank.
	OutcomeMissingText
	// OutcomeBadEncoding: the text holds NUL or invalid UTF-8.
	OutcomeBadEncoding
	// OutcomeTooLong: the text is over MaxTextBytes.
	OutcomeTooLong
)

// Keys returns the distinct non-empty keys of the mapping in a fixed order.
func (m PayloadMapping) Keys() []string {
	var keys []string
	add := func(key string) {
		if key == "" {
			return
		}
		for _, existing := range keys {
			if existing == key {
				return
			}
		}
		keys = append(keys, key)
	}
	for _, key := range []string{m.ID, m.Text, m.Title, m.Author, m.URL, m.Labels, m.Created, m.Updated} {
		add(key)
	}
	for _, label := range m.LabelKeys {
		add(label.Key)
	}
	return keys
}

// Validate checks that Text is set and every key is one line of at most
// MaxKeyBytes. field prefixes the error (for example "qdrant").
func (m PayloadMapping) Validate(field string) error {
	if strings.TrimSpace(m.Text) == "" {
		return domain.NewValidationError(field+".textkey", "is required")
	}
	for _, key := range m.Keys() {
		if err := ValidateKey(field, key); err != nil {
			return err
		}
	}
	return nil
}

// ValidateKey checks one payload key named in a setting.
func ValidateKey(field, key string) error {
	if key == "" || key != strings.TrimSpace(key) || len(key) > MaxKeyBytes || !utf8.ValidString(key) || strings.ContainsFunc(key, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return domain.NewValidationError(field+".key", "payload keys must be one line of 1 to 256 bytes without surrounding space")
	}
	return nil
}

// Map maps the payload values (key -> raw JSON value) to fields. The text
// must be a JSON string that TextOK accepts; every other key is optional and
// ignored when its value has an unexpected type.
func (m PayloadMapping) Map(values map[string]json.RawMessage) (Fields, Outcome) {
	text, ok := stringValue(values[m.Text])
	switch {
	case !ok || strings.TrimSpace(text) == "":
		return Fields{}, OutcomeMissingText
	case len(text) > MaxTextBytes:
		return Fields{}, OutcomeTooLong
	case !utf8.ValidString(text) || strings.ContainsRune(text, 0):
		return Fields{}, OutcomeBadEncoding
	}
	fields := Fields{Text: text}
	if m.Title != "" {
		fields.Title, _ = stringValue(values[m.Title])
	}
	if m.Author != "" {
		fields.Author, _ = stringValue(values[m.Author])
	}
	if m.URL != "" {
		fields.URL, _ = stringValue(values[m.URL])
	}
	if m.Labels != "" {
		fields.Labels = StringList(values[m.Labels])
	}
	for _, label := range m.LabelKeys {
		if value, ok := scalarValue(values[label.Key]); ok && strings.TrimSpace(value) != "" {
			fields.Labels = append(fields.Labels, label.Prefix+strings.TrimSpace(value))
		}
	}
	if m.Created != "" {
		fields.CreatedAt = ParseTime(values[m.Created])
	}
	if m.Updated != "" {
		fields.UpdatedAt = ParseTime(values[m.Updated])
	}
	return fields, OutcomeItem
}

// IDValue returns the foreign id held by the ID key: a string, or a JSON
// number kept as written.
func (m PayloadMapping) IDValue(values map[string]json.RawMessage) (string, bool) {
	if m.ID == "" {
		return "", false
	}
	return scalarValue(values[m.ID])
}

// StringList reads a JSON array of strings (non-strings skipped) or a single
// string.
func StringList(raw json.RawMessage) []string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil
	}
	if single, ok := stringValue(raw); ok {
		return []string{single}
	}
	var items []json.RawMessage
	if raw[0] != '[' || json.Unmarshal(raw, &items) != nil {
		return nil
	}
	var out []string
	for _, item := range items {
		if value, ok := stringValue(item); ok {
			out = append(out, value)
		}
	}
	return out
}

func stringValue(raw json.RawMessage) (string, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '"' {
		return "", false
	}
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return "", false
	}
	return value, true
}

// scalarValue reads a JSON string, or a JSON number kept as written.
func scalarValue(raw json.RawMessage) (string, bool) {
	if value, ok := stringValue(raw); ok {
		return value, true
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || !(raw[0] == '-' || raw[0] >= '0' && raw[0] <= '9') {
		return "", false
	}
	var number json.Number
	if json.Unmarshal(raw, &number) != nil {
		return "", false
	}
	if _, err := number.Float64(); err != nil {
		return "", false
	}
	return number.String(), true
}
