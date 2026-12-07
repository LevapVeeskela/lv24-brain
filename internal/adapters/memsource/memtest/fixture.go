package memtest

import (
	"math"
	"strings"
	"time"
)

// VectorDim is the dimension of every fixture vector.
const VectorDim = 4

// Memory is a neutral description of one foreign memory. A per-source test
// writes it into a store of its type; the kit derives the expected item from
// it.
type Memory struct {
	// ID is the foreign id as the store keeps it.
	ID string
	// Text is the memory text; the item body must equal it byte for byte.
	Text string
	// Title is an optional metadata title; it wins over the first text line.
	Title     string
	Author    string
	Labels    []string
	CreatedAt time.Time
	UpdatedAt time.Time
	// URL is an optional http(s) link.
	URL string
	// Vector is the stored embedding (dimension VectorDim in the fixtures).
	Vector []float32
	// Deleted marks a tombstone: only ID matters.
	Deleted bool
}

// Fixture ids of the base set, for tests that address one memory.
const (
	IDPlain     = "plain-en"
	IDRussian   = "ru-1"
	IDMixed     = "mixed-scripts"
	IDMultiLine = "multi-line"
	IDMetaTitle = "meta-title"
	IDLabeled   = "labeled"
	IDShort     = "short"
	IDSecret    = "secret"
	IDNumeric   = "42"
	IDPunct     = "ns:topic/item 7"
	IDURL       = "with-url"
	IDNoTimes   = "no-times"
	IDLongTitle = "long-title"
	// IDAdded is the memory Updated adds.
	IDAdded = "added"
)

// FakeToken is a synthetic credential shaped like a GitHub token (the same
// shape the redaction tests use). Sources pass it through unchanged; the
// host redacts it on ingest.
var FakeToken = "ghp_" + "0123456789abcdefghijklmnopqrstuvwxyzAB"

var (
	created = time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	updated = time.Date(2026, 11, 2, 10, 30, 0, 0, time.UTC)
	later   = time.Date(2026, 12, 1, 8, 15, 0, 0, time.UTC)
)

// Fixture returns the standard deterministic base set: 13 live memories,
// each with a distinct unit vector of dimension VectorDim. Every id is one
// the reference source accepts. A fresh slice is returned on each call.
func Fixture() []Memory {
	long := strings.Repeat("A very long opening line about the release train ", 4) + "end"
	memories := []Memory{
		{ID: IDPlain, Text: "We keep the journal in JSONL because appends never rewrite history."},
		{ID: IDRussian, Text: "Синхронизация повторяет неудачную отправку три раза с растущей паузой."},
		{ID: IDMixed, Text: "Release 0.32: импорт памяти готов, 次の段階 is the vector sidecar."},
		{ID: IDMultiLine, Text: "First line becomes the title\nSecond line carries the details.\nThird line closes the memory."},
		{ID: IDMetaTitle, Title: "Metadata title wins", Text: "The body has no heading of its own and is long enough to be kept."},
		{ID: IDLabeled, Author: "Test Author", Labels: []string{"storage", "sync"}, Text: "Labels and an author are mapped from the foreign metadata."},
		{ID: IDShort, Text: "Short note."},
		{ID: IDSecret, Text: "The old deploy token was " + FakeToken + " and must be rotated."},
		{ID: IDNumeric, Text: "An id that looks like a number stays a string id."},
		{ID: IDPunct, Text: "An id with a colon, a slash and a space is kept as written."},
		{ID: IDURL, URL: "https://example.com/memory/with-url", Text: "A memory that links back to its origin page."},
		{ID: IDNoTimes, Text: "A memory without any provider timestamps at all."},
		{ID: IDLongTitle, Text: long + "\nThe title is capped on a rune boundary."},
	}
	for index := range memories {
		memories[index].Vector = unitVector(index)
		if memories[index].ID != IDNoTimes {
			memories[index].CreatedAt = created.Add(time.Duration(index) * time.Hour)
			memories[index].UpdatedAt = updated.Add(time.Duration(index) * time.Hour)
		}
	}
	return memories
}

// Updated returns the second generation written by Handle.Apply over
// Fixture: IDPlain and IDRussian change text, UpdatedAt and vector, IDAdded
// is new and IDShort is deleted.
func Updated() []Memory {
	base := byID(Fixture())
	plain, russian := base[IDPlain], base[IDRussian]
	plain.Text = "We keep the journal in JSONL; compaction now runs weekly."
	plain.UpdatedAt = later
	plain.Vector = unitVector(20)
	russian.Text = "Синхронизация повторяет отправку пять раз, пауза растёт."
	russian.UpdatedAt = later.Add(time.Minute)
	russian.Vector = unitVector(21)
	added := Memory{
		ID: IDAdded, Text: "A memory that appeared after the first import.",
		CreatedAt: later, UpdatedAt: later, Vector: unitVector(22),
	}
	return []Memory{plain, russian, added, {ID: IDShort, Deleted: true}}
}

// HostileIDs returns memories whose ids the reference source refuses: empty,
// blank, with control characters, and longer than the 1024-byte external id
// limit. A source must skip them without failing the read. A fresh slice is
// returned on each call.
func HostileIDs() []Memory {
	ids := []string{"", "   ", "tab\tid", "line\nbreak", strings.Repeat("x", 1100)}
	memories := make([]Memory, 0, len(ids))
	for index, id := range ids {
		memories = append(memories, Memory{
			ID: id, Text: "A memory under a hostile id.", Vector: unitVector(40 + index),
			CreatedAt: created, UpdatedAt: updated,
		})
	}
	return memories
}

// unitVector is a deterministic unit vector of dimension VectorDim, distinct
// for each seed in the ranges the fixtures use.
func unitVector(seed int) []float32 {
	a := 0.1 + 0.5*float64(seed)
	b := 0.2 + 0.3*float64(seed)
	scale := 1 / math.Sqrt2
	return []float32{
		float32(math.Cos(a) * scale), float32(math.Sin(a) * scale),
		float32(math.Cos(b) * scale), float32(math.Sin(b) * scale),
	}
}

func byID(memories []Memory) map[string]Memory {
	out := make(map[string]Memory, len(memories))
	for _, memory := range memories {
		out[memory.ID] = memory
	}
	return out
}
