package jsonl_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/jsonl"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/memtest"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// TestConformance holds memory-jsonl, the reference source, to the shared
// memory-family fixture set.
func TestConformance(t *testing.T) {
	memtest.Run(t, memtest.SeedFunc(seedJSONL), memtest.Capabilities{
		Tombstones: true,
		Updates:    true,
		Vectors:    true,
		Space:      domain.VectorSpace{Model: "test-embed", Dim: memtest.VectorDim, Metric: domain.VectorMetricCosine, Normalised: true},
		HostileIDs: true,
	})
}

// TestConformanceUnknownLayout: a file of non-memory lines is refused with an
// error naming the supported layout and not the store path.
func TestConformanceUnknownLayout(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "notes.jsonl")
	if err := os.WriteFile(path, []byte(strings.Repeat("plain text, not a memory object\n", jsonl.ProbeLines+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	conn := jsonlConnection(path)
	src, err := jsonl.NewSource(conn, nil)
	if err != nil {
		t.Fatalf("NewSource: %v", err)
	}
	memtest.UnknownLayout(t, src, conn, dir, "memory-jsonl v1")
}

func jsonlConnection(path string) domain.Connection {
	return domain.Connection{
		ID: "mem", Provider: jsonl.Name, Projects: []string{"demo"},
		Settings: map[string]string{"paths": path, "model": "test-embed", "metric": "cosine", "normalised": "true"},
	}
}

// seedJSONL writes the memories as one memory-jsonl v1 file in its own store
// directory; Apply appends a later line per change (an update or a
// tombstone).
func seedJSONL(t *testing.T, memories []memtest.Memory) memtest.Handle {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "store")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "memories.jsonl")
	writeLines(t, path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, memories)
	conn := jsonlConnection(path)
	open := func(t *testing.T) ports.Source {
		t.Helper()
		src, err := jsonl.NewSource(conn, nil)
		if err != nil {
			t.Fatalf("NewSource: %v", err)
		}
		return src
	}
	return memtest.Handle{
		Source:     open(t),
		Connection: conn,
		Reopen:     open,
		Apply: func(t *testing.T, changes []memtest.Memory) {
			t.Helper()
			writeLines(t, path, os.O_APPEND|os.O_WRONLY, changes)
		},
		ExternalID: func(m memtest.Memory) string {
			return jsonl.Name + ":" + jsonl.CollectionName(path) + ":" + m.ID
		},
		StoreDir: dir,
	}
}

// jsonlLine is one memory-jsonl v1 line.
type jsonlLine struct {
	ID        string         `json:"id"`
	Text      string         `json:"text,omitempty"`
	Metadata  map[string]any `json:"metadata,omitempty"`
	Vector    []float32      `json:"vector,omitempty"`
	CreatedAt string         `json:"created_at,omitempty"`
	UpdatedAt string         `json:"updated_at,omitempty"`
	Deleted   bool           `json:"deleted,omitempty"`
}

func toLine(m memtest.Memory) jsonlLine {
	if m.Deleted {
		return jsonlLine{ID: m.ID, Deleted: true}
	}
	line := jsonlLine{ID: m.ID, Text: m.Text, Vector: m.Vector, CreatedAt: rfc3339(m.CreatedAt), UpdatedAt: rfc3339(m.UpdatedAt)}
	metadata := map[string]any{}
	if m.Title != "" {
		metadata["title"] = m.Title
	}
	if m.Author != "" {
		metadata["author"] = m.Author
	}
	if len(m.Labels) > 0 {
		metadata["labels"] = m.Labels
	}
	if m.URL != "" {
		metadata["url"] = m.URL
	}
	if len(metadata) > 0 {
		line.Metadata = metadata
	}
	return line
}

func rfc3339(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.UTC().Format(time.RFC3339Nano)
}

func writeLines(t *testing.T, path string, flag int, memories []memtest.Memory) {
	t.Helper()
	var out strings.Builder
	for _, m := range memories {
		data, err := json.Marshal(toLine(m))
		if err != nil {
			t.Fatal(err)
		}
		out.Write(data)
		out.WriteByte('\n')
	}
	file, err := os.OpenFile(path, flag, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(out.String()); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}
