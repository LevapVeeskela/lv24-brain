package app_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

func seedPromotedMergeFixture(t *testing.T, count int) (*memoryFixture, *countingStore, string, []string, []string) {
	t.Helper()
	ctx := context.Background()
	fixture, counter := countedFixture(t, count)

	// Add background live records across kinds so R > k.
	if _, err := fixture.app.Decision(ctx, app.DecisionInput{
		ProjectID: "demo", Title: "Background decision", Context: "background context",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.app.Attempt(ctx, app.AttemptInput{
		ProjectID: "demo", Title: "Background attempt", Hypothesis: "background hypothesis",
	}); err != nil {
		t.Fatal(err)
	}

	survivorRes, err := fixture.app.Note(ctx, app.NoteInput{
		ProjectID: "demo", Title: "Survivor note", Body: "survivor canonical text",
	})
	if err != nil {
		t.Fatal(err)
	}
	survivor := survivorRes.Note.ID

	res := bulkPromote(t, fixture, app.BulkPromoteOptions{Yes: true})
	if res.Promoted != count || res.Failed != 0 {
		t.Fatalf("bulkPromote(%d) = %+v", count, summaryOf(res))
	}
	proposals, err := fixture.store.List(ctx, "demo", ports.ProposalListOptions{
		Statuses: []domain.ProposalStatus{domain.ProposalPromoted}, ConnectionID: "mem",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(proposals) != count {
		t.Fatalf("promoted proposals = %d, want %d", len(proposals), count)
	}
	dupIDs := make([]string, 0, count)
	proposalIDs := make([]string, 0, count)
	for _, p := range proposals {
		dupIDs = append(dupIDs, p.PromotedRecordID)
		proposalIDs = append(proposalIDs, p.ID)
	}
	return fixture, counter, survivor, dupIDs, proposalIDs
}

func TestRollbackMergeSinglePassCorrectness(t *testing.T) {
	ctx := context.Background()
	fixture, _, survivor, dupIDs, proposalIDs := seedPromotedMergeFixture(t, 5)

	merged, err := fixture.app.Merge(ctx, app.MergeOptions{
		ProjectID:  "demo",
		Survivor:   survivor,
		Duplicates: dupIDs,
		Apply:      true,
	})
	if err != nil || !merged.Applied {
		t.Fatalf("Merge = %+v, %v", merged, err)
	}

	// Clean rollback restores all 5 duplicates and leaves survivor clean.
	rolled, err := fixture.app.RollbackMerge(ctx, merged.Manifest)
	if err != nil {
		t.Fatalf("RollbackMerge: %v", err)
	}
	if rolled.AlreadyRolledBack {
		t.Fatal("first rollback reported AlreadyRolledBack")
	}
	for _, id := range dupIDs {
		if _, err := fixture.app.GetRecord(ctx, "demo", id); err != nil {
			t.Fatalf("restored record %s missing: %v", id, err)
		}
	}
	survRec, err := fixture.app.GetRecord(ctx, "demo", survivor)
	if err != nil {
		t.Fatal(err)
	}
	if len(survRec.MergeInfo().MergedFrom) != 0 {
		t.Fatalf("survivor still has merged_from after rollback: %+v", survRec.MergeInfo())
	}
	// Idempotent repeat.
	repeat, err := fixture.app.RollbackMerge(ctx, merged.Manifest)
	if err != nil || !repeat.AlreadyRolledBack {
		t.Fatalf("second RollbackMerge = %+v, %v; want AlreadyRolledBack", repeat, err)
	}

	// Merge again, reopen one absorbed duplicate's proposal, promote a new live
	// holder, and verify RollbackMerge refuses without restoring anything.
	merged2, err := fixture.app.Merge(ctx, app.MergeOptions{
		ProjectID:  "demo",
		Survivor:   survivor,
		Duplicates: dupIDs,
		Apply:      true,
	})
	if err != nil || !merged2.Applied {
		t.Fatalf("second Merge = %+v, %v", merged2, err)
	}
	conflictProp := proposalIDs[3]
	if _, err := fixture.app.ReopenProposal(ctx, app.ReopenOptions{
		ProposalID: conflictProp,
		ProjectID:  "demo",
	}); err != nil {
		t.Fatalf("ReopenProposal: %v", err)
	}
	holder, err := fixture.app.Promote(ctx, app.PromoteOptions{
		ProposalID: conflictProp,
		ProjectID:  "demo",
		Yes:        true,
	})
	if err != nil {
		t.Fatalf("Promote reopened %s: %v", conflictProp, err)
	}

	_, err = fixture.app.RollbackMerge(ctx, merged2.Manifest)
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("RollbackMerge with live holder err = %v, want ErrConflict", err)
	}
	if !strings.Contains(err.Error(), holder.Record.ID) || !strings.Contains(err.Error(), conflictProp) {
		t.Fatalf("conflict error %q does not name holder %s and proposal %s", err, holder.Record.ID, conflictProp)
	}
	// Nothing was restored: absorbed duplicates remain absent from live records.
	for _, id := range dupIDs {
		if _, err := fixture.app.GetRecord(ctx, "demo", id); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("refused rollback restored %s (err=%v)", id, err)
		}
	}
}

func TestRollbackMergeProposalCheckIsSinglePass(t *testing.T) {
	ctx := context.Background()
	measure := func(k int) map[string]int {
		fixture, counter, survivor, dupIDs, _ := seedPromotedMergeFixture(t, k)
		merged, err := fixture.app.Merge(ctx, app.MergeOptions{
			ProjectID:  "demo",
			Survivor:   survivor,
			Duplicates: dupIDs,
			Apply:      true,
		})
		if err != nil || !merged.Applied {
			t.Fatalf("Merge(%d) = %+v, %v", k, merged, err)
		}
		counter.reset()
		if _, err := fixture.app.RollbackMerge(ctx, merged.Manifest); err != nil {
			t.Fatalf("RollbackMerge(%d): %v", k, err)
		}
		calls := counter.reset()
		for _, id := range dupIDs {
			if _, err := fixture.app.GetRecord(ctx, "demo", id); err != nil {
				t.Fatalf("restored record %s missing: %v", id, err)
			}
		}
		return calls
	}

	smallCalls := measure(3)
	largeCalls := measure(30)

	// Each kind is listed at most twice during RollbackMerge: once by the
	// single-pass proposal check and once by the post-rollback Reindex,
	// regardless of whether k is 3 or 30.
	for _, kind := range []string{ports.RecordDecision, ports.RecordAttempt, ports.RecordNote} {
		if smallCalls[kind] > 2 {
			t.Fatalf("RollbackMerge(k=3) listed %s %d times, want <= 2", kind, smallCalls[kind])
		}
		if largeCalls[kind] > 2 {
			t.Fatalf("RollbackMerge(k=30) listed %s %d times, want <= 2 (single pass, not O(k*R))", kind, largeCalls[kind])
		}
		if largeCalls[kind] != smallCalls[kind] {
			t.Fatalf("RollbackMerge listings for %s grew with k: k=3 -> %d, k=30 -> %d", kind, smallCalls[kind], largeCalls[kind])
		}
	}
}
