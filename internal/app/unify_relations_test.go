package app_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/engram"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/memtest"
	"github.com/levapveeskela/lv24-brain/internal/adapters/sqliteindex"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/connectorbuild"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/migrate"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// relationRecordingStore counts relation list rewrites per record and can
// fail, cancel or run a hook on a chosen write.
type relationRecordingStore struct {
	*fsstore.Store
	mu       sync.Mutex
	writes   map[string]int
	failID   string
	cancelAt int
	cancel   context.CancelFunc
	total    int
	// beforeWrite runs before the first write, outside the lock.
	beforeWrite func()
}

func (s *relationRecordingStore) SetRecordRelations(ctx context.Context, projectID, kind, id string, relations domain.RelationList) (bool, error) {
	s.mu.Lock()
	hook := s.beforeWrite
	s.beforeWrite = nil
	s.mu.Unlock()
	if hook != nil {
		hook()
	}
	s.mu.Lock()
	s.writes[id]++
	s.total++
	if s.cancel != nil && s.total == s.cancelAt {
		s.cancel()
	}
	fail := id == s.failID
	s.mu.Unlock()
	if fail {
		return false, errors.New("disk full")
	}
	return s.Store.SetRecordRelations(ctx, projectID, kind, id, relations)
}

// fakeRelationSource is an engram-described source with fixed relations.
type fakeRelationSource struct {
	relations []ports.ForeignRelation
	absent    bool
	// cancelOnPage cancels after serving the given page (1-based).
	cancelOnPage int
	cancel       context.CancelFunc
	pages        *int
}

func (f fakeRelationSource) Descriptor() domain.SourceDescriptor { return engram.Descriptor() }
func (f fakeRelationSource) Check(context.Context) error         { return nil }
func (f fakeRelationSource) Read(context.Context, ports.ReadRequest) (ports.ReadBatch, error) {
	return ports.ReadBatch{}, nil
}

// ReadRelations pages two relations at a time so paging is exercised.
func (f fakeRelationSource) ReadRelations(_ context.Context, req ports.RelationPageRequest) (ports.RelationPage, error) {
	if f.absent {
		return ports.RelationPage{Absent: true}, nil
	}
	start := 0
	if req.Cursor != "" {
		start = int(req.Cursor[0] - '0')
	}
	end := min(start+2, len(f.relations))
	page := ports.RelationPage{Relations: f.relations[start:end]}
	if end < len(f.relations) {
		page.NextCursor = string(rune('0' + end))
	}
	if f.pages != nil {
		*f.pages++
		if *f.pages == f.cancelOnPage {
			f.cancel()
		}
	}
	return page, nil
}

type fixedLookup struct{ source ports.Source }

func (l fixedLookup) Source(_ context.Context, id string) (ports.Source, bool, error) {
	return l.source, id == "eng", nil
}

type unifyRelationsFixture struct {
	app     *app.App
	store   *relationRecordingStore
	dataDir string
	clock   time.Time
}

func newUnifyRelationsFixture(t *testing.T, projects ...string) *unifyRelationsFixture {
	return newUnifyRelationsFixtureLimits(t, config.LimitsConfig{}, projects...)
}

func newUnifyRelationsFixtureLimits(t *testing.T, limits config.LimitsConfig, projects ...string) *unifyRelationsFixture {
	t.Helper()
	ctx := context.Background()
	dataDir := t.TempDir()
	base, err := fsstore.New(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	index, err := sqliteindex.Open(filepath.Join(dataDir, "index", "brain.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = index.Close() })
	connections, err := fsstore.NewConnectionStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"p", "other"} {
		if err := base.PutProject(ctx, domain.Project{ID: id, Name: id, Kind: domain.ProjectKindOther}); err != nil {
			t.Fatal(err)
		}
	}
	storePath := filepath.Join(t.TempDir(), "engram.db")
	if err := os.WriteFile(storePath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if len(projects) == 0 {
		projects = []string{"p"}
	}
	for _, connection := range []domain.Connection{
		{ID: "eng", Provider: engram.Name, Projects: projects, Settings: map[string]string{"path": storePath}},
		{ID: "mem", Provider: "memory-jsonl", Projects: []string{"p"}, Settings: map[string]string{"path": storePath}},
	} {
		if err := connections.Create(ctx, connection); err != nil {
			t.Fatalf("create connection %s: %v", connection.ID, err)
		}
	}
	fixture := &unifyRelationsFixture{
		store: &relationRecordingStore{Store: base, writes: map[string]int{}}, dataDir: dataDir,
		clock: time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC),
	}
	cfg := config.Default()
	cfg.Mode = config.ModeLocal
	cfg.Limits = limits
	fixture.app = app.New(cfg, app.Dependencies{
		Store: fixture.store, Index: index, Connections: connections, Now: func() time.Time { return fixture.clock },
	})
	return fixture
}

// imported writes an unreviewed imported decision carrying the external id.
func (f *unifyRelationsFixture) imported(t *testing.T, project, id, externalID string) {
	t.Helper()
	source := &domain.SourceRef{ConnectionID: "eng", ExternalID: externalID}
	if strings.HasPrefix(externalID, "engram:") && !strings.HasPrefix(externalID, "engram:observations:") {
		source = &domain.SourceRef{ExternalID: externalID} // the legacy `brain migrate` form
	}
	decision := domain.Decision{
		ID: id, ProjectID: project, Title: "Imported " + id, Context: "Memory text of " + id + ".",
		Status: domain.DecisionProposed, CreatedAt: f.clock.Add(-time.Hour), Source: source,
		Provenance: domain.Provenance{Origin: domain.OriginImport, Reviewed: false, Trust: domain.TrustInferred},
	}
	if _, err := f.store.AppendDecision(context.Background(), decision); err != nil {
		t.Fatalf("AppendDecision %s: %v", id, err)
	}
}

// importedNote writes an unreviewed imported note carrying the external id;
// notes of one day share the daily notes file.
func (f *unifyRelationsFixture) importedNote(t *testing.T, id, externalID string) {
	t.Helper()
	note := domain.Note{
		ID: id, ProjectID: "p", Title: "Imported " + id, Body: "Memory text of " + id + ".",
		Source:     &domain.SourceRef{ConnectionID: "eng", ExternalID: externalID},
		Provenance: domain.Provenance{Origin: domain.OriginImport, Reviewed: false, Trust: domain.TrustInferred},
		CreatedAt:  f.clock.Add(-time.Hour), UpdatedAt: f.clock.Add(-time.Hour),
	}
	if _, err := f.store.AppendNote(context.Background(), note); err != nil {
		t.Fatalf("AppendNote %s: %v", id, err)
	}
}

// setRelations writes a relation list directly, as an earlier writer would.
func (f *unifyRelationsFixture) setRelations(t *testing.T, id string, relations ...domain.Relation) {
	t.Helper()
	if _, err := f.store.Store.SetRecordRelations(context.Background(), "p", "decision", id, relations); err != nil {
		t.Fatalf("SetRecordRelations %s: %v", id, err)
	}
}

func (f *unifyRelationsFixture) runOpts(t *testing.T, ctx context.Context, source ports.Source, opts app.UnifyRelationsOptions) (app.UnifyRelationsResult, error) {
	t.Helper()
	opts.ConnectionID, opts.Sources = "eng", fixedLookup{source: source}
	opts.MemoryProviders = connectorbuild.Builtin().ProvidersEmitting(domain.ItemMemory)
	return f.app.UnifyRelations(ctx, opts)
}

func (f *unifyRelationsFixture) run(t *testing.T, ctx context.Context, source ports.Source, dryRun bool) app.UnifyRelationsResult {
	t.Helper()
	result, err := f.runOpts(t, ctx, source, app.UnifyRelationsOptions{DryRun: dryRun})
	if err != nil {
		t.Fatalf("UnifyRelations: %v", err)
	}
	return result
}

func (f *unifyRelationsFixture) relations(t *testing.T, project, id string) domain.RelationList {
	t.Helper()
	record, err := f.app.GetRecord(context.Background(), project, id)
	if err != nil {
		t.Fatalf("GetRecord %s: %v", id, err)
	}
	return record.Relations()
}

var relationTime = time.Date(2026, 11, 20, 8, 30, 0, 0, time.UTC)

// foreign builds a relation the way the engram source maps it: the verb and
// the judge go through the shared migrate functions.
func foreign(id, from, to, verb, status string) ports.ForeignRelation {
	kind, _ := migrate.MapEngramRelation(verb)
	return ports.ForeignRelation{
		ID: id, SourceExternalID: "engram:observations:" + from, TargetExternalID: "engram:observations:" + to,
		Verb: verb, Kind: kind, JudgmentStatus: status, JudgedBy: migrate.EngramVerdictBy("agent"),
		Reason: "reason " + id, Confidence: 0.8, CreatedAt: relationTime.Add(-time.Hour), UpdatedAt: relationTime,
	}
}

// candidate is an unjudged relates_to candidate as candidate detection writes it.
func candidate(target string) domain.Relation {
	return domain.Relation{Target: target, Relation: domain.RelationRelatesTo, Status: domain.RelationPending, Reason: "similar text"}
}

func seedRecords(t *testing.T, f *unifyRelationsFixture) {
	t.Helper()
	for _, id := range []string{"a", "b", "c", "d"} {
		f.imported(t, "p", "decision-"+id, "engram:observations:"+id)
	}
	f.imported(t, "p", "decision-x", "engram:x")
	f.imported(t, "other", "decision-o", "engram:observations:o")
}

func TestUnifyRelationsMapsEveryRow(t *testing.T) {
	// Arrange
	f := newUnifyRelationsFixture(t)
	seedRecords(t, f)
	superseded := foreign("r6", "a", "d", "not_conflict", "judged")
	superseded.Superseded = true
	secret := foreign("r1", "a", "b", "related", "judged")
	secret.Reason = "token " + memtest.FakeToken + " from someone@example.com"
	secret.JudgedBy = migrate.EngramVerdictBy("human")
	noReason := foreign("r13", "d", "x", "scoped", "judged")
	noReason.Reason = ""
	source := fakeRelationSource{relations: []ports.ForeignRelation{
		secret,
		foreign("r2", "a", "c", "compatible", "pending"),
		foreign("r3", "b", "c", "supersedes", "judged"),
		foreign("r4", "c", "a", "pending", "pending"),
		foreign("r5", "c", "b", "scoped", "orphaned"),
		superseded,
		foreign("r7", "c", "d", "weird", "judged"),
		foreign("r8", "d", "a", "compatible", "ignored"),
		foreign("r9", "a", "missing", "related", "judged"),
		foreign("r10", "c", "d", "conflicts_with", "judged"),
		foreign("r11", "a", "a", "related", "judged"),
		foreign("r12", "a", "o", "scoped", "judged"),
		noReason,
	}}

	// Act
	result := f.run(t, context.Background(), source, false)

	// Assert
	want := app.UnifyRelationsResult{
		ConnectionID: "eng", ProjectID: "p", Read: 13, Written: 5, Unresolved: 2, SkippedUnjudged: 2,
		SkippedOrphaned: 1, SkippedSuperseded: 1, SkippedUnknownVerb: 1, RejectedInvalid: 1, RecordsChanged: 4,
		WrittenByVerb: map[string]int{"relates_to": 1, "compatible": 1, "supersedes": 1, "conflicts_with": 1, "scoped": 1},
	}
	if !reflect.DeepEqual(result, want) {
		t.Fatalf("result =\n%+v\nwant\n%+v", result, want)
	}
	a := f.relations(t, "p", "decision-a")
	related, ok := a.Find("decision-b", domain.RelationRelatesTo)
	if !ok || related.Status != domain.RelationAccepted || related.VerdictBy != domain.VerdictByHuman ||
		!related.JudgedAt.Equal(relationTime) || related.Confidence != 0.8 {
		t.Fatalf("relates_to = %+v (found %v)", related, ok)
	}
	if strings.Contains(related.Reason, memtest.FakeToken) || strings.Contains(related.Reason, "someone@example.com") {
		t.Fatalf("reason was not redacted: %q", related.Reason)
	}
	if pending, ok := a.Find("decision-c", domain.RelationCompatible); !ok || pending.Status != domain.RelationPending || pending.VerdictBy != "" {
		t.Fatalf("pending compatible = %+v (found %v)", pending, ok)
	}
	if supersedes, ok := f.relations(t, "p", "decision-b").Find("decision-c", domain.RelationSupersedes); !ok || supersedes.Status != domain.RelationPending {
		t.Fatalf("supersedes = %+v (found %v), want pending", supersedes, ok)
	}
	if conflict, ok := f.relations(t, "p", "decision-c").Find("decision-d", domain.RelationConflictsWith); !ok || conflict.VerdictBy != domain.VerdictByAgent {
		t.Fatalf("conflicts_with = %+v (found %v), want an agent verdict", conflict, ok)
	}
	legacy, ok := f.relations(t, "p", "decision-d").Find("decision-x", domain.RelationScoped)
	if !ok || legacy.Status != domain.RelationAccepted || legacy.Reason != app.ImportedRelationNoReason {
		t.Fatalf("legacy-id relation = %+v (found %v), want the fixed reason", legacy, ok)
	}
	views, err := f.app.Relations(context.Background(), app.RelationListOptions{ProjectID: "p", ID: "decision-c"})
	if err != nil || len(views) != 1 || views[0].Relation.Relation != domain.RelationConflictsWith {
		t.Fatalf("indexed relations of c = %+v, %v", views, err)
	}
}

// TestUnifyRelationsWritesOnlyValuesEveryEngineReads pins what the command
// can write. Compatibility rule: data repositories are git-synced between
// engines of different versions and every engine validates each relation
// entry on read, so an unknown verb, status or verdict_by hides the record
// (and breaks a whole daily notes file) on an older engine. Every value below
// validates on engine 0.18.0 and later; widen the lists only together with
// docs/schema-compat.md.
func TestUnifyRelationsWritesOnlyValuesEveryEngineReads(t *testing.T) {
	// Arrange
	pinnedVerbs := []domain.RelationKind{"relates_to", "compatible", "scoped", "supersedes", "conflicts_with", "not_conflict"}
	pinnedStatuses := []domain.RelationStatus{"accepted", "pending"}
	pinnedJudges := map[domain.VerdictBy]bool{"": true, "human": true, "agent": true}
	if !reflect.DeepEqual(app.ImportedRelationVerbs, pinnedVerbs) || !reflect.DeepEqual(app.ImportedRelationStatuses, pinnedStatuses) {
		t.Fatalf("written values = %v %v, pinned %v %v", app.ImportedRelationVerbs, app.ImportedRelationStatuses, pinnedVerbs, pinnedStatuses)
	}
	f := newUnifyRelationsFixture(t)
	ends := []string{"a", "b", "c", "d", "e", "f", "g", "h"}
	for _, id := range ends {
		f.imported(t, "p", "decision-"+id, "engram:observations:"+id)
	}
	verbs := []string{"related", "relates_to", "compatible", "scoped", "conflicts_with", "conflicts", "supersedes", "not_conflict", "pending", "depends_on", ""}
	statuses := []string{"judged", "pending", "orphaned", "ignored", ""}
	kinds := []string{"human", "user", "agent", "", "system"}
	var relations []ports.ForeignRelation
	n := 0
	for _, verb := range verbs {
		for _, status := range statuses {
			for _, kind := range kinds {
				from, to := ends[n%len(ends)], ends[(n/len(ends)+1+n)%len(ends)]
				relation := foreign("r", from, to, verb, status)
				relation.JudgedBy = migrate.EngramVerdictBy(kind)
				relations = append(relations, relation)
				n++
			}
		}
	}

	// Act
	f.run(t, context.Background(), fakeRelationSource{relations: relations}, false)

	// Assert
	allowed := func(kind domain.RelationKind, status domain.RelationStatus) bool {
		okVerb, okStatus := false, false
		for _, v := range pinnedVerbs {
			okVerb = okVerb || v == kind
		}
		for _, s := range pinnedStatuses {
			okStatus = okStatus || s == status
		}
		return okVerb && okStatus
	}
	written := 0
	for _, id := range ends {
		for _, relation := range f.relations(t, "p", "decision-"+id) {
			written++
			if !allowed(relation.Relation, relation.Status) || !pinnedJudges[relation.VerdictBy] {
				t.Errorf("decision-%s writes %+v, outside the pinned set", id, relation)
			}
			if relation.Status == domain.RelationAccepted && relation.Reason == "" {
				t.Errorf("decision-%s has an accepted relation without a reason", id)
			}
		}
	}
	if written == 0 {
		t.Fatal("nothing was written; the test exercises nothing")
	}
}

func TestUnifyRelationsKeepsExistingAndIsIdempotent(t *testing.T) {
	// Arrange
	f := newUnifyRelationsFixture(t)
	seedRecords(t, f)
	ctx := context.Background()
	if _, err := f.app.JudgeRelation(ctx, app.JudgeOptions{
		ProjectID: "p", From: "decision-a", To: "decision-b", Verdict: domain.RelationConflictsWith, Reason: "a person decided",
	}); err != nil {
		t.Fatal(err)
	}
	human := f.relations(t, "p", "decision-a")
	source := fakeRelationSource{relations: []ports.ForeignRelation{
		foreign("r1", "a", "b", "related", "judged"),
		foreign("r2", "a", "c", "compatible", "judged"),
		foreign("r3", "a", "d", "scoped", "judged"),
		foreign("r4", "a", "c", "scoped", "judged"),
	}}
	writesBefore := f.store.total

	// Act
	first := f.run(t, ctx, source, false)
	second := f.run(t, ctx, source, false)

	// Assert
	if first.Written != 2 || first.KeptExisting != 2 || first.RecordsChanged != 1 {
		t.Fatalf("first run = %+v", first)
	}
	if f.store.writes["decision-a"] != 2 || f.store.total-writesBefore != 1 {
		t.Fatalf("relation list rewrites = %v (total %d), want one rewrite of decision-a", f.store.writes, f.store.total-writesBefore)
	}
	if kept, _ := f.relations(t, "p", "decision-a").Find("decision-b", domain.RelationConflictsWith); kept.VerdictBy != domain.VerdictByHuman ||
		kept.Reason != "a person decided" || len(f.relations(t, "p", "decision-a").ForTarget("decision-b")) != 1 {
		t.Fatalf("the human verdict changed: before %+v, after %+v", human, f.relations(t, "p", "decision-a"))
	}
	if second.Written != 0 || second.Already != 2 || second.KeptExisting != 2 || second.RecordsChanged != 0 || f.store.total-writesBefore != 1 {
		t.Fatalf("second run = %+v, writes %d", second, f.store.total-writesBefore)
	}
}

func TestUnifyRelationsReplacesUnjudgedCandidate(t *testing.T) {
	// Arrange
	f := newUnifyRelationsFixture(t)
	seedRecords(t, f)
	f.setRelations(t, "decision-a", candidate("decision-b"))
	source := fakeRelationSource{relations: []ports.ForeignRelation{foreign("r1", "a", "b", "compatible", "judged")}}

	// Act
	first := f.run(t, context.Background(), source, false)
	second := f.run(t, context.Background(), source, false)

	// Assert
	list := f.relations(t, "p", "decision-a").ForTarget("decision-b")
	if first.ReplacedPending != 1 || first.Written != 0 || first.RecordsChanged != 1 ||
		len(list) != 1 || list[0].Relation != domain.RelationCompatible || list[0].Status != domain.RelationAccepted {
		t.Fatalf("first run = %+v, pair = %+v", first, list)
	}
	if second.Already != 1 || second.ReplacedPending != 0 || second.RecordsChanged != 0 {
		t.Fatalf("second run = %+v", second)
	}
}

func TestUnifyRelationsRemovesReverseCandidate(t *testing.T) {
	// Arrange
	f := newUnifyRelationsFixture(t)
	seedRecords(t, f)
	f.setRelations(t, "decision-b", candidate("decision-a"))
	f.setRelations(t, "decision-d", candidate("decision-c"))
	source := fakeRelationSource{relations: []ports.ForeignRelation{
		foreign("r1", "a", "b", "scoped", "judged"),
		foreign("r2", "c", "d", "supersedes", "judged"), // directed and pending: the reverse stays
	}}
	writesBefore := f.store.total

	// Act
	result := f.run(t, context.Background(), source, false)
	again := f.run(t, context.Background(), source, false)

	// Assert
	if result.Written != 2 || result.ReplacedPending != 1 || result.RecordsChanged != 3 {
		t.Fatalf("result = %+v", result)
	}
	if left := f.relations(t, "p", "decision-b"); len(left) != 0 {
		t.Fatalf("reverse candidate kept: %+v", left)
	}
	if len(f.relations(t, "p", "decision-d").ForTarget("decision-c")) != 1 {
		t.Fatal("the reverse candidate of a directed verb was removed")
	}
	for id, count := range f.store.writes {
		if count > 1 {
			t.Fatalf("record %s rewritten %d times", id, count)
		}
	}
	if again.Already != 2 || again.ReplacedPending != 0 || f.store.total-writesBefore != 3 {
		t.Fatalf("second run = %+v, writes %d", again, f.store.total-writesBefore)
	}
}

func TestUnifyRelationsNeverReplacesJudgedOrRejected(t *testing.T) {
	// Arrange
	f := newUnifyRelationsFixture(t)
	seedRecords(t, f)
	judged := domain.Relation{Target: "decision-b", Relation: domain.RelationRelatesTo, Status: domain.RelationAccepted,
		Reason: "a person linked them", JudgedAt: relationTime, VerdictBy: domain.VerdictByHuman}
	rejected := domain.Relation{Target: "decision-c", Relation: domain.RelationRelatesTo, Status: domain.RelationRejected,
		Reason: "not related", JudgedAt: relationTime, VerdictBy: domain.VerdictByAgent}
	f.setRelations(t, "decision-a", judged, rejected)
	f.setRelations(t, "decision-c", candidate("decision-d"))
	before := f.relations(t, "p", "decision-a")
	source := fakeRelationSource{relations: []ports.ForeignRelation{
		foreign("r1", "a", "b", "compatible", "judged"),
		foreign("r2", "a", "c", "compatible", "judged"),
		foreign("r3", "c", "d", "compatible", "pending"), // a pending import never replaces
		foreign("r4", "c", "d", "related", "pending"),
	}}

	// Act
	result := f.run(t, context.Background(), source, false)

	// Assert
	if result.KeptExisting != 3 || result.Already != 1 || result.ReplacedPending != 0 || result.RecordsChanged != 0 {
		t.Fatalf("result = %+v", result)
	}
	if after := f.relations(t, "p", "decision-a"); !reflect.DeepEqual(after, before) {
		t.Fatalf("judged relations changed: %+v -> %+v", before, after)
	}
}

func TestUnifyRelationsNewestJudgmentWinsAPair(t *testing.T) {
	// Arrange
	f := newUnifyRelationsFixture(t)
	seedRecords(t, f)
	older := foreign("r1", "a", "b", "compatible", "judged")
	older.UpdatedAt = relationTime.Add(-48 * time.Hour)
	newer := foreign("r2", "a", "b", "scoped", "judged")
	pending := foreign("r0", "a", "b", "related", "pending")
	pending.UpdatedAt = relationTime.Add(time.Hour)

	// Act
	result := f.run(t, context.Background(), fakeRelationSource{relations: []ports.ForeignRelation{older, pending, newer}}, false)

	// Assert
	list := f.relations(t, "p", "decision-a").ForTarget("decision-b")
	if result.Written != 1 || result.KeptExisting != 2 || len(list) != 1 || list[0].Relation != domain.RelationScoped {
		t.Fatalf("result = %+v, relations = %+v", result, list)
	}
}

func TestUnifyRelationsSupersedesCycleStaysPending(t *testing.T) {
	// Arrange
	f := newUnifyRelationsFixture(t)
	seedRecords(t, f)
	source := fakeRelationSource{relations: []ports.ForeignRelation{
		foreign("r1", "a", "b", "supersedes", "judged"),
		foreign("r2", "b", "a", "supersedes", "judged"),
	}}

	// Act
	result := f.run(t, context.Background(), source, false)

	// Assert: a pending supersede claims nothing, so it cannot close a cycle;
	// a person resolves the pair with brain relation judge.
	if result.Written != 2 {
		t.Fatalf("result = %+v", result)
	}
	_, err := f.app.JudgeRelation(context.Background(), app.JudgeOptions{ProjectID: "p", From: "decision-a", To: "decision-b", Verdict: domain.RelationSupersedes, Reason: "confirmed"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.app.JudgeRelation(context.Background(), app.JudgeOptions{ProjectID: "p", From: "decision-b", To: "decision-a", Verdict: domain.RelationSupersedes, Reason: "confirmed"})
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("confirming both directions = %v, want a cycle refusal", err)
	}
}

func TestUnifyRelationsDryRunWritesNothing(t *testing.T) {
	// Arrange
	f := newUnifyRelationsFixture(t)
	seedRecords(t, f)
	f.setRelations(t, "decision-c", candidate("decision-a"))
	f.setRelations(t, "decision-b", candidate("decision-d"))
	source := fakeRelationSource{relations: []ports.ForeignRelation{
		foreign("r1", "a", "c", "related", "judged"),
		foreign("r2", "b", "d", "scoped", "judged"),
		foreign("r3", "c", "d", "scoped", "pending"),
		foreign("r4", "a", "missing", "scoped", "judged"),
	}}
	before := treeDigest(t, f.dataDir)
	writes := f.store.total

	// Act
	preview := f.run(t, context.Background(), source, true)

	// Assert
	if after := treeDigest(t, f.dataDir); after != before {
		t.Fatal("a dry run changed the data directory")
	}
	if f.store.total != writes {
		t.Fatalf("a dry run rewrote %d relation lists", f.store.total-writes)
	}
	if preview.ReplacedPending != 2 {
		t.Fatalf("preview = %+v, want two replaced candidates", preview)
	}
	real := f.run(t, context.Background(), source, false)
	preview.DryRun = false
	if !reflect.DeepEqual(preview, real) {
		t.Fatalf("preview %+v differs from the run %+v", preview, real)
	}
}

func TestUnifyRelationsLeavesQuarantineAlone(t *testing.T) {
	// Arrange
	f := newUnifyRelationsFixture(t)
	seedRecords(t, f)
	before, err := f.app.GetRecord(context.Background(), "p", "decision-a")
	if err != nil {
		t.Fatal(err)
	}

	// Act
	f.run(t, context.Background(), fakeRelationSource{relations: []ports.ForeignRelation{foreign("r1", "a", "b", "related", "judged")}}, false)

	// Assert
	after, err := f.app.GetRecord(context.Background(), "p", "decision-a")
	if err != nil {
		t.Fatal(err)
	}
	if after.Decision.Provenance != before.Decision.Provenance || after.Decision.Provenance.Reviewed {
		t.Fatalf("provenance changed: %+v -> %+v", before.Decision.Provenance, after.Decision.Provenance)
	}
	if after.Decision.Context != before.Decision.Context || after.Decision.Title != before.Decision.Title ||
		after.Decision.Status != before.Decision.Status || !reflect.DeepEqual(after.Decision.Validity, before.Decision.Validity) {
		t.Fatal("record text, status or validity changed")
	}
}

func TestUnifyRelationsWritesNoteOwners(t *testing.T) {
	// Arrange: two notes of one day share the daily notes file.
	f := newUnifyRelationsFixture(t)
	seedRecords(t, f)
	f.importedNote(t, "note-2026-12-07-alpha", "engram:observations:n1")
	f.importedNote(t, "note-2026-12-07-beta", "engram:observations:n2")
	source := fakeRelationSource{relations: []ports.ForeignRelation{
		foreign("r1", "n1", "n2", "related", "judged"),
		foreign("r2", "n2", "a", "supersedes", "judged"),
	}}

	// Act
	result := f.run(t, context.Background(), source, false)

	// Assert: read the daily file back through a fresh store.
	if result.Written != 2 || result.Failed != 0 || result.RecordsChanged != 2 {
		t.Fatalf("result = %+v", result)
	}
	fresh, err := fsstore.New(f.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	notes, err := fresh.ListNotes(context.Background(), "p")
	if err != nil || len(notes) != 2 {
		t.Fatalf("ListNotes = %d notes, %v", len(notes), err)
	}
	got := map[string]domain.RelationList{}
	for _, note := range notes {
		got[note.ID] = note.Relations
		if note.Body != "Memory text of "+note.ID+"." || note.Provenance.Reviewed {
			t.Fatalf("note %s changed: %+v", note.ID, note)
		}
	}
	if related, ok := got["note-2026-12-07-alpha"].Find("note-2026-12-07-beta", domain.RelationRelatesTo); !ok || related.Status != domain.RelationAccepted {
		t.Fatalf("alpha relations = %+v", got["note-2026-12-07-alpha"])
	}
	if supersedes, ok := got["note-2026-12-07-beta"].Find("decision-a", domain.RelationSupersedes); !ok || supersedes.Status != domain.RelationPending {
		t.Fatalf("beta relations = %+v", got["note-2026-12-07-beta"])
	}
}

func TestUnifyRelationsFailsRecordChangedSincePlanning(t *testing.T) {
	// Arrange: when decision-a is written, another writer changes decision-b.
	f := newUnifyRelationsFixture(t)
	seedRecords(t, f)
	f.store.beforeWrite = func() { f.setRelations(t, "decision-b", candidate("decision-d")) }
	source := fakeRelationSource{relations: []ports.ForeignRelation{
		foreign("r1", "a", "c", "scoped", "judged"),
		foreign("r2", "b", "c", "scoped", "judged"),
	}}

	// Act
	result := f.run(t, context.Background(), source, false)
	rerun := f.run(t, context.Background(), source, false)

	// Assert
	if result.Written != 1 || result.Failed != 1 || !reflect.DeepEqual(result.FailedRecords, []string{"decision-b"}) {
		t.Fatalf("result = %+v", result)
	}
	if len(f.relations(t, "p", "decision-b").ForTarget("decision-d")) != 1 {
		t.Fatal("the other writer's relation was lost")
	}
	if rerun.Written != 1 || rerun.Already != 1 || rerun.Failed != 0 {
		t.Fatalf("rerun = %+v", rerun)
	}
}

func TestUnifyRelationsProtectedProject(t *testing.T) {
	f := newUnifyRelationsFixtureLimits(t, config.LimitsConfig{ProtectedProjects: []string{"p"}})
	seedRecords(t, f)
	source := fakeRelationSource{relations: []ports.ForeignRelation{foreign("r1", "a", "b", "related", "judged")}}
	for _, dryRun := range []bool{true, false} {
		_, err := f.runOpts(t, context.Background(), source, app.UnifyRelationsOptions{DryRun: dryRun})
		var protected *domain.ProtectedError
		if !errors.As(err, &protected) {
			t.Fatalf("dry run %v: err = %v, want a protected-project refusal", dryRun, err)
		}
	}
	result, err := f.runOpts(t, context.Background(), source, app.UnifyRelationsOptions{AllowProtected: true})
	if err != nil || result.Written != 1 {
		t.Fatalf("--allow-protected: %+v, %v", result, err)
	}
}

func TestUnifyRelationsInterruptAndResume(t *testing.T) {
	// Arrange
	f := newUnifyRelationsFixture(t)
	seedRecords(t, f)
	source := fakeRelationSource{relations: []ports.ForeignRelation{
		foreign("r1", "a", "b", "related", "judged"),
		foreign("r2", "b", "c", "related", "judged"),
		foreign("r3", "c", "d", "related", "judged"),
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.store.cancel, f.store.cancelAt = cancel, 1

	// Act
	interrupted := f.run(t, ctx, source, false)
	f.store.cancel = nil
	resumed := f.run(t, context.Background(), source, false)

	// Assert
	if !interrupted.Interrupted || interrupted.Written != 1 || interrupted.Remaining != 2 {
		t.Fatalf("interrupted run = %+v", interrupted)
	}
	if resumed.Interrupted || resumed.Written != 2 || resumed.Already != 1 {
		t.Fatalf("resumed run = %+v", resumed)
	}
}

func TestUnifyRelationsInterruptWhileReading(t *testing.T) {
	// Arrange: the cancel arrives after the first page of the store.
	f := newUnifyRelationsFixture(t)
	seedRecords(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pages := 0
	source := fakeRelationSource{relations: []ports.ForeignRelation{
		foreign("r1", "a", "b", "related", "judged"),
		foreign("r2", "b", "c", "related", "judged"),
		foreign("r3", "c", "d", "related", "judged"),
	}, cancelOnPage: 1, cancel: cancel, pages: &pages}

	// Act
	result := f.run(t, ctx, source, false)

	// Assert: nothing is planned yet, so nothing remains and nothing is written.
	if !result.Interrupted || result.Read != 2 || result.Remaining != 0 || result.Written != 0 || f.store.total != 0 {
		t.Fatalf("result = %+v, writes %d", result, f.store.total)
	}
}

func TestUnifyRelationsCountsFailedWrites(t *testing.T) {
	// Arrange
	f := newUnifyRelationsFixture(t)
	seedRecords(t, f)
	f.store.failID = "decision-b"
	source := fakeRelationSource{relations: []ports.ForeignRelation{
		foreign("r1", "a", "b", "related", "judged"),
		foreign("r2", "b", "c", "related", "judged"),
		foreign("r3", "b", "d", "scoped", "judged"),
	}}

	// Act
	result := f.run(t, context.Background(), source, false)

	// Assert
	if result.Failed != 2 || result.Written != 1 || !reflect.DeepEqual(result.FailedRecords, []string{"decision-b"}) {
		t.Fatalf("result = %+v", result)
	}
}

func TestUnifyRelationsStoreWithoutRelations(t *testing.T) {
	f := newUnifyRelationsFixture(t)
	seedRecords(t, f)
	result := f.run(t, context.Background(), fakeRelationSource{absent: true}, false)
	if !result.NoRelations || result.Read != 0 || f.store.total != 0 {
		t.Fatalf("result = %+v", result)
	}
}

func TestUnifyRelationsUsageErrors(t *testing.T) {
	f := newUnifyRelationsFixture(t, "p", "other")
	providers := connectorbuild.Builtin().ProvidersEmitting(domain.ItemMemory)
	withRelations := fixedLookup{source: fakeRelationSource{}}
	for name, opts := range map[string]app.UnifyRelationsOptions{
		"no source":           {Sources: withRelations},
		"unknown connection":  {ConnectionID: "nope", Sources: withRelations},
		"two mapped projects": {ConnectionID: "eng", Sources: withRelations},
		"unknown project":     {ConnectionID: "eng", ProjectID: "nope", Sources: withRelations},
		"no lookup":           {ConnectionID: "eng", ProjectID: "p"},
		"no relation source":  {ConnectionID: "eng", ProjectID: "p", Sources: fixedLookup{source: readOnlySource{Source: fakeRelationSource{}}}},
	} {
		opts.MemoryProviders = providers
		if _, err := f.app.UnifyRelations(context.Background(), opts); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: err = %v, want a validation error", name, err)
		}
	}
}
