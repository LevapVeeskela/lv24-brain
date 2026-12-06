package memtest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// MaxTitleRunes caps the expected item title (the memory-jsonl norm).
const MaxTitleRunes = 120

// maxDrainBatches bounds a drain so a source that never reports More=false
// fails instead of hanging.
const maxDrainBatches = 1000

// ExpectedTitle is the title rule of the memory family: the metadata title,
// else the first non-empty text line, else the whole text; control
// characters become spaces, whitespace runs collapse to one space and the
// result is capped at MaxTitleRunes runes on a rune boundary.
func ExpectedTitle(m Memory) string {
	if title := oneLine(m.Title); title != "" {
		return title
	}
	for _, line := range strings.Split(m.Text, "\n") {
		if title := oneLine(line); title != "" {
			return title
		}
	}
	return oneLine(m.Text)
}

func oneLine(value string) string {
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, value)
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	if utf8.RuneCountInString(cleaned) <= MaxTitleRunes {
		return cleaned
	}
	return strings.TrimSpace(string([]rune(cleaned)[:MaxTitleRunes]))
}

// Step runs one Read with the given checkpoints and returns the batch and
// the checkpoints the host would persist after it (the old ones with the
// batch's streams replaced). The input map is not modified. It fails the
// test on a read error, an invalid checkpoint or a batch over limit (when
// limit > 0).
func Step(t *testing.T, src ports.Source, conn domain.Connection, checkpoints map[string]domain.Checkpoint, limit int) (ports.ReadBatch, map[string]domain.Checkpoint) {
	t.Helper()
	batch, err := src.Read(context.Background(), ports.ReadRequest{Connection: conn, Checkpoints: cloneCheckpoints(checkpoints), Limit: limit})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if limit > 0 && len(batch.Items) > limit {
		t.Fatalf("batch has %d items, limit is %d", len(batch.Items), limit)
	}
	next := cloneCheckpoints(checkpoints)
	for _, checkpoint := range batch.Checkpoints {
		if err := checkpoint.Validate(); err != nil {
			t.Fatalf("invalid checkpoint for stream %q: %v", checkpoint.Stream, err)
		}
		next[checkpoint.Stream] = checkpoint.Clone()
	}
	return batch, next
}

// Drain calls Step until the source reports More=false and returns every
// item in order with the final checkpoints. It fails after 1000 batches.
func Drain(t *testing.T, src ports.Source, conn domain.Connection, checkpoints map[string]domain.Checkpoint, limit int) ([]domain.Item, map[string]domain.Checkpoint) {
	t.Helper()
	var items []domain.Item
	current := cloneCheckpoints(checkpoints)
	for range maxDrainBatches {
		batch, next := Step(t, src, conn, current, limit)
		items = append(items, batch.Items...)
		current = next
		if !batch.More {
			return items, current
		}
	}
	t.Fatalf("source still reports More after %d batches", maxDrainBatches)
	return nil, nil
}

func cloneCheckpoints(in map[string]domain.Checkpoint) map[string]domain.Checkpoint {
	out := make(map[string]domain.Checkpoint, len(in))
	for stream, checkpoint := range in {
		out[stream] = checkpoint.Clone()
	}
	return out
}

// UnknownLayout asserts that a source over a store layout it does not know
// is refused (spec S3 acceptance 3): Check or the first Read fails, the
// message contains every wantSubstrings entry (the supported version names)
// and does not contain storeDir (an absolute path of the test store; empty
// skips that check).
func UnknownLayout(t *testing.T, src ports.Source, conn domain.Connection, storeDir string, wantSubstrings ...string) {
	t.Helper()
	ctx := context.Background()
	err := src.Check(ctx)
	if err == nil {
		_, err = src.Read(ctx, ports.ReadRequest{Connection: conn, Checkpoints: map[string]domain.Checkpoint{}})
	}
	if err == nil {
		t.Fatal("unknown layout: Check and Read both succeeded; want a refusal")
	}
	message := err.Error()
	for _, want := range wantSubstrings {
		if !strings.Contains(message, want) {
			t.Errorf("unknown layout: error does not name %q: %v", want, err)
		}
	}
	if storeDir == "" {
		return
	}
	for _, dir := range []string{storeDir, filepath.ToSlash(storeDir), filepath.FromSlash(storeDir)} {
		if strings.Contains(message, dir) {
			t.Errorf("unknown layout: error leaks the store path")
			return
		}
	}
}

// fileState is the size and content hash of one file of a store directory.
type fileState struct {
	size int64
	hash string
}

// snapshot maps every regular file under dir (relative slash path) to its
// size and sha256; directories are recorded with an empty state.
func snapshot(t *testing.T, dir string) map[string]fileState {
	t.Helper()
	out := map[string]fileState{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if entry.IsDir() || !entry.Type().IsRegular() {
			out[rel] = fileState{hash: entry.Type().String()}
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		out[rel] = fileState{size: int64(len(data)), hash: hex.EncodeToString(sum[:])}
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot store: %v", err)
	}
	return out
}

func diffSnapshots(before, after map[string]fileState) []string {
	var changes []string
	for path, state := range before {
		now, ok := after[path]
		switch {
		case !ok:
			changes = append(changes, "deleted "+path)
		case now != state:
			changes = append(changes, "modified "+path)
		}
	}
	for path := range after {
		if _, ok := before[path]; !ok {
			changes = append(changes, "created "+path)
		}
	}
	return changes
}
