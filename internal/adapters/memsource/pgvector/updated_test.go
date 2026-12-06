package pgvector_test

import (
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/memmap"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/memtest"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/pgvector"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/pgvector/pgvectorfake"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// updatedFixture seeds the fixture into a fake with updatedcolumn mapped.
func updatedFixture(t *testing.T) (*pgvectorfake.Backend, *pgvector.Source, domain.Connection) {
	t.Helper()
	backend := pgvectorfake.New("public", "memories", "id", fixtureColumns()...)
	for _, m := range memtest.Fixture() {
		backend.Put(fixtureRecord(m))
	}
	conn := fixtureConnection(true)
	src, err := pgvector.NewSourceWith(conn, backend, nil)
	if err != nil {
		t.Fatal(err)
	}
	return backend, src, conn
}

func hashes(items []domain.Item) map[string]string {
	out := map[string]string{}
	for _, item := range items {
		out[item.Ref.ExternalID] = item.WithHash().Hash
	}
	return out
}

func externalID(id string) string { return "pgvector:public.memories:" + id }

func latestUpdate() time.Time {
	var latest time.Time
	for _, m := range memtest.Fixture() {
		if m.UpdatedAt.After(latest) {
			latest = m.UpdatedAt
		}
	}
	return latest
}

// TestUpdatedModeSecondRunReadsOnlyTheOverlap: a second run over an
// unchanged table emits only NULL-updated rows and rows inside the overlap
// window, with the hashes of the first run (the host drops them).
func TestUpdatedModeSecondRunReadsOnlyTheOverlap(t *testing.T) {
	_, src, conn := updatedFixture(t)
	first, checkpoints := memtest.Drain(t, src, conn, nil, 5)
	again, _ := memtest.Drain(t, src, conn, checkpoints, 5)

	if len(first) != len(memtest.Fixture()) {
		t.Fatalf("first run read %d items, want %d", len(first), len(memtest.Fixture()))
	}
	window := latestUpdate().Add(-pgvector.UpdatedOverlap)
	want := map[string]bool{}
	for _, m := range memtest.Fixture() {
		if m.UpdatedAt.IsZero() || !m.UpdatedAt.Before(window) {
			want[externalID(m.ID)] = true
		}
	}
	firstHashes := hashes(first)
	for id, hash := range hashes(again) {
		if !want[id] || firstHashes[id] != hash {
			t.Errorf("second run emitted %q (in window %v, same hash %v)", id, want[id], firstHashes[id] == hash)
		}
		delete(want, id)
	}
	if len(want) != 0 || len(again) >= len(first) {
		t.Fatalf("second run missed %v or re-read everything (%d items)", want, len(again))
	}
}

// TestUpdatedModeReadsLateRows: a NULL-updated row inserted after the first
// pass with a low id, a lower-id row updated in the boundary instant, and a
// row whose transaction committed late inside the overlap are all read.
func TestUpdatedModeReadsLateRows(t *testing.T) {
	backend, src, conn := updatedFixture(t)
	_, checkpoints := memtest.Drain(t, src, conn, nil, 5)
	boundary := latestUpdate()
	backend.Put(
		pgvectorfake.Record{"id": "0-late-null", "body": "Inserted later without an updated time."},
		pgvectorfake.Record{"id": "0-boundary", "body": "Updated in the boundary instant.", "updated_at": boundary},
		pgvectorfake.Record{"id": "0-late-commit", "body": "Committed late.", "updated_at": boundary.Add(-2 * time.Minute)},
		pgvectorfake.Record{"id": "0-too-old", "body": "Moved backwards past the window.", "updated_at": boundary.Add(-time.Hour)},
	)

	items, _ := memtest.Drain(t, src, conn, checkpoints, 5)

	got := hashes(items)
	for _, id := range []string{"0-late-null", "0-boundary", "0-late-commit"} {
		if _, ok := got[externalID(id)]; !ok {
			t.Errorf("row %q was not read", id)
		}
	}
	if _, ok := got[externalID("0-too-old")]; ok {
		t.Error("a row older than the overlap window was read (documented as not seen)")
	}
}

// TestUpdatedModeReadsChangesAndResumesStrictly: changed rows are read on
// the next run, and a pass resumed from a mid-pass checkpoint neither repeats
// nor skips rows.
func TestUpdatedModeReadsChangesAndResumesStrictly(t *testing.T) {
	backend, src, conn := updatedFixture(t)
	batch, mid := memtest.Step(t, src, conn, nil, 3)
	rest, checkpoints := memtest.Drain(t, src, conn, mid, 3)
	all := append(batch.Items, rest...)
	if len(hashes(all)) != len(all) || len(all) != len(memtest.Fixture()) {
		t.Fatalf("resumed pass read %d items (%d distinct), want %d", len(all), len(hashes(all)), len(memtest.Fixture()))
	}
	for _, m := range memtest.Updated() {
		if m.Deleted {
			backend.Remove(m.ID)
		} else {
			backend.Put(fixtureRecord(m))
		}
	}

	items, _ := memtest.Drain(t, src, conn, checkpoints, 3)

	got := hashes(items)
	for _, m := range memtest.Updated() {
		if _, ok := got[externalID(m.ID)]; ok == m.Deleted {
			t.Errorf("change of %q: read=%v deleted=%v", m.ID, ok, m.Deleted)
		}
	}
}

// TestLongIDsAreSkippedByTheQuery: a 70 KB id never reaches a cursor, so the
// next run is not blocked by an invalid checkpoint.
func TestLongIDsAreSkippedByTheQuery(t *testing.T) {
	for _, updated := range []bool{true, false} {
		backend := pgvectorfake.New("public", "memories", "id", fixtureColumns()...)
		long := strings.Repeat("x", 70*1024)
		backend.Put(
			pgvectorfake.Record{"id": "a", "body": "First."},
			pgvectorfake.Record{"id": long, "body": "Long id."},
		)
		conn := fixtureConnection(updated)
		src, _ := pgvector.NewSourceWith(conn, backend, nil)

		first, checkpoints := memtest.Drain(t, src, conn, nil, 1)
		backend.Put(pgvectorfake.Record{"id": "zz", "body": "Later."})
		second, _ := memtest.Drain(t, src, conn, checkpoints, 1)

		if len(first) != 1 || len(hashes(second)) == 0 || hashes(second)[externalID("zz")] == "" {
			t.Fatalf("updated=%v: first %d, second %v", updated, len(first), hashes(second))
		}
	}
}

// TestPayloadTextMustBeAJSONString: in payload mode a number, boolean,
// object or array under the text key is missing text, never "42".
func TestPayloadTextMustBeAJSONString(t *testing.T) {
	columns := []pgvector.Column{{Name: "id", Type: "text", TypeMod: -1}, {Name: "payload", Type: "jsonb", TypeMod: -1}}
	backend := pgvectorfake.New("public", "mem", "id", columns...)
	backend.Put(
		pgvectorfake.Record{"id": "s", "payload": map[string]any{"data": "A string.", "created_at": "2026-11-02T10:30:00Z", "tags": "one"}},
		pgvectorfake.Record{"id": "n", "payload": map[string]any{"data": 42}},
		pgvectorfake.Record{"id": "b", "payload": map[string]any{"data": true}},
		pgvectorfake.Record{"id": "o", "payload": map[string]any{"data": map[string]any{"text": "x"}}},
		pgvectorfake.Record{"id": "a", "payload": map[string]any{"data": []string{"x"}}},
		pgvectorfake.Record{"id": "t", "payload": map[string]any{"data": "Typed times.", "created_at": true, "tags": 7}},
	)
	conn := domain.Connection{ID: "mem", Provider: pgvector.Name, Settings: map[string]string{
		"host": "localhost", "database": "app", "user": "reader", "sslmode": "disable", "table": "mem", "idcolumn": "id",
	}}
	preset := pgvector.Preset{Provider: "mem0", PayloadColumn: "payload", Mapping: memmap.PayloadMapping{Text: "data", Created: "created_at", Labels: "tags"}}
	src, err := pgvector.NewSourceWith(conn, backend, &preset)
	if err != nil {
		t.Fatal(err)
	}

	items, _ := memtest.Drain(t, src, conn, nil, 10)

	if len(items) != 2 || src.Stats().MissingText != 4 {
		t.Fatalf("items = %v, stats = %+v", hashes(items), src.Stats())
	}
	for _, item := range items {
		if strings.HasSuffix(item.Ref.ExternalID, ":t") && (!item.CreatedAt.IsZero() || len(item.Labels) != 0) {
			t.Fatalf("wrongly typed payload keys were mapped: %+v", item)
		}
	}
}

func TestSSLModeDisableOnlyForLoopback(t *testing.T) {
	backend := pgvectorfake.New("public", "memories", "id", fixtureColumns()...)
	remote := withSettings(fixtureConnection(true), map[string]string{"sslmode": "disable"})
	if _, err := pgvector.NewSourceWith(remote, backend, nil); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("remote disable: %v", err)
	}
	for _, host := range []string{"localhost", "127.0.0.1", "::1"} {
		local := withSettings(fixtureConnection(true), map[string]string{"sslmode": "disable", "host": host})
		if _, err := pgvector.NewSourceWith(local, backend, nil); err != nil {
			t.Errorf("%s: %v", host, err)
		}
	}
}
