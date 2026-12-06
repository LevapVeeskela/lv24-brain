package fsstore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

func TestSessionPointerRoundTripAndPrune(t *testing.T) {
	ctx := context.Background()
	log := NewSessionLog(t.TempDir())
	if _, err := log.ReadSessionPointer(ctx, "claude", "n1"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing pointer err = %v", err)
	}
	if err := log.WriteSessionPointer(ctx, "claude", "n1", ports.SessionPointer{SessionID: "bad", ProjectID: "demo"}); err == nil {
		t.Fatal("invalid session id accepted")
	}
	want := ports.SessionPointer{SessionID: "ses-2026-12-06-claude-0123456789abcdef", ProjectID: "demo"}
	for range 2 { // a rewrite replaces the pointer
		if err := log.WriteSessionPointer(ctx, "claude", "n1 with spaces/and\\slashes", want); err != nil {
			t.Fatal(err)
		}
	}
	got, err := log.ReadSessionPointer(ctx, "claude", "n1 with spaces/and\\slashes")
	if err != nil || got != want {
		t.Fatalf("pointer = %+v, %v", got, err)
	}
	if _, err := log.ReadSessionPointer(ctx, "codex", "n1 with spaces/and\\slashes"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("pointer leaked across harnesses: %v", err)
	}
	pointers, _ := filepath.Glob(filepath.Join(log.Dir(), "ptr-*.json"))
	if len(pointers) != 1 {
		t.Fatalf("pointer files = %v", pointers)
	}
	if err := os.WriteFile(pointers[0], []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := log.ReadSessionPointer(ctx, "claude", "n1 with spaces/and\\slashes"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("corrupt pointer err = %v", err)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(pointers[0], old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := log.PruneSessionLogs(ctx, time.Now().Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(filepath.Join(log.Dir(), "ptr-*.json")); len(left) != 0 {
		t.Errorf("stale pointer survived prune: %v", left)
	}
}
