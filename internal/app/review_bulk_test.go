package app_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/journal"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// bulkReviewSummary is the comparable part of a bulk review result.
type bulkReviewSummary struct {
	Selected, Reviewed, AlreadyReviewed, Malformed, Failed, Remaining int
}

func reviewSummaryOf(result app.BulkReviewResult) bulkReviewSummary {
	return bulkReviewSummary{
		Selected: result.Selected, Reviewed: result.Reviewed, AlreadyReviewed: result.AlreadyReviewed,
		Malformed: result.SkippedMalformed, Failed: result.Failed, Remaining: result.Remaining,
	}
}

// newSourceReviewFixture promotes count memories of connection "mem" and adds two
// records of other origins: an unreviewed import of another connection and a
// note a person wrote. It returns the ids of the two other records.
func newSourceReviewFixture(t *testing.T, count int) (*memoryFixture, string, string) {
	t.Helper()
	ctx := context.Background()
	fixture := newBulkFixture(t, bulkFixtureOptions{})
	texts := make([]string, count)
	for index := range texts {
		texts[index] = distinctMemory(index)
	}
	fixture.write(t, texts...)
	fixture.run(t)
	fixture.digest(t, true)
	if result := bulkPromote(t, fixture, app.BulkPromoteOptions{Yes: true}); result.Promoted != count {
		t.Fatalf("promote = %+v", summaryOf(result))
	}
	foreign, err := fixture.app.Note(ctx, app.NoteInput{
		ProjectID: "demo", Title: "Imported elsewhere", Body: distinctMemory(900),
		Source:     &domain.SourceRef{ProjectID: "demo", ConnectionID: "other", ExternalID: "other:1"},
		Provenance: domain.Provenance{Origin: domain.OriginImport, Trust: domain.TrustStated},
	})
	if err != nil {
		t.Fatal(err)
	}
	human := fixture.note(t, distinctMemory(901))
	return fixture, foreign.Note.ID, human
}

func reviewBySource(t *testing.T, f *memoryFixture, opts app.BulkReviewOptions) app.BulkReviewResult {
	t.Helper()
	if opts.ConnectionID == "" {
		opts.ConnectionID = "mem"
	}
	if opts.ProjectID == "" {
		opts.ProjectID = "demo"
	}
	result, err := f.app.ReviewBySource(context.Background(), opts)
	if err != nil {
		t.Fatalf("ReviewBySource: %v", err)
	}
	return result
}

func provenanceOf(t *testing.T, f *memoryFixture, id string) domain.Provenance {
	t.Helper()
	record, err := f.app.GetRecord(context.Background(), "demo", id)
	if err != nil {
		t.Fatal(err)
	}
	return record.Provenance()
}

// Only records whose primary origin is the connection are reviewed, with the
// journal line of a single review; records of any other origin keep their
// provenance byte for byte.
func TestReviewBySourceTouchesOnlyThatOrigin(t *testing.T) {
	ctx := context.Background()
	fixture, foreignID, humanID := newSourceReviewFixture(t, 3)
	foreignBefore, humanBefore := provenanceOf(t, fixture, foreignID), provenanceOf(t, fixture, humanID)

	result := reviewBySource(t, fixture, app.BulkReviewOptions{Yes: true})

	if got, want := reviewSummaryOf(result), (bulkReviewSummary{Selected: 3, Reviewed: 3}); got != want {
		t.Fatalf("summary = %+v, want %+v", got, want)
	}
	for _, record := range fixture.importedRecords(t) {
		provenance := record.Provenance()
		if !provenance.Reviewed || record.Quarantined() || provenance.Origin != domain.OriginImport || provenance.Trust != domain.TrustStated {
			t.Fatalf("record %s provenance = %+v, want a reviewed import with stated trust", record.Summary().ID, provenance)
		}
	}
	if got := provenanceOf(t, fixture, foreignID); !reflect.DeepEqual(got, foreignBefore) || got.Reviewed {
		t.Fatalf("foreign record provenance = %+v, want unchanged %+v", got, foreignBefore)
	}
	if got := provenanceOf(t, fixture, humanID); !reflect.DeepEqual(got, humanBefore) {
		t.Fatalf("human note provenance = %+v, want unchanged %+v", got, humanBefore)
	}
	entries, err := journal.New(fixture.dataDir).Read(ctx, ports.JournalQuery{Event: app.JournalReview})
	if err != nil {
		t.Fatal(err)
	}
	reviewedIDs := map[string]bool{}
	for _, entry := range entries {
		if entry.User != "alice" {
			t.Fatalf("journal user = %q, want the single-review identity", entry.User)
		}
		reviewedIDs[entry.ID] = true
	}
	if len(reviewedIDs) != 3 || reviewedIDs[foreignID] || reviewedIDs[humanID] {
		t.Fatalf("journal review lines = %v", reviewedIDs)
	}

	again := reviewBySource(t, fixture, app.BulkReviewOptions{Yes: true})
	if got, want := reviewSummaryOf(again), (bulkReviewSummary{Selected: 3, AlreadyReviewed: 3}); got != want {
		t.Fatalf("second run = %+v, want %+v", got, want)
	}
}

func TestReviewBySourceDryRunAndLimit(t *testing.T) {
	fixture, _, _ := newSourceReviewFixture(t, 4)
	before := snapshotDir(t, fixture.dataDir)

	preview := reviewBySource(t, fixture, app.BulkReviewOptions{DryRun: true})
	after := snapshotDir(t, fixture.dataDir)
	limited := reviewBySource(t, fixture, app.BulkReviewOptions{Limit: 3, Yes: true})
	rest := reviewBySource(t, fixture, app.BulkReviewOptions{Yes: true})

	if !reflect.DeepEqual(before, after) {
		t.Fatal("dry run changed the data directory")
	}
	if got, want := reviewSummaryOf(preview), (bulkReviewSummary{Selected: 4, Reviewed: 4}); got != want || len(preview.RecordIDs) != 0 {
		t.Fatalf("preview = %+v, want %+v", got, want)
	}
	if got, want := reviewSummaryOf(limited), (bulkReviewSummary{Selected: 4, Reviewed: 3, Remaining: 1}); got != want {
		t.Fatalf("limited = %+v, want %+v", got, want)
	}
	if got, want := reviewSummaryOf(rest), (bulkReviewSummary{Selected: 4, Reviewed: 1, AlreadyReviewed: 3}); got != want {
		t.Fatalf("rest = %+v, want %+v", got, want)
	}
}

func TestReviewBySourceRefusesBadRequests(t *testing.T) {
	fixture, _, _ := newSourceReviewFixture(t, 1)
	cases := map[string]app.BulkReviewOptions{
		"no yes":          {ConnectionID: "mem", ProjectID: "demo"},
		"no source":       {ProjectID: "demo", Yes: true},
		"negative limit":  {ConnectionID: "mem", ProjectID: "demo", Limit: -1, Yes: true},
		"unknown project": {ConnectionID: "mem", ProjectID: "missing", Yes: true},
		"unknown source":  {ConnectionID: "nope", ProjectID: "demo", Yes: true},
	}
	for name, opts := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := fixture.app.ReviewBySource(context.Background(), opts)

			if !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("error = %v, want a validation error", err)
			}
		})
	}
}

// appendImport stores a note with the given source and provenance directly,
// the way a record written by another engine or by hand arrives.
func appendImport(t *testing.T, f *memoryFixture, title string, source domain.SourceRef, provenance domain.Provenance) string {
	t.Helper()
	note := domain.Note{
		ID: "note-" + title, ProjectID: "demo", Title: title, Body: title + " body text for the record.",
		Source: &source, Provenance: provenance, CreatedAt: f.clock, UpdatedAt: f.clock,
	}
	if _, err := f.store.AppendNote(context.Background(), note); err != nil {
		t.Fatal(err)
	}
	return note.ID
}

// corruptOrigin rewrites the origin of one stored note to a value no engine
// writes, the way a hand edit gone wrong leaves it.
func corruptOrigin(t *testing.T, f *memoryFixture, noteID string) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(f.dataDir, "projects", "demo", "notes", "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	marker := `"origin":"import","reviewed":false,"trust":"stated","id":"` + noteID + `"`
	for _, path := range matches {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), marker) {
			continue
		}
		corrupted := strings.Replace(string(data), marker, strings.Replace(marker, "import", "bogus", 1), 1)
		if err := os.WriteFile(path, []byte(corrupted), 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Fatalf("note %s not found", noteID)
}

// The primary origin decides: a record imported from the connection and also
// seen elsewhere is reviewed; a record imported elsewhere that merely lists
// the connection among its further origins is not touched. A quarantined
// record with a malformed origin is counted as skipped_malformed, not failed,
// so the run exits cleanly and a rerun does the same.
func TestReviewBySourcePrimaryOriginDecides(t *testing.T) {
	fixture := newBulkFixture(t, bulkFixtureOptions{})
	seen := fixture.clock.Add(-time.Hour)
	unreviewed := domain.Provenance{Origin: domain.OriginImport, Trust: domain.TrustStated}
	primary := appendImport(t, fixture, "primary-mem", domain.SourceRef{
		ProjectID: "demo", ConnectionID: "mem", ExternalID: "mem:1",
		ExternalIDs: []domain.ExternalOrigin{{System: "other", ID: "other:1", FirstSeen: seen}},
	}, unreviewed)
	secondary := appendImport(t, fixture, "secondary-mem", domain.SourceRef{
		ProjectID: "demo", ConnectionID: "other", ExternalID: "other:2",
		ExternalIDs: []domain.ExternalOrigin{{System: "mem", ID: "mem:2", FirstSeen: seen}},
	}, unreviewed)
	malformed := appendImport(t, fixture, "malformed-mem", domain.SourceRef{
		ProjectID: "demo", ConnectionID: "mem", ExternalID: "mem:3",
	}, unreviewed)
	corruptOrigin(t, fixture, malformed)
	secondaryBefore := provenanceOf(t, fixture, secondary)

	first := reviewBySource(t, fixture, app.BulkReviewOptions{Yes: true})
	again := reviewBySource(t, fixture, app.BulkReviewOptions{Yes: true})

	if got, want := reviewSummaryOf(first), (bulkReviewSummary{Selected: 2, Reviewed: 1, Malformed: 1}); got != want {
		t.Fatalf("first = %+v, want %+v", got, want)
	}
	if got, want := reviewSummaryOf(again), (bulkReviewSummary{Selected: 2, AlreadyReviewed: 1, Malformed: 1}); got != want {
		t.Fatalf("again = %+v, want %+v", got, want)
	}
	if !provenanceOf(t, fixture, primary).Reviewed {
		t.Fatal("the record whose primary origin is the connection was not reviewed")
	}
	if got := provenanceOf(t, fixture, secondary); !reflect.DeepEqual(got, secondaryBefore) {
		t.Fatalf("secondary-origin record = %+v, want unchanged %+v", got, secondaryBefore)
	}
	if got := provenanceOf(t, fixture, malformed); got.Reviewed {
		t.Fatalf("malformed record = %+v, want untouched", got)
	}
}
