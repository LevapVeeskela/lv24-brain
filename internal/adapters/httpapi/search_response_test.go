package httpapi

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// fullHit sets every ports.Hit field, so a field the DTO forgets fails the
// round trip below.
func fullHit() ports.Hit {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	return ports.Hit{
		ID: "note-1", ProjectID: "demo", Kind: "note", Title: "Release", Snippet: "ship it", Score: 1.25,
		ValidFrom: at, ValidTo: at.Add(time.Hour), SupersededBy: "note-2", Status: "accepted", Priority: "high",
		DueAt: at.Add(2 * time.Hour), DueDate: "2026-12-02", Subtype: "bug", Scope: "project", TopicKey: "topic",
		Occurrences: 2, Polarity: "positive", HelpfulUp: 3, HelpfulDown: 1, UpdatedAt: at, Body: "body",
		ContentHash: "abc", Tier: "supported", MatchReasons: []string{"bm25", "recency"},
		Explain: &ports.Explain{BM25: 0.5, Recency: 0.1, Importance: 0.2, Pin: 0.3, Link: 0.4,
			Hybrid: &ports.HybridExplain{Fusion: 0.6, LexicalRank: 1, VectorRank: 2, Cosine: 0.9}},
	}
}

// TestSearchHitResponseRoundTripsIntoPortsHit: what the server writes decodes
// into the ports.Hit the CLI's httpclient uses, with no field lost.
func TestSearchHitResponseRoundTripsIntoPortsHit(t *testing.T) {
	want := fullHit()
	requireNoZeroField(t, reflect.ValueOf(want), "ports.Hit")
	for _, pair := range [][2]reflect.Type{
		{reflect.TypeOf(ports.Hit{}), reflect.TypeOf(searchHitResponse{})},
		{reflect.TypeOf(ports.Explain{}), reflect.TypeOf(searchExplainResponse{})},
		{reflect.TypeOf(ports.HybridExplain{}), reflect.TypeOf(searchHybridExplained{})},
	} {
		if pair[0].NumField() != pair[1].NumField() {
			t.Fatalf("%v has %d fields, the response DTO %v %d: map the new field", pair[0], pair[0].NumField(), pair[1], pair[1].NumField())
		}
	}
	payload, err := json.Marshal(searchHitsResponse([]ports.Hit{want}))
	if err != nil {
		t.Fatal(err)
	}
	var got []ports.Hit
	if err := json.Unmarshal(payload, &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Fatalf("round trip:\n got %+v\nwant %+v", got, want)
	}
	// A hit with zero times and no explain omits them and still round-trips.
	bare := ports.Hit{ID: "note-3", Kind: "note"}
	payload, _ = json.Marshal(searchHitsResponse([]ports.Hit{bare}))
	got = nil
	if err := json.Unmarshal(payload, &got); err != nil || !reflect.DeepEqual(got[0], bare) {
		t.Fatalf("bare hit: %s -> %+v (%v)", payload, got, err)
	}
}

// requireNoZeroField fails when a field of v (nested structs and pointers
// too) is left zero, so fullHit must be extended with each new field.
func requireNoZeroField(t *testing.T, v reflect.Value, path string) {
	t.Helper()
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			t.Fatalf("%s is nil: set it in fullHit", path)
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct || v.Type() == reflect.TypeOf(time.Time{}) {
		if v.IsZero() {
			t.Fatalf("%s is zero: set it in fullHit", path)
		}
		return
	}
	for i := range v.NumField() {
		requireNoZeroField(t, v.Field(i), path+"."+v.Type().Field(i).Name)
	}
}
