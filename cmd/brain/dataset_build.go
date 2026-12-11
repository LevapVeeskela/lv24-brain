package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/datasetdir"
	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/app/dataset"
	"github.com/levapveeskela/lv24-brain/internal/app/dataset/recipes"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/scrub"
	"github.com/levapveeskela/lv24-brain/internal/version"
)

// datasetConsentBasis names the local consent setting in the manifest.
const datasetConsentBasis = "project-registry"

// Recipe names that take recipe-specific flags.
const (
	recipeRetrievalTriplets   = "retrieval-triplets"
	recipeSessionTrajectories = "session-trajectories"
)

// datasetUsageError marks a build flag error found after parsing: exit 2.
type datasetUsageError struct{ err error }

func (e *datasetUsageError) Error() string { return e.err.Error() }
func (e *datasetUsageError) Unwrap() error { return e.err }

// datasetBuildFlags are the parsed flags of `dataset build`.
type datasetBuildFlags struct {
	recipe, out, format, queries string
	since, until                 string
	projects, kinds              []string
	minTrust, harness, model     string
	includeUnreviewed            bool
	includeProposed              bool
	seed                         int64
	validationPercent            int
	strict, keepRejected, dryRun bool
	includeFailed                bool
	maxExamples                  int
	maxBytes                     int64
	asJSON                       bool
	cfgPath                      string
	cfgSet                       bool
	// Server mode only (S6 §8): the job scope, the access reason, return
	// after queueing, and whether --strict was given at all.
	scope, reason string
	detach        bool
	strictSet     bool
}

// datasetBuildReport is the --json payload of `dataset build`.
type datasetBuildReport struct {
	DryRun bool   `json:"dryRun"`
	Out    string `json:"out,omitempty"`
	// ExcludedProjects are the registered projects left out because their
	// registry entry is not dataset: allow (only when no --project is given).
	ExcludedProjects []string         `json:"excludedProjects"`
	Manifest         dataset.Manifest `json:"manifest"`
	Scrub            scrub.Report     `json:"scrub"`
}

func parseDatasetBuildFlags(args []string, stderr io.Writer) (datasetBuildFlags, int) {
	var f datasetBuildFlags
	fs := newFlagSet("dataset build", stderr)
	fs.StringVar(&f.recipe, "recipe", "", "recipe name (see brain dataset recipes)")
	fs.StringVar(&f.out, "out", "", "output directory, outside the data directory (optional with --dry-run)")
	fs.Func("project", "project id or alias (repeatable; default: every project with dataset: allow)", func(v string) error {
		if strings.TrimSpace(v) == "" {
			return errors.New("must not be empty")
		}
		f.projects = append(f.projects, strings.TrimSpace(v))
		return nil
	})
	fs.StringVar(&f.since, "since", "", "only records from this time on (RFC 3339, YYYY-MM-DD, or a window such as 30d)")
	fs.StringVar(&f.until, "until", "", "only records before this time (RFC 3339 or YYYY-MM-DD)")
	fs.Func("kinds", "record kinds, comma separated or repeated ("+strings.Join(domain.DatasetKinds(), ", ")+")", func(v string) error {
		for _, k := range strings.Split(v, ",") {
			if k = strings.TrimSpace(k); k != "" {
				f.kinds = append(f.kinds, k)
			}
		}
		return nil
	})
	fs.StringVar(&f.minTrust, "min-trust", "", "drop records below this trust: verified, stated or inferred")
	fs.StringVar(&f.harness, "harness", "", "only records written by this harness")
	fs.StringVar(&f.model, "model", "", "only records written in sessions of this model")
	fs.BoolVar(&f.includeUnreviewed, "include-unreviewed", false, "admit accepted material nobody reviewed")
	fs.BoolVar(&f.includeProposed, "include-proposed", false, "admit proposed decisions and takeaways")
	fs.StringVar(&f.format, "format", "", "output format: chat, alpaca, sharegpt, dpo or triplets (default: the recipe's first)")
	fs.Int64Var(&f.seed, "seed", 0, "split and id seed")
	fs.IntVar(&f.validationPercent, "validation-percent", dataset.DefaultValidationPercent, "share of groups in validation, 0..100")
	fs.BoolVar(&f.strict, "strict", false, "drop every example in which a credential matched instead of replacing it")
	fs.BoolVar(&f.keepRejected, "keep-rejected", false, "also write data/rejected.jsonl with the rule of each dropped example")
	fs.BoolVar(&f.dryRun, "dry-run", false, "print counts and the scrub report; write nothing")
	fs.StringVar(&f.queries, "queries", "", "retrieval-triplets: labelled queries in the eval/realqueries.json shape")
	fs.BoolVar(&f.includeFailed, "include-failed", false, "session-trajectories: also emit failed sessions (meta set=failed)")
	fs.IntVar(&f.maxExamples, "max-examples", 0, fmt.Sprintf("stop when the recipe emits more examples (default %d)", dataset.DefaultMaxExamples))
	fs.Int64Var(&f.maxBytes, "max-bytes", 0, fmt.Sprintf("stop when the examples hold more text bytes (default %d)", dataset.DefaultMaxBytes))
	fs.StringVar(&f.scope, "scope", "", "server mode: me (default) or org (superadmin, user consent applies)")
	fs.StringVar(&f.reason, "reason", "", "server mode: access reason sent with an org job")
	fs.BoolVar(&f.detach, "detach", false, "server mode: print the queued job and return without waiting")
	fs.BoolVar(&f.asJSON, "json", false, "print JSON")
	cfgPath := configFlag(fs)
	if err := fs.Parse(args); err != nil {
		return f, 2
	}
	f.cfgPath = *cfgPath
	fs.Visit(func(fl *flag.Flag) {
		if fl.Name == "config" {
			f.cfgSet = true
		}
		if fl.Name == "strict" {
			f.strictSet = true
		}
	})
	if err := f.check(fs.Args()); err != nil {
		fmt.Fprintf(stderr, "brain dataset build: %v\n", err)
		return f, 2
	}
	return f, 0
}

// check rejects flag combinations that cannot work before anything is read.
func (f *datasetBuildFlags) check(rest []string) error {
	f.recipe = strings.TrimSpace(f.recipe)
	f.out = strings.TrimSpace(f.out)
	switch {
	case len(rest) > 0:
		return fmt.Errorf("unexpected arguments: %s", strings.Join(rest, " "))
	case f.recipe == "":
		return errors.New("--recipe is required (see brain dataset recipes)")
	case f.out == "" && !f.dryRun && !f.detach:
		return errors.New("--out is required (a directory outside the data directory)")
	case f.validationPercent < 0 || f.validationPercent > 100:
		return errors.New("--validation-percent must be between 0 and 100")
	case f.maxExamples < 0 || f.maxBytes < 0:
		return errors.New("--max-examples and --max-bytes must not be negative")
	case f.queries != "" && f.recipe != recipeRetrievalTriplets:
		return fmt.Errorf("--queries applies to %s only", recipeRetrievalTriplets)
	case f.includeFailed && f.recipe != recipeSessionTrajectories:
		return fmt.Errorf("--include-failed applies to %s only", recipeSessionTrajectories)
	}
	return nil
}

// filter turns the selection flags into a validated filter.
func (f datasetBuildFlags) filter(now time.Time) (domain.DatasetFilter, error) {
	since, err := parseDatasetTime("--since", f.since, now, true)
	if err != nil {
		return domain.DatasetFilter{}, err
	}
	until, err := parseDatasetTime("--until", f.until, now, false)
	if err != nil {
		return domain.DatasetFilter{}, err
	}
	filter := domain.DatasetFilter{Since: since, Until: until, Kinds: f.kinds,
		MinTrust: domain.Trust(strings.ToLower(strings.TrimSpace(f.minTrust))), Harness: f.harness, Model: f.model,
		IncludeUnreviewed: f.includeUnreviewed, IncludeProposed: f.includeProposed}.Normalized()
	if err := filter.Validate(); err != nil {
		return domain.DatasetFilter{}, err
	}
	return filter, nil
}

// parseDatasetTime accepts RFC 3339, a date (UTC midnight) and, for --since,
// a window back from now (24h, 30d).
func parseDatasetTime(name, value string, now time.Time, window bool) (time.Time, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, value); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse(time.DateOnly, value); err == nil {
		return t.UTC(), nil
	}
	if window {
		if t, err := parseRecordSince(value, now); err == nil {
			return t.UTC(), nil
		}
		return time.Time{}, fmt.Errorf("%s %q: want RFC 3339, YYYY-MM-DD or a window such as 30d", name, value)
	}
	return time.Time{}, fmt.Errorf("%s %q: want RFC 3339 or YYYY-MM-DD", name, value)
}

func runDatasetBuild(args []string, stdout, stderr io.Writer) int {
	f, code := parseDatasetBuildFlags(args, stderr)
	if code != 0 {
		return code
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	code, err := buildDataset(ctx, f, stdout, stderr)
	if err != nil {
		var usage *datasetUsageError
		if errors.As(err, &usage) {
			fmt.Fprintf(stderr, "brain dataset build: %v\n", usage)
			return 2
		}
		return reportError(stderr, "dataset build", err)
	}
	return code
}

// usageError wraps err so runDatasetBuild exits 2.
func usageError(err error) error { return &datasetUsageError{err: err} }

func buildDataset(ctx context.Context, f datasetBuildFlags, stdout, stderr io.Writer) (int, error) {
	cfg, err := loadRequiredConfig(f.cfgPath)
	if err != nil {
		return 0, err
	}
	if cfg.Mode == config.ModeServer {
		return runServerDatasetBuild(ctx, cfg, f, stdout, stderr)
	}
	if f.scope != "" || f.reason != "" || f.detach {
		return 0, usageError(errors.New("--scope, --reason and --detach apply to server mode only"))
	}
	filter, err := f.filter(time.Now())
	if err != nil {
		return 0, usageError(err)
	}
	registry, err := datasetRegistry(f)
	if err != nil {
		return 0, err
	}
	recipe, err := registry.Get(f.recipe)
	if err != nil {
		return 0, usageError(err)
	}
	format := domain.DatasetFormat(strings.ToLower(strings.TrimSpace(f.format)))
	if format != "" && (!format.Valid() || !format.Supports(recipe.Shape())) {
		return 0, usageError(fmt.Errorf("--format %q cannot render %s examples of %s (use %v)",
			f.format, recipe.Shape(), recipe.Name(), domain.DatasetFormatsFor(recipe.Shape())))
	}
	// Read-only: no index is opened and nothing is created in the data
	// directory, so a build (and a dry run) never writes there.
	store, err := fsstore.OpenExisting(cfg.DataDir)
	if err != nil {
		return 0, err
	}
	consent, code, err := resolveDatasetConsent(ctx, store, f, &filter, stderr)
	if err != nil || code != 0 {
		return code, err
	}
	out := ""
	if f.out != "" {
		if out, err = checkDatasetOut(cfg, f.out); err != nil {
			return 0, err
		}
	}
	scrubOpts := exportScrubOptions(true, f.strict, localNameSource())
	opts := dataset.BuildOptions{Recipe: recipe.Name(), Format: format, Filter: filter,
		Consent: dataset.Consent{Basis: datasetConsentBasis, Allow: consent.allows},
		Seed:    f.seed, ValidationPercent: f.validationPercent, Scrub: *scrubOpts,
		MaxExamples: f.maxExamples, MaxBytes: f.maxBytes, KeepRejected: f.keepRejected, DryRun: f.dryRun,
		EngineVersion: version.Version, Events: fsstore.NewSessionLog(cfg.DataDir)}
	result, err := runDatasetCore(ctx, store, registry, out, opts)
	if err != nil {
		var consentErr *dataset.ConsentError
		if errors.As(err, &consentErr) {
			printConsentRefusal(stderr, f, consentErr.Denied)
			return 1, nil
		}
		return 0, err
	}
	report := datasetBuildReport{DryRun: f.dryRun, ExcludedProjects: consent.excluded,
		Manifest: result.Manifest, Scrub: result.ScrubReport}
	if !f.dryRun {
		report.Out = out
	}
	if f.asJSON {
		return writeJSONReport(stdout, stderr, "dataset build", report), nil
	}
	if len(consent.excluded) > 0 {
		fmt.Fprintf(stderr, "brain dataset build: left out %d project(s) without dataset consent: %s\n",
			len(consent.excluded), strings.Join(consent.excluded, ", "))
	}
	printDatasetBuild(stdout, report)
	return 0, nil
}

// runDatasetCore runs the build into a staged output directory (none for a
// dry run). Any failure, an interrupt included, aborts the staging, so
// nothing is left behind.
func runDatasetCore(ctx context.Context, store *fsstore.Store, registry *dataset.Registry, out string, opts dataset.BuildOptions) (dataset.Result, error) {
	if opts.DryRun {
		return dataset.Build(ctx, store, registry, nil, opts)
	}
	dir, err := datasetdir.Create(out)
	if err != nil {
		return dataset.Result{}, err
	}
	result, err := dataset.Build(ctx, store, registry, dir, opts)
	if err != nil {
		_ = dir.Abort()
		return dataset.Result{}, err
	}
	return result, nil
}

// datasetRegistry is the built-in registry with the recipe-specific inputs
// of the flags applied.
func datasetRegistry(f datasetBuildFlags) (*dataset.Registry, error) {
	switch {
	case f.queries != "":
		queries, err := loadRetrievalQueries(f.queries)
		if err != nil {
			return nil, err
		}
		return recipes.RegistryWithRetrievalQueries(queries), nil
	case f.includeFailed:
		list := recipes.Registry().List()
		for i, r := range list {
			if r.Name() == recipeSessionTrajectories {
				list[i] = recipes.NewSessionTrajectories(recipes.TrajectoryOptions{IncludeFailed: true})
			}
		}
		return dataset.NewRegistry(list...)
	default:
		return recipes.Registry(), nil
	}
}

// datasetConsent is the local consent of one build: the registry entries
// that say dataset: allow.
type datasetConsent struct {
	allowed  map[string]bool
	excluded []string
}

// allows fails closed: a project the registry does not hold is not allowed.
func (c datasetConsent) allows(projectID string) bool { return c.allowed[projectID] }

// resolveDatasetConsent reads the registry, resolves --project values (id or
// alias) into filter.Projects and refuses projects without consent. A
// registry that cannot be read is an error; one with no allowed project is a
// refusal: consent fails closed.
func resolveDatasetConsent(ctx context.Context, store *fsstore.Store, f datasetBuildFlags, filter *domain.DatasetFilter, stderr io.Writer) (datasetConsent, int, error) {
	projects, err := store.ListProjects(ctx)
	if err != nil {
		return datasetConsent{}, 0, fmt.Errorf("read the project registry: %w", err)
	}
	consent := datasetConsent{allowed: map[string]bool{}}
	for _, p := range projects {
		if p.AllowsDataset() {
			consent.allowed[p.ID] = true
		}
	}
	if len(f.projects) == 0 {
		for _, p := range projects {
			if !consent.allowed[p.ID] {
				consent.excluded = append(consent.excluded, p.ID)
			}
		}
		sort.Strings(consent.excluded)
		if len(consent.allowed) == 0 {
			fmt.Fprintf(stderr, "brain dataset build: refused: no registered project allows datasets (%d registered, default deny)\n", len(projects))
			fmt.Fprintf(stderr, "  allow one with: brain project set <id> --dataset allow%s\n", configSuffix(f))
			return datasetConsent{}, 1, nil
		}
		consent.excluded = nonNilList(consent.excluded)
		return consent, 0, nil
	}
	var denied []string
	ids := make([]string, 0, len(f.projects))
	for _, sel := range f.projects {
		p, ok := findProject(projects, sel)
		if !ok {
			return datasetConsent{}, 0, fmt.Errorf("project %q is not registered: %w", sel, domain.ErrNotFound)
		}
		ids = append(ids, p.ID)
		if !consent.allowed[p.ID] {
			denied = append(denied, p.ID)
		}
	}
	if len(denied) > 0 {
		printConsentRefusal(stderr, f, sortedUniqueStrings(denied))
		return datasetConsent{}, 1, nil
	}
	filter.Projects = sortedUniqueStrings(ids)
	consent.excluded = []string{}
	return consent, 0, nil
}

// printConsentRefusal names the refused projects and the exact command that
// changes each. Nothing is built.
func printConsentRefusal(w io.Writer, f datasetBuildFlags, denied []string) {
	fmt.Fprintf(w, "brain dataset build: refused: project(s) without dataset consent: %s\n", strings.Join(denied, ", "))
	fmt.Fprintln(w, "  a project enters a dataset only when its registry entry says dataset: allow (default deny); nothing was built")
	for _, id := range denied {
		fmt.Fprintf(w, "  to allow it, run: brain project set %s --dataset allow%s\n", id, configSuffix(f))
	}
}

func configSuffix(f datasetBuildFlags) string {
	if !f.cfgSet {
		return ""
	}
	return " --config " + quoteArg(f.cfgPath)
}

// quoteArg quotes a shell argument that holds a space.
func quoteArg(value string) string {
	if strings.ContainsAny(value, " \t") {
		return strconv.Quote(value)
	}
	return value
}

// findProject matches a selector against project ids, then aliases, without
// regard to case.
func findProject(projects []domain.Project, selector string) (domain.Project, bool) {
	for _, p := range projects {
		if p.ID == selector {
			return p, true
		}
	}
	for _, p := range projects {
		if strings.EqualFold(p.ID, selector) || containsFold(p.Aliases, selector) {
			return p, true
		}
	}
	return domain.Project{}, false
}

func containsFold(values []string, value string) bool {
	for _, v := range values {
		if strings.EqualFold(strings.TrimSpace(v), value) {
			return true
		}
	}
	return false
}

func sortedUniqueStrings(values []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(values))
	for _, v := range values {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}

// checkDatasetOut returns the absolute output path after the checks that
// keep a dataset out of the brain: it must be outside the data directory and
// outside the data repository's work tree, and it must not exist as a
// non-directory or non-empty directory. The checks read only; a dry run uses
// them too.
func checkDatasetOut(cfg config.BrainConfig, out string) (string, error) {
	abs, err := filepath.Abs(out)
	if err != nil {
		return "", fmt.Errorf("resolve --out: %w", err)
	}
	if err := datasetdir.CheckOutside(cfg.DataDir, abs); err != nil {
		return "", fmt.Errorf("--out %s: %w", abs, err)
	}
	if root := dataRepoRoot(cfg); root != "" {
		if err := datasetdir.CheckOutside(root, abs); err != nil {
			return "", fmt.Errorf("--out %s: %w (the data repository work tree)", abs, err)
		}
	}
	info, err := os.Lstat(abs)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("--out %s: %w", abs, err)
		}
		return abs, nil
	}
	if info.Mode()&os.ModeSymlink != 0 {
		targetInfo, statErr := os.Stat(abs)
		if statErr != nil {
			if errors.Is(statErr, fs.ErrNotExist) {
				return "", fmt.Errorf("--out %s exists and is not a directory", abs)
			}
			return "", fmt.Errorf("--out %s: %w", abs, statErr)
		}
		info = targetInfo
	}
	if !info.IsDir() {
		return "", fmt.Errorf("--out %s exists and is not a directory", abs)
	}
	entries, err := os.ReadDir(abs)
	switch {
	case err == nil && len(entries) > 0:
		return "", fmt.Errorf("--out %s: %w; choose a new or empty directory", abs, datasetdir.ErrNotEmpty)
	case err != nil:
		return "", fmt.Errorf("--out %s: %w", abs, err)
	}
	return abs, nil
}

// dataRepoRoot is the work tree of the data repository in git mode when it
// lies above the data directory, or "".
func dataRepoRoot(cfg config.BrainConfig) string {
	if cfg.Mode != config.ModeGit || strings.TrimSpace(cfg.DataDir) == "" {
		return ""
	}
	dir, err := filepath.Abs(cfg.DataDir)
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	const maxLinkHops = 40
	for hops := 0; ; {
		if target, err := os.Readlink(dir); err == nil {
			hops++
			if hops > maxLinkHops {
				return ""
			}
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(dir), target)
			}
			if resolved, err := filepath.EvalSymlinks(target); err == nil {
				dir = resolved
			} else {
				dir = filepath.Clean(target)
			}
			continue
		}
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

func printDatasetBuild(w io.Writer, r datasetBuildReport) {
	m := r.Manifest
	c := m.Counts
	fmt.Fprintf(w, "dataset: %s v%d (%s, %s)\n", m.Recipe.Name, m.Recipe.Version, m.Recipe.Shape, m.OutputFormat)
	fmt.Fprintf(w, "projects: %s\n", joinValues(m.Consent.Projects))
	fmt.Fprintf(w, "examples: %d (train %d, validation %d; groups %d/%d)\n", c.Examples, c.Train, c.Validation, c.TrainGroups, c.ValidGroups)
	fmt.Fprintf(w, "candidates: %d, rejected: %d%s\n", c.Candidates, c.Rejected, countList(c.RejectedByRule))
	if len(c.Skipped) > 0 {
		fmt.Fprintf(w, "skipped:%s\n", countList(c.Skipped))
	}
	fmt.Fprintf(w, "selected:%s; pair-only:%s; excluded:%s\n",
		countList(m.Selection.Selected), countList(m.Selection.PairOnly), countList(m.Selection.Excluded))
	if c.DroppedNegatives > 0 {
		fmt.Fprintf(w, "dropped negatives: %d\n", c.DroppedNegatives)
	}
	fmt.Fprintf(w, "tokens: %d (train %d, validation %d)\n", c.Tokens.Total, c.Tokens.Train, c.Tokens.Validation)
	_ = r.Scrub.WriteText(w, "examples")
	for _, warning := range m.Warnings {
		fmt.Fprintf(w, "warning: %s\n", warning)
	}
	if r.DryRun {
		fmt.Fprintln(w, "dry run: nothing written")
		return
	}
	fmt.Fprintf(w, "written: %s\n", r.Out)
}

// countList renders the non-zero counts as " key=n key=n", sorted by key, or
// " none".
func countList(counts map[string]int) string {
	keys := make([]string, 0, len(counts))
	for k, v := range counts {
		if v > 0 {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return " none"
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, " %s=%d", k, counts[k])
	}
	return b.String()
}
