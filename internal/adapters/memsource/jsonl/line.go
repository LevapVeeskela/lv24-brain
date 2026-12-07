package jsonl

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
	// maxLabels caps the labels mapped from metadata.
	maxLabels = 32
	// maxLabelBytes matches the domain tag limit.
	maxLabelBytes = 256
	// maxAuthorRunes caps the mapped author.
	maxAuthorRunes = 200
	// unixMillisThreshold separates numeric seconds from milliseconds.
	unixMillisThreshold = 1e12
)

// outcome classifies one line.
type outcome int

const (
	outcomeBlank outcome = iota
	outcomeItem
	outcomeTombstone
	outcomeInvalidJSON
	outcomeMissingFields
	outcomeBadEncoding
	outcomeBadID
	outcomeTooLong
)

// recognised reports a line in the memory-jsonl shape, emitted or not.
func (o outcome) recognised() bool {
	return o == outcomeItem || o == outcomeTombstone || o == outcomeBadID
}

func (o outcome) count(stats *Stats) {
	if o != outcomeBlank {
		stats.Lines++
	}
	switch o {
	case outcomeItem:
		stats.Items++
	case outcomeTombstone:
		stats.Tombstones++
	case outcomeInvalidJSON:
		stats.InvalidJSON++
	case outcomeMissingFields:
		stats.MissingFields++
	case outcomeBadEncoding:
		stats.BadEncoding++
	case outcomeBadID:
		stats.BadID++
	case outcomeTooLong:
		stats.TooLong++
	}
}

// parsedLine is the verdict for one line; item is nil unless emitted.
// vector is the raw "vector" value of an item line, read only by the vector
// scan.
type parsedLine struct {
	outcome outcome
	item    *domain.Item
	vector  json.RawMessage
}

// memoryLine is the decoded shape of one line.
type memoryLine struct {
	ID        json.RawMessage `json:"id"`
	Text      *string         `json:"text"`
	Metadata  json.RawMessage `json:"metadata"`
	Vector    json.RawMessage `json:"vector"`
	CreatedAt json.RawMessage `json:"created_at"`
	UpdatedAt json.RawMessage `json:"updated_at"`
	Deleted   bool            `json:"deleted"`
}

// parseLine maps one line to an item of the given collection. The connection
// and project are set by the caller.
func parseLine(line rawLine, collection string) parsedLine {
	if line.tooLong {
		return parsedLine{outcome: outcomeTooLong}
	}
	data := bytes.TrimSpace(line.data)
	if len(data) == 0 {
		return parsedLine{outcome: outcomeBlank}
	}
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return parsedLine{outcome: outcomeBadEncoding}
	}
	decoded, ok := decodeLine(data)
	if !ok {
		return parsedLine{outcome: outcomeInvalidJSON}
	}
	foreignID, ok := lineID(decoded.ID)
	if !ok {
		return parsedLine{outcome: outcomeMissingFields}
	}
	externalID := Name + ":" + collection + ":" + foreignID
	if domain.ValidateExternalID("memory-jsonl.id", externalID) != nil {
		return parsedLine{outcome: outcomeBadID}
	}
	ref := domain.ItemRef{ExternalID: externalID}
	if decoded.Deleted {
		return parsedLine{outcome: outcomeTombstone, item: &domain.Item{Ref: ref, Deleted: true}}
	}
	if decoded.Text == nil || strings.TrimSpace(*decoded.Text) == "" {
		return parsedLine{outcome: outcomeMissingFields}
	}
	if strings.ContainsRune(*decoded.Text, 0) {
		return parsedLine{outcome: outcomeBadEncoding}
	}
	item := buildItem(ref, *decoded.Text, decoded)
	return parsedLine{outcome: outcomeItem, item: &item, vector: decoded.Vector}
}

// decodeLine decodes a JSON object line; anything else is invalid.
func decodeLine(data []byte) (memoryLine, bool) {
	if data[0] != '{' {
		return memoryLine{}, false
	}
	var decoded memoryLine
	if err := json.Unmarshal(data, &decoded); err != nil {
		return memoryLine{}, false
	}
	return decoded, true
}

// completeObject reports a whole JSON object, used for a final line that has
// no line break yet.
func completeObject(data []byte) bool {
	data = bytes.TrimSpace(data)
	return len(data) > 0 && data[0] == '{' && json.Valid(data)
}

// lineID accepts a non-empty string or a JSON number (kept as written).
func lineID(raw json.RawMessage) (string, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return "", false
	}
	if raw[0] == '"' {
		var id string
		if json.Unmarshal(raw, &id) != nil {
			return "", false
		}
		id = strings.TrimSpace(id)
		return id, id != ""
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

// metadata holds the well-known keys; every other key is ignored.
type metadata struct {
	Title  *string           `json:"title"`
	Author *string           `json:"author"`
	User   *string           `json:"user"`
	Tags   []json.RawMessage `json:"tags"`
	Labels []json.RawMessage `json:"labels"`
	URL    *string           `json:"url"`
}

func buildItem(ref domain.ItemRef, text string, decoded memoryLine) domain.Item {
	meta := decodeMetadata(decoded.Metadata)
	created := parseTime(decoded.CreatedAt)
	updated := parseTime(decoded.UpdatedAt)
	if updated.IsZero() {
		updated = created
	}
	return domain.Item{
		Ref:   ref,
		Kind:  domain.ItemMemory,
		Title: itemTitle(meta, text),
		// The body is passed through (a line is at most MaxLineBytes): the
		// host cuts a body over domain.MaxItemBodyBytes, marks the cut and
		// counts it.
		Body:      text,
		URL:       itemURL(meta),
		Author:    itemAuthor(meta),
		Labels:    itemLabels(meta),
		CreatedAt: created,
		UpdatedAt: updated,
	}
}

// decodeMetadata ignores metadata that is absent, null or not an object, and
// any key whose value has an unexpected type.
func decodeMetadata(raw json.RawMessage) metadata {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return metadata{}
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return metadata{}
	}
	var meta metadata
	decodeField(fields["title"], &meta.Title)
	decodeField(fields["author"], &meta.Author)
	decodeField(fields["user"], &meta.User)
	decodeField(fields["tags"], &meta.Tags)
	decodeField(fields["labels"], &meta.Labels)
	decodeField(fields["url"], &meta.URL)
	return meta
}

func decodeField[T any](raw json.RawMessage, target *T) {
	if len(raw) == 0 {
		return
	}
	var value T
	if json.Unmarshal(raw, &value) == nil {
		*target = value
	}
}

// itemTitle is the metadata title or the first non-empty text line, one line
// and at most MaxTitleRunes runes.
func itemTitle(meta metadata, text string) string {
	if meta.Title != nil {
		if title := oneLine(*meta.Title, MaxTitleRunes); title != "" {
			return title
		}
	}
	for _, line := range strings.Split(text, "\n") {
		if title := oneLine(line, MaxTitleRunes); title != "" {
			return title
		}
	}
	return oneLine(text, MaxTitleRunes)
}

func itemAuthor(meta metadata) string {
	for _, candidate := range []*string{meta.Author, meta.User} {
		if candidate != nil {
			if author := oneLine(*candidate, maxAuthorRunes); author != "" {
				return author
			}
		}
	}
	return ""
}

func itemURL(meta metadata) string {
	if meta.URL == nil {
		return ""
	}
	url := strings.TrimSpace(*meta.URL)
	if domain.ValidateSourceURL("memory-jsonl.url", url) != nil {
		return ""
	}
	return url
}

// itemLabels merges tags and labels: trimmed, one line, at most 256 bytes,
// deduplicated in order, at most maxLabels.
func itemLabels(meta metadata) []string {
	seen := map[string]struct{}{}
	var labels []string
	for _, raw := range append(append([]json.RawMessage(nil), meta.Tags...), meta.Labels...) {
		var label string
		if json.Unmarshal(raw, &label) != nil {
			continue
		}
		label = oneLine(label, maxLabelBytes)
		if label == "" || len(label) > maxLabelBytes {
			continue
		}
		if _, ok := seen[label]; ok {
			continue
		}
		seen[label] = struct{}{}
		labels = append(labels, label)
		if len(labels) == maxLabels {
			break
		}
	}
	return labels
}

// parseTime accepts an RFC 3339 string or a Unix time in seconds or
// milliseconds; anything else is unknown (zero).
func parseTime(raw json.RawMessage) time.Time {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return time.Time{}
	}
	if raw[0] == '"' {
		var text string
		if json.Unmarshal(raw, &text) != nil {
			return time.Time{}
		}
		parsed, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(text))
		if err != nil {
			return time.Time{}
		}
		return parsed.UTC()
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

// oneLine replaces control characters with spaces, collapses whitespace and
// caps the result at limit runes on a rune boundary.
func oneLine(value string, limit int) string {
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
	runes := []rune(cleaned)
	return strings.TrimSpace(string(runes[:limit]))
}
