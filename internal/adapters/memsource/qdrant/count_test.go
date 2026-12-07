package qdrant_test

import (
	"context"
	"slices"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/qdrant/qdrantfake"
)

func TestCountMemoriesAsksTheExactCountEndpoint(t *testing.T) {
	// Arrange
	server := qdrantfake.New(t)
	server.SetCollection("notes", map[string]any{"size": 2, "distance": "Dot"})
	server.Upsert("notes",
		qdrantfake.Point{ID: uint64(1), Payload: map[string]any{"text": "A memory with text."}},
		qdrantfake.Point{ID: uint64(2), Payload: map[string]any{"other": "no text"}},
	)
	conn := plainConnection(server.URL, nil)
	src := mustSource(t, conn, server)

	// Act
	count, err := src.CountMemories(context.Background())

	// Assert
	if err != nil || count.Live != 2 || count.Deleted != 0 || count.SkipsCounted {
		t.Fatalf("CountMemories = %+v, %v; want 2 live points, skips unknown", count, err)
	}
	if !slices.Contains(server.Requests(), "POST /collections/notes/points/count") {
		t.Fatalf("count endpoint not called: %v", server.Requests())
	}
}

func TestCountMemoriesOfAMissingCollectionFails(t *testing.T) {
	// Arrange
	server := qdrantfake.New(t)
	conn := plainConnection(server.URL, nil)
	src := mustSource(t, conn, server)

	// Act
	_, err := src.CountMemories(context.Background())

	// Assert
	if err == nil {
		t.Fatal("count of a missing collection succeeded")
	}
}
