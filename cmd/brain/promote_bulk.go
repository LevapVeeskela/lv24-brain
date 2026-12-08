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

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/bootstrap"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/connectorbuild"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// maxBulkJSONIDs bounds the record ids (and failures) one --json summary
// lists; the counts are always complete.
const maxBulkJSONIDs = 1000

// maxBulkTextFailures bounds the failed proposals the text summary names.
const maxBulkTextFailures = 20

// exitInterrupted is the exit code of a bulk run stopped by Ctrl-C or
// SIGTERM: the summary is printed and the same command continues the run.
const exitInterrupted = 130

// bulkSignalContext is the context of a bulk run: cancelled by Ctrl-C or
// SIGTERM. Tests replace it to interrupt a run deterministically.
var bulkSignalContext = func() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

// bulkPromoteFlags are the parsed flags of `brain promote --source`.
type bulkPromoteFlags struct {
	source, project, kind string
	minConfidence         float64
	limit                 int
	includeNear           bool
	allowProtected        bool
	// dismissDuplicates is --dismiss-duplicates (bulk promotion only).
	dismissDuplicates   bool
	yes, dryRun, asJSON bool
	// reopen switches the run to bulk reopen (runPromoteBulkReopen);
	// trashedSince is its --trashed-since value.
	reopen       bool
	trashedSince string
	cfgPath      string
}

// bulkPromoteConflicts are the single-proposal flags --source refuses.
var bulkPromoteConflicts = []string{"dismiss", "force", "allow-duplicate", "title", "as", "status", "snooze", "unsnooze"}

// setFlags returns the names among names that were given on the command line,
// in the order of names.
func setFlags(fs *flag.FlagSet, names ...string) []string {
	seen := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { seen[f.Name] = true })
	var out []string
	for _, name := range names {
		if seen[name] {
			out = append(out, name)
		}
	}
	return out
}

// runPromoteBulk is `brain promote --source <connection>`. Exit codes: 0 when
// no proposal failed, 1 when any failed or the run could not start, 2 for a
// usage error, an unknown or non-memory connection, an unknown or protected
// project, or server mode, 130 when the run was interrupted.
func runPromoteBulk(fs *flag.FlagSet, positional []string, flags bulkPromoteFlags, stdout, stderr io.Writer) int {
	if strings.TrimSpace(flags.source) == "" {
		fmt.Fprintln(stderr, "brain promote: --source needs a connection id")
		return 2
	}
	if len(positional) > 0 {
		fmt.Fprintln(stderr, "brain promote: --source promotes a whole connection; it cannot be combined with a proposal id")
		return 2
	}
	if conflicts := setFlags(fs, bulkPromoteConflicts...); len(conflicts) > 0 {
		fmt.Fprintf(stderr, "brain promote: --source cannot be combined with --%s\n", conflicts[0])
		return 2
	}
	if flags.reopen {
		return runPromoteBulkReopen(fs, flags, stdout, stderr)
	}
	if len(setFlags(fs, "trashed-since")) > 0 {
		fmt.Fprintln(stderr, "brain promote: --trashed-since needs --reopen")
		return 2
	}
	kind := domain.ProposalKind(strings.TrimSpace(flags.kind))
	switch kind {
	case "", domain.ProposalNote, domain.ProposalDecision, domain.ProposalAttempt:
	default:
		fmt.Fprintf(stderr, "brain promote: unknown --kind %q (use note, decision or attempt)\n", flags.kind)
		return 2
	}
	if flags.minConfidence < 0 || flags.minConfidence > 1 {
		fmt.Fprintln(stderr, "brain promote: --min-confidence must be between 0 and 1")
		return 2
	}
	if flags.limit < 0 {
		fmt.Fprintln(stderr, "brain promote: --limit must not be negative")
		return 2
	}
	if !flags.yes && !flags.dryRun {
		fmt.Fprintln(stderr, "brain promote: --source needs --yes to write (or --dry-run to preview)")
		return 2
	}
	cfg, err := loadRequiredConfig(flags.cfgPath)
	if err != nil {
		return reportError(stderr, "promote", err)
	}
	if cfg.Mode == config.ModeServer {
		fmt.Fprintln(stderr, "brain promote: needs local or git mode; run it on the machine that owns the data dir")
		return 2
	}
	runtime, err := bootstrap.Build(cfg)
	if err != nil {
		return reportError(stderr, "promote", err)
	}
	defer func() { _ = runtime.Close() }()
	ctx, stop := bulkSignalContext()
	defer stop()
	result, err := runtime.App.BulkPromote(ctx, app.BulkPromoteOptions{
		ConnectionID:          strings.TrimSpace(flags.source),
		ProjectID:             strings.TrimSpace(flags.project),
		MemoryProviders:       connectorbuild.Builtin().ProvidersEmitting(domain.ItemMemory),
		Kind:                  kind,
		MinConfidence:         flags.minConfidence,
		Limit:                 flags.limit,
		IncludeNearDuplicates: flags.includeNear,
		AllowProtected:        flags.allowProtected,
		Yes:                   flags.yes,
		DryRun:                flags.dryRun,
		DismissDuplicates:     flags.dismissDuplicates,
	})
	if err != nil {
		return bulkError(stderr, "promote", err)
	}
	if flags.asJSON {
		if code := writeJSONReport(stdout, stderr, "promote", toJSONBulkPromote(result)); code != 0 {
			return code
		}
	} else {
		printBulkPromote(stdout, result)
	}
	return bulkExit(stderr, "promote", result.Interrupted, result.Failed)
}

// bulkExit is the exit code of a finished or interrupted bulk run: 130 when
// interrupted, 1 when anything failed, otherwise 0.
func bulkExit(stderr io.Writer, command string, interrupted bool, failed int) int {
	if interrupted {
		fmt.Fprintf(stderr, "brain %s: interrupted; run the same command again to continue\n", command)
		return exitInterrupted
	}
	if failed > 0 {
		return 1
	}
	return 0
}

// jsonBulkPromote is `brain promote --source --json`.
type jsonBulkPromote struct {
	Project              string            `json:"project"`
	Connection           string            `json:"connection"`
	Selected             int               `json:"selected"`
	Promoted             int               `json:"promoted"`
	SkippedStale         int               `json:"skipped_stale"`
	SkippedSnoozed       int               `json:"skipped_snoozed"`
	SkippedNearDuplicate int               `json:"skipped_near_duplicate"`
	SkippedDuplicate     int               `json:"skipped_duplicate"`
	SkippedLowConfidence int               `json:"skipped_low_confidence"`
	SkippedKind          int               `json:"skipped_kind"`
	SkippedRule          int               `json:"skipped_rule"`
	SkippedLocked        int               `json:"skipped_locked"`
	SkippedGone          int               `json:"skipped_gone"`
	Failed               int               `json:"failed"`
	Remaining            int               `json:"remaining"`
	DryRun               bool              `json:"dry_run"`
	Interrupted          bool              `json:"interrupted"`
	RecordIDs            []string          `json:"record_ids"`
	RecordIDsTruncated   bool              `json:"record_ids_truncated"`
	Failures             []jsonBulkFailure `json:"failures"`
	FailuresTruncated    bool              `json:"failures_truncated"`
	// DismissedDuplicates is appended (additive): the skipped_duplicate
	// proposals --dismiss-duplicates dismissed (or, in a dry run, would).
	DismissedDuplicates int `json:"dismissed_duplicates"`
	// SkippedImportedElsewhere and DismissedImportedElsewhere are appended
	// (additive): proposals whose memory a live record of another project
	// carries, and the ones of them --dismiss-duplicates dismissed.
	SkippedImportedElsewhere   int `json:"skipped_imported_elsewhere"`
	DismissedImportedElsewhere int `json:"dismissed_imported_elsewhere"`
}

// jsonBulkFailure names one failed proposal or record and its reason class.
type jsonBulkFailure struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

func toJSONBulkPromote(result app.BulkPromoteResult) jsonBulkPromote {
	ids, idsTruncated := boundedIDs(result.RecordIDs)
	failures, failuresTruncated := toJSONBulkFailures(result.Failures)
	return jsonBulkPromote{
		Project: result.ProjectID, Connection: result.ConnectionID,
		Selected: result.Selected, Promoted: result.Promoted,
		SkippedStale: result.SkippedStale, SkippedSnoozed: result.SkippedSnoozed,
		SkippedNearDuplicate: result.SkippedNearDuplicate, SkippedDuplicate: result.SkippedDuplicate,
		SkippedLowConfidence: result.SkippedLowConfidence, SkippedKind: result.SkippedKind,
		SkippedRule: result.SkippedRule, SkippedLocked: result.SkippedLocked, SkippedGone: result.SkippedGone,
		DismissedDuplicates:      result.DismissedDuplicates,
		SkippedImportedElsewhere: result.SkippedImportedElsewhere, DismissedImportedElsewhere: result.DismissedImportedElsewhere,
		Failed: result.Failed, Remaining: result.Remaining,
		DryRun: result.DryRun, Interrupted: result.Interrupted,
		RecordIDs: ids, RecordIDsTruncated: idsTruncated,
		Failures: failures, FailuresTruncated: failuresTruncated,
	}
}

// boundedIDs returns at most maxBulkJSONIDs ids (never nil) and whether any
// were cut.
func boundedIDs(ids []string) ([]string, bool) {
	if len(ids) > maxBulkJSONIDs {
		return append([]string(nil), ids[:maxBulkJSONIDs]...), true
	}
	return append([]string{}, ids...), false
}

func toJSONBulkFailures(failures []app.BulkFailure) ([]jsonBulkFailure, bool) {
	out := make([]jsonBulkFailure, 0, min(len(failures), maxBulkJSONIDs))
	for index, failure := range failures {
		if index == maxBulkJSONIDs {
			return out, true
		}
		out = append(out, jsonBulkFailure{ID: failure.ID, Reason: failure.Reason})
	}
	return out, false
}

func printBulkPromote(w io.Writer, result app.BulkPromoteResult) {
	if result.Selected == 0 {
		if result.ProjectID == "" {
			fmt.Fprintf(w, "connection %s: no pending proposals in any project\n", result.ConnectionID)
		} else {
			fmt.Fprintf(w, "connection %s, project %s: no pending proposals\n", result.ConnectionID, result.ProjectID)
		}
		return
	}
	verb := "promoted"
	if result.DryRun {
		verb = "would promote"
		fmt.Fprintln(w, "dry-run: nothing was written")
	}
	fmt.Fprintf(w, "connection %s, project %s\n", result.ConnectionID, result.ProjectID)
	fmt.Fprintf(w, "selected: %d\n", result.Selected)
	fmt.Fprintf(w, "%s: %d\n", verb, result.Promoted)
	for _, line := range []struct {
		name  string
		count int
	}{
		{"skipped_stale", result.SkippedStale}, {"skipped_snoozed", result.SkippedSnoozed},
		{"skipped_near_duplicate", result.SkippedNearDuplicate}, {"skipped_duplicate", result.SkippedDuplicate},
		{"skipped_low_confidence", result.SkippedLowConfidence}, {"skipped_kind", result.SkippedKind},
		{"skipped_rule", result.SkippedRule}, {"skipped_locked", result.SkippedLocked},
		{"skipped_gone", result.SkippedGone}, {"skipped_imported_elsewhere", result.SkippedImportedElsewhere},
		{"failed", result.Failed}, {"remaining", result.Remaining},
	} {
		fmt.Fprintf(w, "%s: %d\n", line.name, line.count)
	}
	if result.DismissedDuplicates > 0 {
		label := "dismissed_duplicates"
		if result.DryRun {
			label = "would_dismiss_duplicates"
		}
		fmt.Fprintf(w, "%s: %d (of skipped_duplicate)\n", label, result.DismissedDuplicates)
	}
	if result.DismissedImportedElsewhere > 0 {
		label := "dismissed_imported_elsewhere"
		if result.DryRun {
			label = "would_dismiss_imported_elsewhere"
		}
		fmt.Fprintf(w, "%s: %d (of skipped_imported_elsewhere)\n", label, result.DismissedImportedElsewhere)
	}
	printBulkFailures(w, result.Failures)
	if result.Promoted > 0 && !result.DryRun {
		fmt.Fprintf(w, "imported records stay quarantined; sample them, then run: brain record review --source %s --project %s --yes\n",
			result.ConnectionID, result.ProjectID)
	}
}

func printBulkFailures(w io.Writer, failures []app.BulkFailure) {
	for index, failure := range failures {
		if index == maxBulkTextFailures {
			fmt.Fprintf(w, "... and %d more failures (use --json for the list)\n", len(failures)-index)
			return
		}
		fmt.Fprintf(w, "failed: %s (%s)\n", failure.ID, failure.Reason)
	}
}

// bulkError maps a bulk use-case error: a validation error (bad value,
// unknown or non-memory connection, unknown project) and a protected project
// are usage errors (2), anything else 1.
func bulkError(stderr io.Writer, command string, err error) int {
	var protected *domain.ProtectedError
	if errors.Is(err, domain.ErrValidation) || errors.As(err, &protected) {
		fmt.Fprintf(stderr, "brain %s: %v\n", command, err)
		return 2
	}
	return reportError(stderr, command, err)
}
