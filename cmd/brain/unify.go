package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/connectorbuild"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// runUnify dispatches `brain unify`: reports on memory imported from other
// stores (spec S3 §4.3).
func runUnify(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUnifyUsage(stderr)
		return 2
	}
	action, rest := args[0], args[1:]
	switch action {
	case "help", "-h", "--help":
		printUnifyUsage(stdout)
		return 0
	case "report":
		return runUnifyReport(rest, stdout, stderr)
	case "verify":
		return runUnifyVerify(rest, stdout, stderr)
	case "relations":
		return runUnifyRelations(rest, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "brain unify: unknown action %q\n\n", action)
		printUnifyUsage(stderr)
		return 2
	}
}

func printUnifyUsage(w io.Writer) {
	fmt.Fprint(w, `Report on memory imported from other memory and vector stores.

Usage:
  brain unify report [--source <connection>] [--project <id>] [--json]
  brain unify verify --source <connection> [--project <id>] [--sample N] [--seed N]
                     [--fingerprint | --expect-fingerprint <hex>]
                     [--expect-stage proposed|promoted] [--json]
  brain unify relations --source <connection> [--project <id>] (--dry-run | --yes)
                        [--allow-protected] [--json]

Per memory connection: raw items read (live, tombstoned) and the last run;
a dry run of the memory digest (duplicates, near duplicates, too short,
would be proposed); stored proposals by status; with embeddings enabled, the
vectors of the promoted records (reused from the store, re-embedded, not
embedded yet) and the space the store reports. Nothing is written.

verify answers whether one memory connection was read completely and nothing
was lost on the way to records: the digest dry run accounts for every item,
the store's own count matches the raw zone, the newest run changed nothing,
and (--sample) promoted records keep their memory text; --fingerprint prints
the store's file fingerprint, --expect-fingerprint compares it, and
--expect-stage proposed|promoted fails while memories lack a proposal (or,
for promoted, proposals still wait for promote or dismiss). Exit 0 when
every check passes or does not apply, 1 when one fails, 2 on a usage error.
relations writes the relations the store keeps between memories as brain
relations between the promoted records (the only writing action here):
--dry-run counts, --yes writes. Exit 0 when nothing failed, 1 when a write
failed, 2 on a usage error, 130 when interrupted.
See docs/import-memory.md.
`)
}

func runUnifyReport(args []string, stdout, stderr io.Writer) int {
	flags := newFlagSet("unify report", stderr)
	source := flags.String("source", "", "one memory connection (default: every memory connection)")
	project := flags.String("project", "", "project of the digest dry run and the proposals (default: resolved per connection)")
	asJSON := flags.Bool("json", false, "print JSON")
	maxNew := flags.Int("max-new", -1, "gate: exit 1 when the digest would propose more than N items (overlap new = WOULD), "+
		"or when a listed connection has a problem; 0 for a store imported before")
	cfgPath := configFlag(flags)
	positional, err := parseInterspersed(flags, args)
	if err != nil {
		return 2
	}
	if !expectArgs("unify report", positional, 0, "no arguments", stderr) {
		return 2
	}
	if flagSeen(flags, "max-new") && *maxNew < 0 {
		fmt.Fprintln(stderr, "brain unify report: --max-new must not be negative")
		return 2
	}
	cfg, err := loadRequiredConfig(*cfgPath)
	if err != nil {
		return reportError(stderr, "unify report", err)
	}
	if cfg.Mode == config.ModeServer {
		// Like `brain digest --source`: the raw zone and the proposals live
		// in the data directory of a local or git brain.
		fmt.Fprintln(stderr, "brain unify report: needs local or git mode; run it on the machine that owns the data dir")
		return 2
	}
	runtime, err := buildRuntime(cfg)
	if err != nil {
		return reportError(stderr, "unify report", err)
	}
	defer func() { _ = runtime.Close() }()

	// Ctrl-C or SIGTERM cancels, as `brain index --vectors` does.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	report, err := runtime.App.UnifyReport(ctx, app.UnifyReportOptions{
		ConnectionID:    *source,
		ProjectID:       *project,
		MemoryProviders: connectorbuild.Builtin().ProvidersEmitting(domain.ItemMemory),
		Runs:            runtime.RunStore,
	})
	if err != nil {
		if errors.Is(err, domain.ErrValidation) {
			fmt.Fprintf(stderr, "brain unify report: %v\n", err)
			return 2
		}
		return reportError(stderr, "unify report", err)
	}
	code := 0
	if *asJSON {
		code = writeJSONReport(stdout, stderr, "unify report", report)
	} else {
		_, _ = io.WriteString(stdout, renderUnifyReport(report))
	}
	if code == 0 && *maxNew >= 0 && !maxNewGate(report, *maxNew, stderr) {
		return 1
	}
	return code
}

// maxNewGate applies --max-new: every listed connection must have run its
// digest (a connection with a problem has no overlap, so it would pass
// silently) to the end (a truncated dry run counts only part of the items),
// and the new items over all of them must be at most maxNew.
func maxNewGate(report app.UnifyReport, maxNew int, stderr io.Writer) bool {
	for _, connection := range report.Connections {
		if connection.Problem != "" {
			fmt.Fprintf(stderr, "brain unify report: --max-new cannot pass: connection %s has a problem (%s)\n",
				connection.ConnectionID, connection.Problem)
			return false
		}
		if connection.Digest.Truncated {
			fmt.Fprintf(stderr, "brain unify report: --max-new cannot pass: the digest dry run of connection %s stopped at its limit, "+
				"so its new count is only a lower bound; run the report again\n", connection.ConnectionID)
			return false
		}
	}
	if report.Totals.Digest.Truncated {
		fmt.Fprint(stderr, "brain unify report: --max-new cannot pass: a digest dry run stopped at its limit, "+
			"so the new count is only a lower bound; run the report again\n")
		return false
	}
	if report.Totals.Overlap.New > maxNew {
		fmt.Fprintf(stderr, "brain unify report: %d items are new (the digest would propose them), more than --max-new %d; "+
			"check the project map before the digest (see docs/migrate-rag.md)\n", report.Totals.Overlap.New, maxNew)
		return false
	}
	return true
}

// flagSeen reports whether the flag name was set on the command line.
func flagSeen(flags *flag.FlagSet, name string) bool {
	seen := false
	flags.Visit(func(f *flag.Flag) { seen = seen || f.Name == name })
	return seen
}

// renderUnifyReport is the text output: one table row per connection, a
// totals row, then the per-connection details (last run, space, problems).
func renderUnifyReport(report app.UnifyReport) string {
	var b bytes.Buffer
	vectorsOn := report.Vectors.Status == app.UnifyVectorsOn
	fmt.Fprintf(&b, "brain unify report — %d memory connection(s)\n", len(report.Connections))
	if vectorsOn {
		fmt.Fprintf(&b, "vectors: on (active space %s)\n", formatVectorSpace(*report.Vectors.ActiveSpace))
	} else {
		fmt.Fprintf(&b, "vectors: off (%s)\n", report.Vectors.Reason)
	}
	if len(report.Connections) == 0 {
		b.WriteString("\nno memory connection; add one with brain connection add (see docs/import-memory.md)\n")
		return b.String()
	}
	b.WriteString("\n")
	table := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "CONNECTION\tPROVIDER\tPROJECT\tREAD\tTOMB\tDUP\tELSEWHERE\tREMOVED\tSHORT\tSKIP\tWOULD\tNEAR (VEC)\tPENDING\tPROMOTED\tDISMISSED\tSTALE\tREUSED\tRE-EMB\tNOT-EMB")
	for _, entry := range report.Connections {
		reused, reembedded, missing := "off", "off", "off"
		if entry.Vectors != nil {
			reused, reembedded, missing = strconv.Itoa(entry.Vectors.Reused), strconv.Itoa(entry.Vectors.ReEmbedded), strconv.Itoa(entry.Vectors.NotEmbedded)
		} else if vectorsOn {
			reused, reembedded, missing = "-", "-", "-"
		}
		writeUnifyRow(table, entry.ConnectionID, entry.Provider, valueOr(entry.ProjectID, "-"), entry.Items, entry.Digest, entry.Proposals,
			reused, reembedded, missing)
	}
	totals := report.Totals
	reused, reembedded, missing := "off", "off", "off"
	if totals.Vectors != nil {
		reused, reembedded, missing = strconv.Itoa(totals.Vectors.Reused), strconv.Itoa(totals.Vectors.ReEmbedded), strconv.Itoa(totals.Vectors.NotEmbedded)
	}
	writeUnifyRow(table, "total", "", "", totals.Items, totals.Digest, totals.Proposals, reused, reembedded, missing)
	_ = table.Flush()
	b.WriteString("\n")
	for _, entry := range report.Connections {
		renderUnifyDetails(&b, entry)
	}
	b.WriteString("\nREAD/TOMB: raw items live/tombstoned. DUP, SHORT, SKIP, WOULD: memory digest dry run over the\n" +
		"live items; DUP + ELSEWHERE + REMOVED + SHORT + SKIP + WOULD = READ (WOULD+ = the dry run hit its\n" +
		"limit). ELSEWHERE: a live record of another project already carries the memory; REMOVED: only\n" +
		"trashed records carry it (neither is proposed; digest --propose-removed proposes REMOVED). NEAR (VEC): the\n" +
		"part of WOULD marked near duplicate (VEC = found by vector). PENDING..STALE: stored proposals.\n" +
		"REUSED/RE-EMB/NOT-EMB: current vectors of the promoted records in the active space.\n" +
		"overlap (details): the same dry run by where each memory already is; its new = WOULD.\n")
	return b.String()
}

func writeUnifyRow(w io.Writer, connection, provider, project string, items app.UnifyItems, digest app.UnifyDigest,
	proposals app.UnifyProposals, reused, reembedded, missing string) {
	would := strconv.Itoa(digest.WouldPropose)
	if digest.Truncated {
		would += "+"
	}
	fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%s\t%d (%d)\t%d\t%d\t%d\t%d\t%s\t%s\t%s\n",
		connection, provider, project, items.Live, items.Tombstoned,
		digest.Duplicates, digest.ImportedElsewhere, digest.RemovedEarlier, digest.TooShort, digest.Skipped, would, digest.NearDuplicates, digest.VectorNearDuplicates,
		proposals.Pending, proposals.Promoted, proposals.Dismissed, proposals.Stale, reused, reembedded, missing)
}

func renderUnifyDetails(b *bytes.Buffer, entry app.UnifyConnection) {
	var parts []string
	if run := entry.LastRun; run != nil {
		parts = append(parts, fmt.Sprintf("last run %s %s (%d seen, %d new or changed, %d deleted)",
			formatCatchupTime(run.StartedAt), run.Status, run.Seen, run.Upserted, run.Deleted))
	} else {
		parts = append(parts, "no recorded run")
	}
	if signal := entry.Digest.VectorSignal; signal != nil {
		parts = append(parts, "vector signal "+vectorSignalLabel(*signal))
	}
	if vectors := entry.Vectors; vectors != nil {
		space := "unknown"
		if !vectors.SourceSpace.IsZero() {
			space = formatVectorSpace(vectors.SourceSpace)
		}
		parts = append(parts, fmt.Sprintf("source space %s (%s)", space, vectors.SpaceStatus))
		if vectors.Note != "" {
			parts = append(parts, vectors.Note)
		}
	}
	if entry.Stage != "" {
		parts = append(parts, "stage "+entry.Stage)
	}
	if o := entry.Overlap; o != nil {
		parts = append(parts, fmt.Sprintf("overlap: %d live in the project, %d live in other projects, %d only in the trash, "+
			"%d new, %d too short, %d skipped", o.LiveInProject, o.LiveElsewhere, o.TrashOnly, o.New, o.TooShort, o.Skipped))
	}
	if entry.Problem != "" {
		parts = append(parts, "digest not run: "+entry.Problem)
	}
	fmt.Fprintf(b, "%s: %s\n", entry.ConnectionID, strings.Join(parts, "; "))
}

// formatVectorSpace prints model/dim/metric and "unnormalised" when the
// vectors are not unit length.
func formatVectorSpace(space domain.VectorSpace) string {
	out := fmt.Sprintf("%s/%d/%s", space.Model, space.Dim, space.Metric)
	if !space.Normalised {
		out += "/unnormalised"
	}
	return out
}
