package postgres

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Migrations 0017-0019 (relations, takeaways, proposals) and their store
// functions (S4 §8). Synthetic ids and text only.

func TestMigrations17To19UpgradeSchema16(t *testing.T) {
	// Arrange: a schema-16 database.
	store := newEmptyTestStore(t)
	ctx := testContext(t)
	migrateThrough(t, store, 16)
	// Act
	result, err := store.Migrate(ctx)
	// Assert
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if len(result.Applied) != 3 || result.Applied[0] != 17 || result.Applied[2] != 19 || result.Version != SchemaVersion || SchemaVersion != 19 {
		t.Fatalf("migration result = %+v, want 17..19 applied", result)
	}
	var indexes int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM pg_indexes WHERE schemaname = current_schema()
		AND indexname IN ('relations_pair_idx', 'relations_project_idx', 'relations_target_idx', 'takeaways_project_idx',
		'takeaways_status_idx', 'takeaways_owner_idx', 'takeaways_search_tsv_idx', 'takeaways_idempotency_idx', 'proposals_owner_project_idx')`).Scan(&indexes); err != nil || indexes != 9 {
		t.Fatalf("indexes = %d, %v", indexes, err)
	}
	for name, statement := range map[string]string{
		"relation status": `INSERT INTO relations (project_id, from_kind, from_id, to_kind, to_id, type, status, created_at, updated_at)
			VALUES ('p', 'note', 'a', 'note', 'b', 'relates_to', 'maybe', now(), now())`,
		"relation kind": `INSERT INTO relations (project_id, from_kind, from_id, to_kind, to_id, type, status, created_at, updated_at)
			VALUES ('p', 'idea', 'a', 'note', 'b', 'relates_to', 'pending', now(), now())`,
		"takeaway visibility": `INSERT INTO takeaways (id, scope, polarity, status, origin, data, created_by, visibility, created_at, updated_at)
			VALUES ('t', 'global', 'positive', 'proposed', 'human', '{}', 'u', 'public', now(), now())`,
		"orphan vote": `INSERT INTO takeaway_votes (takeaway_id, user_id, helpful, at) VALUES ('missing', 'u', true, now())`,
		"proposal status": `INSERT INTO proposals (created_by, id, project_id, kind, status, data, created_at, updated_at)
			VALUES ('u', 'p1', 'p', 'note', 'open', '{}', now(), now())`,
		"proposal kind": `INSERT INTO proposals (created_by, id, project_id, kind, status, data, created_at, updated_at)
			VALUES ('u', 'p2', 'p', 'memo', 'pending', '{}', now(), now())`,
		"relation verb": `INSERT INTO relations (project_id, from_kind, from_id, to_kind, to_id, type, status, created_at, updated_at)
			VALUES ('p', 'note', 'a', 'note', 'b', 'likes', 'pending', now(), now())`,
		"takeaway scope": `INSERT INTO takeaways (id, scope, polarity, status, origin, data, created_by, visibility, created_at, updated_at)
			VALUES ('t2', 'team', 'positive', 'proposed', 'human', '{}', 'u', 'private', now(), now())`,
		"takeaway polarity": `INSERT INTO takeaways (id, scope, polarity, status, origin, data, created_by, visibility, created_at, updated_at)
			VALUES ('t3', 'global', 'neutral', 'proposed', 'human', '{}', 'u', 'private', now(), now())`,
		"takeaway origin": `INSERT INTO takeaways (id, scope, polarity, status, origin, data, created_by, visibility, created_at, updated_at)
			VALUES ('t4', 'global', 'positive', 'proposed', 'robot', '{}', 'u', 'private', now(), now())`,
	} {
		if _, err := store.pool.Exec(ctx, statement); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	again, err := store.Migrate(ctx)
	if err != nil || len(again.Applied) != 0 {
		t.Fatalf("second Migrate = %+v, %v", again, err)
	}
	assertProgramEnumChecks(t, store)
}

// assertProgramEnumChecks compares the values of every enum CHECK of the
// program tables with the domain lists, so neither side drifts.
func assertProgramEnumChecks(t *testing.T, store *Store) {
	t.Helper()
	ctx := testContext(t)
	want := map[string][]string{
		"relations_type_check":       stringsOf(domain.RelationKinds()),
		"relations_status_check":     {string(domain.RelationPending), string(domain.RelationAccepted), string(domain.RelationRejected)},
		"takeaways_scope_check":      stringsOf(domain.TakeawayScopes()),
		"takeaways_polarity_check":   stringsOf(domain.TakeawayPolarities()),
		"takeaways_origin_check":     stringsOf(domain.TakeawayOrigins()),
		"takeaways_status_check":     {string(domain.TakeawayProposed), string(domain.TakeawayAccepted), string(domain.TakeawayRejected), string(domain.TakeawayRetired)},
		"takeaways_visibility_check": []string{string(domain.VisibilityPrivate), string(domain.VisibilityProject), string(domain.VisibilityOrg)},
		"proposals_kind_check":       stringsOf(domain.ProposalKinds()),
		"proposals_status_check":     {string(domain.ProposalPending), string(domain.ProposalStale), string(domain.ProposalPromoted), string(domain.ProposalDismissed)},
	}
	quoted := regexp.MustCompile(`'([^']*)'`)
	for name, values := range want {
		var definition string
		if err := store.pool.QueryRow(ctx, `SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname = $1`, name).Scan(&definition); err != nil {
			t.Errorf("constraint %s: %v", name, err)
			continue
		}
		var got []string
		for _, match := range quoted.FindAllStringSubmatch(definition, -1) {
			got = append(got, match[1])
		}
		slices.Sort(got)
		expected := slices.Clone(values)
		slices.Sort(expected)
		if !slices.Equal(got, expected) {
			t.Errorf("constraint %s values = %v, domain = %v", name, got, expected)
		}
	}
}

// programNote creates a note of owner with visibility in project p1.
func programNote(t *testing.T, store *Store, ctx context.Context, owner string, visibility domain.Visibility, title string) string {
	t.Helper()
	ctx = ports.WithWriteVisibility(ports.WithActorID(ctx, owner), visibility)
	record, _, err := store.CreateNote(ctx, domain.Note{ProjectID: "p1", Title: title, Body: "b"})
	if err != nil {
		t.Fatalf("create note: %v", err)
	}
	return record.ID
}

func TestRelationsOnPostgresHideUnseenEnds(t *testing.T) {
	// Arrange: u1's project note links to u2's private note and to u1's own.
	store := newTestStore(t)
	ctx := testContext(t)
	if _, _, err := store.CreateProject(ctx, domain.Project{ID: "p1", Name: "P1", Kind: domain.ProjectKindApp}); err != nil {
		t.Fatal(err)
	}
	source := programNote(t, store, ctx, "u1", domain.VisibilityProject, "source")
	hidden := programNote(t, store, ctx, "u2", domain.VisibilityPrivate, "hidden")
	own := programNote(t, store, ctx, "u1", domain.VisibilityProject, "own")
	system := ports.WithActorID(ports.WithRecordReader(ctx, domain.SystemReader()), "u2")
	refs, err := store.LookupRecords(system, "p1", []string{source})
	if err != nil || len(refs) != 1 {
		t.Fatalf("lookup = %+v, %v", refs, err)
	}
	relations := []ports.ServerRelation{
		{ToKind: "note", ToID: hidden, Relation: domain.RelationRelatesTo, Status: domain.RelationPending},
		{ToKind: "note", ToID: own, Relation: domain.RelationDependsOn, Status: domain.RelationAccepted, VerdictBy: "human",
			JudgedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)},
	}
	if err := store.ReplaceRelations(system, refs[source], nil, relations); err != nil {
		t.Fatalf("replace: %v", err)
	}
	u1 := ports.WithRecordReader(ctx, domain.RecordReader{UserID: "u1", OwnPrivate: true})
	// Act
	listed, err := store.ListRelations(u1, ports.ServerRelationFilter{ProjectID: "p1", Limit: 10})
	all, allErr := store.ListRelations(system, ports.ServerRelationFilter{ProjectID: "p1", Limit: 10})
	seen, lookupErr := store.LookupRecords(u1, "p1", []string{hidden, own})
	// Assert
	if err != nil || len(listed) != 1 || listed[0].ToID != own || listed[0].Status != domain.RelationAccepted || listed[0].VerdictBy != "human" {
		t.Fatalf("u1 relations = %+v, %v", listed, err)
	}
	if allErr != nil || len(all) != 2 {
		t.Fatalf("system relations = %+v, %v", all, allErr)
	}
	var hiddenID int64
	for _, relation := range all {
		if relation.ToID == hidden {
			hiddenID = relation.ID
		}
	}
	if _, err := store.GetRelation(u1, hiddenID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("get hidden relation = %v, want ErrNotFound", err)
	}
	if lookupErr != nil || len(seen) != 1 || seen[own].ID != own {
		t.Fatalf("u1 lookup = %+v, %v", seen, lookupErr)
	}
	// Replacing the visible targets keeps the hidden relation and the id.
	if err := store.ReplaceRelations(system, refs[source], []string{own}, []ports.ServerRelation{
		{ToKind: "note", ToID: own, Relation: domain.RelationDependsOn, Status: domain.RelationRejected},
	}); err != nil {
		t.Fatal(err)
	}
	after, err := store.ListRelations(system, ports.ServerRelationFilter{ProjectID: "p1", TargetID: own, Limit: 10})
	if err != nil || len(after) != 1 || after[0].Status != domain.RelationRejected || after[0].ID != listed[0].ID {
		t.Fatalf("after replace = %+v, %v", after, err)
	}
	if kept, err := store.GetRelation(system, hiddenID); err != nil || kept.ToID != hidden {
		t.Fatalf("hidden relation after replace = %+v, %v", kept, err)
	}
}

func pgTakeaway(t *testing.T, projectID, recommendation string) domain.Takeaway {
	t.Helper()
	scope := domain.TakeawayScopeProject
	if projectID == "" {
		scope = domain.TakeawayScopeGlobal
	}
	takeaway, err := domain.NewTakeaway(domain.TakeawayDraft{
		ProjectID: projectID, Polarity: domain.TakeawayPositive, Category: domain.TakeawayTooling, Scope: scope,
		Trigger: "When the store runs", Recommendation: recommendation, Confidence: 0.7, Origin: domain.TakeawayOriginHuman,
		Evidence: []domain.TakeawayEvidence{{Kind: domain.TakeawayEvidenceCommit, ID: "0123456789abcdef0123456789abcdef01234567"}},
	}, time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	return takeaway
}

func TestTakeawaysOnPostgres(t *testing.T) {
	// Arrange
	store := newTestStore(t)
	ctx := testContext(t)
	if _, _, err := store.CreateProject(ctx, domain.Project{ID: "p1", Name: "P1", Kind: domain.ProjectKindApp}); err != nil {
		t.Fatal(err)
	}
	private := pgTakeaway(t, "p1", "Keep the private lesson")
	shared := pgTakeaway(t, "p1", "Share the project lesson")
	global := pgTakeaway(t, "", "Share the global lesson")
	for _, item := range []ports.ServerTakeaway{
		{Takeaway: private, CreatedBy: "u1", Visibility: domain.VisibilityPrivate},
		{Takeaway: shared, CreatedBy: "u1", Visibility: domain.VisibilityProject},
		{Takeaway: global, CreatedBy: "u2", Visibility: domain.VisibilityOrg},
	} {
		if _, err := store.CreateTakeaway(ctx, item); err != nil {
			t.Fatalf("create %s: %v", item.ID, err)
		}
	}
	if _, err := store.CreateTakeaway(ctx, ports.ServerTakeaway{Takeaway: shared, CreatedBy: "u1"}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("duplicate create = %v, want ErrConflict", err)
	}
	u2 := ports.WithRecordReader(ctx, domain.RecordReader{UserID: "u2", OwnPrivate: true})
	// Act
	listed, err := store.ListTakeaways(u2, ports.ServerTakeawayFilter{CallerID: "u2", ProjectID: "p1", IncludeGlobal: true, Limit: 10})
	// Assert
	if err != nil || len(listed) != 2 {
		t.Fatalf("u2 takeaways = %+v, %v", listed, err)
	}
	if _, err := store.GetTakeaway(u2, private.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("u2 get private = %v, want ErrNotFound", err)
	}
	limited, err := store.ListTakeaways(u2, ports.ServerTakeawayFilter{CallerID: "u2", NoGlobal: true, Allowed: []string{"p1"}, Limit: 10})
	if err != nil || len(limited) != 1 || limited[0].ProjectID != "p1" {
		// The own-data rule widens visibility, never a token's limits: u2's
		// own global takeaway is not listed for a project-limited token.
		t.Fatalf("limited listing = %+v, %v", limited, err)
	}
	// A vote and a status change in one compare-and-swap write.
	next := shared
	next.Helpful.Up++
	next.Status = domain.TakeawayAccepted
	next.UpdatedAt = shared.UpdatedAt.Add(time.Second)
	updated, err := store.UpdateTakeaway(ctx, shared.ID, ports.ServerTakeawayUpdate{
		Expected: shared.UpdatedAt, Next: next, ActorID: "u2",
		Vote:         &ports.ServerTakeawayVote{UserID: "u2", Helpful: true},
		StatusChange: &ports.ServerTakeawayStatusChange{From: domain.TakeawayProposed, To: domain.TakeawayAccepted, Reason: "checked"},
	})
	if err != nil || updated.Helpful.Up != 1 || updated.Status != domain.TakeawayAccepted || updated.CreatedBy != "u1" {
		t.Fatalf("update = %+v, %v", updated, err)
	}
	again := next
	again.UpdatedAt = next.UpdatedAt.Add(time.Second)
	if _, err := store.UpdateTakeaway(ctx, shared.ID, ports.ServerTakeawayUpdate{Expected: next.UpdatedAt, Next: again,
		Vote: &ports.ServerTakeawayVote{UserID: "u2", Helpful: false}}); !errors.Is(err, ports.ErrTakeawayAlreadyVoted) {
		t.Fatalf("second vote = %v, want ErrTakeawayAlreadyVoted", err)
	}
	var conflict *domain.RevisionConflictError
	if _, err := store.UpdateTakeaway(ctx, shared.ID, ports.ServerTakeawayUpdate{Expected: shared.UpdatedAt, Next: again}); !errors.As(err, &conflict) {
		t.Fatalf("stale update = %v, want a revision conflict", err)
	}
	trail, err := store.TakeawayStatusTrail(ctx, shared.ID)
	if err != nil || len(trail) != 1 || trail[0].To != domain.TakeawayAccepted || trail[0].Reason != "checked" {
		t.Fatalf("trail = %+v, %v", trail, err)
	}
	shareCtx := ports.WithRecordReader(ctx, domain.SystemReader())
	unshared, err := store.UpdateTakeaway(shareCtx, shared.ID, ports.ServerTakeawayUpdate{Expected: next.UpdatedAt, Next: again, Visibility: domain.VisibilityPrivate})
	if err != nil || unshared.Visibility != domain.VisibilityPrivate {
		t.Fatalf("unshare = %+v, %v", unshared, err)
	}
	if _, err := store.GetTakeaway(u2, shared.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("u2 get unshared = %v, want ErrNotFound", err)
	}
}

func TestProposalsOnPostgresAreOwned(t *testing.T) {
	// Arrange
	store := newTestStore(t)
	ctx := testContext(t)
	proposal := domain.Proposal{
		ProjectID: "p1", Kind: domain.ProposalNote, Rule: "readme", Confidence: 0.5,
		ConnectionID: "gh-example", ExternalID: "example/repo#1", Title: "Document the store", Body: "Synthetic.",
	}
	proposal.ID = domain.ProposalID(proposal.ProjectID, proposal.ConnectionID, proposal.ExternalID)
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	// Act
	stored, err := store.WriteProposal(ctx, "u1", proposal.ID, "", domain.PlanProposalPut(proposal, now))
	// Assert
	if err != nil || stored.OwnerID != "u1" || stored.StatusOrPending() != domain.ProposalPending {
		t.Fatalf("put = %+v, %v", stored, err)
	}
	if _, err := store.GetProposal(ctx, "u2", proposal.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("u2 get = %v, want ErrNotFound", err)
	}
	u1 := ports.WithRecordReader(ctx, domain.RecordReader{UserID: "u1", OwnPrivate: true})
	if got, err := store.GetProposal(u1, "u1", proposal.ID); err != nil || got.ID != proposal.ID {
		t.Fatalf("u1 get = %+v, %v", got, err)
	}
	u2 := ports.WithRecordReader(ctx, domain.RecordReader{UserID: "u2", OwnPrivate: true})
	if _, err := store.GetProposal(u2, "u1", proposal.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("u2 reading u1's zone = %v, want ErrNotFound", err)
	}
	promoted, err := store.WriteProposal(ctx, "u1", proposal.ID, "", domain.PlanProposalStatus(domain.ProposalPromoted, "note_00000000000000000000000a", now.Add(time.Minute)))
	if err != nil || promoted.Status != domain.ProposalPromoted {
		t.Fatalf("promote = %+v, %v", promoted, err)
	}
	listed, err := store.ListProposals(u1, ports.ServerProposalFilter{OwnerID: "u1", ProjectID: "p1",
		Statuses: []domain.ProposalStatus{domain.ProposalPromoted}, Limit: 10})
	if err != nil || len(listed) != 1 {
		t.Fatalf("list = %+v, %v", listed, err)
	}
	if _, err := store.WriteProposal(ctx, "u1", proposal.ID, "", domain.PlanProposalDismiss("late", now.Add(2*time.Minute))); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("dismiss promoted = %v, want ErrConflict", err)
	}
}
