package jsonl

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

func TestCollectionNameDependsOnlyOnTheFilePath(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "Team Notes.jsonl")
	name := CollectionName(path)
	if !strings.HasPrefix(name, "team-notes-") || len(name) != len("team-notes-")+8 || name != CollectionName(path) {
		t.Fatalf("collection = %q", name)
	}
	if CollectionName(filepath.Join(t.TempDir(), "Team Notes.jsonl")) == name {
		t.Fatal("two paths share a collection")
	}
}

// TestSiblingFileDoesNotRekeyExistingItems: adding a file next to an imported
// one keeps the external ids of the first file, so updates, tombstones and
// stored vectors still address the items of run 1.
func TestSiblingFileDoesNotRekeyExistingItems(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	first := filepath.Join(dir, "notes.jsonl")
	writeFile(t, first,
		memLine("1", "first memory"),
		memLine("2", "second memory"),
		`{"id":"3","text":"third memory","vector":[0.1,0.2,0.3]}`,
	)
	h := newHost(t, map[string]string{"paths": dir, "model": "test-embed"})
	runOne := externalIDs(h.run(0))
	if want := []string{eid(first, "1"), eid(first, "2"), eid(first, "3")}; !slices.Equal(runOne, want) {
		t.Fatalf("run 1 = %v, want %v", runOne, want)
	}

	sibling := filepath.Join(dir, "notes.ndjson")
	writeFile(t, sibling, memLine("1", "same id in the sibling"))
	appendFile(t, first, memLine("1", "first memory, updated")+"\n"+`{"id":"2","deleted":true}`+"\n")
	items := h.run(0)

	byID := map[string]domain.Item{}
	for _, item := range items {
		byID[item.Ref.ExternalID] = item
	}
	if got := byID[runOne[0]]; got.Body != "first memory, updated" {
		t.Fatalf("update re-keyed: items = %v", externalIDs(items))
	}
	if got := byID[runOne[1]]; !got.Deleted {
		t.Fatalf("tombstone re-keyed: items = %v", externalIDs(items))
	}
	if _, ok := byID[eid(sibling, "1")]; !ok || eid(sibling, "1") == runOne[0] {
		t.Fatalf("sibling item missing or colliding: %v", externalIDs(items))
	}
	vectors, err := h.source.Vectors(ctx, []string{runOne[2]})
	if err != nil || len(vectors) != 1 || vectors[0].ExternalID != runOne[2] {
		t.Fatalf("vector of run 1 not found: %+v %v", vectors, err)
	}
}

func TestOpenSameDetectsSwappedFile(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.jsonl"), filepath.Join(dir, "b.jsonl")
	writeFile(t, a, memLine("1", "a"))
	writeFile(t, b, memLine("1", "b"))
	infoA, err := os.Lstat(a)
	if err != nil {
		t.Fatal(err)
	}
	file, same, err := openSame(b, infoA)
	if err != nil || same || file != nil {
		t.Fatalf("swapped file accepted: same=%v err=%v", same, err)
	}
	file, same, err = openSame(a, infoA)
	if err != nil || !same || file == nil {
		t.Fatalf("same file refused: same=%v err=%v", same, err)
	}
	_ = file.Close()
}

func TestBOMOneLineFileWithoutLineBreakIsRead(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bom.jsonl")
	if err := os.WriteFile(path, append(append([]byte(nil), utf8BOM...), memLine("1", "only memory")...), 0o600); err != nil {
		t.Fatal(err)
	}
	h := newHost(t, map[string]string{"paths": path})
	if got := externalIDs(h.run(0)); !slices.Equal(got, []string{eid(path, "1")}) {
		t.Fatalf("ids = %v", got)
	}
}

// readAll reads batches until the source finishes or fails.
func readAll(h *host) error {
	for range 100 {
		batch, err := h.source.Read(context.Background(), ports.ReadRequest{Connection: h.conn, Checkpoints: h.checkpoints})
		if err != nil {
			return err
		}
		for _, checkpoint := range batch.Checkpoints {
			h.checkpoints[checkpoint.Stream] = checkpoint
		}
		if !batch.More {
			return nil
		}
	}
	return errors.New("source never finished")
}

// TestLayoutProbeResumesAcrossBatches: a batch that stops inside the probe
// stores it in the checkpoint, so the next batch still refuses the file.
func TestLayoutProbeResumesAcrossBatches(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.jsonl")
	writeFile(t, bad, "one", "two", "three", "four", "five", memLine("1", "too late"))
	h := newHost(t, map[string]string{"paths": bad})
	h.source.maxLines = 2
	if err := readAll(h); !errors.Is(err, ErrUnknownLayout) {
		t.Fatalf("resumed probe lost: err = %v", err)
	}

	good := filepath.Join(t.TempDir(), "good.jsonl")
	writeFile(t, good, "one", "two", memLine("1", "recognised third line"), "four")
	g := newHost(t, map[string]string{"paths": good})
	g.source.maxLines = 2
	if err := readAll(g); err != nil {
		t.Fatalf("recognised line after a batch boundary refused: %v", err)
	}
}

func TestVectorSpaceCachesUnchangedFiles(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "vec.jsonl")
	writeFile(t, path, `{"id":"1","text":"one","vector":[1,2]}`)
	h := newHost(t, map[string]string{"paths": path, "model": "test-embed"})
	for range 3 {
		if space, err := h.source.VectorSpace(ctx); err != nil || space.Dim != 2 {
			t.Fatalf("space = %+v %v", space, err)
		}
	}
	if h.source.vectorScans != 1 {
		t.Fatalf("unchanged file scanned %d times", h.source.vectorScans)
	}
	if _, err := h.source.Vectors(ctx, []string{eid(path, "1")}); err != nil {
		t.Fatal(err)
	}
	if h.source.vectorScans != 2 {
		t.Fatalf("Vectors scanned the file %d times, want once", h.source.vectorScans-1)
	}
	appendFile(t, path, `{"id":"2","text":"two","vector":[3,4]}`+"\n")
	if _, err := h.source.VectorSpace(ctx); err != nil || h.source.vectorScans != 3 {
		t.Fatalf("changed file not rescanned: scans=%d err=%v", h.source.vectorScans, err)
	}
}

func TestVectorScanHonoursCancellation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vec.jsonl")
	writeFile(t, path, `{"id":"1","text":"one","vector":[1,2]}`)
	h := newHost(t, map[string]string{"paths": path, "model": "test-embed"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := h.source.VectorSpace(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("VectorSpace err = %v", err)
	}
	if _, err := h.source.Vectors(ctx, []string{eid(path, "1")}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Vectors err = %v", err)
	}
	if h.source.vectorScans != 0 {
		t.Fatalf("cancelled scan was cached")
	}
}

// TestVectorsOmitIDsReadRefuses: a line Read refuses never yields a vector.
func TestVectorsOmitIDsReadRefuses(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "vec.jsonl")
	writeFile(t, path,
		`{"id":"ok","text":"fine","vector":[1,2]}`,
		"{\"id\":\"badutf\",\"text\":\"\xff\xfe\",\"vector\":[1,2]}",
		`{"id":"nul","text":"a\u0000b","vector":[1,2]}`,
		`{"id":"notext","vector":[1,2]}`,
		`{"id":"`+strings.Repeat("x", 1100)+`","text":"long id","vector":[1,2]}`,
	)
	h := newHost(t, map[string]string{"paths": path, "model": "test-embed"})
	read := externalIDs(h.run(0))
	asked := []string{eid(path, "ok"), eid(path, "badutf"), eid(path, "nul"), eid(path, "notext"), eid(path, strings.Repeat("x", 1100))}
	vectors, err := h.source.Vectors(ctx, asked)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, vector := range vectors {
		got = append(got, vector.ExternalID)
	}
	if !slices.Equal(got, []string{eid(path, "ok")}) || !slices.Equal(read, got) {
		t.Fatalf("Read = %v, Vectors = %v", read, got)
	}
}
