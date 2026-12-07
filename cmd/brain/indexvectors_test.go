package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/daemon"
)

// embeddingsServer is a loopback OpenAI-compatible embeddings endpoint that
// answers dim-3 vectors.
func embeddingsServer(t *testing.T, calls *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var req struct {
			Input []string `json:"input"`
		}
		data, _ := io.ReadAll(r.Body)
		if r.URL.Path != "/v1/embeddings" || json.Unmarshal(data, &req) != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var items []string
		for i := range req.Input {
			items = append(items, fmt.Sprintf(`{"index":%d,"embedding":[%d,1,0]}`, i, i+1))
		}
		_, _ = io.WriteString(w, `{"data":[`+strings.Join(items, ",")+`]}`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func setupVectorsBrain(t *testing.T, embeddings config.EmbeddingsConfig) (cfgPath, dataDir string) {
	t.Helper()
	t.Setenv("BRAIN_CONFIG", "")
	dataDir = filepath.Join(t.TempDir(), "brain")
	cfgPath = filepath.Join(dataDir, "brain.yaml")
	for _, args := range [][]string{
		{"init", "--mode", "local", "--data-dir", dataDir},
		{"project", "set", "demo", "--name", "Demo", "--config", cfgPath},
		{"note", "--project", "demo", "First vector note", "--config", cfgPath},
		{"note", "--project", "demo", "Second vector note", "--config", cfgPath},
	} {
		if code, _, stderr := runForTest(t, args...); code != 0 {
			t.Fatalf("%v: exit %d: %s", args, code, stderr)
		}
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Embeddings = embeddings
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	return cfgPath, dataDir
}

func TestIndexVectorsDisabledMessage(t *testing.T) {
	cfgPath, dataDir := setupVectorsBrain(t, config.EmbeddingsConfig{})

	code, stdout, stderr := runForTest(t, "index", "--vectors", "--config", cfgPath)

	if code != 1 || stdout != "" || !strings.Contains(stderr, "embeddings are disabled") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "index", "vectors.db")); !os.IsNotExist(err) {
		t.Fatalf("sidecar exists: %v", err)
	}
}

func TestIndexVectorsUsageErrors(t *testing.T) {
	cfgPath, _ := setupVectorsBrain(t, config.EmbeddingsConfig{})
	for _, args := range [][]string{
		{"index", "--limit", "3", "--config", cfgPath},
		{"index", "--json", "--config", cfgPath},
		{"index", "--retry-failed", "--config", cfgPath},
		{"index", "--vectors", "--rebuild", "--dry-run", "--config", cfgPath},
		{"index", "--vectors", "--limit", "-1", "--config", cfgPath},
	} {
		if code, _, stderr := runForTest(t, args...); code != 2 {
			t.Errorf("%v: exit %d (%s), want 2", args, code, stderr)
		}
	}
}

func TestIndexVectorsTextAndJSON(t *testing.T) {
	var calls atomic.Int32
	srv := embeddingsServer(t, &calls)
	cfgPath, dataDir := setupVectorsBrain(t, config.EmbeddingsConfig{Enabled: true, BaseURL: srv.URL + "/v1", Model: "test-embed"})

	code, stdout, stderr := runForTest(t, "index", "--vectors", "--dry-run", "--config", cfgPath)
	if code != 0 || !strings.Contains(stdout, "dry run") || calls.Load() != 0 {
		t.Fatalf("dry run exit %d calls %d: %s %s", code, calls.Load(), stdout, stderr)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "index", "vectors.db")); !os.IsNotExist(err) {
		t.Fatalf("dry run created the sidecar: %v", err)
	}

	code, stdout, stderr = runForTest(t, "index", "--vectors", "--config", cfgPath)
	if code != 0 || !strings.Contains(stdout, "embedded: 2") || !strings.Contains(stdout, "space: test-embed dim=3 cosine") ||
		!strings.Contains(stderr, "vectors 2/2") {
		t.Fatalf("text exit %d: %s / %s", code, stdout, stderr)
	}

	code, stdout, stderr = runForTest(t, "index", "--vectors", "--json", "--config", cfgPath)
	if code != 0 {
		t.Fatalf("json exit %d: %s", code, stderr)
	}
	var envelope struct {
		Schema int `json:"schema"`
		Data   struct {
			Space struct {
				Model string `json:"model"`
				Dim   int    `json:"dim"`
			} `json:"space"`
			Scanned    int  `json:"scanned"`
			Already    int  `json:"already"`
			ReEmbedded int  `json:"re_embedded"`
			Remaining  *int `json:"remaining"`
			Held       *int `json:"held"`
			BackingOff *int `json:"backing_off"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(stdout), &envelope); err != nil {
		t.Fatalf("json: %v\n%s", err, stdout)
	}
	if envelope.Schema != 1 || envelope.Data.Scanned != 2 || envelope.Data.Already != 2 || envelope.Data.Space.Dim != 3 ||
		envelope.Data.Remaining == nil || *envelope.Data.Remaining != 0 || envelope.Data.Held == nil ||
		envelope.Data.BackingOff == nil {
		t.Fatalf("json = %+v", envelope)
	}

	code, stdout, stderr = runForTest(t, "index", "--rebuild", "--vectors", "--config", cfgPath)
	if code != 0 || !strings.Contains(stdout, "rebuilt: true") || !strings.Contains(stdout, "already: 2") {
		t.Fatalf("rebuild exit %d: %s / %s", code, stdout, stderr)
	}
}

func TestIndexVectorsProviderDownExitsOne(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	cfgPath, _ := setupVectorsBrain(t, config.EmbeddingsConfig{Enabled: true, BaseURL: url + "/v1", Model: "m", Dim: 3})

	code, stdout, stderr := runForTest(t, "index", "--vectors", "--config", cfgPath)

	if code != 1 || !strings.Contains(stdout, "stopped: unavailable") || !strings.Contains(stderr, "stopped") {
		t.Fatalf("exit %d: %s / %s", code, stdout, stderr)
	}
}

// A run that stops before the active space is known (here: the credential
// is missing) reports remaining as unknown, never as zero.
func TestIndexVectorsRemainingUnknownWhenStoppedEarly(t *testing.T) {
	t.Setenv("BRAIN_SECRET_EMBEDDINGS_API_KEY", "")
	var calls atomic.Int32
	srv := embeddingsServer(t, &calls)
	cfgPath, _ := setupVectorsBrain(t, config.EmbeddingsConfig{Enabled: true, BaseURL: srv.URL + "/v1", Model: "m",
		APIKey: "$keychain"})

	code, stdout, stderr := runForTest(t, "index", "--vectors", "--config", cfgPath)
	if code != 1 || !strings.Contains(stdout, "remaining: unknown") || !strings.Contains(stdout, "stopped: unauthorized") ||
		calls.Load() != 0 {
		t.Fatalf("exit %d calls %d: %s / %s", code, calls.Load(), stdout, stderr)
	}
	_, stdout, _ = runForTest(t, "index", "--vectors", "--json", "--config", cfgPath)
	if strings.Contains(stdout, `"remaining"`) || !strings.Contains(stdout, `"stopped": "unauthorized"`) {
		t.Fatalf("json = %s", stdout)
	}
}

func TestIndexVectorsBusyLock(t *testing.T) {
	var calls atomic.Int32
	srv := embeddingsServer(t, &calls)
	cfgPath, dataDir := setupVectorsBrain(t, config.EmbeddingsConfig{Enabled: true, BaseURL: srv.URL + "/v1", Model: "m"})
	dir, err := daemon.StateDir(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	release, err := daemon.TryLock(filepath.Join(dir, vectorsLockFile))
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	code, _, stderr := runForTest(t, "index", "--vectors", "--config", cfgPath)

	if code != 1 || !strings.Contains(stderr, "another embedding run") || calls.Load() != 0 {
		t.Fatalf("exit %d calls %d: %s", code, calls.Load(), stderr)
	}
}

func TestEmbeddingRunnerForOnlyWhenEnabled(t *testing.T) {
	if embeddingRunnerFor(config.BrainConfig{Mode: config.ModeLocal, DataDir: "x"}, nil) != nil {
		t.Fatal("runner without app")
	}
	cfg := config.BrainConfig{Mode: config.ModeLocal, DataDir: t.TempDir()}
	if embeddingRunnerFor(cfg, nil) != nil {
		t.Fatal("runner while disabled")
	}
}
