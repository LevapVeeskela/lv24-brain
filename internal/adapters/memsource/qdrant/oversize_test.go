package qdrant_test

import (
	"context"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/memtest"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/qdrant"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/qdrant/qdrantfake"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// testCap is the small response cap the tests inject instead of 32 MiB.
const testCap = 2048

func smallCapSource(t *testing.T, server *qdrantfake.Server, settings map[string]string) (*qdrant.Source, domain.Connection) {
	t.Helper()
	merged := map[string]string{"collection": "memories", "model": "test-embed"}
	for key, value := range settings {
		merged[key] = value
	}
	conn := domain.Connection{ID: "mem", Provider: qdrant.Name, BaseURL: server.URL, Settings: merged}
	src, err := qdrant.NewSource(conn, nil, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	qdrant.SetMaxBodyBytes(src, testCap)
	return src, conn
}

func oversizedServer(t *testing.T) *qdrantfake.Server {
	t.Helper()
	server := qdrantfake.New(t)
	server.SetCollection("memories", map[string]any{"size": 4, "distance": "Cosine"})
	for id := uint64(1); id <= 6; id++ {
		text := "Point number " + strings.Repeat("x", int(id)) + "."
		if id == 3 {
			text = strings.Repeat("big ", testCap)
		}
		server.Upsert("memories", qdrantfake.Point{ID: id, Payload: map[string]any{"text": text}, Vector: []float32{1, 0, 0, 0}})
	}
	return server
}

// TestOversizedPageIsHalvedAndPointSteppedOver: a page over the cap is asked
// again with fewer points; the one point that is over the cap alone is
// stepped over and counted as too long, and the read finishes.
func TestOversizedPageIsHalvedAndPointSteppedOver(t *testing.T) {
	server := oversizedServer(t)
	src, conn := smallCapSource(t, server, nil)

	items, checkpoints := memtest.Drain(t, src, conn, nil, 10)

	if len(items) != 5 {
		t.Fatalf("read %d items, want 5", len(items))
	}
	for _, item := range items {
		if item.Ref.ExternalID == "qdrant:memories:3" {
			t.Fatal("the oversized point was imported")
		}
	}
	if stats := src.Stats(); stats.TooLong != 1 || stats.Items != 5 {
		t.Fatalf("stats = %+v", stats)
	}
	again, _ := memtest.Drain(t, src, conn, checkpoints, 10)
	if len(again) != 5 {
		t.Fatalf("next pass read %d items, want 5 (the read must not stay blocked)", len(again))
	}
}

// TestOversizedRetrieveIsHalved: an id whose single retrieve answer is over
// the cap gets no vector; the others do.
func TestOversizedRetrieveIsHalved(t *testing.T) {
	server := oversizedServer(t)
	src, _ := smallCapSource(t, server, nil)

	vectors, err := src.Vectors(context.Background(), []string{"qdrant:memories:1", "qdrant:memories:2", "qdrant:memories:3", "qdrant:memories:4"})

	if err != nil || len(vectors) != 3 {
		t.Fatalf("Vectors = %d, %v", len(vectors), err)
	}
	for _, vector := range vectors {
		if vector.ExternalID == "qdrant:memories:3" {
			t.Fatal("the oversized point got a vector")
		}
	}
}

// TestIDKeyNumericAndStringValuesAreFound: with idkey, a numeric payload id
// is matched with an integer list and a string id with a string list (the
// fake matches typed values, like Qdrant).
func TestIDKeyNumericAndStringValuesAreFound(t *testing.T) {
	server := qdrantfake.New(t)
	server.SetCollection("memories", map[string]any{"size": 4, "distance": "Cosine"})
	server.Upsert("memories",
		qdrantfake.Point{ID: uint64(1), Payload: map[string]any{"text": "Numeric id.", "mid": 42}, Vector: []float32{1, 0, 0, 0}},
		qdrantfake.Point{ID: uint64(2), Payload: map[string]any{"text": "String id.", "mid": "abc"}, Vector: []float32{0, 1, 0, 0}},
		qdrantfake.Point{ID: uint64(3), Payload: map[string]any{"text": "String digits.", "mid": "7"}, Vector: []float32{0, 0, 1, 0}},
	)
	src, conn := smallCapSource(t, server, map[string]string{"idkey": "mid"})

	items, _ := memtest.Drain(t, src, conn, nil, 10)
	vectors, err := src.Vectors(context.Background(), []string{"qdrant:memories:42", "qdrant:memories:abc", "qdrant:memories:7"})

	if len(items) != 3 {
		t.Fatalf("items = %d", len(items))
	}
	if err != nil || len(vectors) != 3 {
		t.Fatalf("Vectors = %+v, %v", vectors, err)
	}
}

// TestIDKeyDuplicatesInAPageAreCounted: idkey must be unique; within a page
// only the first point of an id is emitted.
func TestIDKeyDuplicatesInAPageAreCounted(t *testing.T) {
	server := qdrantfake.New(t)
	server.SetCollection("memories", map[string]any{"size": 4, "distance": "Cosine"})
	server.Upsert("memories",
		qdrantfake.Point{ID: uint64(1), Payload: map[string]any{"text": "First.", "mid": "same"}},
		qdrantfake.Point{ID: uint64(2), Payload: map[string]any{"text": "Second.", "mid": "same"}},
		qdrantfake.Point{ID: uint64(3), Payload: map[string]any{"text": "Other.", "mid": "other"}},
	)
	src, conn := smallCapSource(t, server, map[string]string{"idkey": "mid"})

	items, _ := memtest.Drain(t, src, conn, nil, 10)

	if len(items) != 2 || items[0].Body != "First." || src.Stats().DuplicateID != 1 {
		t.Fatalf("items = %d, stats = %+v", len(items), src.Stats())
	}
}

// TestPaddedIDsAreBadIDs: an id with surrounding space is refused, not
// trimmed into another id.
func TestPaddedIDsAreBadIDs(t *testing.T) {
	server := qdrantfake.New(t)
	server.SetCollection("memories", map[string]any{"size": 4, "distance": "Cosine"})
	server.Upsert("memories",
		qdrantfake.Point{ID: uint64(1), Payload: map[string]any{"text": "Padded.", "mid": " a"}},
		qdrantfake.Point{ID: uint64(2), Payload: map[string]any{"text": "Plain.", "mid": "a"}},
	)
	src, conn := smallCapSource(t, server, map[string]string{"idkey": "mid"})

	items, _ := memtest.Drain(t, src, conn, nil, 10)

	if len(items) != 1 || items[0].Body != "Plain." || src.Stats().BadID != 1 {
		t.Fatalf("items = %d, stats = %+v", len(items), src.Stats())
	}
}
