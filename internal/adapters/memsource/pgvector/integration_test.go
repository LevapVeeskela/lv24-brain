package pgvector_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/memmap"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/memtest"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/pgvector"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/pgvector/pgvectorfake"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

type staticCredentials map[string]string

func (s staticCredentials) Get(_ context.Context, _ string, field string) (string, error) {
	value, ok := s[field]
	if !ok {
		return "", domain.ErrNotFound
	}
	return value, nil
}

// testDatabase returns the DSN of the test database, skipping when
// BRAIN_TEST_DATABASE_URL is unset or the vector extension is unavailable.
func testDatabase(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("BRAIN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("BRAIN_TEST_DATABASE_URL is not set")
	}
	admin := connect(t, dsn)
	if _, err := admin.Exec(context.Background(), "CREATE EXTENSION IF NOT EXISTS vector"); err != nil {
		t.Skip("the vector extension is not available on the test database")
	}
	return dsn
}

// TestConformancePostgres runs the kit against a real database (column mode
// without updatedcolumn: full rescans). Each sub-test gets its own schema.
func TestConformancePostgres(t *testing.T) {
	dsn := testDatabase(t)
	memtest.Run(t, memtest.SeedFunc(func(t *testing.T, memories []memtest.Memory) memtest.Handle {
		return seedPostgres(t, dsn, memories)
	}), memtest.Capabilities{NoFingerprint: true,
		Updates: true, Rescans: true, Vectors: true, Space: conformanceSpace, HostileIDs: true,
		Unmapped: []memtest.Field{memtest.FieldTimes},
	})
}

// TestConformancePostgresUpdated runs the kit in column mode with
// updatedcolumn (overlap window re-read on every run).
func TestConformancePostgresUpdated(t *testing.T) {
	dsn := testDatabase(t)
	memtest.Run(t, memtest.SeedFunc(func(t *testing.T, memories []memtest.Memory) memtest.Handle {
		h := seedPostgres(t, dsn, memories)
		conn := withSettings(h.Connection, map[string]string{"updatedcolumn": "updated_at", "createdcolumn": "created_at"})
		open := func(t *testing.T) ports.Source { return openPostgres(t, conn, dsn) }
		h.Connection, h.Source, h.Reopen = conn, open(t), open
		return h
	}), memtest.Capabilities{NoFingerprint: true, Updates: true, Overlap: true, Vectors: true, Space: conformanceSpace, HostileIDs: true})
}

// TestConformancePostgresPayload runs the kit in payload mode (the mem0
// table shape: id, vector, payload jsonb) against a real database.
func TestConformancePostgresPayload(t *testing.T) {
	dsn := testDatabase(t)
	memtest.Run(t, memtest.SeedFunc(func(t *testing.T, memories []memtest.Memory) memtest.Handle {
		return seedPostgresPayload(t, dsn, memories)
	}), memtest.Capabilities{NoFingerprint: true,
		Updates: true, Rescans: true, Vectors: true, Space: conformanceSpace, HostileIDs: true,
		Unmapped: []memtest.Field{memtest.FieldTitle, memtest.FieldAuthor, memtest.FieldLabels, memtest.FieldURL},
	})
}

// TestPostgresUpdatedModeReadsLateRows checks the overlap rules of the
// updatedcolumn mode on a real database: NULL-updated rows inserted later,
// a lower-id row updated in the boundary instant, a JSON non-string text.
func TestPostgresUpdatedModeReadsLateRows(t *testing.T) {
	dsn := testDatabase(t)
	h := seedPostgres(t, dsn, memtest.Fixture())
	conn := withSettings(h.Connection, map[string]string{"updatedcolumn": "updated_at", "createdcolumn": "created_at"})
	src := openPostgres(t, conn, dsn)
	first, checkpoints := memtest.Drain(t, src, conn, nil, 5)
	again, _ := memtest.Drain(t, src, conn, checkpoints, 5)
	if len(again) == 0 || len(again) >= len(first) {
		t.Fatalf("second run read %d of %d items, want only the overlap window", len(again), len(first))
	}
	boundary := latestUpdate()
	admin := connect(t, dsn)
	schema := h.Connection.Settings["schema"]
	if _, err := admin.Exec(context.Background(), "INSERT INTO "+schema+".memories (id, body) VALUES ('0-late-null', 'Inserted later without an updated time.')"); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(context.Background(), "INSERT INTO "+schema+".memories (id, body, updated_at) VALUES ('0-boundary', 'Updated in the boundary instant.', $1)", boundary); err != nil {
		t.Fatal(err)
	}

	items, _ := memtest.Drain(t, src, conn, checkpoints, 5)

	got := hashes(items)
	for _, id := range []string{"0-late-null", "0-boundary"} {
		if _, ok := got["pgvector:"+schema+".memories:"+id]; !ok {
			t.Errorf("row %q was not read", id)
		}
	}
}

func connect(t *testing.T, dsn string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// createSchema makes a fresh schema with one table and drops it after t.
func createSchema(t *testing.T, admin *pgx.Conn, table string) string {
	t.Helper()
	schema := fmt.Sprintf("wp4_pgvector_%d", time.Now().UnixNano())
	for _, statement := range []string{"CREATE SCHEMA " + schema, "CREATE TABLE " + schema + "." + table} {
		if _, err := admin.Exec(context.Background(), statement); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	t.Cleanup(func() { _, _ = admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE") })
	return schema
}

// endpointSettings maps the DSN to connection settings (no password).
func endpointSettings(t *testing.T, dsn string) (map[string]string, string) {
	t.Helper()
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	password, _ := parsed.User.Password()
	port := parsed.Port()
	if port == "" {
		port = "5432"
	}
	if _, err := strconv.Atoi(port); err != nil {
		t.Fatal(err)
	}
	sslmode := parsed.Query().Get("sslmode")
	if sslmode == "" {
		sslmode = "disable"
	}
	return map[string]string{
		"host": parsed.Hostname(), "port": port, "database": parsed.Path[1:], "user": parsed.User.Username(), "sslmode": sslmode,
	}, password
}

func openPostgres(t *testing.T, conn domain.Connection, dsn string) *pgvector.Source {
	t.Helper()
	_, password := endpointSettings(t, dsn)
	src, err := pgvector.NewSource(conn, staticCredentials{"password": password})
	if err != nil {
		t.Fatalf("NewSource: %v", err)
	}
	return src
}

func seedPostgres(t *testing.T, dsn string, memories []memtest.Memory) memtest.Handle {
	t.Helper()
	ctx := context.Background()
	admin := connect(t, dsn)
	schema := createSchema(t, admin, `memories (id text PRIMARY KEY, body text, title text, author varchar, url text, tags text[], created_at timestamptz, updated_at timestamptz, embedding vector(4))`)
	apply := func(t *testing.T, changes []memtest.Memory) {
		for _, m := range changes {
			if m.Deleted {
				if _, err := admin.Exec(ctx, "DELETE FROM "+schema+".memories WHERE id = $1", m.ID); err != nil {
					t.Fatal(err)
				}
				continue
			}
			record := fixtureRecord(m)
			_, err := admin.Exec(ctx, "INSERT INTO "+schema+`.memories (id, body, title, author, url, tags, created_at, updated_at, embedding)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9::vector)
				ON CONFLICT (id) DO UPDATE SET body = EXCLUDED.body, updated_at = EXCLUDED.updated_at, embedding = EXCLUDED.embedding`,
				m.ID, m.Text, nullable(m.Title), nullable(m.Author), nullable(m.URL), m.Labels, nullableTime(m.CreatedAt), nullableTime(m.UpdatedAt),
				pgvectorfake.VectorText(record["embedding"].([]float32)))
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	apply(t, memories)
	settings, _ := endpointSettings(t, dsn)
	settings["schema"] = schema
	conn := withSettings(fixtureConnection(false), settings)
	open := func(t *testing.T) ports.Source { return openPostgres(t, conn, dsn) }
	return memtest.Handle{
		Source: open(t), Connection: conn, Reopen: open, Apply: apply,
		ExternalID: func(m memtest.Memory) string { return "pgvector:" + schema + ".memories:" + m.ID },
	}
}

func seedPostgresPayload(t *testing.T, dsn string, memories []memtest.Memory) memtest.Handle {
	t.Helper()
	ctx := context.Background()
	admin := connect(t, dsn)
	schema := createSchema(t, admin, `mem (id text PRIMARY KEY, vector vector(4), payload jsonb)`)
	apply := func(t *testing.T, changes []memtest.Memory) {
		for _, m := range changes {
			if m.Deleted {
				if _, err := admin.Exec(ctx, "DELETE FROM "+schema+".mem WHERE id = $1", m.ID); err != nil {
					t.Fatal(err)
				}
				continue
			}
			payload := map[string]any{"data": m.Text}
			if !m.CreatedAt.IsZero() {
				payload["created_at"] = m.CreatedAt.UTC().Format(time.RFC3339Nano)
			}
			if !m.UpdatedAt.IsZero() {
				payload["updated_at"] = m.UpdatedAt.UTC().Format(time.RFC3339Nano)
			}
			data, _ := json.Marshal(payload)
			_, err := admin.Exec(ctx, "INSERT INTO "+schema+`.mem (id, vector, payload) VALUES ($1, $2::vector, $3::jsonb)
				ON CONFLICT (id) DO UPDATE SET vector = EXCLUDED.vector, payload = EXCLUDED.payload`,
				m.ID, pgvectorfake.VectorText(m.Vector), string(data))
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	apply(t, memories)
	// A row whose text is a JSON number must be skipped, not imported as "42".
	if _, err := admin.Exec(ctx, "INSERT INTO "+schema+`.mem (id, payload) VALUES ('typed-number', '{"data": 42}')`); err != nil {
		t.Fatal(err)
	}
	settings, _ := endpointSettings(t, dsn)
	settings["schema"], settings["table"], settings["idcolumn"], settings["vectorcolumn"] = schema, "mem", "id", "vector"
	settings["model"], settings["normalised"] = "test-embed", "true"
	conn := domain.Connection{ID: "mem", Provider: pgvector.Name, Projects: []string{"demo"}, Settings: settings}
	preset := pgvector.Preset{Provider: "mem0", PayloadColumn: "payload", Mapping: memmap.PayloadMapping{Text: "data", Created: "created_at", Updated: "updated_at"}}
	_, password := endpointSettings(t, dsn)
	open := func(t *testing.T) ports.Source {
		src, err := pgvector.NewPreset(conn, staticCredentials{"password": password}, preset)
		if err != nil {
			t.Fatalf("NewPreset: %v", err)
		}
		return src
	}
	return memtest.Handle{
		Source: open(t), Connection: conn, Reopen: open, Apply: apply,
		ExternalID: func(m memtest.Memory) string { return "mem0:" + schema + ".mem:" + m.ID },
	}
}

func nullable(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func nullableTime(at time.Time) any {
	if at.IsZero() {
		return nil
	}
	return at
}
