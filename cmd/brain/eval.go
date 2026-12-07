package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"

	"gopkg.in/yaml.v3"

	"github.com/levapveeskela/lv24-brain/eval"
	"github.com/levapveeskela/lv24-brain/internal/adapters/secrets"
	"github.com/levapveeskela/lv24-brain/internal/bootstrap"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// registerEvalCompletion keeps the shell completion table in step with the
// command without editing completion.go (WB-1.9 scope).
func init() {
	completionTable = append(completionTable, cmdLeaf("eval",
		valueFlag("fixtures"), boolFlag("json"), valueFlag("limit"),
		valueFlag("baseline"), valueFlag("write-baseline"), boolFlag("hybrid"), valueFlag("config"),
		valueFlag("corpus"), valueFlag("tasks"), valueFlag("project")))
}

// jsonEval is the --json payload: the report first, then the optional gate.
// A fixture run names Fixtures; a corpus run names Corpus and Tasks.
type jsonEval struct {
	Fixtures     string           `json:"fixtures,omitempty"`
	Corpus       string           `json:"corpus,omitempty"`
	Tasks        string           `json:"tasks,omitempty"`
	Report       eval.Report      `json:"report"`
	BaselinePath string           `json:"baseline_path,omitempty"`
	Baseline     *eval.Comparison `json:"baseline,omitempty"`
}

// evalFlags are the parsed eval flags.
type evalFlags struct {
	fixtures         string
	fixturesExplicit bool
	corpus           string
	tasks            string
	project          string
	asJSON           bool
	limit            int
	baselinePath     string
	writeBaseline    string
	hybrid           bool
	embeddingsConfig string
}

// corpusRun reports whether the run scores a real corpus.
func (f evalFlags) corpusRun() bool { return f.corpus != "" }

// runEval scores the retrieval fixtures, or a question set against a real
// corpus, and optionally gates against a baseline. A metric regression exits
// 1; a fixture, task file, labelling or setup error also exits 1.
func runEval(args []string, stdout, stderr io.Writer) int {
	flags, code := parseEvalFlags(args, stderr)
	if code != 0 {
		return code
	}
	// An interrupt cancels the run; the temporary directory is removed by
	// the runner's deferred cleanup before the command returns.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	options := eval.RunOptions{Limit: flags.limit, Hybrid: flags.hybrid}
	if flags.embeddingsConfig != "" {
		embedder, block, err := evalEmbedder(ctx, flags.embeddingsConfig)
		if err != nil {
			return evalFailure(stderr, err)
		}
		options.Embedder = embedder
		if flags.corpusRun() {
			// The record text of a real corpus leaves this process: say where
			// before the first request. The key is never printed.
			fmt.Fprintf(stderr, "brain eval: the corpus records and queries are sent to %s (model %s)\n",
				endpointOrigin(block.BaseURL), block.Model)
		}
	}
	report, cleanup, code := runEvalSource(ctx, flags, options, stdout, stderr)
	if code != 0 {
		return code
	}
	code = finishEval(flags, report, stdout, stderr)
	if cleanup != nil {
		// The work directory holds a full-text copy of every indexed record.
		fmt.Fprintf(stderr, "brain eval: %s\n", cleanup.Error())
		return 1
	}
	return code
}

// parseEvalFlags parses and cross-checks the flags; a non-zero code is the
// exit code of a usage error.
func parseEvalFlags(args []string, stderr io.Writer) (evalFlags, int) {
	fs := newFlagSet("eval", stderr)
	var flags evalFlags
	fs.StringVar(&flags.fixtures, "fixtures", "eval/fixtures", "directory of YAML retrieval fixtures")
	fs.StringVar(&flags.corpus, "corpus", "", "existing brain data directory to score read-only (with --tasks)")
	fs.StringVar(&flags.tasks, "tasks", "", "JSON question set for --corpus")
	fs.StringVar(&flags.project, "project", "", "with --corpus: run only the tasks of this project")
	fs.BoolVar(&flags.asJSON, "json", false, "print JSON")
	fs.IntVar(&flags.limit, "limit", 0, "run only the first N tasks in fixture or file order")
	fs.StringVar(&flags.baselinePath, "baseline", "", "baseline JSON to compare against; exit 1 on regression")
	fs.StringVar(&flags.writeBaseline, "write-baseline", "", "write this run as a baseline JSON file")
	fs.BoolVar(&flags.hybrid, "hybrid", false, "also run every task with hybrid search and print the gate verdict")
	fs.StringVar(&flags.embeddingsConfig, "config", "", "with --hybrid: brain.yaml whose embeddings block names the embedder (the gate measurement); without it the built-in hash-v1 runs")
	if err := fs.Parse(args); err != nil {
		return flags, 2
	}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "fixtures" {
			flags.fixturesExplicit = true
		}
	})
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "brain eval: unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return flags, 2
	}
	if message := evalUsageError(flags); message != "" {
		fmt.Fprintf(stderr, "brain eval: %s\n", message)
		return flags, 2
	}
	return flags, 0
}

// evalUsageError returns the first flag conflict, or an empty string.
func evalUsageError(f evalFlags) string {
	baseline := f.baselinePath != "" || f.writeBaseline != ""
	switch {
	case f.limit < 0:
		return "--limit must not be negative"
	case f.baselinePath != "" && f.writeBaseline != "":
		return "--baseline and --write-baseline cannot be combined"
	case f.limit > 0 && baseline:
		return "--limit cannot be combined with a baseline; a baseline must cover every task"
	case f.embeddingsConfig != "" && !f.hybrid:
		return "--config names the embedder of --hybrid; pass --hybrid"
	case (f.corpus == "") != (f.tasks == ""):
		return "--corpus and --tasks come together"
	case f.corpus != "" && f.fixturesExplicit:
		return "--corpus cannot be combined with --fixtures"
	case f.project != "" && f.corpus == "":
		return "--project selects tasks of a --corpus run; pass --corpus and --tasks"
	case f.project != "" && baseline:
		return "--project cannot be combined with a baseline; a baseline must cover every task"
	}
	if f.corpus != "" {
		if err := eval.CheckCorpusLayout(f.corpus); err != nil {
			return "--corpus: " + evalMessage(err)
		}
	}
	return ""
}

// runEvalSource runs the fixtures or the corpus; a non-zero code is the exit
// code of a failure already reported. cleanup is a work directory that could
// not be removed after a successful run: the report is printed, then the
// command exits 1.
func runEvalSource(ctx context.Context, flags evalFlags, options eval.RunOptions, stdout, stderr io.Writer) (report eval.Report, cleanup *eval.CleanupError, code int) {
	if !flags.corpusRun() {
		corpus, err := eval.LoadDir(flags.fixtures)
		if err != nil {
			return eval.Report{}, nil, evalFailure(stderr, err)
		}
		report, err := eval.Run(ctx, corpus, options)
		if err != nil {
			return eval.Report{}, nil, evalFailure(stderr, err)
		}
		return report, nil, 0
	}
	file, err := eval.LoadTasks(flags.tasks)
	if err != nil {
		return eval.Report{}, nil, evalFailure(stderr, err)
	}
	report, err = eval.RunCorpus(ctx, flags.corpus, file, eval.CorpusOptions{RunOptions: options, Project: flags.project})
	if err == nil {
		return report, nil, 0
	}
	if pending, ok := err.(*eval.CleanupError); ok {
		return report, pending, 0
	}
	if errors.Is(err, eval.ErrCorpusLayout) || errors.Is(err, eval.ErrNoProjectTasks) {
		fmt.Fprintf(stderr, "brain eval: %s\n", evalMessage(err))
		return eval.Report{}, nil, 2
	}
	var labels *eval.LabelError
	if errors.As(err, &labels) {
		return eval.Report{}, nil, reportLabelErrors(flags, labels, stdout, stderr)
	}
	return eval.Report{}, nil, evalFailure(stderr, err)
}

// evalMessage is an eval error without the package prefix, which the
// command prefix already says.
func evalMessage(err error) string {
	return strings.TrimPrefix(err.Error(), "eval: ")
}

// evalFailure reports err on stderr and returns exit 1.
func evalFailure(stderr io.Writer, err error) int {
	fmt.Fprintf(stderr, "brain eval: %s\n", evalMessage(err))
	return 1
}

// jsonEvalLabels is the --json payload of a labelling error.
type jsonEvalLabels struct {
	Corpus      string              `json:"corpus"`
	Tasks       string              `json:"tasks"`
	LabelErrors []eval.LabelProblem `json:"label_errors"`
}

// reportLabelErrors lists every stale label on stderr (and, with --json, as
// a JSON envelope on stdout) and returns exit 1.
func reportLabelErrors(flags evalFlags, labels *eval.LabelError, stdout, stderr io.Writer) int {
	for _, problem := range labels.Problems {
		fmt.Fprintf(stderr, "brain eval: labelling error: task %s (project %s): %s id %s is not in the corpus\n",
			problem.Task, problem.Project, problem.Field, problem.ID)
	}
	fmt.Fprintf(stderr, "brain eval: %s\n", evalMessage(labels))
	if flags.asJSON {
		payload := jsonEvalLabels{Corpus: flags.corpus, Tasks: flags.tasks, LabelErrors: labels.Problems}
		if code := writeJSONReport(stdout, stderr, "eval", payload); code != 0 {
			return code
		}
	}
	return 1
}

// finishEval applies the baseline flags and prints the report.
func finishEval(flags evalFlags, report eval.Report, stdout, stderr io.Writer) int {
	var comparison *eval.Comparison
	if flags.baselinePath != "" {
		baseline, loadErr := eval.LoadBaseline(flags.baselinePath)
		if loadErr != nil {
			return evalFailure(stderr, loadErr)
		}
		gate := eval.Compare(report, baseline, eval.DefaultTolerances())
		comparison = &gate
	}
	if flags.writeBaseline != "" {
		if err := eval.SaveBaseline(flags.writeBaseline, report); err != nil {
			return evalFailure(stderr, err)
		}
		// Keep stdout machine-readable under --json.
		fmt.Fprintf(stderr, "brain eval: baseline written: %s\n", flags.writeBaseline)
	}

	if flags.asJSON {
		payload := jsonEval{Report: report}
		if flags.corpusRun() {
			payload.Corpus, payload.Tasks = flags.corpus, flags.tasks
		} else {
			payload.Fixtures = flags.fixtures
		}
		if comparison != nil {
			payload.BaselinePath = flags.baselinePath
			payload.Baseline = comparison
		}
		if code := writeJSONReport(stdout, stderr, "eval", payload); code != 0 {
			return code
		}
		if comparison == nil || comparison.OK {
			return 0
		}
		return evalRegression(stderr, flags.baselinePath, *comparison)
	}

	if flags.corpusRun() {
		printEvalCorpusReport(stdout, report)
	} else {
		printEvalReport(stdout, "fixtures", report)
		if report.Hybrid != nil {
			printEvalHybrid(stdout, report)
		}
	}
	if comparison == nil {
		return 0
	}
	printEvalComparison(stdout, flags.baselinePath, *comparison)
	if !comparison.OK {
		return evalRegression(stderr, flags.baselinePath, *comparison)
	}
	return 0
}

// printEvalReport prints the overall metrics and the category table. source
// names what the records came from: fixtures or corpus.
func printEvalReport(w io.Writer, source string, report eval.Report) {
	metrics := report.Metrics
	fmt.Fprintf(w, "%s: %d records, %d tasks (%d run, top-%d)\n",
		source, report.Records, report.TaskCount, report.TasksRun, report.K)
	fmt.Fprintf(w, "  recall@%d          %.3f\n", report.K, metrics.RecallAt5)
	fmt.Fprintf(w, "  precision@%d       %.3f\n", report.K, metrics.PrecisionAt5)
	fmt.Fprintf(w, "  MRR                %.3f\n", metrics.MRR)
	fmt.Fprintf(w, "  superseded leak    %.3f (%d/%d tasks)\n",
		metrics.SupersededLeakRate, metrics.LeakedTasks, metrics.SupersededTasks)
	fmt.Fprintf(w, "  tokens/answer      %.1f\n", metrics.TokensPerAnswer)
	fmt.Fprintf(w, "  p95 latency        %.2f ms (p50 %.2f ms)\n", metrics.P95LatencyMS, metrics.P50LatencyMS)
	if len(report.Categories) == 0 {
		return
	}
	fmt.Fprintln(w)
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "category\ttasks\trecall@"+fmt.Sprint(report.K)+"\tMRR\tleak\ttokens")
	for _, row := range report.Categories {
		fmt.Fprintf(table, "%s\t%d\t%.3f\t%.3f\t%.3f\t%.1f\n",
			row.Category, row.Tasks, row.Metrics.RecallAt5, row.Metrics.MRR,
			row.Metrics.SupersededLeakRate, row.Metrics.TokensPerAnswer)
	}
	_ = table.Flush()
}

func printEvalComparison(w io.Writer, path string, comparison eval.Comparison) {
	fmt.Fprintf(w, "\nbaseline %s\n", path)
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "metric\tbaseline\tcurrent\tallowed\tstatus")
	for _, check := range comparison.Checks {
		status := "ok"
		if !check.OK {
			status = "REGRESSED"
		}
		fmt.Fprintf(table, "%s\t%.3f\t%.3f\t%.3f\t%s\n",
			check.Metric, check.Baseline, check.Current, check.Allowed, status)
	}
	_ = table.Flush()
	if comparison.FixtureDigestMismatch {
		fmt.Fprintln(w, "warning: baseline was produced from different fixtures")
	}
}

// evalEmbedder builds the embedder named by the embeddings block of a
// brain.yaml and returns the block for the caller's disclosure line. Nothing
// else of that file is read: no data directory, no connection, no other
// setting.
func evalEmbedder(ctx context.Context, path string) (ports.Embedder, config.EmbeddingsConfig, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, config.EmbeddingsConfig{}, fmt.Errorf("read --config: %w", err)
	}
	var document struct {
		Embeddings config.EmbeddingsConfig `yaml:"embeddings"`
	}
	if err := yaml.Unmarshal(raw, &document); err != nil {
		return nil, config.EmbeddingsConfig{}, fmt.Errorf("parse --config: %w", err)
	}
	block := document.Embeddings
	// The block names the endpoint whether or not the sidecar is switched on
	// in that file; base_url and model are required either way.
	block.Enabled = true
	if err := block.Validate(); err != nil {
		return nil, config.EmbeddingsConfig{}, err
	}
	embedder, err := bootstrap.NewEmbedder(ctx, block, secrets.Default())
	if err != nil {
		return nil, config.EmbeddingsConfig{}, err
	}
	return embedder, block, nil
}

// printEvalHybrid prints the lexical and the hybrid column side by side and
// the gate verdict.
func printEvalHybrid(w io.Writer, report eval.Report) {
	lexical, hybrid := report.Metrics, report.Hybrid.Metrics
	label := report.Hybrid.Embedder
	if report.Hybrid.Label != "" {
		label += ", " + report.Hybrid.Label
	}
	fmt.Fprintf(w, "\nhybrid: %s (%d dimensions, %d records embedded)\n", label, report.Hybrid.Dim, report.Hybrid.Embedded)
	if report.Hybrid.Held > 0 {
		fmt.Fprintf(w, "  %d unreviewed records held without a vector (lexical only, as in the product)\n", report.Hybrid.Held)
	}
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "metric\tlexical\thybrid")
	fmt.Fprintf(table, "recall@%d\t%.3f\t%.3f\n", report.K, lexical.RecallAt5, hybrid.RecallAt5)
	fmt.Fprintf(table, "precision@%d\t%.3f\t%.3f\n", report.K, lexical.PrecisionAt5, hybrid.PrecisionAt5)
	fmt.Fprintf(table, "MRR\t%.3f\t%.3f\n", lexical.MRR, hybrid.MRR)
	fmt.Fprintf(table, "superseded leak\t%d/%d\t%d/%d\n", lexical.LeakedTasks, lexical.SupersededTasks, hybrid.LeakedTasks, hybrid.SupersededTasks)
	fmt.Fprintf(table, "tokens/answer\t%.1f\t%.1f\n", lexical.TokensPerAnswer, hybrid.TokensPerAnswer)
	fmt.Fprintf(table, "p95 latency ms\t%.2f\t%.2f\n", lexical.P95LatencyMS, hybrid.P95LatencyMS)
	fmt.Fprintf(table, "  embed p95 ms\t-\t%.2f\n", report.Hybrid.EmbedP95MS)
	fmt.Fprintf(table, "  search p95 ms\t-\t%.2f\n", report.Hybrid.SearchP95MS)
	fmt.Fprintf(table, "fallback tasks\t-\t%d\n", report.Hybrid.FallbackTasks)
	_ = table.Flush()

	gate := report.Hybrid.Gate
	verdict := gate.Verdict()
	scope := "gate measurement"
	if !gate.Measurement {
		scope = "not a gate measurement"
	}
	fmt.Fprintf(w, "\ngate: %s (%s)\n", verdict, scope)
	table = tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "check\tlexical\thybrid\trule\tstatus")
	for _, check := range gate.Checks {
		fmt.Fprintf(table, "%s\t%.3f\t%.3f\t%s\t%s\n", check.Name, check.Lexical, check.Hybrid, check.Rule, check.Status)
	}
	_ = table.Flush()
	fmt.Fprintf(w, "note: %s\n", gate.Note)
}

// evalRegression reports every failed check on stderr and returns exit 1.
func evalRegression(stderr io.Writer, path string, comparison eval.Comparison) int {
	failed := 0
	for _, check := range comparison.Checks {
		if check.OK {
			continue
		}
		failed++
		fmt.Fprintf(stderr, "brain eval: regression %s: baseline %.3f, current %.3f, allowed %.3f\n",
			check.Metric, check.Baseline, check.Current, check.Allowed)
	}
	fmt.Fprintf(stderr, "brain eval: %d metric(s) regressed against %s\n", failed, path)
	return 1
}
