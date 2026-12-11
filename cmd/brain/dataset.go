package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/adapters/datasetdir"
	"github.com/levapveeskela/lv24-brain/internal/app/dataset"
	"github.com/levapveeskela/lv24-brain/internal/app/dataset/recipes"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// runDataset dispatches `brain dataset` (spec S6 §8). There is no MCP
// counterpart: agents get no dataset export surface.
func runDataset(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printDatasetUsage(stderr)
		return 2
	}
	switch args[0] {
	case "help", "-h", "--help":
		printDatasetUsage(stdout)
		return 0
	case "recipes":
		return runDatasetRecipes(args[1:], stdout, stderr)
	case "build":
		return runDatasetBuild(args[1:], stdout, stderr)
	case "inspect":
		return runDatasetInspect(args[1:], stdout, stderr)
	case "jobs":
		return runDatasetJobs(args[1:], stdout, stderr)
	case "status":
		return runDatasetStatus(args[1:], stdout, stderr)
	case "wait":
		return runDatasetWait(args[1:], stdout, stderr)
	case "download":
		return runDatasetDownload(args[1:], stdout, stderr)
	case "cancel":
		return runDatasetCancel(args[1:], stdout, stderr)
	case "delete":
		return runDatasetDelete(args[1:], stdout, stderr)
	case "consent":
		return runDatasetConsent(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "brain dataset: unknown subcommand %q\n\n", args[0])
		printDatasetUsage(stderr)
		return 2
	}
}

func printDatasetUsage(w io.Writer) {
	fmt.Fprint(w, `Usage:
  brain dataset recipes [--json]
  brain dataset build --recipe <name> --out <dir> [--project <id>]... [--since <t>] [--until <t>]
                      [--kinds <k,...>] [--min-trust verified|stated|inferred] [--harness <h>] [--model <m>]
                      [--include-unreviewed] [--include-proposed] [--format <f>] [--seed <n>]
                      [--validation-percent <n>] [--strict] [--keep-rejected] [--dry-run]
                      [--queries <file>] [--include-failed] [--max-examples <n>] [--max-bytes <n>] [--json]
                      [--scope me|org] [--reason <text>] [--detach]   (server mode)
  brain dataset inspect <dir> [--samples <n>] [--json]
  brain dataset jobs [--all] [--json]                 (server mode)
  brain dataset status <job> [--json]                 (server mode)
  brain dataset wait <job> [--out <dir>] [--json]     (server mode)
  brain dataset download <job> --out <dir> [--json]   (server mode)
  brain dataset cancel <job> [--json]                 (server mode)
  brain dataset delete <job> [--json]                 (server mode)
  brain dataset consent [none|own|org] [--json]       (server mode)

Builds a training dataset from the projects whose registry entry says
dataset: allow (brain project set <id> --dataset allow; the default is deny).
--out must be outside the data directory. --dry-run prints the counts and the
scrub report and writes nothing.

In server mode build queues a server job (scope me: your own records; scope
org: superadmin, users who consented with brain dataset consent org), waits
for it, downloads the archive into --out through a single-use link and
verifies it like inspect. --detach returns after queueing. Server jobs use
the strict scrub and the server's limits; --queries, --include-failed,
--max-examples and --max-bytes are local only. See docs/datasets.md.
`)
}

// recipeView is one recipe as `dataset recipes --json` prints it.
type recipeView struct {
	Name    string                 `json:"name"`
	Version int                    `json:"version"`
	Shape   domain.DatasetShape    `json:"shape"`
	Formats []domain.DatasetFormat `json:"formats"`
	Summary string                 `json:"summary"`
	Labels  []string               `json:"labels"`
	Limits  []string               `json:"limits"`
	Needs   []string               `json:"needs"`
}

func runDatasetRecipes(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("dataset recipes", stderr)
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "brain dataset recipes: unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return 2
	}
	views := make([]recipeView, 0)
	for _, r := range recipes.Registry().List() {
		info := r.Info()
		views = append(views, recipeView{Name: r.Name(), Version: r.Version(), Shape: r.Shape(),
			Formats: domain.DatasetFormatsFor(r.Shape()), Summary: info.Summary,
			Labels: nonNilList(info.Labels), Limits: nonNilList(info.Limits), Needs: nonNilList(info.Needs)})
	}
	if *asJSON {
		return writeJSONReport(stdout, stderr, "dataset recipes", views)
	}
	for _, v := range views {
		fmt.Fprintf(stdout, "%s  v%d  %s  %s\n", v.Name, v.Version, v.Shape, oneLine(v.Summary))
	}
	return 0
}

func nonNilList(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

// oneLine folds a text to one line for the recipe table.
func oneLine(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// inspectReport is the --json payload of `dataset inspect`.
type inspectReport struct {
	OK     bool                  `json:"ok"`
	Result dataset.InspectResult `json:"result"`
}

func runDatasetInspect(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("dataset inspect", stderr)
	samples := fs.Int("samples", 0, fmt.Sprintf("sample lines to show (default %d, at most %d)", dataset.DefaultInspectSamples, dataset.MaxInspectSamples))
	asJSON := fs.Bool("json", false, "print JSON")
	flags, positional := splitValueFlags(args, map[string]bool{"samples": true})
	if err := fs.Parse(flags); err != nil {
		return 2
	}
	positional = append(positional, fs.Args()...)
	if len(positional) != 1 || strings.TrimSpace(positional[0]) == "" {
		fmt.Fprintln(stderr, "brain dataset inspect: expected one dataset directory")
		return 2
	}
	if *samples < 0 || *samples > dataset.MaxInspectSamples {
		fmt.Fprintf(stderr, "brain dataset inspect: --samples must be between 0 and %d\n", dataset.MaxInspectSamples)
		return 2
	}
	res, err := dataset.Inspect(context.Background(), datasetdir.Open(positional[0]), dataset.InspectOptions{Samples: *samples})
	if err != nil && !errors.Is(err, dataset.ErrIntegrity) {
		return reportError(stderr, "dataset inspect", err)
	}
	if err != nil && res.Manifest.Format == "" {
		// The manifest itself is missing or unreadable: nothing to report.
		return reportError(stderr, "dataset inspect", err)
	}
	if *asJSON {
		if code := writeJSONReport(stdout, stderr, "dataset inspect", inspectReport{OK: res.OK(), Result: res}); code != 0 {
			return code
		}
	} else {
		printInspect(stdout, res)
	}
	if !res.OK() {
		fmt.Fprintf(stderr, "brain dataset inspect: %d integrity finding(s): the dataset does not match its manifest\n", len(res.Findings))
		return 1
	}
	return 0
}

func printInspect(w io.Writer, res dataset.InspectResult) {
	m := res.Manifest
	fmt.Fprintf(w, "dataset: %s v%d (%s, %s)\n", m.Recipe.Name, m.Recipe.Version, m.Recipe.Shape, m.OutputFormat)
	fmt.Fprintf(w, "engine: %s  seed: %d  validation: %d%%\n", valueOr(m.EngineVersion, "-"), m.Seed, m.ValidationPercent)
	fmt.Fprintf(w, "projects: %s\n", joinValues(m.Consent.Projects))
	fmt.Fprintf(w, "train: %d lines (manifest %d)\n", res.Train, m.Counts.Train)
	fmt.Fprintf(w, "validation: %d lines (manifest %d)\n", res.Validation, m.Counts.Validation)
	if m.KeepRejected {
		fmt.Fprintf(w, "rejected: %d lines (manifest %d)\n", res.Rejected, m.Counts.Rejected)
	}
	fmt.Fprintf(w, "files: %d listed\n", len(m.Files))
	if res.LongLines > 0 {
		fmt.Fprintf(w, "long lines: %d (counted, not checked)\n", res.LongLines)
	}
	for _, f := range res.Findings {
		if f.Detail != "" {
			fmt.Fprintf(w, "finding: %s %s: %s\n", f.Problem, f.Path, f.Detail)
		} else {
			fmt.Fprintf(w, "finding: %s %s\n", f.Problem, f.Path)
		}
	}
	if res.OK() {
		fmt.Fprintln(w, "integrity: ok")
	} else {
		fmt.Fprintln(w, "integrity: FAILED")
	}
	for _, s := range res.Samples {
		fmt.Fprintf(w, "sample: %s\n", s)
	}
}

// projectDatasetFlag validates `project set --dataset`. Consent is a local
// and git mode setting: in server mode it is refused (server consent is per
// user, spec S6 §7: brain dataset consent).
func projectDatasetFlag(cfgPath, value string, stderr io.Writer) (domain.ProjectDatasetConsent, int) {
	consent := domain.ProjectDatasetConsent(strings.ToLower(strings.TrimSpace(value)))
	if !consent.Valid() {
		fmt.Fprintf(stderr, "brain project set: --dataset must be allow or deny, got %q\n", value)
		return "", 2
	}
	if cfg, err := config.Load(cfgPath); err == nil && cfg.Mode == config.ModeServer {
		fmt.Fprintln(stderr, "brain project set: --dataset is a local and git mode setting; on a server dataset consent is per user (brain dataset consent) and project access decides what a job reads")
		return "", 1
	}
	return consent, 0
}

// showDatasetConsent fills the effective consent (allow or deny) of every
// project for display in local and git mode, where an absent key means deny.
// Server projects keep their value: consent there is per user.
func showDatasetConsent(cfgPath string, projects []domain.Project) {
	if !datasetConsentShown(cfgPath) {
		return
	}
	for i := range projects {
		projects[i].Dataset = projects[i].Dataset.Effective()
	}
}

// showProjectDataset is showDatasetConsent for one project.
func showProjectDataset(cfgPath string, project domain.Project) domain.Project {
	projects := []domain.Project{project}
	showDatasetConsent(cfgPath, projects)
	return projects[0]
}

func datasetConsentShown(cfgPath string) bool {
	cfg, err := config.Load(cfgPath)
	return err == nil && cfg.Mode != config.ModeServer
}
