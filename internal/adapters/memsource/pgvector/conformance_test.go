package pgvector_test

import (
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/memtest"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/pgvector"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/pgvector/pgvectorfake"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

var conformanceSpace = domain.VectorSpace{Model: "test-embed", Dim: memtest.VectorDim, Metric: domain.VectorMetricCosine, Normalised: true}

// fixtureColumns is the mapped fixture table: memories(id text, body text,
// title, author, url text, tags text[], created_at, updated_at timestamptz,
// embedding vector(4)).
func fixtureColumns() []pgvector.Column {
	return []pgvector.Column{
		{Name: "id", Type: "text", TypeMod: -1}, {Name: "body", Type: "text", TypeMod: -1},
		{Name: "title", Type: "text", TypeMod: -1}, {Name: "author", Type: "varchar", TypeMod: -1},
		{Name: "url", Type: "text", TypeMod: -1}, {Name: "tags", Type: "_text", TypeMod: -1},
		{Name: "created_at", Type: "timestamptz", TypeMod: -1}, {Name: "updated_at", Type: "timestamptz", TypeMod: -1},
		{Name: "embedding", Type: "vector", TypeMod: memtest.VectorDim},
	}
}

func fixtureConnection(updated bool) domain.Connection {
	settings := map[string]string{
		"host": "db.example.test", "database": "app", "user": "reader", "sslmode": "require",
		"table": "memories", "idcolumn": "id", "textcolumn": "body", "titlecolumn": "title",
		"authorcolumn": "author", "urlcolumn": "url", "labelscolumn": "tags", "createdcolumn": "created_at",
		"vectorcolumn": "embedding", "model": "test-embed", "normalised": "true",
	}
	if updated {
		settings["updatedcolumn"] = "updated_at"
	} else {
		// Without the updated column the times are not mapped at all (a
		// created column alone would set UpdatedAt = CreatedAt).
		delete(settings, "createdcolumn")
	}
	return domain.Connection{ID: "mem", Provider: pgvector.Name, Projects: []string{"demo"}, Settings: settings}
}

func fixtureRecord(m memtest.Memory) pgvectorfake.Record {
	record := pgvectorfake.Record{"id": m.ID, "body": m.Text, "embedding": m.Vector}
	set := func(column, value string) {
		if value != "" {
			record[column] = value
		}
	}
	set("title", m.Title)
	set("author", m.Author)
	set("url", m.URL)
	if len(m.Labels) > 0 {
		record["tags"] = m.Labels
	}
	if !m.CreatedAt.IsZero() {
		record["created_at"] = m.CreatedAt
	}
	if !m.UpdatedAt.IsZero() {
		record["updated_at"] = m.UpdatedAt
	}
	return record
}

func seedFake(updated bool) memtest.SeedFunc {
	return func(t *testing.T, memories []memtest.Memory) memtest.Handle {
		t.Helper()
		backend := pgvectorfake.New("public", "memories", "id", fixtureColumns()...)
		apply := func(t *testing.T, changes []memtest.Memory) {
			for _, m := range changes {
				if m.Deleted {
					backend.Remove(m.ID)
				} else {
					backend.Put(fixtureRecord(m))
				}
			}
		}
		apply(t, memories)
		conn := fixtureConnection(updated)
		open := func(t *testing.T) ports.Source {
			t.Helper()
			src, err := pgvector.NewSourceWith(conn, backend, nil)
			if err != nil {
				t.Fatalf("NewSourceWith: %v", err)
			}
			return src
		}
		return memtest.Handle{
			Source: open(t), Connection: conn, Reopen: open, Apply: apply,
			ExternalID: func(m memtest.Memory) string { return "pgvector:public.memories:" + m.ID },
		}
	}
}

// TestConformanceUpdatedColumn: with updatedcolumn the source reads changed
// rows plus the overlap window and NULL-updated rows again (Overlap).
func TestConformanceUpdatedColumn(t *testing.T) {
	memtest.Run(t, seedFake(true), memtest.Capabilities{NoFingerprint: true,
		Updates: true, Overlap: true, Vectors: true, Space: conformanceSpace, HostileIDs: true,
	})
}

// TestConformanceRescan: without updatedcolumn every run reads the live
// table again.
func TestConformanceRescan(t *testing.T) {
	memtest.Run(t, seedFake(false), memtest.Capabilities{NoFingerprint: true,
		Updates: true, Rescans: true, Vectors: true, Space: conformanceSpace, HostileIDs: true,
		Unmapped: []memtest.Field{memtest.FieldTimes},
	})
}

// TestConformanceUnknownLayout: a text column of an unsupported type is
// refused with an error naming the supported layout.
func TestConformanceUnknownLayout(t *testing.T) {
	columns := fixtureColumns()
	columns[1].Type = "bytea"
	backend := pgvectorfake.New("public", "memories", "id", columns...)
	conn := fixtureConnection(true)
	src, err := pgvector.NewSourceWith(conn, backend, nil)
	if err != nil {
		t.Fatal(err)
	}
	memtest.UnknownLayout(t, src, conn, "", "pgvector mapped table", "bytea")
}
