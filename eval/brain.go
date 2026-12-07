package eval

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/levapveeskela/lv24-brain/internal/adapters/sqliteindex"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// evalBrain is the brain both runs score: the records come from store, while
// the index, the sidecar and every marker live in workDir. The fixture run
// and the corpus run differ only in the store they hand in.
type evalBrain struct {
	app      *app.App
	index    *sqliteindex.Index
	vectors  ports.VectorIndex
	embedder *timedEmbedder
}

// openEvalBrain opens the index in workDir and, for a hybrid run, the sidecar
// and the embedder. workDir is also the app data dir, so the dirty marker and
// the repair bookkeeping never reach the store's directory. records carries
// the record sources (Store, and optionally Sessions and Takeaways); index
// and vectors are set here.
func openEvalBrain(ctx context.Context, workDir string, records app.Dependencies, opts RunOptions) (*evalBrain, error) {
	index, err := sqliteindex.Open(filepath.Join(workDir, "index", "brain.db"))
	if err != nil {
		return nil, fmt.Errorf("eval: open index: %w", err)
	}
	cfg := config.Default()
	cfg.Mode = config.ModeLocal
	cfg.DataDir = workDir
	deps := records
	deps.Index = index
	brain := &evalBrain{index: index}
	if opts.Hybrid {
		brain.embedder, err = wireHybrid(ctx, &cfg, &deps, workDir, opts.Embedder)
		if err != nil {
			_ = index.Close()
			return nil, err
		}
		brain.vectors = deps.Vectors.Store
	}
	brain.app = app.New(cfg, deps)
	return brain, nil
}

// close releases the sidecar and the index so the work directory can be
// removed (Windows keeps open files). It is safe to call twice.
func (b *evalBrain) close() {
	if b.vectors != nil {
		_ = b.vectors.Close()
		b.vectors = nil
	}
	if b.index != nil {
		_ = b.index.Close()
		b.index = nil
	}
}

// scoreOptions names what the shared scoring needs beyond the tasks.
type scoreOptions struct {
	// builtin marks the hash-v1 embedder: not a gate measurement.
	builtin bool
	// embedded is the number of records in the sidecar.
	embedded int
	// gateNote is the scope statement printed with the gate verdict.
	gateNote string
}

// score runs every selected task lexical and, with a sidecar, hybrid, and
// fills the metrics, the categories and the hybrid column of report.
func (b *evalBrain) score(ctx context.Context, report *Report, selected []taskChoice, opts scoreOptions) error {
	// One warm-up query keeps the first measured task from paying the SQLite
	// page-cache cost alone.
	if len(selected) > 0 {
		_, _, _ = b.app.SearchWithNotice(ctx, app.SearchOptions{
			Text: selected[0].Task.Query, ProjectID: selected[0].Project, Limit: K, Hybrid: app.SearchHybridOff,
		})
	}
	report.Tasks = make([]TaskResult, 0, len(selected))
	for _, choice := range selected {
		result, err := runTask(ctx, b.app, choice, app.SearchHybridOff, nil)
		if err != nil {
			return err
		}
		report.Tasks = append(report.Tasks, result)
	}
	report.Metrics = summarize(report.Tasks)
	report.Categories = categorize(report.Tasks)
	if b.embedder == nil {
		return nil
	}
	column, err := runHybridColumn(ctx, b.app, selected, b.embedder, opts.embedded, opts.builtin)
	if err != nil {
		return err
	}
	column.Gate = evaluateGate(*report, column, opts.gateNote)
	report.Hybrid = &column
	return nil
}
