package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/user"
	"slices"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/bootstrap"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/exchange"
	"github.com/levapveeskela/lv24-brain/internal/scrub"
)

func runExport(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("export", stderr)
	out := fs.String("out", "", "output directory or .zip")
	project := fs.String("project", "", "project id")
	since := fs.String("since", "", "only records updated since")
	asJSON := fs.Bool("json", false, "print JSON")
	includeMemos := fs.Bool("include-memos", false, "also export memos (personal notes; off by default)")
	includeIdeas := fs.Bool("include-ideas", false, "also export ideas (off by default)")
	includeSessions := fs.Bool("include-sessions", false, "also export session records, never event logs (off by default)")
	scrubFlag := fs.Bool("scrub", false, "replace credentials and personal data with placeholders and print a scrub report (the bundle no longer round-trips)")
	strict := fs.Bool("strict", false, "with --scrub: drop every record in which a credential matched instead of replacing it")
	scope := fs.String("scope", "", "server mode: me (default), org or user:<id>; org and user need a superadmin")
	reason := fs.String("reason", "", "server mode: access reason sent as X-Access-Reason")
	cfgPath := configFlag(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*out) == "" {
		fmt.Fprintln(stderr, "brain export: --out is required")
		return 2
	}
	if *strict && !*scrubFlag {
		fmt.Fprintln(stderr, "brain export: --strict requires --scrub")
		return 2
	}
	cfg, err := loadRequiredConfig(*cfgPath)
	if err != nil {
		return reportError(stderr, "export", err)
	}
	if cfg.Mode == config.ModeServer {
		flags := serverExportFlags{out: *out, project: *project, since: *since, scope: *scope, reason: *reason,
			asJSON: *asJSON, includeSessions: *includeSessions}
		for name, set := range map[string]bool{"--include-memos": *includeMemos, "--include-ideas": *includeIdeas, "--scrub": *scrubFlag} {
			if set {
				flags.localOnly = append(flags.localOnly, name)
			}
		}
		slices.Sort(flags.localOnly)
		return runServerExport(cfg, flags, stdout, stderr)
	}
	if *scope != "" || *reason != "" {
		fmt.Fprintln(stderr, "brain export: --scope and --reason apply only in server mode")
		return 2
	}
	runtime, err := bootstrap.Build(cfg)
	if err != nil {
		return reportError(stderr, "export", err)
	}
	defer func() { _ = runtime.Close() }()
	src, ok := runtime.App.Store().(exchange.Source)
	if !ok {
		fmt.Fprintln(stderr, "brain export: store does not support exchange")
		return 1
	}
	var sinceTime time.Time
	if strings.TrimSpace(*since) != "" {
		// reuse parseRecordSince? simple RFC3339 or duration not; try parse
		if t, err := time.Parse(time.RFC3339, *since); err == nil {
			sinceTime = t.UTC()
		}
	}
	ctx := context.Background()
	manifest, err := exchange.Export(ctx, src, exchange.ExportOptions{
		Out:             *out,
		Project:         *project,
		Since:           sinceTime,
		JSON:            *asJSON,
		IncludeMemos:    *includeMemos,
		IncludeIdeas:    *includeIdeas,
		IncludeSessions: *includeSessions,
		Scrub:           exportScrubOptions(*scrubFlag, *strict, localNameSource()),
	})
	if err != nil {
		return reportError(stderr, "export", err)
	}
	if manifest.Scrub != nil {
		return printScrubbedExport(stdout, stderr, manifest, *out, *asJSON)
	}
	if *asJSON {
		fmt.Fprintf(stdout, "{\"created\":true,\"records\":%d}\n", manifest.Counts.Records)
	} else {
		fmt.Fprintf(stdout, "exported %d records, %d projects to %s\n", manifest.Counts.Records, manifest.Counts.Projects, *out)
	}
	return 0
}

// localNames are the host and account names of this machine.
type localNames struct {
	Host        string // host name as the OS reports it, possibly qualified
	Username    string // account name, possibly DOMAIN\name
	DisplayName string
}

// localNameSource reads the local names; tests replace it so they do not
// depend on the machine they run on.
var localNameSource = func() localNames {
	var names localNames
	if host, err := os.Hostname(); err == nil {
		names.Host = host
	}
	if account, err := user.Current(); err == nil {
		names.Username = account.Username
		names.DisplayName = account.Name
	}
	return names
}

// exportScrubOptions returns nil without --scrub, so the default export path
// is untouched. The local host and account names are known names: they are
// the most likely to appear in paths and prose of this machine's records.
// Generic names among them (runner, admin, ...) are ignored by the scrubber.
func exportScrubOptions(enabled, strict bool, names localNames) *scrub.Options {
	if !enabled {
		return nil
	}
	opts := &scrub.Options{Strict: strict}
	if names.Host != "" {
		opts.KnownHosts = append(opts.KnownHosts, names.Host)
		if short, _, found := strings.Cut(names.Host, "."); found {
			opts.KnownHosts = append(opts.KnownHosts, short)
		}
	}
	if name := names.Username; name != "" {
		if i := strings.LastIndexAny(name, `\/`); i >= 0 {
			name = name[i+1:]
		}
		opts.KnownUsers = append(opts.KnownUsers, name)
	}
	if names.DisplayName != "" {
		opts.KnownUsers = append(opts.KnownUsers, names.DisplayName)
	}
	return opts
}

// printScrubbedExport prints the result of export --scrub: the usual line and
// the scrub report, as text or as one JSON object.
func printScrubbedExport(stdout, stderr io.Writer, manifest exchange.Manifest, out string, asJSON bool) int {
	if asJSON {
		payload := struct {
			Created bool          `json:"created"`
			Records int           `json:"records"`
			Scrub   *scrub.Report `json:"scrub"`
		}{Created: true, Records: manifest.Counts.Records, Scrub: manifest.Scrub}
		b, err := json.Marshal(payload)
		if err != nil {
			return reportError(stderr, "export", err)
		}
		fmt.Fprintln(stdout, string(b))
		return 0
	}
	fmt.Fprintf(stdout, "exported %d records, %d projects to %s\n", manifest.Counts.Records, manifest.Counts.Projects, out)
	if err := manifest.Scrub.WriteText(stdout, "lines"); err != nil {
		return reportError(stderr, "export", err)
	}
	return 0
}

func runImport(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("import", stderr)
	from := fs.String("from", "", "input directory or .zip")
	dryRun := fs.Bool("dry-run", false, "report without writing")
	asJSON := fs.Bool("json", false, "print JSON")
	createProjects := fs.Bool("create-projects", false, "create missing projects")
	rollback := fs.String("rollback", "", "rollback manifest")
	visibility := fs.String("visibility", "", "server mode: visibility of the imported records (private by default, project, org)")
	cfgPath := configFlag(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*rollback) != "" {
		// basic: not implemented; delegate to message
		fmt.Fprintln(stderr, "brain import: --rollback is not supported in this build")
		return 2
	}
	if strings.TrimSpace(*from) == "" {
		fmt.Fprintln(stderr, "brain import: --from is required")
		return 2
	}
	cfg, err := loadRequiredConfig(*cfgPath)
	if err != nil {
		return reportError(stderr, "import", err)
	}
	if cfg.Mode == config.ModeServer {
		return runServerImport(cfg, serverImportFlags{from: *from, visibility: *visibility,
			dryRun: *dryRun, asJSON: *asJSON, createProjects: *createProjects}, stdout, stderr)
	}
	if *visibility != "" {
		fmt.Fprintln(stderr, "brain import: --visibility applies only in server mode")
		return 2
	}
	runtime, err := bootstrap.Build(cfg)
	if err != nil {
		return reportError(stderr, "import", err)
	}
	defer func() { _ = runtime.Close() }()
	dst, ok := runtime.App.Store().(exchange.Source)
	if !ok {
		fmt.Fprintln(stderr, "brain import: store does not support exchange")
		return 1
	}
	ctx := context.Background()
	report, err := exchange.Import(ctx, dst, exchange.ImportOptions{
		From:           *from,
		DryRun:         *dryRun,
		JSON:           *asJSON,
		CreateProjects: *createProjects,
	})
	if err != nil {
		return reportError(stderr, "import", err)
	}
	if *asJSON {
		b, _ := json.Marshal(report)
		fmt.Fprintln(stdout, string(b))
	} else {
		fmt.Fprintf(stdout, "created %d\nunchanged %d\nconflicts %d\nquarantined %d\nskipped %d\n", report.Created, report.Unchanged, report.Conflicts, report.Quarantined, report.Skipped)
	}
	return 0
}
