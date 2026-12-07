package app_test

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/sqliteindex"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

func seedOriginDecisions(t *testing.T, fixture *ideaIndexFixture) {
	t.Helper()
	ctx := context.Background()
	for _, decision := range []domain.Decision{
		{ID: "decision-1", Title: "Cache plan", Source: &domain.SourceRef{ExternalID: "engram:a",
			ExternalIDs: []domain.ExternalOrigin{{System: "chroma", ID: "c-1", FirstSeen: ideaIndexClock.Add(-time.Hour)}}}},
		{ID: "decision-2", Title: "Cache plan copy", Source: &domain.SourceRef{ConnectionID: "qdrant", ExternalID: "q-1"}},
		{ID: "decision-3", Title: "Unrelated"},
	} {
		decision.ProjectID, decision.Status, decision.Context = "p1", domain.DecisionAccepted, "one store"
		decision.CreatedAt = ideaIndexClock.Add(-2 * time.Hour)
		if _, err := fixture.store.AppendDecision(ctx, decision); err != nil {
			t.Fatalf("AppendDecision %s: %v", decision.ID, err)
		}
	}
	if _, err := fixture.app.Reindex(ctx, app.IndexOptions{}); err != nil {
		t.Fatalf("Reindex: %v", err)
	}
}

func lookupKeys(t *testing.T, a *app.App, system, id string) []string {
	t.Helper()
	matches, err := a.FindByExternalID(context.Background(), system, id)
	if err != nil {
		t.Fatalf("FindByExternalID(%s, %s): %v", system, id, err)
	}
	keys := make([]string, 0, len(matches))
	for _, match := range matches {
		keys = append(keys, match.Kind+":"+match.Key)
	}
	return keys
}

func TestIdentityMapIsProjectedAndFollowsMerge(t *testing.T) {
	fixture := newIdeaIndexFixture(t)
	seedOriginDecisions(t, fixture)
	ctx := context.Background()

	if got := lookupKeys(t, fixture.app, "engram", "engram:a"); !reflect.DeepEqual(got, []string{"decision:p1/decision-1"}) {
		t.Fatalf("engram lookup = %v", got)
	}
	if got := lookupKeys(t, fixture.app, "chroma", "c-1"); !reflect.DeepEqual(got, []string{"decision:p1/decision-1"}) {
		t.Fatalf("chroma lookup = %v", got)
	}
	if got := lookupKeys(t, fixture.app, "qdrant", "q-1"); !reflect.DeepEqual(got, []string{"decision:p1/decision-2"}) {
		t.Fatalf("qdrant lookup before merge = %v", got)
	}

	result, err := fixture.app.Merge(ctx, app.MergeOptions{ProjectID: "p1", Survivor: "decision-1", Duplicates: []string{"decision-2"}, Apply: true})
	if err != nil || !result.Applied {
		t.Fatalf("Merge = %+v, %v", result, err)
	}

	if got := lookupKeys(t, fixture.app, "qdrant", "q-1"); !reflect.DeepEqual(got, []string{"decision:p1/decision-1"}) {
		t.Fatalf("qdrant lookup after merge = %v, want the survivor only", got)
	}
	record, err := fixture.app.GetRecord(ctx, "p1", "decision-1")
	if err != nil {
		t.Fatal(err)
	}
	want := []domain.ExternalOrigin{
		{System: "engram", ID: "engram:a"},
		{System: "chroma", ID: "c-1", FirstSeen: ideaIndexClock.Add(-time.Hour)},
		{System: "qdrant", ID: "q-1"},
	}
	if !reflect.DeepEqual(record.Origins(), want) {
		t.Fatalf("survivor origins = %+v, want %+v", record.Origins(), want)
	}
}

func TestIdentityMapRebuildFromMarkdownIsIdentical(t *testing.T) {
	fixture := newIdeaIndexFixture(t)
	seedOriginDecisions(t, fixture)
	ctx := context.Background()
	queries := [][2]string{{"engram", "engram:a"}, {"chroma", "c-1"}, {"qdrant", "q-1"}, {"", "c-1"}}
	before := map[[2]string][]ports.ExternalIDMatch{}
	for _, query := range queries {
		matches, err := fixture.app.FindByExternalID(ctx, query[0], query[1])
		if err != nil {
			t.Fatal(err)
		}
		before[query] = matches
	}

	// Rebuild into a fresh index file from the same Markdown.
	index, err := sqliteindex.Open(filepath.Join(t.TempDir(), "rebuilt.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = index.Close() })
	cfg := config.Default()
	cfg.Mode = config.ModeLocal
	cfg.DataDir = fixture.dataDir
	rebuilt := app.New(cfg, app.Dependencies{Store: fixture.store, Index: index, Now: func() time.Time { return ideaIndexClock }})
	if _, err := rebuilt.Reindex(ctx, app.IndexOptions{}); err != nil {
		t.Fatalf("Reindex: %v", err)
	}

	for _, query := range queries {
		after, err := rebuilt.FindByExternalID(ctx, query[0], query[1])
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(after, before[query]) || len(after) == 0 {
			t.Fatalf("lookup %v after rebuild = %+v, before %+v", query, after, before[query])
		}
	}
}

func TestFindByExternalIDWithoutIdentityMapIsEmpty(t *testing.T) {
	cfg := config.Default()
	a := app.New(cfg, app.Dependencies{})

	matches, err := a.FindByExternalID(context.Background(), "engram", "engram:a")

	if err != nil || matches == nil || len(matches) != 0 {
		t.Fatalf("matches = %#v, %v; want an empty result", matches, err)
	}
	assertFindRejectsInvalidInput(t, a)
}

func TestFindByExternalIDValidatesWithIdentityMap(t *testing.T) {
	fixture := newIdeaIndexFixture(t)

	assertFindRejectsInvalidInput(t, fixture.app)
}

func assertFindRejectsInvalidInput(t *testing.T, a *app.App) {
	t.Helper()
	for _, bad := range [][2]string{{"", ""}, {"Bad System", "x"}, {"engram", "a b\x00"}} {
		if _, err := a.FindByExternalID(context.Background(), bad[0], bad[1]); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("FindByExternalID(%q, %q) error = %v, want a validation error", bad[0], bad[1], err)
		}
	}
}
