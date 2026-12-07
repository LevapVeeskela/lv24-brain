package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/bootstrap"
	"github.com/levapveeskela/lv24-brain/internal/config"
)

// recordReviewBySourceFlags are the parsed flags of `brain record review
// --source`.
type recordReviewBySourceFlags struct {
	source, project     string
	limit               int
	dryRun, yes, asJSON bool
	cfgPath             string
}

// runRecordReviewBySource is `brain record review --source <connection>`: the
// trust step after a sampled check of a bulk import. Exit codes: 0 when no
// record failed, 1 when any failed, 2 for a usage error, an unknown
// connection or project, or server mode, 130 when the run was interrupted.
func runRecordReviewBySource(fs *flag.FlagSet, positional []string, flags recordReviewBySourceFlags, stdout, stderr io.Writer) int {
	if strings.TrimSpace(flags.source) == "" {
		fmt.Fprintln(stderr, "brain record review: --source needs a connection id")
		return 2
	}
	if len(positional) > 0 {
		fmt.Fprintln(stderr, "brain record review: --source reviews a whole connection; it cannot be combined with a record id")
		return 2
	}
	if conflicts := setFlags(fs, "all", "trust", "review-after", "clear-review-after"); len(conflicts) > 0 {
		fmt.Fprintf(stderr, "brain record review: --source cannot be combined with --%s\n", conflicts[0])
		return 2
	}
	if flags.limit < 0 {
		fmt.Fprintln(stderr, "brain record review: --limit must not be negative")
		return 2
	}
	if !flags.yes && !flags.dryRun {
		fmt.Fprintln(stderr, "brain record review: --source needs --yes to write (or --dry-run to preview)")
		return 2
	}
	cfg, err := loadRequiredConfig(flags.cfgPath)
	if err != nil {
		return reportError(stderr, "record review", err)
	}
	if cfg.Mode == config.ModeServer {
		fmt.Fprintln(stderr, "brain record review: --source needs local or git mode; run it on the machine that owns the data dir")
		return 2
	}
	runtime, err := bootstrap.Build(cfg)
	if err != nil {
		return reportError(stderr, "record review", err)
	}
	defer func() { _ = runtime.Close() }()
	ctx, stop := bulkSignalContext()
	defer stop()
	target, err := resolveTarget(context.WithoutCancel(ctx), runtime.App, flags.project, "", stderr)
	if err != nil {
		return bulkError(stderr, "record review", err)
	}
	result, err := runtime.App.ReviewBySource(ctx, app.BulkReviewOptions{
		ConnectionID: strings.TrimSpace(flags.source),
		ProjectID:    target.Project.ID,
		Limit:        flags.limit,
		Yes:          flags.yes,
		DryRun:       flags.dryRun,
	})
	if err != nil {
		return bulkError(stderr, "record review", err)
	}
	if flags.asJSON {
		if code := writeJSONReport(stdout, stderr, "record review", toJSONBulkReview(result)); code != 0 {
			return code
		}
	} else {
		printBulkReview(stdout, result)
	}
	return bulkExit(stderr, "record review", result.Interrupted, result.Failed)
}

// jsonBulkReview is `brain record review --source --json`.
type jsonBulkReview struct {
	Project            string            `json:"project"`
	Connection         string            `json:"connection"`
	Selected           int               `json:"selected"`
	Reviewed           int               `json:"reviewed"`
	AlreadyReviewed    int               `json:"already_reviewed"`
	SkippedMalformed   int               `json:"skipped_malformed"`
	Failed             int               `json:"failed"`
	Remaining          int               `json:"remaining"`
	DryRun             bool              `json:"dry_run"`
	Interrupted        bool              `json:"interrupted"`
	RecordIDs          []string          `json:"record_ids"`
	RecordIDsTruncated bool              `json:"record_ids_truncated"`
	Failures           []jsonBulkFailure `json:"failures"`
	FailuresTruncated  bool              `json:"failures_truncated"`
}

func toJSONBulkReview(result app.BulkReviewResult) jsonBulkReview {
	ids, idsTruncated := boundedIDs(result.RecordIDs)
	failures, failuresTruncated := toJSONBulkFailures(result.Failures)
	return jsonBulkReview{
		Project: result.ProjectID, Connection: result.ConnectionID,
		Selected: result.Selected, Reviewed: result.Reviewed, AlreadyReviewed: result.AlreadyReviewed,
		SkippedMalformed: result.SkippedMalformed,
		Failed:           result.Failed, Remaining: result.Remaining, DryRun: result.DryRun, Interrupted: result.Interrupted,
		RecordIDs: ids, RecordIDsTruncated: idsTruncated,
		Failures: failures, FailuresTruncated: failuresTruncated,
	}
}

func printBulkReview(w io.Writer, result app.BulkReviewResult) {
	if result.Selected == 0 {
		fmt.Fprintf(w, "connection %s, project %s: no records of this origin\n", result.ConnectionID, result.ProjectID)
		return
	}
	verb := "reviewed"
	if result.DryRun {
		verb = "would review"
		fmt.Fprintln(w, "dry-run: nothing was written")
	}
	fmt.Fprintf(w, "connection %s, project %s\n", result.ConnectionID, result.ProjectID)
	fmt.Fprintf(w, "selected: %d\n", result.Selected)
	fmt.Fprintf(w, "%s: %d\n", verb, result.Reviewed)
	fmt.Fprintf(w, "already_reviewed: %d\n", result.AlreadyReviewed)
	fmt.Fprintf(w, "skipped_malformed: %d\n", result.SkippedMalformed)
	fmt.Fprintf(w, "failed: %d\n", result.Failed)
	fmt.Fprintf(w, "remaining: %d\n", result.Remaining)
	printBulkFailures(w, result.Failures)
}
