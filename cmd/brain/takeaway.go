package main

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ideasview"
	"github.com/levapveeskela/lv24-brain/internal/takeawaysview"
)

// `brain takeaway list|show|accept|reject|retire|promote`: the review surface
// of takeaways (spec S2 §7). The CLI acts as a person: every status change and
// promotion passes the human reviewer, never a value read from input.

func runTakeaway(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printTakeawayUsage(stderr)
		return 2
	}
	action, rest := args[0], args[1:]
	switch action {
	case "help", "-h", "--help":
		printTakeawayUsage(stdout)
		return 0
	case "list":
		return runTakeawayList(rest, stdout, stderr)
	case "show":
		return runTakeawayShow(rest, stdout, stderr)
	case "accept":
		return runTakeawayStatus(rest, "accept", domain.TakeawayAccepted, stdout, stderr)
	case "reject":
		return runTakeawayStatus(rest, "reject", domain.TakeawayRejected, stdout, stderr)
	case "retire":
		return runTakeawayStatus(rest, "retire", domain.TakeawayRetired, stdout, stderr)
	case "promote":
		return runTakeawayPromote(rest, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "brain takeaway: unknown action %q\n\n", action)
		printTakeawayUsage(stderr)
		return 2
	}
}

func printTakeawayUsage(w io.Writer) {
	fmt.Fprint(w, `Review takeaways: lessons agents drew from their sessions.

Usage:
  brain takeaway <action> [flags]

Actions:
  list     List takeaways (--project, --global, --polarity, --status, --scope, --limit)
  show     Print one takeaway with its body and evidence
  accept   Accept a takeaway as a person (reviewed, trust verified)
  reject   Reject a proposed takeaway
  retire   Retire an accepted takeaway that stopped being true
  promote  Copy an accepted project takeaway to the global takeaways (--global)

Only accepted takeaways reach session start (## Lessons) and brain context.
`)
}

func runTakeawayList(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("takeaway list", stderr)
	project := fs.String("project", "", "project id, alias or checkout path (default: every project and the global takeaways)")
	global := fs.Bool("global", false, "with --project, also list the global takeaways; alone, list only the global ones")
	polarity := fs.String("polarity", "", "only takeaways of this polarity: positive or negative")
	status := fs.String("status", "", "only takeaways with this status: proposed, accepted, rejected or retired")
	scope := fs.String("scope", "", "only takeaways of this scope: project, harness or global")
	limit := fs.Int("limit", app.DefaultTakeawayListLimit, fmt.Sprintf("maximum rows, 1..%d", app.MaxTakeawayListLimit))
	asJSON := fs.Bool("json", false, "print JSON")
	cfgPath := configFlag(fs)
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if !expectArgs("takeaway list", positional, 0, "no arguments", stderr) {
		return 2
	}
	if *limit < 1 || *limit > app.MaxTakeawayListLimit {
		fmt.Fprintf(stderr, "brain takeaway list: --limit must be between 1 and %d\n", app.MaxTakeawayListLimit)
		return 2
	}
	opts := app.TakeawayListOptions{ProjectID: strings.TrimSpace(*project), IncludeGlobal: *global, Limit: *limit}
	opts.Polarity, opts.Status, opts.Scope = takeawaysview.Filters(*polarity, *status, *scope)
	if opts.ProjectID == "" && *global {
		opts.IncludeGlobal, opts.Scope = false, takeawayGlobalScope(opts.Scope)
	}
	cfg, application, closeApp, code := newIdeaApp(*cfgPath, stderr, "takeaway list")
	if code != 0 {
		return code
	}
	defer closeApp()
	result, err := application.ListTakeaways(context.Background(), opts)
	if err != nil {
		return reportReflectError(stderr, "takeaway list", cfg.DataDir, err)
	}
	problems := ideasview.Problems(cfg.DataDir, result.Problems)
	if *asJSON {
		return writeJSONReport(stdout, stderr, "takeaway list", takeawaysview.List{
			Takeaways: takeawaysview.Rows(result.Takeaways), Problems: problems,
		})
	}
	printTakeawayList(stdout, result.Takeaways, problems)
	return 0
}

// takeawayGlobalScope narrows a bare --global to the global scope; an
// explicit other --scope then matches nothing, as asked.
func takeawayGlobalScope(scope domain.TakeawayScope) domain.TakeawayScope {
	if scope == "" {
		return domain.TakeawayScopeGlobal
	}
	return scope
}

func printTakeawayList(w io.Writer, takeaways []domain.Takeaway, problems []ideasview.Problem) {
	if len(takeaways) == 0 {
		fmt.Fprintln(w, "no takeaways")
	}
	for _, t := range takeaways {
		fmt.Fprintln(w, takeawaysview.Line(t))
	}
	if len(problems) > 0 {
		fmt.Fprintln(w, "PROBLEMS")
		for _, problem := range problems {
			fmt.Fprintf(w, "  %s: %s\n", problem.Path, problem.Reason)
		}
	}
}

func runTakeawayShow(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("takeaway show", stderr)
	project := fs.String("project", "", "project id, alias or checkout path (default: look everywhere)")
	asJSON := fs.Bool("json", false, "print JSON")
	cfgPath := configFlag(fs)
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if !expectArgs("takeaway show", positional, 1, "<takeaway-id>", stderr) {
		return 2
	}
	cfg, application, closeApp, code := newIdeaApp(*cfgPath, stderr, "takeaway show")
	if code != 0 {
		return code
	}
	defer closeApp()
	takeaway, err := application.GetTakeaway(context.Background(), *project, positional[0])
	if err != nil {
		return reportReflectError(stderr, "takeaway show", cfg.DataDir, err)
	}
	if *asJSON {
		return writeJSONReport(stdout, stderr, "takeaway show", takeawaysview.Write{Takeaway: takeawaysview.RowOf(takeaway, true)})
	}
	printTakeawayDetail(stdout, takeaway)
	return 0
}

func printTakeawayDetail(w io.Writer, t domain.Takeaway) {
	project := t.ProjectID
	if project == "" {
		project = "(global)"
	}
	fmt.Fprintf(w, "%s [%s] %s %s, scope %s, project %s\n", t.ID, t.Status, t.Polarity, t.Category, t.Scope, project)
	fmt.Fprintf(w, "trigger:        %s\n", t.Trigger)
	fmt.Fprintf(w, "recommendation: %s\n", t.Recommendation)
	fmt.Fprintf(w, "confidence %.2f, seen %d, helpful +%d/-%d\n", t.Confidence, t.Seen, t.Helpful.Up, t.Helpful.Down)
	fmt.Fprintf(w, "origin %s, reviewed %t, trust %s; session %s (%s) %s\n", t.Origin, t.Reviewed, t.Trust,
		t.Session, t.Harness, t.Model)
	for _, evidence := range t.Evidence {
		fmt.Fprintf(w, "evidence: %s %s\n", evidence.Kind, evidence.ID)
	}
	if len(t.ReinforcedBy) > 0 {
		fmt.Fprintf(w, "reinforced by: %s\n", strings.Join(t.ReinforcedBy, ", "))
	}
	fmt.Fprintf(w, "path: %s\n", takeawaysview.StoragePath(t))
	if strings.TrimSpace(t.Body) != "" {
		fmt.Fprintf(w, "\n%s\n", t.Body)
	}
}

func runTakeawayStatus(args []string, verb string, status domain.TakeawayStatus, stdout, stderr io.Writer) int {
	command := "takeaway " + verb
	fs := newFlagSet(command, stderr)
	project := fs.String("project", "", "project id, alias or checkout path (default: look everywhere)")
	reason := fs.String("reason", "", "one-line reason, kept in the journal")
	asJSON := fs.Bool("json", false, "print JSON")
	cfgPath := configFlag(fs)
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if !expectArgs(command, positional, 1, "<takeaway-id>", stderr) {
		return 2
	}
	cfg, application, closeApp, code := newIdeaApp(*cfgPath, stderr, command)
	if code != 0 {
		return code
	}
	defer closeApp()
	result, err := application.SetTakeawayStatus(context.Background(), app.TakeawayStatusOptions{
		ProjectID: *project, ID: positional[0], Status: status, Reason: *reason,
		// Trusted: the CLI acts as a person (spec S2 §7).
		Reviewer: domain.TakeawayReviewerHuman,
	})
	if err != nil && result.Takeaway.ID == "" {
		return reportReflectError(stderr, command, cfg.DataDir, err)
	}
	out := takeawaysview.StatusOf(result)
	if err != nil {
		out.Warning = "the status is stored but a later step failed: " + err.Error()
		fmt.Fprintf(stderr, "brain %s: warning: %s\n", command, out.Warning)
	}
	if *asJSON {
		return writeJSONReport(stdout, stderr, command, out)
	}
	fmt.Fprintf(stdout, "takeaway %s: %s -> %s\n", result.Takeaway.ID, result.Previous, result.Takeaway.Status)
	return 0
}

func runTakeawayPromote(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("takeaway promote", stderr)
	global := fs.Bool("global", false, "copy the takeaway to global/takeaways (required)")
	asJSON := fs.Bool("json", false, "print JSON")
	cfgPath := configFlag(fs)
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if !expectArgs("takeaway promote", positional, 1, "<takeaway-id> --global", stderr) {
		return 2
	}
	if !*global {
		fmt.Fprintln(stderr, "brain takeaway promote: --global is required (the only promotion target)")
		return 2
	}
	cfg, application, closeApp, code := newIdeaApp(*cfgPath, stderr, "takeaway promote")
	if code != 0 {
		return code
	}
	defer closeApp()
	// Trusted: promotion is a person's decision only.
	result, err := application.PromoteTakeaway(context.Background(), positional[0], domain.TakeawayReviewerHuman)
	if err != nil && result.Takeaway.ID == "" {
		return reportReflectError(stderr, "takeaway promote", cfg.DataDir, err)
	}
	if err != nil {
		fmt.Fprintf(stderr, "brain takeaway promote: warning: %v\n", err)
	}
	if *asJSON {
		return writeJSONReport(stdout, stderr, "takeaway promote", takeawaysview.PromoteOf(result))
	}
	switch {
	case result.Created:
		fmt.Fprintf(stdout, "promoted %s to global %s\n", result.SourceID, result.Takeaway.ID)
	case result.Accepted:
		fmt.Fprintf(stdout, "accepted the existing global copy %s of %s\n", result.Takeaway.ID, result.SourceID)
	default:
		fmt.Fprintf(stdout, "%s is already promoted as global %s\n", result.SourceID, result.Takeaway.ID)
	}
	return 0
}
