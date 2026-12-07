package domain

import (
	"strings"
	"testing"
	"time"
)

// TestSlugifyNeverExceedsTheLimit pins the slug length for every position a
// separator can take near the limit. A dash on byte MaxSlugBytes used to let
// the next letter through, which gave a 61-byte slug and a takeaway id that
// IsTakeawayID refused.
func TestSlugifyNeverExceedsTheLimit(t *testing.T) {
	for letters := 1; letters <= MaxSlugBytes+2; letters++ {
		// Arrange: a run of letters, one separator, then more letters.
		input := strings.Repeat("a", letters) + " " + strings.Repeat("b", MaxSlugBytes)

		// Act
		slug := Slugify(input)

		// Assert
		if len(slug) > MaxSlugBytes {
			t.Fatalf("Slugify with a separator after %d letters: %d bytes, limit %d: %q", letters, len(slug), MaxSlugBytes, slug)
		}
		if strings.HasPrefix(slug, "-") || strings.HasSuffix(slug, "-") {
			t.Fatalf("Slugify with a separator after %d letters keeps an outer dash: %q", letters, slug)
		}
	}
}

func TestNewTakeawayIDIsAlwaysATakeawayID(t *testing.T) {
	// Arrange: the separator lands on the last allowed slug byte.
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	title := strings.Repeat("a", MaxSlugBytes-1) + " next words"

	// Act
	id, err := NewTakeawayID(at, title)

	// Assert
	if err != nil {
		t.Fatalf("NewTakeawayID: %v", err)
	}
	if !IsTakeawayID(id) {
		t.Fatalf("NewTakeawayID made %q (%d bytes), which IsTakeawayID refuses", id, len(id))
	}
}
