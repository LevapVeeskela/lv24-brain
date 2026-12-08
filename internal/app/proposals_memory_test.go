package app_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/connectionlock"
	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/jsonl"
	"github.com/levapveeskela/lv24-brain/internal/adapters/sqliteindex"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/connectorbuild"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// memoryFixture wires the real ingestion host (fsstore raw zone, connection
// catalogue, connection lock, built-in registry) and the application on one
// temporary data directory with a memory-jsonl connection "mem" mapped to
// the project "demo".
type memoryFixture struct {
	app     *app.App
	host    *app.Ingestion
	store   *fsstore.Store
	dataDir string
	file    string
	clock   time.Time
	// index is the fixture's built search index; an application a test
	// builds over the fixture passes it, so the memory digest can recognise
	// memories imported earlier.
	index *sqliteindex.Index
}

func newMemoryFixture(t *testing.T) *memoryFixture {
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
	// The memory digest refuses to run without a built search index (the
	// identity map of follow-up F1), so the fixture builds one like
	// `brain index --rebuild` after `brain init`.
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
	application := app.New(cfg, app.Dependencies{
		Store:       store,
		Connections: connections,
		Items:       store.Items(),
		Proposals:   store,
		Index:       index,
		Now:         func() time.Time { return clock },
	})
	if _, err := application.SaveProject(ctx, app.ProjectInput{ID: "demo"}); err != nil {
		t.Fatal(err)
	}
	if _, err := application.Reindex(ctx, app.IndexOptions{}); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "memories.jsonl")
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

// id is the external id of a line of the fixture's memory file.
func (f *memoryFixture) id(lineID string) string {
	return jsonl.Name + ":" + jsonl.CollectionName(f.file) + ":" + lineID
}

// write replaces the memory file with one JSON line per text.
func (f *memoryFixture) write(t *testing.T, texts ...string) {
	t.Helper()
	var b strings.Builder
	for index, text := range texts {
		fmt.Fprintf(&b, "{\"id\":\"m-%03d\",\"text\":%q}\n", index, text)
	}
	if err := os.WriteFile(f.file, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *memoryFixture) run(t *testing.T) domain.RunStats {
	t.Helper()
	result, err := f.host.RunConnection(context.Background(), app.RunConnectionOptions{ConnectionID: "mem"})
	if err != nil {
		t.Fatalf("RunConnection: %v", err)
	}
	if result.Run.Status != domain.ConnectorSuccess || result.Run.Stats == nil {
		t.Fatalf("run = %+v", result.Run)
	}
	return *result.Run.Stats
}

func (f *memoryFixture) digest(t *testing.T, write bool) app.ProposalDigest {
	t.Helper()
	digest, err := f.app.ProposalDigest(context.Background(), app.ProposalDigestOptions{
		ConnectionID: "mem", ProjectID: "demo", All: true, Write: write,
	})
	if err != nil {
		t.Fatalf("ProposalDigest: %v", err)
	}
	return digest
}

func (f *memoryFixture) note(t *testing.T, text string) string {
	t.Helper()
	result, err := f.app.Note(context.Background(), app.NoteInput{ProjectID: "demo", Title: text, Body: text})
	if err != nil {
		t.Fatalf("Note: %v", err)
	}
	return result.Note.ID
}

// memoryVocabulary is a neutral word list; distinctMemory picks words from it
// so generated texts share no template that a simhash would group.
var memoryVocabulary = strings.Fields(`
	amber basin cedar delta ember fjord grove harbor island jasper kettle lantern
	meadow nectar orchard pebble quarry ribbon saddle timber umber valley willow
	yonder zephyr anchor beacon canyon dune estuary falcon glacier heron inlet
	juniper kestrel lagoon marble nickel osprey prairie quartz raven sierra
	tundra upland vessel walnut yarrow zinnia acorn bramble cobalt dahlia
	egret fennel garnet hazel indigo jade kelp lilac maple nutmeg olive
	plover quince rowan sorrel thistle urchin violet wren yew zircon`)

// distinctMemory is a deterministic text of twelve vocabulary words that is
// at least minMemoryRunes long and carries no decision marker.
func distinctMemory(seed int) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("memory-%d", seed)))
	words := make([]string, 0, 12)
	for index := range 12 {
		words = append(words, memoryVocabulary[int(sum[index])%len(memoryVocabulary)])
	}
	return fmt.Sprintf("Memory %d mentions %s.", seed, strings.Join(words, " "))
}

// TestMemoryImportAcceptanceEndToEnd is acceptance 1 of spec S3 WP1: 100
// lines, 10 of them exact duplicates of curated records, through the real
// host and stores.
func TestMemoryImportAcceptanceEndToEnd(t *testing.T) {
	fixture := newMemoryFixture(t)
	texts := make([]string, 100)
	for index := range texts {
		texts[index] = distinctMemory(index)
	}
	for index := 0; index < 100; index += 10 {
		fixture.note(t, texts[index])
	}
	fixture.write(t, texts...)

	if stats := fixture.run(t); stats.Seen != 100 || stats.Upserted != 100 {
		t.Fatalf("first run stats = %+v, want 100 read", stats)
	}
	first := fixture.digest(t, true)
	if first.Counts.Scanned != 100 || first.Counts.Duplicates != 10 || first.Counts.Created != 90 ||
		first.Counts.NearDuplicates != 0 || first.Counts.TooShort != 0 || first.Written() != 90 {
		t.Fatalf("first digest counts = %+v", first.Counts)
	}
	for _, entry := range first.Entries {
		if entry.Proposal.Rule != app.ProposalRuleMemory || entry.Proposal.Kind != domain.ProposalNote {
			t.Fatalf("entry = %+v", entry.Proposal)
		}
	}

	if stats := fixture.run(t); stats.Seen != 0 {
		t.Fatalf("second run stats = %+v, want 0 read", stats)
	}
	second := fixture.digest(t, true)
	if second.Counts.Created != 0 || second.Counts.Updated != 0 || second.Counts.Unchanged != 90 || second.Counts.Duplicates != 10 {
		t.Fatalf("second digest counts = %+v", second.Counts)
	}
	stored, err := fixture.store.List(context.Background(), "demo", ports.ProposalListOptions{})
	if err != nil || len(stored) != 90 {
		t.Fatalf("stored proposals = %d, %v", len(stored), err)
	}

	// Acceptance 4: the import never asks for vectors and never creates a
	// vector index.
	if _, err := os.Stat(filepath.Join(fixture.dataDir, "index", "vectors.db")); !os.IsNotExist(err) {
		t.Fatalf("index/vectors.db exists or cannot be checked: %v", err)
	}
}

// TestOnlyVectorIntakeCallsVectorSource asserts that the only production
// code reading foreign vectors (VectorSource.Vectors and VectorSpace) is the
// helper file vectors_foreign.go. WP8 moved the calls there from
// vectors_run.go so the sidecar intake of IndexVectors, the cosine dedup
// signal of the memory digest and `brain unify report` share one
// implementation; every caller runs it only with embeddings enabled
// (TestIndexVectorsDisabledCreatesNothing and the digest and report tests
// with embeddings off cover the switch).
func TestOnlyVectorIntakeCallsVectorSource(t *testing.T) {
	root := filepath.Join("..", "..")
	allowed := "internal/app/vectors_foreign.go"
	var callers []string
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			// The memory sources implement VectorSource and may wrap one
			// another (a preset), and memtest is their conformance kit; the
			// guard is about host code.
			if strings.Contains(filepath.ToSlash(path), "/internal/adapters/memsource/") {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			text := string(data)
			if strings.Contains(text, ".Vectors(") || strings.Contains(text, ".VectorSpace(") {
				callers = append(callers, strings.TrimPrefix(filepath.ToSlash(path), "../../"))
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(callers) != 1 || callers[0] != allowed {
		t.Fatalf("production callers of VectorSource = %v, want only %s", callers, allowed)
	}
}

func TestMemoryDigestHeuristicAndTooShort(t *testing.T) {
	fixture := newMemoryFixture(t)
	decisionEN := "We decided to keep the journal in JSONL because appends never rewrite history."
	choiceOnly := "We decided to keep the journal in JSONL for the coming release of the engine."
	decisionRU := "Решили хранить журнал в формате JSONL, потому что дозапись не переписывает историю."
	reasonOnly := "Журнал хранится в формате JSONL, потому что дозапись не переписывает историю."
	short := "Use JSONL."
	fixture.write(t, decisionEN, choiceOnly, decisionRU, reasonOnly, short)
	fixture.run(t)

	digest := fixture.digest(t, true)
	if digest.Counts.Scanned != 5 || digest.Counts.Created != 4 || digest.Counts.TooShort != 1 || digest.Counts.Skipped != 0 {
		t.Fatalf("counts = %+v", digest.Counts)
	}
	kinds := map[string]domain.ProposalKind{}
	for _, entry := range digest.Entries {
		kinds[entry.Proposal.ExternalID] = entry.Proposal.Kind
	}
	want := map[string]domain.ProposalKind{
		fixture.id("m-000"): domain.ProposalDecision,
		fixture.id("m-001"): domain.ProposalNote,
		fixture.id("m-002"): domain.ProposalDecision,
		fixture.id("m-003"): domain.ProposalNote,
	}
	for id, kind := range want {
		if kinds[id] != kind {
			t.Fatalf("%s kind = %q, want %q (all %v)", id, kinds[id], kind, kinds)
		}
	}
}

func TestMemoryNearDuplicateIsMarkedListedAndReviewed(t *testing.T) {
	ctx := context.Background()
	fixture := newMemoryFixture(t)
	curated := "The sync loop retries a failed push three times with a growing pause between attempts."
	noteID := fixture.note(t, curated)
	// The same words in another order: a different text with the same
	// bag of words, so the simhash distance is zero.
	reordered := "The sync loop retries a failed push three times with a pause growing between attempts."
	fixture.write(t, reordered, distinctMemory(1))
	fixture.run(t)

	digest := fixture.digest(t, true)
	if digest.Counts.NearDuplicates != 1 || digest.Counts.Duplicates != 0 || digest.Counts.Created != 2 {
		t.Fatalf("counts = %+v", digest.Counts)
	}
	proposalID := domain.ProposalID("demo", "mem", fixture.id("m-000"))
	stored, err := fixture.store.Get(ctx, "demo", proposalID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.NearDuplicateOf != noteID {
		t.Fatalf("stored marker = %q, want %q", stored.NearDuplicateOf, noteID)
	}

	listing, err := fixture.app.ListProposals(ctx, app.ProposalQuery{ProjectID: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	var marked []string
	for _, item := range listing.Items {
		if item.NearDuplicateOf != "" {
			marked = append(marked, item.ID)
		}
		if item.Stale {
			t.Fatalf("marked proposal reported stale: %+v", item)
		}
	}
	if !slices.Equal(marked, []string{proposalID}) {
		t.Fatalf("listed markers = %v", marked)
	}

	review, err := fixture.app.Review(ctx, app.ReviewOptions{ProjectID: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(review.Summary, "near duplicate of "+noteID) {
		t.Fatalf("review does not show the marker:\n%s", review.Summary)
	}

	again := fixture.digest(t, true)
	if again.Counts.Created != 0 || again.Counts.Updated != 0 || again.Counts.Unchanged != 2 || again.Counts.NearDuplicates != 1 {
		t.Fatalf("rerun counts = %+v", again.Counts)
	}
}

func TestMemoryPromotionIsUnreviewedImport(t *testing.T) {
	ctx := context.Background()
	fixture := newMemoryFixture(t)
	text := "The release checklist lists the docs site deploy as the last step before tagging."
	fixture.write(t, text)
	fixture.run(t)
	fixture.digest(t, true)

	// A non-memory item on the same connection keeps the connector provenance.
	issue := domain.Item{
		Ref:  domain.ItemRef{ConnectionID: "mem", ExternalID: "issue-1"},
		Kind: domain.ItemIssue, State: domain.ItemStateClosed, ProjectID: "demo",
		Title: "Serialize writes", Body: "The race is fixed by serializing writes.",
		URL: "https://example.test/items/issue-1", ObservedAt: fixture.clock,
	}
	issue.Hash = issue.ComputeHash()
	if _, err := fixture.store.Items().Upsert(ctx, issue); err != nil {
		t.Fatal(err)
	}
	fixture.digest(t, true)

	memory, err := fixture.app.Promote(ctx, app.PromoteOptions{
		ProposalID: domain.ProposalID("demo", "mem", fixture.id("m-000")), ProjectID: "demo", Yes: true,
	})
	if err != nil {
		t.Fatalf("promote memory: %v", err)
	}
	other, err := fixture.app.Promote(ctx, app.PromoteOptions{
		ProposalID: domain.ProposalID("demo", "mem", "issue-1"), ProjectID: "demo", Yes: true,
	})
	if err != nil {
		t.Fatalf("promote issue: %v", err)
	}

	notes, err := fixture.store.ListNotes(ctx, "demo")
	if err != nil {
		t.Fatal(err)
	}
	var memoryNote domain.Note
	for _, note := range notes {
		if note.ID == memory.Record.ID {
			memoryNote = note
		}
	}
	want := domain.Provenance{Origin: domain.OriginImport, Reviewed: false, Trust: domain.TrustStated}
	if memoryNote.ID == "" || memoryNote.Provenance != want || memoryNote.Body != text {
		t.Fatalf("memory note = %+v", memoryNote)
	}
	if !memoryNote.Provenance.Quarantined() {
		t.Fatal("unreviewed import is not quarantined")
	}

	result, err := fixture.app.Context(ctx, app.ContextOptions{ProjectID: "demo", Query: "release checklist docs deploy"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(result.Quarantined, memory.Record.ID) {
		t.Fatalf("quarantined = %v, want %s", result.Quarantined, memory.Record.ID)
	}
	for _, record := range result.Records {
		if record.ID == memory.Record.ID {
			t.Fatal("unreviewed import reached trusted context")
		}
	}
	records, err := fixture.app.ListRecords(ctx, app.ListRecordsOptions{ProjectID: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, record := range records {
		if record.ID != other.Record.ID {
			continue
		}
		found = true
		if record.Provenance.Origin != domain.OriginConnector || !record.Provenance.Reviewed {
			t.Fatalf("non-memory promotion provenance = %+v", record.Provenance)
		}
	}
	if !found {
		t.Fatalf("promoted record %s not listed", other.Record.ID)
	}
}

// TestMemoryOverLimitBodyIsCutAndMarkedByTheHost: the source passes a long
// body through; the host cuts it to the item limit, marks the cut and counts
// it.
func TestMemoryOverLimitBodyIsCutAndMarkedByTheHost(t *testing.T) {
	ctx := context.Background()
	fixture := newMemoryFixture(t)
	fixture.write(t, strings.Repeat("long memory text ", domain.MaxItemBodyBytes/17+100))
	result, err := fixture.host.RunConnection(ctx, app.RunConnectionOptions{ConnectionID: "mem"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Run.Counts[app.CountBodiesTruncated] != 1 {
		t.Fatalf("counts = %v", result.Run.Counts)
	}
	item, err := fixture.store.Items().Get(ctx, domain.ItemRef{ConnectionID: "mem", ExternalID: fixture.id("m-000")})
	if err != nil {
		t.Fatal(err)
	}
	if len(item.Body) > domain.MaxItemBodyBytes || !strings.Contains(item.Body, "[truncated by lv24-brain") {
		t.Fatalf("body has %d bytes, marked=%v", len(item.Body), strings.Contains(item.Body, "[truncated"))
	}
}

func TestMemoryLineSecretIsRedactedInRawItem(t *testing.T) {
	ctx := context.Background()
	fixture := newMemoryFixture(t)
	token := "ghp_" + "0123456789abcdefghijklmnopqrstuvwxyzAB"
	fixture.write(t, "The deploy script once used the token "+token+" before it was rotated.")
	fixture.run(t)

	item, err := fixture.store.Items().Get(ctx, domain.ItemRef{ConnectionID: "mem", ExternalID: fixture.id("m-000")})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(item.Body, token) || strings.Contains(item.Title, token) || !strings.Contains(item.Body, "[redacted]") {
		t.Fatalf("raw item not redacted: title=%q body=%q", item.Title, item.Body)
	}
	err = filepath.WalkDir(filepath.Join(fixture.dataDir, "connectors"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(data), token) {
			t.Errorf("token stored in %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
