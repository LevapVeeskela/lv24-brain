package eval

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/adapters/sqliteindex"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// ErrCorpusLayout reports a --corpus directory that is not a brain data
// directory (no projects directory). The CLI maps it to a usage error.
var ErrCorpusLayout = errors.New("eval: not a brain data directory")

// ErrNoProjectTasks reports a --project that matches no task of the file. The
// CLI maps it to a usage error.
var ErrNoProjectTasks = errors.New("eval: no task for this project")

// CleanupError reports a work directory that could not be removed. The work
// directory holds a full-text copy of every indexed record, so the CLI exits
// 1 even when the run itself succeeded; the report is still valid then.
type CleanupError struct {
	Dir string
	Err error
}

func (e *CleanupError) Error() string {
	return fmt.Sprintf("could not remove %s: %v", e.Dir, e.Err)
}

func (e *CleanupError) Unwrap() error { return e.Err }

// removeWorkDir removes the work directory; tests replace it to inject a
// failure.
var removeWorkDir = os.RemoveAll

// ParityTolerance is the allowed recall@5 shortfall of the brain against the
// old tool (spec S8 stage M3).
const ParityTolerance = 0.02

// Parity verdicts.
const (
	ParityPass = "pass"
	ParityFail = "fail"
)

// CorpusOptions controls one corpus run.
type CorpusOptions struct {
	RunOptions
	// Project restricts the run to the tasks of one project; empty runs all.
	Project string
	// TempRoot is the parent of the temporary work directory; empty uses the
	// system temporary directory. Tests point it at a directory they watch.
	TempRoot string
}

// RunFacts are the measured facts of a corpus run.
type RunFacts struct {
	// RecordsIndexed counts the indexed documents of IndexedKinds.
	RecordsIndexed int `json:"records_indexed"`
	// IndexedKinds are the document kinds read from the corpus;
	// ExcludedKinds the live-index kinds that are not.
	IndexedKinds  []string `json:"indexed_kinds"`
	ExcludedKinds []string `json:"excluded_kinds"`
	TasksRun      int      `json:"tasks_run"`
	IndexBuildMS  float64  `json:"index_build_ms"`
	// EmbedMS is the time to embed the corpus into the sidecar (hybrid only).
	EmbedMS float64 `json:"embed_ms"`
}

// Parity compares the brain with the old tool on the tasks that carry
// reference_hit. Like the hybrid gate it is a report, not an exit code.
type Parity struct {
	// Tasks counts the tasks with reference_hit set.
	Tasks int `json:"tasks"`
	// ReferenceRecall is the share of those tasks the old tool answered.
	ReferenceRecall float64       `json:"reference_recall"`
	Tolerance       float64       `json:"tolerance"`
	Lexical         ParityColumn  `json:"lexical"`
	Hybrid          *ParityColumn `json:"hybrid,omitempty"`
}

// ParityColumn is the brain's recall@5 on the reference tasks for one column.
type ParityColumn struct {
	RecallAt5 float64 `json:"recall_at_5"`
	Verdict   string  `json:"verdict"`
}

// LabelProblem is one label that names a record the corpus does not hold.
type LabelProblem struct {
	Task    string `json:"task"`
	Project string `json:"project"`
	// Field is expected or forbidden.
	Field string `json:"field"`
	ID    string `json:"id"`
}

// LabelError lists stale labels. It is a labelling error, not a search miss:
// a task whose expected record is gone would otherwise look like a miss.
type LabelError struct {
	Problems []LabelProblem
}

func (e *LabelError) Error() string {
	return fmt.Sprintf("eval: %d label(s) name records that are not in the corpus", len(e.Problems))
}

// RunCorpus scores a question set against the curated records of an existing
// data directory. The directory is never written: it is opened without
// creating anything, records are read through a read-only view of the
// Markdown store, and the index, the sidecar and every marker live in a
// temporary work directory. The work directory is removed after the index and
// the sidecar are closed, also on error and on a cancelled context. A failed
// removal is a *CleanupError; when the run itself succeeded the report comes
// with it and is valid.
func RunCorpus(ctx context.Context, dataDir string, file TaskFile, opts CorpusOptions) (Report, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if opts.Limit < 0 {
		return Report{}, errors.New("eval: limit must not be negative")
	}
	if err := file.Validate(); err != nil {
		return Report{}, err
	}
	selected, total, err := selectCorpusTasks(file, opts.Project, opts.Limit)
	if err != nil {
		return Report{}, err
	}
	source, err := openCorpus(dataDir)
	if err != nil {
		return Report{}, err
	}
	workDir, err := os.MkdirTemp(opts.TempRoot, "brain-eval-corpus-")
	if err != nil {
		return Report{}, fmt.Errorf("eval: create work dir: %w", err)
	}
	report, runErr := runInWorkDir(ctx, workDir, source, file, selected, total, opts)
	if removeErr := removeWorkDir(workDir); removeErr != nil {
		cleanup := &CleanupError{Dir: workDir, Err: removeErr}
		if runErr != nil {
			return Report{}, errors.Join(runErr, cleanup)
		}
		return report, cleanup
	}
	return report, runErr
}

// runInWorkDir builds the brain in workDir, scores it and closes the index
// and the sidecar before it returns, so the directory can be removed.
func runInWorkDir(ctx context.Context, workDir string, source *fsstore.Store, file TaskFile, selected []taskChoice, total int, opts CorpusOptions) (Report, error) {
	store, sessions, takeaways := corpusDependencies(source)
	brain, err := openEvalBrain(ctx, workDir, app.Dependencies{Store: store, Sessions: sessions, Takeaways: takeaways}, opts.RunOptions)
	if err != nil {
		return Report{}, err
	}
	defer brain.close()
	return scoreCorpus(ctx, brain, file, selected, total, opts)
}

// scoreCorpus indexes the corpus, checks the labels and scores the tasks.
func scoreCorpus(ctx context.Context, brain *evalBrain, file TaskFile, selected []taskChoice, total int, opts CorpusOptions) (Report, error) {
	started := time.Now()
	indexed, err := brain.app.Reindex(ctx, app.IndexOptions{})
	if err != nil {
		return Report{}, fmt.Errorf("eval: index the corpus: %w", err)
	}
	facts := RunFacts{
		RecordsIndexed: indexed.Documents, IndexedKinds: CorpusIndexedKinds, ExcludedKinds: CorpusExcludedKinds,
		TasksRun: len(selected), IndexBuildMS: millisSince(started),
	}
	if err := checkLabels(ctx, brain.index, selected); err != nil {
		return Report{}, err
	}
	embedded, held := 0, 0
	if brain.embedder != nil {
		started = time.Now()
		if embedded, held, err = embedCorpus(ctx, brain.app, true); err != nil {
			return Report{}, err
		}
		facts.EmbedMS = millisSince(started)
	}
	report := Report{
		Version: ReportVersion, FixtureDigest: file.Digest,
		Records: indexed.Documents, TaskCount: total, TasksRun: len(selected), K: K,
		Run: &facts,
	}
	if err := brain.score(ctx, &report, selected, scoreOptions{
		builtin: opts.Embedder == nil, embedded: embedded, gateNote: corpusGateNote,
	}); err != nil {
		return Report{}, err
	}
	if report.Hybrid != nil {
		report.Hybrid.Held = held
	}
	report.Parity = parityOf(report)
	return report, nil
}

// resolveCorpus trims and absolutises a --corpus path once, so the layout
// check and the open see the same directory.
func resolveCorpus(dir string) (string, error) {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		return "", fmt.Errorf("%w: the path is empty", ErrCorpusLayout)
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", fmt.Errorf("%w: resolve %s: %v", ErrCorpusLayout, trimmed, err)
	}
	return abs, nil
}

// CheckCorpusLayout fails with ErrCorpusLayout when dir has no projects
// directory. It only stats; it creates nothing.
func CheckCorpusLayout(dir string) error {
	abs, err := resolveCorpus(dir)
	if err != nil {
		return err
	}
	info, err := os.Stat(filepath.Join(abs, "projects"))
	if err != nil || !info.IsDir() {
		return fmt.Errorf("%w: %s has no projects directory", ErrCorpusLayout, abs)
	}
	return nil
}

// openCorpus opens the store without creating anything: the layout check is
// the open itself, so a projects directory that disappears after an earlier
// check is refused instead of recreated.
func openCorpus(dir string) (*fsstore.Store, error) {
	abs, err := resolveCorpus(dir)
	if err != nil {
		return nil, err
	}
	source, err := fsstore.OpenExisting(abs)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, fmt.Errorf("%w: %s has no projects directory", ErrCorpusLayout, abs)
	}
	if err != nil {
		return nil, fmt.Errorf("eval: open corpus: %w", err)
	}
	return source, nil
}

// selectCorpusTasks applies the project filter, then the limit. total is the
// task count after the project filter.
func selectCorpusTasks(file TaskFile, project string, limit int) ([]taskChoice, int, error) {
	project = strings.TrimSpace(project)
	selected := make([]taskChoice, 0, len(file.Queries))
	total := 0
	for index, query := range file.Queries {
		taskProject := strings.TrimSpace(query.Project)
		if project != "" && taskProject != project {
			continue
		}
		total++
		if limit > 0 && len(selected) == limit {
			continue
		}
		selected = append(selected, taskChoice{Project: taskProject, Task: query.task(index), ReferenceHit: query.ReferenceHit})
	}
	if total == 0 {
		return nil, 0, fmt.Errorf("%w: %q", ErrNoProjectTasks, project)
	}
	return selected, total, nil
}

// checkLabels fails with a LabelError when an expected or forbidden id of a
// selected task is not an indexed record of the task's project.
func checkLabels(ctx context.Context, index *sqliteindex.Index, selected []taskChoice) error {
	ids, err := index.IDs(ctx)
	if err != nil {
		return fmt.Errorf("eval: list indexed ids: %w", err)
	}
	present := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		present[id] = struct{}{}
	}
	var problems []LabelProblem
	check := func(choice taskChoice, field string, values []string) {
		for _, id := range values {
			// Index ids carry the project prefix; labels use the bare id.
			if !labelPresent(present, choice.Project, id) {
				problems = append(problems, LabelProblem{Task: choice.Task.ID, Project: choice.Project, Field: field, ID: id})
			}
		}
	}
	for _, choice := range selected {
		check(choice, "expected", choice.Task.Expected)
		check(choice, "forbidden", choice.Task.Forbidden)
	}
	if len(problems) > 0 {
		return &LabelError{Problems: problems}
	}
	return nil
}

// labelPresent reports whether a label names an indexed document of the
// project. Record ids are indexed as <project>/<id>; a project state is
// indexed as state:<project> and is labelled with that id.
func labelPresent(present map[string]struct{}, project, id string) bool {
	if _, ok := present[project+"/"+id]; ok {
		return true
	}
	if id != "state:"+project {
		return false
	}
	_, ok := present[id]
	return ok
}

// parityOf returns the stage M3 verdict, or nil when no task has
// reference_hit.
func parityOf(report Report) *Parity {
	tasks, answered := 0, 0
	for _, task := range report.Tasks {
		if task.ReferenceHit == nil {
			continue
		}
		tasks++
		if *task.ReferenceHit {
			answered++
		}
	}
	if tasks == 0 {
		return nil
	}
	parity := &Parity{Tasks: tasks, ReferenceRecall: float64(answered) / float64(tasks), Tolerance: ParityTolerance}
	parity.Lexical = parityColumn(report.Tasks, parity.ReferenceRecall)
	if report.Hybrid != nil {
		column := parityColumn(report.Hybrid.Tasks, parity.ReferenceRecall)
		parity.Hybrid = &column
	}
	return parity
}

// parityColumn is recall@5 over the reference tasks of one column.
func parityColumn(results []TaskResult, reference float64) ParityColumn {
	tasks, hits := 0, 0
	for _, result := range results {
		if result.ReferenceHit == nil {
			continue
		}
		tasks++
		if result.FirstExpectedRank > 0 {
			hits++
		}
	}
	column := ParityColumn{Verdict: ParityFail}
	if tasks > 0 {
		column.RecallAt5 = float64(hits) / float64(tasks)
	}
	const epsilon = 1e-12
	if column.RecallAt5+epsilon >= reference-ParityTolerance {
		column.Verdict = ParityPass
	}
	return column
}

func millisSince(started time.Time) float64 {
	return float64(time.Since(started)) / float64(time.Millisecond)
}
