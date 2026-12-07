package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/adapters/embedhttp"
)

// windowServer is a loopback OpenAI-compatible embeddings endpoint that
// answers HTTP 500 to any input above limit runes, as llama.cpp's server does
// for an input above the model's window.
func windowServer(t *testing.T, limit int, refused *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Input []string `json:"input"`
		}
		data, _ := io.ReadAll(r.Body)
		if r.URL.Path != "/v1/embeddings" || json.Unmarshal(data, &req) != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		items := make([]string, len(req.Input))
		for i, text := range req.Input {
			if utf8.RuneCountInString(text) > limit {
				refused.Add(1)
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, `{"error":{"code":500,"message":"input is too large to process"}}`)
				return
			}
			items[i] = fmt.Sprintf(`{"index":%d,"embedding":[%d,1,0,1]}`, i, utf8.RuneCountInString(text)%7+1)
		}
		_, _ = io.WriteString(w, `{"data":[`+strings.Join(items, ",")+`]}`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestRunHybridSurvivesAnEmbedderWithASmallWindow(t *testing.T) {
	// Arrange
	var refused atomic.Int32
	srv := windowServer(t, 600, &refused)
	embedder, err := embedhttp.New(embedhttp.Config{BaseURL: srv.URL + "/v1", Model: "window-test", Dim: 4})
	if err != nil {
		t.Fatal(err)
	}
	corpus := hybridCorpus()
	corpus.Fixtures[0].Records[2].Body = strings.Repeat("gamma desktop theme colors ", 80)

	// Act
	report, err := Run(context.Background(), corpus, RunOptions{Hybrid: true, Embedder: embedder})

	// Assert
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if report.Hybrid == nil || report.Hybrid.Embedded != 3 || refused.Load() == 0 {
		t.Fatalf("hybrid = %+v, refused %d", report.Hybrid, refused.Load())
	}
}
