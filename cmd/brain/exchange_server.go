package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpclient"
	"github.com/levapveeskela/lv24-brain/internal/bootstrap"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/exchange"
)

// brain export / brain import in server mode (S4 §10): the archive is made
// and read by the server (POST /v1/export, POST /v1/import), which applies
// the caller's visibility, project access and audit rules.

// exchangeClient is the part of the server client the two commands use.
type exchangeClient interface {
	ExportArchive(ctx context.Context, opts httpclient.ExportOptions, dst io.Writer) (httpclient.ExportResult, error)
	ImportArchive(ctx context.Context, opts httpclient.ImportOptions, archive io.Reader) (exchange.ImportSummary, error)
}

// newExchangeClient builds the server client; tests replace it.
var newExchangeClient = func(cfg config.BrainConfig) (exchangeClient, error) {
	return bootstrap.NewServerClient(cfg)
}

// serverExportFlags are the flags of brain export that apply on a server.
type serverExportFlags struct {
	out, project, since, scope, reason string
	asJSON, includeSessions            bool
	// localOnly names the local-only flags that were set.
	localOnly []string
}

func runServerExport(cfg config.BrainConfig, flags serverExportFlags, stdout, stderr io.Writer) int {
	if len(flags.localOnly) > 0 {
		fmt.Fprintf(stderr, "brain export: %s %s not supported in server mode (ideas and memos stay on the machine that wrote them; scrub a local export instead)\n",
			strings.Join(flags.localOnly, ", "), pluralVerb(len(flags.localOnly)))
		return 2
	}
	if !strings.EqualFold(filepath.Ext(flags.out), ".zip") {
		fmt.Fprintln(stderr, "brain export: in server mode --out must be a .zip file")
		return 2
	}
	opts := httpclient.ExportOptions{Scope: flags.scope, ProjectID: flags.project, IncludeSessions: flags.includeSessions, Reason: flags.reason}
	if strings.TrimSpace(flags.since) != "" {
		since, err := time.Parse(time.RFC3339, flags.since)
		if err != nil {
			fmt.Fprintln(stderr, "brain export: --since must be an RFC 3339 timestamp")
			return 2
		}
		opts.Since = since
	}
	client, err := newExchangeClient(cfg)
	if err != nil {
		return reportError(stderr, "export", err)
	}
	manifest, err := downloadArchive(context.Background(), client, opts, flags.out)
	if err != nil {
		return reportError(stderr, "export", err)
	}
	if flags.asJSON {
		payload, _ := json.Marshal(map[string]any{
			"created": true, "records": manifest.Counts.Records, "projects": manifest.Counts.Projects,
			"omittedKinds": manifest.Scope.Omitted,
		})
		fmt.Fprintln(stdout, string(payload))
		return 0
	}
	fmt.Fprintf(stdout, "exported %d records, %d projects to %s\n", manifest.Counts.Records, manifest.Counts.Projects, flags.out)
	if len(manifest.Scope.Omitted) > 0 {
		fmt.Fprintf(stdout, "not included (the format cannot carry them yet): %s\n", strings.Join(manifest.Scope.Omitted, ", "))
	}
	return 0
}

func pluralVerb(n int) string {
	if n == 1 {
		return "is"
	}
	return "are"
}

// downloadArchive streams the export into a temporary file next to out,
// checks it is complete and valid, then moves it into place. A cut or
// invalid download never replaces out.
func downloadArchive(ctx context.Context, client exchangeClient, opts httpclient.ExportOptions, out string) (exchange.Manifest, error) {
	dir := filepath.Dir(out)
	temp, err := os.CreateTemp(dir, ".brain-export-*.zip.partial")
	if err != nil {
		return exchange.Manifest{}, err
	}
	tempPath := temp.Name()
	keep := false
	defer func() {
		_ = temp.Close()
		if !keep {
			_ = os.Remove(tempPath)
		}
	}()
	// A proxy may drop the completion trailer (result unconfirmed): the
	// archive verification below is what decides.
	result, err := client.ExportArchive(ctx, opts, temp)
	if err != nil {
		return exchange.Manifest{}, err
	}
	if err := temp.Sync(); err != nil {
		return exchange.Manifest{}, err
	}
	info, err := temp.Stat()
	if err != nil {
		return exchange.Manifest{}, err
	}
	bundle, err := exchange.ReadArchive(temp, info.Size(), exchange.DefaultArchiveLimits())
	if err != nil {
		return exchange.Manifest{}, fmt.Errorf("the server sent an archive that does not verify: %w", err)
	}
	if result.Confirmed && result.Records != len(bundle.Records) {
		return exchange.Manifest{}, fmt.Errorf("the server reported %d records, the archive holds %d", result.Records, len(bundle.Records))
	}
	if err := temp.Close(); err != nil {
		return exchange.Manifest{}, err
	}
	if err := os.Rename(tempPath, out); err != nil {
		return exchange.Manifest{}, err
	}
	keep = true
	return bundle.Manifest, nil
}

// serverImportFlags are the flags of brain import that apply on a server.
type serverImportFlags struct {
	from, visibility               string
	dryRun, asJSON, createProjects bool
}

func runServerImport(cfg config.BrainConfig, flags serverImportFlags, stdout, stderr io.Writer) int {
	info, err := os.Stat(flags.from)
	if err != nil {
		return reportError(stderr, "import", err)
	}
	if info.IsDir() || !strings.EqualFold(filepath.Ext(flags.from), ".zip") {
		fmt.Fprintln(stderr, "brain import: in server mode --from must be a .zip archive (make one with brain export --out <file>.zip)")
		return 2
	}
	file, err := os.Open(flags.from)
	if err != nil {
		return reportError(stderr, "import", err)
	}
	defer func() { _ = file.Close() }()
	client, err := newExchangeClient(cfg)
	if err != nil {
		return reportError(stderr, "import", err)
	}
	summary, err := client.ImportArchive(context.Background(), httpclient.ImportOptions{
		DryRun: flags.dryRun, CreateProjects: flags.createProjects, Visibility: flags.visibility,
	}, file)
	var incomplete *httpclient.ImportIncompleteError
	if errors.As(err, &incomplete) {
		printImportSummary(stdout, incomplete.Summary, flags.asJSON)
		return reportError(stderr, "import", errors.New(incomplete.Error()+"; run the same import again to finish it"))
	}
	if err != nil {
		return reportError(stderr, "import", err)
	}
	printImportSummary(stdout, summary, flags.asJSON)
	return 0
}

func printImportSummary(stdout io.Writer, summary exchange.ImportSummary, asJSON bool) {
	if asJSON {
		payload, _ := json.Marshal(summary)
		fmt.Fprintln(stdout, string(payload))
		return
	}
	if summary.DryRun {
		fmt.Fprintln(stdout, "dry run: nothing was written")
	}
	fmt.Fprintf(stdout, "created %d\nunchanged %d\nconflicts %d\nrefused %d\n",
		summary.Totals.Created, summary.Totals.Unchanged, summary.Totals.Conflicts, summary.Totals.Refused)
	fmt.Fprintf(stdout, "projects: created %d, existing %d, refused %d\n",
		summary.Projects.Created, summary.Projects.Existing, summary.Projects.Refused)
	kinds := make([]string, 0, len(summary.Kinds))
	for kind := range summary.Kinds {
		kinds = append(kinds, kind)
	}
	slices.Sort(kinds)
	for _, kind := range kinds {
		c := summary.Kinds[kind]
		fmt.Fprintf(stdout, "  %s: created %d, unchanged %d, conflicts %d, refused %d\n", kind, c.Created, c.Unchanged, c.Conflicts, c.Refused)
	}
	reasons := map[string]int{}
	for _, item := range summary.Items {
		if item.Action == exchange.ActionRefused {
			reasons[item.Reason]++
		}
	}
	for _, reason := range slices.Sorted(maps.Keys(reasons)) {
		fmt.Fprintf(stdout, "  refused %s: %d\n", reason, reasons[reason])
	}
	fmt.Fprintf(stdout, "visibility of new records: %s; created dates kept from the archive\n", summary.Visibility)
}
