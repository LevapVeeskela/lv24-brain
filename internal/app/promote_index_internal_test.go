package app

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"reflect"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// listingStore is a counting fake of the record listings promotion reads.
// Only the three listers are implemented; any other store call panics through
// the nil embedded interface, so the tests prove the index reads nothing else.
type listingStore struct {
	ports.Store
	decisions []domain.Decision
	attempts  []domain.Attempt
	notes     []domain.Note
	// fail makes the listing of that kind fail while set.
	fail  map[domain.ProposalKind]error
	calls map[domain.ProposalKind]int
}

func (s *listingStore) count(kind domain.ProposalKind) error {
	if s.calls == nil {
		s.calls = map[domain.ProposalKind]int{}
	}
	s.calls[kind]++
	return s.fail[kind]
}

func (s *listingStore) ListDecisions(_ context.Context, _ string) ([]domain.Decision, error) {
	if err := s.count(domain.ProposalDecision); err != nil {
		return nil, err
	}
	return s.decisions, nil
}

func (s *listingStore) ListAttempts(_ context.Context, _ string) ([]domain.Attempt, error) {
	if err := s.count(domain.ProposalAttempt); err != nil {
		return nil, err
	}
	return s.attempts, nil
}

func (s *listingStore) ListNotes(_ context.Context, _ string) ([]domain.Note, error) {
	if err := s.count(domain.ProposalNote); err != nil {
		return nil, err
	}
	return s.notes, nil
}

func sourceOf(proposalID string) *domain.SourceRef {
	return &domain.SourceRef{ProposalID: proposalID}
}

// referenceScan is the per-proposal scan findPromotedRecord ran before the
// index, kept verbatim as the equivalence oracle.
func referenceScan(store *listingStore, proposalID string) (PromoteRecord, bool) {
	for _, decision := range store.decisions {
		if decision.Source != nil && decision.Source.ProposalID == proposalID {
			return PromoteRecord{Kind: domain.ProposalDecision, ID: decision.ID, Title: decision.Title}, true
		}
	}
	for _, attempt := range store.attempts {
		if attempt.Source != nil && attempt.Source.ProposalID == proposalID {
			return PromoteRecord{Kind: domain.ProposalAttempt, ID: attempt.ID, Title: attempt.Title}, true
		}
	}
	for _, note := range store.notes {
		if note.Source != nil && note.Source.ProposalID == proposalID {
			return PromoteRecord{Kind: domain.ProposalNote, ID: note.ID, Title: note.Title}, true
		}
	}
	return PromoteRecord{}, false
}

// Point 1: the index answers every lookup exactly like the former scan, over
// random stores with ids shared across kinds and within a kind, records
// without a source and an empty proposal id.
func TestPromotedRecordIndexMatchesTheScan(t *testing.T) {
	ctx := context.Background()
	random := rand.New(rand.NewSource(7))
	pick := func() *domain.SourceRef {
		switch n := random.Intn(8); n {
		case 0:
			return nil
		case 1:
			return sourceOf("")
		default:
			return sourceOf(fmt.Sprintf("p-%d", n))
		}
	}
	for round := range 200 {
		store := &listingStore{}
		for index := range random.Intn(6) {
			store.decisions = append(store.decisions, domain.Decision{ID: fmt.Sprintf("decision-%d-%d", round, index), Title: "d", Source: pick()})
		}
		for index := range random.Intn(6) {
			store.attempts = append(store.attempts, domain.Attempt{ID: fmt.Sprintf("attempt-%d-%d", round, index), Title: "a", Source: pick()})
		}
		for index := range random.Intn(6) {
			store.notes = append(store.notes, domain.Note{ID: fmt.Sprintf("note-%d-%d", round, index), Title: "n", Source: pick()})
		}
		application := &App{deps: Dependencies{Store: store}}
		shared := newPromotedRecordIndex("demo")
		for _, proposalID := range []string{"", "p-2", "p-3", "p-4", "p-5", "p-6", "p-7", "p-missing"} {
			want, wantFound := referenceScan(store, proposalID)
			got, found, err := shared.lookup(ctx, application, "demo", proposalID)
			if err != nil || found != wantFound || got != want {
				t.Fatalf("round %d %q: shared index = %+v %v %v, scan = %+v %v", round, proposalID, got, found, err, want, wantFound)
			}
			single, found, err := application.findPromotedRecord(ctx, "demo", proposalID)
			if err != nil || found != wantFound || single != want {
				t.Fatalf("round %d %q: one-call index = %+v %v %v, scan = %+v %v", round, proposalID, single, found, err, want, wantFound)
			}
		}
	}
}

// The first kind in decision, attempt, note order wins, and a lookup that
// matches a decision lists nothing else, as the early-returning scan did.
func TestPromotedRecordIndexKindOrderAndLazyStages(t *testing.T) {
	ctx := context.Background()
	store := &listingStore{
		decisions: []domain.Decision{{ID: "decision-1", Title: "D", Source: sourceOf("p-both")}},
		notes: []domain.Note{
			{ID: "note-1", Title: "N", Source: sourceOf("p-both")},
			{ID: "note-2", Title: "N2", Source: sourceOf("p-note")},
			{ID: "note-3", Title: "N3", Source: sourceOf("p-note")},
		},
	}
	application := &App{deps: Dependencies{Store: store}}
	index := newPromotedRecordIndex("demo")

	both, found, err := index.lookup(ctx, application, "demo", "p-both")
	if err != nil || !found || both != (PromoteRecord{Kind: domain.ProposalDecision, ID: "decision-1", Title: "D"}) {
		t.Fatalf("p-both = %+v %v %v, want the decision", both, found, err)
	}
	if got := store.calls; !reflect.DeepEqual(got, map[domain.ProposalKind]int{domain.ProposalDecision: 1}) {
		t.Fatalf("listings after a decision match = %v, want decisions only", got)
	}
	note, found, err := index.lookup(ctx, application, "demo", "p-note")
	if err != nil || !found || note.ID != "note-2" {
		t.Fatalf("p-note = %+v %v %v, want the first note", note, found, err)
	}
	for range 5 {
		if _, found, err := index.lookup(ctx, application, "demo", "p-none"); err != nil || found {
			t.Fatalf("p-none found %v err %v", found, err)
		}
	}
	want := map[domain.ProposalKind]int{domain.ProposalDecision: 1, domain.ProposalAttempt: 1, domain.ProposalNote: 1}
	if !reflect.DeepEqual(store.calls, want) {
		t.Fatalf("listings = %v, want one per kind", store.calls)
	}
}

// A failed listing surfaces like the scan's error, keeps the kinds before it
// and is retried by the next lookup.
func TestPromotedRecordIndexRetriesAFailedListing(t *testing.T) {
	ctx := context.Background()
	broken := errors.New("synthetic listing failure")
	store := &listingStore{
		decisions: []domain.Decision{{ID: "decision-1", Source: sourceOf("p-decision")}},
		notes:     []domain.Note{{ID: "note-1", Source: sourceOf("p-note")}},
		fail:      map[domain.ProposalKind]error{domain.ProposalAttempt: broken},
	}
	application := &App{deps: Dependencies{Store: store}}
	index := newPromotedRecordIndex("demo")

	if _, _, err := index.lookup(ctx, application, "demo", "p-note"); !errors.Is(err, broken) {
		t.Fatalf("err = %v, want the listing failure", err)
	}
	if record, found, err := index.lookup(ctx, application, "demo", "p-decision"); err != nil || !found || record.ID != "decision-1" {
		t.Fatalf("p-decision = %+v %v %v (an earlier kind still answers)", record, found, err)
	}
	store.fail = nil
	if record, found, err := index.lookup(ctx, application, "demo", "p-note"); err != nil || !found || record.ID != "note-1" {
		t.Fatalf("p-note after recovery = %+v %v %v", record, found, err)
	}
	want := map[domain.ProposalKind]int{domain.ProposalDecision: 1, domain.ProposalAttempt: 2, domain.ProposalNote: 1}
	if !reflect.DeepEqual(store.calls, want) {
		t.Fatalf("listings = %v, want %v", store.calls, want)
	}
}

// Point 3 at the index level: a record this process wrote is answered without
// a new listing; a record of a kind not listed yet is left to that listing so
// it can never shadow an earlier kind; the first holder is kept.
func TestPromotedRecordIndexRemembersOwnWrites(t *testing.T) {
	ctx := context.Background()
	store := &listingStore{attempts: []domain.Attempt{{ID: "attempt-1", Source: sourceOf("p-early")}}}
	application := &App{deps: Dependencies{Store: store}}
	index := newPromotedRecordIndex("demo")

	index.remember("p-early", PromoteRecord{Kind: domain.ProposalNote, ID: "note-early"})
	if record, found, err := index.lookup(ctx, application, "demo", "p-early"); err != nil || !found || record.ID != "attempt-1" {
		t.Fatalf("p-early = %+v %v %v, want the listed attempt, not the unlisted note", record, found, err)
	}
	if _, found, err := index.lookup(ctx, application, "demo", "p-new"); err != nil || found {
		t.Fatalf("p-new before its write: found %v err %v", found, err)
	}
	index.remember("p-new", PromoteRecord{Kind: domain.ProposalNote, ID: "note-new", Title: "T"})
	index.remember("p-new", PromoteRecord{Kind: domain.ProposalDecision, ID: "decision-later"})
	before := fmt.Sprint(store.calls)
	if record, found, err := index.lookup(ctx, application, "demo", "p-new"); err != nil || !found || record.ID != "note-new" {
		t.Fatalf("p-new = %+v %v %v, want the remembered note", record, found, err)
	}
	if after := fmt.Sprint(store.calls); after != before {
		t.Fatalf("listings %s -> %s, want none for a remembered record", before, after)
	}
}

// Point 6: the index holds kind, id and title per proposal id, never a body.
func TestPromotedRecordIndexHoldsNoBodies(t *testing.T) {
	recordType := reflect.TypeOf(newPromotedRecordIndex("demo").records).Elem()
	var fields []string
	for index := range recordType.NumField() {
		fields = append(fields, recordType.Field(index).Name)
	}
	if !reflect.DeepEqual(fields, []string{"Kind", "ID", "Title"}) {
		t.Fatalf("index value fields = %v, want Kind, ID, Title only", fields)
	}
}
