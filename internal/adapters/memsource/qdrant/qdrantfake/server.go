// Package qdrantfake is an in-memory Qdrant REST server on loopback for the
// tests of the qdrant source and the presets over it. It implements exactly
// the read endpoints the source calls (GET /, GET /collections/{c},
// POST /collections/{c}/points/scroll, POST /collections/{c}/points) with the
// documented answer shapes, checks the api-key header on every request, and
// fails the test on any other method or path, so a write endpoint is never
// reached. It is used only from _test.go files, like net/http/httptest.
package qdrantfake

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// Point is one stored point. ID is a uint64 or a UUID string; Vector is a
// []float32 (unnamed) or a map[string][]float32 (named vectors).
type Point struct {
	ID      any
	Payload map[string]any
	Vector  any
}

// Collection is one stored collection. Vectors is the params.vectors value of
// the collection info answer.
type Collection struct {
	Vectors any
	points  map[string]Point
}

// Server is the fake. Close it with t.Cleanup (New does).
type Server struct {
	*httptest.Server
	t testing.TB

	mu sync.Mutex
	// APIKey is the expected api-key header ("" = none must be sent).
	APIKey string
	// Version is the version GET / reports.
	Version     string
	collections map[string]*Collection
	requests    []string
}

// New starts a fake server with no collections.
func New(t testing.TB) *Server {
	t.Helper()
	s := &Server{t: t, Version: "1.16.0", collections: map[string]*Collection{}}
	s.Server = httptest.NewServer(http.HandlerFunc(s.handle))
	t.Cleanup(s.Close)
	return s
}

// SetCollection creates or replaces the vectors config of a collection.
func (s *Server) SetCollection(name string, vectors any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	collection, ok := s.collections[name]
	if !ok {
		collection = &Collection{points: map[string]Point{}}
		s.collections[name] = collection
	}
	collection.Vectors = vectors
}

// Upsert stores points (creating the collection with no vectors config when
// it does not exist).
func (s *Server) Upsert(name string, points ...Point) {
	s.mu.Lock()
	defer s.mu.Unlock()
	collection, ok := s.collections[name]
	if !ok {
		collection = &Collection{points: map[string]Point{}}
		s.collections[name] = collection
	}
	for _, p := range points {
		collection.points[idKey(p.ID)] = p
	}
}

// Delete removes points by id.
func (s *Server) Delete(name string, ids ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if collection, ok := s.collections[name]; ok {
		for _, id := range ids {
			delete(collection.points, idKey(id))
		}
	}
}

// Requests returns "METHOD path" of every request so far.
func (s *Server) Requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.requests...)
}

func idKey(id any) string {
	switch value := id.(type) {
	case uint64:
		return "0:" + strconv.FormatUint(value, 10)
	case int:
		return "0:" + strconv.Itoa(value)
	case string:
		return "1:" + strings.ToLower(value)
	}
	return "2:?"
}

// less orders ids like Qdrant: integers before UUIDs, each ascending.
func less(a, b any) bool {
	ka, kb := idKey(a), idKey(b)
	if ka[0] != kb[0] {
		return ka[0] < kb[0]
	}
	if ka[0] == '0' {
		na, _ := strconv.ParseUint(ka[2:], 10, 64)
		nb, _ := strconv.ParseUint(kb[2:], 10, 64)
		return na < nb
	}
	return ka < kb
}

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests = append(s.requests, r.Method+" "+r.URL.Path)
	expected := s.APIKey
	s.mu.Unlock()
	if got := r.Header.Get("api-key"); got != expected {
		s.t.Errorf("qdrantfake: %s %s: api-key header mismatch (set=%v)", r.Method, r.URL.Path, got != "")
		http.Error(w, `{"status":{"error":"unauthorized"}}`, http.StatusUnauthorized)
		return
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/":
		// The root answer is not wrapped in "result" (api.qdrant.tech, Retrieve
		// instance details).
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"title": "qdrant - vector search engine", "version": s.Version, "commit": nil})
	case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "collections":
		s.info(w, parts[1])
	case r.Method == http.MethodPost && len(parts) == 4 && parts[0] == "collections" && parts[2] == "points" && parts[3] == "scroll":
		s.scroll(w, r, parts[1])
	case r.Method == http.MethodPost && len(parts) == 3 && parts[0] == "collections" && parts[2] == "points":
		s.retrieve(w, r, parts[1])
	case r.Method == http.MethodPost && len(parts) == 4 && parts[0] == "collections" && parts[2] == "points" && parts[3] == "count":
		s.countPoints(w, r, parts[1])
	default:
		s.t.Errorf("qdrantfake: unexpected request %s %s (only the read endpoints exist)", r.Method, r.URL.Path)
		http.Error(w, "not found", http.StatusNotFound)
	}
}

func (s *Server) write(w http.ResponseWriter, result any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"result": result, "status": "ok", "time": 0.0001})
}

func (s *Server) collection(w http.ResponseWriter, name string) (*Collection, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	collection, ok := s.collections[name]
	if !ok {
		http.Error(w, `{"status":{"error":"Not found: Collection doesn't exist!"}}`, http.StatusNotFound)
	}
	return collection, ok
}

func (s *Server) info(w http.ResponseWriter, name string) {
	collection, ok := s.collection(w, name)
	if !ok {
		return
	}
	s.mu.Lock()
	count := len(collection.points)
	vectors := collection.Vectors
	s.mu.Unlock()
	s.write(w, map[string]any{
		"status": "green", "optimizer_status": "ok", "points_count": count, "segments_count": 1,
		"config":         map[string]any{"params": map[string]any{"vectors": vectors, "shard_number": 1}},
		"payload_schema": map[string]any{},
	})
}

type readBody struct {
	Exact       *bool             `json:"exact"`
	IDs         []json.RawMessage `json:"ids"`
	Offset      json.RawMessage   `json:"offset"`
	Limit       *int              `json:"limit"`
	WithPayload json.RawMessage   `json:"with_payload"`
	WithVector  json.RawMessage   `json:"with_vector"`
	Filter      *struct {
		Must   []condition `json:"must"`
		Should []condition `json:"should"`
	} `json:"filter"`
}

// condition is a field condition with "match any". Values stay raw JSON so
// matching is typed like Qdrant's: a string matches only a string payload
// value, an integer only an integer one ("42" never matches 42).
type condition struct {
	Key   string `json:"key"`
	Match struct {
		Any []json.RawMessage `json:"any"`
	} `json:"match"`
}

func (c condition) matches(p Point) bool {
	value, ok := p.Payload[c.Key]
	if !ok {
		return false
	}
	stored, err := json.Marshal(value)
	if err != nil {
		return false
	}
	for _, candidate := range c.Match.Any {
		if sameTypedValue(stored, candidate) {
			return true
		}
	}
	return false
}

func sameTypedValue(stored, candidate json.RawMessage) bool {
	stored, candidate = bytes.TrimSpace(stored), bytes.TrimSpace(candidate)
	if len(stored) == 0 || len(candidate) == 0 {
		return false
	}
	if stored[0] == '"' || candidate[0] == '"' {
		var a, b string
		return stored[0] == '"' && candidate[0] == '"' && json.Unmarshal(stored, &a) == nil && json.Unmarshal(candidate, &b) == nil && a == b
	}
	a, errA := strconv.ParseInt(string(stored), 10, 64)
	b, errB := strconv.ParseInt(string(candidate), 10, 64)
	return errA == nil && errB == nil && a == b
}

func (s *Server) decode(w http.ResponseWriter, r *http.Request) (readBody, bool) {
	if r.Header.Get("Content-Type") != "application/json" {
		s.t.Errorf("qdrantfake: %s without a JSON content type", r.URL.Path)
	}
	data, _ := io.ReadAll(r.Body)
	var body readBody
	if err := json.Unmarshal(data, &body); err != nil {
		s.t.Errorf("qdrantfake: %s: bad body: %v", r.URL.Path, err)
		http.Error(w, "bad request", http.StatusBadRequest)
		return readBody{}, false
	}
	return body, true
}

func parseID(raw json.RawMessage) any {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var number uint64
	if json.Unmarshal(raw, &number) == nil {
		return number
	}
	return nil
}

func (s *Server) scroll(w http.ResponseWriter, r *http.Request, name string) {
	body, ok := s.decode(w, r)
	collection, found := s.collection(w, name)
	if !ok || !found {
		return
	}
	limit := 10
	if body.Limit != nil {
		limit = *body.Limit
	}
	s.mu.Lock()
	var points []Point
	for _, p := range collection.points {
		if matches(p, body) {
			points = append(points, p)
		}
	}
	s.mu.Unlock()
	sort.Slice(points, func(i, j int) bool { return less(points[i].ID, points[j].ID) })
	start := 0
	if len(body.Offset) > 0 {
		offset := parseID(body.Offset)
		for start < len(points) && less(points[start].ID, offset) {
			start++
		}
	}
	end := min(start+limit, len(points))
	page := make([]map[string]any, 0, end-start)
	for _, p := range points[start:end] {
		page = append(page, render(p, body))
	}
	var next any
	if end < len(points) {
		next = points[end].ID
	}
	s.write(w, map[string]any{"points": page, "next_page_offset": next})
}

func matches(p Point, body readBody) bool {
	if body.Filter == nil {
		return true
	}
	for _, c := range body.Filter.Must {
		if !c.matches(p) {
			return false
		}
	}
	if len(body.Filter.Should) == 0 {
		return true
	}
	for _, c := range body.Filter.Should {
		if c.matches(p) {
			return true
		}
	}
	return false
}

func (s *Server) retrieve(w http.ResponseWriter, r *http.Request, name string) {
	body, ok := s.decode(w, r)
	collection, found := s.collection(w, name)
	if !ok || !found {
		return
	}
	if body.IDs == nil {
		s.t.Errorf("qdrantfake: retrieve without ids")
	}
	var out []map[string]any
	s.mu.Lock()
	for _, raw := range body.IDs {
		if p, ok := collection.points[idKey(parseID(raw))]; ok {
			out = append(out, render(p, body))
		}
	}
	s.mu.Unlock()
	if out == nil {
		out = []map[string]any{}
	}
	s.write(w, out)
}

// render applies with_payload (bool or key list) and with_vector (bool or
// name list).
func render(p Point, body readBody) map[string]any {
	out := map[string]any{"id": p.ID}
	var keys []string
	if json.Unmarshal(body.WithPayload, &keys) == nil {
		payload := map[string]any{}
		for _, key := range keys {
			if value, ok := p.Payload[key]; ok {
				payload[key] = value
			}
		}
		out["payload"] = payload
	} else if string(body.WithPayload) != "false" {
		out["payload"] = p.Payload
	}
	var names []string
	switch {
	case json.Unmarshal(body.WithVector, &names) == nil:
		if named, ok := p.Vector.(map[string][]float32); ok {
			selected := map[string][]float32{}
			for _, name := range names {
				if values, ok := named[name]; ok {
					selected[name] = values
				}
			}
			out["vector"] = selected
		}
	case string(body.WithVector) == "true" && p.Vector != nil:
		out["vector"] = p.Vector
	}
	return out
}

// countPoints answers POST /collections/{name}/points/count (api.qdrant.tech,
// Count points): {"result":{"count":N}}. The source must ask for an exact
// count.
func (s *Server) countPoints(w http.ResponseWriter, r *http.Request, name string) {
	body, ok := s.decode(w, r)
	collection, found := s.collection(w, name)
	if !ok || !found {
		return
	}
	if body.Exact == nil || !*body.Exact {
		s.t.Errorf("qdrantfake: count without \"exact\": true")
	}
	s.mu.Lock()
	count := 0
	for _, p := range collection.points {
		if matches(p, body) {
			count++
		}
	}
	s.mu.Unlock()
	s.write(w, map[string]any{"count": count})
}
