package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
	"github.com/levapveeskela/lv24-brain/internal/redact"
)

// The in-memory log ring of the server process (S4 §10). NewLogHandler wraps
// the process log handlers: it redacts every record (redactLogText, and the
// whole value of an attribute whose key names a secret), writes it to the wrapped handler and keeps a copy in the ring.
// The ring is bounded by count and by bytes; one record is cut to fixed
// sizes before it is stored. GET /v1/logs reads it through httpapi.LogSource.

const (
	// DefaultLogRingRecords is the record bound of the ring (S4 §10).
	DefaultLogRingRecords = 5000
	// DefaultLogRingBytes bounds the stored text of the ring.
	DefaultLogRingBytes = 8 << 20
	// maxLogMessageBytes and maxLogValueBytes cut one record's text;
	// maxLogAttrs bounds its attributes.
	maxLogMessageBytes = 4 << 10
	maxLogValueBytes   = 1 << 10
	maxLogAttrs        = 32
	// logSubscriberBuffer is the queue of one stream; a slower stream
	// skips records and is told how many.
	logSubscriberBuffer = 256
	// logEntryOverhead approximates the fixed cost of one record.
	logEntryOverhead = 64
)

// LogRing keeps the newest redacted log records of the process.
type LogRing struct {
	mu          sync.Mutex
	maxRecords  int
	maxBytes    int
	entries     []httpapi.LogEntry
	sizes       []int
	bytes       int
	seq         int64
	subscribers map[*logSubscriber]struct{}
	closed      bool
	// epoch names this ring (one per process start): sequences restart
	// with a new ring, so a position is only meaningful within its epoch.
	epoch string
}

type logSubscriber struct {
	entries chan httpapi.LogEntry
	mu      sync.Mutex
	dropped int64
}

var _ httpapi.LogSource = (*LogRing)(nil)

// NewLogRing returns a ring bounded by maxRecords and maxBytes; values below
// one take the defaults.
func NewLogRing(maxRecords, maxBytes int) *LogRing {
	if maxRecords < 1 {
		maxRecords = DefaultLogRingRecords
	}
	if maxBytes < 1 {
		maxBytes = DefaultLogRingBytes
	}
	return &LogRing{maxRecords: maxRecords, maxBytes: maxBytes, subscribers: map[*logSubscriber]struct{}{}, epoch: newLogEpoch()}
}

// newLogEpoch is 16 random hex characters, or the start time in
// nanoseconds when the system has no randomness to give.
func newLogEpoch() string {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(raw[:])
}

// Epoch names this ring; it never changes.
func (r *LogRing) Epoch() string { return r.epoch }

// append stores a redacted entry, evicts the oldest past the bounds and
// offers it to every subscriber without blocking.
func (r *LogRing) append(entry httpapi.LogEntry) {
	size := entrySize(entry)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	r.seq++
	entry.Seq = r.seq
	r.entries = append(r.entries, entry)
	r.sizes = append(r.sizes, size)
	r.bytes += size
	for len(r.entries) > r.maxRecords || (r.bytes > r.maxBytes && len(r.entries) > 1) {
		r.bytes -= r.sizes[0]
		r.entries[0] = httpapi.LogEntry{}
		r.entries, r.sizes = r.entries[1:], r.sizes[1:]
	}
	for sub := range r.subscribers {
		select {
		case sub.entries <- entry:
		default:
			sub.mu.Lock()
			sub.dropped++
			sub.mu.Unlock()
		}
	}
}

// Logs returns the newest entries that match filter, oldest first. The
// window is copied under the lock and filtered outside it, so a slow query
// does not hold up the log writes. Entries are never changed after append, so
// sharing their attribute maps is safe.
func (r *LogRing) Logs(filter httpapi.LogFilter) []httpapi.LogEntry {
	r.mu.Lock()
	window := make([]httpapi.LogEntry, len(r.entries))
	copy(window, r.entries)
	r.mu.Unlock()
	out := []httpapi.LogEntry{}
	if filter.Oldest {
		for _, entry := range window {
			if filter.Limit > 0 && len(out) >= filter.Limit {
				break
			}
			if filter.Matches(entry) {
				out = append(out, entry)
			}
		}
		return out
	}
	for i := len(window) - 1; i >= 0; i-- {
		if filter.Limit > 0 && len(out) >= filter.Limit {
			break
		}
		if filter.Matches(window[i]) {
			out = append(out, window[i])
		}
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// Window returns the sequence of the oldest held entry and of the newest
// appended one; oldest is 0 while the ring is empty.
func (r *LogRing) Window() (oldest, latest int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.entries) > 0 {
		oldest = r.entries[0].Seq
	}
	return oldest, r.seq
}

// Subscribe follows new entries until cancel or Close.
func (r *LogRing) Subscribe() (<-chan httpapi.LogEntry, func() int64, func()) {
	sub := &logSubscriber{entries: make(chan httpapi.LogEntry, logSubscriberBuffer)}
	r.mu.Lock()
	if r.closed {
		close(sub.entries)
	} else {
		r.subscribers[sub] = struct{}{}
	}
	r.mu.Unlock()
	dropped := func() int64 {
		sub.mu.Lock()
		defer sub.mu.Unlock()
		return sub.dropped
	}
	var once sync.Once
	cancel := func() {
		once.Do(func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			if _, ok := r.subscribers[sub]; ok {
				delete(r.subscribers, sub)
				close(sub.entries)
			}
		})
	}
	return sub.entries, dropped, cancel
}

// Close ends every subscription; later records are not kept.
func (r *LogRing) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	r.closed = true
	for sub := range r.subscribers {
		delete(r.subscribers, sub)
		close(sub.entries)
	}
}

func entrySize(entry httpapi.LogEntry) int {
	size := logEntryOverhead + len(entry.Level) + len(entry.Message)
	for key, value := range entry.Attrs {
		size += len(key) + len(value)
	}
	return size
}

// logHandler redacts records, writes them to next and copies them into the
// ring. attrs and groups are the redacted WithAttrs and WithGroup state.
type logHandler struct {
	next   slog.Handler
	ring   *LogRing
	attrs  []slog.Attr
	groups []string
}

// NewLogHandler wraps next so every record is redacted before next sees it
// and a copy is kept in ring (nil keeps none).
func NewLogHandler(next slog.Handler, ring *LogRing) slog.Handler {
	return &logHandler{next: next, ring: ring}
}

func (h *logHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h *logHandler) Handle(ctx context.Context, record slog.Record) error {
	message, _ := redactLogText(record.Message)
	clean := slog.NewRecord(record.Time, record.Level, message, record.PC)
	secretGroup := secretKey(strings.Join(h.groups, "."))
	record.Attrs(func(attr slog.Attr) bool {
		if secretGroup {
			attr = dropValues(attr)
		}
		clean.AddAttrs(redactAttr(attr))
		return true
	})
	if h.ring != nil {
		h.ring.append(h.entry(clean))
	}
	return h.next.Handle(ctx, clean)
}

func (h *logHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	secretGroup := secretKey(strings.Join(h.groups, "."))
	clean := make([]slog.Attr, 0, len(attrs))
	for _, attr := range attrs {
		if secretGroup {
			attr = dropValues(attr)
		}
		clean = append(clean, redactAttr(attr))
	}
	prefixed := make([]slog.Attr, 0, len(clean))
	for _, attr := range clean {
		prefixed = append(prefixed, slog.Attr{Key: h.prefix() + attr.Key, Value: attr.Value})
	}
	return &logHandler{
		next: h.next.WithAttrs(clean), ring: h.ring,
		attrs: append(append([]slog.Attr{}, h.attrs...), prefixed...), groups: h.groups,
	}
}

func (h *logHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	return &logHandler{
		next: h.next.WithGroup(name), ring: h.ring, attrs: h.attrs,
		groups: append(append([]string{}, h.groups...), name),
	}
}

func (h *logHandler) prefix() string {
	if len(h.groups) == 0 {
		return ""
	}
	return strings.Join(h.groups, ".") + "."
}

// entry turns a redacted record into a ring entry with flattened attributes.
func (h *logHandler) entry(record slog.Record) httpapi.LogEntry {
	entry := httpapi.LogEntry{
		Time: record.Time.UTC(), Level: record.Level.String(),
		Message: cutText(record.Message, maxLogMessageBytes),
	}
	attrs := map[string]string{}
	add := func(key string, value slog.Value) {
		if len(attrs) < maxLogAttrs {
			attrs[key] = cutText(value.String(), maxLogValueBytes)
		}
	}
	for _, attr := range h.attrs {
		flattenAttr("", attr, add)
	}
	record.Attrs(func(attr slog.Attr) bool {
		flattenAttr(h.prefix(), attr, add)
		return true
	})
	if len(attrs) > 0 {
		entry.Attrs = attrs
	}
	return entry
}

func flattenAttr(prefix string, attr slog.Attr, add func(string, slog.Value)) {
	value := attr.Value.Resolve()
	if value.Kind() == slog.KindGroup {
		inner := prefix
		if attr.Key != "" {
			inner = prefix + attr.Key + "."
		}
		for _, child := range value.Group() {
			flattenAttr(inner, child, add)
		}
		return
	}
	add(prefix+attr.Key, value)
}

// redactAttr redacts one attribute: a key that names a secret drops the
// value; string-like values pass through redactLogText; groups are redacted
// member by member. An attribute redaction finds nothing in is returned as
// it came, so the wrapped handler prints it exactly as before (a struct or a
// slice keeps its own formatting). Numbers, booleans, times and durations
// stay.
func redactAttr(attr slog.Attr) slog.Attr {
	clean, _ := redactAttrChanged(attr)
	return clean
}

// redactAttrChanged is redactAttr that also reports whether it changed the
// attribute (slog.Value.Equal may panic on non-comparable values).
func redactAttrChanged(attr slog.Attr) (slog.Attr, bool) {
	value := attr.Value.Resolve()
	if secretKey(attr.Key) && !(countKey(attr.Key) && numericKind(value.Kind())) {
		if value.Kind() == slog.KindGroup {
			return dropValues(slog.Attr{Key: attr.Key, Value: value}), true
		}
		return slog.String(attr.Key, redact.Marker), true
	}
	switch value.Kind() {
	case slog.KindGroup:
		members := value.Group()
		clean := make([]any, 0, len(members))
		changed := false
		for _, member := range members {
			redacted, memberChanged := redactAttrChanged(member)
			changed = changed || memberChanged
			clean = append(clean, redacted)
		}
		if changed {
			return slog.Group(attr.Key, clean...), true
		}
	case slog.KindString:
		if text, n := redactLogText(value.String()); n > 0 {
			return slog.String(attr.Key, text), true
		}
	case slog.KindAny:
		if text, ok := redactAny(value.Any()); ok {
			return slog.String(attr.Key, text), true
		}
	}
	return attr, false
}

// dropValues replaces every value of attr (each member of a group) by the
// marker, keeping the keys: everything under a secret group is dropped.
func dropValues(attr slog.Attr) slog.Attr {
	value := attr.Value.Resolve()
	if value.Kind() != slog.KindGroup {
		return slog.String(attr.Key, redact.Marker)
	}
	members := make([]any, 0, len(value.Group()))
	for _, member := range value.Group() {
		members = append(members, dropValues(member))
	}
	return slog.Group(attr.Key, members...)
}

// maxInspectedValueBytes bounds the printed form of one structured value
// that redaction inspects; a larger value is replaced by a marker with its
// size and never printed.
const maxInspectedValueBytes = 64 << 10

// numericKind reports the kinds a count or a lifetime is logged with.
func numericKind(kind slog.Kind) bool {
	return kind == slog.KindInt64 || kind == slog.KindUint64 || kind == slog.KindFloat64 || kind == slog.KindDuration
}

// tooLargeValue is the replacement of a value past maxInspectedValueBytes.
func tooLargeValue(size int) string {
	return fmt.Sprintf("%s (value of %d bytes not logged)", redact.Marker, size)
}

// redactAny redacts a non-string value in every form a handler prints:
// a []byte as text; an error by its message (and its %+v form, which a
// TextHandler prints); anything else in its JSON form (what a JSONHandler
// prints: field and map keys that name a secret drop their value, strings get
// redactLogText) and its %+v form (what a TextHandler prints, unexported
// fields and pointed-to structs included). It returns the replacement text and
// whether the value was replaced; a clean value is left to the handler. A
// form larger than maxInspectedValueBytes is replaced whole.
func redactAny(value any) (string, bool) {
	if raw, ok := value.([]byte); ok {
		if len(raw) > maxInspectedValueBytes {
			return tooLargeValue(len(raw)), true
		}
		text, n := redactLogText(string(raw))
		return text, n > 0
	}
	if err, ok := value.(error); ok {
		return redactError(err)
	}
	// A TextHandler prints the MarshalText form, which may differ from the
	// JSON form (a type with its own MarshalJSON).
	if marshaler, ok := value.(encoding.TextMarshaler); ok {
		if raw, err := marshaler.MarshalText(); err == nil {
			if len(raw) > maxInspectedValueBytes {
				return tooLargeValue(len(raw)), true
			}
			if text, n := redactLogText(string(raw)); n > 0 {
				return text, true
			}
		}
	}
	encoded, jsonErr := json.Marshal(value)
	if jsonErr == nil {
		if len(encoded) > maxInspectedValueBytes {
			return tooLargeValue(len(encoded)), true
		}
		if text, changed := redactJSONText(encoded); changed {
			return text, true
		}
	}
	printed := fmt.Sprintf("%+v", value)
	if len(printed) > maxInspectedValueBytes {
		return tooLargeValue(len(printed)), true
	}
	text, n := redactLogText(printed)
	return text, n > 0
}

// redactError checks an error's message and its %+v form; when either holds
// a secret the replacement is the redacted message.
func redactError(err error) (string, bool) {
	message := err.Error()
	printed := fmt.Sprintf("%+v", err)
	if len(message) > maxInspectedValueBytes || len(printed) > maxInspectedValueBytes {
		return tooLargeValue(max(len(message), len(printed))), true
	}
	text, n := redactLogText(message)
	if _, found := redactLogText(printed); n > 0 || found > 0 {
		return text, true
	}
	return "", false
}

// redactJSONText redacts an encoded JSON value; numbers keep their text.
func redactJSONText(encoded []byte) (string, bool) {
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	var tree any
	if decoder.Decode(&tree) != nil {
		return "", false
	}
	clean, changed := redactJSON(tree)
	if !changed {
		return "", false
	}
	if out, err := json.Marshal(clean); err == nil {
		return string(out), true
	}
	return redact.Marker, true
}

// redactJSON redacts a decoded JSON tree in place.
func redactJSON(node any) (any, bool) {
	changed := false
	switch node := node.(type) {
	case map[string]any:
		for key, child := range node {
			if _, number := child.(json.Number); secretKey(key) && !(number && countKey(key)) {
				node[key] = redact.Marker
				changed = true
				continue
			}
			clean, childChanged := redactJSON(child)
			node[key] = clean
			changed = changed || childChanged
		}
	case []any:
		for i, child := range node {
			clean, childChanged := redactJSON(child)
			node[i] = clean
			changed = changed || childChanged
		}
	case string:
		if text, n := redactLogText(node); n > 0 {
			return text, true
		}
	}
	return node, changed
}

// cutText cuts text to at most limit bytes on a rune boundary.
func cutText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + "…"
}
