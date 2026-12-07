package app

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

const takeawayTestAttempt = "attempt-2026-12-06-postgres-parallel-01jd0000000000000000000001"

// memoryTakeawayStore is an in-memory ports.TakeawayStore that honours the
// port comments the index projection relies on: normalise and validate on
// write, create-only ids, compare-and-swap mutations that move updated_at,
// listing by updated_at descending then id, and problem files reported but
// never returned.
type memoryTakeawayStore struct {
	mu        sync.Mutex
	clock     func() time.Time
	takeaways map[string]domain.Takeaway
	problems  []ports.RecordProblem
}

var _ ports.TakeawayStore = (*memoryTakeawayStore)(nil)

func newMemoryTakeawayStore(clock func() time.Time) *memoryTakeawayStore {
	return &memoryTakeawayStore{clock: clock, takeaways: map[string]domain.Takeaway{}}
}

func (s *memoryTakeawayStore) CreateTakeaway(_ context.Context, takeaway domain.Takeaway) (domain.Takeaway, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.takeaways[takeaway.ID]; exists {
		return domain.Takeaway{}, domain.ErrConflict
	}
	now := s.clock().UTC().Truncate(time.Second)
	if takeaway.CreatedAt.IsZero() {
		takeaway.CreatedAt = now
	}
	if takeaway.UpdatedAt.IsZero() {
		takeaway.UpdatedAt = now
	}
	takeaway = domain.NormalizeTakeaway(takeaway)
	if err := takeaway.Validate(); err != nil {
		return domain.Takeaway{}, err
	}
	s.takeaways[takeaway.ID] = takeaway
	return takeaway, nil
}

func (s *memoryTakeawayStore) GetTakeaway(_ context.Context, projectID, id string) (domain.Takeaway, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	takeaway, ok := s.takeaways[id]
	if !ok || (projectID != "" && takeaway.ProjectID != projectID) {
		return domain.Takeaway{}, domain.ErrNotFound
	}
	return takeaway, nil
}

func (s *memoryTakeawayStore) MutateTakeaway(_ context.Context, projectID, id string, expectedUpdatedAt time.Time, mutate func(*domain.Takeaway) error) (domain.Takeaway, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	current, ok := s.takeaways[id]
	if !ok || (projectID != "" && current.ProjectID != projectID) {
		return domain.Takeaway{}, domain.ErrNotFound
	}
	if !expectedUpdatedAt.IsZero() && !expectedUpdatedAt.Equal(current.UpdatedAt) {
		return domain.Takeaway{}, domain.NewRevisionConflictError(ports.RecordTakeaway, id, current.UpdatedAt)
	}
	next := current
	if err := mutate(&next); err != nil {
		return domain.Takeaway{}, err
	}
	if !next.UpdatedAt.After(current.UpdatedAt) {
		next.UpdatedAt = current.UpdatedAt.Add(time.Second)
	}
	next = domain.NormalizeTakeaway(next)
	if err := next.Validate(); err != nil {
		return domain.Takeaway{}, err
	}
	s.takeaways[id] = next
	return next, nil
}

func (s *memoryTakeawayStore) ListTakeaways(_ context.Context, filter ports.TakeawayFilter) ([]domain.Takeaway, []ports.RecordProblem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]domain.Takeaway, 0, len(s.takeaways))
	for _, takeaway := range s.takeaways {
		if filter.ProjectID != "" && takeaway.ProjectID != filter.ProjectID &&
			(!filter.IncludeGlobal || takeaway.ProjectID != "") {
			continue
		}
		if (filter.Scope != "" && takeaway.Scope != filter.Scope) ||
			(filter.Polarity != "" && takeaway.Polarity != filter.Polarity) ||
			(filter.Status != "" && takeaway.Status != filter.Status) {
			continue
		}
		out = append(out, takeaway)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ID < out[j].ID
	})
	if filter.Limit > 0 && len(out) > filter.Limit {
		out = out[:filter.Limit]
	}
	return out, slices.Clone(s.problems), nil
}

type takeawayIndexFixture struct {
	*sessionIndexFixture
	takeaways *memoryTakeawayStore
}

func newTakeawayIndexFixture(t *testing.T, index ports.Index) *takeawayIndexFixture {
	t.Helper()
	base := newSessionIndexFixture(t, index)
	store := newMemoryTakeawayStore(func() time.Time { return sessionIndexClock })
	base.app.deps.Takeaways = store
	return &takeawayIndexFixture{sessionIndexFixture: base, takeaways: store}
}

func newTestTakeaway(t *testing.T, projectID string, polarity domain.TakeawayPolarity, trigger string) domain.Takeaway {
	t.Helper()
	scope := domain.TakeawayScopeProject
	if projectID == "" {
		scope = domain.TakeawayScopeGlobal
	}
	takeaway, err := domain.NewTakeaway(domain.TakeawayDraft{
		ProjectID: projectID, Polarity: polarity, Category: domain.TakeawayTooling, Scope: scope,
		Trigger: trigger, Recommendation: "Run the kiwi packages serially with one database",
		Confidence: 0.7, Origin: domain.TakeawayOriginHuman,
		Evidence: []domain.TakeawayEvidence{{Kind: domain.TakeawayEvidenceAttempt, ID: takeawayTestAttempt}},
		Body:     "Two packages raced on the shared database.",
	}, sessionIndexClock)
	if err != nil {
		t.Fatalf("NewTakeaway: %v", err)
	}
	return takeaway
}

func takeawayHitIDs(hits []ports.Hit) []string {
	ids := make([]string, 0, len(hits))
	for _, hit := range hits {
		if hit.Kind == ports.RecordTakeaway {
			ids = append(ids, hit.ID)
		}
	}
	sort.Strings(ids)
	return ids
}

func sortedIDs(ids ...string) []string {
	sort.Strings(ids)
	return ids
}

func TestTakeawayWriteIsIndexedForAnExplicitKindOnly(t *testing.T) {
	// Arrange
	f := newTakeawayIndexFixture(t, nil)
	ctx := context.Background()
	store, err := f.app.takeawayStore()
	if err != nil {
		t.Fatal(err)
	}
	draft := newTestTakeaway(t, "demo", domain.TakeawayNegative, "Running the kiwi integration packages in parallel")

	// Act
	created, err := store.CreateTakeaway(ctx, draft)
	if err != nil {
		t.Fatalf("CreateTakeaway: %v", err)
	}
	accepted, err := store.MutateTakeaway(ctx, "demo", created.ID, created.UpdatedAt, func(t *domain.Takeaway) error {
		next, err := domain.ApplyTakeawayTransition(*t, domain.TakeawayAccepted, domain.TakeawayReviewerHuman, sessionIndexClock.Add(time.Minute))
		if err != nil {
			return err
		}
		next.Helpful = domain.TakeawayHelpful{Up: 2, Down: 1}
		*t = next
		return nil
	})
	if err != nil {
		t.Fatalf("MutateTakeaway: %v", err)
	}

	// Assert
	if ids := takeawayHitIDs(f.search(t)); len(ids) != 0 {
		t.Fatalf("default search returned takeaways %v", ids)
	}
	hits := f.search(t, ports.RecordTakeaway)
	if len(hits) != 1 || hits[0].ID != accepted.ID {
		t.Fatalf("kind takeaway search = %+v, want the accepted takeaway", hits)
	}
	hit := hits[0]
	if hit.Title != draft.Trigger || hit.Status != string(domain.TakeawayAccepted) || hit.Polarity != string(domain.TakeawayNegative) ||
		hit.HelpfulUp != 2 || hit.HelpfulDown != 1 || hit.Subtype != string(domain.TakeawayTooling) || hit.Scope != string(domain.TakeawayScopeProject) {
		t.Fatalf("takeaway hit = %+v, want trigger title and the takeaway columns", hit)
	}
}

func TestTakeawayRecommendationMatchesAndContextExcludesTakeaways(t *testing.T) {
	// Arrange
	f := newTakeawayIndexFixture(t, nil)
	ctx := context.Background()
	if _, err := f.takeaways.CreateTakeaway(ctx, newTestTakeaway(t, "demo", domain.TakeawayPositive, "Deploying the service on a Friday")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.Reindex(ctx, IndexOptions{}); err != nil {
		t.Fatal(err)
	}

	// Act: "serially" appears only in the recommendation, never in the trigger.
	byRecommendation, err := f.app.SearchWith(ctx, SearchOptions{Text: "serially", ProjectID: "demo", Limit: 10, Kinds: []string{ports.RecordTakeaway}})
	if err != nil {
		t.Fatal(err)
	}
	contextHits, err := f.app.contextSearch(ctx, "serially", "demo", nil, time.Time{}, ContextOptions{})
	if err != nil {
		t.Fatal(err)
	}

	// Assert
	if len(takeawayHitIDs(byRecommendation)) != 1 {
		t.Fatalf("recommendation search = %+v, want the takeaway", byRecommendation)
	}
	if ids := takeawayHitIDs(contextHits); len(ids) != 0 {
		t.Fatalf("context search returned takeaways %v", ids)
	}
}

func TestTakeawayIndexFiltersProjectGlobalStatusPolarity(t *testing.T) {
	// Arrange
	f := newTakeawayIndexFixture(t, nil)
	ctx := context.Background()
	trigger := "Running the kiwi integration packages in parallel"
	stored := map[string]domain.Takeaway{}
	for name, takeaway := range map[string]domain.Takeaway{
		"demo-negative":   newTestTakeaway(t, "demo", domain.TakeawayNegative, trigger),
		"demo-positive":   newTestTakeaway(t, "demo", domain.TakeawayPositive, trigger),
		"global-negative": newTestTakeaway(t, "", domain.TakeawayNegative, trigger),
		"other-negative":  newTestTakeaway(t, "other", domain.TakeawayNegative, trigger),
	} {
		created, err := f.takeaways.CreateTakeaway(ctx, takeaway)
		if err != nil {
			t.Fatalf("CreateTakeaway %s: %v", name, err)
		}
		stored[name] = created
	}
	if _, err := f.takeaways.MutateTakeaway(ctx, "demo", stored["demo-positive"].ID, time.Time{}, func(t *domain.Takeaway) error {
		next, err := domain.ApplyTakeawayTransition(*t, domain.TakeawayAccepted, domain.TakeawayReviewerHuman, sessionIndexClock.Add(time.Minute))
		*t = next
		return err
	}); err != nil {
		t.Fatal(err)
	}
	result, err := f.app.Reindex(ctx, IndexOptions{})
	if err != nil || result.Takeaways != 4 {
		t.Fatalf("Reindex = %+v, %v; want 4 takeaways", result, err)
	}
	kind := []string{ports.RecordTakeaway}
	cases := []struct {
		name  string
		query ports.Query
		want  []string
	}{
		{"project only", ports.Query{ProjectID: "demo"},
			sortedIDs(stored["demo-negative"].ID, stored["demo-positive"].ID)},
		{"project plus global", ports.Query{ProjectID: "demo", AlsoProjectIDs: []string{takeawayGlobalIndexProject}},
			sortedIDs(stored["demo-negative"].ID, stored["demo-positive"].ID, stored["global-negative"].ID)},
		{"negative of project plus global", ports.Query{ProjectID: "demo", AlsoProjectIDs: []string{takeawayGlobalIndexProject}, Polarity: "negative"},
			sortedIDs(stored["demo-negative"].ID, stored["global-negative"].ID)},
		{"accepted", ports.Query{ProjectID: "demo", Status: string(domain.TakeawayAccepted)}, []string{stored["demo-positive"].ID}},
		{"global scope", ports.Query{Scope: string(domain.TakeawayScopeGlobal)}, []string{stored["global-negative"].ID}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.query.Text, tc.query.Kinds, tc.query.Limit = "kiwi", kind, 10

			// Act
			hits, err := f.app.deps.Index.Search(ctx, tc.query)

			// Assert
			if err != nil {
				t.Fatalf("Search: %v", err)
			}
			if got := takeawayHitIDs(hits); !slices.Equal(got, tc.want) {
				t.Fatalf("hits = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestTakeawayDocumentKeysGlobalApartFromProjects(t *testing.T) {
	// Arrange
	global := newTestTakeaway(t, "", domain.TakeawayNegative, "Running the kiwi integration packages in parallel")
	project := global
	project.ProjectID, project.Scope = "global", domain.TakeawayScopeProject

	// Act
	globalDoc, projectDoc := takeawayDocument(global), takeawayDocument(project)

	// Assert
	if globalDoc.ProjectID != takeawayGlobalIndexProject || globalDoc.ID != takeawayGlobalIndexProject+"/"+global.ID {
		t.Fatalf("global document = %q %q", globalDoc.ProjectID, globalDoc.ID)
	}
	if projectDoc.ID == globalDoc.ID || projectDoc.ProjectID != "global" {
		t.Fatalf("a project named global collides with the global takeaways: %q", projectDoc.ID)
	}
	if want := global.Recommendation + "\n" + global.Body; globalDoc.Body != want || globalDoc.Title != global.Trigger {
		t.Fatalf("document text = %q / %q", globalDoc.Title, globalDoc.Body)
	}
}

func TestReindexAndRepairPickUpTakeawaysAndSkipProblems(t *testing.T) {
	// Arrange: a takeaway written behind the index, as a git pull does.
	f := newTakeawayIndexFixture(t, nil)
	ctx := context.Background()
	stored, err := f.takeaways.CreateTakeaway(ctx, newTestTakeaway(t, "demo", domain.TakeawayNegative, "Running the kiwi integration packages in parallel"))
	if err != nil {
		t.Fatal(err)
	}
	f.takeaways.problems = []ports.RecordProblem{{Path: "projects/demo/takeaways/broken.md", Kind: ports.RecordTakeaway, Reason: "conflict markers"}}
	if ids := takeawayHitIDs(f.search(t, ports.RecordTakeaway)); len(ids) != 0 {
		t.Fatalf("unindexed takeaway already searchable: %v", ids)
	}

	// Act: the search-time repair runs on the dirty marker.
	f.app.markIndexDirty()
	repaired := takeawayHitIDs(f.search(t, ports.RecordTakeaway))
	result, err := f.app.Reindex(ctx, IndexOptions{})

	// Assert
	if len(repaired) != 1 || repaired[0] != stored.ID {
		t.Fatalf("after repair = %v, want %s", repaired, stored.ID)
	}
	if f.app.indexDirty() {
		t.Fatal("repair left the dirty marker")
	}
	if err != nil || result.Takeaways != 1 {
		t.Fatalf("Reindex = %+v, %v; want one takeaway and the problem file skipped", result, err)
	}
	if result.Written != 0 {
		t.Fatalf("Reindex rewrote %d unchanged documents, want 0", result.Written)
	}
}

func TestFailedTakeawayUpsertMarksTheIndexDirty(t *testing.T) {
	// Arrange
	f := newTakeawayIndexFixture(t, failingIndex{})
	store, err := f.app.takeawayStore()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// Act
	created, createErr := store.CreateTakeaway(ctx, newTestTakeaway(t, "demo", domain.TakeawayNegative, "Running the kiwi integration packages in parallel"))
	mutated, mutateErr := store.MutateTakeaway(ctx, "demo", created.ID, time.Time{}, func(t *domain.Takeaway) error {
		t.Helpful.Up++
		return nil
	})

	// Assert
	for name, err := range map[string]error{"create": createErr, "mutate": mutateErr} {
		if err == nil || !strings.Contains(err.Error(), "written but the search index update failed") {
			t.Fatalf("%s error = %v, want written-but-not-indexed", name, err)
		}
	}
	if created.ID == "" || mutated.Helpful.Up != 1 {
		t.Fatalf("writes = %+v / %+v; both must still be reported", created, mutated)
	}
	if _, err := f.takeaways.GetTakeaway(ctx, "demo", created.ID); err != nil {
		t.Fatalf("stored takeaway: %v", err)
	}
	if !f.app.indexDirty() {
		t.Fatal("a failed upsert did not mark the index dirty")
	}
}

func TestTakeawayStoreErrorsAreNotIndexed(t *testing.T) {
	// Arrange
	f := newTakeawayIndexFixture(t, nil)
	store, err := f.app.takeawayStore()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	created, err := store.CreateTakeaway(ctx, newTestTakeaway(t, "demo", domain.TakeawayNegative, "Running the kiwi integration packages in parallel"))
	if err != nil {
		t.Fatal(err)
	}

	// Act
	_, duplicateErr := store.CreateTakeaway(ctx, created)
	_, staleErr := store.MutateTakeaway(ctx, "demo", created.ID, created.UpdatedAt.Add(-time.Hour), func(*domain.Takeaway) error { return nil })

	// Assert
	if !errors.Is(duplicateErr, domain.ErrConflict) {
		t.Fatalf("duplicate create = %v, want ErrConflict", duplicateErr)
	}
	var conflict *domain.RevisionConflictError
	if !errors.As(staleErr, &conflict) {
		t.Fatalf("stale mutate = %v, want a revision conflict", staleErr)
	}
	if f.app.indexDirty() {
		t.Fatal("a refused write marked the index dirty")
	}
}

func TestTakeawayStoreIsUnsupportedWithoutOne(t *testing.T) {
	cfg := config.Default()
	cfg.Mode = config.ModeServer
	a := New(cfg, Dependencies{})
	if _, err := a.takeawayStore(); !errors.Is(err, domain.ErrUnsupported) {
		t.Fatalf("takeawayStore in server mode = %v, want ErrUnsupported", err)
	}
	if count, err := a.indexTakeaways(context.Background(), func(ports.Document) error { return nil }); count != 0 || err != nil {
		t.Fatalf("indexTakeaways without a store = %d, %v", count, err)
	}
	if check := a.doctorTakeaways(context.Background()); check.Status != doctorOK || !strings.Contains(check.Message, "server mode") {
		t.Fatalf("server doctor check = %+v", check)
	}
}

func TestExcludedKindListsAlwaysContainTakeaway(t *testing.T) {
	for name, kinds := range map[string][]string{
		"retrieval":      retrievalExcludedKinds(),
		"default search": defaultSearchExcludedKinds(),
		"already listed": withKind([]string{ports.RecordTakeaway}, ports.RecordTakeaway),
	} {
		count := 0
		for _, kind := range kinds {
			if kind == ports.RecordTakeaway {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("%s kinds %v list the takeaway kind %d times, want once", name, kinds, count)
		}
	}
	for _, kind := range ports.RetrievalExcludedKinds() {
		if !slices.Contains(retrievalExcludedKinds(), kind) {
			t.Fatalf("retrievalExcludedKinds dropped the registry kind %q", kind)
		}
	}
}

func TestDoctorTakeawaysReportsCountsAndProblemFiles(t *testing.T) {
	// Arrange
	f := newTakeawayIndexFixture(t, nil)
	ctx := context.Background()
	if _, err := f.takeaways.CreateTakeaway(ctx, newTestTakeaway(t, "demo", domain.TakeawayNegative, "Running the kiwi integration packages in parallel")); err != nil {
		t.Fatal(err)
	}

	// Act
	healthy := f.app.doctorTakeaways(ctx)
	f.takeaways.problems = []ports.RecordProblem{{Path: "projects/demo/takeaways/broken.md", Kind: ports.RecordTakeaway, Reason: "conflict markers"}}
	warned := f.app.doctorTakeaways(ctx)

	// Assert
	if healthy.Status != doctorOK || !strings.Contains(healthy.Message, "1 takeaway (0 accepted, 1 proposed)") {
		t.Fatalf("healthy check = %+v", healthy)
	}
	if warned.Status != doctorWarn || warned.Code != "takeaway-problems" || !strings.Contains(warned.Message, "1 problem file is skipped") {
		t.Fatalf("check with a problem file = %+v", warned)
	}
}
