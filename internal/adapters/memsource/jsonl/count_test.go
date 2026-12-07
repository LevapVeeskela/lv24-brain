package jsonl

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

func TestCountMemoriesLastLineOfAnIDWinsAndRejectedLinesAreSkips(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	lines := []string{
		`{"id":"a","text":"first version of a"}`,
		`{"id":"b","text":"memory b"}`,
		`{"id":"a","text":"second version of a"}`,
		`{"id":"c","text":"memory c"}`,
		`{"id":"c","deleted":true}`,
		`{"id":"gone","deleted":true}`,
		`not json`,
		`{"id":"no-text"}`,
		``,
	}
	path := filepath.Join(dir, "m.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := newHost(t, map[string]string{"paths": dir})

	// Act
	count, err := h.source.CountMemories(context.Background())
	items := h.run(100)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if count.Live != 4 || count.Deleted != 2 || count.Skipped != 2 || !count.SkipsCounted {
		t.Fatalf("count = %+v; want 2 live ids + 2 rejected lines, 2 tombstones", count)
	}
	live := map[string]bool{}
	for _, item := range items {
		live[item.Ref.ExternalID] = !item.Deleted
	}
	livingIDs := 0
	for _, isLive := range live {
		if isLive {
			livingIDs++
		}
	}
	if livingIDs != count.Live-count.Skipped {
		t.Fatalf("Read left %d live ids, count says %d", livingIDs, count.Live-count.Skipped)
	}
}

func TestFingerprintIgnoresTheDirectoryAndSeesAppends(t *testing.T) {
	// Arrange
	first, second := t.TempDir(), t.TempDir()
	content := []byte(`{"id":"a","text":"memory a"}` + "\n")
	for _, dir := range []string{first, second} {
		if err := os.WriteFile(filepath.Join(dir, "m.jsonl"), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	a, b := newHost(t, map[string]string{"paths": first}), newHost(t, map[string]string{"paths": second})

	// Act
	sumA, errA := a.source.Fingerprint(ctx)
	sumB, errB := b.source.Fingerprint(ctx)
	appendLine(t, filepath.Join(second, "m.jsonl"), `{"id":"b","text":"memory b"}`)
	sumAppended, errC := b.source.Fingerprint(ctx)

	// Assert
	if errA != nil || errB != nil || errC != nil {
		t.Fatal(errA, errB, errC)
	}
	if sumA != sumB {
		t.Fatal("the same files in another directory fingerprint differently")
	}
	if sumAppended == sumB {
		t.Fatal("an appended line did not change the fingerprint")
	}
}

func appendLine(t *testing.T, path, line string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	if _, err := file.WriteString(line + "\n"); err != nil {
		t.Fatal(err)
	}
}

func TestCountMemoriesFailsOnAFileReadSkipsWhole(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "m.jsonl"), []byte(`{"id":"a","text":"memory a"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A directory with a memory extension is skipped whole by Read, like a
	// symlink or a file over MaxFileBytes.
	if err := os.Mkdir(filepath.Join(dir, "unread.jsonl"), 0o700); err != nil {
		t.Fatal(err)
	}
	h := newHost(t, map[string]string{"paths": dir})

	// Act
	_, err := h.source.CountMemories(context.Background())

	// Assert
	var unread *ports.UnreadPartError
	if !errors.As(err, &unread) || unread.Part != "unread.jsonl" || errors.Is(err, domain.ErrUnsupported) {
		t.Fatalf("err = %v, want an UnreadPartError naming unread.jsonl", err)
	}
	if stats := h.source.Stats(); stats != (Stats{}) {
		t.Fatalf("counting changed Read's statistics: %+v", stats)
	}
}
