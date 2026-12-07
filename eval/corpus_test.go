package eval

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// syntheticTasks is a question set over syntheticCorpus: task 5 is a known
// miss, task 2 has no id, task 1 forbids the superseded decision.
const syntheticTasks = `{
  "version": 1,
  "source": "synthetic corpus",
  "queries": [
    {"id": "t-deploy", "project": "alpha", "query": "alpha deploy pipeline", "expected_id": "decision-alpha-deploy",
     "forbidden_ids": ["decision-alpha-cron"], "category": "identifier", "reference_hit": true, "note": "current decision"},
    {"project": "alpha", "query": "desktop theme colors", "expected_ids": ["note-alpha-theme"], "reference_hit": true},
    {"id": "t-cache", "project": "alpha", "query": "sqlite cache warmup", "expected_id": "attempt-alpha-cache", "reference_hit": false},
    {"id": "t-index", "project": "beta", "query": "index tuning", "expected_id": "decision-beta-index"},
    {"id": "t-miss", "project": "beta", "query": "quantum flux capacitor", "expected_id": "note-beta-backup", "reference_hit": true}
  ]
}`

// syntheticCorpus writes a two-project data directory through the store API.
func syntheticCorpus(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	store, err := fsstore.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	records := map[string][]Record{
		"alpha": {
			{ID: "decision-alpha-deploy", Kind: KindDecision, Title: "Alpha deploy pipeline", CreatedAt: "2026-02-01T00:00:00Z",
				Context: "The alpha deploy pipeline retries twice.", Supersedes: "decision-alpha-cron"},
			{ID: "decision-alpha-cron", Kind: KindDecision, Title: "Alpha deploy pipeline by cron", CreatedAt: "2026-01-01T00:00:00Z",
				Context: "The alpha deploy pipeline runs from cron.", ValidTo: "2026-02-01T00:00:00Z", SupersededBy: "decision-alpha-deploy"},
			{ID: "note-alpha-theme", Kind: KindNote, Title: "Desktop theme", CreatedAt: "2026-01-03T00:00:00Z", Body: "The desktop theme colors follow the system."},
			{ID: "attempt-alpha-cache", Kind: KindAttempt, Title: "Cache warmup", CreatedAt: "2026-01-04T00:00:00Z",
				Hypothesis: "A sqlite cache warmup speeds the first query.", Result: "No gain.", Reason: "The page cache is already warm."},
		},
		"beta": {
			{ID: "decision-beta-index", Kind: KindDecision, Title: "Beta index tuning", CreatedAt: "2026-01-05T00:00:00Z", Context: "Index tuning for beta."},
			{ID: "note-beta-backup", Kind: KindNote, Title: "Nightly backup rotation", CreatedAt: "2026-01-06T00:00:00Z", Body: "Backups rotate nightly."},
		},
	}
	for _, project := range []string{"alpha", "beta"} {
		if err := store.PutProject(ctx, domain.Project{ID: project, Name: project, Kind: domain.ProjectKindOther}); err != nil {
			t.Fatal(err)
		}
		for _, record := range records[project] {
			if err := appendRecord(ctx, store, project, record); err != nil {
				t.Fatal(err)
			}
		}
	}
	return dir
}

func mustTasks(t *testing.T, raw string) TaskFile {
	t.Helper()
	file, err := ParseTasks([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return file
}

// treeDigest maps every directory and file under root to a digest of its
// content (directories map to a marker), so a created, removed, renamed or
// changed entry shows as a difference.
func treeDigest(t *testing.T, root string) map[string]string {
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

func requireEmptyDir(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("work directory left behind: %v", entries[0].Name())
	}
}

func approx(t *testing.T, name string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-9 {
		t.Fatalf("%s = %v, want %v", name, got, want)
	}
}

func TestParseTasksAcceptsTheRealQueriesFormat(t *testing.T) {
	// Arrange
	raw := `{"version":1,"source":"s","queries":[{"project":"p","query":"q","expected_id":"note-a","note":"why"}]}`

	// Act
	file, err := ParseTasks([]byte(raw))

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	task := file.Queries[0].task(0)
	if task.ID != "task-1" || !reflect.DeepEqual(task.Expected, []string{"note-a"}) || task.CategoryName() != DefaultCategory {
		t.Fatalf("task = %+v", task)
	}
	if file.Digest == "" {
		t.Fatal("digest is empty")
	}
}

// TestCommittedRealQueriesLoad keeps eval/realqueries.json loadable by the
// corpus runner without a data directory.
func TestCommittedRealQueriesLoad(t *testing.T) {
	file, err := LoadTasks("realqueries.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(file.Queries) != 30 {
		t.Fatalf("queries = %d, want 30", len(file.Queries))
	}
}

func TestParseTasksMergesExpectedAndReadsNewFields(t *testing.T) {
	file := mustTasks(t, `{"version":1,"queries":[{"id":"a","project":"p","query":"q","expected_id":"note-a",
		"expected_ids":["note-b","note-a"],"forbidden_ids":["note-c"],"category":"paraphrase","reference_hit":false}]}`)
	query := file.Queries[0]
	if !reflect.DeepEqual(query.Expected(), []string{"note-a", "note-b"}) || !reflect.DeepEqual(query.Forbidden(), []string{"note-c"}) {
		t.Fatalf("expected %v forbidden %v", query.Expected(), query.Forbidden())
	}
	if query.ReferenceHit == nil || *query.ReferenceHit || query.Category != "paraphrase" {
		t.Fatalf("query = %+v", query)
	}
}

func TestParseTasksRejectsBadFiles(t *testing.T) {
	cases := map[string]string{
		"unknown key":       `{"version":1,"queries":[{"project":"p","query":"q","expected_id":"a","expectd_ids":["b"]}]}`,
		"version":           `{"version":2,"queries":[{"project":"p","query":"q","expected_id":"a"}]}`,
		"no expected":       `{"version":1,"queries":[{"project":"p","query":"q"}]}`,
		"no project":        `{"version":1,"queries":[{"query":"q","expected_id":"a"}]}`,
		"duplicate id":      `{"version":1,"queries":[{"id":"x","project":"p","query":"q","expected_id":"a"},{"id":"x","project":"p","query":"r","expected_id":"a"}]}`,
		"expected=forbid":   `{"version":1,"queries":[{"project":"p","query":"q","expected_id":"a","forbidden_ids":["a"]}]}`,
		"two documents":     `{"version":1,"queries":[{"project":"p","query":"q","expected_id":"a"}]} {}`,
		"no queries":        `{"version":1,"queries":[]}`,
		"unknown top-level": `{"version":1,"queries":[{"project":"p","query":"q","expected_id":"a"}],"extra":1}`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseTasks([]byte(raw)); err == nil {
				t.Fatal("ParseTasks accepted the file")
			}
		})
	}
}

func TestRunCorpusLexicalMetrics(t *testing.T) {
	// Arrange
	dir := syntheticCorpus(t)
	file := mustTasks(t, syntheticTasks)

	// Act
	report, err := RunCorpus(context.Background(), dir, file, CorpusOptions{TempRoot: t.TempDir()})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	ranks := make([]int, 0, len(report.Tasks))
	for _, task := range report.Tasks {
		ranks = append(ranks, task.FirstExpectedRank)
	}
	if !reflect.DeepEqual(ranks, []int{1, 1, 1, 1, 0}) {
		t.Fatalf("ranks = %v", ranks)
	}
	if report.Tasks[1].ID != "task-2" || report.TaskCount != 5 || report.TasksRun != 5 || report.Records != 6 {
		t.Fatalf("report = %+v", report)
	}
	approx(t, "recall@5", report.Metrics.RecallAt5, 0.8)
	approx(t, "precision@5", report.Metrics.PrecisionAt5, 0.16)
	approx(t, "mrr", report.Metrics.MRR, 0.8)
	if report.Metrics.SupersededTasks != 1 || report.Metrics.LeakedTasks != 0 {
		t.Fatalf("leak = %d/%d", report.Metrics.LeakedTasks, report.Metrics.SupersededTasks)
	}
	if len(report.Categories) != 2 || report.Categories[0].Category != "identifier" || report.Categories[1].Tasks != 4 {
		t.Fatalf("categories = %+v", report.Categories)
	}
	if report.Run == nil || report.Run.RecordsIndexed != 6 || report.Run.TasksRun != 5 || report.Hybrid != nil {
		t.Fatalf("run = %+v hybrid = %v", report.Run, report.Hybrid)
	}
	if report.FixtureDigest != file.Digest {
		t.Fatal("the report does not carry the task file digest")
	}
}

func TestRunCorpusProjectFilterAndLimit(t *testing.T) {
	dir := syntheticCorpus(t)
	file := mustTasks(t, syntheticTasks)

	beta, err := RunCorpus(context.Background(), dir, file, CorpusOptions{Project: "beta"})
	if err != nil {
		t.Fatal(err)
	}
	if beta.TaskCount != 2 || beta.TasksRun != 2 || beta.Tasks[0].ID != "t-index" {
		t.Fatalf("beta = %d/%d %v", beta.TasksRun, beta.TaskCount, beta.Tasks)
	}
	approx(t, "beta recall@5", beta.Metrics.RecallAt5, 0.5)

	limited, err := RunCorpus(context.Background(), dir, file, CorpusOptions{RunOptions: RunOptions{Limit: 2}})
	if err != nil {
		t.Fatal(err)
	}
	if limited.TaskCount != 5 || limited.TasksRun != 2 || limited.Tasks[1].ID != "task-2" {
		t.Fatalf("limited = %d/%d", limited.TasksRun, limited.TaskCount)
	}

	if _, err := RunCorpus(context.Background(), dir, file, CorpusOptions{Project: "gamma"}); !errors.Is(err, ErrNoProjectTasks) {
		t.Fatal("a project without tasks was accepted")
	}
}

func TestRunCorpusParityVerdict(t *testing.T) {
	dir := syntheticCorpus(t)

	// Reference tasks 1, 2, 3, 5: the old tool answered 3 of 4, the brain
	// answers 1, 2 and 3: 0.75 against 0.75.
	pass, err := RunCorpus(context.Background(), dir, mustTasks(t, syntheticTasks), CorpusOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if pass.Parity == nil || pass.Parity.Tasks != 4 || pass.Parity.Lexical.Verdict != ParityPass {
		t.Fatalf("parity = %+v", pass.Parity)
	}
	approx(t, "reference recall", pass.Parity.ReferenceRecall, 0.75)
	approx(t, "brain recall", pass.Parity.Lexical.RecallAt5, 0.75)

	failing := mustTasks(t, `{"version":1,"queries":[
		{"project":"beta","query":"quantum flux capacitor","expected_id":"note-beta-backup","reference_hit":true},
		{"project":"beta","query":"index tuning","expected_id":"decision-beta-index"}]}`)
	fail, err := RunCorpus(context.Background(), dir, failing, CorpusOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if fail.Parity == nil || fail.Parity.Tasks != 1 || fail.Parity.Lexical.Verdict != ParityFail || fail.Parity.ReferenceRecall != 1 {
		t.Fatalf("parity = %+v", fail.Parity)
	}

	none, err := RunCorpus(context.Background(), dir, failing, CorpusOptions{Project: "beta", RunOptions: RunOptions{Limit: 1}})
	if err != nil || none.Parity == nil {
		t.Fatalf("parity on the first task = %+v, err %v", none.Parity, err)
	}
	plain := mustTasks(t, `{"version":1,"queries":[{"project":"beta","query":"index tuning","expected_id":"decision-beta-index"}]}`)
	if report, err := RunCorpus(context.Background(), dir, plain, CorpusOptions{}); err != nil || report.Parity != nil {
		t.Fatalf("parity without reference_hit = %+v, err %v", report.Parity, err)
	}
}

func TestRunCorpusHybridAddsColumnAndGate(t *testing.T) {
	dir := syntheticCorpus(t)
	report, err := RunCorpus(context.Background(), dir, mustTasks(t, syntheticTasks),
		CorpusOptions{RunOptions: RunOptions{Hybrid: true}})
	if err != nil {
		t.Fatal(err)
	}
	if report.Hybrid == nil || report.Hybrid.Embedder != HashEmbedderModel || report.Hybrid.GateMeasurement {
		t.Fatalf("hybrid = %+v", report.Hybrid)
	}
	if report.Hybrid.Embedded != 6 || len(report.Hybrid.Tasks) != 5 || len(report.Hybrid.Gate.Checks) != 6 {
		t.Fatalf("hybrid column = embedded %d tasks %d checks %d", report.Hybrid.Embedded, len(report.Hybrid.Tasks), len(report.Hybrid.Gate.Checks))
	}
	if report.Hybrid.Gate.Note != corpusGateNote || report.Parity == nil || report.Parity.Hybrid == nil {
		t.Fatalf("gate note %q parity %+v", report.Hybrid.Gate.Note, report.Parity)
	}
}

func TestRunCorpusNeverWritesTheCorpus(t *testing.T) {
	for _, hybrid := range []bool{false, true} {
		t.Run(map[bool]string{false: "lexical", true: "hybrid"}[hybrid], func(t *testing.T) {
			// Arrange
			dir := syntheticCorpus(t)
			before := treeDigest(t, dir)

			// Act
			_, err := RunCorpus(context.Background(), dir, mustTasks(t, syntheticTasks),
				CorpusOptions{RunOptions: RunOptions{Hybrid: hybrid}})

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if after := treeDigest(t, dir); !reflect.DeepEqual(before, after) {
				t.Fatalf("the corpus changed:\nbefore %v\nafter  %v", before, after)
			}
		})
	}
}

func TestRunCorpusReportsStaleLabels(t *testing.T) {
	dir := syntheticCorpus(t)
	root := t.TempDir()
	file := mustTasks(t, `{"version":1,"queries":[
		{"id":"ok","project":"alpha","query":"alpha deploy","expected_id":"decision-alpha-deploy"},
		{"id":"stale","project":"alpha","query":"anything","expected_id":"note-gone","forbidden_ids":["decision-beta-index"]}]}`)

	_, err := RunCorpus(context.Background(), dir, file, CorpusOptions{TempRoot: root})

	var labels *LabelError
	if !errors.As(err, &labels) {
		t.Fatalf("err = %v, want a LabelError", err)
	}
	want := []LabelProblem{
		{Task: "stale", Project: "alpha", Field: "expected", ID: "note-gone"},
		{Task: "stale", Project: "alpha", Field: "forbidden", ID: "decision-beta-index"},
	}
	if !reflect.DeepEqual(labels.Problems, want) {
		t.Fatalf("problems = %+v", labels.Problems)
	}
	requireEmptyDir(t, root)
}

func TestRunCorpusRemovesTheWorkDirectory(t *testing.T) {
	dir := syntheticCorpus(t)
	root := t.TempDir()
	if _, err := RunCorpus(context.Background(), dir, mustTasks(t, syntheticTasks),
		CorpusOptions{TempRoot: root, RunOptions: RunOptions{Hybrid: true}}); err != nil {
		t.Fatal(err)
	}
	requireEmptyDir(t, root)
}

// cancellingEmbedder cancels the run on its first Embed call.
type cancellingEmbedder struct {
	ports.Embedder
	cancel context.CancelFunc
}

func (c cancellingEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	c.cancel()
	return nil, context.Canceled
}

func TestRunCorpusRemovesTheWorkDirectoryOnCancel(t *testing.T) {
	dir := syntheticCorpus(t)
	root := t.TempDir()
	before := treeDigest(t, dir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	embedder := cancellingEmbedder{Embedder: NewHashEmbedder(HashEmbedderDim), cancel: cancel}

	_, err := RunCorpus(ctx, dir, mustTasks(t, syntheticTasks),
		CorpusOptions{TempRoot: root, RunOptions: RunOptions{Hybrid: true, Embedder: embedder}})

	if err == nil {
		t.Fatal("a cancelled run succeeded")
	}
	requireEmptyDir(t, root)
	if after := treeDigest(t, dir); !reflect.DeepEqual(before, after) {
		t.Fatal("a cancelled run changed the corpus")
	}
}

func TestRunCorpusRefusesADirectoryWithoutProjects(t *testing.T) {
	dir := t.TempDir()
	_, err := RunCorpus(context.Background(), dir, mustTasks(t, syntheticTasks), CorpusOptions{})
	if !errors.Is(err, ErrCorpusLayout) {
		t.Fatalf("err = %v, want ErrCorpusLayout", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatal("the layout check created files")
	}
}
