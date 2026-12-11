package app_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/connectionlock"
	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/adapters/journal"
	"github.com/levapveeskela/lv24-brain/internal/adapters/sqliteindex"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/connectorbuild"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// bulkFixtureOptions adjusts the memory fixture of the bulk tests.
type bulkFixtureOptions struct {
	// config changes the application config before the app is built.
	config func(*config.BrainConfig)
	// proposals wraps the proposal store the application uses.
	proposals func(*fsstore.Store) ports.ProposalStore
	// store wraps the record store the application uses.
	store func(*fsstore.Store) ports.Store
	// memoryFile is the memory file the connection reads; empty uses a new
	// temporary file. Two fixtures on one file share external ids.
	memoryFile string
}

// newBulkFixture is newMemoryFixture with the search index and the journal
// wired like the CLI wires them, so a bulk run pays the real per-record costs.
func newBulkFixture(t *testing.T, opts bulkFixtureOptions) *memoryFixture {
	t.Helper()
	ctx := context.Background()
	dataDir := t.TempDir()
	store, err := fsstore.New(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	connections, err := fsstore.NewConnectionStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	locker, err := connectionlock.New(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	index, err := sqliteindex.Open(filepath.Join(dataDir, "index", "brain.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = index.Close() })
	clock := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	cfg := config.Default()
	cfg.Mode = config.ModeGit
	cfg.DataDir = dataDir
	cfg.User = "alice"
	if opts.config != nil {
		opts.config(&cfg)
	}
	var proposals ports.ProposalStore = store
	if opts.proposals != nil {
		proposals = opts.proposals(store)
	}
	var records ports.Store = store
	if opts.store != nil {
		records = opts.store(store)
	}
	application := app.New(cfg, app.Dependencies{
		Store: records, Connections: connections, Items: store.Items(), Proposals: proposals,
		Index: index, Journal: journal.New(dataDir),
		Now: func() time.Time { return clock },
	})
	if _, err := application.SaveProject(ctx, app.ProjectInput{ID: "demo"}); err != nil {
		t.Fatal(err)
	}
	// Like `brain index --rebuild`: the memory digest needs a built index.
	if _, err := application.Reindex(ctx, app.IndexOptions{}); err != nil {
		t.Fatal(err)
	}
	file := opts.memoryFile
	if file == "" {
		file = filepath.Join(t.TempDir(), "memories.jsonl")
	}
	connection := domain.Connection{
		ID: "mem", Provider: "memory-jsonl", Projects: []string{"demo"},
		Settings: map[string]string{"paths": file},
	}
	if err := connections.Create(ctx, connection); err != nil {
		t.Fatal(err)
	}
	host := &app.Ingestion{
		Connections: connections, Registry: connectorbuild.Builtin(),
		Items: store.Items(), Checkpoints: store.Checkpoints(), Locker: locker, Runs: store,
		Now: func() time.Time { return clock },
	}
	return &memoryFixture{app: application, host: host, store: store, dataDir: dataDir, file: file, clock: clock, index: index}
}

// bulkSummary is the comparable part of a bulk result.
type bulkSummary struct {
	Selected, Promoted, Stale, Snoozed, Near, Duplicate, LowConfidence, Kind, Rule, Locked, Gone, Failed, Remaining int
}

func summaryOf(result app.BulkPromoteResult) bulkSummary {
	return bulkSummary{
		Selected: result.Selected, Promoted: result.Promoted, Stale: result.SkippedStale,
		Snoozed: result.SkippedSnoozed, Near: result.SkippedNearDuplicate, Duplicate: result.SkippedDuplicate,
		LowConfidence: result.SkippedLowConfidence, Kind: result.SkippedKind, Rule: result.SkippedRule,
		Locked: result.SkippedLocked, Gone: result.SkippedGone, Failed: result.Failed, Remaining: result.Remaining,
	}
}

// memoryProviders is what the composition root passes: the providers of the
// built-in registry that emit memory items.
var memoryProviders = connectorbuild.Builtin().ProvidersEmitting(domain.ItemMemory)

// withDefaults fills the connection and the memory providers of a request.
func withDefaults(opts app.BulkPromoteOptions) app.BulkPromoteOptions {
	if opts.ConnectionID == "" {
		opts.ConnectionID = "mem"
	}
	if opts.MemoryProviders == nil {
		opts.MemoryProviders = memoryProviders
	}
	return opts
}

func bulkPromote(t *testing.T, f *memoryFixture, opts app.BulkPromoteOptions) app.BulkPromoteResult {
	t.Helper()
	result, err := f.app.BulkPromote(context.Background(), withDefaults(opts))
	if err != nil {
		t.Fatalf("BulkPromote: %v", err)
	}
	return result
}

// decisionMemory is a memory text the digest classifies as a decision.
func decisionMemory(seed int) string {
	return fmt.Sprintf("We decided to keep the cache %d on disk because restarts were slow.", seed)
}

// reorderedMemory has the words of distinctMemory(seed) in reverse order: a
// different text with a zero simhash distance, so the digest marks the
// memory a near duplicate of a curated note with this text.
func reorderedMemory(seed int) string {
	words := strings.Fields(strings.TrimSuffix(distinctMemory(seed), "."))
	for i, j := 3, len(words)-1; i < j; i, j = i+1, j-1 {
		words[i], words[j] = words[j], words[i]
	}
	return strings.Join(words, " ") + "."
}

func (f *memoryFixture) proposalOf(t *testing.T, lineID string) domain.Proposal {
	t.Helper()
	proposal, err := f.store.Get(context.Background(), "demo", domain.ProposalID("demo", "mem", f.id(lineID)))
	if err != nil {
		t.Fatalf("proposal %s: %v", lineID, err)
	}
	return proposal
}

func (f *memoryFixture) importedRecords(t *testing.T) []app.Record {
	t.Helper()
	ctx := context.Background()
	var out []app.Record
	notes, err := f.store.ListNotes(ctx, "demo")
	if err != nil {
		t.Fatal(err)
	}
	for i := range notes {
		if notes[i].Source != nil && notes[i].Source.ConnectionID == "mem" {
			out = append(out, app.Record{Kind: ports.RecordNote, Note: &notes[i]})
		}
	}
	decisions, err := f.store.ListDecisions(ctx, "demo")
	if err != nil {
		t.Fatal(err)
	}
	for i := range decisions {
		if decisions[i].Source != nil && decisions[i].Source.ConnectionID == "mem" {
			out = append(out, app.Record{Kind: ports.RecordDecision, Decision: &decisions[i]})
		}
	}
	return out
}

// Every skip class of the contract is counted once, the rest is promoted in
// proposal id order, every record stays quarantined and a second run
// promotes nothing.
func TestBulkPromoteCountsEverySkipClassAndIsIdempotent(t *testing.T) {
	ctx := context.Background()
	fixture := newBulkFixture(t, bulkFixtureOptions{})
	fixture.note(t, reorderedMemory(11))
	texts := make([]string, 12)
	for index := range texts {
		texts[index] = distinctMemory(index)
	}
	texts[10] = decisionMemory(10)
	fixture.write(t, texts...)
	fixture.run(t)
	fixture.digest(t, true)
	if _, err := fixture.app.SnoozeProposal(ctx, app.SnoozeOptions{
		ProjectID: "demo", ProposalID: fixture.proposalOf(t, "m-001").ID, Until: fixture.clock.Add(48 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.SetStatus(ctx, "demo", fixture.proposalOf(t, "m-002").ID, domain.ProposalStale, ""); err != nil {
		t.Fatal(err)
	}
	fixture.note(t, texts[3]) // curated after the digest: an exact duplicate at write time

	first := bulkPromote(t, fixture, app.BulkPromoteOptions{Yes: true})

	want := bulkSummary{Selected: 12, Promoted: 8, Stale: 1, Snoozed: 1, Near: 1, Duplicate: 1}
	if got := summaryOf(first); got != want {
		t.Fatalf("summary = %+v, want %+v", got, want)
	}
	if first.ProjectID != "demo" || first.Interrupted || len(first.RecordIDs) != 8 {
		t.Fatalf("result = %+v", first)
	}
	records := fixture.importedRecords(t)
	if len(records) != 8 {
		t.Fatalf("imported records = %d, want 8", len(records))
	}
	for _, record := range records {
		provenance := record.Provenance()
		if provenance.Origin != domain.OriginImport || provenance.Reviewed || !record.Quarantined() {
			t.Fatalf("record %s provenance = %+v, want an unreviewed import", record.Summary().ID, provenance)
		}
		if record.Decision != nil && record.Decision.Status != domain.DecisionProposed {
			t.Fatalf("decision status = %q, want proposed", record.Decision.Status)
		}
	}
	var promotedIDs []string
	for _, lineID := range []string{"m-000", "m-004", "m-005", "m-006", "m-007", "m-008", "m-009", "m-010"} {
		promotedIDs = append(promotedIDs, fixture.proposalOf(t, lineID).ID)
	}
	sort.Strings(promotedIDs)
	for index, proposalID := range promotedIDs {
		stored, err := fixture.store.Get(ctx, "demo", proposalID)
		if err != nil {
			t.Fatal(err)
		}
		if stored.Status != domain.ProposalPromoted || stored.PromotedRecordID != first.RecordIDs[index] {
			t.Fatalf("proposal %d = %s/%s, want promoted to %s (id order)", index, stored.Status, stored.PromotedRecordID, first.RecordIDs[index])
		}
	}

	second := bulkPromote(t, fixture, app.BulkPromoteOptions{Yes: true})

	wantSecond := bulkSummary{Selected: 4, Stale: 1, Snoozed: 1, Near: 1, Duplicate: 1}
	if got := summaryOf(second); got != wantSecond {
		t.Fatalf("second summary = %+v, want %+v", got, wantSecond)
	}
	if len(fixture.importedRecords(t)) != 8 {
		t.Fatal("second run wrote records")
	}
}

func TestBulkPromoteKindConfidenceAndNearDuplicateFilters(t *testing.T) {
	fixture := newBulkFixture(t, bulkFixtureOptions{})
	fixture.note(t, reorderedMemory(3))
	fixture.write(t, distinctMemory(0), distinctMemory(1), decisionMemory(2), distinctMemory(3))
	fixture.run(t)
	fixture.digest(t, true)

	kind := bulkPromote(t, fixture, app.BulkPromoteOptions{Kind: domain.ProposalNote, MinConfidence: 0.55, DryRun: true})
	confidence := bulkPromote(t, fixture, app.BulkPromoteOptions{MinConfidence: 0.55, DryRun: true})
	near := bulkPromote(t, fixture, app.BulkPromoteOptions{IncludeNearDuplicates: true, Yes: true})

	if got, want := summaryOf(kind), (bulkSummary{Selected: 4, Kind: 1, LowConfidence: 3}); got != want {
		t.Fatalf("kind summary = %+v, want %+v", got, want)
	}
	if got, want := summaryOf(confidence), (bulkSummary{Selected: 4, Promoted: 1, LowConfidence: 3}); got != want {
		t.Fatalf("confidence summary = %+v, want %+v", got, want)
	}
	if got, want := summaryOf(near), (bulkSummary{Selected: 4, Promoted: 4}); got != want {
		t.Fatalf("near summary = %+v, want %+v", got, want)
	}
}

func TestBulkPromoteLimitReportsRemaining(t *testing.T) {
	fixture := newBulkFixture(t, bulkFixtureOptions{})
	texts := make([]string, 5)
	for index := range texts {
		texts[index] = distinctMemory(index)
	}
	fixture.write(t, texts...)
	fixture.run(t)
	fixture.digest(t, true)

	limited := bulkPromote(t, fixture, app.BulkPromoteOptions{Limit: 2, Yes: true})
	rest := bulkPromote(t, fixture, app.BulkPromoteOptions{Yes: true})
	again := bulkPromote(t, fixture, app.BulkPromoteOptions{Yes: true})

	if got, want := summaryOf(limited), (bulkSummary{Selected: 5, Promoted: 2, Remaining: 3}); got != want {
		t.Fatalf("limited = %+v, want %+v", got, want)
	}
	if got, want := summaryOf(rest), (bulkSummary{Selected: 3, Promoted: 3}); got != want {
		t.Fatalf("rest = %+v, want %+v", got, want)
	}
	if got := summaryOf(again); got != (bulkSummary{}) {
		t.Fatalf("again = %+v, want nothing", got)
	}
}

// cancellingProposals cancels the run's context after the n-th proposal was
// marked promoted, which is what Ctrl-C between two proposals looks like.
type cancellingProposals struct {
	*fsstore.Store
	mu     sync.Mutex
	after  int
	marks  int
	cancel context.CancelFunc
}

func (c *cancellingProposals) SetStatus(ctx context.Context, projectID, id string, status domain.ProposalStatus, recordID string) (domain.Proposal, error) {
	stored, err := c.Store.SetStatus(ctx, projectID, id, status, recordID)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.marks++
	if c.marks == c.after && c.cancel != nil {
		c.cancel()
	}
	return stored, err
}

func TestBulkPromoteStopsOnCancelAndResumes(t *testing.T) {
	wrapper := &cancellingProposals{after: 3}
	fixture := newBulkFixture(t, bulkFixtureOptions{proposals: func(store *fsstore.Store) ports.ProposalStore {
		wrapper.Store = store
		return wrapper
	}})
	texts := make([]string, 10)
	for index := range texts {
		texts[index] = distinctMemory(index)
	}
	fixture.write(t, texts...)
	fixture.run(t)
	fixture.digest(t, true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	wrapper.cancel = cancel

	stopped, err := fixture.app.BulkPromote(ctx, withDefaults(app.BulkPromoteOptions{Yes: true}))
	if err != nil {
		t.Fatal(err)
	}
	wrapper.cancel = nil
	resumed := bulkPromote(t, fixture, app.BulkPromoteOptions{Yes: true})

	if got, want := summaryOf(stopped), (bulkSummary{Selected: 10, Promoted: 3, Remaining: 7}); got != want || !stopped.Interrupted {
		t.Fatalf("stopped = %+v (interrupted %v), want %+v", got, stopped.Interrupted, want)
	}
	if got, want := summaryOf(resumed), (bulkSummary{Selected: 7, Promoted: 7}); got != want || resumed.Interrupted {
		t.Fatalf("resumed = %+v, want %+v", got, want)
	}
	perProposal := map[string]int{}
	for _, record := range fixture.importedRecords(t) {
		perProposal[record.Source().ProposalID]++
	}
	if len(perProposal) != 10 {
		t.Fatalf("records cover %d proposals, want 10", len(perProposal))
	}
	for proposalID, count := range perProposal {
		if count != 1 {
			t.Fatalf("proposal %s has %d records", proposalID, count)
		}
	}
}

func TestBulkPromoteIsolatesFailures(t *testing.T) {
	fixture := newBulkFixture(t, bulkFixtureOptions{config: func(cfg *config.BrainConfig) {
		cfg.Limits.MaxBodyBytes = 600
	}})
	long := distinctMemory(1) + strings.Repeat(" "+distinctMemory(2), 10)
	fixture.write(t, distinctMemory(0), long, distinctMemory(3))
	fixture.run(t)
	fixture.digest(t, true)

	preview := bulkPromote(t, fixture, app.BulkPromoteOptions{DryRun: true})
	result := bulkPromote(t, fixture, app.BulkPromoteOptions{Yes: true})

	want := bulkSummary{Selected: 3, Promoted: 2, Failed: 1}
	if got := summaryOf(result); got != want {
		t.Fatalf("summary = %+v, want %+v", got, want)
	}
	if got := summaryOf(preview); got != want || !reflect.DeepEqual(preview.Failures, result.Failures) {
		t.Fatalf("preview = %+v %+v, want the real run %+v %+v", got, preview.Failures, want, result.Failures)
	}
	failed := fixture.proposalOf(t, "m-001")
	if len(result.Failures) != 1 || result.Failures[0].ID != failed.ID || result.Failures[0].Reason != app.BulkFailLimit {
		t.Fatalf("failures = %+v", result.Failures)
	}
	if failed.StatusOrPending() != domain.ProposalPending {
		t.Fatalf("failed proposal status = %q, want pending", failed.Status)
	}
}

// A bulk promotion of one proposal writes the same record as `brain promote
// <id>` of that proposal: provenance, source (connection, external id and
// proposal id, i.e. the identity map entry), quarantine, title and body.
//
// The memory rule proposes notes and decisions only, so there is no attempt
// proposal a memory connection can produce; the attempt mapping is shared
// code (promoteWriteFor) and covered by the single-promotion tests.
func TestBulkPromoteRecordEqualsSinglePromotion(t *testing.T) {
	ctx := context.Background()
	file := filepath.Join(t.TempDir(), "memories.jsonl")
	build := func() *memoryFixture {
		fixture := newBulkFixture(t, bulkFixtureOptions{memoryFile: file})
		fixture.write(t, distinctMemory(0), decisionMemory(1))
		fixture.run(t)
		fixture.digest(t, true)
		return fixture
	}
	single, bulk := build(), build()
	for _, lineID := range []string{"m-000", "m-001"} {
		proposal := single.proposalOf(t, lineID)
		if _, err := single.app.Promote(ctx, app.PromoteOptions{ProposalID: proposal.ID, ProjectID: "demo", Yes: true}); err != nil {
			t.Fatal(err)
		}
	}
	result := bulkPromote(t, bulk, app.BulkPromoteOptions{Yes: true})

	if result.Promoted != 2 {
		t.Fatalf("bulk = %+v", summaryOf(result))
	}
	want, got := single.importedRecords(t), bulk.importedRecords(t)
	if len(want) != 2 || len(got) != 2 || want[0].Note == nil || got[0].Note == nil ||
		want[1].Decision == nil || got[1].Decision == nil {
		t.Fatalf("records: single %d, bulk %d", len(want), len(got))
	}
	wantNote, gotNote := *want[0].Note, *got[0].Note
	wantNote.ID, gotNote.ID = "", ""
	wantNote.Permalink, gotNote.Permalink = "", ""
	if !reflect.DeepEqual(wantNote, gotNote) {
		t.Fatalf("bulk note differs from single:\nsingle %+v\nbulk   %+v", wantNote, gotNote)
	}
	if gotNote.Source == nil || gotNote.Source.ExternalID != bulk.id("m-000") ||
		gotNote.Source.ProposalID != bulk.proposalOf(t, "m-000").ID {
		t.Fatalf("source = %+v", gotNote.Source)
	}
	wantDecision, gotDecision := *want[1].Decision, *got[1].Decision
	wantDecision.ID, gotDecision.ID = "", ""
	wantDecision.Permalink, gotDecision.Permalink = "", ""
	if !reflect.DeepEqual(wantDecision, gotDecision) {
		t.Fatalf("bulk decision differs from single:\nsingle %+v\nbulk   %+v", wantDecision, gotDecision)
	}
	if gotDecision.Status != domain.DecisionProposed || gotDecision.Context == "" || gotDecision.Provenance.Reviewed {
		t.Fatalf("decision = status %q, context %q, provenance %+v", gotDecision.Status, gotDecision.Context, gotDecision.Provenance)
	}
}

// snapshotDir hashes every file of a directory tree.
func snapshotDir(t *testing.T, root string) map[string][32]byte {
	t.Helper()
	out := map[string][32]byte{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		if strings.HasSuffix(entry.Name(), "-shm") {
			// SQLite's shared-memory file of the search index changes on a
			// read of a WAL database (the identity lookup); it holds no data.
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		out[filepath.ToSlash(rel)] = sha256.Sum256(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// A dry run leaves the data directory byte for byte unchanged and reports the
// counts the real run then produces, including a duplicate that only arises
// inside the run (two memories with the same text).
func TestBulkPromoteDryRunWritesNothingAndPredictsTheRun(t *testing.T) {
	ctx := context.Background()
	fixture := newBulkFixture(t, bulkFixtureOptions{})
	fixture.note(t, reorderedMemory(4))
	fixture.write(t, distinctMemory(0), distinctMemory(1), distinctMemory(1), distinctMemory(3), distinctMemory(4), distinctMemory(5))
	fixture.run(t)
	fixture.digest(t, true)
	if _, err := fixture.store.SetStatus(ctx, "demo", fixture.proposalOf(t, "m-003").ID, domain.ProposalStale, ""); err != nil {
		t.Fatal(err)
	}
	fixture.note(t, distinctMemory(5))
	before := snapshotDir(t, fixture.dataDir)

	preview := bulkPromote(t, fixture, app.BulkPromoteOptions{DryRun: true})
	after := snapshotDir(t, fixture.dataDir)
	real := bulkPromote(t, fixture, app.BulkPromoteOptions{Yes: true})

	if !reflect.DeepEqual(before, after) {
		t.Fatalf("dry run changed the data directory: %d files before, %d after", len(before), len(after))
	}
	want := bulkSummary{Selected: 6, Promoted: 2, Stale: 1, Near: 1, Duplicate: 2}
	if got := summaryOf(preview); got != want || !preview.DryRun || len(preview.RecordIDs) != 0 {
		t.Fatalf("preview = %+v (dry %v, ids %d), want %+v", got, preview.DryRun, len(preview.RecordIDs), want)
	}
	if got := summaryOf(real); got != want {
		t.Fatalf("real = %+v, want %+v (the preview)", got, want)
	}
}

// A proposal that another writer finishes while the bulk run waits for its
// lock is counted as skipped_locked, not as a failure, and the run goes on.
func TestBulkPromoteCountsProposalFinishedUnderItsLock(t *testing.T) {
	ctx := context.Background()
	fixture := newBulkFixture(t, bulkFixtureOptions{})
	fixture.write(t, distinctMemory(0), distinctMemory(1), distinctMemory(2))
	fixture.run(t)
	fixture.digest(t, true)
	held := fixture.proposalOf(t, "m-001")
	acquired, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- fixture.store.WithProposalLock(ctx, "demo", held.ID, func(context.Context) error {
			close(acquired)
			<-release
			_, err := fixture.store.SetStatus(ctx, "demo", held.ID, domain.ProposalDismissed, "")
			return err
		})
	}()
	<-acquired
	go func() {
		time.Sleep(200 * time.Millisecond)
		close(release)
	}()

	result := bulkPromote(t, fixture, app.BulkPromoteOptions{Yes: true})

	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got, want := summaryOf(result), (bulkSummary{Selected: 3, Promoted: 2, Locked: 1}); got != want {
		t.Fatalf("summary = %+v, want %+v", got, want)
	}
	if stored := fixture.proposalOf(t, "m-001"); stored.Status != domain.ProposalDismissed {
		t.Fatalf("held proposal = %q, want dismissed", stored.Status)
	}
}

func TestBulkPromoteRefusesBadRequests(t *testing.T) {
	ctx := context.Background()
	fixture := newBulkFixture(t, bulkFixtureOptions{})
	fixture.write(t, distinctMemory(0))
	fixture.run(t)
	fixture.digest(t, true)
	if _, err := fixture.app.SaveProject(ctx, app.ProjectInput{ID: "other"}); err != nil {
		t.Fatal(err)
	}
	copied := fixture.proposalOf(t, "m-000")
	copied.ProjectID, copied.ID = "other", ""
	if _, err := fixture.store.Put(ctx, copied); err != nil {
		t.Fatal(err)
	}
	cases := map[string]app.BulkPromoteOptions{
		"no memory providers": {ConnectionID: "mem", ProjectID: "demo", MemoryProviders: []string{}, Yes: true},
		"no yes":              {ConnectionID: "mem", ProjectID: "demo"},
		"no source":           {Yes: true},
		"unknown connection":  {ConnectionID: "nope", Yes: true},
		"unknown project":     {ConnectionID: "mem", ProjectID: "missing", Yes: true},
		"idea kind":           {ConnectionID: "mem", Kind: domain.ProposalIdea, Yes: true},
		"confidence":          {ConnectionID: "mem", MinConfidence: 1.5, Yes: true},
		"negative limit":      {ConnectionID: "mem", Limit: -1, Yes: true},
		"ambiguous project":   {ConnectionID: "mem", Yes: true},
	}
	for name, opts := range cases {
		t.Run(name, func(t *testing.T) {
			if opts.MemoryProviders == nil {
				opts.MemoryProviders = memoryProviders
			}
			_, err := fixture.app.BulkPromote(ctx, opts)

			if !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("error = %v, want a validation error", err)
			}
		})
	}
	explicit := bulkPromote(t, fixture, app.BulkPromoteOptions{ProjectID: "other", DryRun: true})
	if explicit.ProjectID != "other" || explicit.Selected != 1 {
		t.Fatalf("explicit project = %+v", explicit)
	}
}

// A connection whose provider emits no memory items is refused before
// anything is read or written: its proposals would not keep the import
// quarantine.
func TestBulkPromoteRefusesNonMemoryConnection(t *testing.T) {
	ctx := context.Background()
	fixture := newBulkFixture(t, bulkFixtureOptions{})
	connections, err := fsstore.NewConnectionStore(fixture.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := connections.Create(ctx, domain.Connection{ID: "tracker", Provider: "github", Projects: []string{"demo"}}); err != nil {
		t.Fatal(err)
	}
	before := snapshotDir(t, fixture.dataDir)

	for _, dryRun := range []bool{true, false} {
		_, err := fixture.app.BulkPromote(ctx, withDefaults(app.BulkPromoteOptions{
			ConnectionID: "tracker", ProjectID: "demo", Yes: true, DryRun: dryRun}))

		if !errors.Is(err, domain.ErrValidation) || !strings.Contains(err.Error(), "memory") {
			t.Fatalf("dry run %v: error = %v, want a memory-only validation error", dryRun, err)
		}
	}
	if after := snapshotDir(t, fixture.dataDir); !reflect.DeepEqual(before, after) {
		t.Fatal("refused run changed the data directory")
	}
}

// A proposal of another digest rule on a memory connection is never promoted.
func TestBulkPromoteSkipsOtherRules(t *testing.T) {
	ctx := context.Background()
	fixture := newBulkFixture(t, bulkFixtureOptions{})
	fixture.write(t, distinctMemory(0))
	fixture.run(t)
	fixture.digest(t, true)
	other := fixture.proposalOf(t, "m-000")
	other.ID, other.ExternalID, other.Rule = "", "other-item", "labeled-adr"
	if _, err := fixture.store.Put(ctx, other); err != nil {
		t.Fatal(err)
	}

	preview := bulkPromote(t, fixture, app.BulkPromoteOptions{DryRun: true})
	result := bulkPromote(t, fixture, app.BulkPromoteOptions{Yes: true})

	want := bulkSummary{Selected: 2, Promoted: 1, Rule: 1}
	if got := summaryOf(preview); got != want {
		t.Fatalf("preview = %+v, want %+v", got, want)
	}
	if got := summaryOf(result); got != want {
		t.Fatalf("result = %+v, want %+v", got, want)
	}
	if len(fixture.importedRecords(t)) != 1 {
		t.Fatal("a proposal of another rule was promoted")
	}
}

// listHook runs a function once, right after the run listed its proposals:
// a change another writer makes between the listing and the locks.
type listHook struct {
	*fsstore.Store
	once  sync.Once
	after func()
}

func (h *listHook) List(ctx context.Context, projectID string, opts ports.ProposalListOptions) ([]domain.Proposal, error) {
	proposals, err := h.Store.List(ctx, projectID, opts)
	if h.after != nil {
		h.once.Do(h.after)
	}
	return proposals, err
}

// Every skip rule is decided on the proposal as re-read under its lock, not on
// the listing: a proposal snoozed, marked stale or deleted after the listing
// is skipped in its class and never promoted or failed.
func TestBulkPromoteDecidesSkipsUnderTheLock(t *testing.T) {
	ctx := context.Background()
	hook := &listHook{}
	fixture := newBulkFixture(t, bulkFixtureOptions{proposals: func(store *fsstore.Store) ports.ProposalStore {
		hook.Store = store
		return hook
	}})
	fixture.write(t, distinctMemory(0), distinctMemory(1), distinctMemory(2), distinctMemory(3))
	fixture.run(t)
	fixture.digest(t, true)
	snoozed, stale, gone := fixture.proposalOf(t, "m-001"), fixture.proposalOf(t, "m-002"), fixture.proposalOf(t, "m-003")
	hook.after = func() {
		if _, err := fixture.app.SnoozeProposal(ctx, app.SnoozeOptions{
			ProjectID: "demo", ProposalID: snoozed.ID, Until: fixture.clock.Add(48 * time.Hour),
		}); err != nil {
			t.Error(err)
		}
		if _, err := fixture.store.SetStatus(ctx, "demo", stale.ID, domain.ProposalStale, ""); err != nil {
			t.Error(err)
		}
		if err := os.Remove(filepath.Join(fixture.store.Root(), "proposals", "demo", gone.ID+".md")); err != nil {
			t.Error(err)
		}
	}

	result := bulkPromote(t, fixture, app.BulkPromoteOptions{ProjectID: "demo", Yes: true})

	want := bulkSummary{Selected: 4, Promoted: 1, Snoozed: 1, Stale: 1, Gone: 1}
	if got := summaryOf(result); got != want || len(result.Failures) != 0 {
		t.Fatalf("summary = %+v %+v, want %+v", got, result.Failures, want)
	}
	if len(fixture.importedRecords(t)) != 1 {
		t.Fatal("a proposal changed after the listing was promoted")
	}
}

// A protected project refuses the whole run, dry or real, before any lock;
// a protected record directory fails exactly the proposals the real run
// fails, and the dry run predicts them.
func TestBulkPromoteDryRunPredictsProtection(t *testing.T) {
	ctx := context.Background()
	project := newBulkFixture(t, bulkFixtureOptions{config: func(cfg *config.BrainConfig) {
		cfg.Limits.ProtectedProjects = []string{"demo"}
	}})
	project.write(t, distinctMemory(0))
	project.run(t)
	project.digest(t, true)
	before := snapshotDir(t, project.dataDir)
	for _, dryRun := range []bool{true, false} {
		_, err := project.app.BulkPromote(ctx, withDefaults(app.BulkPromoteOptions{Yes: true, DryRun: dryRun}))

		var protected *domain.ProtectedError
		if !errors.As(err, &protected) {
			t.Fatalf("dry run %v: error = %v, want a protected-project refusal", dryRun, err)
		}
	}
	if after := snapshotDir(t, project.dataDir); !reflect.DeepEqual(before, after) {
		t.Fatal("refused run changed the data directory")
	}
	allowed := bulkPromote(t, project, app.BulkPromoteOptions{AllowProtected: true, Yes: true})
	if allowed.Promoted != 1 {
		t.Fatalf("allowed = %+v", summaryOf(allowed))
	}

	directory := newBulkFixture(t, bulkFixtureOptions{config: func(cfg *config.BrainConfig) {
		cfg.Limits.ProtectedGlobs = []string{"projects/demo/decisions"}
	}})
	directory.write(t, distinctMemory(0), decisionMemory(1))
	directory.run(t)
	directory.digest(t, true)

	preview := bulkPromote(t, directory, app.BulkPromoteOptions{DryRun: true})
	real := bulkPromote(t, directory, app.BulkPromoteOptions{Yes: true})

	want := bulkSummary{Selected: 2, Promoted: 1, Failed: 1}
	if got := summaryOf(real); got != want || len(real.Failures) != 1 || real.Failures[0].Reason != app.BulkFailProtected {
		t.Fatalf("real = %+v %+v, want %+v with one protected failure", got, real.Failures, want)
	}
	if got := summaryOf(preview); got != want || !reflect.DeepEqual(preview.Failures, real.Failures) {
		t.Fatalf("preview = %+v %+v, want the real run %+v", got, preview.Failures, real.Failures)
	}
}

// Bulk promotion, bulk review and the relation import are person-only
// actions: no MCP tool, local API route or HTTP handler may call them (spec S8
// WP2, WP3). The guard scans the non-test sources of every agent-facing
// surface.
func TestBulkUseCasesHaveNoAgentSurface(t *testing.T) {
	surfaces := []string{"../mcpserver", "../adapters/localapi", "../adapters/httpapi", "../server", "../daemon", "../agentcontrol"}
	for _, root := range surfaces {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, call := range []string{"BulkPromote(", "ReviewBySource(", "UnifyRelations("} {
				if strings.Contains(string(data), call) {
					t.Errorf("%s calls %s: bulk actions are CLI-only", filepath.ToSlash(path), call)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("scan %s: %v", root, err)
		}
	}
}
