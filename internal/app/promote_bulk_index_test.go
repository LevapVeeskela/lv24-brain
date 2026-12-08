package app_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// countingStore counts the full project listings of decisions, attempts and
// notes; everything else goes to the real store.
type countingStore struct {
	*fsstore.Store
	mu    sync.Mutex
	calls map[string]int
}

func (c *countingStore) add(kind string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.calls == nil {
		c.calls = map[string]int{}
	}
	c.calls[kind]++
}

func (c *countingStore) reset() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := map[string]int{
		ports.RecordDecision: c.calls[ports.RecordDecision],
		ports.RecordAttempt:  c.calls[ports.RecordAttempt],
		ports.RecordNote:     c.calls[ports.RecordNote],
	}
	c.calls = nil
	return out
}

func (c *countingStore) ListDecisions(ctx context.Context, projectID string) ([]domain.Decision, error) {
	c.add(ports.RecordDecision)
	return c.Store.ListDecisions(ctx, projectID)
}

func (c *countingStore) ListAttempts(ctx context.Context, projectID string) ([]domain.Attempt, error) {
	c.add(ports.RecordAttempt)
	return c.Store.ListAttempts(ctx, projectID)
}

func (c *countingStore) ListNotes(ctx context.Context, projectID string) ([]domain.Note, error) {
	c.add(ports.RecordNote)
	return c.Store.ListNotes(ctx, projectID)
}

func (c *countingStore) ListHandoffs(ctx context.Context, projectID string) ([]domain.Handoff, error) {
	c.add(ports.RecordHandoff)
	return c.Store.ListHandoffs(ctx, projectID)
}

func (c *countingStore) AppendNote(ctx context.Context, note domain.Note) (domain.SyncRevision, error) {
	c.add("append:" + ports.RecordNote)
	return c.Store.AppendNote(ctx, note)
}

// countedFixture is a bulk fixture of count distinct note memories whose
// application reads records through a countingStore.
func countedFixture(t *testing.T, count int) (*memoryFixture, *countingStore) {
	t.Helper()
	counter := &countingStore{}
	fixture := newBulkFixture(t, bulkFixtureOptions{store: func(store *fsstore.Store) ports.Store {
		counter.Store = store
		return counter
	}})
	texts := make([]string, count)
	for index := range texts {
		texts[index] = distinctMemory(index)
	}
	fixture.write(t, texts...)
	fixture.run(t)
	fixture.digest(t, true)
	return fixture, counter
}

// writeListings is what one ordinary note write lists by itself (its own
// duplicate and relation checks).
func writeListings(t *testing.T, fixture *memoryFixture, counter *countingStore) map[string]int {
	t.Helper()
	counter.reset()
	fixture.note(t, distinctMemory(900))
	return counter.reset()
}

// Point 5: the number of full project listings a bulk run makes (both for
// record-first lookups and for write-time candidate/duplicate checks) does not
// grow with the number of proposals. Both dry and real runs are constant per
// kind.
func TestBulkPromoteListingsDoNotGrowWithProposals(t *testing.T) {
	const small, large = 3, 12
	type counts struct{ dry, real, write map[string]int }
	measure := func(n int) counts {
		fixture, counter := countedFixture(t, n)
		counter.reset()
		if got := bulkPromote(t, fixture, app.BulkPromoteOptions{DryRun: true}); got.Promoted != n {
			t.Fatalf("dry run of %d = %+v", n, summaryOf(got))
		}
		dry := counter.reset()
		if got := bulkPromote(t, fixture, app.BulkPromoteOptions{Yes: true}); got.Promoted != n || got.Failed != 0 {
			t.Fatalf("run of %d = %+v", n, summaryOf(got))
		}
		real := counter.reset()
		return counts{dry: dry, real: real, write: writeListings(t, fixture, counter)}
	}
	few, many := measure(small), measure(large)

	if !reflect.DeepEqual(few.dry, many.dry) {
		t.Fatalf("dry-run listings grow with proposals: %d proposals %v, %d proposals %v", small, few.dry, large, many.dry)
	}
	if !reflect.DeepEqual(few.real, many.real) {
		t.Fatalf("real-run listings grow with proposals: %d proposals %v, %d proposals %v", small, few.real, large, many.real)
	}
	for kind, perWrite := range many.write {
		if few.write[kind] != perWrite {
			t.Fatalf("write cost of %s differs between fixtures: %d vs %d", kind, few.write[kind], perWrite)
		}
	}
	if many.write[ports.RecordNote] != 1 {
		t.Fatalf("single note write listed notes %d times, want 1", many.write[ports.RecordNote])
	}
	for _, kind := range []string{ports.RecordDecision, ports.RecordAttempt, ports.RecordNote} {
		if many.dry[kind] > 2 {
			t.Fatalf("dry run lists %s %d times, want at most the dedup load and the index", kind, many.dry[kind])
		}
		if many.real[kind] > 2 {
			t.Fatalf("real run lists %s %d times, want at most one promoted index and one write candidate index load", kind, many.real[kind])
		}
	}
}

// mixedFixture builds the mixed proposal set of the equivalence tests on one
// memory file, so two fixtures share proposal ids:
//
//	m-000 fresh note, m-001 fresh decision,
//	m-002 repair: a note already holds its proposal id, proposal still pending,
//	m-003 already promoted, m-004 dismissed (neither is selected),
//	m-005 repair across kinds: a decision and a note both hold its id,
//	m-006 and m-007 would produce the same record (the second is a duplicate).
func mixedFixture(t *testing.T, file string) *memoryFixture {
	t.Helper()
	ctx := context.Background()
	fixture := newBulkFixture(t, bulkFixtureOptions{memoryFile: file})
	fixture.write(t, distinctMemory(0), decisionMemory(1), distinctMemory(2), distinctMemory(3),
		distinctMemory(4), distinctMemory(5), distinctMemory(6), distinctMemory(6))
	fixture.run(t)
	fixture.digest(t, true)
	sourceOf := func(lineID string) *domain.SourceRef {
		proposal := fixture.proposalOf(t, lineID)
		return &domain.SourceRef{ProjectID: "demo", ConnectionID: "mem", ExternalID: proposal.ExternalID, ProposalID: proposal.ID}
	}
	if _, err := fixture.app.Note(ctx, app.NoteInput{ProjectID: "demo", Title: distinctMemory(102), Body: distinctMemory(102),
		Source: sourceOf("m-002")}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.app.Decision(ctx, app.DecisionInput{ProjectID: "demo", Title: distinctMemory(105),
		Context: distinctMemory(105), Source: sourceOf("m-005")}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.app.Note(ctx, app.NoteInput{ProjectID: "demo", Title: distinctMemory(205), Body: distinctMemory(205),
		Source: sourceOf("m-005")}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.app.Promote(ctx, app.PromoteOptions{ProposalID: fixture.proposalOf(t, "m-003").ID, ProjectID: "demo", Yes: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.app.Promote(ctx, app.PromoteOptions{ProposalID: fixture.proposalOf(t, "m-004").ID, ProjectID: "demo", Dismiss: true}); err != nil {
		t.Fatal(err)
	}
	return fixture
}

// proposalOutcome is the observable state of one proposal after a run.
type proposalOutcome struct {
	Status      domain.ProposalStatus
	RecordKind  string
	RecordTitle string
	Records     int
}

// outcomes reads, per memory line, the proposal status, the kind and title of
// the record it points to, and how many records hold its proposal id.
func outcomes(t *testing.T, fixture *memoryFixture) map[string]proposalOutcome {
	t.Helper()
	byID := map[string]app.Record{}
	perProposal := map[string]int{}
	for _, record := range fixture.importedRecords(t) {
		byID[record.Summary().ID] = record
		perProposal[record.Source().ProposalID]++
	}
	out := map[string]proposalOutcome{}
	for _, lineID := range []string{"m-000", "m-001", "m-002", "m-003", "m-004", "m-005", "m-006", "m-007"} {
		proposal := fixture.proposalOf(t, lineID)
		outcome := proposalOutcome{Status: proposal.StatusOrPending(), Records: perProposal[proposal.ID]}
		if record, ok := byID[proposal.PromotedRecordID]; ok {
			outcome.RecordKind, outcome.RecordTitle = record.Kind, record.Summary().Title
		}
		out[lineID] = outcome
	}
	return out
}

// Points 1 and 2: on the mixed set the bulk run (one index for the run), its
// dry run and promoting the same proposals one by one through `brain promote`
// (one index per call, i.e. the former per-proposal scan) end in the same
// state; the repair cases are repaired to the existing record (the decision
// wins across kinds) and never get a second record.
func TestBulkPromoteIndexMatchesOneByOnePromotion(t *testing.T) {
	ctx := context.Background()
	file := filepath.Join(t.TempDir(), "memories.jsonl")
	bulk, single := mixedFixture(t, file), mixedFixture(t, file)

	preview := bulkPromote(t, bulk, app.BulkPromoteOptions{DryRun: true})
	result := bulkPromote(t, bulk, app.BulkPromoteOptions{Yes: true})

	selected, err := single.store.List(ctx, "demo", ports.ProposalListOptions{
		Statuses: []domain.ProposalStatus{domain.ProposalPending, domain.ProposalStale}, ConnectionID: "mem",
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Slice(selected, func(i, j int) bool { return selected[i].ID < selected[j].ID })
	for _, proposal := range selected {
		_, err := single.app.Promote(ctx, app.PromoteOptions{ProposalID: proposal.ID, ProjectID: "demo", Yes: true})
		if err != nil && !errors.Is(err, domain.ErrDuplicate) {
			t.Fatalf("promote %s: %v", proposal.ID, err)
		}
	}

	want := bulkSummary{Selected: 6, Promoted: 5, Duplicate: 1}
	if got := summaryOf(result); got != want || len(result.RecordIDs) != 5 {
		t.Fatalf("bulk = %+v (%d ids), want %+v", got, len(result.RecordIDs), want)
	}
	if got := summaryOf(preview); got != want {
		t.Fatalf("dry run = %+v, want the real run %+v", got, want)
	}
	got, expected := outcomes(t, bulk), outcomes(t, single)
	if !reflect.DeepEqual(got, expected) {
		t.Fatalf("bulk outcomes differ from one-by-one promotion:\nbulk   %+v\nsingle %+v", got, expected)
	}
	repaired := got["m-002"]
	if repaired.Status != domain.ProposalPromoted || repaired.Records != 1 || !strings.HasPrefix(repaired.RecordTitle, "Memory 102 ") {
		t.Fatalf("m-002 = %+v, want repaired to the existing note and no second record", repaired)
	}
	across := got["m-005"]
	if across.Status != domain.ProposalPromoted || across.Records != 2 || across.RecordKind != ports.RecordDecision ||
		!strings.HasPrefix(across.RecordTitle, "Memory 105 ") {
		t.Fatalf("m-005 = %+v, want repaired to the existing decision and no new record", across)
	}
	if got["m-003"].Records != 1 || got["m-004"].Status != domain.ProposalDismissed {
		t.Fatalf("finished proposals changed: m-003 %+v, m-004 %+v", got["m-003"], got["m-004"])
	}
	duplicates := 0
	for _, lineID := range []string{"m-006", "m-007"} {
		if got[lineID].Status == domain.ProposalPending {
			duplicates++
		}
	}
	if duplicates != 1 {
		t.Fatalf("same-record pair = %+v / %+v, want one promoted and one left pending", got["m-006"], got["m-007"])
	}

	again := bulkPromote(t, bulk, app.BulkPromoteOptions{Yes: true})
	if got := summaryOf(again); got != (bulkSummary{Selected: 1, Duplicate: 1}) {
		t.Fatalf("second run = %+v, want only the duplicate left", got)
	}
}

// Point 3 end to end: a run that resumes after a partial (limited) run sees
// the records the first run wrote and the repair case, and every proposal
// ends with exactly one record of its own.
func TestBulkPromoteIndexAcrossLimitedRuns(t *testing.T) {
	ctx := context.Background()
	fixture, _ := countedFixture(t, 6)
	pending := fixture.proposalOf(t, "m-004")
	if _, err := fixture.app.Note(ctx, app.NoteInput{ProjectID: "demo", Title: distinctMemory(104), Body: distinctMemory(104),
		Source: &domain.SourceRef{ProjectID: "demo", ConnectionID: "mem", ExternalID: pending.ExternalID, ProposalID: pending.ID}}); err != nil {
		t.Fatal(err)
	}

	first := bulkPromote(t, fixture, app.BulkPromoteOptions{Limit: 2, Yes: true})
	rest := bulkPromote(t, fixture, app.BulkPromoteOptions{Yes: true})

	if got, want := summaryOf(first), (bulkSummary{Selected: 6, Promoted: 2, Remaining: 4}); got != want {
		t.Fatalf("first = %+v, want %+v", got, want)
	}
	if got, want := summaryOf(rest), (bulkSummary{Selected: 4, Promoted: 4}); got != want {
		t.Fatalf("rest = %+v, want %+v", got, want)
	}
	perProposal := map[string]int{}
	for _, record := range fixture.importedRecords(t) {
		perProposal[record.Source().ProposalID]++
	}
	if len(perProposal) != 6 {
		t.Fatalf("records cover %d proposals, want 6", len(perProposal))
	}
	for proposalID, count := range perProposal {
		if count != 1 {
			t.Fatalf("proposal %s has %d records", proposalID, count)
		}
	}
	if stored := fixture.proposalOf(t, "m-004"); stored.Status != domain.ProposalPromoted {
		t.Fatalf("repair case = %q, want promoted", stored.Status)
	}
}

// TestBulkPromoteWriteCandidateIndexScaleRatio checks that scaling proposals
// 10x leaves store listing calls constant (ratio 1.0, O(1) per kind) instead of
// growing linearly/quadratically with N, while still writing all N records.
func TestBulkPromoteWriteCandidateIndexScaleRatio(t *testing.T) {
	const small, large = 15, 150
	measure := func(n int) (listings int, appends int) {
		fixture, counter := countedFixture(t, n)
		counter.reset()
		got := bulkPromote(t, fixture, app.BulkPromoteOptions{Yes: true})
		if got.Promoted != n || got.Failed != 0 {
			t.Fatalf("bulkPromote(%d) = %+v", n, summaryOf(got))
		}
		counter.mu.Lock()
		defer counter.mu.Unlock()
		listings = counter.calls[ports.RecordNote] +
			counter.calls[ports.RecordDecision] +
			counter.calls[ports.RecordAttempt] +
			counter.calls[ports.RecordHandoff]
		appends = counter.calls["append:"+ports.RecordNote]
		return listings, appends
	}

	smallListings, smallAppends := measure(small)
	largeListings, largeAppends := measure(large)
	if smallAppends != small || largeAppends != large {
		t.Fatalf("appends = (%d, %d), want (%d, %d)", smallAppends, largeAppends, small, large)
	}
	if smallListings == 0 {
		t.Fatal("smallListings = 0, countingStore missed listings")
	}
	ratio := float64(largeListings) / float64(smallListings)
	if ratio > 1.5 {
		t.Fatalf("listing calls grew with 10x proposals: small=%d large=%d ratio=%.2f (want <= 1.5)",
			smallListings, largeListings, ratio)
	}
}

// TestBulkPromoteWriteCandidateIndexMatchesOneByOne checks that bulk promotion
// using the shared per-kind candidate index finds the exact same exact
// duplicates, attaches the exact same pending candidate relations, and
// produces the exact same record outcomes as promoting one by one.
func TestBulkPromoteWriteCandidateIndexMatchesOneByOne(t *testing.T) {
	ctx := context.Background()
	file := filepath.Join(t.TempDir(), "memories.jsonl")
	bulk := newBulkFixture(t, bulkFixtureOptions{memoryFile: file})
	single := newBulkFixture(t, bulkFixtureOptions{memoryFile: file})

	// Mix distinct notes, similar notes that generate pending relates_to
	// candidates, an exact duplicate pair, and decisions (including a pair).
	memories := []string{
		"Use SQLite WAL mode with a single writer connection and busy timeout configured for local storage.",
		"Use SQLite WAL mode with a single writer connection and busy timeout configured for local index.",
		"Use SQLite WAL mode with a single writer connection and busy timeout configured for local storage.", // exact dup of #0
		"Decision: keep Markdown files as the authoritative source of truth while rebuilding SQLite derived indexes.",
		"Decision: keep Markdown files as the authoritative source of truth while rebuilding SQLite derived caches.",
		"Decision: keep Markdown files as the authoritative source of truth while rebuilding SQLite derived indexes.", // exact dup of #3
		"Attempt: tried batching journal writes per run and verified crash recovery restores every pending item.",
	}
	for _, f := range []*memoryFixture{bulk, single} {
		f.write(t, memories...)
		f.run(t)
		f.digest(t, true)
	}

	bulkRes := bulkPromote(t, bulk, app.BulkPromoteOptions{Yes: true})
	selected, err := single.store.List(ctx, "demo", ports.ProposalListOptions{
		Statuses: []domain.ProposalStatus{domain.ProposalPending, domain.ProposalStale}, ConnectionID: "mem",
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Slice(selected, func(i, j int) bool { return selected[i].ID < selected[j].ID })
	singlePromoted := 0
	singleDups := 0
	for _, proposal := range selected {
		_, err := single.app.Promote(ctx, app.PromoteOptions{ProposalID: proposal.ID, ProjectID: "demo", Yes: true})
		if errors.Is(err, domain.ErrDuplicate) {
			singleDups++
			continue
		}
		if err != nil {
			t.Fatalf("single Promote %s: %v", proposal.ID, err)
		}
		singlePromoted++
	}
	if bulkRes.Promoted != singlePromoted || bulkRes.SkippedDuplicate != singleDups {
		t.Fatalf("bulk=(promoted=%d dup=%d) != single=(promoted=%d dup=%d)",
			bulkRes.Promoted, bulkRes.SkippedDuplicate, singlePromoted, singleDups)
	}
	if bulkRes.Promoted != 5 || bulkRes.SkippedDuplicate != 2 {
		t.Fatalf("unexpected counts: %+v", summaryOf(bulkRes))
	}

	// Compare per-proposal outcomes and candidate relations attached to each written record.
	type relSig struct {
		targetProposal string
		relation       domain.RelationKind
		status         domain.RelationStatus
		confidence     float64
	}
	collect := func(f *memoryFixture) map[string][]relSig {
		records := f.importedRecords(t)
		proposalByRecordID := map[string]string{}
		for _, r := range records {
			proposalByRecordID[r.Summary().ID] = r.Source().ProposalID
		}
		out := map[string][]relSig{}
		for _, r := range records {
			var sigs []relSig
			for _, rel := range r.Relations() {
				sigs = append(sigs, relSig{
					targetProposal: proposalByRecordID[rel.Target],
					relation:       rel.Relation,
					status:         rel.Status,
					confidence:     rel.Confidence,
				})
			}
			out[r.Source().ProposalID] = sigs
		}
		return out
	}
	bulkRels := collect(bulk)
	singleRels := collect(single)
	if !reflect.DeepEqual(bulkRels, singleRels) {
		t.Fatalf("candidate relations differ between bulk and single:\nbulk:   %+v\nsingle: %+v", bulkRels, singleRels)
	}
	// Confirm at least one pending candidate relation was actually proposed across the similar memories.
	candidatesFound := 0
	for _, sigs := range bulkRels {
		candidatesFound += len(sigs)
	}
	if candidatesFound == 0 {
		t.Fatalf("expected pending candidate relations between similar memories, got none: %+v", bulkRels)
	}
	// Confirm each proposal has identical status and promoted/pending state.
	for i := range memories {
		lineID := fmt.Sprintf("m-%03d", i)
		bp, sp := bulk.proposalOf(t, lineID), single.proposalOf(t, lineID)
		if bp.StatusOrPending() != sp.StatusOrPending() {
			t.Fatalf("%s status bulk=%q single=%q", lineID, bp.StatusOrPending(), sp.StatusOrPending())
		}
		if (bp.PromotedRecordID == "") != (sp.PromotedRecordID == "") {
			t.Fatalf("%s promotedRecordID bulk=%q single=%q", lineID, bp.PromotedRecordID, sp.PromotedRecordID)
		}
	}
}
