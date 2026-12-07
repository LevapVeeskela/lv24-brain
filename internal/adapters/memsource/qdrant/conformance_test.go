package qdrant_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"time"

	"testing"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/memtest"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/qdrant"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/qdrant/qdrantfake"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// testAPIKey is a synthetic key; the fake asserts it on every request.
const testAPIKey = "test-qdrant-key-0123456789"

type staticCredentials map[string]string

func (s staticCredentials) Get(_ context.Context, _ string, field string) (string, error) {
	value, ok := s[field]
	if !ok {
		return "", domain.ErrNotFound
	}
	return value, nil
}

var conformanceSpace = domain.VectorSpace{Model: "test-embed", Dim: memtest.VectorDim, Metric: domain.VectorMetricCosine, Normalised: true}

// TestConformance holds the qdrant source to the memory-family fixture set
// over a fake Qdrant server. The fixture ids are not Qdrant point ids, so the
// store keeps them in the payload key "memory_id" (the idkey setting) and
// uses UUIDs derived from them as point ids; TestPointIDs covers plain point
// ids.
func TestConformance(t *testing.T) {
	memtest.Run(t, memtest.SeedFunc(seedQdrant), memtest.Capabilities{NoFingerprint: true,
		Updates:    true,
		Rescans:    true,
		Vectors:    true,
		Space:      conformanceSpace,
		HostileIDs: true,
	})
}

func qdrantConnection(baseURL string) domain.Connection {
	return domain.Connection{
		ID: "mem", Provider: qdrant.Name, Projects: []string{"demo"}, BaseURL: baseURL,
		Settings: map[string]string{
			"collection": "memories", "idkey": "memory_id", "titlekey": "title", "authorkey": "author",
			"labelskey": "labels", "createdkey": "created_at", "updatedkey": "updated_at", "urlkey": "url",
			"model": "test-embed", "normalised": "true",
		},
	}
}

func seedQdrant(t *testing.T, memories []memtest.Memory) memtest.Handle {
	t.Helper()
	server := qdrantfake.New(t)
	server.APIKey = testAPIKey
	server.SetCollection("memories", map[string]any{"size": memtest.VectorDim, "distance": "Cosine"})
	apply := func(t *testing.T, changes []memtest.Memory) {
		t.Helper()
		for _, m := range changes {
			if m.Deleted {
				server.Delete("memories", PointUUID(m.ID))
				continue
			}
			server.Upsert("memories", qdrantfake.Point{ID: PointUUID(m.ID), Payload: Payload(m, "memory_id"), Vector: m.Vector})
		}
	}
	apply(t, memories)
	conn := qdrantConnection(server.URL)
	open := func(t *testing.T) ports.Source {
		t.Helper()
		src, err := qdrant.NewSource(conn, staticCredentials{"apikey": testAPIKey}, server.Client())
		if err != nil {
			t.Fatalf("NewSource: %v", err)
		}
		return src
	}
	return memtest.Handle{
		Source:     open(t),
		Connection: conn,
		Reopen:     open,
		Apply:      apply,
		ExternalID: func(m memtest.Memory) string { return "qdrant:memories:" + m.ID },
	}
}

// PointUUID derives a stable UUID point id from a fixture id.
func PointUUID(id string) string {
	sum := sha256.Sum256([]byte(id))
	h := hex.EncodeToString(sum[:16])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// Payload is the payload of a memory: idKey (when set) holds the fixture id.
func Payload(m memtest.Memory, idKey string) map[string]any {
	payload := map[string]any{"text": m.Text}
	if idKey != "" {
		payload[idKey] = m.ID
	}
	set := func(key, value string) {
		if value != "" {
			payload[key] = value
		}
	}
	set("title", m.Title)
	set("author", m.Author)
	set("url", m.URL)
	set("created_at", rfc3339(m.CreatedAt))
	set("updated_at", rfc3339(m.UpdatedAt))
	if len(m.Labels) > 0 {
		payload["labels"] = m.Labels
	}
	return payload
}

func rfc3339(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.UTC().Format(time.RFC3339Nano)
}

// TestConformanceUnknownLayout: a collection whose payloads lack the text key
// is refused with an error naming the supported API.
func TestConformanceUnknownLayout(t *testing.T) {
	server := qdrantfake.New(t)
	server.SetCollection("memories", map[string]any{"size": 4, "distance": "Cosine"})
	for index := range qdrant.ProbePoints + 1 {
		server.Upsert("memories", qdrantfake.Point{ID: uint64(index + 1), Payload: map[string]any{"content": "not the text key"}})
	}
	conn := domain.Connection{ID: "mem", Provider: qdrant.Name, BaseURL: server.URL, Settings: map[string]string{"collection": "memories"}}
	src, err := qdrant.NewSource(conn, nil, server.Client())
	if err != nil {
		t.Fatalf("NewSource: %v", err)
	}
	memtest.UnknownLayout(t, src, conn, "", qdrant.SupportedAPI, `"text"`)
}
