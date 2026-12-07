package mergedriver_test

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/mergedriver"
)

func sourcedNoteBlock(id, title, body string, created time.Time, source map[string]any) string {
	metadata, _ := json.Marshal(map[string]any{"id": id, "title": title, "created_at": created.Format(time.RFC3339), "source": source})
	return "<!-- brain:note " + string(metadata) + " -->\n## " + title + "\n\n" + body + "\n"
}

func TestMergeNotesKeepsExternalOriginsOfBothSides(t *testing.T) {
	// Arrange: theirs merged an origin into note-a; ours added another note.
	at := time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	plain := map[string]any{"externalId": "engram:a"}
	withOrigin := map[string]any{
		"externalId":  "engram:a",
		"externalIds": []map[string]any{{"system": "chroma", "id": "c-1", "firstSeen": "2026-11-14T08:00:00Z"}},
	}
	base := notesDoc(t, sourcedNoteBlock("note-a", "First", "body a", at, plain))
	ours := notesDoc(t, sourcedNoteBlock("note-a", "First", "body a", at, plain),
		noteBlock("note-b", "Second", "body b", at.Add(time.Hour)))
	theirs := notesDoc(t, sourcedNoteBlock("note-a", "First", "body a", at, withOrigin))

	// Act
	result, err := mergedriver.MergeNotes(base, ours, theirs, mergedriver.Options{Path: "projects/demo/notes/2026-11-15.md"})

	// Assert
	if err != nil {
		t.Fatalf("MergeNotes: %v", err)
	}
	text := string(result.Merged)
	if strings.Count(text, "## First") != 1 || !strings.Contains(text, "## Second") {
		t.Fatalf("entries not merged:\n%s", text)
	}
	if !strings.Contains(text, `"externalIds":[{"system":"chroma","id":"c-1","firstSeen":"2026-11-14T08:00:00Z"}]`) {
		t.Fatalf("theirs origin was dropped:\n%s", text)
	}
	if !strings.Contains(text, `"externalId":"engram:a"`) {
		t.Fatalf("primary origin was lost:\n%s", text)
	}
}

func TestMergeNotesWithoutOriginsKeepsOursMarker(t *testing.T) {
	at := time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	first := noteBlock("note-a", "First", "body a", at)
	base := notesDoc(t, first)
	ours := notesDoc(t, first, noteBlock("note-b", "Second", "body b", at.Add(time.Hour)))
	theirs := notesDoc(t, first, noteBlock("note-c", "Third", "body c", at.Add(2*time.Hour)))

	result, err := mergedriver.MergeNotes(base, ours, theirs, mergedriver.Options{Path: "projects/demo/notes/2026-11-15.md"})

	if err != nil {
		t.Fatalf("MergeNotes: %v", err)
	}
	if !strings.Contains(string(result.Merged), strings.TrimSpace(strings.SplitN(first, "\n", 2)[0])) {
		t.Fatalf("ours marker changed without origins:\n%s", result.Merged)
	}
}

func TestMergeNotesReportsOriginsOverTheCap(t *testing.T) {
	// Arrange: ours already lists 32 origins; theirs adds one more.
	at := time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	full := make([]map[string]any, 0, 32)
	for i := 0; i < 32; i++ {
		full = append(full, map[string]any{"system": "chroma", "id": fmt.Sprintf("c-%d", i)})
	}
	oursSource := map[string]any{"externalId": "engram:a", "externalIds": full}
	theirsSource := map[string]any{"externalId": "engram:a", "externalIds": []map[string]any{{"system": "qdrant", "id": "q-extra"}}}
	base := notesDoc(t, sourcedNoteBlock("note-a", "First", "body a", at, map[string]any{"externalId": "engram:a"}))
	ours := notesDoc(t, sourcedNoteBlock("note-a", "First", "body a", at, oursSource),
		noteBlock("note-b", "Second", "body b", at.Add(time.Hour)))
	theirs := notesDoc(t, sourcedNoteBlock("note-a", "First", "body a", at, theirsSource))

	// Act
	result, err := mergedriver.MergeNotes(base, ours, theirs, mergedriver.Options{Path: "projects/demo/notes/2026-11-15.md"})

	// Assert
	if err != nil {
		t.Fatalf("MergeNotes: %v", err)
	}
	if strings.Contains(string(result.Merged), "q-extra") {
		t.Fatalf("over-cap origin was written into the note:\n%s", result.Merged)
	}
	if len(result.Conflicts) != 1 {
		t.Fatalf("conflicts = %+v, want one", result.Conflicts)
	}
	conflict := result.Conflicts[0]
	if conflict.Kind != "notes" || conflict.Field != "source.externalIds" || conflict.Path != "projects/demo/notes/2026-11-15.md" ||
		!strings.Contains(conflict.Theirs, "note-a") || !strings.Contains(conflict.Theirs, "qdrant  q-extra") {
		t.Fatalf("conflict = %+v", conflict)
	}
	dir := t.TempDir()
	path, err := mergedriver.WriteConflict(dir, conflict, at)
	if err != nil {
		t.Fatal(err)
	}
	artifact, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(artifact), "qdrant  q-extra") || !strings.Contains(string(artifact), "note-a") {
		t.Fatalf("dropped origin not recoverable from %s: %v\n%s", path, err, artifact)
	}
}

func TestMergeNotesKeepsUnknownSourceKeys(t *testing.T) {
	at := time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	plain := map[string]any{"externalId": "engram:a", "futureField": map[string]any{"keep": "ours"}}
	withOrigin := map[string]any{
		"externalId":  "engram:a",
		"futureField": map[string]any{"keep": "theirs"},
		"externalIds": []map[string]any{{"system": "chroma", "id": "c-1"}},
	}
	base := notesDoc(t, sourcedNoteBlock("note-a", "First", "body a", at, map[string]any{"externalId": "engram:a"}))
	ours := notesDoc(t, sourcedNoteBlock("note-a", "First", "body a", at, plain),
		noteBlock("note-b", "Second", "body b", at.Add(time.Hour)))
	theirs := notesDoc(t, sourcedNoteBlock("note-a", "First", "body a", at, withOrigin))

	result, err := mergedriver.MergeNotes(base, ours, theirs, mergedriver.Options{Path: "projects/demo/notes/2026-11-15.md"})

	if err != nil || len(result.Conflicts) != 0 {
		t.Fatalf("MergeNotes = %+v, %v", result.Conflicts, err)
	}
	text := string(result.Merged)
	if !strings.Contains(text, `"futureField":{"keep":"ours"}`) {
		t.Fatalf("unknown source key of ours was lost:\n%s", text)
	}
	if !strings.Contains(text, `"externalIds":[{"system":"chroma","id":"c-1"}]`) {
		t.Fatalf("theirs origin was not added:\n%s", text)
	}
}
