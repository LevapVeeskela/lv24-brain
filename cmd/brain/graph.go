package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/graphformat"
	"github.com/levapveeskela/lv24-brain/internal/mcpserver"
)

// runGraph dispatches `brain graph`. It is the knowledge graph of curated
// memory; `brain graphs` (plural) refreshes external code graphs.
func runGraph(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printGraphUsage(stderr)
		return 2
	}
	action, rest := args[0], args[1:]
	switch action {
	case "help", "-h", "--help":
		printGraphUsage(stdout)
		return 0
	case "export":
		return runGraphExport(rest, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "brain graph: unknown action %q\n\n", action)
		printGraphUsage(stderr)
		return 2
	}
}

func printGraphUsage(w io.Writer) {
	fmt.Fprintf(w, `Export the knowledge graph of curated memory (records, sessions, takeaways,
tags and their relations). For code graphs see brain graphs and brain code.

Usage:
  brain graph export --format %s [flags]

Flags:
  --project P          one project (id, alias or path); default every project
  --kinds a,b          node kinds: %s
  --since 7d|DATE      only records, sessions and takeaways changed since
  --max-nodes N        cap the node count (0 = no cap) and the edges at 4*N; ranked by degree, then recency
  --out FILE           write the document atomically to FILE and print a summary
  --include-superseded also export records whose validity ended
  --include-unreviewed also export quarantined records and proposed takeaways

Without --out the document is the only output on stdout. See docs/graph-export.md.
`, strings.Join(graphformat.Formats(), "|"), strings.Join(domain.KnowledgeGraphNodeKinds(), ", "))
}

func runGraphExport(args []string, stdout, stderr io.Writer) int {
	flags := newFlagSet("graph export", stderr)
	project := flags.String("project", "", "project id, alias or checkout path (default: every project)")
	kinds := flags.String("kinds", "", "comma-separated node kinds: "+strings.Join(domain.KnowledgeGraphNodeKinds(), ", "))
	since := flags.String("since", "", "only records, sessions and takeaways changed since: 24h, 7d, 2w, a date or an RFC3339 time")
	format := flags.String("format", "", "output format: "+strings.Join(graphformat.Formats(), ", "))
	out := flags.String("out", "", "write the document atomically to this file")
	maxNodes := flags.Int("max-nodes", 0, "cap the node count (0 = no cap)")
	includeSuperseded := flags.Bool("include-superseded", false, "also export records whose validity ended")
	includeUnreviewed := flags.Bool("include-unreviewed", false, "also export quarantined records and proposed takeaways")
	cfgPath := configFlag(flags)
	positional, err := parseInterspersed(flags, args)
	if err != nil {
		return 2
	}
	if !expectArgs("graph export", positional, 0, "no arguments", stderr) {
		return 2
	}
	opts, code := graphExportOptions(stderr, *format, *kinds, *since, *maxNodes)
	if code != 0 {
		return code
	}
	opts.ProjectID = strings.TrimSpace(*project)
	opts.IncludeSuperseded, opts.IncludeUnreviewed = *includeSuperseded, *includeUnreviewed
	_, application, closeApp, code := newIdeaApp(*cfgPath, stderr, "graph export")
	if code != 0 {
		return code
	}
	defer closeApp()
	graph, err := application.KnowledgeGraph(context.Background(), opts)
	if err != nil {
		return reportError(stderr, "graph export", err)
	}
	warnUnavailableGraphKinds(stderr, graph)
	if strings.TrimSpace(*out) == "" {
		if err := graphformat.Write(stdout, *format, graph); err != nil {
			return reportError(stderr, "graph export", err)
		}
		return 0
	}
	var document bytes.Buffer
	if err := graphformat.Write(&document, *format, graph); err != nil {
		return reportError(stderr, "graph export", err)
	}
	if err := writeGraphFile(*out, document.Bytes()); err != nil {
		return reportError(stderr, "graph export", err)
	}
	fmt.Fprintf(stdout, "wrote %s: nodes=%d edges=%d truncated=%t\n", *out, graph.Stats.Nodes, graph.Stats.Edges, graph.Truncated)
	return 0
}

// graphExportOptions validates the flags that need no configuration; a bad
// value is a usage error (exit 2).
func graphExportOptions(stderr io.Writer, format, kinds, since string, maxNodes int) (app.KnowledgeGraphOptions, int) {
	switch {
	case strings.TrimSpace(format) == "":
		fmt.Fprintf(stderr, "brain graph export: --format is required (%s)\n", strings.Join(graphformat.Formats(), ", "))
		return app.KnowledgeGraphOptions{}, 2
	case !graphformat.Valid(format):
		fmt.Fprintf(stderr, "brain graph export: unknown --format %q (%s)\n", format, strings.Join(graphformat.Formats(), ", "))
		return app.KnowledgeGraphOptions{}, 2
	case maxNodes < 0:
		fmt.Fprintln(stderr, "brain graph export: --max-nodes must not be negative")
		return app.KnowledgeGraphOptions{}, 2
	}
	parsedKinds, err := domain.ParseGraphKinds(splitList(kinds))
	if err != nil {
		fmt.Fprintf(stderr, "brain graph export: --kinds: %v\n", err)
		return app.KnowledgeGraphOptions{}, 2
	}
	sinceTime, err := domain.ParseSince(since, time.Now())
	if err != nil {
		fmt.Fprintf(stderr, "brain graph export: --since: %v\n", err)
		return app.KnowledgeGraphOptions{}, 2
	}
	return app.KnowledgeGraphOptions{Kinds: parsedKinds, Since: sinceTime, MaxNodes: maxNodes}, 0
}

// writeGraphFile replaces path atomically (temporary file in the same
// directory, then rename). It refuses a symbolic link or a directory at path
// rather than following or replacing it.
func writeGraphFile(path string, data []byte) (err error) {
	if info, statErr := os.Lstat(path); statErr == nil {
		if info.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("--out %s is a symbolic link; refusing to follow it", path)
		}
		if info.IsDir() {
			return fmt.Errorf("--out %s is a directory", path)
		}
	} else if !errors.Is(statErr, fs.ErrNotExist) {
		return statErr
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	if _, err = tmp.Write(data); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// warnUnavailableGraphKinds prints one stderr line when requested kinds could
// not be read (sessions and takeaways in server mode), so an empty kind is
// never mistaken for no data. stdout stays the document.
func warnUnavailableGraphKinds(stderr io.Writer, graph domain.KnowledgeGraph) {
	if len(graph.Stats.UnavailableKinds) == 0 {
		return
	}
	fmt.Fprintf(stderr, "brain graph export: warning: %s not available in this mode; the graph has none of them\n",
		strings.Join(graph.Stats.UnavailableKinds, ", "))
}

// KnowledgeGraph implements mcpserver.KnowledgeGraphBackend.
func (b mcpBackend) KnowledgeGraph(ctx context.Context, query mcpserver.KnowledgeGraphQuery) (domain.KnowledgeGraph, error) {
	return b.app.KnowledgeGraph(ctx, app.KnowledgeGraphOptions{
		ProjectID: query.ProjectID, Kinds: query.Kinds, Since: query.Since, MaxNodes: query.MaxNodes,
	})
}
