package httpclient

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

func TestSearchCallsServerEndpoint(t *testing.T) {
	client := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/search" {
			t.Errorf("request = %s %s, want GET /v1/search", r.Method, r.URL.Path)
		}
		requireAuth(t, r)
		query := r.URL.Query()
		if got := query.Get("q"); got != "release notes" {
			t.Errorf("q = %q", got)
		}
		if got := query.Get("projectId"); got != "demo" {
			t.Errorf("projectId = %q", got)
		}
		if got := query.Get("limit"); got != "7" {
			t.Errorf("limit = %q", got)
		}
		writeJSON(t, w, http.StatusOK, `{"items":[{"ID":"note-1","ProjectID":"demo","Kind":"note","Title":"Release","Snippet":"ship it","Score":1.25}]}`)
	}))

	hits, err := client.Search(context.Background(), ports.Query{Text: "  release notes ", ProjectID: "demo", Limit: 7})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	want := []ports.Hit{{ID: "note-1", ProjectID: "demo", Kind: "note", Title: "Release", Snippet: "ship it", Score: 1.25}}
	if len(hits) != len(want) || !equalHits(hits[0], want[0]) {
		t.Fatalf("hits = %+v, want %+v", hits, want)
	}
}

// equalHits compares hits field by field: ports.Hit carries slices and cannot
// be compared with == any more.
func equalHits(got, want ports.Hit) bool {
	if got.ID != want.ID || got.ProjectID != want.ProjectID || got.Kind != want.Kind ||
		got.Title != want.Title || got.Snippet != want.Snippet || got.Score != want.Score {
		return false
	}
	return len(got.MatchReasons) == len(want.MatchReasons)
}

func TestSearchOmitsEmptyOptionalParameters(t *testing.T) {
	client := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if query.Has("projectId") || query.Has("limit") {
			t.Errorf("unexpected optional parameters: %s", r.URL.RawQuery)
		}
		if got := query.Get("q"); got != "term" {
			t.Errorf("q = %q", got)
		}
		writeJSON(t, w, http.StatusOK, `{"items":[]}`)
	}))

	hits, err := client.Search(context.Background(), ports.Query{Text: "term"})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if hits == nil || len(hits) != 0 {
		t.Fatalf("hits = %#v, want empty non-nil slice", hits)
	}
}

func TestSearchRejectsEmptyText(t *testing.T) {
	client := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("server must not be called for empty text")
	}))
	for _, text := range []string{"", "   "} {
		if _, err := client.Search(context.Background(), ports.Query{Text: text}); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("Search(%q) error = %v, want validation", text, err)
		}
	}
}

func TestSearchMapsServerErrors(t *testing.T) {
	client := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(t, w, http.StatusUnauthorized, `{"error":{"code":"unauthorized","message":"token rejected"}}`)
	}))
	if _, err := client.Search(context.Background(), ports.Query{Text: "term"}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("error = %v, want ErrUnauthorized", err)
	}
}

func TestSearchSendsKindFilters(t *testing.T) {
	client := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if got := query["kind"]; len(got) != 2 || got[0] != "note" || got[1] != "decision" {
			t.Errorf("kind = %v, want [note decision]", got)
		}
		if got := query["exclude_kind"]; len(got) != 1 || got[0] != "dump" {
			t.Errorf("exclude_kind = %v, want [dump]", got)
		}
		writeJSON(t, w, http.StatusOK, `{"items":[]}`)
	}))

	_, err := client.Search(context.Background(), ports.Query{
		Text:         "term",
		Kinds:        []string{" note ", "", "decision"},
		ExcludeKinds: []string{"dump"},
	})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
}

func TestSearchOmitsEmptyKindFilters(t *testing.T) {
	client := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if query := r.URL.Query(); query.Has("kind") || query.Has("exclude_kind") {
			t.Errorf("unexpected kind parameters: %s", r.URL.RawQuery)
		}
		writeJSON(t, w, http.StatusOK, `{"items":[]}`)
	}))
	if _, err := client.Search(context.Background(), ports.Query{Text: "term"}); err != nil {
		t.Fatalf("Search: %v", err)
	}
}

// TestSearchDecodesBothServerShapes: servers before 0.34 wrote hits with the
// Go field names, newer servers write the documented camelCase keys; the
// client decodes both into the same ports.Hit.
func TestSearchDecodesBothServerShapes(t *testing.T) {
	shapes := map[string]string{
		"pascal": `{"items":[{"ID":"note-1","ProjectID":"demo","Kind":"note","Title":"Release","Snippet":"ship it","Score":1.25,` +
			`"SupersededBy":"note-2","Status":"accepted","TopicKey":"t","Occurrences":2,"HelpfulUp":3,"MatchReasons":["bm25"],` +
			`"UpdatedAt":"2026-12-01T10:00:00Z","Explain":{"BM25":0.5,"Hybrid":{"LexicalRank":1}}}]}`,
		"camel": `{"items":[{"id":"note-1","projectId":"demo","kind":"note","title":"Release","snippet":"ship it","score":1.25,` +
			`"supersededBy":"note-2","status":"accepted","topicKey":"t","occurrences":2,"helpfulUp":3,"matchReasons":["bm25"],` +
			`"updatedAt":"2026-12-01T10:00:00Z","explain":{"bm25":0.5,"hybrid":{"lexicalRank":1}}}]}`,
	}
	var decoded []ports.Hit
	for name, body := range shapes {
		client := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(t, w, http.StatusOK, body)
		}))
		hits, err := client.Search(context.Background(), ports.Query{Text: "release"})
		if err != nil || len(hits) != 1 {
			t.Fatalf("%s: hits = %+v, err = %v", name, hits, err)
		}
		hit := hits[0]
		if hit.ID != "note-1" || hit.ProjectID != "demo" || hit.SupersededBy != "note-2" || hit.TopicKey != "t" ||
			hit.Occurrences != 2 || hit.HelpfulUp != 3 || len(hit.MatchReasons) != 1 || hit.UpdatedAt.IsZero() ||
			hit.Explain == nil || hit.Explain.BM25 != 0.5 || hit.Explain.Hybrid == nil || hit.Explain.Hybrid.LexicalRank != 1 {
			t.Fatalf("%s: decoded hit = %+v", name, hit)
		}
		decoded = append(decoded, hit)
	}
	if !equalHits(decoded[0], decoded[1]) {
		t.Fatalf("shapes decode differently: %+v vs %+v", decoded[0], decoded[1])
	}
}
