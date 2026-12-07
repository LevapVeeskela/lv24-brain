package app_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/adapters/journal"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// getHook runs before once, on the first Get of proposal id: in a bulk
// reopen that Get is the re-read under the proposal lock, after the live
// index was built.
type getHook struct {
	*fsstore.Store
	id     string
	once   sync.Once
	before func()
}

func (h *getHook) Get(ctx context.Context, projectID, id string) (domain.Proposal, error) {
	if id == h.id && h.before != nil {
		h.once.Do(h.before)
	}
	return h.Store.Get(ctx, projectID, id)
}

// hookedFixture builds a bulk fixture whose proposal store is wrapped by wrap.
func hookedFixture(t *testing.T, wrap func(*fsstore.Store) ports.ProposalStore) *memoryFixture {
	t.Helper()
	return newBulkFixture(t, bulkFixtureOptions{proposals: wrap})
}

// A record that became live again between the index and the lock (restored,
// or the proposal promoted again to another record) is skipped as live: the
// scan under the lock wins over the index.
func TestBulkReopenRescansUnderTheLock(t *testing.T) {
	ctx := context.Background()
	for _, scenario := range []string{"restored", "promoted elsewhere"} {
		t.Run(scenario, func(t *testing.T) {
			// Arrange
			hook := &getHook{}
			f := hookedFixture(t, func(store *fsstore.Store) ports.ProposalStore {
				hook.Store = store
				return hook
			})
			proposals, records := promotedMemories(t, f, 2)
			target, other := proposals[0], proposals[1]
			trash(t, f, records[target.ID])
			trash(t, f, records[other.ID])
			hook.id = target.ID
			var newID string
			hook.before = func() {
				oldID := records[target.ID]
				if scenario == "restored" {
					if err := f.store.RestoreRecord(ctx, "demo", ports.RecordNote, oldID); err != nil {
						t.Error(err)
					}
					return
				}
				// Another writer reopened the proposal and promoted it to a new
				// record; the end state is written directly, because this
				// goroutine already holds the proposal lock.
				note, err := f.app.Note(ctx, app.NoteInput{
					ProjectID: "demo", Title: "Promoted again", Body: "Promoted again.",
					Source: &domain.SourceRef{ConnectionID: "mem", ProposalID: target.ID},
				})
				if err != nil {
					t.Error(err)
					return
				}
				newID = note.Note.ID
				if _, err := f.store.ReopenProposal(ctx, "demo", target.ID, oldID); err != nil {
					t.Error(err)
				}
				if _, err := f.store.SetStatus(ctx, "demo", target.ID, domain.ProposalPromoted, newID); err != nil {
					t.Error(err)
				}
			}

			// Act
			result := bulkReopen(t, f, app.BulkReopenOptions{ProjectID: "demo", Yes: true})

			// Assert
			if got, want := reopenSummaryOf(result), (reopenSummary{Selected: 2, Reopened: 1, Live: 1}); got != want {
				t.Fatalf("summary = %+v, want %+v", got, want)
			}
			if !reflect.DeepEqual(result.ProposalIDs, []string{other.ID}) {
				t.Fatalf("reopened = %v, want [%s]", result.ProposalIDs, other.ID)
			}
			stored := f.proposalOfID(t, target.ID)
			if stored.StatusOrPending() != domain.ProposalPromoted {
				t.Fatalf("target status = %q, want promoted", stored.Status)
			}
			holders := liveHolders(t, f, target.ID)
			want := records[target.ID]
			if newID != "" {
				want = newID
			}
			if !reflect.DeepEqual(holders, []string{want}) || stored.PromotedRecordID != want {
				t.Fatalf("holders = %v, promoted to %s, want %s", holders, stored.PromotedRecordID, want)
			}
		})
	}
}

// A proposal reopened by another writer after the listing is skipped_locked;
// a proposal file deleted after the listing is skipped_gone.
func TestBulkReopenCountsLockedAndGone(t *testing.T) {
	ctx := context.Background()
	hook := &listHook{}
	f := hookedFixture(t, func(store *fsstore.Store) ports.ProposalStore {
		hook.Store = store
		return hook
	})
	proposals, records := promotedMemories(t, f, 3)
	for _, proposal := range proposals {
		trash(t, f, records[proposal.ID])
	}
	locked, gone := proposals[0], proposals[1]
	hook.after = func() {
		if _, err := f.store.ReopenProposal(ctx, "demo", locked.ID, records[locked.ID]); err != nil {
			t.Error(err)
		}
		if err := os.Remove(filepath.Join(f.store.Root(), "proposals", "demo", gone.ID+".md")); err != nil {
			t.Error(err)
		}
	}

	result := bulkReopen(t, f, app.BulkReopenOptions{ProjectID: "demo", Yes: true})

	if got, want := reopenSummaryOf(result), (reopenSummary{Selected: 3, Reopened: 1, Locked: 1, Gone: 1}); got != want {
		t.Fatalf("summary = %+v %+v, want %+v", got, result.Failures, want)
	}
	if !reflect.DeepEqual(result.ProposalIDs, []string{proposals[2].ID}) ||
		!reflect.DeepEqual(result.RecordIDs, []string{records[proposals[2].ID]}) {
		t.Fatalf("ids = %v %v", result.ProposalIDs, result.RecordIDs)
	}
}

// Bulk reopen leaves alone a record a merge absorbed and a record an applied
// consolidation archived; the single path reopens them and says so.
func TestBulkReopenSkipsConsolidatedRecords(t *testing.T) {
	// Arrange
	ctx := context.Background()
	f := newBulkFixture(t, bulkFixtureOptions{})
	proposals, records := promotedMemories(t, f, 4)
	survivor, merged, archived, plain := proposals[0], proposals[1], proposals[2], proposals[3]
	if _, err := f.app.Merge(ctx, app.MergeOptions{
		ProjectID: "demo", Survivor: records[survivor.ID], Duplicates: []string{records[merged.ID]}, Apply: true,
	}); err != nil {
		t.Fatalf("Merge: %v", err)
	}
	trash(t, f, records[archived.ID])
	if _, err := f.store.SaveConsolidationManifest(ctx, ports.ConsolidationManifest{
		Version: 1, CreatedAt: f.clock, Status: ports.ConsolidationApplied,
		Ops: []ports.ConsolidationOp{{
			Op: "archive-" + records[archived.ID], Kind: "archive", ProjectID: "demo",
			RecordKind: ports.RecordNote, IDs: []string{records[archived.ID]},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	trash(t, f, records[plain.ID])
	before := snapshotDir(t, f.dataDir)

	// Act
	dry := bulkReopen(t, f, app.BulkReopenOptions{DryRun: true})
	afterDry := snapshotDir(t, f.dataDir)
	written := bulkReopen(t, f, app.BulkReopenOptions{Yes: true})
	single := reopen(t, f, merged.ID)
	singleArchived := reopen(t, f, archived.ID)

	// Assert
	want := reopenSummary{Selected: 4, Reopened: 1, Live: 1, Consolidated: 2}
	for name, result := range map[string]app.BulkReopenResult{"dry": dry, "written": written} {
		if got := reopenSummaryOf(result); got != want {
			t.Fatalf("%s = %+v, want %+v", name, got, want)
		}
		if !reflect.DeepEqual(result.ProposalIDs, []string{plain.ID}) ||
			!reflect.DeepEqual(result.RecordIDs, []string{records[plain.ID]}) {
			t.Fatalf("%s ids = %v %v", name, result.ProposalIDs, result.RecordIDs)
		}
	}
	if !reflect.DeepEqual(before, afterDry) {
		t.Fatal("a dry-run bulk reopen changed the data directory")
	}
	if single.MergedInto != records[survivor.ID] || single.Record.ID != records[merged.ID] || single.Already {
		t.Fatalf("single reopen of a merged record = %+v", single)
	}
	if singleArchived.ArchivedBy == "" || singleArchived.MergedInto != "" {
		t.Fatalf("single reopen of an archived record = %+v", singleArchived)
	}
}

// --trashed-since keeps only records whose trash event the journal shows at
// or after the instant; a record trashed without a journal entry, or with no
// trash copy, is skipped_not_trashed_since.
func TestBulkReopenTrashedSince(t *testing.T) {
	// Arrange
	ctx := context.Background()
	f := newBulkFixture(t, bulkFixtureOptions{})
	proposals, records := promotedMemories(t, f, 3)
	journaled, unjournaled, noCopy := proposals[0], proposals[1], proposals[2]
	// The trash copy goes first: trashed notes of one day can share a file.
	trash(t, f, records[noCopy.ID])
	removeTrashCopy(t, f, records[noCopy.ID])
	trash(t, f, records[journaled.ID])
	if err := f.store.TrashRecord(ctx, "demo", ports.RecordNote, records[unjournaled.ID]); err != nil {
		t.Fatal(err)
	}

	// Act
	later := bulkReopen(t, f, app.BulkReopenOptions{TrashedSince: f.clock.Add(time.Hour), DryRun: true})
	window := bulkReopen(t, f, app.BulkReopenOptions{TrashedSince: f.clock, Yes: true})

	// Assert
	if got, want := reopenSummaryOf(later), (reopenSummary{Selected: 3, NotSince: 3}); got != want {
		t.Fatalf("later = %+v, want %+v", got, want)
	}
	if got, want := reopenSummaryOf(window), (reopenSummary{Selected: 3, Reopened: 1, NotSince: 2}); got != want {
		t.Fatalf("window = %+v, want %+v", got, want)
	}
	if !reflect.DeepEqual(window.ProposalIDs, []string{journaled.ID}) {
		t.Fatalf("reopened = %v, want [%s]", window.ProposalIDs, journaled.ID)
	}
}

// Restore and a new promotion of one reopened proposal racing under the
// proposal lock never leave two live records holding it.
func TestConcurrentRestoreAndPromoteKeepOneHolder(t *testing.T) {
	ctx := context.Background()
	f := newBulkFixture(t, bulkFixtureOptions{})
	proposals, records := promotedMemories(t, f, 1)
	proposal := proposals[0]
	trash(t, f, records[proposal.ID])
	reopen(t, f, proposal.ID)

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
				_, errs[i] = f.app.RestoreRecord(ctx, "demo", records[proposal.ID])
				if errors.Is(errs[i], domain.ErrConflict) || errors.Is(errs[i], domain.ErrNotFound) {
					errs[i] = nil // another record holds it, or it was restored already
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
	if holders := liveHolders(t, f, proposal.ID); len(holders) != 1 {
		t.Fatalf("live records for one proposal = %v, want exactly one", holders)
	}
}

// A merge rollback that would bring back a record whose proposal another live
// record now holds is refused before any write, for notes and decisions.
func TestMergeRollbackRefusesASecondHolder(t *testing.T) {
	for kind, texts := range map[string][]string{
		"note": {distinctMemory(100), distinctMemory(101)},
		"decision": {
			"We decided to keep the cache on disk because restarts were slow.",
			"We decided to sign every release tag because a mirror served a tampered build.",
		},
	} {
		t.Run(kind, func(t *testing.T) {
			// Arrange
			ctx := context.Background()
			f := newBulkFixture(t, bulkFixtureOptions{})
			proposals, records := promotedTexts(t, f, texts)
			survivor, merged := proposals[0], proposals[1]
			if !strings.HasPrefix(records[merged.ID], kind+"-") {
				t.Fatalf("promoted record %s, want a %s", records[merged.ID], kind)
			}
			result, err := f.app.Merge(ctx, app.MergeOptions{
				ProjectID: "demo", Survivor: records[survivor.ID], Duplicates: []string{records[merged.ID]}, Apply: true,
			})
			if err != nil {
				t.Fatalf("Merge: %v", err)
			}
			reopen(t, f, merged.ID)
			again, err := f.app.Promote(ctx, app.PromoteOptions{ProposalID: merged.ID, ProjectID: "demo", Yes: true})
			if err != nil {
				t.Fatal(err)
			}
			before := snapshotDir(t, f.dataDir)

			// Act
			_, err = f.app.RollbackMerge(ctx, result.Manifest)

			// Assert
			if !errors.Is(err, domain.ErrConflict) || !strings.Contains(err.Error(), again.Record.ID) ||
				!strings.Contains(err.Error(), records[merged.ID]) {
				t.Fatalf("rollback error = %v, want a conflict naming %s and %s", err, records[merged.ID], again.Record.ID)
			}
			if after := snapshotDir(t, f.dataDir); !reflect.DeepEqual(before, after) {
				t.Fatal("a refused merge rollback changed the data directory")
			}
		})
	}
}

// A consolidation manifest that cannot be parsed stops bulk reopen before any
// write: skipping it would make its archived records look like ordinary
// trash. A single reopen still runs and carries a warning.
func TestBulkReopenRefusesAnUnreadableConsolidationManifest(t *testing.T) {
	// Arrange
	ctx := context.Background()
	f := newBulkFixture(t, bulkFixtureOptions{})
	proposals, records := promotedMemories(t, f, 2)
	for _, proposal := range proposals {
		trash(t, f, records[proposal.ID])
	}
	dir := filepath.Join(f.dataDir, "backups", "consolidate-20261206T120000Z")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := snapshotDir(t, f.dataDir)

	// Act
	_, bulkErr := f.app.BulkReopen(ctx, withReopenDefaults(app.BulkReopenOptions{Yes: true}))
	afterBulk := snapshotDir(t, f.dataDir)
	single, singleErr := f.app.ReopenProposal(ctx, app.ReopenOptions{ProposalID: proposals[0].ID, ProjectID: "demo"})

	// Assert
	if bulkErr == nil || !strings.Contains(bulkErr.Error(), "backups/consolidate-20261206T120000Z/manifest.json") ||
		!strings.Contains(bulkErr.Error(), "nothing was reopened") || strings.Contains(bulkErr.Error(), f.dataDir) {
		t.Fatalf("bulk error = %v, want the manifest reference and no machine path", bulkErr)
	}
	if !reflect.DeepEqual(before, afterBulk) {
		t.Fatal("a refused bulk reopen changed the data directory")
	}
	if singleErr != nil || single.Already || single.Proposal.StatusOrPending() != domain.ProposalPending ||
		!strings.Contains(single.HistoryWarning, "manifest.json") {
		t.Fatalf("single reopen = %+v, %v; want reopened with a history warning", single, singleErr)
	}
}

// An idea proposal is a conflict, like a dismissed one.
func TestReopenRefusesAnIdeaProposal(t *testing.T) {
	ctx := context.Background()
	f := newBulkFixture(t, bulkFixtureOptions{})
	proposed, err := f.app.ProposeIdea(ctx, app.IdeaProposalInput{ProjectID: "demo", Title: "Dark theme"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.Promote(ctx, app.PromoteOptions{ProposalID: proposed.Proposal.ID, ProjectID: "demo", Yes: true}); err != nil {
		t.Fatalf("promote idea: %v", err)
	}

	_, err = f.app.ReopenProposal(ctx, app.ReopenOptions{ProposalID: proposed.Proposal.ID, ProjectID: "demo"})

	if !errors.Is(err, domain.ErrConflict) || !strings.Contains(err.Error(), "idea") {
		t.Fatalf("idea reopen error = %v, want a conflict", err)
	}
}

// removeTrashCopy deletes the trash file of recordID (found by the
// id inside the file) under the project's trash directory.
func removeTrashCopy(t *testing.T, f *memoryFixture, recordID string) {
	t.Helper()
	removed := 0
	root := filepath.Join(f.dataDir, "projects", "demo", "trash")
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil || !strings.Contains(string(raw), recordID) {
			return err
		}
		removed++
		return os.Remove(path)
	})
	if err != nil || removed != 1 {
		t.Fatalf("remove trash copy of %s: removed %d, %v", recordID, removed, err)
	}
	if got := trashedIDs(t, f); strings.Contains(strings.Join(got, " "), recordID) {
		t.Fatalf("trash still lists %s", recordID)
	}
}

// appendTrashEvents writes n synthetic trash events of the project straight
// through the journal port, at the times at(i), for records that do not
// exist: they make the journal larger than one read page without trashing
// n real records.
func appendTrashEvents(t *testing.T, f *memoryFixture, n int, at func(i int) time.Time) {
	t.Helper()
	log := journal.New(f.dataDir)
	for i := range n {
		if err := log.Append(context.Background(), ports.JournalEntry{
			Time: at(i), Event: app.JournalTrash, User: "alice", Project: "demo", ID: fmt.Sprintf("note-synthetic-%04d", i),
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// --trashed-since pages backward through a journal of more than one read
// page and loses no record: neither when a page boundary splits entries that
// share a timestamp among the newer events, nor when it falls inside the
// group of events at the time the real records were trashed.
func TestBulkReopenTrashedSincePagesThroughALargeJournal(t *testing.T) {
	for name, newer := range map[string]int{"boundary among newer pairs": 1201, "boundary at the trash time": 999} {
		t.Run(name, func(t *testing.T) {
			// Arrange: 3 real records trashed at the fixture clock, 7 more
			// events at that same instant, and `newer` later events in pairs.
			f := newBulkFixture(t, bulkFixtureOptions{})
			proposals, records := promotedMemories(t, f, 3)
			for _, proposal := range proposals {
				trash(t, f, records[proposal.ID])
			}
			appendTrashEvents(t, f, 7, func(int) time.Time { return f.clock })
			appendTrashEvents(t, f, newer, func(i int) time.Time {
				return f.clock.Add(time.Duration(1+i/2) * time.Second)
			})
			started := time.Now()

			// Act
			dry := bulkReopen(t, f, app.BulkReopenOptions{TrashedSince: f.clock, DryRun: true})
			written := bulkReopen(t, f, app.BulkReopenOptions{TrashedSince: f.clock, Yes: true})

			// Assert
			t.Logf("two bulk reopens over %d journal events: %s", 3+7+newer, time.Since(started))
			want := reopenSummary{Selected: 3, Reopened: 3}
			for label, result := range map[string]app.BulkReopenResult{"dry": dry, "written": written} {
				if got := reopenSummaryOf(result); got != want {
					t.Fatalf("%s = %+v, want %+v", label, got, want)
				}
			}
		})
	}
}

// A full page that cannot reach further back (more than a page of trash
// events at one instant) is refused instead of reopening fewer records.
func TestBulkReopenTrashedSinceRefusesAJournalItCannotPage(t *testing.T) {
	f := newBulkFixture(t, bulkFixtureOptions{})
	proposals, records := promotedMemories(t, f, 1)
	trash(t, f, records[proposals[0].ID])
	appendTrashEvents(t, f, 1001, func(int) time.Time { return f.clock.Add(time.Hour) })
	before := snapshotDir(t, f.dataDir)

	_, err := f.app.BulkReopen(context.Background(), withReopenDefaults(app.BulkReopenOptions{TrashedSince: f.clock, Yes: true}))

	if err == nil || !strings.Contains(err.Error(), "cannot be read completely") {
		t.Fatalf("error = %v, want the no-progress refusal", err)
	}
	if after := snapshotDir(t, f.dataDir); !reflect.DeepEqual(before, after) {
		t.Fatal("a refused bulk reopen changed the data directory")
	}
	if stored := f.proposalOfID(t, proposals[0].ID); stored.StatusOrPending() != domain.ProposalPromoted {
		t.Fatalf("status = %q, want promoted", stored.Status)
	}
}
