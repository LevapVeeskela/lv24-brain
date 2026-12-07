package memtest

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Store builds fixture stores of one source type.
type Store interface {
	// Seed writes the memories into a fresh fixture store of this type and
	// returns the source reading it. It is called once per sub-test with
	// that sub-test's t, so t.TempDir() is clean.
	Seed(t *testing.T, memories []Memory) Handle
}

// SeedFunc adapts a function to Store.
type SeedFunc func(t *testing.T, memories []Memory) Handle

// Seed calls f.
func (f SeedFunc) Seed(t *testing.T, memories []Memory) Handle { return f(t, memories) }

// Handle is one seeded fixture store and the source over it.
type Handle struct {
	// Source reads the store.
	Source ports.Source
	// Connection is what ReadRequest.Connection must carry.
	Connection domain.Connection
	// Reopen returns a new source instance over the same store (a later
	// run). Required.
	Reopen func(t *testing.T) ports.Source
	// Apply writes a later generation into the same store: upserts for live
	// memories, deletes for Deleted ones. Required when Capabilities.Updates
	// or Capabilities.Tombstones is set.
	Apply func(t *testing.T, changes []Memory)
	// ExternalID is the Ref.ExternalID the source must produce for m.
	// Required; it is called only with fixture ids, never hostile ones.
	ExternalID func(m Memory) string
	// StoreDir is the directory holding the store; empty when the store is
	// not a directory (a network store), which skips the read-only check.
	StoreDir string
	// Relate writes relations between already seeded memories into the
	// store. Required when the source implements ports.RelationSource;
	// ignored otherwise.
	Relate func(t *testing.T, relations []Relation)
}

// Field names an item field a store may be unable to carry.
type Field string

const (
	// FieldTitle is the metadata title (the first-line rule still applies).
	FieldTitle  Field = "title"
	FieldAuthor Field = "author"
	FieldLabels Field = "labels"
	// FieldTimes covers CreatedAt and UpdatedAt.
	FieldTimes Field = "times"
	FieldURL   Field = "url"
)

// Capabilities say what the store under test can express.
type Capabilities struct {
	// Tombstones: the store can report a delete as a tombstone item.
	Tombstones bool
	// Vectors: the source implements ports.VectorSource with a known space.
	Vectors bool
	// Space is the expected space when Vectors is set.
	Space domain.VectorSpace
	// Updates: a changed memory is re-emitted on the next run.
	Updates bool
	// Rescans: the store has no change marker, so a finished source starts
	// over on the next run and emits every live memory again, unchanged ones
	// byte for byte the same (the host drops them by hash). Without it a
	// second run must read nothing.
	Rescans bool
	// Overlap: the source reads a window behind its change marker again on
	// every run, so a later run may emit some unchanged memories again, byte
	// for byte the same (the host drops them by hash). It never emits a
	// memory the store does not hold. Not combined with Rescans.
	Overlap bool
	// PageSize is a small ReadRequest.Limit that forces several batches
	// (default 5).
	PageSize int
	// HostileIDs: the store can hold the ids of HostileIDs(), so the kit
	// checks that the source skips them without failing.
	HostileIDs bool
	// Unmapped lists fields the store cannot carry; the kit then expects
	// them empty (zero times) instead of mapped.
	Unmapped []Field
	// NoCount: the source cannot count its store (no ports.SourceCounter,
	// or CountMemories reports domain.ErrUnsupported). Without it a source
	// that cannot count fails the kit.
	NoCount bool
	// NoFingerprint: the store has no file fingerprint (no
	// ports.SourceFingerprinter, or Fingerprint reports
	// domain.ErrUnsupported). Without it such a source fails the kit.
	NoFingerprint bool
}

func (c Capabilities) mapped(field Field) bool { return !slices.Contains(c.Unmapped, field) }

// vectorTolerance bounds the difference between a seeded and a read value.
const vectorTolerance = 1e-6

// Run runs the conformance sub-tests against store. Each sub-test seeds a
// fresh store.
func Run(t *testing.T, store Store, caps Capabilities) {
	t.Helper()
	if caps.PageSize <= 0 {
		caps.PageSize = 5
	}
	k := kit{store: store, caps: caps}
	t.Run("descriptor", k.descriptor)
	t.Run("full read", k.fullRead)
	t.Run("second run reads nothing new", k.secondRun)
	t.Run("resume mid-way", k.resume)
	t.Run("incremental", k.incremental)
	t.Run("cancellation", k.cancellation)
	t.Run("vectors", k.vectors)
	t.Run("read-only", k.readOnly)
	t.Run("hostile ids", k.hostile)
	t.Run("count", k.count)
	t.Run("fingerprint", k.fingerprint)
	t.Run("relations", k.relations)
}

type kit struct {
	store Store
	caps  Capabilities
}

func (k kit) seed(t *testing.T, memories []Memory) Handle {
	t.Helper()
	h := k.store.Seed(t, memories)
	switch {
	case h.Source == nil:
		t.Fatal("Handle.Source is nil")
	case h.ExternalID == nil:
		t.Fatal("Handle.ExternalID is nil")
	case h.Reopen == nil:
		t.Fatal("Handle.Reopen is nil")
	case h.Apply == nil && (k.caps.Updates || k.caps.Tombstones):
		t.Fatal("Handle.Apply is nil but Updates or Tombstones is set")
	}
	return h
}

func (k kit) descriptor(t *testing.T) {
	h := k.seed(t, Fixture())
	desc := h.Source.Descriptor()
	if err := desc.Validate(); err != nil {
		t.Fatalf("descriptor invalid: %v", err)
	}
	if strings.TrimSpace(desc.Provider) == "" || desc.Provider != h.Connection.Provider {
		t.Fatalf("descriptor provider %q, connection provider %q", desc.Provider, h.Connection.Provider)
	}
	if err := desc.ValidateConnection(h.Connection); err != nil {
		t.Fatalf("connection rejected by its descriptor: %v", err)
	}
	if k.caps.Tombstones && !desc.Capabilities.Deletes {
		t.Error("store reports tombstones but the descriptor does not declare Deletes")
	}
	if k.caps.Updates && !desc.Capabilities.Incremental {
		t.Error("store re-emits updates but the descriptor does not declare Incremental")
	}
	if err := h.Source.Check(context.Background()); err != nil {
		t.Fatalf("Check on the seeded store: %v", err)
	}
}

func (k kit) fullRead(t *testing.T) {
	memories := Fixture()
	h := k.seed(t, memories)
	items, _ := Drain(t, h.Source, h.Connection, nil, k.caps.PageSize)
	k.expectExactly(t, h, items, memories)
}

func (k kit) secondRun(t *testing.T) {
	h := k.seed(t, Fixture())
	first, checkpoints := Drain(t, h.Source, h.Connection, nil, k.caps.PageSize)
	again, _ := Drain(t, h.Source, h.Connection, checkpoints, k.caps.PageSize)
	reopened, _ := Drain(t, h.Reopen(t), h.Connection, checkpoints, k.caps.PageSize)
	if k.caps.Rescans || k.caps.Overlap {
		k.expectSameItems(t, first, again)
		k.expectSameItems(t, first, reopened)
		return
	}
	if len(again) != 0 {
		t.Fatalf("second run read %d items, want 0 (first: %s)", len(again), again[0].Ref.ExternalID)
	}
	if len(reopened) != 0 {
		t.Fatalf("second run on a reopened source read %d items, want 0", len(reopened))
	}
}

// expectSameItems checks that a rescan emitted the items of the first run
// again with the same content hash, so the host stores nothing new. A source
// with an overlap window may emit only a part of them.
func (k kit) expectSameItems(t *testing.T, first, again []domain.Item) {
	t.Helper()
	want := map[string]string{}
	for _, item := range first {
		want[item.Ref.ExternalID] = item.WithHash().Hash
	}
	seen := map[string]bool{}
	for _, item := range again {
		id := item.Ref.ExternalID
		hash, known := want[id]
		switch {
		case !known:
			t.Errorf("rescan emitted %q, which the first run did not", id)
		case seen[id]:
			t.Errorf("rescan emitted %q twice", id)
		case item.WithHash().Hash != hash:
			t.Errorf("rescan changed the content hash of %q", id)
		}
		seen[id] = true
	}
	if !k.caps.Overlap && len(seen) != len(want) {
		t.Errorf("rescan emitted %d of the %d items of the first run", len(seen), len(want))
	}
}

func (k kit) resume(t *testing.T) {
	memories := Fixture()
	if len(memories) <= k.caps.PageSize {
		t.Fatalf("PageSize %d does not split the %d fixture memories", k.caps.PageSize, len(memories))
	}
	h := k.seed(t, memories)
	first, checkpoints := Step(t, h.Source, h.Connection, nil, k.caps.PageSize)
	if !first.More {
		t.Fatalf("first batch of %d items reports More=false with limit %d", len(first.Items), k.caps.PageSize)
	}
	rest, _ := Drain(t, h.Reopen(t), h.Connection, checkpoints, k.caps.PageSize)
	k.expectExactly(t, h, append(first.Items, rest...), memories)
}

func (k kit) incremental(t *testing.T) {
	if !k.caps.Updates {
		t.Skip("store does not re-emit updates")
	}
	h := k.seed(t, Fixture())
	_, checkpoints := Drain(t, h.Source, h.Connection, nil, k.caps.PageSize)
	changes := Updated()
	h.Apply(t, changes)
	items, _ := Drain(t, h.Source, h.Connection, checkpoints, k.caps.PageSize)

	var live []Memory
	var tombstoned []Memory
	changed := map[string]bool{}
	for _, m := range changes {
		changed[m.ID] = true
		if m.Deleted {
			tombstoned = append(tombstoned, m)
		} else {
			live = append(live, m)
		}
	}
	if k.caps.Rescans {
		// A rescan emits the whole live state: the changes and every
		// untouched memory.
		for _, m := range Fixture() {
			if !changed[m.ID] {
				live = append(live, m)
			}
		}
	}
	var liveItems []domain.Item
	tombstones := map[string]int{}
	for _, item := range items {
		if item.Deleted {
			tombstones[item.Ref.ExternalID]++
			k.checkTombstone(t, h, item)
			continue
		}
		liveItems = append(liveItems, item)
	}
	if k.caps.Overlap {
		liveItems = k.dropOverlap(t, h, liveItems, changed)
	}
	k.expectExactly(t, h, liveItems, live)
	for _, m := range tombstoned {
		count := tombstones[h.ExternalID(m)]
		delete(tombstones, h.ExternalID(m))
		switch {
		case k.caps.Tombstones && count != 1:
			t.Errorf("memory %q: %d tombstones, want 1", m.ID, count)
		case !k.caps.Tombstones && count != 0:
			t.Errorf("memory %q: tombstone reported by a store without tombstones", m.ID)
		}
	}
	for id := range tombstones {
		t.Errorf("unexpected tombstone %q", id)
	}
}

// dropOverlap removes the untouched memories an overlap window emitted again
// from items, after checking that each is still mapped as the fixture says.
func (k kit) dropOverlap(t *testing.T, h Handle, items []domain.Item, changed map[string]bool) []domain.Item {
	t.Helper()
	untouched := map[string]Memory{}
	for _, m := range Fixture() {
		if !changed[m.ID] {
			untouched[h.ExternalID(m)] = m
		}
	}
	var rest, again []domain.Item
	var memories []Memory
	seen := map[string]bool{}
	for _, item := range items {
		m, ok := untouched[item.Ref.ExternalID]
		if !ok {
			rest = append(rest, item)
			continue
		}
		if seen[item.Ref.ExternalID] {
			t.Errorf("overlap emitted %q twice", item.Ref.ExternalID)
			continue
		}
		seen[item.Ref.ExternalID] = true
		again = append(again, item)
		memories = append(memories, m)
	}
	k.expectExactly(t, h, again, memories)
	return rest
}

func (k kit) cancellation(t *testing.T) {
	h := k.seed(t, Fixture())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	started := time.Now()
	_, err := h.Source.Read(ctx, ports.ReadRequest{Connection: h.Connection, Limit: k.caps.PageSize})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Read with a cancelled context: err = %v, want context.Canceled", err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("Read with a cancelled context took %s", elapsed)
	}
}

func (k kit) vectors(t *testing.T) {
	memories := Fixture()
	h := k.seed(t, memories)
	ctx := context.Background()
	vs, ok := h.Source.(ports.VectorSource)
	if !k.caps.Vectors {
		if ok {
			space, err := vs.VectorSpace(ctx)
			if err != nil || !space.IsZero() {
				t.Fatalf("store without vectors: VectorSpace = %+v, %v; want the zero space and nil", space, err)
			}
		}
		t.Skip("store has no vectors")
	}
	if !ok {
		t.Fatal("source does not implement ports.VectorSource")
	}
	space, err := vs.VectorSpace(ctx)
	if err != nil {
		t.Fatalf("VectorSpace: %v", err)
	}
	if space != k.caps.Space {
		t.Fatalf("VectorSpace = %+v, want %+v", space, k.caps.Space)
	}
	k.expectVectors(t, h, vs, space, memories)

	unknown, err := vs.Vectors(ctx, []string{h.ExternalID(Memory{ID: "no-such-memory"})})
	if err != nil || len(unknown) != 0 {
		t.Fatalf("Vectors(unknown id) = %d vectors, %v; want none and nil", len(unknown), err)
	}
	tooMany := make([]string, ports.MaxVectorBatch+1)
	for index := range tooMany {
		tooMany[index] = h.ExternalID(Memory{ID: fmt.Sprintf("bulk-%d", index)})
	}
	if _, err := vs.Vectors(ctx, tooMany); err == nil {
		t.Fatalf("Vectors accepted %d ids, the limit is %d", len(tooMany), ports.MaxVectorBatch)
	}

	if !k.caps.Updates {
		return
	}
	// After the second generation a deleted memory has no vector and a
	// changed one has its new vector.
	changes := Updated()
	h.Apply(t, changes)
	after := byID(memories)
	for _, m := range changes {
		after[m.ID] = m
	}
	var expected []Memory
	for _, m := range after {
		expected = append(expected, m)
	}
	slices.SortFunc(expected, func(a, b Memory) int { return strings.Compare(a.ID, b.ID) })
	k.expectVectors(t, h, vs, space, expected)
}

// expectVectors asks for the vectors of every memory and checks that exactly
// the live memories with a vector come back, once each, with their values.
func (k kit) expectVectors(t *testing.T, h Handle, vs ports.VectorSource, space domain.VectorSpace, memories []Memory) {
	t.Helper()
	ids := make([]string, 0, len(memories))
	want := map[string]Memory{}
	for _, m := range memories {
		id := h.ExternalID(m)
		ids = append(ids, id)
		if !m.Deleted && len(m.Vector) > 0 {
			want[id] = m
		}
	}
	got, err := vs.Vectors(context.Background(), ids)
	if err != nil {
		t.Fatalf("Vectors: %v", err)
	}
	seen := map[string]bool{}
	for _, vector := range got {
		m, ok := want[vector.ExternalID]
		switch {
		case !ok:
			t.Errorf("unexpected vector for %q", vector.ExternalID)
			continue
		case seen[vector.ExternalID]:
			t.Errorf("memory %q: vector returned twice", m.ID)
			continue
		}
		seen[vector.ExternalID] = true
		if err := vector.Validate(space); err != nil {
			t.Errorf("memory %q: vector invalid for the space: %v", m.ID, err)
			continue
		}
		for index, value := range vector.Values {
			if math.Abs(float64(value)-float64(m.Vector[index])) > vectorTolerance {
				t.Errorf("memory %q: vector[%d] = %v, want %v", m.ID, index, value, m.Vector[index])
				break
			}
		}
	}
	for id, m := range want {
		if !seen[id] {
			t.Errorf("memory %q: vector missing", m.ID)
		}
	}
}

func (k kit) readOnly(t *testing.T) {
	h := k.seed(t, Fixture())
	if h.StoreDir == "" {
		t.Skip("store is not a directory")
	}
	before := snapshot(t, h.StoreDir)
	ctx := context.Background()
	if err := h.Source.Check(ctx); err != nil {
		t.Fatalf("Check: %v", err)
	}
	Drain(t, h.Source, h.Connection, nil, k.caps.PageSize)
	if vs, ok := h.Source.(ports.VectorSource); ok {
		if _, err := vs.VectorSpace(ctx); err != nil {
			t.Fatalf("VectorSpace: %v", err)
		}
		ids := make([]string, 0, len(Fixture()))
		for _, m := range Fixture() {
			ids = append(ids, h.ExternalID(m))
		}
		if _, err := vs.Vectors(ctx, ids); err != nil {
			t.Fatalf("Vectors: %v", err)
		}
	}
	if counter, ok := h.Source.(ports.SourceCounter); ok {
		if _, err := counter.CountMemories(ctx); err != nil && !errors.Is(err, domain.ErrUnsupported) {
			t.Fatalf("CountMemories: %v", err)
		}
	}
	if fingerprinter, ok := h.Source.(ports.SourceFingerprinter); ok {
		if _, err := fingerprinter.Fingerprint(ctx); err != nil && !errors.Is(err, domain.ErrUnsupported) {
			t.Fatalf("Fingerprint: %v", err)
		}
	}
	if changes := diffSnapshots(before, snapshot(t, h.StoreDir)); len(changes) > 0 {
		slices.Sort(changes)
		t.Fatalf("the source changed its store: %s", strings.Join(changes, ", "))
	}
}

func (k kit) hostile(t *testing.T) {
	if !k.caps.HostileIDs {
		t.Skip("store cannot hold the hostile ids")
	}
	valid := Fixture()[0]
	h := k.seed(t, append([]Memory{valid}, HostileIDs()...))
	items, _ := Drain(t, h.Source, h.Connection, nil, k.caps.PageSize)
	k.expectExactly(t, h, items, []Memory{valid})
}

// expectExactly checks that items are exactly one live item per memory, each
// mapped as the family norm requires.
func (k kit) expectExactly(t *testing.T, h Handle, items []domain.Item, memories []Memory) {
	t.Helper()
	want := make(map[string]Memory, len(memories))
	for _, m := range memories {
		want[h.ExternalID(m)] = m
	}
	seen := map[string]bool{}
	for _, item := range items {
		id := item.Ref.ExternalID
		m, ok := want[id]
		switch {
		case !ok:
			t.Errorf("unexpected item %q (deleted=%v)", id, item.Deleted)
			continue
		case seen[id]:
			t.Errorf("memory %q: emitted twice", m.ID)
			continue
		}
		seen[id] = true
		k.checkLive(t, h, item, m)
	}
	for id, m := range want {
		if !seen[id] {
			t.Errorf("memory %q: not emitted (want external id %q)", m.ID, id)
		}
	}
}

// checkLive checks one live item against its memory. Messages name the
// memory id and never print a whole body.
func (k kit) checkLive(t *testing.T, h Handle, item domain.Item, m Memory) {
	t.Helper()
	fail := func(format string, args ...any) {
		t.Helper()
		t.Errorf("memory %q: "+format, append([]any{m.ID}, args...)...)
	}
	if item.Deleted {
		fail("emitted as a tombstone, want a live item")
		return
	}
	if err := item.Validate(); err != nil {
		fail("item invalid: %v", err)
	}
	if item.Kind != domain.ItemMemory {
		fail("kind %q, want %q", item.Kind, domain.ItemMemory)
	}
	k.checkRef(t, h, item, m)
	if item.Body != m.Text {
		fail("body differs: %s", bodyDiff(item.Body, m.Text))
	}
	wantTitle := m
	if !k.caps.mapped(FieldTitle) {
		wantTitle.Title = ""
	}
	if title := ExpectedTitle(wantTitle); item.Title != title {
		fail("title %q, want %q", item.Title, title)
	}
	expect := m
	if !k.caps.mapped(FieldAuthor) {
		expect.Author = ""
	}
	if !k.caps.mapped(FieldLabels) {
		expect.Labels = nil
	}
	if !k.caps.mapped(FieldTimes) {
		expect.CreatedAt, expect.UpdatedAt = time.Time{}, time.Time{}
	}
	if !k.caps.mapped(FieldURL) {
		expect.URL = ""
	}
	if item.Author != expect.Author {
		fail("author %q, want %q", item.Author, expect.Author)
	}
	if !slices.Equal(item.Labels, expect.Labels) && (len(item.Labels) != 0 || len(expect.Labels) != 0) {
		fail("labels %q, want %q", item.Labels, expect.Labels)
	}
	if !item.CreatedAt.Equal(expect.CreatedAt) || !item.UpdatedAt.Equal(expect.UpdatedAt) {
		fail("times created=%s updated=%s, want created=%s updated=%s",
			item.CreatedAt.Format(time.RFC3339), item.UpdatedAt.Format(time.RFC3339),
			expect.CreatedAt.Format(time.RFC3339), expect.UpdatedAt.Format(time.RFC3339))
	}
	if item.URL != expect.URL {
		fail("url %q, want %q", item.URL, expect.URL)
	}
	wantProject := ""
	if len(h.Connection.Projects) == 1 {
		wantProject = h.Connection.Projects[0]
	}
	if item.ProjectID != wantProject {
		fail("project %q, want %q", item.ProjectID, wantProject)
	}
}

func (k kit) checkTombstone(t *testing.T, h Handle, item domain.Item) {
	t.Helper()
	if err := item.Ref.Validate(); err != nil {
		t.Errorf("tombstone %q: ref invalid: %v", item.Ref.ExternalID, err)
	}
	if item.Ref.ConnectionID != h.Connection.ID {
		t.Errorf("tombstone %q: connection %q, want %q", item.Ref.ExternalID, item.Ref.ConnectionID, h.Connection.ID)
	}
}

// checkRef checks the connection id and the <provider>:<collection>:<id>
// form of the external id.
func (k kit) checkRef(t *testing.T, h Handle, item domain.Item, m Memory) {
	t.Helper()
	if item.Ref.ConnectionID != h.Connection.ID {
		t.Errorf("memory %q: connection %q, want %q", m.ID, item.Ref.ConnectionID, h.Connection.ID)
	}
	id := item.Ref.ExternalID
	prefix := h.Source.Descriptor().Provider + ":"
	suffix := ":" + m.ID
	collection := strings.TrimSuffix(strings.TrimPrefix(id, prefix), suffix)
	if !strings.HasPrefix(id, prefix) || !strings.HasSuffix(id, suffix) || collection == "" || len(prefix)+len(collection)+len(suffix) != len(id) {
		t.Errorf("memory %q: external id %q is not <provider>:<collection>:<foreign id>", m.ID, id)
	}
}

// bodyDiff describes where two bodies differ without printing them.
func bodyDiff(got, want string) string {
	limit := min(len(got), len(want))
	offset := limit
	for index := range limit {
		if got[index] != want[index] {
			offset = index
			break
		}
	}
	return fmt.Sprintf("got %d bytes, want %d bytes, first difference at byte %d", len(got), len(want), offset)
}
