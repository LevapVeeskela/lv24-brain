package main

import (
	"context"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/mcpserver"
)

// TestMCPMemoHarnessIsStored asserts the optional harness of a brain_memo add
// reaches the stored memo through the real app and fsstore.
func TestMCPMemoHarnessIsStored(t *testing.T) {
	ctx := context.Background()
	backend, _ := newProvenanceBackend(t, false)
	memo, err := backend.AddMemo(ctx, mcpserver.MemoAddInput{ProjectID: "demo", Title: "jot", Harness: "opencode"})
	if err != nil {
		t.Fatalf("AddMemo: %v", err)
	}
	stored, err := backend.GetMemo(ctx, memo.ID)
	if err != nil {
		t.Fatalf("GetMemo: %v", err)
	}
	if stored.Harness != "opencode" || stored.Author != domain.MemoAuthorAgent {
		t.Fatalf("stored memo = %+v, want agent memo with harness opencode", stored)
	}
}
