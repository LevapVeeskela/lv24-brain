package mem0_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/mem0"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/memtest"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/pgvector"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/pgvector/pgvectorfake"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/qdrant"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/qdrant/qdrantfake"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// testAPIKey is a synthetic key; the fake asserts it on every request.
const testAPIKey = "test-mem0-key-0123456789"

type staticCredentials map[string]string

func (s staticCredentials) Get(_ context.Context, _ string, field string) (string, error) {
	value, ok := s[field]
	if !ok {
		return "", domain.ErrNotFound
	}
	return value, nil
}

var conformanceSpace = domain.VectorSpace{Model: "test-embed", Dim: memtest.VectorDim, Metric: domain.VectorMetricCosine, Normalised: true}

// mem0 keeps no title, author or URL, and its labels come from the scope
// keys, not from the fixture labels.
var unmapped = []memtest.Field{memtest.FieldTitle, memtest.FieldAuthor, memtest.FieldLabels, memtest.FieldURL}

func pointUUID(id string) string {
	sum := sha256.Sum256([]byte(id))
	h := hex.EncodeToString(sum[:16])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func isoTime(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.UTC().Format(time.RFC3339Nano)
}

// payload is the payload mem0 writes for a memory (fixture id under idKey
// when set). No scope keys: the kit expects no labels for unmapped fields;
// TestRealShapedRows covers them.
func payload(m memtest.Memory, idKey string) map[string]any {
	out := map[string]any{"data": m.Text, "hash": "h"}
	if idKey != "" {
		out[idKey] = m.ID
	}
	if at := isoTime(m.CreatedAt); at != "" {
		out["created_at"] = at
	}
	if at := isoTime(m.UpdatedAt); at != "" {
		out["updated_at"] = at
	}
	return out
}

func qdrantConnection(baseURL string) domain.Connection {
	return domain.Connection{
		ID: "mem", Provider: mem0.Name, Projects: []string{"demo"}, BaseURL: baseURL,
		Settings: map[string]string{"store": "qdrant", "idkey": "memory_id", "model": "test-embed", "normalised": "true"},
	}
}

func seedQdrant(t *testing.T, memories []memtest.Memory) memtest.Handle {
	t.Helper()
	server := qdrantfake.New(t)
	server.APIKey = testAPIKey
	server.SetCollection("mem0", map[string]any{"size": memtest.VectorDim, "distance": "Cosine"})
	apply := func(t *testing.T, changes []memtest.Memory) {
		for _, m := range changes {
			if m.Deleted {
				server.Delete("mem0", pointUUID(m.ID))
				continue
			}
			server.Upsert("mem0", qdrantfake.Point{ID: pointUUID(m.ID), Payload: payload(m, "memory_id"), Vector: m.Vector})
		}
	}
	apply(t, memories)
	conn := qdrantConnection(server.URL)
	open := func(t *testing.T) ports.Source {
		src, err := mem0.NewSource(conn, staticCredentials{"apikey": testAPIKey}, server.Client())
		if err != nil {
			t.Fatalf("NewSource: %v", err)
		}
		return src
	}
	return memtest.Handle{
		Source: open(t), Connection: conn, Reopen: open, Apply: apply,
		ExternalID: func(m memtest.Memory) string { return "mem0:mem0:" + m.ID },
	}
}

// TestConformanceQdrant: the preset over the qdrant source.
func TestConformanceQdrant(t *testing.T) {
	memtest.Run(t, memtest.SeedFunc(seedQdrant), memtest.Capabilities{NoFingerprint: true,
		Updates: true, Rescans: true, Vectors: true, Space: conformanceSpace, HostileIDs: true, Unmapped: unmapped,
	})
}

// pgColumns is mem0's table (id, vector, payload); the id column is text in
// the fixture so the kit ids fit (mem0 itself uses uuid).
func pgColumns(idType string) []pgvector.Column {
	return []pgvector.Column{
		{Name: "id", Type: idType, TypeMod: -1},
		{Name: "vector", Type: "vector", TypeMod: memtest.VectorDim},
		{Name: "payload", Type: "jsonb", TypeMod: -1},
	}
}

func pgConnection() domain.Connection {
	return domain.Connection{
		ID: "mem", Provider: mem0.Name, Projects: []string{"demo"},
		Settings: map[string]string{
			"store": "pgvector", "host": "db.example.test", "database": "app", "user": "reader", "sslmode": "require",
			"model": "test-embed", "normalised": "true",
		},
	}
}

func seedPgvector(t *testing.T, memories []memtest.Memory) memtest.Handle {
	t.Helper()
	backend := pgvectorfake.New("public", "mem0", "id", pgColumns("text")...)
	apply := func(t *testing.T, changes []memtest.Memory) {
		for _, m := range changes {
			if m.Deleted {
				backend.Remove(m.ID)
				continue
			}
			backend.Put(pgvectorfake.Record{"id": m.ID, "vector": m.Vector, "payload": payload(m, "")})
		}
	}
	apply(t, memories)
	conn := pgConnection()
	open := func(t *testing.T) ports.Source {
		src, err := mem0.NewWithPgvectorBackend(conn, backend)
		if err != nil {
			t.Fatalf("NewWithPgvectorBackend: %v", err)
		}
		return src
	}
	return memtest.Handle{
		Source: open(t), Connection: conn, Reopen: open, Apply: apply,
		ExternalID: func(m memtest.Memory) string { return "mem0:public.mem0:" + m.ID },
	}
}

// TestConformancePgvector: the preset over the pgvector source (payload
// mode, full rescans).
func TestConformancePgvector(t *testing.T) {
	memtest.Run(t, memtest.SeedFunc(seedPgvector), memtest.Capabilities{NoFingerprint: true,
		Updates: true, Rescans: true, Vectors: true, Space: conformanceSpace, HostileIDs: true, Unmapped: unmapped,
	})
}

// TestRealShapedRows reads rows shaped like mem0's own: uuid ids, scope keys
// as labels, ISO times with an offset.
func TestRealShapedRows(t *testing.T) {
	backend := pgvectorfake.New("public", "mem0", "id", pgColumns("uuid")...)
	id := "6f9619ff-8b86-4011-b42d-00cf4fc964ff"
	backend.Put(pgvectorfake.Record{"id": id, "vector": []float32{1, 0, 0, 0}, "payload": map[string]any{
		"data": "Likes green tea.", "hash": "abc", "user_id": "alice", "agent_id": "helper", "run_id": "r1",
		"created_at": "2026-11-02T10:30:00.123456-08:00", "updated_at": "2026-11-03T08:00:00-08:00", "text_lemmatized": "like green tea",
	}})
	conn := pgConnection()
	src, err := mem0.NewWithPgvectorBackend(conn, backend)
	if err != nil {
		t.Fatal(err)
	}

	items, _ := memtest.Drain(t, src, conn, nil, 10)

	if len(items) != 1 {
		t.Fatalf("items = %+v", items)
	}
	item := items[0]
	if item.Ref.ExternalID != "mem0:public.mem0:"+id {
		t.Fatalf("ref = %+v", item.Ref)
	}
	if want := []string{"agent:helper", "run:r1", "user:alice"}; !slices.Equal(sortedCopy(item.Labels), want) {
		t.Fatalf("labels = %v", item.Labels)
	}
	if !item.CreatedAt.Equal(time.Date(2026, 11, 2, 18, 30, 0, 123456000, time.UTC)) {
		t.Fatalf("created = %v", item.CreatedAt)
	}
	if stats := src.Stats(); stats.Store != "pgvector" || stats.Pgvector == nil || stats.Pgvector.Items != 1 {
		t.Fatalf("stats = %+v", stats)
	}
}

func sortedCopy(values []string) []string {
	out := slices.Clone(values)
	slices.Sort(out)
	return out
}

// TestUnknownLayout: a store without the "data" key is refused.
func TestUnknownLayout(t *testing.T) {
	backend := pgvectorfake.New("public", "mem0", "id", pgColumns("text")...)
	for index := range pgvector.ProbeRows + 1 {
		backend.Put(pgvectorfake.Record{"id": string(rune('a' + index)), "payload": map[string]any{"memory": "not mem0"}})
	}
	conn := pgConnection()
	src, err := mem0.NewWithPgvectorBackend(conn, backend)
	if err != nil {
		t.Fatal(err)
	}
	_, err = src.Read(context.Background(), ports.ReadRequest{Connection: conn})
	if !errors.Is(err, pgvector.ErrUnknownLayout) {
		t.Fatalf("Read = %v", err)
	}

	server := qdrantfake.New(t)
	server.SetCollection("mem0", map[string]any{"size": 4, "distance": "Cosine"})
	for index := range qdrant.ProbePoints + 1 {
		server.Upsert("mem0", qdrantfake.Point{ID: uint64(index + 1), Payload: map[string]any{"text": "not mem0"}})
	}
	qconn := domain.Connection{ID: "mem", Provider: mem0.Name, BaseURL: server.URL, Settings: map[string]string{"store": "qdrant"}}
	qsrc, err := mem0.NewSource(qconn, nil, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	memtest.UnknownLayout(t, qsrc, qconn, "", qdrant.SupportedAPI, `"data"`)
}

func TestSettingsValidation(t *testing.T) {
	cases := map[string]map[string]string{
		"missing store":           {"collection": "mem0"},
		"unknown store":           {"store": "chroma"},
		"pgvector key on qdrant":  {"store": "qdrant", "host": "db.example.test"},
		"qdrant key on pgvector":  {"store": "pgvector", "host": "db.example.test", "database": "app", "user": "r", "idkey": "x"},
		"mapping override":        {"store": "qdrant", "textkey": "memory"},
		"table override":          {"store": "pgvector", "host": "db.example.test", "database": "app", "user": "r", "table": "other"},
		"password in settings":    {"store": "pgvector", "host": "db.example.test", "database": "app", "user": "r", "password": "x"},
		"apikey in settings":      {"store": "qdrant", "apikey": "x"},
		"bad collection (qdrant)": {"store": "qdrant", "collection": "../x"},
		"plain text to remote":    {"store": "pgvector", "host": "db.example.test", "database": "app", "user": "r", "sslmode": "disable"},
	}
	for name, settings := range cases {
		conn := domain.Connection{ID: "mem", Provider: mem0.Name, Settings: settings}
		if _, err := mem0.NewSource(conn, staticCredentials{"password": "p"}, nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	qconn := domain.Connection{ID: "mem", Provider: mem0.Name, Settings: map[string]string{"store": "qdrant"}}
	if _, err := mem0.NewWithPgvectorBackend(qconn, pgvectorfake.New("public", "mem0", "id")); err == nil {
		t.Error("pgvector backend accepted for store=qdrant")
	}
}

func TestReadRejectsAnotherConnection(t *testing.T) {
	conn := pgConnection()
	src, err := mem0.NewWithPgvectorBackend(conn, pgvectorfake.New("public", "mem0", "id", pgColumns("text")...))
	if err != nil {
		t.Fatal(err)
	}
	other := conn
	other.Provider = pgvector.Name
	if _, err := src.Read(context.Background(), ports.ReadRequest{Connection: other}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("Read = %v", err)
	}
}
