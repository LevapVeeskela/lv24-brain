package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ideasview"
	"github.com/levapveeskela/lv24-brain/internal/mcpserver"
)

// Environment defaults of --session and --harness for the idea commands. An
// agent harness exports them once, so every brain idea call of the session is
// attributed without repeating the flags.
const (
	envBrainSessionID = "BRAIN_SESSION_ID"
	envBrainHarness   = "BRAIN_HARNESS"
)

// ideaActorFlags registers --session and --harness: a call with a session id
// is an agent session (S9); without one it is the owner. An absent flag takes
// BRAIN_SESSION_ID / BRAIN_HARNESS; an explicit flag wins, and an explicit
// --session "" is the owner. The returned function reads the caller after
// parsing.
func ideaActorFlags(fs *flag.FlagSet) func() app.IdeaActor {
	session := fs.String("session", "", "session id of the calling agent; marks the call as an agent session (default $"+envBrainSessionID+"; --session \"\" is the owner)")
	harness := fs.String("harness", "", "agent harness, e.g. claude (with --session; default $"+envBrainHarness+")")
	return func() app.IdeaActor {
		set := map[string]bool{}
		fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
		sessionValue, harnessValue := *session, *harness
		if !set["session"] {
			sessionValue = os.Getenv(envBrainSessionID)
		}
		if !set["harness"] {
			harnessValue = os.Getenv(envBrainHarness)
		}
		if strings.TrimSpace(sessionValue) == "" && set["session"] && !set["harness"] {
			harnessValue = ""
		}
		return ideaActorOf(sessionValue, harnessValue)
	}
}

func ideaActorOf(session, harness string) app.IdeaActor {
	return app.IdeaActor{Session: strings.TrimSpace(session), Harness: strings.TrimSpace(harness)}
}

// runIdeaComplete is `brain idea done`: an agent session (--session) may
// complete only an idea it started, and its completion stays unconfirmed;
// the owner's is confirmed.
func runIdeaComplete(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("idea done", stderr)
	note := fs.String("note", "", "completion note")
	commit := fs.String("commit", "", "commit hash that completed the idea (7-64 hex)")
	actorOf := ideaActorFlags(fs)
	asJSON := fs.Bool("json", false, "print JSON")
	cfgPath := configFlag(fs)
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if !expectArgs("idea done", positional, 1, "<id>", stderr) {
		return 2
	}
	if value := strings.TrimSpace(*commit); value != "" {
		if err := domain.ValidateIdeaCommit(strings.ToLower(value)); err != nil {
			fmt.Fprintf(stderr, "brain idea done: --commit: %v\n", err)
			return 2
		}
	}
	cfg, application, closeApp, code := newIdeaApp(*cfgPath, stderr, "idea done")
	if code != 0 {
		return code
	}
	defer closeApp()
	idea, err := application.CompleteIdea(context.Background(), app.IdeaCompleteInput{
		ID: positional[0], Note: *note, Commit: *commit, Actor: actorOf(),
	})
	if err != nil {
		return reportIdeaError(stderr, "idea done", cfg.DataDir, err)
	}
	if *asJSON {
		return writeJSONReport(stdout, stderr, "idea done", jsonIdeaWrite{Idea: toJSONIdeaRow(idea, true)})
	}
	suffix := ""
	if idea.AwaitingConfirmation() {
		suffix = " (by an agent; the owner confirms it with brain idea confirm)"
	}
	fmt.Fprintf(stdout, "done idea %s%s\n", idea.ID, suffix)
	return 0
}

// runIdeaBacklog dispatches the S9 backlog actions.
func runIdeaBacklog(action string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	switch action {
	case "match":
		return runIdeaMatch(args, stdout, stderr)
	case "start":
		return runIdeaStart(args, stdout, stderr)
	case "release":
		return runIdeaRelease(args, stdout, stderr)
	case "defer":
		return runIdeaDefer(args, stdin, stdout, stderr)
	default:
		return runIdeaOwnerBatch(action, args, stdout, stderr)
	}
}

// runIdeaMatch ranks the project's open, doing and someday ideas against the
// task text. It never fails on an unusable index: it prints the note.
func runIdeaMatch(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("idea match", stderr)
	project := fs.String("project", "", "project id, alias or checkout path; default resolves the working directory")
	limit := fs.Int("limit", app.DefaultIdeaMatchLimit, fmt.Sprintf("at most this many ideas (1..%d)", app.MaxIdeaMatchLimit))
	asJSON := fs.Bool("json", false, "print JSON")
	cfgPath := configFlag(fs)
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if len(positional) == 0 {
		fmt.Fprintln(stderr, "brain idea match: expected <task text>")
		return 2
	}
	if *limit < 1 || *limit > app.MaxIdeaMatchLimit {
		fmt.Fprintf(stderr, "brain idea match: --limit must be between 1 and %d\n", app.MaxIdeaMatchLimit)
		return 2
	}
	selector, _, err := ideaProjectSelector(*project, false)
	if err != nil {
		fmt.Fprintf(stderr, "brain idea match: %v\n", err)
		return 2
	}
	cfg, application, closeApp, code := newIdeaApp(*cfgPath, stderr, "idea match")
	if code != 0 {
		return code
	}
	defer closeApp()
	result, err := application.MatchIdeas(context.Background(), app.IdeaMatchOptions{
		ProjectID: selector, Text: strings.Join(positional, " "), Limit: *limit,
	})
	if err != nil {
		return reportIdeaError(stderr, "idea match", cfg.DataDir, err)
	}
	if *asJSON {
		return writeJSONReport(stdout, stderr, "idea match", mcpserver.IdeaMatchView(result))
	}
	if len(result.Matches) == 0 {
		fmt.Fprintln(stdout, "no matching backlog item")
	}
	for _, match := range result.Matches {
		flags := ""
		if claim := match.Idea.LiveClaim(); claim != nil {
			flags += " · claimed by " + claim.Holder()
		}
		if match.Idea.Deferred != nil {
			flags += " · deferred"
		}
		if match.Idea.Provenance.NeedsReview() {
			flags += " · unreviewed"
		}
		fmt.Fprintf(stdout, "%-8s %s  %s%s\n", match.Idea.Status, match.Idea.ID, match.Idea.Title, flags)
	}
	// The index note follows the matches too: they may miss recent ideas.
	if result.Note != "" {
		fmt.Fprintf(stdout, "note: %s\n", result.Note)
	}
	return 0
}

// runIdeaStart claims an idea. A live claim of another session is refused
// (exit 1, naming the holder) unless --take-over is passed.
func runIdeaStart(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("idea start", stderr)
	takeOver := fs.Bool("take-over", false, "take a live claim of another session over")
	actorOf := ideaActorFlags(fs)
	asJSON := fs.Bool("json", false, "print JSON")
	cfgPath := configFlag(fs)
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if !expectArgs("idea start", positional, 1, "<id>", stderr) {
		return 2
	}
	cfg, application, closeApp, code := newIdeaApp(*cfgPath, stderr, "idea start")
	if code != 0 {
		return code
	}
	defer closeApp()
	result, err := application.StartIdea(context.Background(), app.IdeaStartInput{
		ID: positional[0], Actor: actorOf(), TakeOver: *takeOver,
	})
	if err != nil {
		return reportIdeaError(stderr, "idea start", cfg.DataDir, err)
	}
	if *asJSON {
		return writeJSONReport(stdout, stderr, "idea start", jsonIdeaWrite{Idea: toJSONIdeaRow(result.Idea, true)})
	}
	fmt.Fprintf(stdout, "started idea %s\n", result.Idea.ID)
	if result.Previous != nil {
		fmt.Fprintf(stdout, "took over the claim of %s\n", result.Previous.Holder())
	}
	return 0
}

// runIdeaRelease gives a claim up and restores the status before start.
func runIdeaRelease(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("idea release", stderr)
	actorOf := ideaActorFlags(fs)
	asJSON := fs.Bool("json", false, "print JSON")
	cfgPath := configFlag(fs)
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if !expectArgs("idea release", positional, 1, "<id>", stderr) {
		return 2
	}
	cfg, application, closeApp, code := newIdeaApp(*cfgPath, stderr, "idea release")
	if code != 0 {
		return code
	}
	defer closeApp()
	idea, err := application.ReleaseIdea(context.Background(), app.IdeaReleaseInput{
		ID: positional[0], Actor: actorOf(),
	})
	if err != nil {
		return reportIdeaError(stderr, "idea release", cfg.DataDir, err)
	}
	if *asJSON {
		return writeJSONReport(stdout, stderr, "idea release", jsonIdeaWrite{Idea: toJSONIdeaRow(idea, true)})
	}
	fmt.Fprintf(stdout, "released idea %s (%s)\n", idea.ID, idea.Status)
	return 0
}

// runIdeaDefer writes down work an agent session noticed. --session and
// --why are required; a duplicate counts a sighting and names the existing id.
// --body-file reads the body from a file, - from stdin, like add.
func runIdeaDefer(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := newFlagSet("idea defer", stderr)
	project := fs.String("project", "", "project id, alias, checkout path or auto")
	why := fs.String("why", "", "one line: why the work matters (required, at most 200 characters)")
	due := fs.String("due", "", "optional due; a dated idea is open, an undated one someday")
	at := fs.String("at", "", "time of day (HH:MM) for a --due date")
	priority := fs.String("priority", "", "low (default), normal or high")
	bodyFile := fs.String("body-file", "", "read the body from this file; - reads stdin")
	var tagFlags repeatedFlag
	fs.Var(&tagFlags, "tag", "tag (repeatable or comma-separated)")
	actorOf := ideaActorFlags(fs)
	asJSON := fs.Bool("json", false, "print JSON")
	cfgPath := configFlag(fs)
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if len(positional) == 0 {
		fmt.Fprintln(stderr, "brain idea defer: expected <title>")
		return 2
	}
	actor := actorOf()
	if strings.TrimSpace(actor.Session) == "" {
		fmt.Fprintln(stderr, "brain idea defer: --session (or $"+envBrainSessionID+") is required (defer records work an agent session noticed; the owner uses brain idea add)")
		return 2
	}
	body := ""
	if *bodyFile != "" {
		if body, err = readRecordEditBody(*bodyFile, stdin); err != nil {
			fmt.Fprintf(stderr, "brain idea defer: --body-file: %v\n", err)
			return 2
		}
	}
	if err := domain.ValidateIdeaDeferredWhy(strings.TrimSpace(*why)); err != nil {
		fmt.Fprintf(stderr, "brain idea defer: --why: %v\n", err)
		return 2
	}
	selector, _, err := ideaProjectSelector(*project, false)
	if err != nil {
		fmt.Fprintf(stderr, "brain idea defer: %v\n", err)
		return 2
	}
	dueValue, err := parseIdeaDue(*due, *at, time.Now())
	if err != nil {
		fmt.Fprintf(stderr, "brain idea defer: %v\n", err)
		return 2
	}
	priorityValue := domain.IdeaPriority("")
	if strings.TrimSpace(*priority) != "" {
		if priorityValue, err = domain.ParseIdeaPriority(*priority); err != nil {
			fmt.Fprintf(stderr, "brain idea defer: %v\n", err)
			return 2
		}
	}
	cfg, application, closeApp, code := newIdeaApp(*cfgPath, stderr, "idea defer")
	if code != 0 {
		return code
	}
	defer closeApp()
	result, err := application.DeferIdea(context.Background(), app.IdeaDeferInput{
		ProjectID: selector, Title: strings.Join(positional, " "), Why: *why, Body: body,
		DueAt: dueValue.At, DueDate: dueValue.Date, Priority: priorityValue,
		Tags: ideaBacklogTags(tagFlags), Actor: actor,
	})
	if err != nil {
		return reportIdeaError(stderr, "idea defer", cfg.DataDir, err)
	}
	if *asJSON {
		return writeJSONReport(stdout, stderr, "idea defer", jsonIdeaDefer{
			Idea: toJSONIdeaRow(result.Idea, true), ProjectSource: result.ProjectSource, Duplicate: result.Duplicate,
		})
	}
	if result.Duplicate {
		fmt.Fprintf(stdout, "already in the backlog: idea %s (no new idea written)\n", result.Idea.ID)
		return 0
	}
	fmt.Fprintf(stdout, "deferred idea %s\n", result.Idea.ID)
	return 0
}

// jsonIdeaDefer is the defer result; duplicate names an existing idea.
type jsonIdeaDefer struct {
	Idea          ideasview.Row `json:"idea"`
	ProjectSource string        `json:"project_source"`
	Duplicate     bool          `json:"duplicate"`
}

// runIdeaOwnerBatch is confirm and accept. Both are owner actions: the app
// refuses a call with --session (exit 1) before anything is read.
func runIdeaOwnerBatch(action string, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("idea "+action, stderr)
	all := fs.Bool("all", false, "every eligible idea of --project")
	project := fs.String("project", "", "project id, alias or checkout path (with --all)")
	actorOf := ideaActorFlags(fs)
	asJSON := fs.Bool("json", false, "print JSON")
	cfgPath := configFlag(fs)
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if *all == (len(positional) > 0) {
		fmt.Fprintf(stderr, "brain idea %s: pass idea ids or --all --project <id>\n", action)
		return 2
	}
	if *all && strings.TrimSpace(*project) == "" {
		fmt.Fprintf(stderr, "brain idea %s: --all needs --project <id>\n", action)
		return 2
	}
	input := app.IdeaOwnerBatchInput{IDs: positional, All: *all, ProjectID: strings.TrimSpace(*project), Actor: actorOf()}
	run := (*app.App).ConfirmIdeas
	if action == "accept" {
		run = (*app.App).AcceptIdeas
	}
	cfg, application, closeApp, code := newIdeaApp(*cfgPath, stderr, "idea "+action)
	if code != 0 {
		return code
	}
	defer closeApp()
	result, err := run(application, context.Background(), input)
	if err != nil {
		return reportIdeaError(stderr, "idea "+action, cfg.DataDir, err)
	}
	if *asJSON {
		return writeJSONReport(stdout, stderr, "idea "+action, mcpserver.IdeaOwnerBatchView(result))
	}
	verb := map[string]string{"confirm": "confirmed", "accept": "accepted"}[action]
	for _, idea := range result.Changed {
		fmt.Fprintf(stdout, "%s idea %s  %s\n", verb, idea.ID, idea.Title)
	}
	for _, skip := range result.Skipped {
		fmt.Fprintf(stdout, "skipped %s: %s\n", skip.ID, skip.Reason)
	}
	fmt.Fprintf(stdout, "%s %d, skipped %d\n", verb, len(result.Changed), len(result.Skipped))
	return 0
}
