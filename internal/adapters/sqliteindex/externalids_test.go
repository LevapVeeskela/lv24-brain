package sqliteindex

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

type externalIDRow struct {
	key, system, id, firstSeen string
}

func readExternalIDRows(t *testing.T, index *Index) []externalIDRow {
	t.Helper()
	rows, err := index.db.QueryContext(context.Background(),
		`SELECT record_key, system, external_id, first_seen FROM external_ids ORDER BY record_key, system, external_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []externalIDRow
	for rows.Next() {
		var row externalIDRow
		if err := rows.Scan(&row.key, &row.system, &row.id, &row.firstSeen); err != nil {
			t.Fatal(err)
		}
		out = append(out, row)
	}
	return out
}

func originDoc(project, id string, origins ...domain.ExternalOrigin) ports.Document {
	return ports.Document{
		ID: project + "/" + id, ProjectID: project, Kind: "decision", Title: id, Body: "body",
		UpdatedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), ExternalIDs: origins,
	}
}

func TestExternalIDsProjectionLifecycle(t *testing.T) {
	index, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = index.Close() }()
	ctx := context.Background()
	seen := time.Date(2026, 11, 2, 3, 4, 5, 0, time.UTC)

	// Write: both origins are projected.
	doc := originDoc("alpha", "decision-1",
		domain.ExternalOrigin{System: "engram", ID: "engram:a", FirstSeen: seen},
		domain.ExternalOrigin{System: "chroma", ID: "c-1"})
	if err := index.Upsert(ctx, doc); err != nil {
		t.Fatal(err)
	}
	want := []externalIDRow{
		{"alpha/decision-1", "chroma", "c-1", ""},
		{"alpha/decision-1", "engram", "engram:a", "2026-11-02T03:04:05Z"},
	}
	if got := readExternalIDRows(t, index); !reflect.DeepEqual(got, want) {
		t.Fatalf("after write = %+v, want %+v", got, want)
	}

	// Update: the old rows are replaced, not merged.
	doc.ExternalIDs = []domain.ExternalOrigin{{System: "qdrant", ID: "q-1"}}
	if err := index.UpsertBatch(ctx, []ports.Document{doc}); err != nil {
		t.Fatal(err)
	}
	want = []externalIDRow{{"alpha/decision-1", "qdrant", "q-1", ""}}
	if got := readExternalIDRows(t, index); !reflect.DeepEqual(got, want) {
		t.Fatalf("after update = %+v, want %+v", got, want)
	}

	// Delete: the rows go with the document.
	if err := index.Delete(ctx, doc.ID); err != nil {
		t.Fatal(err)
	}
	if got := readExternalIDRows(t, index); len(got) != 0 {
		t.Fatalf("after delete = %+v, want none", got)
	}
}

func TestExternalIDsChangeDefeatsFingerprintSkip(t *testing.T) {
	index, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = index.Close() }()
	ctx := context.Background()
	doc := originDoc("alpha", "decision-1", domain.ExternalOrigin{System: "chroma", ID: "c-1"})
	hashes, stubs := []string{"sha256:x"}, []bool{false}
	if _, err := index.UpsertChangedProjectionBatch(ctx, []ports.Document{doc}, hashes, stubs); err != nil {
		t.Fatal(err)
	}

	doc.ExternalIDs = append(doc.ExternalIDs, domain.ExternalOrigin{System: "qdrant", ID: "q-1"})
	written, err := index.UpsertChangedProjectionBatch(ctx, []ports.Document{doc}, hashes, stubs)

	if err != nil || written != 1 {
		t.Fatalf("written = %d, %v; an origin change must rewrite the document", written, err)
	}
	if got := readExternalIDRows(t, index); len(got) != 2 {
		t.Fatalf("rows = %+v, want 2", got)
	}
}

func TestFindByExternalID(t *testing.T) {
	index, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = index.Close() }()
	ctx := context.Background()
	seen := time.Date(2026, 11, 2, 3, 4, 5, 0, time.UTC)
	for _, doc := range []ports.Document{
		originDoc("beta", "note-1", domain.ExternalOrigin{System: "engram", ID: "shared", FirstSeen: seen}),
		originDoc("alpha", "decision-2", domain.ExternalOrigin{System: "chroma", ID: "shared"}),
		originDoc("alpha", "decision-1", domain.ExternalOrigin{System: "engram", ID: "shared"}),
		originDoc("alpha", "decision-3", domain.ExternalOrigin{System: "engram", ID: "other"}),
	} {
		if err := index.Upsert(ctx, doc); err != nil {
			t.Fatal(err)
		}
	}

	matches, err := index.FindByExternalID(ctx, "engram", "shared")

	if err != nil {
		t.Fatal(err)
	}
	want := []ports.ExternalIDMatch{
		{Key: "alpha/decision-1", ProjectID: "alpha", Kind: "decision", RecordID: "decision-1", System: "engram", ExternalID: "shared"},
		{Key: "beta/note-1", ProjectID: "beta", Kind: "decision", RecordID: "note-1", System: "engram", ExternalID: "shared", FirstSeen: seen},
	}
	if !reflect.DeepEqual(matches, want) {
		t.Fatalf("matches = %+v, want %+v", matches, want)
	}
	all, err := index.FindByExternalID(ctx, "", "shared")
	// Ordered by project, key, system.
	if err != nil || len(all) != 3 || all[0].Key != "alpha/decision-1" || all[1].Key != "alpha/decision-2" ||
		all[1].System != "chroma" || all[2].Key != "beta/note-1" {
		t.Fatalf("any-system matches = %+v, %v", all, err)
	}
	none, err := index.FindByExternalID(ctx, "qdrant", "shared")
	if err != nil || len(none) != 0 || none == nil {
		t.Fatalf("no match = %#v, %v; want an empty slice", none, err)
	}
	for _, bad := range [][2]string{{"Engram", "x"}, {"engram", ""}} {
		if _, err := index.FindByExternalID(ctx, bad[0], bad[1]); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("FindByExternalID(%q, %q) error = %v, want validation", bad[0], bad[1], err)
		}
	}
}

func TestUpsertRejectsInvalidExternalID(t *testing.T) {
	index, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = index.Close() }()
	doc := originDoc("alpha", "decision-1", domain.ExternalOrigin{System: "Bad System", ID: "x"})

	for name, write := range map[string]func() error{
		"upsert": func() error { return index.Upsert(context.Background(), doc) },
		"batch":  func() error { return index.UpsertBatch(context.Background(), []ports.Document{doc}) },
	} {
		if err := write(); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("%s error = %v, want validation", name, err)
		}
	}
}

func TestSchemaVersion13IndexIsRebuiltWithExternalIDs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "brain.db")
	index, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := index.db.ExecContext(ctx, `DROP TABLE external_ids`); err != nil {
		t.Fatal(err)
	}
	if _, err := index.db.ExecContext(ctx, "PRAGMA user_version = 13"); err != nil {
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

	if !reopened.NeedsReindex() {
		t.Fatal("a version 13 index must be rebuilt")
	}
	if schemaVersion != 14 {
		t.Fatalf("schemaVersion = %d, want 14", schemaVersion)
	}
	if err := reopened.Upsert(ctx, originDoc("alpha", "decision-1", domain.ExternalOrigin{System: "chroma", ID: "c-1"})); err != nil {
		t.Fatalf("write after rebuild: %v", err)
	}
	if got := readExternalIDRows(t, reopened); len(got) != 1 {
		t.Fatalf("rows after rebuild = %+v", got)
	}
}

func TestFindByExternalIDUsesTheLookupIndex(t *testing.T) {
	index, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = index.Close() }()
	ctx := context.Background()
	for _, query := range []struct {
		sql  string
		args []any
	}{
		{`SELECT record_key FROM external_ids WHERE external_id = ? AND system = ?`, []any{"x", "engram"}},
		{`SELECT record_key FROM external_ids WHERE external_id = ?`, []any{"x"}},
	} {
		rows, err := index.db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+query.sql, query.args...)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, notUsed int
			var detail string
			if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		_ = rows.Close()
		joined := strings.Join(plan, "; ")
		if !strings.Contains(joined, "external_ids_lookup_idx") {
			t.Fatalf("plan for %q = %s, want the lookup index", query.sql, joined)
		}
	}
}

// More matches than the lookup bound in a project sorted first cannot hide a
// match in a later project from the project-scoped lookup.
func TestFindByExternalIDInProjectIsNotCutOffByOtherProjects(t *testing.T) {
	// Arrange
	index, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = index.Close() }()
	ctx := context.Background()
	for n := range ports.MaxExternalIDMatches + 1 {
		doc := originDoc("aaa", fmt.Sprintf("note-%03d", n), domain.ExternalOrigin{System: "engram", ID: "shared"})
		if err := index.Upsert(ctx, doc); err != nil {
			t.Fatal(err)
		}
	}
	if err := index.Upsert(ctx, originDoc("zzz", "note-own", domain.ExternalOrigin{System: "engram", ID: "shared"})); err != nil {
		t.Fatal(err)
	}

	// Act
	all, allErr := index.FindByExternalID(ctx, "", "shared")
	own, ownErr := index.FindByExternalIDInProject(ctx, "zzz", "", "shared")
	_, blankErr := index.FindByExternalIDInProject(ctx, " ", "", "shared")

	// Assert
	if allErr != nil || len(all) != ports.MaxExternalIDMatches || all[len(all)-1].ProjectID != "aaa" {
		t.Fatalf("unscoped = %d matches, %v", len(all), allErr)
	}
	if ownErr != nil || len(own) != 1 || own[0].RecordID != "note-own" {
		t.Fatalf("scoped = %+v, %v", own, ownErr)
	}
	if !errors.Is(blankErr, domain.ErrValidation) {
		t.Fatalf("blank project err = %v", blankErr)
	}
}
