package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/bootstrap"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/connectorbuild"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// reopenConflicts are the flags `brain promote <id> --reopen` refuses: reopen
// writes no record, so every flag that shapes, forces or authorizes a record
// write is a usage error. --yes is accepted and ignored.
var reopenConflicts = []string{"dismiss", "as", "status", "title", "force", "snooze", "unsnooze", "allow-duplicate", "allow-protected"}

// bulkReopenConflicts are the bulk promotion flags `brain promote --source
// --reopen` refuses on top of bulkPromoteConflicts.
var bulkReopenConflicts = []string{"min-confidence", "include-near-duplicates", "allow-protected", "dismiss-duplicates"}

// jsonReopen is `brain promote <id> --reopen --json`.
type jsonReopen struct {
	ProposalID string `json:"proposal_id"`
	Status     string `json:"status"`
	Already    bool   `json:"already"`
	Reopened   bool   `json:"reopened"`
	DryRun     bool   `json:"dry_run"`
	// Record is the promoted record the proposal pointed to (not live); null
	// when the proposal was already pending or stale.
	Record *jsonPromoteRecord `json:"record"`
	// MergedInto names the survivor a merge absorbed the record into, and
	// ArchivedBy the consolidation manifest that archived it; empty when
	// neither applies or the store cannot tell.
	MergedInto string `json:"merged_into"`
	ArchivedBy string `json:"archived_by"`
	// HistoryWarning is set when the merge and consolidation history could
	// not be read, so merged_into and archived_by may be missing.
	HistoryWarning string `json:"history_warning"`
}

func toJSONReopen(result app.ReopenResult) jsonReopen {
	out := jsonReopen{
		ProposalID:     result.Proposal.ID,
		Status:         string(result.Proposal.StatusOrPending()),
		Already:        result.Already,
		Reopened:       !result.Already && !result.DryRun,
		DryRun:         result.DryRun,
		MergedInto:     result.MergedInto,
		ArchivedBy:     result.ArchivedBy,
		HistoryWarning: result.HistoryWarning,
	}
	if result.Record.ID != "" {
		out.Record = &jsonPromoteRecord{Kind: string(result.Record.Kind), ID: result.Record.ID, Title: result.Record.Title}
	}
	return out
}

// runPromoteReopen is `brain promote <id> --reopen`. Exit codes: 0 reopened,
// would reopen or already pending; 1 the record is still live, the proposal is
// dismissed, an idea proposal or not found, or the write failed; 2 a usage
// error.
func runPromoteReopen(proposalID, project string, dryRun, asJSON bool, cfgPath string, stdout, stderr io.Writer) int {
	cfg, err := loadRequiredConfig(cfgPath)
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
	result, err := runtime.App.ReopenProposal(context.Background(), app.ReopenOptions{
		ProposalID: proposalID, ProjectID: project, DryRun: dryRun,
	})
	if err != nil {
		return promoteError(stderr, err)
	}
	if result.HistoryWarning != "" {
		fmt.Fprintf(stderr, "brain promote: warning: %s\n", result.HistoryWarning)
	}
	if asJSON {
		return writeJSONReport(stdout, stderr, "promote", toJSONReopen(result))
	}
	printReopenResult(stdout, result)
	return 0
}

func printReopenResult(w io.Writer, result app.ReopenResult) {
	id := result.Proposal.ID
	switch {
	case result.Already && result.Proposal.StatusOrPending() == domain.ProposalPending:
		fmt.Fprintf(w, "already pending: %s\n", id)
		return
	case result.Already:
		fmt.Fprintf(w, "already pending: %s (status %s)\n", id, result.Proposal.StatusOrPending())
		return
	case result.DryRun:
		fmt.Fprintf(w, "dry-run: would reopen %s (its record %s %s is not live)\n", id, result.Record.Kind, result.Record.ID)
	default:
		fmt.Fprintf(w, "reopened: %s is pending again (its record %s %s is not live)\n", id, result.Record.Kind, result.Record.ID)
	}
	if result.MergedInto != "" {
		fmt.Fprintf(w, "note: record %s was merged into %s; promoting again brings its text back as a separate record\n",
			result.Record.ID, result.MergedInto)
	}
	if result.ArchivedBy != "" {
		fmt.Fprintf(w, "note: record %s was archived by consolidation (%s); promoting again brings it back\n",
			result.Record.ID, result.ArchivedBy)
	}
	if !result.DryRun {
		fmt.Fprintf(w, "promote it again (a new record id): brain promote %s --project %s\n", id, result.Proposal.ProjectID)
	}
}

// runPromoteBulkReopen is `brain promote --source <connection> --reopen`. The
// common --source checks already ran in runPromoteBulk. Exit codes as for
// bulk promotion: 0, 1 when any proposal failed, 2 usage, 130 interrupted.
func runPromoteBulkReopen(fs *flag.FlagSet, flags bulkPromoteFlags, stdout, stderr io.Writer) int {
	if conflicts := setFlags(fs, bulkReopenConflicts...); len(conflicts) > 0 {
		fmt.Fprintf(stderr, "brain promote: --reopen cannot be combined with --%s\n", conflicts[0])
		return 2
	}
	kind := domain.ProposalKind(strings.TrimSpace(flags.kind))
	switch kind {
	case "", domain.ProposalNote, domain.ProposalDecision, domain.ProposalAttempt:
	default:
		fmt.Fprintf(stderr, "brain promote: unknown --kind %q (use note, decision or attempt)\n", flags.kind)
		return 2
	}
	if flags.limit < 0 {
		fmt.Fprintln(stderr, "brain promote: --limit must not be negative")
		return 2
	}
	var trashedSince time.Time
	if len(setFlags(fs, "trashed-since")) > 0 {
		now := time.Now()
		parsed, err := domain.ParseSince(flags.trashedSince, now)
		if err != nil || parsed.IsZero() {
			fmt.Fprintf(stderr, "brain promote: --trashed-since %q: want a positive duration (2h, 7d), a date (2026-12-01, local midnight) or an RFC3339 time\n",
				flags.trashedSince)
			return 2
		}
		if parsed.After(now) {
			fmt.Fprintf(stderr, "brain promote: --trashed-since %q is in the future (%s); pass the time of the rollback\n",
				flags.trashedSince, parsed.Format(time.RFC3339))
			return 2
		}
		trashedSince = parsed
	}
	if !flags.yes && !flags.dryRun {
		fmt.Fprintln(stderr, "brain promote: --source --reopen needs --yes to write (or --dry-run to preview)")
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
	result, err := runtime.App.BulkReopen(ctx, app.BulkReopenOptions{
		ConnectionID:    strings.TrimSpace(flags.source),
		ProjectID:       strings.TrimSpace(flags.project),
		MemoryProviders: connectorbuild.Builtin().ProvidersEmitting(domain.ItemMemory),
		Kind:            kind,
		Limit:           flags.limit,
		TrashedSince:    trashedSince,
		Yes:             flags.yes,
		DryRun:          flags.dryRun,
	})
	if err != nil {
		return bulkError(stderr, "promote", err)
	}
	if flags.asJSON {
		if code := writeJSONReport(stdout, stderr, "promote", toJSONBulkReopen(result)); code != 0 {
			return code
		}
	} else {
		printBulkReopen(stdout, result)
	}
	return bulkExit(stderr, "promote", result.Interrupted, result.Failed)
}

// jsonBulkReopen is `brain promote --source --reopen --json`.
type jsonBulkReopen struct {
	Project                string            `json:"project"`
	Connection             string            `json:"connection"`
	Selected               int               `json:"selected"`
	Reopened               int               `json:"reopened"`
	SkippedLive            int               `json:"skipped_live"`
	SkippedConsolidated    int               `json:"skipped_consolidated"`
	SkippedNotTrashedSince int               `json:"skipped_not_trashed_since"`
	SkippedLocked          int               `json:"skipped_locked"`
	SkippedGone            int               `json:"skipped_gone"`
	Failed                 int               `json:"failed"`
	Remaining              int               `json:"remaining"`
	DryRun                 bool              `json:"dry_run"`
	Interrupted            bool              `json:"interrupted"`
	ProposalIDs            []string          `json:"proposal_ids"`
	ProposalIDsTruncated   bool              `json:"proposal_ids_truncated"`
	RecordIDs              []string          `json:"record_ids"`
	RecordIDsTruncated     bool              `json:"record_ids_truncated"`
	Failures               []jsonBulkFailure `json:"failures"`
	FailuresTruncated      bool              `json:"failures_truncated"`
}

func toJSONBulkReopen(result app.BulkReopenResult) jsonBulkReopen {
	proposalIDs, proposalIDsTruncated := boundedIDs(result.ProposalIDs)
	recordIDs, recordIDsTruncated := boundedIDs(result.RecordIDs)
	failures, failuresTruncated := toJSONBulkFailures(result.Failures)
	return jsonBulkReopen{
		Project: result.ProjectID, Connection: result.ConnectionID,
		Selected: result.Selected, Reopened: result.Reopened, SkippedLive: result.SkippedLive,
		SkippedConsolidated: result.SkippedConsolidated, SkippedNotTrashedSince: result.SkippedNotTrashedSince,
		SkippedLocked: result.SkippedLocked, SkippedGone: result.SkippedGone,
		Failed: result.Failed, Remaining: result.Remaining,
		DryRun: result.DryRun, Interrupted: result.Interrupted,
		ProposalIDs: proposalIDs, ProposalIDsTruncated: proposalIDsTruncated,
		RecordIDs: recordIDs, RecordIDsTruncated: recordIDsTruncated,
		Failures: failures, FailuresTruncated: failuresTruncated,
	}
}

// maxBulkTextReopened bounds the proposal/record pairs the text summary lists.
const maxBulkTextReopened = 50

func printBulkReopen(w io.Writer, result app.BulkReopenResult) {
	if result.Selected == 0 {
		if result.ProjectID == "" {
			fmt.Fprintf(w, "connection %s: no promoted proposals in any project\n", result.ConnectionID)
		} else {
			fmt.Fprintf(w, "connection %s, project %s: no promoted proposals\n", result.ConnectionID, result.ProjectID)
		}
		return
	}
	verb := "reopened"
	if result.DryRun {
		verb = "would reopen"
		fmt.Fprintln(w, "dry-run: nothing was written")
	}
	fmt.Fprintf(w, "connection %s, project %s\n", result.ConnectionID, result.ProjectID)
	fmt.Fprintf(w, "selected: %d\n", result.Selected)
	fmt.Fprintf(w, "%s: %d\n", verb, result.Reopened)
	for _, line := range []struct {
		name  string
		count int
	}{
		{"skipped_live", result.SkippedLive}, {"skipped_consolidated", result.SkippedConsolidated},
		{"skipped_not_trashed_since", result.SkippedNotTrashedSince},
		{"skipped_locked", result.SkippedLocked}, {"skipped_gone", result.SkippedGone},
		{"failed", result.Failed}, {"remaining", result.Remaining},
	} {
		fmt.Fprintf(w, "%s: %d\n", line.name, line.count)
	}
	for index, proposalID := range result.ProposalIDs {
		if index == maxBulkTextReopened {
			fmt.Fprintf(w, "... and %d more (use --json for the list)\n", len(result.ProposalIDs)-index)
			break
		}
		fmt.Fprintf(w, "%s: %s (old record %s)\n", verb, proposalID, result.RecordIDs[index])
	}
	printBulkFailures(w, result.Failures)
	if result.Reopened > 0 && !result.DryRun {
		fmt.Fprintf(w, "reopened proposals are pending again; promoting them creates new record ids: brain promote --source %s --project %s --yes\n",
			result.ConnectionID, result.ProjectID)
	}
}
