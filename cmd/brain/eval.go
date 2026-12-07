package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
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
		valueFlag("baseline"), valueFlag("write-baseline"), boolFlag("hybrid"), valueFlag("config")))
}

// jsonEval is the --json payload: the report first, then the optional gate.
type jsonEval struct {
	Fixtures     string           `json:"fixtures"`
	Report       eval.Report      `json:"report"`
	BaselinePath string           `json:"baseline_path,omitempty"`
	Baseline     *eval.Comparison `json:"baseline,omitempty"`
}

// runEval scores the retrieval fixtures and optionally gates against a
// baseline. A metric regression exits 1; a fixture or setup error also exits 1.
func runEval(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("eval", stderr)
	fixtures := fs.String("fixtures", "eval/fixtures", "directory of YAML retrieval fixtures")
	asJSON := fs.Bool("json", false, "print JSON")
	limit := fs.Int("limit", 0, "run only the first N tasks in fixture order")
	baselinePath := fs.String("baseline", "", "baseline JSON to compare against; exit 1 on regression")
	writeBaseline := fs.String("write-baseline", "", "write this run as a baseline JSON file")
	hybrid := fs.Bool("hybrid", false, "also run every task with hybrid search and print the gate verdict")
	embeddingsConfig := fs.String("config", "", "with --hybrid: brain.yaml whose embeddings block names the embedder (the gate measurement); without it the built-in hash-v1 runs")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "brain eval: unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return 2
	}
	if *limit < 0 {
		fmt.Fprintln(stderr, "brain eval: --limit must not be negative")
		return 2
	}
	if *baselinePath != "" && *writeBaseline != "" {
		fmt.Fprintln(stderr, "brain eval: --baseline and --write-baseline cannot be combined")
		return 2
	}
	if *limit > 0 && (*baselinePath != "" || *writeBaseline != "") {
		fmt.Fprintln(stderr, "brain eval: --limit cannot be combined with a baseline; a baseline must cover every task")
		return 2
	}
	if *embeddingsConfig != "" && !*hybrid {
		fmt.Fprintln(stderr, "brain eval: --config names the embedder of --hybrid; pass --hybrid")
		return 2
	}
	options := eval.RunOptions{Limit: *limit, Hybrid: *hybrid}
	if *embeddingsConfig != "" {
		embedder, err := evalEmbedder(context.Background(), *embeddingsConfig)
		if err != nil {
			return reportError(stderr, "eval", err)
		}
		options.Embedder = embedder
	}

	corpus, err := eval.LoadDir(*fixtures)
	if err != nil {
		return reportError(stderr, "eval", err)
	}
	report, err := eval.Run(context.Background(), corpus, options)
	if err != nil {
		return reportError(stderr, "eval", err)
	}

	var comparison *eval.Comparison
	if *baselinePath != "" {
		baseline, loadErr := eval.LoadBaseline(*baselinePath)
		if loadErr != nil {
			return reportError(stderr, "eval", loadErr)
		}
		gate := eval.Compare(report, baseline, eval.DefaultTolerances())
		comparison = &gate
	}
	if *writeBaseline != "" {
		if err := eval.SaveBaseline(*writeBaseline, report); err != nil {
			return reportError(stderr, "eval", err)
		}
		// Keep stdout machine-readable under --json.
		fmt.Fprintf(stderr, "brain eval: baseline written: %s\n", *writeBaseline)
	}

	if *asJSON {
		payload := jsonEval{Fixtures: *fixtures, Report: report}
		if comparison != nil {
			payload.BaselinePath = *baselinePath
			payload.Baseline = comparison
		}
		if code := writeJSONReport(stdout, stderr, "eval", payload); code != 0 {
			return code
		}
		if comparison == nil || comparison.OK {
			return 0
		}
		return evalRegression(stderr, *baselinePath, *comparison)
	}

	printEvalReport(stdout, report)
	if report.Hybrid != nil {
		printEvalHybrid(stdout, report)
	}
	if comparison == nil {
		return 0
	}
	printEvalComparison(stdout, *baselinePath, *comparison)
	if !comparison.OK {
		return evalRegression(stderr, *baselinePath, *comparison)
	}
	return 0
}

func printEvalReport(w io.Writer, report eval.Report) {
	metrics := report.Metrics
	fmt.Fprintf(w, "fixtures: %d records, %d tasks (%d run, top-%d)\n",
		report.Records, report.TaskCount, report.TasksRun, report.K)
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
// brain.yaml. Nothing else of that file is read: no data directory, no
// connection, no other setting.
func evalEmbedder(ctx context.Context, path string) (ports.Embedder, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read --config: %w", err)
	}
	var document struct {
		Embeddings config.EmbeddingsConfig `yaml:"embeddings"`
	}
	if err := yaml.Unmarshal(raw, &document); err != nil {
		return nil, fmt.Errorf("parse --config: %w", err)
	}
	block := document.Embeddings
	// The block names the endpoint whether or not the sidecar is switched on
	// in that file; base_url and model are required either way.
	block.Enabled = true
	if err := block.Validate(); err != nil {
		return nil, err
	}
	return bootstrap.NewEmbedder(ctx, block, secrets.Default())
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
