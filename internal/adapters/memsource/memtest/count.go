package memtest

import (
	"context"
	"errors"
	"regexp"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// count checks a ports.SourceCounter: exactly the fixture's live memories
// (and its delete, for a store with tombstones) before and after a full read
// and after a later generation; hostile ids are counted and, when the source
// reports skips, reported as skipped. Whenever the source reports skips,
// Live − Skipped must equal the live items a full read emits, so the count
// rules cannot drift from Read.
func (k kit) count(t *testing.T) {
	h := k.seed(t, Fixture())
	counter, ok := k.counterOf(t, h)
	if !ok {
		return
	}
	live := len(Fixture())
	if got := countOf(t, counter); got.Rescans != k.caps.Rescans {
		t.Errorf("SourceCount.Rescans = %v, want %v (Capabilities.Rescans)", got.Rescans, k.caps.Rescans)
	}
	expectCount(t, counter, live, 0, "before a read")
	_, checkpoints := Drain(t, h.Source, h.Connection, nil, k.caps.PageSize)
	expectCount(t, counter, live, 0, "after a full read")
	k.expectReadMatchesCount(t, h, counter, "the fixture")
	if h.Apply != nil && (k.caps.Updates || k.caps.Tombstones) {
		changes := Updated()
		h.Apply(t, changes)
		deleted := 0
		if k.caps.Tombstones {
			deleted = 1
		}
		// Updated changes two memories, adds one and deletes one.
		expectCount(t, counter, live, deleted, "after a later generation")
		Drain(t, h.Source, h.Connection, checkpoints, k.caps.PageSize)
		expectCount(t, counter, live, deleted, "after the later generation was read")
		k.expectReadMatchesCount(t, h, counter, "the later generation")
	}
	if k.caps.HostileIDs {
		hostile := k.seed(t, append([]Memory{Fixture()[0]}, HostileIDs()...))
		hostileCounter, _ := k.counterOf(t, hostile)
		got := countOf(t, hostileCounter)
		if got.Live != 1+len(HostileIDs()) {
			t.Errorf("hostile store: Live = %d, want %d (skipped rows are counted)", got.Live, 1+len(HostileIDs()))
		}
		if got.SkipsCounted && got.Skipped != len(HostileIDs()) {
			t.Errorf("hostile store: Skipped = %d, want %d", got.Skipped, len(HostileIDs()))
		}
		k.expectReadMatchesCount(t, hostile, hostileCounter, "the hostile store")
	}
}

// expectReadMatchesCount compares Live − Skipped with the live ids of a full
// read from the start (the last item of an id decides).
func (k kit) expectReadMatchesCount(t *testing.T, h Handle, counter ports.SourceCounter, what string) {
	t.Helper()
	got := countOf(t, counter)
	if !got.SkipsCounted {
		return
	}
	items, _ := Drain(t, h.Source, h.Connection, nil, k.caps.PageSize)
	state := map[string]bool{}
	for _, item := range items {
		state[item.Ref.ExternalID] = !item.Deleted
	}
	read := 0
	for _, isLive := range state {
		if isLive {
			read++
		}
	}
	if got.Live-got.Skipped != read {
		t.Errorf("%s: Live %d − Skipped %d = %d, but a full read emits %d live items", what, got.Live, got.Skipped, got.Live-got.Skipped, read)
	}
}

// counterOf returns the source's counter. A source that declares NoCount
// must really not count; one that does not declare it must count.
func (k kit) counterOf(t *testing.T, h Handle) (ports.SourceCounter, bool) {
	t.Helper()
	counter, ok := h.Source.(ports.SourceCounter)
	if k.caps.NoCount {
		if ok {
			if _, err := counter.CountMemories(context.Background()); !errors.Is(err, domain.ErrUnsupported) {
				t.Fatalf("Capabilities.NoCount is set, but CountMemories answered (err %v)", err)
			}
		}
		return nil, false
	}
	if !ok {
		t.Fatal("source does not implement ports.SourceCounter; implement it or set Capabilities.NoCount")
	}
	return counter, true
}

func countOf(t *testing.T, counter ports.SourceCounter) ports.SourceCount {
	t.Helper()
	got, err := counter.CountMemories(context.Background())
	if err != nil {
		t.Fatalf("CountMemories: %v (set Capabilities.NoCount for a source that cannot count)", err)
	}
	return got
}

func expectCount(t *testing.T, counter ports.SourceCounter, live, deleted int, when string) {
	t.Helper()
	got := countOf(t, counter)
	if got.Live != live || got.Deleted != deleted {
		t.Errorf("%s: count = %d live, %d deleted; want %d, %d", when, got.Live, got.Deleted, live, deleted)
	}
	if got.SkipsCounted && got.Skipped != 0 {
		t.Errorf("%s: Skipped = %d, want 0", when, got.Skipped)
	}
}

var hexSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)

// fingerprint checks a ports.SourceFingerprinter: lower-case hex SHA-256,
// unchanged by every read the source does, changed by a later generation.
func (k kit) fingerprint(t *testing.T) {
	h := k.seed(t, Fixture())
	ctx := context.Background()
	fingerprinter, ok := h.Source.(ports.SourceFingerprinter)
	if k.caps.NoFingerprint {
		if ok {
			if _, err := fingerprinter.Fingerprint(ctx); !errors.Is(err, domain.ErrUnsupported) {
				t.Fatalf("Capabilities.NoFingerprint is set, but Fingerprint answered (err %v)", err)
			}
		}
		return
	}
	if !ok {
		t.Fatal("source does not implement ports.SourceFingerprinter; implement it or set Capabilities.NoFingerprint")
	}
	first, err := fingerprinter.Fingerprint(ctx)
	if err != nil {
		t.Fatalf("Fingerprint: %v (set Capabilities.NoFingerprint for a store without files)", err)
	}
	if !hexSHA256.MatchString(first) {
		t.Fatalf("Fingerprint = %q, want 64 lower-case hex digits", first)
	}
	if err := h.Source.Check(ctx); err != nil {
		t.Fatalf("Check: %v", err)
	}
	Drain(t, h.Source, h.Connection, nil, k.caps.PageSize)
	if vs, ok := h.Source.(ports.VectorSource); ok {
		_, _ = vs.VectorSpace(ctx)
	}
	if again, err := fingerprinter.Fingerprint(ctx); err != nil || again != first {
		t.Fatalf("fingerprint after a full read = %q (%v), want %q", again, err, first)
	}
	if h.Apply == nil {
		return
	}
	h.Apply(t, Updated())
	changed, err := fingerprinter.Fingerprint(ctx)
	if err != nil {
		t.Fatalf("Fingerprint after a change: %v", err)
	}
	if changed == first {
		t.Fatal("fingerprint unchanged after the store changed")
	}
}
