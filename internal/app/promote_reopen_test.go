package app_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// promotedMemories writes n distinct memories, imports and digests them and
// promotes them in bulk. It returns the proposals in proposal id order and
// the record id each one was promoted to.
func promotedMemories(t *testing.T, f *memoryFixture, n int) ([]domain.Proposal, map[string]string) {
	t.Helper()
	texts := make([]string, n)
	for index := range texts {
		texts[index] = distinctMemory(100 + index)
	}
	return promotedTexts(t, f, texts)
}

// promotedTexts is promotedMemories over the given memory texts.
func promotedTexts(t *testing.T, f *memoryFixture, texts []string) ([]domain.Proposal, map[string]string) {
	t.Helper()
	n := len(texts)
	f.write(t, texts...)
	f.run(t)
	f.digest(t, true)
	if result := bulkPromote(t, f, app.BulkPromoteOptions{Yes: true}); result.Promoted != n {
		t.Fatalf("bulk promoted %d, want %d", result.Promoted, n)
	}
	proposals, err := f.store.List(context.Background(), "demo", domainListPromoted())
	if err != nil {
		t.Fatal(err)
	}
	if len(proposals) != n {
		t.Fatalf("promoted proposals = %d, want %d", len(proposals), n)
	}
	sortProposals(proposals)
	records := map[string]string{}
	for _, proposal := range proposals {
		records[proposal.ID] = proposal.PromotedRecordID
	}
	return proposals, records
}

func trash(t *testing.T, f *memoryFixture, recordID string) {
	t.Helper()
	if _, err := f.app.TrashRecord(context.Background(), "demo", recordID); err != nil {
		t.Fatalf("TrashRecord %s: %v", recordID, err)
	}
}

func reopen(t *testing.T, f *memoryFixture, proposalID string) app.ReopenResult {
	t.Helper()
	result, err := f.app.ReopenProposal(context.Background(), app.ReopenOptions{ProposalID: proposalID, ProjectID: "demo"})
	if err != nil {
		t.Fatalf("ReopenProposal %s: %v", proposalID, err)
	}
	return result
}

func trashedIDs(t *testing.T, f *memoryFixture) []string {
	t.Helper()
	trashed, err := f.app.ListTrash(context.Background(), "demo")
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(trashed))
	for _, item := range trashed {
		ids = append(ids, item.ID)
	}
	return ids
}

// The full rollback-and-redo of one proposal: promote, trash, the stuck
// rerun reports the record missing (the repair scan does not see a trashed
// record), reopen, promote again to a new record id; the old record stays in
// the trash with its proposal id.
func TestReopenThenPromoteCreatesANewRecord(t *testing.T) {
	// Arrange
	ctx := context.Background()
	f := newBulkFixture(t, bulkFixtureOptions{})
	proposals, records := promotedMemories(t, f, 1)
	proposal := proposals[0]
	oldID := records[proposal.ID]
	trash(t, f, oldID)

	// Act: the rerun before the reopen.
	stuck, err := f.app.Promote(ctx, app.PromoteOptions{ProposalID: proposal.ID, ProjectID: "demo", Yes: true, Force: true})

	// Assert: idempotent, but the record is reported missing; nothing changed.
	if err != nil {
		t.Fatalf("Promote stuck: %v", err)
	}
	if !stuck.Already || !stuck.RecordMissing || stuck.Record.ID != oldID {
		t.Fatalf("stuck = %+v, want already with record %s missing", stuck, oldID)
	}

	// Act: reopen, then promote again.
	reopened := reopen(t, f, proposal.ID)
	again, err := f.app.Promote(ctx, app.PromoteOptions{ProposalID: proposal.ID, ProjectID: "demo", Yes: true})

	// Assert
	if reopened.Already || reopened.Record.ID != oldID || reopened.Proposal.StatusOrPending() != domain.ProposalPending {
		t.Fatalf("reopened = %+v", reopened)
	}
	if err != nil {
		t.Fatalf("Promote again: %v", err)
	}
	if again.Already || again.RecordMissing || again.Record.ID == "" || again.Record.ID == oldID {
		t.Fatalf("promote again = %+v, want a fresh record other than %s", again, oldID)
	}
	if stored := f.proposalOfID(t, proposal.ID); stored.PromotedRecordID != again.Record.ID {
		t.Fatalf("stored promoted record = %q, want %q", stored.PromotedRecordID, again.Record.ID)
	}
	if got := trashedIDs(t, f); !reflect.DeepEqual(got, []string{oldID}) {
		t.Fatalf("trash = %v, want [%s]", got, oldID)
	}
	live, err := f.app.Promote(ctx, app.PromoteOptions{ProposalID: proposal.ID, ProjectID: "demo"})
	if err != nil || !live.Already || live.RecordMissing || live.Record.ID != again.Record.ID {
		t.Fatalf("rerun with a live record = %+v, %v", live, err)
	}
}

func TestReopenRefusesALiveRecordAndADismissal(t *testing.T) {
	ctx := context.Background()
	f := newBulkFixture(t, bulkFixtureOptions{})
	proposals, records := promotedMemories(t, f, 1)
	proposal := proposals[0]

	// A live record: conflict naming the record and the trash command.
	_, err := f.app.ReopenProposal(ctx, app.ReopenOptions{ProposalID: proposal.ID, ProjectID: "demo"})
	if !errors.Is(err, domain.ErrConflict) || !strings.Contains(err.Error(), records[proposal.ID]) ||
		!strings.Contains(err.Error(), "brain record trash "+records[proposal.ID]) {
		t.Fatalf("live reopen error = %v", err)
	}
	if stored := f.proposalOfID(t, proposal.ID); stored.Status != domain.ProposalPromoted {
		t.Fatalf("status after refusal = %q", stored.Status)
	}

	// A dismissed proposal is a conflict.
	f.write(t, distinctMemory(100), distinctMemory(200))
	f.run(t)
	f.digest(t, true)
	pending, err := f.store.List(ctx, "demo", domainListPending())
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %v, %v", pending, err)
	}
	if _, err := f.app.Promote(ctx, app.PromoteOptions{ProposalID: pending[0].ID, ProjectID: "demo", Dismiss: true}); err != nil {
		t.Fatalf("dismiss: %v", err)
	}
	if _, err := f.app.ReopenProposal(ctx, app.ReopenOptions{ProposalID: pending[0].ID}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("dismissed reopen error = %v, want ErrConflict", err)
	}
}

func TestReopenPendingIsIdempotentAndDryRunWritesNothing(t *testing.T) {
	ctx := context.Background()
	f := newBulkFixture(t, bulkFixtureOptions{})
	f.write(t, distinctMemory(1))
	f.run(t)
	f.digest(t, true)
	pending, err := f.store.List(ctx, "demo", domainListPending())
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %v, %v", pending, err)
	}
	if result := reopen(t, f, pending[0].ID); !result.Already || result.Record.ID != "" {
		t.Fatalf("pending reopen = %+v, want already", result)
	}

	promoted, records := promotedMemories(t, f, 1)
	proposalID := promoted[0].ID
	trash(t, f, records[proposalID])
	before := snapshotDir(t, f.dataDir)
	dry, err := f.app.ReopenProposal(ctx, app.ReopenOptions{ProposalID: proposalID, DryRun: true})
	if err != nil || !dry.DryRun || dry.Already || dry.Record.ID != records[proposalID] {
		t.Fatalf("dry run = %+v, %v", dry, err)
	}
	if after := snapshotDir(t, f.dataDir); !reflect.DeepEqual(before, after) {
		t.Fatal("a dry-run reopen changed the data directory")
	}
}

// With no trash copy at all the proposal is reopened too, and promotes again.
func TestReopenWithoutATrashCopy(t *testing.T) {
	ctx := context.Background()
	f := newBulkFixture(t, bulkFixtureOptions{})
	proposals, records := promotedMemories(t, f, 1)
	proposal := proposals[0]
	trash(t, f, records[proposal.ID])
	if err := os.RemoveAll(filepath.Join(f.dataDir, "projects", "demo", "trash")); err != nil {
		t.Fatal(err)
	}
	if got := trashedIDs(t, f); len(got) != 0 {
		t.Fatalf("trash = %v, want empty", got)
	}

	reopened := reopen(t, f, proposal.ID)
	again, err := f.app.Promote(ctx, app.PromoteOptions{ProposalID: proposal.ID, ProjectID: "demo", Yes: true})

	if reopened.Record.ID != records[proposal.ID] {
		t.Fatalf("reopened = %+v", reopened)
	}
	if err != nil || again.Already || again.Record.ID == records[proposal.ID] {
		t.Fatalf("promote again = %+v, %v", again, err)
	}
}

// Reopen and promotion of one proposal racing under the proposal lock leave a
// consistent state: at most one live record holds the proposal id, and the
// proposal is pending with none, or promoted to that one record.
func TestConcurrentReopenAndPromoteStayConsistent(t *testing.T) {
	ctx := context.Background()
	f := newBulkFixture(t, bulkFixtureOptions{})
	proposals, records := promotedMemories(t, f, 1)
	proposal := proposals[0]
	trash(t, f, records[proposal.ID])

	const callers = 16
	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make([]error, callers)
	for i := range callers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			if i%2 == 0 {
				_, errs[i] = f.app.ReopenProposal(ctx, app.ReopenOptions{ProposalID: proposal.ID, ProjectID: "demo"})
				if errors.Is(errs[i], domain.ErrConflict) {
					errs[i] = nil // the record a racing promotion created is live
				}
				return
			}
			_, errs[i] = f.app.Promote(ctx, app.PromoteOptions{ProposalID: proposal.ID, ProjectID: "demo", Yes: true})
		}(i)
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("caller %d: %v", i, err)
		}
	}
	holders := liveHolders(t, f, proposal.ID)
	stored := f.proposalOfID(t, proposal.ID)
	switch stored.StatusOrPending() {
	case domain.ProposalPending:
		if len(holders) != 0 {
			t.Fatalf("pending proposal with live records %v", holders)
		}
	case domain.ProposalPromoted:
		if len(holders) > 1 {
			t.Fatalf("live records for one proposal = %v", holders)
		}
		if len(holders) == 1 && stored.PromotedRecordID != holders[0] {
			t.Fatalf("promoted to %s but the live record is %s", stored.PromotedRecordID, holders[0])
		}
		if len(holders) == 0 && stored.PromotedRecordID != records[proposal.ID] {
			t.Fatalf("promoted to %s without a live record", stored.PromotedRecordID)
		}
	default:
		t.Fatalf("status = %q", stored.Status)
	}
}

func TestBulkReopenCountsSkipsLiveAndIsIdempotent(t *testing.T) {
	// Arrange
	f := newBulkFixture(t, bulkFixtureOptions{})
	proposals, records := promotedMemories(t, f, 3)
	trash(t, f, records[proposals[0].ID])
	trash(t, f, records[proposals[2].ID])
	before := snapshotDir(t, f.dataDir)

	// Act
	dry := bulkReopen(t, f, app.BulkReopenOptions{DryRun: true})
	afterDry := snapshotDir(t, f.dataDir)
	written := bulkReopen(t, f, app.BulkReopenOptions{Yes: true})
	again := bulkReopen(t, f, app.BulkReopenOptions{Yes: true})

	// Assert
	if got, want := reopenSummaryOf(dry), (reopenSummary{Selected: 3, Reopened: 2, Live: 1}); got != want {
		t.Fatalf("dry = %+v, want %+v", got, want)
	}
	if !reflect.DeepEqual(before, afterDry) {
		t.Fatal("a dry-run bulk reopen changed the data directory")
	}
	if got, want := reopenSummaryOf(written), (reopenSummary{Selected: 3, Reopened: 2, Live: 1}); got != want {
		t.Fatalf("written = %+v, want %+v", got, want)
	}
	wantProposals := []string{proposals[0].ID, proposals[2].ID}
	wantRecords := []string{records[proposals[0].ID], records[proposals[2].ID]}
	for name, result := range map[string]app.BulkReopenResult{"dry": dry, "written": written} {
		if !reflect.DeepEqual(result.ProposalIDs, wantProposals) || !reflect.DeepEqual(result.RecordIDs, wantRecords) {
			t.Fatalf("%s ids = %v %v, want %v %v", name, result.ProposalIDs, result.RecordIDs, wantProposals, wantRecords)
		}
	}
	if got, want := reopenSummaryOf(again), (reopenSummary{Selected: 1, Live: 1}); got != want {
		t.Fatalf("again = %+v, want %+v", got, want)
	}
	promoted := bulkPromote(t, f, app.BulkPromoteOptions{Yes: true})
	if promoted.Promoted != 2 {
		t.Fatalf("promote after reopen = %+v", promoted)
	}
	for _, id := range promoted.RecordIDs {
		if id == records[proposals[0].ID] || id == records[proposals[2].ID] {
			t.Fatalf("re-promotion reused the trashed record id %s", id)
		}
	}
}

func TestBulkReopenLimitReportsRemaining(t *testing.T) {
	f := newBulkFixture(t, bulkFixtureOptions{})
	proposals, records := promotedMemories(t, f, 3)
	for _, proposal := range proposals {
		trash(t, f, records[proposal.ID])
	}

	limited := bulkReopen(t, f, app.BulkReopenOptions{Limit: 2, Yes: true})
	rest := bulkReopen(t, f, app.BulkReopenOptions{Yes: true})
	none := bulkReopen(t, f, app.BulkReopenOptions{Yes: true})

	if got, want := reopenSummaryOf(limited), (reopenSummary{Selected: 3, Reopened: 2, Remaining: 1}); got != want {
		t.Fatalf("limited = %+v, want %+v", got, want)
	}
	if got, want := reopenSummaryOf(rest), (reopenSummary{Selected: 1, Reopened: 1}); got != want {
		t.Fatalf("rest = %+v, want %+v", got, want)
	}
	if got := reopenSummaryOf(none); got != (reopenSummary{}) {
		t.Fatalf("none = %+v, want nothing", got)
	}
}

func TestBulkReopenRefusesBadRequests(t *testing.T) {
	f := newBulkFixture(t, bulkFixtureOptions{})
	ctx := context.Background()
	for name, opts := range map[string]app.BulkReopenOptions{
		"no yes":     {},
		"bad kind":   {Kind: "idea", Yes: true},
		"bad limit":  {Limit: -1, Yes: true},
		"no source":  {ConnectionID: " ", Yes: true},
		"not memory": {MemoryProviders: []string{"github"}, Yes: true},
	} {
		if _, err := f.app.BulkReopen(ctx, withReopenDefaults(opts)); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: error = %v, want validation", name, err)
		}
	}
}

// Restore refuses a record whose proposal another live record holds (after
// reopen and a new promotion) and allows it when no other record holds it.
func TestRestoreRefusesASecondLiveRecordForOneProposal(t *testing.T) {
	ctx := context.Background()
	f := newBulkFixture(t, bulkFixtureOptions{})
	proposals, records := promotedMemories(t, f, 2)
	first, second := proposals[0], proposals[1]
	trash(t, f, records[first.ID])
	trash(t, f, records[second.ID])

	// first: reopen and promote again -> restore of the old record refused.
	reopen(t, f, first.ID)
	again, err := f.app.Promote(ctx, app.PromoteOptions{ProposalID: first.ID, ProjectID: "demo", Yes: true})
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.app.RestoreRecord(ctx, "demo", records[first.ID])
	if !errors.Is(err, domain.ErrConflict) || !strings.Contains(err.Error(), again.Record.ID) {
		t.Fatalf("restore error = %v, want a conflict naming %s", err, again.Record.ID)
	}
	if got := liveHolders(t, f, first.ID); !reflect.DeepEqual(got, []string{again.Record.ID}) {
		t.Fatalf("live holders = %v", got)
	}

	// second: no other holder -> restore works and the proposal is not stuck.
	restored, err := f.app.RestoreRecord(ctx, "demo", records[second.ID])
	if err != nil || restored.Summary().ID != records[second.ID] {
		t.Fatalf("restore = %+v, %v", restored, err)
	}
	rerun, err := f.app.Promote(ctx, app.PromoteOptions{ProposalID: second.ID, ProjectID: "demo"})
	if err != nil || rerun.RecordMissing || rerun.Record.ID != records[second.ID] {
		t.Fatalf("rerun after restore = %+v, %v", rerun, err)
	}

	// A record without a proposal id is restored as before.
	noteID := f.note(t, "A plain note without a proposal.")
	trash(t, f, noteID)
	if _, err := f.app.RestoreRecord(ctx, "demo", noteID); err != nil {
		t.Fatalf("restore plain note: %v", err)
	}
}

// reopenSummary is the comparable part of a bulk reopen result.
type reopenSummary struct {
	Selected, Reopened, Live, Consolidated, NotSince, Locked, Gone, Failed, Remaining int
}

func reopenSummaryOf(result app.BulkReopenResult) reopenSummary {
	return reopenSummary{
		Selected: result.Selected, Reopened: result.Reopened, Live: result.SkippedLive,
		Consolidated: result.SkippedConsolidated, NotSince: result.SkippedNotTrashedSince,
		Locked: result.SkippedLocked, Gone: result.SkippedGone, Failed: result.Failed, Remaining: result.Remaining,
	}
}

func withReopenDefaults(opts app.BulkReopenOptions) app.BulkReopenOptions {
	if opts.ConnectionID == "" {
		opts.ConnectionID = "mem"
	}
	if opts.MemoryProviders == nil {
		opts.MemoryProviders = memoryProviders
	}
	return opts
}

func bulkReopen(t *testing.T, f *memoryFixture, opts app.BulkReopenOptions) app.BulkReopenResult {
	t.Helper()
	result, err := f.app.BulkReopen(context.Background(), withReopenDefaults(opts))
	if err != nil {
		t.Fatalf("BulkReopen: %v", err)
	}
	return result
}

func (f *memoryFixture) proposalOfID(t *testing.T, id string) domain.Proposal {
	t.Helper()
	proposal, err := f.store.Get(context.Background(), "demo", id)
	if err != nil {
		t.Fatalf("proposal %s: %v", id, err)
	}
	return proposal
}

// liveHolders lists the live notes, decisions and attempts whose
// source.proposal_id is proposalID, whatever their connection.
func liveHolders(t *testing.T, f *memoryFixture, proposalID string) []string {
	t.Helper()
	ctx := context.Background()
	var ids []string
	add := func(source *domain.SourceRef, id string) {
		if source != nil && source.ProposalID == proposalID {
			ids = append(ids, id)
		}
	}
	notes, err := f.store.ListNotes(ctx, "demo")
	if err != nil {
		t.Fatal(err)
	}
	for _, note := range notes {
		add(note.Source, note.ID)
	}
	decisions, err := f.store.ListDecisions(ctx, "demo")
	if err != nil {
		t.Fatal(err)
	}
	for _, decision := range decisions {
		add(decision.Source, decision.ID)
	}
	attempts, err := f.store.ListAttempts(ctx, "demo")
	if err != nil {
		t.Fatal(err)
	}
	for _, attempt := range attempts {
		add(attempt.Source, attempt.ID)
	}
	sort.Strings(ids)
	return ids
}

func domainListPromoted() ports.ProposalListOptions {
	return ports.ProposalListOptions{Statuses: []domain.ProposalStatus{domain.ProposalPromoted}}
}

func domainListPending() ports.ProposalListOptions {
	return ports.ProposalListOptions{Statuses: []domain.ProposalStatus{domain.ProposalPending}}
}

func sortProposals(proposals []domain.Proposal) {
	sort.Slice(proposals, func(i, j int) bool { return proposals[i].ID < proposals[j].ID })
}
