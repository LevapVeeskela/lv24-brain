package serverstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// The relation, takeaway and proposal contract (S4 §8) runs against the
// memory store and against PostgreSQL through this adapter, so both keep the
// same semantics. Synthetic ids and text only.

func TestProgramContractMemoryStore(t *testing.T) {
	runProgramContract(t, httpapi.NewMemoryStore())
}

func TestProgramContractPostgres(t *testing.T) {
	runProgramContract(t, newTestStore(t))
}

func contractTakeaway(t *testing.T, recommendation string) domain.Takeaway {
	t.Helper()
	takeaway, err := domain.NewTakeaway(domain.TakeawayDraft{
		ProjectID: "pg_contract", Polarity: domain.TakeawayPositive, Category: domain.TakeawayTooling,
		Scope: domain.TakeawayScopeProject, Trigger: "When the contract runs", Recommendation: recommendation,
		Confidence: 0.7, Origin: domain.TakeawayOriginHuman,
		Evidence: []domain.TakeawayEvidence{{Kind: domain.TakeawayEvidenceCommit, ID: "0123456789abcdef0123456789abcdef01234567"}},
	}, time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	return takeaway
}

func runProgramContract(t *testing.T, store httpapi.Store) {
	t.Helper()
	ctx := context.Background()
	if _, _, err := store.CreateProject(ctx, domain.Project{ID: "pg_contract", Name: "Contract", Kind: domain.ProjectKindApp}); err != nil {
		t.Fatal(err)
	}
	owner := contractUser(t, ctx, store, "program-owner@example.test")
	other := contractUser(t, ctx, store, "program-other@example.test")
	asOwner := ports.WithRecordReader(ports.WithActorID(ctx, owner.ID), domain.RecordReader{UserID: owner.ID, OwnPrivate: true})
	asOther := ports.WithRecordReader(ports.WithActorID(ctx, other.ID), domain.RecordReader{UserID: other.ID, OwnPrivate: true})
	note := func(actor context.Context, visibility domain.Visibility, title string) string {
		t.Helper()
		record, _, err := store.CreateNote(ports.WithWriteVisibility(actor, visibility), domain.Note{ProjectID: "pg_contract", Title: title, Body: "b"})
		if err != nil {
			t.Fatalf("create note: %v", err)
		}
		return record.ID
	}

	t.Run("relations hide an unseen end", func(t *testing.T) {
		source := note(asOwner, domain.VisibilityProject, "source")
		hidden := note(asOwner, domain.VisibilityPrivate, "hidden")
		seen := note(asOther, domain.VisibilityProject, "seen")
		refs, err := store.LookupRecords(asOwner, "pg_contract", []string{source})
		if err != nil || len(refs) != 1 {
			t.Fatalf("lookup = %+v, %v", refs, err)
		}
		if err := store.ReplaceRelations(asOwner, refs[source], nil, []ports.ServerRelation{
			{ToKind: "note", ToID: hidden, Relation: domain.RelationRelatesTo, Status: domain.RelationPending},
			{ToKind: "note", ToID: seen, Relation: domain.RelationDependsOn, Status: domain.RelationPending},
		}); err != nil {
			t.Fatal(err)
		}
		mine, err := store.ListRelations(asOwner, ports.ServerRelationFilter{ProjectID: "pg_contract", SourceID: source, Limit: 10})
		if err != nil || len(mine) != 2 {
			t.Fatalf("owner relations = %+v, %v", mine, err)
		}
		theirs, err := store.ListRelations(asOther, ports.ServerRelationFilter{ProjectID: "pg_contract", SourceID: source, Limit: 10})
		if err != nil || len(theirs) != 1 || theirs[0].ToID != seen {
			t.Fatalf("other's relations = %+v, %v", theirs, err)
		}
		if found, err := store.LookupRecords(asOther, "pg_contract", []string{hidden}); err != nil || len(found) != 0 {
			t.Fatalf("other's lookup of the hidden record = %+v, %v", found, err)
		}
		for _, relation := range mine {
			if relation.ToID == hidden {
				if _, err := store.GetRelation(asOther, relation.ID); !errors.Is(err, domain.ErrNotFound) {
					t.Fatalf("other's get of the hidden relation = %v", err)
				}
			}
		}
		// The other user replaces what they see; the hidden relation stays,
		// and the kept relation keeps its id.
		if err := store.ReplaceRelations(asOther, refs[source], []string{seen}, []ports.ServerRelation{
			{ToKind: "note", ToID: seen, Relation: domain.RelationDependsOn, Status: domain.RelationAccepted, VerdictBy: "human"},
		}); err != nil {
			t.Fatal(err)
		}
		after, err := store.ListRelations(asOwner, ports.ServerRelationFilter{ProjectID: "pg_contract", SourceID: source, Limit: 10})
		if err != nil || len(after) != 2 {
			t.Fatalf("after replace = %+v, %v", after, err)
		}
		for _, relation := range after {
			if relation.ToID == seen && (relation.Status != domain.RelationAccepted || relation.ID != theirs[0].ID) {
				t.Fatalf("judged relation = %+v, want accepted with id %d", relation, theirs[0].ID)
			}
		}
	})

	t.Run("an upsert of one verb keeps the other verbs to the same target", func(t *testing.T) {
		source := note(asOwner, domain.VisibilityProject, "sibling source")
		target := note(asOwner, domain.VisibilityProject, "sibling target")
		refs, err := store.LookupRecords(asOwner, "pg_contract", []string{source})
		if err != nil || len(refs) != 1 {
			t.Fatalf("lookup = %+v, %v", refs, err)
		}
		if err := store.ReplaceRelations(asOwner, refs[source], nil, []ports.ServerRelation{
			{ToKind: "note", ToID: target, Relation: domain.RelationRelatesTo, Status: domain.RelationPending},
			{ToKind: "note", ToID: target, Relation: domain.RelationSupersedes, Status: domain.RelationPending},
		}); err != nil {
			t.Fatal(err)
		}
		// A judge writes exactly one (source, target, verb) row.
		if err := store.ReplaceRelations(asOwner, refs[source], nil, []ports.ServerRelation{
			{ToKind: "note", ToID: target, Relation: domain.RelationSupersedes, Status: domain.RelationRejected, VerdictBy: domain.VerdictByHuman},
		}); err != nil {
			t.Fatal(err)
		}
		after, err := store.ListRelations(asOwner, ports.ServerRelationFilter{ProjectID: "pg_contract", SourceID: source, Limit: 10})
		if err != nil || len(after) != 2 {
			t.Fatalf("after the judge = %+v, %v; want both verbs", after, err)
		}
		for _, relation := range after {
			want := domain.RelationPending
			if relation.Relation == domain.RelationSupersedes {
				want = domain.RelationRejected
			}
			if relation.Status != want {
				t.Fatalf("relation %s = %s, want %s", relation.Relation, relation.Status, want)
			}
		}
		// A full write with the target in replace still drops a verb.
		if err := store.ReplaceRelations(asOwner, refs[source], []string{target}, []ports.ServerRelation{
			{ToKind: "note", ToID: target, Relation: domain.RelationRelatesTo, Status: domain.RelationPending},
		}); err != nil {
			t.Fatal(err)
		}
		if after, err = store.ListRelations(asOwner, ports.ServerRelationFilter{ProjectID: "pg_contract", SourceID: source, Limit: 10}); err != nil || len(after) != 1 {
			t.Fatalf("after the full write = %+v, %v", after, err)
		}
	})

	t.Run("a deleted record takes its relations along", func(t *testing.T) {
		source := note(asOwner, domain.VisibilityProject, "doomed source")
		target := note(asOwner, domain.VisibilityProject, "doomed target")
		keeper := note(asOwner, domain.VisibilityProject, "keeper")
		refs, err := store.LookupRecords(asOwner, "pg_contract", []string{source, keeper})
		if err != nil || len(refs) != 2 {
			t.Fatalf("lookup = %+v, %v", refs, err)
		}
		if err := store.ReplaceRelations(asOwner, refs[source], nil, []ports.ServerRelation{
			{ToKind: "note", ToID: target, Relation: domain.RelationRelatesTo, Status: domain.RelationPending},
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.ReplaceRelations(asOwner, refs[keeper], nil, []ports.ServerRelation{
			{ToKind: "note", ToID: source, Relation: domain.RelationDependsOn, Status: domain.RelationPending},
		}); err != nil {
			t.Fatal(err)
		}
		// Act: delete the source, then another user re-creates its id.
		if _, err := store.DeleteNote(asOwner, source, 0); err != nil {
			t.Fatal(err)
		}
		if _, _, err := store.CreateNote(ports.WithWriteVisibility(asOther, domain.VisibilityProject),
			domain.Note{ID: source, ProjectID: "pg_contract", Title: "re-created", Body: "b"}); err != nil {
			t.Fatal(err)
		}
		// Assert: neither the relation from it nor the one to it came back.
		for _, filter := range []ports.ServerRelationFilter{
			{ProjectID: "pg_contract", SourceID: source, Limit: 10},
			{ProjectID: "pg_contract", TargetID: source, Limit: 10},
		} {
			got, err := store.ListRelations(asOwner, filter)
			if err != nil || len(got) != 0 {
				t.Fatalf("relations of the re-created id (%+v) = %+v, %v", filter, got, err)
			}
		}
	})

	t.Run("takeaways: visibility, one vote, compare-and-swap", func(t *testing.T) {
		private := contractTakeaway(t, "Keep the contract private")
		shared := contractTakeaway(t, "Share the contract")
		if _, err := store.CreateTakeaway(ctx, ports.ServerTakeaway{Takeaway: private, CreatedBy: owner.ID, Visibility: domain.VisibilityPrivate}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.CreateTakeaway(ctx, ports.ServerTakeaway{Takeaway: shared, CreatedBy: owner.ID, Visibility: domain.VisibilityProject}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.CreateTakeaway(ctx, ports.ServerTakeaway{Takeaway: shared, CreatedBy: other.ID}); !errors.Is(err, domain.ErrConflict) && !isConflict(err) {
			t.Fatalf("duplicate = %v, want a conflict", err)
		}
		listed, err := store.ListTakeaways(asOther, ports.ServerTakeawayFilter{CallerID: other.ID, ProjectID: "pg_contract", Limit: 10})
		if err != nil || len(listed) != 1 || listed[0].ID != shared.ID {
			t.Fatalf("other's takeaways = %+v, %v", listed, err)
		}
		if _, err := store.GetTakeaway(asOther, private.ID); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("other's get of a private takeaway = %v", err)
		}
		next := shared
		next.Helpful.Up++
		next.UpdatedAt = shared.UpdatedAt.Add(time.Second)
		vote := &ports.ServerTakeawayVote{UserID: other.ID, Helpful: true}
		if _, err := store.UpdateTakeaway(asOther, shared.ID, ports.ServerTakeawayUpdate{Expected: shared.UpdatedAt, Next: next, Vote: vote}); err != nil {
			t.Fatal(err)
		}
		again := next
		again.UpdatedAt = next.UpdatedAt.Add(time.Second)
		if _, err := store.UpdateTakeaway(asOther, shared.ID, ports.ServerTakeawayUpdate{Expected: next.UpdatedAt, Next: again, Vote: vote}); !errors.Is(err, ports.ErrTakeawayAlreadyVoted) {
			t.Fatalf("second vote = %v", err)
		}
		var conflict *domain.RevisionConflictError
		if _, err := store.UpdateTakeaway(asOther, shared.ID, ports.ServerTakeawayUpdate{Expected: shared.UpdatedAt, Next: again}); !errors.As(err, &conflict) {
			t.Fatalf("stale write = %v", err)
		}
	})

	t.Run("takeaway full-text query", func(t *testing.T) {
		match := contractTakeaway(t, "Prefer the zephyr queue for retries")
		other := contractTakeaway(t, "Prefer the plain queue")
		// other is newer, so only the rank can put match first.
		other.UpdatedAt = other.UpdatedAt.Add(time.Hour)
		fields := contractTakeaway(t, "Recommend the kestrel check")
		fields.Trigger, fields.Body = "When the wombat build runs", "The quokka step failed twice."
		for _, takeaway := range []domain.Takeaway{match, other, fields} {
			if _, err := store.CreateTakeaway(ctx, ports.ServerTakeaway{Takeaway: takeaway, CreatedBy: owner.ID, Visibility: domain.VisibilityProject}); err != nil {
				t.Fatal(err)
			}
		}
		for query, want := range map[string]int{"zephyr": 1, "zephyr retries": 1, "zephyr or plain": 2, "queue -zephyr": 1, "absent": 0} {
			found, err := store.ListTakeaways(asOther, ports.ServerTakeawayFilter{ProjectID: "pg_contract", Query: query, Limit: 10})
			if err != nil {
				t.Fatalf("query %q: %v", query, err)
			}
			got := 0
			for _, takeaway := range found {
				if takeaway.ID == match.ID || takeaway.ID == other.ID {
					got++
				}
			}
			if got != want {
				t.Fatalf("query %q found %d of the two, want %d", query, got, want)
			}
		}
		// Ranked: more matched words first, then the newest.
		ranked, err := store.ListTakeaways(asOther, ports.ServerTakeawayFilter{ProjectID: "pg_contract", Query: "zephyr or retries or plain", Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		var order []string
		for _, takeaway := range ranked {
			if takeaway.ID == match.ID || takeaway.ID == other.ID {
				order = append(order, takeaway.ID)
			}
		}
		if len(order) != 2 || order[0] != match.ID {
			t.Fatalf("ranked order = %v, want %s first", order, match.ID)
		}
		// Every indexed field is searchable: trigger, recommendation, body.
		for _, word := range []string{"wombat", "kestrel", "quokka"} {
			hits, err := store.ListTakeaways(asOther, ports.ServerTakeawayFilter{ProjectID: "pg_contract", Query: word, Limit: 10})
			if err != nil || len(hits) != 1 || hits[0].ID != fields.ID {
				t.Fatalf("query %q = %+v, %v; want the takeaway holding it", word, hits, err)
			}
		}
		limited, err := store.ListTakeaways(asOwner, ports.ServerTakeawayFilter{ProjectID: "pg_contract", Query: "zephyr", Allowed: []string{"elsewhere"}, Limit: 10})
		if err != nil || len(limited) != 0 {
			t.Fatalf("query through another project's allow-list = %+v, %v", limited, err)
		}
	})

	t.Run("proposals belong to their owner", func(t *testing.T) {
		proposal := domain.Proposal{ProjectID: "pg_contract", Kind: domain.ProposalNote, Rule: "readme", Confidence: 0.5,
			ConnectionID: "gh-example", ExternalID: "example/repo#2", Title: "Contract proposal", Body: "Synthetic."}
		proposal.ID = domain.ProposalID(proposal.ProjectID, proposal.ConnectionID, proposal.ExternalID)
		now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
		if _, err := store.WriteProposal(asOwner, owner.ID, proposal.ID, "", domain.PlanProposalPut(proposal, now)); err != nil {
			t.Fatal(err)
		}
		if _, err := store.GetProposal(asOther, other.ID, proposal.ID); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("other's zone = %v", err)
		}
		if _, err := store.GetProposal(asOther, owner.ID, proposal.ID); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("other reading the owner's zone = %v", err)
		}
		listed, err := store.ListProposals(asOwner, ports.ServerProposalFilter{OwnerID: owner.ID, ProjectID: "pg_contract", Limit: 10})
		if err != nil || len(listed) != 1 || listed[0].OwnerID != owner.ID {
			t.Fatalf("owner's proposals = %+v, %v", listed, err)
		}
		// The promotion claim is a compare-and-set: one holder at a time, a
		// write without it is refused, an expired claim can be taken over.
		lease := time.Now().UTC().Add(time.Minute)
		if err := store.ClaimProposal(asOwner, owner.ID, "pg_contract", proposal.ID, "claim-a", lease); err != nil {
			t.Fatalf("claim a = %v", err)
		}
		if err := store.ClaimProposal(asOwner, owner.ID, "pg_contract", proposal.ID, "claim-b", lease); !errors.Is(err, ports.ErrProposalClaimed) {
			t.Fatalf("claim b = %v, want ErrProposalClaimed", err)
		}
		if err := store.ClaimProposal(asOwner, owner.ID, "pg_other", proposal.ID, "claim-b", lease); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("claim in another project = %v, want ErrNotFound", err)
		}
		if _, err := store.WriteProposal(asOwner, owner.ID, proposal.ID, "", domain.PlanProposalDismiss("racing", now)); !errors.Is(err, ports.ErrProposalClaimed) {
			t.Fatalf("write without the claim = %v, want ErrProposalClaimed", err)
		}
		if err := store.ReleaseProposal(asOwner, owner.ID, proposal.ID, "claim-b"); err != nil {
			t.Fatal(err)
		}
		if _, err := store.WriteProposal(asOwner, owner.ID, proposal.ID, "claim-a", domain.PlanProposalStatus(domain.ProposalPromoted, "note_00000000000000000000000b", now.Add(time.Minute))); err != nil {
			t.Fatal(err)
		}
		if err := store.ReleaseProposal(asOwner, owner.ID, proposal.ID, "claim-a"); err != nil {
			t.Fatal(err)
		}
		if err := store.ClaimProposal(asOwner, owner.ID, "pg_contract", proposal.ID, "claim-b", time.Now().UTC().Add(-time.Minute)); err != nil {
			t.Fatalf("claim after release = %v", err)
		}
		if err := store.ClaimProposal(asOwner, owner.ID, "pg_contract", proposal.ID, "claim-c", lease); err != nil {
			t.Fatalf("take over an expired claim = %v", err)
		}
		// The slow holder of the expired claim can no longer write.
		if _, err := store.WriteProposal(asOwner, owner.ID, proposal.ID, "claim-b", domain.PlanProposalDismiss("slow", now)); !errors.Is(err, ports.ErrProposalClaimed) {
			t.Fatalf("write with a lost claim = %v, want ErrProposalClaimed", err)
		}
		if err := store.ReleaseProposal(asOwner, owner.ID, proposal.ID, "claim-c"); err != nil {
			t.Fatal(err)
		}
		if _, err := store.WriteProposal(asOwner, owner.ID, proposal.ID, "", domain.PlanProposalDismiss("late", now.Add(2*time.Minute))); !errors.Is(err, domain.ErrConflict) && !isConflict(err) {
			t.Fatalf("dismiss promoted = %v, want a conflict", err)
		}
	})
}
