package qdrant_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/memmap"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/memtest"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/qdrant"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/qdrant/qdrantfake"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

func plainConnection(baseURL string, settings map[string]string) domain.Connection {
	merged := map[string]string{"collection": "notes"}
	for key, value := range settings {
		merged[key] = value
	}
	return domain.Connection{ID: "qd", Provider: qdrant.Name, BaseURL: baseURL, Settings: merged}
}

func mustSource(t *testing.T, conn domain.Connection, server *qdrantfake.Server) *qdrant.Source {
	t.Helper()
	src, err := qdrant.NewSource(conn, nil, server.Client())
	if err != nil {
		t.Fatalf("NewSource: %v", err)
	}
	return src
}

func TestPointIDsAreCanonicalAndVectorsRetrievedByID(t *testing.T) {
	// Arrange
	server := qdrantfake.New(t)
	server.SetCollection("notes", map[string]any{"size": 2, "distance": "Dot"})
	upper := "6F9619FF-8B86-D011-B42D-00CF4FC964FF"
	server.Upsert("notes",
		qdrantfake.Point{ID: uint64(7), Payload: map[string]any{"text": "Integer id memory."}, Vector: []float32{0.5, 0.25}},
		qdrantfake.Point{ID: upper, Payload: map[string]any{"text": "UUID id memory."}, Vector: []float32{1, 0}},
		qdrantfake.Point{ID: uint64(8), Payload: map[string]any{"other": "no text"}, Vector: []float32{0, 1}},
	)
	conn := plainConnection(server.URL, map[string]string{"model": "m"})
	src := mustSource(t, conn, server)

	// Act
	items, _ := memtest.Drain(t, src, conn, nil, 10)
	vectors, err := src.Vectors(context.Background(), []string{"qdrant:notes:7", "qdrant:notes:6f9619ff-8b86-d011-b42d-00cf4fc964ff", "qdrant:notes:8", "qdrant:other:7"})

	// Assert
	var ids []string
	for _, item := range items {
		ids = append(ids, item.Ref.ExternalID)
	}
	if !slices.Equal(ids, []string{"qdrant:notes:7", "qdrant:notes:6f9619ff-8b86-d011-b42d-00cf4fc964ff"}) {
		t.Fatalf("ids = %v", ids)
	}
	if err != nil || len(vectors) != 2 {
		t.Fatalf("Vectors = %v, %v; want the two points with text", vectors, err)
	}
	if stats := src.Stats(); stats.MissingText != 1 || stats.Items != 2 {
		t.Fatalf("stats = %+v", stats)
	}
	if !slices.Contains(server.Requests(), "POST /collections/notes/points") {
		t.Fatalf("vectors were not retrieved by id: %v", server.Requests())
	}
}

func TestVectorSpaceRules(t *testing.T) {
	cases := []struct {
		name     string
		vectors  any
		settings map[string]string
		want     domain.VectorSpace
	}{
		{"unnamed cosine", map[string]any{"size": 3, "distance": "Cosine"}, map[string]string{"model": "m"}, domain.VectorSpace{Model: "m", Dim: 3, Metric: domain.VectorMetricCosine}},
		{"euclid normalised", map[string]any{"size": 3, "distance": "Euclid"}, map[string]string{"model": "m", "normalised": "true"}, domain.VectorSpace{Model: "m", Dim: 3, Metric: domain.VectorMetricL2, Normalised: true}},
		{"named", map[string]any{"dense": map[string]any{"size": 5, "distance": "Dot"}}, map[string]string{"model": "m", "vectorname": "dense"}, domain.VectorSpace{Model: "m", Dim: 5, Metric: domain.VectorMetricDot}},
		{"named without vectorname", map[string]any{"dense": map[string]any{"size": 5, "distance": "Dot"}}, map[string]string{"model": "m"}, domain.VectorSpace{}},
		{"vectorname on unnamed", map[string]any{"size": 3, "distance": "Cosine"}, map[string]string{"model": "m", "vectorname": "dense"}, domain.VectorSpace{}},
		{"manhattan", map[string]any{"size": 3, "distance": "Manhattan"}, map[string]string{"model": "m"}, domain.VectorSpace{}},
		{"multivector", map[string]any{"size": 3, "distance": "Cosine", "multivector_config": map[string]any{"comparator": "max_sim"}}, map[string]string{"model": "m"}, domain.VectorSpace{}},
		{"sparse only", map[string]any{}, map[string]string{"model": "m"}, domain.VectorSpace{}},
		{"no model", map[string]any{"size": 3, "distance": "Cosine"}, nil, domain.VectorSpace{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := qdrantfake.New(t)
			server.SetCollection("notes", tc.vectors)
			src := mustSource(t, plainConnection(server.URL, tc.settings), server)

			space, err := src.VectorSpace(context.Background())

			if err != nil || space != tc.want {
				t.Fatalf("VectorSpace = %+v, %v; want %+v", space, err, tc.want)
			}
			if tc.settings["model"] == "" && len(server.Requests()) != 0 {
				t.Fatalf("no model, but the server was asked: %v", server.Requests())
			}
		})
	}
}

func TestNamedVectorsAreRead(t *testing.T) {
	server := qdrantfake.New(t)
	server.SetCollection("notes", map[string]any{"dense": map[string]any{"size": 2, "distance": "Cosine"}})
	server.Upsert("notes", qdrantfake.Point{ID: uint64(1), Payload: map[string]any{"text": "Named vector memory."}, Vector: map[string][]float32{"dense": {0.6, 0.8}, "other": {1, 0}}})
	src := mustSource(t, plainConnection(server.URL, map[string]string{"model": "m", "vectorname": "dense"}), server)

	vectors, err := src.Vectors(context.Background(), []string{"qdrant:notes:1"})

	if err != nil || len(vectors) != 1 || vectors[0].Values[0] != 0.6 {
		t.Fatalf("Vectors = %+v, %v", vectors, err)
	}
}

func TestUnsupportedServerVersionIsUnknownLayout(t *testing.T) {
	server := qdrantfake.New(t)
	server.Version = "v2.0.0"
	server.SetCollection("notes", map[string]any{"size": 2, "distance": "Cosine"})
	src := mustSource(t, plainConnection(server.URL, nil), server)

	err := src.Check(context.Background())

	if !errors.Is(err, qdrant.ErrUnknownLayout) || !strings.Contains(err.Error(), qdrant.SupportedAPI) {
		t.Fatalf("Check = %v", err)
	}
}

func TestAnswerWithoutDocumentedFieldsIsUnknownLayout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"result":{"status":"green"},"status":"ok"}`))
	}))
	defer server.Close()
	conn := plainConnection(server.URL, nil)
	src, err := qdrant.NewSource(conn, nil, server.Client())
	if err != nil {
		t.Fatal(err)
	}

	_, err = src.Read(context.Background(), ports.ReadRequest{Connection: conn})

	if !errors.Is(err, qdrant.ErrUnknownLayout) {
		t.Fatalf("Read = %v", err)
	}
}

func TestErrorsNeverCarryTheKeyOrTheBody(t *testing.T) {
	// Arrange: the server echoes the key and private text in its error body.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad key "+r.Header.Get("api-key")+" private memory text", http.StatusUnauthorized)
	}))
	defer server.Close()
	conn := plainConnection(server.URL, nil)
	src, err := qdrant.NewSource(conn, staticCredentials{"apikey": testAPIKey}, server.Client())
	if err != nil {
		t.Fatal(err)
	}

	// Act
	_, readErr := src.Read(context.Background(), ports.ReadRequest{Connection: conn})

	// Assert
	if readErr == nil || strings.Contains(readErr.Error(), testAPIKey) || strings.Contains(readErr.Error(), "private") {
		t.Fatalf("Read error leaks: %v", readErr)
	}
	if !strings.Contains(readErr.Error(), "apikey") {
		t.Fatalf("Read error does not point at the secret: %v", readErr)
	}
}

func TestSettingsAndBaseURLValidation(t *testing.T) {
	cases := map[string]domain.Connection{
		"missing collection": {ID: "qd", Provider: qdrant.Name},
		"bad collection":     plainConnection("", map[string]string{"collection": "a/b"}),
		"remote http":        plainConnection("http://qdrant.example.com:6333", nil),
		"userinfo":           plainConnection("https://user:pw@qdrant.example.com", nil),
		"query":              plainConnection("https://qdrant.example.com?x=1", nil),
		"bad metric key":     plainConnection("", map[string]string{"normalised": "maybe"}),
		"control in key":     plainConnection("", map[string]string{"textkey": "a\tb"}),
		"secret in settings": plainConnection("", map[string]string{"apikey": "x"}),
	}
	for name, conn := range cases {
		if _, err := qdrant.NewSource(conn, nil, nil); err == nil {
			t.Errorf("%s: NewSource succeeded", name)
		}
	}
	for _, base := range []string{"", "https://qdrant.example.com/prefix/", "http://127.0.0.1:6333", "http://[::1]:6333", "http://localhost:6333"} {
		if _, err := qdrant.NewSource(plainConnection(base, nil), nil, nil); err != nil {
			t.Errorf("base %q refused: %v", base, err)
		}
	}
}

func TestPresetFixesTheMapping(t *testing.T) {
	preset := qdrant.Preset{Provider: "mem0", Mapping: memmapMapping()}
	if _, err := qdrant.NewPreset(plainConnection("", map[string]string{"textkey": "x"}), nil, nil, preset); err == nil {
		t.Fatal("a preset accepted a textkey setting")
	}
	src, err := qdrant.NewPreset(plainConnection("", map[string]string{"idkey": "memory_id"}), nil, nil, preset)
	if err != nil || src.Provider() != "mem0" {
		t.Fatalf("NewPreset = %v", err)
	}
}

func TestCheckpointOfAnotherCollectionStartsOver(t *testing.T) {
	server := qdrantfake.New(t)
	server.SetCollection("notes", map[string]any{"size": 2, "distance": "Cosine"})
	server.Upsert("notes", qdrantfake.Point{ID: uint64(1), Payload: map[string]any{"text": "One."}}, qdrantfake.Point{ID: uint64(2), Payload: map[string]any{"text": "Two."}})
	conn := plainConnection(server.URL, nil)
	src := mustSource(t, conn, server)
	foreign := map[string]domain.Checkpoint{qdrant.Stream: {Stream: qdrant.Stream, Version: 1, Data: []byte(`{"collection":"other","offset":2}`)}}
	bad := map[string]domain.Checkpoint{qdrant.Stream: {Stream: qdrant.Stream, Version: 1, Data: []byte(`{"collection":"notes","offset":"not-an-id"}`)}}

	items, _ := memtest.Drain(t, src, conn, foreign, 10)
	_, err := src.Read(context.Background(), ports.ReadRequest{Connection: conn, Checkpoints: bad})

	if len(items) != 2 {
		t.Fatalf("read %d items, want 2", len(items))
	}
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("bad offset: %v", err)
	}
}

func memmapMapping() memmap.PayloadMapping { return memmap.PayloadMapping{Text: "data"} }
