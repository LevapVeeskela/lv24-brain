package sqliteindex

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/ports"
)

func fingerprintDocs(count int) ([]ports.Document, []string, []bool) {
	at := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	docs := make([]ports.Document, count)
	hashes := make([]string, count)
	stubs := make([]bool, count)
	for i := range docs {
		docs[i] = ports.Document{
			ID: fmt.Sprintf("p/note-%03d", i), ProjectID: "p", Kind: "note",
			Title: fmt.Sprintf("Note %d", i), Body: fmt.Sprintf("body %d kiwi", i), UpdatedAt: at,
		}
		hashes[i] = fmt.Sprintf("hash-%d", i)
	}
	return docs, hashes, stubs
}

func storedBody(t *testing.T, index *Index, id string) string {
	t.Helper()
	var body string
	if err := index.db.QueryRow(`SELECT body FROM documents WHERE id = ?`, id).Scan(&body); err != nil {
		t.Fatalf("read %s: %v", id, err)
	}
	return body
}

func TestUpsertChangedProjectionBatchWritesOnlyChangedDocuments(t *testing.T) {
	ctx := context.Background()
	index, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = index.Close() }()
	docs, hashes, stubs := fingerprintDocs(5)

	written, err := index.UpsertChangedProjectionBatch(ctx, docs, hashes, stubs)
	if err != nil || written != 5 {
		t.Fatalf("first batch wrote %d, %v; want 5", written, err)
	}
	written, err = index.UpsertChangedProjectionBatch(ctx, docs, hashes, stubs)
	if err != nil || written != 0 {
		t.Fatalf("unchanged batch wrote %d, %v; want 0", written, err)
	}

	cases := []struct {
		name   string
		change func()
	}{
		{"body", func() { docs[1].Body = "changed body" }},
		{"projection hash", func() { hashes[2] = "other-hash" }},
		{"stub flag", func() { stubs[3] = true }},
		{"relation", func() {
			docs[4].Relations = []ports.RelationLink{{Target: "note-000", Relation: "relates_to", Status: "accepted", Confidence: 0.5}}
		}},
		{"validity", func() { docs[0].ValidTo = time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC) }},
		{"status", func() { docs[0].Status = "closed" }},
		{"session machine", func() { docs[1].Machine = "demo-host" }},
		{"session start", func() { docs[2].StartedAt = time.Date(2026, 12, 6, 8, 0, 0, 0, time.UTC) }},
		{"session end", func() { docs[3].EndedAt = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.change()
			written, err := index.UpsertChangedProjectionBatch(ctx, docs, hashes, stubs)
			if err != nil || written != 1 {
				t.Fatalf("batch after a %s change wrote %d, %v; want 1", tc.name, written, err)
			}
			again, err := index.UpsertChangedProjectionBatch(ctx, docs, hashes, stubs)
			if err != nil || again != 0 {
				t.Fatalf("repeated batch wrote %d, %v; want 0", again, err)
			}
		})
	}
	if got := storedBody(t, index, docs[1].ID); got != "changed body" {
		t.Fatalf("stored body = %q, want the changed body", got)
	}
}

// A write that does not record a fingerprint (another binary, or the guard
// trigger) must make the next batch rewrite that document, never skip it.
func TestFingerprintIsInvalidatedByAnyDocumentWrite(t *testing.T) {
	ctx := context.Background()
	index, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = index.Close() }()
	docs, hashes, stubs := fingerprintDocs(3)
	if _, err := index.UpsertChangedProjectionBatch(ctx, docs, hashes, stubs); err != nil {
		t.Fatal(err)
	}

	// An older engine writes the row with its own upsert and no fingerprint.
	if _, err := index.db.ExecContext(ctx, `UPDATE documents SET body = 'written by an older binary' WHERE id = ?`, docs[0].ID); err != nil {
		t.Fatal(err)
	}
	// A delete outside this batch path removes the row.
	if _, err := index.db.ExecContext(ctx, `DELETE FROM documents WHERE id = ?`, docs[1].ID); err != nil {
		t.Fatal(err)
	}

	written, err := index.UpsertChangedProjectionBatch(ctx, docs, hashes, stubs)
	if err != nil || written != 2 {
		t.Fatalf("batch after foreign writes wrote %d, %v; want 2", written, err)
	}
	if got := storedBody(t, index, docs[0].ID); got != docs[0].Body {
		t.Fatalf("stored body = %q, want the source body restored", got)
	}
}

// Fingerprints that existed while their guard triggers were missing cannot be
// trusted; reopening the index empties them.
func TestOpenResetsFingerprintsWithoutGuardTriggers(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "index.db")
	index, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	docs, hashes, stubs := fingerprintDocs(2)
	if _, err := index.UpsertChangedProjectionBatch(ctx, docs, hashes, stubs); err != nil {
		t.Fatal(err)
	}
	if _, err := index.db.ExecContext(ctx, `DROP TRIGGER documents_fingerprint_update`); err != nil {
		t.Fatal(err)
	}
	// Unguarded write: the fingerprint survives and now lies.
	if _, err := index.db.ExecContext(ctx, `UPDATE documents SET body = 'unguarded' WHERE id = ?`, docs[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := index.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	written, err := reopened.UpsertChangedProjectionBatch(ctx, docs, hashes, stubs)
	if err != nil || written != 2 {
		t.Fatalf("batch after reopening wrote %d, %v; want every document", written, err)
	}
	if got := storedBody(t, reopened, docs[0].ID); got != docs[0].Body {
		t.Fatalf("stored body = %q, want the source body restored", got)
	}
}

// The plain write paths record the fingerprint of what they stored, so a
// document written once is not rewritten by the next reindex.
func TestSingleWritesRecordFingerprints(t *testing.T) {
	ctx := context.Background()
	index, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = index.Close() }()
	docs, hashes, stubs := fingerprintDocs(2)
	if err := index.UpsertProjection(ctx, docs[0], hashes[0], stubs[0]); err != nil {
		t.Fatal(err)
	}
	if err := index.UpsertProjectionBatch(ctx, docs[1:], hashes[1:], stubs[1:]); err != nil {
		t.Fatal(err)
	}
	written, err := index.UpsertChangedProjectionBatch(ctx, docs, hashes, stubs)
	if err != nil || written != 0 {
		t.Fatalf("batch after single writes wrote %d, %v; want 0", written, err)
	}
}

func TestFingerprintEncodingKeepsTypesApart(t *testing.T) {
	values := []any{nil, "", "0", 0, int64(0), 0.0, "s1:a"}
	seen := map[string]any{}
	for _, value := range values {
		encoded := encodeFingerprintValue(value)
		if previous, ok := seen[encoded]; ok && fmt.Sprintf("%T", previous) != fmt.Sprintf("%T", value) {
			// int and int64 share the integer encoding on purpose: SQLite
			// stores both as INTEGER.
			if !(isInteger(previous) && isInteger(value)) {
				t.Fatalf("%#v and %#v encode to the same %q", previous, value, encoded)
			}
		}
		seen[encoded] = value
	}
}

func isInteger(value any) bool {
	switch value.(type) {
	case int, int64:
		return true
	default:
		return false
	}
}
