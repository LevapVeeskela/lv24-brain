package pgvector_test

import (
	"context"
	"errors"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/memtest"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/pgvector"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/pgvector/pgvectorfake"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

func withSettings(conn domain.Connection, settings map[string]string) domain.Connection {
	merged := map[string]string{}
	for key, value := range conn.Settings {
		merged[key] = value
	}
	for key, value := range settings {
		if value == "" {
			delete(merged, key)
		} else {
			merged[key] = value
		}
	}
	conn.Settings = merged
	return conn
}

func TestSettingsValidation(t *testing.T) {
	base := fixtureConnection(true)
	backend := pgvectorfake.New("public", "memories", "id", fixtureColumns()...)
	cases := map[string]map[string]string{
		"missing table":        {"table": ""},
		"missing idcolumn":     {"idcolumn": ""},
		"missing textcolumn":   {"textcolumn": ""},
		"quoted identifier":    {"table": `memories"; DROP TABLE x; --`},
		"dotted table":         {"table": "public.memories"},
		"long identifier":      {"idcolumn": "a234567890123456789012345678901234567890123456789012345678901234"},
		"bad metric":           {"metric": "manhattan"},
		"bad normalised":       {"normalised": "yes please"},
		"password in settings": {"password": "x"},
		"free where":           {"where": "true"},
		"bad port":             {"port": "0"},
	}
	for name, change := range cases {
		if _, err := pgvector.NewSourceWith(withSettings(base, change), backend, nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := pgvector.NewSource(base, nil); err == nil {
		t.Error("NewSource without credentials accepted")
	}
	withURL := base
	withURL.BaseURL = "postgres://user:pw@db.example.test"
	if _, err := pgvector.NewSourceWith(withURL, backend, nil); err == nil {
		t.Error("BaseURL with credentials accepted")
	}
}

func TestNamesAreFoldedToLowerCase(t *testing.T) {
	backend := pgvectorfake.New("app", "memories", "id", fixtureColumns()...)
	conn := withSettings(fixtureConnection(true), map[string]string{"schema": "App", "table": "Memories", "idcolumn": "ID"})
	src, err := pgvector.NewSourceWith(conn, backend, nil)
	if err != nil {
		t.Fatal(err)
	}
	if src.Collection() != "app.memories" {
		t.Fatalf("collection = %q", src.Collection())
	}
	if err := src.Check(context.Background()); err != nil {
		t.Fatalf("Check: %v", err)
	}
}

func TestUnknownLayouts(t *testing.T) {
	cases := map[string]func([]pgvector.Column) []pgvector.Column{
		"missing table":     func([]pgvector.Column) []pgvector.Column { return nil },
		"float id":          func(c []pgvector.Column) []pgvector.Column { c[0].Type = "float8"; return c },
		"jsonb title":       func(c []pgvector.Column) []pgvector.Column { c[2].Type = "jsonb"; return c },
		"date created":      func(c []pgvector.Column) []pgvector.Column { c[6].Type = "date"; return c },
		"int labels":        func(c []pgvector.Column) []pgvector.Column { c[5].Type = "_int4"; return c },
		"missing vectorcol": func(c []pgvector.Column) []pgvector.Column { return c[:8] },
	}
	for name, mutate := range cases {
		backend := pgvectorfake.New("public", "memories", "id", mutate(fixtureColumns())...)
		src, err := pgvector.NewSourceWith(fixtureConnection(true), backend, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := src.Check(context.Background()); !errors.Is(err, pgvector.ErrUnknownLayout) {
			t.Errorf("%s: Check = %v", name, err)
		}
	}
}

func TestUnsupportedVectorTypesGiveTheZeroSpace(t *testing.T) {
	for name, column := range map[string]pgvector.Column{
		"halfvec":       {Name: "embedding", Type: "halfvec", TypeMod: 4},
		"sparsevec":     {Name: "embedding", Type: "sparsevec", TypeMod: 4},
		"bit":           {Name: "embedding", Type: "bit", TypeMod: 4},
		"no dimension":  {Name: "embedding", Type: "vector", TypeMod: -1},
		"too many dims": {Name: "embedding", Type: "vector", TypeMod: domain.MaxVectorDim + 1},
	} {
		columns := fixtureColumns()
		columns[8] = column
		backend := pgvectorfake.New("public", "memories", "id", columns...)
		src, err := pgvector.NewSourceWith(fixtureConnection(true), backend, nil)
		if err != nil {
			t.Fatal(err)
		}
		space, err := src.VectorSpace(context.Background())
		if err != nil || !space.IsZero() {
			t.Errorf("%s: VectorSpace = %+v, %v", name, space, err)
		}
	}
	backend := pgvectorfake.New("public", "memories", "id", fixtureColumns()...)
	noModel, _ := pgvector.NewSourceWith(withSettings(fixtureConnection(true), map[string]string{"model": ""}), backend, nil)
	if space, err := noModel.VectorSpace(context.Background()); err != nil || !space.IsZero() || backend.Calls != 0 {
		t.Fatalf("no model: %+v, %v, calls=%d", space, err, backend.Calls)
	}
}

func TestMetricSettingAndIntegerIDs(t *testing.T) {
	columns := fixtureColumns()
	columns[0].Type = "int8"
	backend := pgvectorfake.New("public", "memories", "id", columns...)
	backend.Put(
		pgvectorfake.Record{"id": "10", "body": "Ten.", "embedding": []float32{1, 0, 0, 0}},
		pgvectorfake.Record{"id": "9", "body": "Nine.", "embedding": []float32{0, 1, 0, 0}},
		pgvectorfake.Record{"id": "11", "body": "   ", "embedding": []float32{0, 0, 1, 0}},
	)
	conn := withSettings(fixtureConnection(false), map[string]string{"metric": "l2", "normalised": ""})
	src, err := pgvector.NewSourceWith(conn, backend, nil)
	if err != nil {
		t.Fatal(err)
	}

	items, _ := memtest.Drain(t, src, conn, nil, 10)
	space, _ := src.VectorSpace(context.Background())
	vectors, err := src.Vectors(context.Background(), []string{"pgvector:public.memories:9", "pgvector:public.memories:11", "pgvector:public.memories:x"})

	if len(items) != 2 || items[0].Ref.ExternalID != "pgvector:public.memories:9" {
		t.Fatalf("items = %+v", items)
	}
	if space != (domain.VectorSpace{Model: "test-embed", Dim: 4, Metric: domain.VectorMetricL2}) {
		t.Fatalf("space = %+v", space)
	}
	if err != nil || len(vectors) != 1 || vectors[0].ExternalID != "pgvector:public.memories:9" {
		t.Fatalf("Vectors = %+v, %v", vectors, err)
	}
	if stats := src.Stats(); stats.MissingText != 1 || stats.Items != 2 {
		t.Fatalf("stats = %+v", stats)
	}
}

func TestCheckpointOfAnotherModeStartsOver(t *testing.T) {
	backend := pgvectorfake.New("public", "memories", "id", fixtureColumns()...)
	backend.Put(pgvectorfake.Record{"id": "a", "body": "One."}, pgvectorfake.Record{"id": "b", "body": "Two."})
	conn := fixtureConnection(true)
	src, _ := pgvector.NewSourceWith(conn, backend, nil)
	idMode := map[string]domain.Checkpoint{pgvector.Stream: {Stream: pgvector.Stream, Version: 1, Data: []byte(`{"collection":"public.memories","mode":"id","after":{"id":"b"}}`)}}
	bad := map[string]domain.Checkpoint{pgvector.Stream: {Stream: pgvector.Stream, Version: 1, Data: []byte(`{"collection":"public.memories","mode":"updated","after":{"id":"b"}}`)}}

	items, _ := memtest.Drain(t, src, conn, idMode, 10)
	_, err := src.Read(context.Background(), ports.ReadRequest{Connection: conn, Checkpoints: bad})

	if len(items) != 2 {
		t.Fatalf("read %d items, want 2", len(items))
	}
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("cursor without key in updated mode: %v", err)
	}
}

func TestBackendErrorsAreReturned(t *testing.T) {
	backend := pgvectorfake.New("public", "memories", "id", fixtureColumns()...)
	backend.Fail = errors.New("pgvector: read rows: the server refused (SQLSTATE 42501)")
	conn := fixtureConnection(true)
	src, _ := pgvector.NewSourceWith(conn, backend, nil)
	if _, err := src.Read(context.Background(), ports.ReadRequest{Connection: conn}); err == nil {
		t.Fatal("Read succeeded on a failing backend")
	}
}
