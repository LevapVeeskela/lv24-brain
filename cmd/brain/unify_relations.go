package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/connectorbuild"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// runUnifyRelations runs `brain unify relations`: the relations a memory
// store keeps between its memories become brain relations between the
// promoted records. Exit 0: nothing failed; 1: a write failed or the run could
// not start; 2: usage error (unknown connection or project, a source without
// relations, a protected project without --allow-protected, missing --yes,
// server mode); 130: interrupted.
func runUnifyRelations(args []string, stdout, stderr io.Writer) int {
	flags := newFlagSet("unify relations", stderr)
	source := flags.String("source", "", "the memory connection whose relations are imported (required)")
	project := flags.String("project", "", "project of both ends (default: the connection's only mapped project)")
	dryRun := flags.Bool("dry-run", false, "count what would be written and write nothing")
	allowProtected := flags.Bool("allow-protected", false, "write even though limits.protected_projects or limits.protected_globs protect the project")
	yes := flags.Bool("yes", false, "confirm the write")
	asJSON := flags.Bool("json", false, "print JSON")
	cfgPath := configFlag(flags)
	positional, err := parseInterspersed(flags, args)
	if err != nil {
		return 2
	}
	if !expectArgs("unify relations", positional, 0, "no arguments", stderr) {
		return 2
	}
	if strings.TrimSpace(*source) == "" {
		fmt.Fprintln(stderr, "brain unify relations: --source <connection> is required")
		return 2
	}
	if !*yes && !*dryRun {
		fmt.Fprintln(stderr, "brain unify relations: needs --yes to write (or --dry-run to preview)")
		return 2
	}
	cfg, err := loadRequiredConfig(*cfgPath)
	if err != nil {
		return reportError(stderr, "unify relations", err)
	}
	if cfg.Mode == config.ModeServer {
		fmt.Fprintln(stderr, "brain unify relations: needs local or git mode; run it on the machine that owns the data dir")
		return 2
	}
	runtime, err := buildRuntime(cfg)
	if err != nil {
		return reportError(stderr, "unify relations", err)
	}
	defer func() { _ = runtime.Close() }()
	ctx, stop := bulkSignalContext()
	defer stop()
	result, err := runtime.App.UnifyRelations(ctx, app.UnifyRelationsOptions{
		ConnectionID: strings.TrimSpace(*source), ProjectID: strings.TrimSpace(*project), DryRun: *dryRun,
		AllowProtected:  *allowProtected,
		MemoryProviders: connectorbuild.Builtin().ProvidersEmitting(domain.ItemMemory),
		Sources:         runtime.Sources,
	})
	if err != nil {
		var protected *domain.ProtectedError
		if errors.Is(err, domain.ErrValidation) || errors.As(err, &protected) {
			fmt.Fprintf(stderr, "brain unify relations: %v\n", err)
			return 2
		}
		return reportError(stderr, "unify relations", err)
	}
	if *asJSON {
		if code := writeJSONReport(stdout, stderr, "unify relations", result); code != 0 {
			return code
		}
	} else {
		_, _ = io.WriteString(stdout, renderUnifyRelations(result))
	}
	return bulkExit(stderr, "unify relations", result.Interrupted, result.Failed)
}

// renderUnifyRelations is the text summary: counts only, no memory text.
func renderUnifyRelations(result app.UnifyRelationsResult) string {
	var b bytes.Buffer
	mode := ""
	if result.DryRun {
		mode = " (dry run: nothing written)"
	}
	fmt.Fprintf(&b, "brain unify relations — %s, project %s%s\n", result.ConnectionID, result.ProjectID, mode)
	if result.NoRelations {
		b.WriteString("the store keeps no relations between memories\n")
		return b.String()
	}
	rows := []struct {
		name  string
		value int
	}{
		{"read", result.Read}, {"written", result.Written}, {"replaced pending", result.ReplacedPending},
		{"already", result.Already},
		{"kept existing", result.KeptExisting}, {"unresolved", result.Unresolved},
		{"skipped unjudged", result.SkippedUnjudged}, {"skipped orphaned", result.SkippedOrphaned},
		{"skipped superseded", result.SkippedSuperseded}, {"skipped unknown verb", result.SkippedUnknownVerb},
		{"rejected invalid", result.RejectedInvalid},
		{"failed", result.Failed}, {"remaining", result.Remaining}, {"records changed", result.RecordsChanged},
	}
	for _, row := range rows {
		fmt.Fprintf(&b, "  %-21s %d\n", row.name, row.value)
	}
	if len(result.WrittenByVerb) > 0 {
		verbs := make([]string, 0, len(result.WrittenByVerb))
		for verb := range result.WrittenByVerb {
			verbs = append(verbs, verb)
		}
		sort.Strings(verbs)
		parts := make([]string, len(verbs))
		for index, verb := range verbs {
			parts[index] = fmt.Sprintf("%s=%d", verb, result.WrittenByVerb[verb])
		}
		fmt.Fprintf(&b, "  by verb: %s\n", strings.Join(parts, " "))
	}
	if len(result.FailedRecords) > 0 {
		fmt.Fprintf(&b, "failed records: %s\n", strings.Join(result.FailedRecords, ", "))
	}
	return b.String()
}
