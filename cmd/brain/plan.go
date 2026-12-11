package main

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/mcpserver"
)

// runPlan is `brain plan [project] [--json]`: the read-only backlog view of
// one project (S9 §6). The project resolves like every idea command.
func runPlan(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("plan", stderr)
	asJSON := fs.Bool("json", false, "print JSON")
	cfgPath := configFlag(fs)
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if len(positional) > 1 {
		fmt.Fprintln(stderr, "brain plan: expected at most one project")
		return 2
	}
	project := ""
	if len(positional) == 1 {
		if project, _, err = ideaProjectSelector(positional[0], false); err != nil {
			fmt.Fprintf(stderr, "brain plan: %v\n", err)
			return 2
		}
	}
	cfg, application, closeApp, code := newIdeaApp(*cfgPath, stderr, "plan")
	if code != 0 {
		return code
	}
	defer closeApp()
	plan, err := application.IdeaPlan(context.Background(), app.IdeaPlanOptions{ProjectID: project})
	if err != nil {
		return reportIdeaError(stderr, "plan", cfg.DataDir, err)
	}
	if *asJSON {
		return writeJSONReport(stdout, stderr, "plan", mcpserver.IdeaPlanView(plan))
	}
	fmt.Fprintln(stdout, app.RenderIdeaPlan(plan, time.Now()))
	return 0
}
