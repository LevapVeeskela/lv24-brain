package domain

import (
	"slices"
	"testing"
)

func TestLegacyExternalIDs(t *testing.T) {
	cases := map[string][]string{
		"engram:observations:abc-123":    {"engram:abc-123"},
		"engram:observations:local-7":    {"engram:local-7"},
		"engram:observations: padded ":   {"engram:padded"},
		"engram:observations:":           nil,
		"engram:other:abc":               nil,
		"memory-jsonl:notes-1a2b3c4d:42": nil,
		"":                               nil,
	}
	for id, want := range cases {
		if got := LegacyExternalIDs(id); !slices.Equal(got, want) {
			t.Errorf("LegacyExternalIDs(%q) = %v, want %v", id, got, want)
		}
	}
}
