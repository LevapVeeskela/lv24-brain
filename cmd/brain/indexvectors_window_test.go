package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
)

// A provider that answers HTTP 500 to a long input (llama.cpp's server with
// a small window) no longer stops the run: the long text is shortened, and
// the summary reports it.
func TestIndexVectorsShortensTextsAProviderRefuses(t *testing.T) {
	// Arrange
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Input []string `json:"input"`
		}
		data, _ := io.ReadAll(r.Body)
		if json.Unmarshal(data, &req) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		items := make([]string, len(req.Input))
		for i, text := range req.Input {
			if utf8.RuneCountInString(text) > 600 {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			items[i] = fmt.Sprintf(`{"index":%d,"embedding":[%d,1,0]}`, i, i+1)
		}
		_, _ = io.WriteString(w, `{"data":[`+strings.Join(items, ",")+`]}`)
	}))
	t.Cleanup(srv.Close)
	cfgPath, _ := setupVectorsBrain(t, config.EmbeddingsConfig{Enabled: true, BaseURL: srv.URL + "/v1", Model: "m", Dim: 3})
	body := strings.Repeat("long body words ", 200)
	if code, _, stderr := runForTest(t, "note", "--project", "demo", "--title", "Long vector note", "--body", body,
		"--config", cfgPath); code != 0 {
		t.Fatalf("note: exit %d: %s", code, stderr)
	}

	// Act
	code, stdout, stderr := runForTest(t, "index", "--vectors", "--config", cfgPath)

	// Assert
	if code != 0 || !strings.Contains(stdout, "embedded: 3") || !strings.Contains(stdout, "shortened: 1") ||
		strings.Contains(stdout, "stopped") {
		t.Fatalf("exit %d: %s / %s", code, stdout, stderr)
	}
}

func TestIndexVectorsSummaryShowsShortenedOnlyAboveZero(t *testing.T) {
	var zero, two strings.Builder
	printIndexVectors(&zero, app.IndexVectorsResult{})
	printIndexVectors(&two, app.IndexVectorsResult{Shortened: 2})
	if strings.Contains(zero.String(), "shortened") || !strings.Contains(two.String(), "shortened: 2\n") {
		t.Fatalf("summaries = %q / %q", zero.String(), two.String())
	}
	data, err := json.Marshal(jsonIndexVectors(app.IndexVectorsResult{}))
	if err != nil || !strings.Contains(string(data), `"shortened":0`) {
		t.Fatalf("json = %s, %v", data, err)
	}
}
