package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/adapters/sqliteindex"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Follow-up F1 of spec S8: a memory item whose external id a record already
// carries is recognised in every project, a trash-only hit is counted as
// removed earlier, the identity map must be usable, and leftover duplicate
// proposals can be dismissed.

// recordFor writes a note in projectID that carries the external id of a
// line of the fixture's memory file, with a text unlike the memory, so only
// the identity map can match it.
func recordFor(t *testing.T, f *memoryFixture, projectID, lineID string) string {
	t.Helper()
	source := domain.SourceRef{ConnectionID: "mem", ExternalID: f.id(lineID)}
	result, err := f.app.Note(context.Background(), app.NoteInput{ProjectID: projectID,
		Title: "Imported earlier " + lineID, Body: "an older wording kept elsewhere for " + lineID, Source: &source})
	if err != nil {
		t.Fatalf("Note: %v", err)
	}
	return result.Note.ID
}

func saveProject(t *testing.T, f *memoryFixture, id string) {
	t.Helper()
	if _, err := f.app.SaveProject(context.Background(), app.ProjectInput{ID: id}); err != nil {
		t.Fatal(err)
	}
}

// reconciles fails when a scanned item is not exactly one disposition.
func reconciles(t *testing.T, counts app.ProposalDigestCounts) {
	t.Helper()
	sum := counts.Duplicates + counts.ImportedElsewhere + counts.RemovedEarlier + counts.TooShort + counts.Skipped +
		counts.Created + counts.Updated + counts.Unchanged
	if sum != counts.Scanned {
		t.Fatalf("dispositions add up to %d, scanned %d: %+v", sum, counts.Scanned, counts)
	}
}

func dryDigest(t *testing.T, f *memoryFixture, proposeRemoved bool) app.ProposalDigest {
	t.Helper()
	digest, err := f.app.ProposalDigest(context.Background(), app.ProposalDigestOptions{
		ConnectionID: "mem", ProjectID: "demo", All: true, ProposeRemoved: proposeRemoved,
	})
	if err != nil {
		t.Fatalf("ProposalDigest: %v", err)
	}
	return digest
}

func reportOf(t *testing.T, f *memoryFixture) app.UnifyConnection {
	t.Helper()
	report, err := f.app.UnifyReport(context.Background(), app.UnifyReportOptions{
		ConnectionID: "mem", ProjectID: "demo", MemoryProviders: memoryProviders, Runs: f.store,
	})
	if err != nil {
		t.Fatalf("UnifyReport: %v", err)
	}
	if len(report.Connections) != 1 {
		t.Fatalf("report = %+v", report)
	}
	return report.Connections[0]
}

func proposedExternalIDs(digest app.ProposalDigest) map[string]bool {
	out := map[string]bool{}
	for _, entry := range digest.Entries {
		out[entry.Proposal.ExternalID] = true
	}
	return out
}

// A memory whose id a live record of another project carries is not
// proposed and is counted as imported elsewhere; the same-project hit stays a
// duplicate; the report shows the same split and leaks neither the other
// project nor the record's text.
func TestMemoryDigestCrossProjectIdentityIsNotProposed(t *testing.T) {
	// Arrange
	f := newBulkFixture(t, bulkFixtureOptions{})
	saveProject(t, f, "zeta-team")
	f.write(t, distinctMemory(1), distinctMemory(2), distinctMemory(3), distinctMemory(4))
	f.run(t)
	recordFor(t, f, "demo", "m-000")
	recordFor(t, f, "zeta-team", "m-001")

	// Act
	digest := dryDigest(t, f, false)
	entry := reportOf(t, f)

	// Assert
	counts := digest.Counts
	if counts.Scanned != 4 || counts.Duplicates != 1 || counts.ImportedElsewhere != 1 || counts.RemovedEarlier != 0 || counts.Created != 2 {
		t.Fatalf("counts = %+v", counts)
	}
	reconciles(t, counts)
	proposed := proposedExternalIDs(digest)
	if proposed[f.id("m-000")] || proposed[f.id("m-001")] || !proposed[f.id("m-002")] || !proposed[f.id("m-003")] {
		t.Fatalf("proposed = %v", proposed)
	}
	if entry.Digest.ImportedElsewhere != 1 || entry.Digest.Duplicates != 1 || entry.Digest.WouldPropose != 2 {
		t.Fatalf("report digest = %+v", entry.Digest)
	}
	want := app.UnifyOverlap{LiveInProject: 1, LiveElsewhere: 1, New: 2}
	if entry.Overlap == nil || *entry.Overlap != want {
		t.Fatalf("overlap = %+v, want %+v", entry.Overlap, want)
	}
	for name, value := range map[string]any{"digest": digest, "report": entry} {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "zeta-team") || strings.Contains(string(data), "older wording") {
			t.Fatalf("%s leaks the other project: %s", name, data)
		}
	}
}

// A memory only a trashed record carries is counted as removed earlier and
// not proposed by default; ProposeRemoved proposes it.
func TestMemoryDigestTrashOnlyIdentityIsRemovedEarlier(t *testing.T) {
	// Arrange
	f := newBulkFixture(t, bulkFixtureOptions{})
	f.write(t, distinctMemory(1), distinctMemory(2))
	f.run(t)
	trash(t, f, recordFor(t, f, "demo", "m-000"))

	// Act
	plain := dryDigest(t, f, false)
	forced := dryDigest(t, f, true)
	entry := reportOf(t, f)

	// Assert
	if plain.Counts.RemovedEarlier != 1 || plain.Counts.Created != 1 || proposedExternalIDs(plain)[f.id("m-000")] {
		t.Fatalf("plain = %+v %v", plain.Counts, proposedExternalIDs(plain))
	}
	if forced.Counts.RemovedEarlier != 0 || forced.Counts.Created != 2 || !proposedExternalIDs(forced)[f.id("m-000")] {
		t.Fatalf("forced = %+v", forced.Counts)
	}
	reconciles(t, plain.Counts)
	reconciles(t, forced.Counts)
	if want := (app.UnifyOverlap{TrashOnly: 1, New: 1}); entry.Overlap == nil || *entry.Overlap != want {
		t.Fatalf("overlap = %+v, want %+v", entry.Overlap, want)
	}
}

// The documented rollback-and-redo flow keeps working: trash the imported
// records, reopen their proposals with --trashed-since, promote again. A
// reopened proposal is proposed by the digest although only the trash
// carries its memory.
func TestImportRollbackAndRedoStillWorks(t *testing.T) {
	// Arrange
	f := newBulkFixture(t, bulkFixtureOptions{})
	proposals, records := promotedMemories(t, f, 3)
	for _, proposal := range proposals {
		trash(t, f, records[proposal.ID])
	}
	afterTrash := dryDigest(t, f, false)

	// Act
	reopened := bulkReopen(t, f, app.BulkReopenOptions{TrashedSince: f.clock, Yes: true})
	afterReopen := dryDigest(t, f, false)
	redo := bulkPromote(t, f, app.BulkPromoteOptions{Yes: true})

	// Assert
	if afterTrash.Counts.Skipped != 3 || afterTrash.Counts.RemovedEarlier != 0 {
		t.Fatalf("after trash = %+v", afterTrash.Counts)
	}
	if reopened.Reopened != 3 {
		t.Fatalf("reopened = %+v", reopened)
	}
	if afterReopen.Counts.Unchanged+afterReopen.Counts.Updated != 3 || afterReopen.Counts.RemovedEarlier != 0 {
		t.Fatalf("after reopen = %+v", afterReopen.Counts)
	}
	reconciles(t, afterTrash.Counts)
	reconciles(t, afterReopen.Counts)
	if redo.Promoted != 3 || len(f.importedRecords(t)) != 3 {
		t.Fatalf("redo = %+v", redo)
	}
	if stage := reportOf(t, f).Stage; stage != app.StagePromoted {
		t.Fatalf("stage = %q", stage)
	}
}

// Merge and consolidation keep the union of external ids on the survivor:
// the absorbed memory stays recognised as live in the project.
func TestMergeAndConsolidationKeepExternalIDs(t *testing.T) {
	t.Run("merge", func(t *testing.T) {
		// Arrange
		f := newBulkFixture(t, bulkFixtureOptions{})
		proposals, records := promotedMemories(t, f, 2)
		survivor, absorbed := records[proposals[0].ID], records[proposals[1].ID]

		// Act
		if _, err := f.app.Merge(context.Background(), app.MergeOptions{
			ProjectID: "demo", Survivor: survivor, Duplicates: []string{absorbed}, Apply: true,
		}); err != nil {
			t.Fatalf("Merge: %v", err)
		}

		// Assert
		assertSurvivorCarries(t, f, survivor, proposals[1].ExternalID)
		// Both proposals are promoted, so the digest (and the overlap read
		// off it) skips both memories; the identity map still names the
		// survivor for the absorbed one.
		if want := (app.UnifyOverlap{Skipped: 2}); *reportOf(t, f).Overlap != want {
			t.Fatalf("overlap = %+v, want %+v", reportOf(t, f).Overlap, want)
		}
	})
	t.Run("consolidation", func(t *testing.T) {
		// Arrange
		ctx := context.Background()
		f := newBulkFixture(t, bulkFixtureOptions{})
		f.write(t, distinctMemory(1), distinctMemory(2))
		f.run(t)
		const title = "Cache invalidation on sync"
		const body = "the cache is invalidated after a successful synchronization, never before"
		ids := make([]string, 0, 2)
		for index, lineID := range []string{"m-000", "m-001"} {
			source := domain.SourceRef{ConnectionID: "mem", ExternalID: f.id(lineID)}
			result, err := f.app.Note(ctx, app.NoteInput{ProjectID: "demo", Title: title + strings.Repeat("!", index),
				Body: body + strings.Repeat(".", index), Source: &source, AllowDuplicate: true})
			if err != nil {
				t.Fatal(err)
			}
			ids = append(ids, result.Note.ID)
		}
		plan, _, err := f.app.Consolidate(ctx, app.ConsolidateOptions{ProjectID: "demo"})
		if err != nil || len(plan.Ops) != 1 {
			t.Fatalf("plan = %+v, %v", plan, err)
		}

		// Act
		_, applied, err := f.app.Consolidate(ctx, app.ConsolidateOptions{ProjectID: "demo", Phase: "apply", Fingerprint: plan.Fingerprint})
		if err != nil || applied == nil || len(applied.Merged) != 1 {
			t.Fatalf("apply = %+v, %v", applied, err)
		}

		// Assert
		survivor := applied.Merged[0].Survivor
		other := ids[0]
		if other == survivor {
			other = ids[1]
		}
		otherLine := map[string]string{ids[0]: "m-000", ids[1]: "m-001"}[other]
		assertSurvivorCarries(t, f, survivor, f.id(otherLine))
		digest := dryDigest(t, f, false)
		if digest.Counts.Duplicates != 2 || digest.Counts.RemovedEarlier != 0 {
			t.Fatalf("digest = %+v", digest.Counts)
		}
		reconciles(t, digest.Counts)
	})
}

func assertSurvivorCarries(t *testing.T, f *memoryFixture, survivor, externalID string) {
	t.Helper()
	matches, err := f.app.FindByExternalID(context.Background(), "", externalID)
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 1 || matches[0].RecordID != survivor || matches[0].ProjectID != "demo" {
		t.Fatalf("matches of %s = %+v, want the survivor %s", externalID, matches, survivor)
	}
}

// --dismiss-duplicates dismisses exactly the proposals refused as exact
// duplicates, records why, is idempotent, and leaves the report with no
// open proposal and the stage promoted; the dry run predicts it.
func TestBulkPromoteDismissDuplicates(t *testing.T) {
	// Arrange
	ctx := context.Background()
	f := newBulkFixture(t, bulkFixtureOptions{})
	texts := []string{distinctMemory(1), distinctMemory(2), distinctMemory(3)}
	f.write(t, texts...)
	f.run(t)
	f.digest(t, true)
	noteID := f.note(t, texts[1]) // curated after the digest: an exact duplicate at write time
	leftover := f.proposalOf(t, "m-001")
	plain := bulkPromote(t, f, app.BulkPromoteOptions{Yes: true})
	stageBefore := reportOf(t, f)

	// Act
	dry := bulkPromote(t, f, app.BulkPromoteOptions{DryRun: true, DismissDuplicates: true})
	written := bulkPromote(t, f, app.BulkPromoteOptions{Yes: true, DismissDuplicates: true})
	again := bulkPromote(t, f, app.BulkPromoteOptions{Yes: true, DismissDuplicates: true})
	stageAfter := reportOf(t, f)

	// Assert
	if plain.Promoted != 2 || plain.SkippedDuplicate != 1 || plain.DismissedDuplicates != 0 {
		t.Fatalf("plain = %+v", plain)
	}
	if stageBefore.Proposals.Pending != 1 || stageBefore.Stage != app.StageProposed {
		t.Fatalf("before = %+v stage %q", stageBefore.Proposals, stageBefore.Stage)
	}
	if dry.SkippedDuplicate != 1 || dry.DismissedDuplicates != 1 || !dry.DryRun {
		t.Fatalf("dry = %+v", dry)
	}
	if written.Selected != 1 || written.SkippedDuplicate != 1 || written.DismissedDuplicates != 1 || written.Failed != 0 {
		t.Fatalf("written = %+v", written)
	}
	stored, err := f.store.Get(ctx, "demo", leftover.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != domain.ProposalDismissed || stored.DismissReason != "duplicate of note "+noteID {
		t.Fatalf("stored = %s %q", stored.Status, stored.DismissReason)
	}
	if again.Selected != 0 || again.DismissedDuplicates != 0 {
		t.Fatalf("again = %+v", again)
	}
	if stageAfter.Proposals.Pending != 0 || stageAfter.Proposals.Dismissed != 1 || stageAfter.Stage != app.StagePromoted {
		t.Fatalf("after = %+v stage %q", stageAfter.Proposals, stageAfter.Stage)
	}
	verify, err := f.app.UnifyVerify(ctx, app.UnifyVerifyOptions{ConnectionID: "mem", ProjectID: "demo",
		ExpectStage: app.VerifyStagePromoted, MemoryProviders: memoryProviders})
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range verify.Checks {
		if (check.ID == app.VerifyStage || check.ID == app.VerifyDigestReconciles) && check.Status != app.VerifyPass {
			t.Fatalf("verify check %+v", check)
		}
	}
}

// plainProposals hides every optional proposal capability (lock, dismiss).
type plainProposals struct{ ports.ProposalStore }

// A store that cannot record a dismissal reason refuses the flag up front.
func TestBulkPromoteDismissDuplicatesNeedsADismisser(t *testing.T) {
	// Arrange
	f := newBulkFixture(t, bulkFixtureOptions{proposals: func(s *fsstore.Store) ports.ProposalStore { return plainProposals{s} }})

	// Act
	_, err := f.app.BulkPromote(context.Background(), withDefaults(app.BulkPromoteOptions{Yes: true, DismissDuplicates: true}))

	// Assert
	if !errors.Is(err, domain.ErrValidation) || !strings.Contains(err.Error(), "dismiss-duplicates") {
		t.Fatalf("err = %v", err)
	}
}

// The digest and the report fail loudly when the identity map cannot work:
// no index at all, or an index that was never built.
func TestMemoryDigestFailsWithoutAUsableIdentityMap(t *testing.T) {
	f := newMemoryFixture(t)
	f.write(t, distinctMemory(1))
	f.run(t)
	cases := map[string]struct {
		index  bool
		detail string
	}{
		"no index":    {false, "no local search index"},
		"never built": {true, "was never built"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			// Arrange
			deps := app.Dependencies{Store: f.store, Items: f.store.Items(), Proposals: f.store,
				Now: func() time.Time { return f.clock }}
			connections, err := fsstore.NewConnectionStore(f.dataDir)
			if err != nil {
				t.Fatal(err)
			}
			deps.Connections = connections
			if tc.index {
				index, err := sqliteindex.Open(filepath.Join(t.TempDir(), "brain.db"))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = index.Close() })
				deps.Index = index
			}
			cfg := config.Default()
			cfg.Mode = config.ModeGit
			cfg.DataDir = f.dataDir
			cfg.User = "alice"
			application := app.New(cfg, deps)

			// Act
			_, digestErr := application.ProposalDigest(context.Background(), app.ProposalDigestOptions{ConnectionID: "mem", ProjectID: "demo", All: true})
			_, reportErr := application.UnifyReport(context.Background(), app.UnifyReportOptions{
				ConnectionID: "mem", ProjectID: "demo", MemoryProviders: memoryProviders})

			// Assert
			for label, err := range map[string]error{"digest": digestErr, "report": reportErr} {
				if !errors.Is(err, app.ErrIdentityMapUnavailable) || !strings.Contains(err.Error(), tc.detail) ||
					!strings.Contains(err.Error(), "brain index --rebuild") {
					t.Fatalf("%s err = %v", label, err)
				}
			}
		})
	}
}
