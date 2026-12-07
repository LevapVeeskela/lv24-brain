package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/eval"
	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

const cliCorpusTasks = `{
  "version": 1,
  "queries": [
    {"id": "t-deploy", "project": "alpha", "query": "alpha deploy pipeline", "expected_id": "decision-alpha-deploy", "reference_hit": true},
    {"id": "t-theme", "project": "alpha", "query": "desktop theme colors", "expected_id": "note-alpha-theme", "reference_hit": true},
    {"project": "beta", "query": "quantum flux capacitor", "expected_id": "note-beta-backup", "reference_hit": false}
  ]
}`

// writeCLICorpus writes a two-project data directory through the store API
// and a question set next to it (outside the corpus).
func writeCLICorpus(t *testing.T, tasks string) (corpus, taskFile string) {
	t.Helper()
	ctx := context.Background()
	corpus = t.TempDir()
	store, err := fsstore.New(corpus)
	if err != nil {
		t.Fatal(err)
	}
	created := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, project := range []string{"alpha", "beta"} {
		if err := store.PutProject(ctx, domain.Project{ID: project, Name: project, Kind: domain.ProjectKindOther}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.AppendDecision(ctx, domain.Decision{ID: "decision-alpha-deploy", ProjectID: "alpha",
		Title: "Alpha deploy pipeline", Status: domain.DecisionAccepted, Context: "The alpha deploy pipeline retries twice.", CreatedAt: created}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendNote(ctx, domain.Note{ID: "note-alpha-theme", ProjectID: "alpha",
		Title: "Desktop theme", Body: "The desktop theme colors follow the system.", CreatedAt: created}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendNote(ctx, domain.Note{ID: "note-beta-backup", ProjectID: "beta",
		Title: "Nightly backup rotation", Body: "Backups rotate nightly.", CreatedAt: created}); err != nil {
		t.Fatal(err)
	}
	taskFile = filepath.Join(t.TempDir(), "tasks.json")
	if err := os.WriteFile(taskFile, []byte(tasks), 0o644); err != nil {
		t.Fatal(err)
	}
	return corpus, taskFile
}

func cliTreeDigest(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if entry.IsDir() {
			out[filepath.ToSlash(rel)+"/"] = "dir"
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(raw)
		out[filepath.ToSlash(rel)] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestEvalCorpusPrintsIDsAndNumbersOnly(t *testing.T) {
	// Arrange
	corpus, tasks := writeCLICorpus(t, cliCorpusTasks)

	// Act
	code, stdout, stderr := runForTest(t, "eval", "--corpus", corpus, "--tasks", tasks)

	// Assert
	if code != 0 {
		t.Fatalf("exit code = %d (stderr: %s)", code, stderr)
	}
	for _, want := range []string{"corpus: ", "recall@5", "run: ", "t-deploy", "task-3", "miss", "parity: 3 tasks", "lexical  recall@5 0.667  pass",
		"scope: indexed state, note, decision, attempt, handoff, idea, memo, session, takeaway; not indexed dump, item"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	for _, leak := range []string{"Alpha deploy pipeline", "Desktop theme", "Nightly backup", "retries twice", "rotate nightly"} {
		if strings.Contains(stdout, leak) {
			t.Fatalf("stdout echoes record text %q:\n%s", leak, stdout)
		}
	}
}

func TestEvalCorpusJSONCarriesRunFactsAndParity(t *testing.T) {
	corpus, tasks := writeCLICorpus(t, cliCorpusTasks)
	code, stdout, stderr := runForTest(t, "eval", "--corpus", corpus, "--tasks", tasks, "--json")
	if code != 0 {
		t.Fatalf("exit code = %d (stderr: %s)", code, stderr)
	}
	var envelope struct {
		Data struct {
			Fixtures *string     `json:"fixtures"`
			Corpus   string      `json:"corpus"`
			Report   eval.Report `json:"report"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(stdout), &envelope); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, stdout)
	}
	report := envelope.Data.Report
	if envelope.Data.Fixtures != nil || envelope.Data.Corpus != corpus {
		t.Fatalf("source fields = fixtures %v corpus %q", envelope.Data.Fixtures, envelope.Data.Corpus)
	}
	if report.Run == nil || report.Run.RecordsIndexed != 3 || report.Run.TasksRun != 3 || len(report.Run.IndexedKinds) != 9 {
		t.Fatalf("run = %+v", report.Run)
	}
	if report.Parity == nil || report.Parity.Tasks != 3 || report.Parity.Lexical.Verdict != eval.ParityPass {
		t.Fatalf("parity = %+v", report.Parity)
	}
}

func TestEvalCorpusUsageErrors(t *testing.T) {
	corpus, tasks := writeCLICorpus(t, cliCorpusTasks)
	empty := t.TempDir()
	baseline := filepath.Join(t.TempDir(), "baseline.json")
	cases := [][]string{
		{"eval", "--corpus", corpus},
		{"eval", "--tasks", tasks},
		{"eval", "--corpus", corpus, "--tasks", tasks, "--fixtures", "../../eval/fixtures"},
		{"eval", "--project", "alpha"},
		{"eval", "--corpus", empty, "--tasks", tasks},
		{"eval", "--corpus", corpus, "--tasks", tasks, "--project", "alpha", "--write-baseline", baseline},
		{"eval", "--corpus", corpus, "--tasks", tasks, "--limit", "1", "--baseline", baseline},
		{"eval", "--corpus", corpus, "--tasks", tasks, "--project", "gamma"},
	}
	for _, args := range cases {
		t.Run(strings.Join(args[1:], " "), func(t *testing.T) {
			code, _, stderr := runForTest(t, args...)
			if code != 2 {
				t.Fatalf("exit code = %d, want 2 (stderr: %s)", code, stderr)
			}
		})
	}
	if entries, _ := os.ReadDir(empty); len(entries) != 0 {
		t.Fatal("the layout check created files in the corpus")
	}
}

func TestEvalCorpusLabellingErrorExitsOne(t *testing.T) {
	corpus, tasks := writeCLICorpus(t, `{"version":1,"queries":[
		{"id":"t-gone","project":"alpha","query":"anything","expected_id":"note-alpha-gone"}]}`)
	code, stdout, stderr := runForTest(t, "eval", "--corpus", corpus, "--tasks", tasks)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1 (stderr: %s)", code, stderr)
	}
	if !strings.Contains(stderr, "labelling error: task t-gone (project alpha): expected id note-alpha-gone") || stdout != "" {
		t.Fatalf("stderr = %s stdout = %s", stderr, stdout)
	}
}

func TestEvalCorpusLabellingErrorJSON(t *testing.T) {
	corpus, tasks := writeCLICorpus(t, `{"version":1,"queries":[
		{"id":"t-gone","project":"alpha","query":"anything","expected_id":"note-alpha-gone"}]}`)
	code, stdout, stderr := runForTest(t, "eval", "--corpus", corpus, "--tasks", tasks, "--json")
	if code != 1 {
		t.Fatalf("exit code = %d, want 1 (stderr: %s)", code, stderr)
	}
	var envelope struct {
		Data struct {
			LabelErrors []eval.LabelProblem `json:"label_errors"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(stdout), &envelope); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, stdout)
	}
	want := []eval.LabelProblem{{Task: "t-gone", Project: "alpha", Field: "expected", ID: "note-alpha-gone"}}
	if !reflect.DeepEqual(envelope.Data.LabelErrors, want) {
		t.Fatalf("label errors = %+v", envelope.Data.LabelErrors)
	}
	if strings.Contains(stderr, "eval: eval:") {
		t.Fatalf("doubled prefix: %s", stderr)
	}
}

func TestEvalCorpusTaskFileErrorExitsOne(t *testing.T) {
	corpus, tasks := writeCLICorpus(t, `{"version":1,"queries":[
		{"project":"alpha","query":"q","expected_id":"note-alpha-theme","refrence_hit":true}]}`)
	code, _, stderr := runForTest(t, "eval", "--corpus", corpus, "--tasks", tasks)
	if code != 1 || !strings.Contains(stderr, "refrence_hit") {
		t.Fatalf("exit code = %d (stderr: %s)", code, stderr)
	}
}

func TestEvalCorpusBaselineRoundTrip(t *testing.T) {
	corpus, tasks := writeCLICorpus(t, cliCorpusTasks)
	baseline := filepath.Join(t.TempDir(), "corpus-baseline.json")
	if code, _, stderr := runForTest(t, "eval", "--corpus", corpus, "--tasks", tasks, "--write-baseline", baseline); code != 0 {
		t.Fatalf("write: exit code = %d (stderr: %s)", code, stderr)
	}
	code, stdout, stderr := runForTest(t, "eval", "--corpus", corpus, "--tasks", tasks, "--baseline", baseline)
	if code != 0 || !strings.Contains(stdout, "baseline ") || strings.Contains(stdout, "different fixtures") {
		t.Fatalf("compare: exit code = %d (stderr: %s)\n%s", code, stderr, stdout)
	}
}

// TestEvalCorpusHybridWithLoopbackEmbedder runs the gate measurement against
// an in-test OpenAI-compatible endpoint on loopback.
func TestEvalCorpusHybridWithLoopbackEmbedder(t *testing.T) {
	// Arrange
	hash := eval.NewHashEmbedder(eval.HashEmbedderDim)
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Model string   `json:"model"`
			Input []string `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || !strings.HasSuffix(r.URL.Path, "/embeddings") {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		requests++
		vectors, _ := hash.Embed(r.Context(), request.Input)
		type item struct {
			Embedding []float32 `json:"embedding"`
			Index     int       `json:"index"`
		}
		answer := struct {
			Data []item `json:"data"`
		}{}
		for index, vector := range vectors {
			answer.Data = append(answer.Data, item{Embedding: vector, Index: index})
		}
		_ = json.NewEncoder(w).Encode(answer)
	}))
	defer server.Close()
	corpus, tasks := writeCLICorpus(t, cliCorpusTasks)
	before := cliTreeDigest(t, corpus)
	configPath := filepath.Join(t.TempDir(), "brain.yaml")
	config := "embeddings:\n  base_url: " + server.URL + "/v1\n  model: fake-embed\n"
	if err := os.WriteFile(configPath, []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	code, stdout, stderr := runForTest(t, "eval", "--corpus", corpus, "--tasks", tasks, "--hybrid", "--config", configPath)

	// Assert
	if code != 0 {
		t.Fatalf("exit code = %d (stderr: %s)", code, stderr)
	}
	if !strings.Contains(stderr, "sent to "+server.URL+" (model fake-embed)") || strings.Contains(stderr, "/v1") {
		t.Fatalf("stderr does not name exactly the origin and model: %s", stderr)
	}
	if requests == 0 || !strings.Contains(stdout, "hybrid: fake-embed") || !strings.Contains(stdout, "(gate measurement)") ||
		!strings.Contains(stdout, "hybrid rank") || !strings.Contains(stdout, "  hybrid   recall@5") {
		t.Fatalf("requests %d, stdout:\n%s", requests, stdout)
	}
	if after := cliTreeDigest(t, corpus); !reflect.DeepEqual(before, after) {
		t.Fatal("the hybrid run changed the corpus")
	}
}

func TestEvalCorpusHybridWithoutConfigIsNotAGateMeasurement(t *testing.T) {
	corpus, tasks := writeCLICorpus(t, cliCorpusTasks)
	code, stdout, stderr := runForTest(t, "eval", "--corpus", corpus, "--tasks", tasks, "--hybrid")
	if code != 0 || !strings.Contains(stdout, "(not a gate measurement)") || strings.Contains(stderr, "sent to") {
		t.Fatalf("exit code = %d (stderr: %s)\n%s", code, stderr, stdout)
	}
}

func TestEndpointOriginDropsCredentialsAndPath(t *testing.T) {
	got := endpointOrigin("http://user:hidden@127.0.0.1:8080/v1?key=hidden")
	if got != "http://127.0.0.1:8080" {
		t.Fatalf("origin = %q", got)
	}
}

// evalGoldenMask drops the machine-relative latency lines and the token
// numbers, keeping every ranking-derived number. Tokens vary between runs:
// the fixture records have no updated_at, so the store stamps wall-clock time
// and the recency term can shift a tie across a second boundary
// (docs/eval.md). The gate verdict word is masked too, because the gate has
// a latency check (search p95 under 100 ms) that a slow run fails, for example
// under the race detector; every ranking-derived check keeps its own status
// row. Runs of spaces are collapsed, since the dropped row can be the widest
// of its table.
func evalGoldenMask(output string) string {
	categoryRow := regexp.MustCompile(`^(\S+\s+\d+\s+[\d.]+\s+[\d.]+\s+[\d.]+)\s+[\d.]+$`)
	gateVerdict := regexp.MustCompile(`^gate: (PASS|FAIL)`)
	spaces := regexp.MustCompile(` {2,}`)
	lines := make([]string, 0, 32)
	for _, line := range strings.Split(strings.ReplaceAll(output, "\r\n", "\n"), "\n") {
		if strings.Contains(line, "latency") || strings.Contains(line, "tokens/answer") ||
			strings.Contains(line, "p95 ms") || strings.HasPrefix(line, "search_p95_ms") {
			continue
		}
		if match := categoryRow.FindStringSubmatch(line); match != nil {
			line = match[1]
		}
		line = gateVerdict.ReplaceAllString(line, "gate: *")
		line = spaces.ReplaceAllString(line, "  ")
		lines = append(lines, strings.TrimRight(line, " "))
	}
	return strings.Join(lines, "\n")
}

// TestEvalFixtureOutputUnchanged pins the fixture run's text output to the
// output before the corpus runner shared its code (WP5).
func TestEvalFixtureOutputUnchanged(t *testing.T) {
	golden, err := os.ReadFile(filepath.Join("testdata", "eval-fixtures.golden"))
	if err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := runForTest(t, "eval", "--fixtures", filepath.Join("..", "..", "eval", "fixtures"))
	if code != 0 {
		t.Fatalf("exit code = %d (stderr: %s)", code, stderr)
	}
	if got, want := evalGoldenMask(stdout), evalGoldenMask(string(golden)); got != want {
		t.Fatalf("fixture output changed:\n--- got\n%s\n--- want\n%s", got, want)
	}
}

// TestEvalHybridFixtureOutputUnchanged pins the --hybrid fixture output (both
// columns and the gate) to the output before WP5.
func TestEvalHybridFixtureOutputUnchanged(t *testing.T) {
	golden, err := os.ReadFile(filepath.Join("testdata", "eval-fixtures-hybrid.golden"))
	if err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := runForTest(t, "eval", "--fixtures", filepath.Join("..", "..", "eval", "fixtures"), "--hybrid")
	if code != 0 {
		t.Fatalf("exit code = %d (stderr: %s)", code, stderr)
	}
	if got, want := evalGoldenMask(stdout), evalGoldenMask(string(golden)); got != want {
		t.Fatalf("hybrid fixture output changed:\n--- got\n%s\n--- want\n%s", got, want)
	}
}
