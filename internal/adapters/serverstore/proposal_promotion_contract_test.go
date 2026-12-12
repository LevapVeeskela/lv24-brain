package serverstore

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// The one-call promotion (S5 §5.4) on both stores: the record write and the
// promoted mark commit together, a failure writes neither, and concurrent
// promotions of one proposal create one record.

func TestProposalPromotionContractMemoryStore(t *testing.T) {
	runProposalPromotionContract(t, httpapi.NewMemoryStore())
}

func TestProposalPromotionContractPostgres(t *testing.T) {
	runProposalPromotionContract(t, newTestStore(t))
}

func promotionContractProposal(projectID, external, rule string) domain.Proposal {
	proposal := domain.Proposal{
		SchemaVersion: domain.ProposalSchemaVersion, ProjectID: projectID, Kind: domain.ProposalNote,
		Rule: rule, Confidence: 0.7, ConnectionID: "pp-conn", ExternalID: "item-" + external,
		Title: "Promotion contract " + external, Body: "Synthetic body " + external, Status: domain.ProposalPending,
	}
	proposal.ID = domain.ProposalID(projectID, proposal.ConnectionID, proposal.ExternalID)
	proposal.PayloadHash = proposal.ComputePayloadHash()
	return proposal
}

// contractPromotionPlan promotes a pending proposal to its note; projectID,
// when set, overrides the record's project (a missing one fails the write).
func contractPromotionPlan(projectID string) ports.ProposalPromotionPlan {
	return func(current *domain.Proposal, _ ports.ProposalPromotionFacts) (ports.ProposalPromotionStep, error) {
		if current == nil {
			return ports.ProposalPromotionStep{}, domain.ErrNotFound
		}
		if current.StatusOrPending() == domain.ProposalPromoted {
			return ports.ProposalPromotionStep{Already: true}, nil
		}
		record, _ := domain.BuildProposalRecord(*current, domain.ProposalNote, "", current.Title)
		if projectID != "" {
			record.Note.ProjectID = projectID
		}
		return ports.ProposalPromotionStep{Record: record, Now: time.Now().UTC()}, nil
	}
}

func runProposalPromotionContract(t *testing.T, store httpapi.Store) {
	t.Helper()
	ctx := context.Background()
	for _, id := range []string{"pp_one", "pp_two"} {
		if _, _, err := store.CreateProject(ctx, domain.Project{ID: id, Name: id, Kind: domain.ProjectKindApp}); err != nil {
			t.Fatal(err)
		}
	}
	owner := contractUser(t, ctx, store, "pp-owner@example.test")
	writer := ports.WithRecordReader(ports.WithActorID(ctx, owner.ID), domain.RecordReader{UserID: owner.ID, OwnPrivate: true})
	writer = ports.WithWriteVisibility(writer, domain.VisibilityPrivate)
	seed := func(t *testing.T, proposal domain.Proposal) {
		t.Helper()
		if _, err := store.WriteProposal(writer, owner.ID, proposal.ID, "", domain.PlanProposalPut(proposal, time.Now().UTC())); err != nil {
			t.Fatal(err)
		}
	}
	notesOf := func(t *testing.T, projectID string) []httpapi.NoteRecord {
		t.Helper()
		notes, err := store.ListNotes(writer, httpapi.ListOptions{ProjectID: projectID, Limit: 500})
		if err != nil {
			t.Fatal(err)
		}
		return notes
	}

	t.Run("promotes once and replays", func(t *testing.T) {
		proposal := promotionContractProposal("pp_one", "a", "closed-issue")
		seed(t, proposal)
		first, err := store.PromoteProposal(writer, owner.ID, proposal.ID, "", contractPromotionPlan(""))
		if err != nil {
			t.Fatal(err)
		}
		again, err := store.PromoteProposal(writer, owner.ID, proposal.ID, "", contractPromotionPlan(""))
		if err != nil {
			t.Fatal(err)
		}
		if first.Already || first.RecordKind != domain.ProposalNote || first.CreatedBy != owner.ID || first.Visibility != domain.VisibilityPrivate {
			t.Fatalf("first = %+v", first)
		}
		if first.Proposal.PromotedRecordID != first.RecordID || first.Proposal.StatusOrPending() != domain.ProposalPromoted {
			t.Fatalf("proposal = %+v", first.Proposal)
		}
		if !again.Already || again.RecordID != first.RecordID || again.RecordKind != domain.ProposalNote {
			t.Fatalf("replay = %+v, want record %s", again, first.RecordID)
		}
		stored, err := store.GetProposal(writer, owner.ID, proposal.ID)
		if err != nil || stored.PromotedRecordID != first.RecordID {
			t.Fatalf("stored proposal = %+v, %v", stored, err)
		}
	})

	t.Run("a failed record write leaves the proposal pending", func(t *testing.T) {
		proposal := promotionContractProposal("pp_one", "b", "closed-issue")
		seed(t, proposal)
		before := len(notesOf(t, "pp_one"))
		if _, err := store.PromoteProposal(writer, owner.ID, proposal.ID, "", contractPromotionPlan("pp_missing")); err == nil {
			t.Fatal("promotion into a missing project succeeded")
		}
		stored, err := store.GetProposal(writer, owner.ID, proposal.ID)
		if err != nil {
			t.Fatal(err)
		}
		if stored.StatusOrPending() != domain.ProposalPending || stored.PromotedRecordID != "" {
			t.Fatalf("proposal after the failed write = %+v", stored.Proposal)
		}
		if after := len(notesOf(t, "pp_one")); after != before {
			t.Fatalf("notes %d -> %d after a failed promotion", before, after)
		}
	})

	t.Run("a plan error writes nothing", func(t *testing.T) {
		proposal := promotionContractProposal("pp_one", "c", "closed-issue")
		seed(t, proposal)
		refuse := errors.New("refused")
		_, err := store.PromoteProposal(writer, owner.ID, proposal.ID, "", func(*domain.Proposal, ports.ProposalPromotionFacts) (ports.ProposalPromotionStep, error) {
			return ports.ProposalPromotionStep{}, refuse
		})
		if !errors.Is(err, refuse) {
			t.Fatalf("err = %v, want the plan's error", err)
		}
	})

	t.Run("concurrent promotions create one record", func(t *testing.T) {
		proposal := promotionContractProposal("pp_two", "d", "closed-issue")
		seed(t, proposal)
		const workers = 8
		results := make([]ports.ServerProposalPromotion, workers)
		errs := make([]error, workers)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				results[i], errs[i] = store.PromoteProposal(writer, owner.ID, proposal.ID, "", contractPromotionPlan(""))
			}()
		}
		close(start)
		wg.Wait()
		created := 0
		for i := range workers {
			if errs[i] != nil {
				t.Fatalf("worker %d: %v", i, errs[i])
			}
			if !results[i].Already {
				created++
			}
			if results[i].RecordID != results[0].RecordID {
				t.Fatalf("worker %d got record %s, worker 0 %s", i, results[i].RecordID, results[0].RecordID)
			}
		}
		if created != 1 {
			t.Fatalf("%d workers created a record, want 1", created)
		}
		if notes := notesOf(t, "pp_two"); len(notes) != 1 {
			t.Fatalf("pp_two holds %d notes, want 1", len(notes))
		}
	})

	t.Run("another client's claim refuses the promotion", func(t *testing.T) {
		proposal := promotionContractProposal("pp_one", "e", "closed-issue")
		seed(t, proposal)
		if err := store.ClaimProposal(writer, owner.ID, "pp_one", proposal.ID, "other-claim", time.Now().UTC().Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		if _, err := store.PromoteProposal(writer, owner.ID, proposal.ID, "", contractPromotionPlan("")); !errors.Is(err, ports.ErrProposalClaimed) {
			t.Fatalf("err = %v, want ErrProposalClaimed", err)
		}
		if _, err := store.PromoteProposal(writer, owner.ID, proposal.ID, "other-claim", contractPromotionPlan("")); err != nil {
			t.Fatalf("the claim holder: %v", err)
		}
		// The promotion ended the claim: a new claim by anyone succeeds.
		if err := store.ClaimProposal(writer, owner.ID, "pp_one", proposal.ID, "third-claim", time.Now().UTC().Add(time.Minute)); err != nil {
			t.Fatalf("claim after the promotion: %v", err)
		}
	})

	t.Run("a replay answers the record under another client's claim", func(t *testing.T) {
		proposal := promotionContractProposal("pp_one", "f", "closed-issue")
		seed(t, proposal)
		first, err := store.PromoteProposal(writer, owner.ID, proposal.ID, "", contractPromotionPlan(""))
		if err != nil {
			t.Fatal(err)
		}
		if err := store.ClaimProposal(writer, owner.ID, "pp_one", proposal.ID, "foreign-claim", time.Now().UTC().Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		again, err := store.PromoteProposal(writer, owner.ID, proposal.ID, "", contractPromotionPlan(""))
		if err != nil || !again.Already || again.RecordID != first.RecordID {
			t.Fatalf("replay under a foreign claim = %+v, %v; want the record %s", again, err, first.RecordID)
		}
	})

	t.Run("a memory promoted into another project is reported", func(t *testing.T) {
		first := promotionContractProposal("pp_one", "mem", domain.ProposalRuleMemory)
		seed(t, first)
		if _, err := store.PromoteProposal(writer, owner.ID, first.ID, "", contractPromotionPlan("")); err != nil {
			t.Fatal(err)
		}
		second := promotionContractProposal("pp_two", "mem", domain.ProposalRuleMemory)
		seed(t, second)
		var seen ports.ProposalPromotionFacts
		_, err := store.PromoteProposal(writer, owner.ID, second.ID, "", func(_ *domain.Proposal, facts ports.ProposalPromotionFacts) (ports.ProposalPromotionStep, error) {
			seen = facts
			return ports.ProposalPromotionStep{}, domain.ErrConflict
		})
		if !errors.Is(err, domain.ErrConflict) || !seen.ImportedElsewhere {
			t.Fatalf("facts = %+v, err = %v; want ImportedElsewhere", seen, err)
		}
		other := promotionContractProposal("pp_two", "other", domain.ProposalRuleMemory)
		seed(t, other)
		_, _ = store.PromoteProposal(writer, owner.ID, other.ID, "", func(_ *domain.Proposal, facts ports.ProposalPromotionFacts) (ports.ProposalPromotionStep, error) {
			seen = facts
			return ports.ProposalPromotionStep{}, domain.ErrConflict
		})
		if seen.ImportedElsewhere {
			t.Fatal("an unrelated memory is reported as imported elsewhere")
		}
	})
}
