package sqliteindex

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// globalTakeawayProject stands in for the synthetic index project the app
// files global takeaways under; the adapter treats it as any project id.
const globalTakeawayProject = "takeaway:global"

var takeawayIndexTime = time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)

type takeawayFixture struct {
	id, project, polarity, status, scope string
	seen, up, down                       int
	age                                  time.Duration
}

func takeawayIndexDocument(f takeawayFixture) ports.Document {
	updated := takeawayIndexTime.Add(-f.age)
	return ports.Document{
		ID: f.project + "/" + f.id, ProjectID: f.project, Kind: ports.RecordTakeaway,
		Title: "Running the kiwi integration packages", Body: "Run them serially\nshared database",
		UpdatedAt: updated, ContentUpdatedAt: updated, ValidFrom: updated,
		Status: f.status, Scope: f.scope, Subtype: "tooling", Occurrences: f.seen,
		Polarity: f.polarity, HelpfulUp: f.up, HelpfulDown: f.down,
	}
}

func takeawayFixtures() []takeawayFixture {
	return []takeawayFixture{
		{id: "tk-a", project: "lv24", polarity: "negative", status: "accepted", scope: "project", seen: 1},
		{id: "tk-b", project: "lv24", polarity: "positive", status: "accepted", scope: "project", seen: 5},
		{id: "tk-c", project: "lv24", polarity: "positive", status: "proposed", scope: "harness", seen: 2},
		{id: "tk-g", project: globalTakeawayProject, polarity: "negative", status: "accepted", scope: "global", seen: 3},
		{id: "tk-o", project: "other", polarity: "negative", status: "accepted", scope: "project", seen: 1},
	}
}

func TestSearchFiltersTakeawayColumns(t *testing.T) {
	// Arrange
	index := newTestIndex(t)
	for _, fixture := range takeawayFixtures() {
		mustUpsert(t, index, takeawayIndexDocument(fixture))
	}
	mustUpsert(t, index, testDocument("lv24/note-kiwi", "lv24", "kiwi integration note"))
	kind := []string{ports.RecordTakeaway}
	cases := []struct {
		name  string
		query ports.Query
		want  []string
	}{
		{"kind", ports.Query{Kinds: kind}, []string{"tk-a", "tk-b", "tk-c", "tk-g", "tk-o"}},
		{"project", ports.Query{Kinds: kind, ProjectID: "lv24"}, []string{"tk-a", "tk-b", "tk-c"}},
		{"project and global", ports.Query{Kinds: kind, ProjectID: "lv24", AlsoProjectIDs: []string{globalTakeawayProject}},
			[]string{"tk-a", "tk-b", "tk-c", "tk-g"}},
		{"global only", ports.Query{Kinds: kind, AlsoProjectIDs: []string{globalTakeawayProject}}, []string{"tk-g"}},
		{"status", ports.Query{Kinds: kind, ProjectID: "lv24", Status: "accepted"}, []string{"tk-a", "tk-b"}},
		{"polarity", ports.Query{Kinds: kind, Polarity: "negative"}, []string{"tk-a", "tk-g", "tk-o"}},
		{"scope", ports.Query{Kinds: kind, Scope: "harness"}, []string{"tk-c"}},
		{"category", ports.Query{Kinds: kind, Subtype: "tooling", ProjectID: "other"}, []string{"tk-o"}},
		{"excluded kind", ports.Query{ExcludeKinds: kind}, []string{"note-kiwi"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.query.Text, tc.query.Limit = "kiwi integration", 20

			// Act
			hits, err := index.Search(context.Background(), tc.query)

			// Assert
			if err != nil {
				t.Fatalf("Search: %v", err)
			}
			if got := sortedHitIDs(hits); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("hits = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestLessonsOrderRanksNegativeSeenHelpfulRecent(t *testing.T) {
	// Arrange
	index := newTestIndex(t)
	mustUpsert(t, index,
		takeawayIndexDocument(takeawayFixture{id: "tk-pos-seen", project: "lv24", polarity: "positive", seen: 9, up: 9}),
		takeawayIndexDocument(takeawayFixture{id: "tk-neg-old", project: "lv24", polarity: "negative", seen: 2, age: 48 * time.Hour}),
		takeawayIndexDocument(takeawayFixture{id: "tk-neg-new", project: "lv24", polarity: "negative", seen: 2}),
		takeawayIndexDocument(takeawayFixture{id: "tk-neg-helpful", project: "lv24", polarity: "negative", seen: 2, up: 3, age: 96 * time.Hour}),
		takeawayIndexDocument(takeawayFixture{id: "tk-neg-unhelpful", project: "lv24", polarity: "negative", seen: 2, up: 3, down: 4}),
		takeawayIndexDocument(takeawayFixture{id: "tk-neg-seen", project: "lv24", polarity: "negative", seen: 4, age: 240 * time.Hour}),
	)
	want := []string{"tk-neg-seen", "tk-neg-helpful", "tk-neg-new", "tk-neg-old", "tk-neg-unhelpful", "tk-pos-seen"}

	// Act
	hits, err := index.Search(context.Background(), ports.Query{
		Text: "kiwi", Kinds: []string{ports.RecordTakeaway}, Order: ports.SearchOrderLessons, Limit: 10,
		Now: takeawayIndexTime,
	})

	// Assert
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if got := filterHitIDs(hits); !reflect.DeepEqual(got, want) {
		t.Fatalf("lessons order = %v, want %v", got, want)
	}
	first := hits[0]
	if first.Polarity != "negative" || first.Occurrences != 4 || first.Status != "" || !first.UpdatedAt.Equal(takeawayIndexTime.Add(-240*time.Hour)) {
		t.Fatalf("first hit = %+v, want the takeaway columns mirrored", first)
	}
	if last := hits[len(hits)-1]; last.HelpfulUp != 9 || last.HelpfulDown != 0 {
		t.Fatalf("last hit counters = %d/%d, want 9/0", last.HelpfulUp, last.HelpfulDown)
	}
}

func TestSearchRefusesUnknownOrder(t *testing.T) {
	// Arrange
	index := newTestIndex(t)

	// Act
	_, err := index.Search(context.Background(), ports.Query{Text: "kiwi", Order: "random"})

	// Assert
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("Search with an unknown order = %v, want a validation error", err)
	}
}

func TestTakeawayColumnsAreStoredAndFingerprinted(t *testing.T) {
	// Arrange
	index := newTestIndex(t)
	ctx := context.Background()
	docs := []ports.Document{
		takeawayIndexDocument(takeawayFixture{id: "tk-a", project: "lv24", polarity: "negative", status: "proposed", scope: "project", seen: 1}),
		testDocument("lv24/note-1", "lv24", "note"),
	}
	hashes, stubs := []string{"hash-a", "hash-n"}, []bool{false, false}
	if written, err := index.UpsertChangedProjectionBatch(ctx, docs, hashes, stubs); err != nil || written != 2 {
		t.Fatalf("first batch wrote %d, %v", written, err)
	}
	var (
		polarity, notePolarity string
		up, down, noteUp       int
	)
	if err := index.db.QueryRow(`SELECT polarity, helpful_up, helpful_down FROM documents WHERE id = 'lv24/tk-a'`).
		Scan(&polarity, &up, &down); err != nil {
		t.Fatal(err)
	}
	if err := index.db.QueryRow(`SELECT polarity, helpful_up FROM documents WHERE id = 'lv24/note-1'`).
		Scan(&notePolarity, &noteUp); err != nil {
		t.Fatal(err)
	}
	if polarity != "negative" || up != 0 || down != 0 || notePolarity != "" || noteUp != 0 {
		t.Fatalf("rows = %q %d %d, note %q %d", polarity, up, down, notePolarity, noteUp)
	}
	changes := []struct {
		name   string
		change func(*ports.Document)
	}{
		{"unchanged", func(*ports.Document) {}},
		{"helpful up", func(doc *ports.Document) { doc.HelpfulUp = 1 }},
		{"helpful down", func(doc *ports.Document) { doc.HelpfulDown = 2 }},
		{"polarity", func(doc *ports.Document) { doc.Polarity = "positive" }},
		{"seen", func(doc *ports.Document) { doc.Occurrences = 3 }},
	}
	for _, tc := range changes {
		t.Run(tc.name, func(t *testing.T) {
			tc.change(&docs[0])
			want := 1
			if tc.name == "unchanged" {
				want = 0
			}

			// Act
			written, err := index.UpsertChangedProjectionBatch(ctx, docs, hashes, stubs)

			// Assert
			if err != nil || written != want {
				t.Fatalf("batch after %s wrote %d, %v; want %d", tc.name, written, err, want)
			}
		})
	}
}

// TestSchema12IndexIsRebuiltTo13 opens an index left by the 0.29/0.30 engine:
// the table cannot gain the takeaway columns in place, so it is dropped and
// recreated empty with the fingerprint table and its guard triggers, and the
// refill keeps the per-document skip.
func TestSchema12IndexIsRebuiltTo13(t *testing.T) {
	// Arrange
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "index.db")
	old, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	docs, hashes, stubs := fingerprintDocs(2)
	if _, err := old.UpsertChangedProjectionBatch(ctx, docs, hashes, stubs); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"PRAGMA user_version = 12",
		"UPDATE meta SET value = '12' WHERE key = 'schema_version'",
	} {
		if _, err := old.db.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	// Act
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()

	// Assert
	if !reopened.NeedsReindex() {
		t.Fatal("a v12 index did not ask for a reindex")
	}
	var version, documents, fingerprints, triggers int
	if err := reopened.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != schemaVersion {
		t.Fatalf("user_version = %d, %v; want %d", version, err, schemaVersion)
	}
	if err := reopened.db.QueryRow("SELECT count(*) FROM documents").Scan(&documents); err != nil || documents != 0 {
		t.Fatalf("documents after rebuild = %d, %v", documents, err)
	}
	if err := reopened.db.QueryRow("SELECT count(*) FROM document_fingerprints").Scan(&fingerprints); err != nil || fingerprints != 0 {
		t.Fatalf("fingerprints after rebuild = %d, %v", fingerprints, err)
	}
	if err := reopened.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'trigger' AND name LIKE 'documents_fingerprint_%'`).
		Scan(&triggers); err != nil || triggers != len(fingerprintGuardTriggers) {
		t.Fatalf("fingerprint guard triggers = %d, %v", triggers, err)
	}
	columns := tableColumns(t, reopened, "documents")
	for name, want := range map[string]string{"polarity": "TEXT", "helpful_up": "INTEGER", "helpful_down": "INTEGER"} {
		if columns[name] != want {
			t.Fatalf("documents.%s = %q, want %q", name, columns[name], want)
		}
	}
	meta, err := reopened.Meta(ctx)
	if err != nil || meta[metaSchemaVersion] != strconv.Itoa(schemaVersion) {
		t.Fatalf("meta schema_version = %q, %v; want %d", meta[metaSchemaVersion], err, schemaVersion)
	}
	if written, err := reopened.UpsertChangedProjectionBatch(ctx, docs, hashes, stubs); err != nil || written != 2 {
		t.Fatalf("refill wrote %d, %v; want 2", written, err)
	}
	if written, err := reopened.UpsertChangedProjectionBatch(ctx, docs, hashes, stubs); err != nil || written != 0 {
		t.Fatalf("repeat wrote %d, %v; want 0", written, err)
	}
	var nullPolarity sql.NullString
	if err := reopened.db.QueryRow(`SELECT polarity FROM documents WHERE id = ?`, docs[0].ID).Scan(&nullPolarity); err != nil || nullPolarity.String != "" {
		t.Fatalf("note polarity after refill = %v, %v; want empty", nullPolarity, err)
	}
}
