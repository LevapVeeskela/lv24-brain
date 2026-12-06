package fsstore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/markdown"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

var originSeen = time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)

func sourceWithOrigins(projectID string) *domain.SourceRef {
	source := testRecordSource(projectID)
	source.ExternalIDs = []domain.ExternalOrigin{
		{System: "engram", ID: "engram:sync-1", FirstSeen: originSeen},
		{System: "chroma", ID: "c-1"},
	}
	return source
}

func TestExternalIDsRoundTripAllKinds(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	project := seedProject(t, store)
	source := sourceWithOrigins(project.ID)
	created := testClock.Add(-time.Hour)

	if _, err := store.AppendNote(ctx, domain.Note{ProjectID: project.ID, Title: "N", Body: "note body", Source: source, CreatedAt: created}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendDecision(ctx, domain.Decision{ProjectID: project.ID, Title: "D", Status: domain.DecisionAccepted, Context: "c", Source: source, CreatedAt: created}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendAttempt(ctx, domain.Attempt{ProjectID: project.ID, Title: "A", Hypothesis: "h", Result: "r", Reason: "why", Source: source, CreatedAt: created}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendHandoff(ctx, domain.Handoff{ProjectID: project.ID, Summary: "S", NextAction: "n", Source: source, CreatedAt: created}); err != nil {
		t.Fatal(err)
	}

	notes, err := store.ListNotes(ctx, project.ID)
	if err != nil || len(notes) != 1 {
		t.Fatalf("notes = %d, %v", len(notes), err)
	}
	decisions, err := store.ListDecisions(ctx, project.ID)
	if err != nil || len(decisions) != 1 {
		t.Fatalf("decisions = %d, %v", len(decisions), err)
	}
	attempts, err := store.ListAttempts(ctx, project.ID)
	if err != nil || len(attempts) != 1 {
		t.Fatalf("attempts = %d, %v", len(attempts), err)
	}
	handoffs, err := store.ListHandoffs(ctx, project.ID)
	if err != nil || len(handoffs) != 1 {
		t.Fatalf("handoffs = %d, %v", len(handoffs), err)
	}
	for kind, got := range map[string]*domain.SourceRef{
		"note": notes[0].Source, "decision": decisions[0].Source,
		"attempt": attempts[0].Source, "handoff": handoffs[0].Source,
	} {
		if !reflect.DeepEqual(got, source) {
			t.Fatalf("%s source = %+v, want %+v", kind, got, source)
		}
	}
	raw := readOnlyFile(t, filepath.Join(store.Root(), "projects", project.ID, "decisions", "*.md"))
	for _, want := range []string{"external_id: acme/widgets#issue-7", "external_ids:", "system: engram", "id: engram:sync-1", "first_seen: \"2026-11-01T08:00:00Z\"", "system: chroma"} {
		if !strings.Contains(raw, want) {
			t.Fatalf("decision frontmatter lacks %q:\n%s", want, raw)
		}
	}
}

func readOnlyFile(t *testing.T, pattern string) string {
	t.Helper()
	files := globFiles(t, pattern)
	if len(files) != 1 {
		t.Fatalf("files %s = %v", pattern, files)
	}
	raw, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// TestSourceWithoutExternalIDsIsByteIdentical checks that a record written
// before the list existed decodes and re-encodes to the same bytes, and that
// its frontmatter never gains an external_ids key.
func TestSourceWithoutExternalIDsIsByteIdentical(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	project := seedProject(t, store)
	if _, err := store.AppendDecision(ctx, domain.Decision{
		ProjectID: project.ID, Title: "Legacy", Status: domain.DecisionAccepted, Context: "c",
		Source: testRecordSource(project.ID), CreatedAt: testClock.Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	raw := readOnlyFile(t, filepath.Join(store.Root(), "projects", project.ID, "decisions", "*.md"))
	if strings.Contains(raw, "external_ids") {
		t.Fatalf("a source without origins wrote external_ids:\n%s", raw)
	}

	var frontmatter decisionFrontmatter
	body, err := markdown.Parse([]byte(raw), &frontmatter)
	if err != nil {
		t.Fatal(err)
	}
	source, err := sourceRefFromFrontmatter(frontmatter.Source)
	if err != nil {
		t.Fatal(err)
	}
	frontmatter.Source = sourceRefToFrontmatter(source)
	rendered, err := markdown.Render(frontmatter, body)
	if err != nil {
		t.Fatal(err)
	}

	if string(rendered) != raw {
		t.Fatalf("round trip changed the file:\n--- before\n%s\n--- after\n%s", raw, rendered)
	}
}

func TestMalformedExternalIDsAreReportedWithPath(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	project := seedProject(t, store)
	if _, err := store.AppendDecision(ctx, domain.Decision{
		ProjectID: project.ID, Title: "Bad", Status: domain.DecisionAccepted, Context: "c",
		Source: sourceWithOrigins(project.ID), CreatedAt: testClock.Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	files := globFiles(t, filepath.Join(store.Root(), "projects", project.ID, "decisions", "*.md"))
	raw, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string][]string{
		"bad first_seen": {`first_seen: "2026-11-01T08:00:00Z"`, `first_seen: "yesterday"`},
		"bad system":     {"system: chroma", "system: Chroma"},
		"duplicate":      {"system: chroma", "system: engram", "id: c-1", "id: engram:sync-1"},
	}
	for name, replace := range cases {
		t.Run(name, func(t *testing.T) {
			broken := string(raw)
			for i := 0; i < len(replace); i += 2 {
				next := strings.Replace(broken, replace[i], replace[i+1], 1)
				if next == broken {
					t.Fatalf("fixture does not contain %q", replace[i])
				}
				broken = next
			}
			path := filepath.Join(t.TempDir(), "decision.md")
			if err := os.WriteFile(path, []byte(broken), 0o644); err != nil {
				t.Fatal(err)
			}

			_, err := readDecisionFile(path)

			if !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("readDecisionFile error = %v, want a validation problem", err)
			}
			if err == nil || !strings.Contains(err.Error(), path) {
				t.Fatalf("error %v does not name the path %s", err, path)
			}
		})
	}
}

// originMergeFixture seeds decisions whose sources overlap.
func originMergeFixture(t *testing.T, sources ...*domain.SourceRef) (*Store, domain.Project, []string) {
	t.Helper()
	store := newTestStore(t)
	ctx := context.Background()
	project := seedProject(t, store)
	ids := make([]string, len(sources))
	for i, source := range sources {
		ids[i] = fmt.Sprintf("decision-%d", i+1)
		if _, err := store.AppendDecision(ctx, domain.Decision{
			ID: ids[i], ProjectID: project.ID, Title: fmt.Sprintf("Cache plan %d", i+1),
			Status: domain.DecisionAccepted, Context: "one store", Source: source,
			CreatedAt: testClock.Add(-time.Duration(len(sources)-i) * time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
	}
	return store, project, ids
}

func TestMergeUnionsOriginsOfTwoRecords(t *testing.T) {
	store, project, ids := originMergeFixture(t,
		&domain.SourceRef{ExternalID: "engram:a"},
		&domain.SourceRef{ConnectionID: "chroma-main", ExternalID: "c-1", ObservedAt: originSeen,
			ExternalIDs: []domain.ExternalOrigin{{System: "engram", ID: "engram:a"}}},
	)
	ctx := context.Background()
	request := ports.MergeRequest{ProjectID: project.ID, Survivor: ids[0], Duplicates: []string{ids[1]}}

	plan, err := store.PlanMerge(ctx, request)
	if err != nil || len(plan.Conflicts) != 0 {
		t.Fatalf("PlanMerge = %v, %v", plan.Conflicts, err)
	}
	want := []domain.ExternalOrigin{
		{System: "engram", ID: "engram:a"},
		{System: "chroma-main", ID: "c-1", FirstSeen: originSeen},
	}
	if !reflect.DeepEqual(plan.Origins, want) || !plan.OriginsPrimary {
		t.Fatalf("plan origins = %+v (primary %v), want %+v with the primary first", plan.Origins, plan.OriginsPrimary, want)
	}
	if _, err := store.ApplyMerge(ctx, plan); err != nil {
		t.Fatalf("ApplyMerge: %v", err)
	}

	decisions, err := store.ListDecisions(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	survivor := findDecision(t, decisions, ids[0])
	if survivor.Source == nil || !reflect.DeepEqual(survivor.Source.Origins(), want) {
		t.Fatalf("survivor origins after apply = %+v, want %+v (plan and apply must agree)", survivor.Source, want)
	}
}

func TestMergeUnionsOriginsOfThreeRecordsIntoSourcelessSurvivor(t *testing.T) {
	store, project, ids := originMergeFixture(t,
		nil,
		&domain.SourceRef{ExternalID: "engram:b", ExternalIDs: []domain.ExternalOrigin{{System: "qdrant", ID: "q-1", FirstSeen: originSeen.Add(time.Hour)}}},
		&domain.SourceRef{ExternalID: "https://example.test/x", ExternalIDs: []domain.ExternalOrigin{{System: "qdrant", ID: "q-1", FirstSeen: originSeen}}},
	)
	ctx := context.Background()
	request := ports.MergeRequest{ProjectID: project.ID, Survivor: ids[0], Duplicates: []string{ids[1], ids[2]}}

	plan, err := store.PlanMerge(ctx, request)
	if err != nil || len(plan.Conflicts) != 0 {
		t.Fatalf("PlanMerge = %v, %v", plan.Conflicts, err)
	}
	if _, err := store.ApplyMerge(ctx, plan); err != nil {
		t.Fatalf("ApplyMerge: %v", err)
	}

	decisions, err := store.ListDecisions(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	survivor := findDecision(t, decisions, ids[0])
	want := []domain.ExternalOrigin{
		{System: "engram", ID: "engram:b"},
		{System: "qdrant", ID: "q-1", FirstSeen: originSeen},
		{System: domain.UnknownOriginSystem, ID: "https://example.test/x"},
	}
	if survivor.Source == nil || survivor.Source.ExternalID != "engram:b" || !reflect.DeepEqual(survivor.Source.Origins(), want) {
		t.Fatalf("survivor source = %+v, want primary engram:b and origins %+v", survivor.Source, want)
	}
	if !reflect.DeepEqual(plan.Origins, want) {
		t.Fatalf("plan origins = %+v, want %+v", plan.Origins, want)
	}
}

func TestMergeNoteUnionsOrigins(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	project := seedProject(t, store)
	for i, source := range []*domain.SourceRef{{ExternalID: "engram:n1"}, {ExternalID: "engram:n2"}} {
		if _, err := store.AppendNote(ctx, domain.Note{
			ID: fmt.Sprintf("note-%d", i+1), ProjectID: project.ID, Title: "Same", Body: "same body",
			Source: source, CreatedAt: testClock.Add(time.Duration(i) * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
	}
	plan, err := store.PlanMerge(ctx, ports.MergeRequest{ProjectID: project.ID, Survivor: "note-1", Duplicates: []string{"note-2"}})
	if err != nil || len(plan.Conflicts) != 0 {
		t.Fatalf("PlanMerge = %v, %v", plan.Conflicts, err)
	}
	if _, err := store.ApplyMerge(ctx, plan); err != nil {
		t.Fatal(err)
	}

	notes, err := store.ListNotes(ctx, project.ID)
	if err != nil || len(notes) != 1 {
		t.Fatalf("notes = %+v, %v", notes, err)
	}
	want := []domain.ExternalOrigin{{System: "engram", ID: "engram:n1"}, {System: "engram", ID: "engram:n2"}}
	if !reflect.DeepEqual(notes[0].Source.Origins(), want) {
		t.Fatalf("note origins = %+v, want %+v", notes[0].Source.Origins(), want)
	}
}

func TestMergeOverOriginCapIsRefusedBeforeWriting(t *testing.T) {
	full := &domain.SourceRef{ExternalID: "engram:full"}
	for i := 0; i < domain.MaxExternalOrigins; i++ {
		full.ExternalIDs = append(full.ExternalIDs, domain.ExternalOrigin{System: "chroma", ID: fmt.Sprintf("c-%d", i)})
	}
	store, project, ids := originMergeFixture(t, full, &domain.SourceRef{ExternalID: "engram:extra"})
	ctx := context.Background()
	before := snapshotProject(t, store, project.ID)

	plan, err := store.PlanMerge(ctx, ports.MergeRequest{ProjectID: project.ID, Survivor: ids[0], Duplicates: []string{ids[1]}})

	if err != nil || len(plan.Conflicts) != 1 || !strings.Contains(plan.Conflicts[0], "external origins") {
		t.Fatalf("plan conflicts = %v, %v; want the origin limit", plan.Conflicts, err)
	}
	if _, err := store.ApplyMerge(ctx, plan); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("ApplyMerge error = %v, want refusal", err)
	}
	sameSnapshot(t, before, snapshotProject(t, store, project.ID))
}

func findDecision(t *testing.T, decisions []domain.Decision, id string) domain.Decision {
	t.Helper()
	for _, decision := range decisions {
		if decision.ID == id {
			return decision
		}
	}
	t.Fatalf("decision %s not found", id)
	return domain.Decision{}
}

func TestNoteMarkerOriginTimesAreNormalized(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	project := seedProject(t, store)
	if _, err := store.AppendNote(ctx, domain.Note{
		ProjectID: project.ID, Title: "N", Body: "note body",
		Source: sourceWithOrigins(project.ID), CreatedAt: testClock.Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	files := globFiles(t, filepath.Join(store.Root(), "projects", project.ID, "notes", "*.md"))
	raw, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(string(raw), `"firstSeen":"2026-11-01T08:00:00Z"`, `"firstSeen":"2026-11-01T11:00:00.5+03:00"`, 1)
	if edited == string(raw) {
		t.Fatalf("fixture has no firstSeen:\n%s", raw)
	}
	if err := os.WriteFile(files[0], []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}

	notes, err := store.ListNotes(ctx, project.ID)

	if err != nil || len(notes) != 1 {
		t.Fatalf("notes = %+v, %v; an offset or fractional firstSeen must not hide the file", notes, err)
	}
	if got := notes[0].Source.ExternalIDs[0].FirstSeen; !got.Equal(originSeen) || got.Location() != time.UTC || got.Nanosecond() != 0 {
		t.Fatalf("firstSeen = %v, want %v in UTC whole seconds", got, originSeen)
	}
}
