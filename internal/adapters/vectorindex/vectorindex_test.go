package vectorindex

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

var space3 = domain.VectorSpace{Model: "m", Dim: 3, Metric: domain.VectorMetricCosine, Normalised: true}

func newStore(t *testing.T) *Store {
	t.Helper()
	s := New(filepath.Join(t.TempDir(), "index", "vectors.db"))
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func row(key, hash, project, kind string, values ...float32) ports.VectorRow {
	return ports.VectorRow{VectorKey: ports.VectorKey{DocKey: key, ContentHash: hash}, ProjectID: project,
		Kind: kind, Values: unit(values), Origin: ports.VectorOriginEmbedded}
}

func unit(values []float32) []float32 {
	var sum float64
	for _, v := range values {
		sum += float64(v * v)
	}
	out := make([]float32, len(values))
	for i, v := range values {
		out[i] = float32(float64(v) / math.Sqrt(sum))
	}
	return out
}

func TestReadsDoNotCreateFile(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	want := []ports.VectorKey{{DocKey: "p/a", ContentHash: "h"}}
	missing, err := s.Missing(ctx, space3, want)
	if err != nil || len(missing) != 1 {
		t.Fatalf("missing = %v, %v", missing, err)
	}
	if _, err := s.Stats(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Prune(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if hits, err := s.Nearest(ctx, space3, []float32{1, 0, 0}, 5, ports.VectorFilter{}); err != nil || len(hits) != 0 {
		t.Fatalf("nearest = %v, %v", hits, err)
	}
	if err := s.Delete(ctx, []string{"p/a"}); err != nil {
		t.Fatal(err)
	}
	if s.Exists() {
		t.Fatal("read created the sidecar file")
	}
}

func TestUpsertMissingDeletePruneStats(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	rows := []ports.VectorRow{row("p/a", "h1", "p", "note", 1, 0, 0), row("p/b", "h2", "p", "decision", 0, 1, 0)}
	foreign := row("p/c", "h3", "p", "note", 0, 0, 1)
	foreign.Origin = ports.ForeignVectorOrigin("mem")
	if err := s.Upsert(ctx, space3, append(rows, foreign)); err != nil {
		t.Fatal(err)
	}
	if !s.Exists() {
		t.Fatal("write did not create the file")
	}
	missing, err := s.Missing(ctx, space3, []ports.VectorKey{
		{DocKey: "p/a", ContentHash: "h1"}, {DocKey: "p/b", ContentHash: "changed"}, {DocKey: "p/z", ContentHash: "h"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(missing) != 2 || missing[0].DocKey != "p/b" || missing[1].DocKey != "p/z" {
		t.Fatalf("missing = %v", missing)
	}
	other := space3
	other.Model = "other"
	if missing, _ := s.Missing(ctx, other, []ports.VectorKey{{DocKey: "p/a", ContentHash: "h1"}}); len(missing) != 1 {
		t.Fatalf("other space shares vectors: %v", missing)
	}
	stats, err := s.Stats(ctx)
	if err != nil || len(stats) != 1 || stats[0].ByOrigin["embedded"] != 2 || stats[0].ByOrigin["foreign:mem"] != 1 {
		t.Fatalf("stats = %+v, %v", stats, err)
	}
	if err := s.Delete(ctx, []string{"p/b"}); err != nil {
		t.Fatal(err)
	}
	pruned, err := s.Prune(ctx, map[string]struct{}{"p/a": {}})
	if err != nil || pruned != 1 {
		t.Fatalf("pruned = %d, %v", pruned, err)
	}
	stats, _ = s.Stats(ctx)
	if stats[0].ByOrigin["embedded"] != 1 || stats[0].ByOrigin["foreign:mem"] != 0 {
		t.Fatalf("stats after prune = %+v", stats)
	}
}

func TestUpsertRejectsBadRows(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	bad := []ports.VectorRow{
		row("p/a", "h", "p", "note", 1, 0),
		{VectorKey: ports.VectorKey{DocKey: "p/a", ContentHash: "h"}, Values: []float32{float32(math.NaN()), 0, 0}, Origin: "embedded"},
		{VectorKey: ports.VectorKey{DocKey: "p/a", ContentHash: "h"}, Values: []float32{1, 0, 0}, Origin: "foreign:"},
		{VectorKey: ports.VectorKey{DocKey: "", ContentHash: "h"}, Values: []float32{1, 0, 0}, Origin: "embedded"},
	}
	for i, r := range bad {
		if err := s.Upsert(ctx, space3, []ports.VectorRow{r}); err == nil {
			t.Errorf("row %d accepted", i)
		}
	}
	if err := s.Upsert(ctx, domain.VectorSpace{}, []ports.VectorRow{row("p/a", "h", "p", "note", 1, 0, 0)}); err == nil {
		t.Fatal("unknown space accepted")
	}
	if s.Exists() {
		t.Fatal("refused writes created the file")
	}
}

func TestGarbageFileReadUnreadableWriteRebuilds(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "vectors.db")
	garbage := []byte("this is not a sqlite database, just garbage bytes......")
	if err := os.WriteFile(path, garbage, 0o600); err != nil {
		t.Fatal(err)
	}
	s := New(path)
	defer s.Close()
	_, missErr := s.Missing(ctx, space3, []ports.VectorKey{{DocKey: "p/a", ContentHash: "h"}})
	_, statsErr := s.Stats(ctx)
	_, nearErr := s.Nearest(ctx, space3, []float32{1, 0, 0}, 3, ports.VectorFilter{})
	_, failErr := s.Failures(ctx, space3)
	for name, err := range map[string]error{"missing": missErr, "stats": statsErr, "nearest": nearErr, "failures": failErr} {
		if !errors.Is(err, ports.ErrVectorIndexUnreadable) {
			t.Fatalf("%s on garbage = %v", name, err)
		}
	}
	assertBytes(t, path, garbage)
	if err := s.Upsert(ctx, space3, []ports.VectorRow{row("p/a", "h", "p", "note", 1, 0, 0)}); err != nil {
		t.Fatal(err)
	}
	if missing, err := s.Missing(ctx, space3, []ports.VectorKey{{DocKey: "p/a", ContentHash: "h"}}); err != nil || len(missing) != 0 {
		t.Fatalf("missing after rebuild = %v, %v", missing, err)
	}
}

// assertBytes fails unless path holds exactly want and has no WAL files.
func assertBytes(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || string(got) != string(want) {
		t.Fatalf("file changed: %v", err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(path + suffix); !os.IsNotExist(err) {
			t.Fatalf("%s created: %v", suffix, err)
		}
	}
}

func TestPruneRebuildsDamagedButNeverCreates(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "vectors.db")
	s := New(path)
	defer s.Close()
	if _, err := s.Prune(ctx, nil); err != nil || s.Exists() {
		t.Fatalf("prune on missing file: %v, exists %v", err, s.Exists())
	}
	if err := os.WriteFile(path, []byte("garbage garbage garbage garbage garbage garbage garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Prune(ctx, nil); err != nil {
		t.Fatalf("prune on garbage: %v", err)
	}
	if stats, err := s.Stats(ctx); err != nil || len(stats) != 0 {
		t.Fatalf("stats after rebuild = %v, %v", stats, err)
	}
}

func TestOlderSchemaUnreadableThenRecreated(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "vectors.db")
	s := New(path)
	if err := s.Upsert(ctx, space3, []ports.VectorRow{row("p/a", "h", "p", "note", 1, 0, 0)}); err != nil {
		t.Fatal(err)
	}
	db, _ := s.handle(ctx, modeRead)
	if _, err := db.ExecContext(ctx, "UPDATE meta SET value = '0' WHERE key = 'schema_version'"); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	s2 := New(path)
	defer s2.Close()
	if _, err := s2.Missing(ctx, space3, []ports.VectorKey{{DocKey: "p/a", ContentHash: "h"}}); !errors.Is(err, ports.ErrVectorIndexUnreadable) {
		t.Fatalf("read of old schema = %v", err)
	}
	if err := s2.Upsert(ctx, space3, []ports.VectorRow{row("p/b", "h", "p", "note", 0, 1, 0)}); err != nil {
		t.Fatal(err)
	}
	if missing, err := s2.Missing(ctx, space3, []ports.VectorKey{{DocKey: "p/a", ContentHash: "h"}}); err != nil || len(missing) != 1 {
		t.Fatalf("old rows kept: %v, %v", missing, err)
	}
}

// filled returns a closed store path holding three vectors.
func filled(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "vectors.db")
	s := New(path)
	rows := []ports.VectorRow{row("p/a", "h", "p", "note", 1, 0, 0), row("p/b", "h", "p", "note", 0, 1, 0),
		row("p/c", "h", "p", "note", 0, 0, 1)}
	if err := s.Upsert(context.Background(), space3, rows); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func assertThreeRows(t *testing.T, path string) {
	t.Helper()
	s := New(path)
	defer s.Close()
	stats, err := s.Stats(context.Background())
	if err != nil || len(stats) != 1 || stats[0].ByOrigin["embedded"] != 3 {
		t.Fatalf("rows lost: %+v, %v", stats, err)
	}
}

func TestCancelledOrExpiredContextKeepsFile(t *testing.T) {
	path := filled(t)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, stop := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer stop()
	for name, ctx := range map[string]context.Context{"cancelled": cancelled, "expired": expired} {
		s := New(path)
		_, nearErr := s.Nearest(ctx, space3, []float32{1, 0, 0}, 3, ports.VectorFilter{})
		_, statsErr := s.Stats(ctx)
		upsertErr := s.Upsert(ctx, space3, []ports.VectorRow{row("p/d", "h", "p", "note", 1, 1, 0)})
		_, pruneErr := s.Prune(ctx, nil)
		_ = s.Close()
		for op, err := range map[string]error{"nearest": nearErr, "stats": statsErr, "upsert": upsertErr, "prune": pruneErr} {
			if err == nil || errors.Is(err, ports.ErrVectorIndexUnreadable) {
				t.Fatalf("%s %s err = %v", name, op, err)
			}
		}
		assertThreeRows(t, path)
	}
}

func TestLockedFileKeepsFile(t *testing.T) {
	old := busyTimeout
	busyTimeout = 100 * time.Millisecond
	t.Cleanup(func() { busyTimeout = old })
	path := filled(t)
	holder, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	holder.SetMaxOpenConns(1)
	ctx := context.Background()
	for _, statement := range []string{"PRAGMA locking_mode=EXCLUSIVE", "BEGIN EXCLUSIVE",
		"UPDATE meta SET value = value WHERE key = 'schema_version'"} {
		if _, err := holder.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	s := New(path)
	_, statsErr := s.Stats(ctx)
	upsertErr := s.Upsert(ctx, space3, []ports.VectorRow{row("p/d", "h", "p", "note", 1, 1, 0)})
	_ = s.Close()
	for op, err := range map[string]error{"stats": statsErr, "upsert": upsertErr} {
		if err == nil || errors.Is(err, ports.ErrVectorIndexUnreadable) {
			t.Fatalf("%s under lock = %v", op, err)
		}
	}
	if _, err := holder.ExecContext(ctx, "COMMIT"); err != nil {
		t.Fatal(err)
	}
	_ = holder.Close()
	assertThreeRows(t, path)
}

func TestTablesWithoutVersionIsBusyNotDamage(t *testing.T) {
	ctx := context.Background()
	path := filled(t)
	raw, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, "DELETE FROM meta"); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()
	s := New(path)
	defer s.Close()
	if _, err := s.Stats(ctx); !errors.Is(err, ErrSchemaIncomplete) {
		t.Fatalf("read = %v", err)
	}
	if err := s.Upsert(ctx, space3, []ports.VectorRow{row("p/d", "h", "p", "note", 1, 1, 0)}); !errors.Is(err, ErrSchemaIncomplete) {
		t.Fatalf("write = %v", err)
	}
	if !s.Exists() {
		t.Fatal("file deleted")
	}
}

func TestDeletedWhileOpenIsReopened(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "vectors.db")
	s := New(path)
	defer s.Close()
	if err := s.Upsert(ctx, space3, []ports.VectorRow{row("p/a", "h", "p", "note", 1, 0, 0)}); err != nil {
		t.Fatal(err)
	}
	if err := removeFiles(path); err != nil {
		t.Skipf("the platform refuses to delete an open database file: %v", err)
	}
	if stats, err := s.Stats(ctx); err != nil || len(stats) != 0 || s.Exists() {
		t.Fatalf("read after delete = %v, %v, exists %v", stats, err, s.Exists())
	}
	if err := s.Upsert(ctx, space3, []ports.VectorRow{row("p/b", "h", "p", "note", 0, 1, 0)}); err != nil {
		t.Fatal(err)
	}
	if !s.Exists() {
		t.Fatal("write after delete went to the old file")
	}
	stats, err := s.Stats(ctx)
	if err != nil || len(stats) != 1 || stats[0].ByOrigin["embedded"] != 1 {
		t.Fatalf("stats = %+v, %v", stats, err)
	}
}

func TestFailuresCountClearAndPrune(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	key := ports.VectorKey{DocKey: "p/a", ContentHash: "h1"}
	if failures, err := s.Failures(ctx, space3); err != nil || len(failures) != 0 || s.Exists() {
		t.Fatalf("failures on missing file = %v, %v", failures, err)
	}
	for range 2 {
		if err := s.RecordFailure(ctx, space3, key, at); err != nil {
			t.Fatal(err)
		}
	}
	failures, err := s.Failures(ctx, space3)
	if err != nil || len(failures) != 1 || failures[0].Count != 2 || !failures[0].FailedAt.Equal(at) {
		t.Fatalf("failures = %+v, %v", failures, err)
	}
	if err := s.RecordFailure(ctx, space3, ports.VectorKey{DocKey: "p/a", ContentHash: "h2"}, at); err != nil {
		t.Fatal(err)
	}
	if failures, _ = s.Failures(ctx, space3); failures[0].Count != 1 || failures[0].ContentHash != "h2" {
		t.Fatalf("changed hash = %+v", failures)
	}
	if err := s.Upsert(ctx, space3, []ports.VectorRow{row("p/a", "h2", "p", "note", 1, 0, 0)}); err != nil {
		t.Fatal(err)
	}
	if failures, _ = s.Failures(ctx, space3); len(failures) != 0 {
		t.Fatalf("success kept failure = %+v", failures)
	}
	if err := s.RecordFailure(ctx, space3, ports.VectorKey{DocKey: "p/gone", ContentHash: "h"}, at); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Prune(ctx, map[string]struct{}{"p/a": {}}); err != nil {
		t.Fatal(err)
	}
	if failures, _ = s.Failures(ctx, space3); len(failures) != 0 {
		t.Fatalf("prune kept failure = %+v", failures)
	}
}

func TestNearestOrderFilterLimit(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	rows := []ports.VectorRow{
		row("p/a", "h", "p", "note", 1, 0, 0),
		row("p/b", "h", "p", "decision", 1, 1, 0),
		row("q/c", "h", "q", "note", 1, 0, 0),
		row("p/d", "h", "p", "note", 0, 0, 1),
	}
	if err := s.Upsert(ctx, space3, rows); err != nil {
		t.Fatal(err)
	}
	hits, err := s.Nearest(ctx, space3, []float32{2, 0, 0}, 10, ports.VectorFilter{})
	if err != nil {
		t.Fatal(err)
	}
	order := keys(hits)
	if order != "p/a,q/c,p/b,p/d" {
		t.Fatalf("order = %s (%v)", order, hits)
	}
	if math.Abs(hits[0].Score-1) > 1e-6 || math.Abs(hits[2].Score-math.Sqrt2/2) > 0.01 {
		t.Fatalf("scores = %v", hits)
	}
	hits, _ = s.Nearest(ctx, space3, []float32{1, 0, 0}, 10, ports.VectorFilter{ProjectIDs: []string{"p"}, Kinds: []string{"note"}})
	if keys(hits) != "p/a,p/d" {
		t.Fatalf("filtered = %s", keys(hits))
	}
	hits, _ = s.Nearest(ctx, space3, []float32{1, 0, 0}, 1, ports.VectorFilter{})
	if keys(hits) != "p/a" {
		t.Fatalf("limited = %s", keys(hits))
	}
	if _, err := s.Nearest(ctx, space3, []float32{1, 0, 0}, 0, ports.VectorFilter{}); err == nil {
		t.Fatal("limit 0 accepted")
	}
	if _, err := s.Nearest(ctx, space3, []float32{1, 0}, 3, ports.VectorFilter{}); err == nil {
		t.Fatal("wrong dimension accepted")
	}
}

func keys(hits []ports.VectorHit) string {
	out := ""
	for i, hit := range hits {
		if i > 0 {
			out += ","
		}
		out += hit.DocKey
	}
	return out
}

func TestQuantiseErrorBoundAndRankingPreserved(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	const dim = 384
	query := randomUnit(r, dim)
	type scored struct {
		id    int
		exact float64
		quant float64
	}
	var all []scored
	for id := range 200 {
		v := randomUnit(r, dim)
		vec, scale := Quantise(v)
		back := Dequantise(vec, scale)
		for i := range v {
			if math.Abs(float64(v[i]-back[i])) > scale/2+1e-7 {
				t.Fatalf("dequantise error %v > scale/2 %v", math.Abs(float64(v[i]-back[i])), scale/2)
			}
		}
		quant, _ := cosineInt8(vec, query)
		all = append(all, scored{id: id, exact: dot(v, query), quant: quant})
	}
	for _, s := range all {
		if math.Abs(s.exact-s.quant) > 0.02 {
			t.Fatalf("cosine error %v", math.Abs(s.exact-s.quant))
		}
	}
	byExact := append([]scored(nil), all...)
	sort.Slice(byExact, func(i, j int) bool { return byExact[i].exact > byExact[j].exact })
	byQuant := append([]scored(nil), all...)
	sort.Slice(byQuant, func(i, j int) bool { return byQuant[i].quant > byQuant[j].quant })
	if byExact[0].id != byQuant[0].id {
		t.Fatalf("top hit changed: %d vs %d", byExact[0].id, byQuant[0].id)
	}
}

func randomUnit(r *rand.Rand, dim int) []float32 {
	v := make([]float32, dim)
	for i := range v {
		v[i] = float32(r.NormFloat64())
	}
	return unit(v)
}

func dot(a, b []float32) float64 {
	var sum float64
	for i := range a {
		sum += float64(a[i]) * float64(b[i])
	}
	return sum
}

// TestNearestLatency10k reports the p95 of Nearest at 10,000 × 384; it
// fails only far above the 100 ms gate so a slow CI machine does not flap.
func TestNearestLatency10k(t *testing.T) {
	if testing.Short() {
		t.Skip("short")
	}
	s, query := fill10k(t)
	ctx := context.Background()
	var took []time.Duration
	for range 20 {
		start := time.Now()
		if _, err := s.Nearest(ctx, space384, query, 50, ports.VectorFilter{}); err != nil {
			t.Fatal(err)
		}
		took = append(took, time.Since(start))
	}
	sort.Slice(took, func(i, j int) bool { return took[i] < took[j] })
	p95 := took[len(took)*95/100]
	t.Logf("Nearest 10000x384 p50=%v p95=%v", took[len(took)/2], p95)
	if p95 > time.Second {
		t.Fatalf("p95 = %v", p95)
	}
}

var space384 = domain.VectorSpace{Model: "bench", Dim: 384, Metric: domain.VectorMetricCosine, Normalised: true}

func fill10k(tb testing.TB) (*Store, []float32) {
	tb.Helper()
	s := New(filepath.Join(tb.TempDir(), "vectors.db"))
	tb.Cleanup(func() { _ = s.Close() })
	r := rand.New(rand.NewPCG(3, 4))
	rows := make([]ports.VectorRow, 0, 10000)
	for i := range 10000 {
		rows = append(rows, ports.VectorRow{VectorKey: ports.VectorKey{DocKey: "p/" + strconv.Itoa(i), ContentHash: "h"},
			ProjectID: "p", Kind: "note", Values: randomUnit(r, 384), Origin: ports.VectorOriginEmbedded})
	}
	if err := s.Upsert(context.Background(), space384, rows); err != nil {
		tb.Fatal(err)
	}
	return s, randomUnit(r, 384)
}

func BenchmarkNearest10kx384(b *testing.B) {
	s, query := fill10k(b)
	ctx := context.Background()
	b.ResetTimer()
	for range b.N {
		if _, err := s.Nearest(ctx, space384, query, 50, ports.VectorFilter{}); err != nil {
			b.Fatal(err)
		}
	}
}

// TestOrigins: the origin of the current vector per doc key; a stale content
// hash, another space or a missing file answer nothing and create nothing.
func TestOrigins(t *testing.T) {
	// Arrange
	s := newStore(t)
	ctx := context.Background()
	want := []ports.VectorKey{{DocKey: "p/a", ContentHash: "h1"}, {DocKey: "p/c", ContentHash: "h3"}, {DocKey: "p/b", ContentHash: "stale"}}
	if got, err := s.Origins(ctx, space3, want); err != nil || len(got) != 0 || s.Exists() {
		t.Fatalf("Origins on a missing file = %v, %v (exists %v)", got, err, s.Exists())
	}
	foreign := row("p/c", "h3", "p", "note", 0, 0, 1)
	foreign.Origin = ports.ForeignVectorOrigin("mem")
	if err := s.Upsert(ctx, space3, []ports.VectorRow{row("p/a", "h1", "p", "note", 1, 0, 0), row("p/b", "h2", "p", "note", 0, 1, 0), foreign}); err != nil {
		t.Fatal(err)
	}

	// Act
	got, err := s.Origins(ctx, space3, want)

	// Assert
	if err != nil || len(got) != 2 || got["p/a"] != ports.VectorOriginEmbedded || got["p/c"] != "foreign:mem" {
		t.Fatalf("Origins = %v, %v", got, err)
	}
	other := domain.VectorSpace{Model: "other", Dim: 3, Metric: domain.VectorMetricCosine, Normalised: true}
	if got, err := s.Origins(ctx, other, want); err != nil || len(got) != 0 {
		t.Fatalf("Origins in another space = %v, %v", got, err)
	}
	if _, err := s.Origins(ctx, domain.VectorSpace{}, want); err == nil {
		t.Fatal("Origins accepted the unknown space")
	}
}
