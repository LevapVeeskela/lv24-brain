package jsonl

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// host replays the ingestion contract for one connection: it feeds back the
// checkpoints of every batch, as the real host does after storing items.
type host struct {
	t           *testing.T
	source      *Source
	conn        domain.Connection
	checkpoints map[string]domain.Checkpoint
}

func newHost(t *testing.T, settings map[string]string, projects ...string) *host {
	t.Helper()
	conn := domain.Connection{ID: "mem", Provider: Name, Settings: settings, Projects: projects}
	source, err := NewSource(conn, nil)
	if err != nil {
		t.Fatalf("NewSource: %v", err)
	}
	return &host{t: t, source: source, conn: conn, checkpoints: map[string]domain.Checkpoint{}}
}

// batch runs one Read and persists its checkpoints.
func (h *host) batch(limit int) ports.ReadBatch {
	h.t.Helper()
	batch, err := h.source.Read(context.Background(), ports.ReadRequest{Connection: h.conn, Checkpoints: h.checkpoints, Limit: limit})
	if err != nil {
		h.t.Fatalf("Read: %v", err)
	}
	for _, checkpoint := range batch.Checkpoints {
		if err := checkpoint.Validate(); err != nil {
			h.t.Fatalf("invalid checkpoint: %v", err)
		}
		h.checkpoints[checkpoint.Stream] = checkpoint
	}
	return batch
}

// run reads until the source reports no more data.
func (h *host) run(limit int) []domain.Item {
	h.t.Helper()
	var items []domain.Item
	for range 1000 {
		batch := h.batch(limit)
		items = append(items, batch.Items...)
		if !batch.More {
			return items
		}
	}
	h.t.Fatal("source never finished")
	return nil
}

func writeFile(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func appendFile(t *testing.T, path, text string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(text); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func memLine(id, text string) string {
	return fmt.Sprintf(`{"id":%q,"text":%q}`, id, text)
}

// eid is the external id of line id in the file at path.
func eid(path, id string) string {
	return Name + ":" + CollectionName(path) + ":" + id
}

func externalIDs(items []domain.Item) []string {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.Ref.ExternalID)
	}
	return ids
}

func TestDescriptorIsLocalOnlyPersonalAndValid(t *testing.T) {
	desc := Descriptor()
	if err := desc.Validate(); err != nil {
		t.Fatalf("descriptor invalid: %v", err)
	}
	if desc.Provider != Name || desc.DefaultPublish != domain.PublishLocalOnly || !desc.PersonalData ||
		!desc.Capabilities.Deletes || !desc.Capabilities.Incremental || desc.Capabilities.Actions {
		t.Fatalf("descriptor = %+v", desc)
	}
	for _, field := range desc.ConfigFields {
		if field.Secret {
			t.Fatalf("field %s is secret", field.Key)
		}
	}
}

func TestNewSourceValidatesSettings(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]map[string]string{
		"missing paths":   {},
		"absent path":     {"paths": filepath.Join(dir, "absent.jsonl")},
		"bad metric":      {"paths": dir, "metric": "manhattan"},
		"bad normalised":  {"paths": dir, "normalised": "yes"},
		"model with line": {"paths": dir, "model": "a\nb"},
		"unknown setting": {"paths": dir, "token": "x"},
		"relative path":   {"paths": filepath.Join("relative", "notes.jsonl")},
	}
	for name, settings := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := NewSource(domain.Connection{ID: "mem", Provider: Name, Settings: settings}, nil)
			if !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("err = %v, want validation error", err)
			}
		})
	}
}

func TestNewSourceRefusesSymlinkEntry(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "notes.jsonl")
	writeFile(t, target, memLine("1", "a memory that is long enough to keep"))
	link := filepath.Join(dir, "link.jsonl")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	_, err := NewSource(domain.Connection{ID: "mem", Provider: Name, Settings: map[string]string{"paths": link}}, nil)
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("err = %v, want validation error", err)
	}
}

func TestReadMapsLinesAndSkipsBadOnes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "Team Notes.jsonl")
	longID := strings.Repeat("x", 1100)
	lines := []string{
		`{"id":"a1","text":"Use the retry budget\nsecond line","metadata":{"title":"Retry budget","author":"Ann","tags":["ops","ops"],"labels":["infra",7],"url":"https://example.test/m/a1","secret_field":"do-not-copy"},"created_at":"2026-11-01T10:00:00Z","updated_at":1793700000000}`,
		`{"id":42,"text":"  \n  First line wins  \nrest","metadata":{"user":"bot","url":"ftp://example.test/x"}}`,
		``,
		`not json`,
		`["id","text"]`,
		`{"id":"no-text"}`,
		`{"text":"no id"}`,
		`{"id":"nul","text":"a\u0000b"}`,
		"{\"id\":\"bad\",\"text\":\"\xff\xfe\"}",
		fmt.Sprintf(`{"id":%q,"text":"overlong id"}`, longID),
		`{"id":"a1-gone","deleted":true}`,
		`{"id":true,"text":"bool id"}`,
	}
	writeFile(t, path, lines...)
	h := newHost(t, map[string]string{"paths": dir}, "demo")

	items := h.run(0)

	want := []string{eid(path, "a1"), eid(path, "42"), eid(path, "a1-gone")}
	if !strings.HasPrefix(want[0], "memory-jsonl:team-notes-") {
		t.Fatalf("collection of %q = %q", path, CollectionName(path))
	}
	if got := externalIDs(items); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("ids = %v, want %v", got, want)
	}
	first := items[0]
	if first.Kind != domain.ItemMemory || first.Title != "Retry budget" || first.Author != "Ann" ||
		first.URL != "https://example.test/m/a1" || strings.Join(first.Labels, ",") != "ops,infra" ||
		first.ProjectID != "demo" || first.Ref.ConnectionID != "mem" {
		t.Fatalf("first item = %+v", first)
	}
	if first.Body != "Use the retry budget\nsecond line" || strings.Contains(first.Body, "do-not-copy") {
		t.Fatalf("body = %q", first.Body)
	}
	if !first.CreatedAt.Equal(time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)) || first.UpdatedAt.UnixMilli() != 1793700000000 {
		t.Fatalf("times = %v %v", first.CreatedAt, first.UpdatedAt)
	}
	second := items[1]
	if second.Title != "First line wins" || second.Author != "bot" || second.URL != "" {
		t.Fatalf("second item = %+v", second)
	}
	if !items[2].Deleted || items[2].Body != "" {
		t.Fatalf("tombstone = %+v", items[2])
	}
	for _, item := range items {
		if err := item.WithHash().Validate(); err != nil {
			t.Fatalf("item %s invalid: %v", item.Ref.ExternalID, err)
		}
	}
	stats := h.source.Stats()
	want2 := Stats{Lines: 11, Items: 2, Tombstones: 1, InvalidJSON: 2, MissingFields: 3, BadEncoding: 2, BadID: 1}
	if stats != want2 {
		t.Fatalf("stats = %+v, want %+v", stats, want2)
	}
}

func TestReadSkipsOverlongLineWithoutLoadingIt(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "big.jsonl")
	huge := fmt.Sprintf(`{"id":"huge","text":%q}`, strings.Repeat("a", MaxLineBytes+10))
	writeFile(t, path, memLine("1", "before the huge line"), huge, memLine("2", "after the huge line"))
	h := newHost(t, map[string]string{"paths": path})

	items := h.run(0)

	if got := externalIDs(items); len(got) != 2 || got[1] != eid(path, "2") {
		t.Fatalf("ids = %v", got)
	}
	if h.source.Stats().TooLong != 1 {
		t.Fatalf("stats = %+v", h.source.Stats())
	}
}

// TestTitleCapKeepsRuneBoundariesAndBodyPassesThrough: the title is capped
// on a rune boundary; the body is not cut by the adapter (the host cuts and
// marks it, see internal/app).
func TestTitleCapKeepsRuneBoundariesAndBodyPassesThrough(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "runes.jsonl")
	title := strings.Repeat("ж", 200)
	body := strings.Repeat("é", domain.MaxItemBodyBytes/2+100)
	writeFile(t, path, memLine("t", title+"\nmore"), memLine("b", body))
	h := newHost(t, map[string]string{"paths": path})

	items := h.run(0)

	if len(items) != 2 {
		t.Fatalf("items = %d", len(items))
	}
	if got := items[0].Title; utf8.RuneCountInString(got) != MaxTitleRunes || !utf8.ValidString(got) {
		t.Fatalf("title has %d runes", utf8.RuneCountInString(got))
	}
	if got := items[1].Body; got != body {
		t.Fatalf("body has %d bytes, want %d passed through", len(got), len(body))
	}
}

func TestCheckpointResumesAcrossBatchesAndSkipsUnchangedFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "notes.jsonl")
	var lines []string
	for i := range 7 {
		lines = append(lines, memLine(fmt.Sprint(i), fmt.Sprintf("memory number %d", i)))
	}
	writeFile(t, path, lines...)
	h := newHost(t, map[string]string{"paths": dir})

	var sizes []int
	var mores []bool
	for range 3 {
		batch := h.batch(3)
		sizes = append(sizes, len(batch.Items))
		mores = append(mores, batch.More)
	}
	if fmt.Sprint(sizes) != "[3 3 1]" || fmt.Sprint(mores) != "[true true false]" {
		t.Fatalf("sizes = %v more = %v", sizes, mores)
	}

	again := h.batch(3)
	if len(again.Items) != 0 || len(again.Checkpoints) != 0 || again.More {
		t.Fatalf("unchanged file re-read: %+v", again)
	}
}

func TestAppendedTruncatedAndReplacedFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "notes.jsonl")
	writeFile(t, path, memLine("1", "first memory"), memLine("2", "second memory"))
	h := newHost(t, map[string]string{"paths": path})
	if got := h.run(0); len(got) != 2 {
		t.Fatalf("first run = %d items", len(got))
	}

	appendFile(t, path, memLine("3", "third memory")+"\n")
	if got := externalIDs(h.run(0)); len(got) != 1 || got[0] != eid(path, "3") {
		t.Fatalf("appended run = %v", got)
	}

	writeFile(t, path, memLine("1", "first memory"))
	if got := externalIDs(h.run(0)); len(got) != 1 || got[0] != eid(path, "1") {
		t.Fatalf("truncated run = %v", got)
	}

	// Same length, different bytes: replaced, so it is read from the start.
	// The modification time is moved explicitly: a same-size replacement
	// within the file system's time resolution is a documented limit.
	writeFile(t, path, memLine("9", "first memorx"))
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	if got := externalIDs(h.run(0)); len(got) != 1 || got[0] != eid(path, "9") {
		t.Fatalf("replaced run = %v", got)
	}
}

func TestPartialLastLineWaitsUntilComplete(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "notes.jsonl")
	if err := os.WriteFile(path, []byte(memLine("1", "complete memory")+"\n"+`{"id":"2","te`), 0o600); err != nil {
		t.Fatal(err)
	}
	h := newHost(t, map[string]string{"paths": path})
	if got := externalIDs(h.run(0)); len(got) != 1 {
		t.Fatalf("first run = %v", got)
	}
	appendFile(t, path, `xt":"now complete"}`)
	if got := externalIDs(h.run(0)); len(got) != 1 || got[0] != eid(path, "2") {
		t.Fatalf("second run = %v", got)
	}
	if got := h.run(0); len(got) != 0 {
		t.Fatalf("third run = %v", externalIDs(got))
	}
}

func TestSameBaseNameInTwoDirectoriesGetsDistinctStableCollections(t *testing.T) {
	root := t.TempDir()
	left, right := filepath.Join(root, "left"), filepath.Join(root, "right")
	for _, dir := range []string{left, right} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, "notes.jsonl"), memLine("1", "same id in two files"))
	}
	settings := map[string]string{"paths": left + "," + right}
	first := externalIDs(newHost(t, settings).run(0))
	second := externalIDs(newHost(t, settings).run(0))

	if len(first) != 2 || first[0] == first[1] || strings.Join(first, ",") != strings.Join(second, ",") {
		t.Fatalf("ids = %v then %v", first, second)
	}
	for _, id := range first {
		if !strings.HasPrefix(id, "memory-jsonl:notes-") || !strings.HasSuffix(id, ":1") {
			t.Fatalf("id = %q", id)
		}
	}
}

func TestDirectoryScanIsNotRecursiveAndSkipsSymlinks(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a.jsonl"), memLine("1", "memory a"))
	writeFile(t, filepath.Join(dir, "b.NDJSON"), memLine("1", "memory b"))
	writeFile(t, filepath.Join(dir, "c.txt"), memLine("1", "memory c"))
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "sub", "d.jsonl"), memLine("1", "memory d"))
	symlinked := os.Symlink(filepath.Join(dir, "a.jsonl"), filepath.Join(dir, "e.jsonl")) == nil
	h := newHost(t, map[string]string{"paths": dir})

	got := externalIDs(h.run(0))

	if strings.Join(got, ",") != eid(filepath.Join(dir, "a.jsonl"), "1")+","+eid(filepath.Join(dir, "b.NDJSON"), "1") {
		t.Fatalf("ids = %v", got)
	}
	if symlinked && h.source.Stats().FilesSkipped != 1 {
		t.Fatalf("stats = %+v", h.source.Stats())
	}
}

func TestNonJSONLFileIsRefused(t *testing.T) {
	for name, lines := range map[string][]string{
		"prose":      {"# Notes", "one", "two", "three", "four", "five", memLine("1", "too late")},
		"short":      {"just text", "more text"},
		"no id/text": {`{"a":1}`, `{"b":2}`, `{"c":3}`, `{"d":4}`, `{"e":5}`},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, "x.jsonl"), lines...)
			h := newHost(t, map[string]string{"paths": dir})
			_, err := h.source.Read(context.Background(), ports.ReadRequest{Connection: h.conn})
			if !errors.Is(err, ErrUnknownLayout) || !strings.Contains(err.Error(), "memory-jsonl v1") ||
				!strings.Contains(err.Error(), `"x.jsonl"`) || strings.Contains(err.Error(), dir) {
				t.Fatalf("err = %v", err)
			}
		})
	}
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "ok.jsonl"), "garbage", memLine("1", "recognised second line"))
	if got := newHost(t, map[string]string{"paths": dir}).run(0); len(got) != 1 {
		t.Fatalf("one bad first line refused the file: %v", externalIDs(got))
	}
}

func TestLineBudgetReturnsControlWithAdvancedCheckpoint(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sparse.jsonl")
	lines := []string{memLine("1", "first")}
	for range MaxLinesPerRead + 10 {
		lines = append(lines, "")
	}
	lines = append(lines, memLine("2", "second"))
	writeFile(t, path, lines...)
	h := newHost(t, map[string]string{"paths": path})

	first := h.batch(MaxReadLimit)
	if len(first.Items) != 1 || !first.More || len(first.Checkpoints) != 1 {
		t.Fatalf("first batch = %d items more=%v", len(first.Items), first.More)
	}
	second := h.batch(MaxReadLimit)
	if got := externalIDs(second.Items); len(got) != 1 || got[0] != eid(path, "2") || second.More {
		t.Fatalf("second batch = %v more=%v", got, second.More)
	}
}

func TestCheckAndConnectionMismatch(t *testing.T) {
	dir := t.TempDir()
	h := newHost(t, map[string]string{"paths": dir})
	if err := h.source.Check(context.Background()); err != nil {
		t.Fatalf("Check: %v", err)
	}
	other := h.conn
	other.ID = "other"
	if _, err := h.source.Read(context.Background(), ports.ReadRequest{Connection: other}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("mismatched connection: %v", err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := h.source.Check(context.Background()); err == nil {
		t.Fatal("Check passed for a removed directory")
	}
}

func TestVectorSpaceAndVectors(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vec.jsonl")
	writeFile(t, path,
		`{"id":"1","text":"one","vector":[0.1,0.2,0.3]}`,
		`{"id":"2","text":"two"}`,
		`{"id":"3","text":"three","vector":[1e39,0,0]}`,
		`{"id":"4","text":"four","vector":[1,"x",3]}`,
		`{"id":"5","text":"five","vector":[0.5,0.5,0.5]}`,
		`{"id":"5","deleted":true}`,
	)
	plain := newHost(t, map[string]string{"paths": path})
	ctx := context.Background()
	if space, err := plain.source.VectorSpace(ctx); err != nil || !space.IsZero() {
		t.Fatal("no model must report the zero space")
	}
	if got, err := plain.source.Vectors(ctx, []string{eid(path, "1")}); err != nil || len(got) != 0 {
		t.Fatalf("zero space returned vectors: %v %v", got, err)
	}

	h := newHost(t, map[string]string{"paths": path, "model": "test-embed", "metric": "dot", "normalised": "true"})
	space, err := h.source.VectorSpace(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := domain.VectorSpace{Model: "test-embed", Dim: 3, Metric: domain.VectorMetricDot, Normalised: true}
	if space != want {
		t.Fatalf("space = %+v, want %+v", space, want)
	}
	ids := []string{eid(path, "1"), eid(path, "2"), eid(path, "3"), eid(path, "5"), eid(path, "missing")}
	vectors, err := h.source.Vectors(ctx, ids)
	if err != nil {
		t.Fatalf("Vectors: %v", err)
	}
	if len(vectors) != 1 || vectors[0].ExternalID != eid(path, "1") || vectors[0].Validate(space) != nil {
		t.Fatalf("vectors = %+v", vectors)
	}
	for _, item := range h.run(0) {
		if strings.Contains(item.Body, "0.1") {
			t.Fatalf("vector leaked into item %+v", item)
		}
	}

	tooMany := make([]string, ports.MaxVectorBatch+1)
	if _, err := h.source.Vectors(ctx, tooMany); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("batch limit: %v", err)
	}

	appendFile(t, path, `{"id":"6","text":"six","vector":[1,2]}`+"\n")
	if space, err := h.source.VectorSpace(ctx); err != nil || !space.IsZero() {
		t.Fatalf("mixed dimensions must report the zero space: %+v %v", space, err)
	}
	if got, _ := h.source.Vectors(ctx, ids); len(got) != 0 {
		t.Fatalf("mixed dimensions returned vectors: %+v", got)
	}
}
