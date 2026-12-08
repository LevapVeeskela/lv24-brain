package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ideasview"
	"github.com/levapveeskela/lv24-brain/internal/machineid"
	"github.com/levapveeskela/lv24-brain/internal/ports"
	"github.com/levapveeskela/lv24-brain/internal/sessionsview"
)

// `brain session list|show|prune`: the read surface of the session records
// the hooks write. None of these verbs runs in hook mode; they never print
// event text beyond what the event log holds (which the capture level of the
// session already limited).

// sessionListDefaultLimit is the default page of `brain session list`.
const sessionListDefaultLimit = 50

// sessionMachineDir resolves the per-user directory of machine.json. Tests
// replace it with a temporary directory.
var sessionMachineDir = machineid.DefaultDir

// localMachineID returns this machine's id without creating machine.json: a
// read never mints an identity. No file yet is "", nil.
func localMachineID() (string, error) {
	dir, err := sessionMachineDir()
	if err != nil {
		return "", err
	}
	source := machineid.New(dir)
	if _, err := os.Stat(source.Path()); errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return source.ID()
}

// jsonSessionList is the `session list --json` payload.
type jsonSessionList struct {
	Sessions []sessionsview.Row  `json:"sessions"`
	Problems []ideasview.Problem `json:"problems"`
	Total    int                 `json:"total"`
}

// jsonSessionShow is the `session show --json` payload; events is present only
// with --events.
type jsonSessionShow struct {
	Session sessionsview.Row         `json:"session"`
	Events  *[]sessionsview.EventRow `json:"events,omitempty"`
}

// jsonSessionPrune is the `session prune --json` payload.
type jsonSessionPrune struct {
	Pruned int `json:"pruned"`
}

func runSessionList(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("session list", stderr)
	project := fs.String("project", "", "project id, alias or checkout path (default: every project)")
	harness := fs.String("harness", "", "only sessions of this harness, e.g. claude")
	machine := fs.String("machine", "", "only sessions of this machine id or machine name")
	since := fs.String("since", "", "only sessions started since: duration (24h, 7d), date or RFC3339 time")
	status := fs.String("status", "", "only sessions with this status: open, closed or abandoned")
	limit := fs.Int("limit", sessionListDefaultLimit, "maximum rows; 0 means no cap")
	asJSON := fs.Bool("json", false, "print JSON")
	cfgPath := configFlag(fs)
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if len(positional) > 0 {
		fmt.Fprintf(stderr, "brain session list: unexpected arguments: %s\n", strings.Join(positional, " "))
		return 2
	}
	if *limit < 0 {
		fmt.Fprintln(stderr, "brain session list: --limit must not be negative")
		return 2
	}
	sinceTime, err := domain.ParseSince(*since, time.Now())
	if err != nil {
		fmt.Fprintf(stderr, "brain session list: --since: %v\n", err)
		return 2
	}
	selector, _, err := ideaProjectSelector(*project, true)
	if err != nil {
		fmt.Fprintf(stderr, "brain session list: %v\n", err)
		return 2
	}
	cfg, application, closeApp, code := newIdeaApp(*cfgPath, stderr, "session list")
	if code != 0 {
		return code
	}
	defer closeApp()
	result, err := application.ListSessions(context.Background(), app.SessionListOptions{
		ProjectID: selector, Harness: *harness, Machine: *machine,
		Status: domain.SessionStatus(strings.ToLower(strings.TrimSpace(*status))), Since: sinceTime, Limit: *limit,
	})
	if err != nil {
		return reportIdeaError(stderr, "session list", cfg.DataDir, err)
	}
	if *asJSON {
		return writeJSONReport(stdout, stderr, "session list", jsonSessionList{
			Sessions: sessionsview.Rows(result.Sessions),
			Problems: ideasview.Problems(cfg.DataDir, result.Problems),
			Total:    result.Total,
		})
	}
	printSessionList(stdout, result.Sessions, result.Total, result.Problems, cfg.DataDir)
	return 0
}

func runSessionShow(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("session show", stderr)
	project := fs.String("project", "", "project id, alias or checkout path (default: look in every project)")
	events := fs.Bool("events", false, "also print the machine-local event log (what the capture level stored)")
	limit := fs.Int("limit", 0, "with --events, only the most recent events; 0 means every stored event")
	asJSON := fs.Bool("json", false, "print JSON")
	cfgPath := configFlag(fs)
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if !expectArgs("session show", positional, 1, "<id>", stderr) {
		return 2
	}
	if *limit < 0 {
		fmt.Fprintln(stderr, "brain session show: --limit must not be negative")
		return 2
	}
	selector, _, err := ideaProjectSelector(*project, false)
	if err != nil {
		fmt.Fprintf(stderr, "brain session show: %v\n", err)
		return 2
	}
	cfg, application, closeApp, code := newIdeaApp(*cfgPath, stderr, "session show")
	if code != 0 {
		return code
	}
	defer closeApp()
	ctx := context.Background()
	var (
		session domain.Session
		stored  []domain.SessionEvent
	)
	if *events {
		result, readErr := application.ReadSessionEvents(ctx, fsstore.NewSessionLog(sessionHookLogDir(cfg)),
			app.SessionEventsOptions{ProjectID: selector, ID: positional[0], Limit: *limit})
		session, stored, err = result.Session, result.Events, readErr
	} else {
		session, err = application.GetSession(ctx, selector, positional[0])
	}
	if err != nil {
		return reportIdeaError(stderr, "session show", cfg.DataDir, err)
	}
	if *asJSON {
		payload := jsonSessionShow{Session: sessionsview.RowOf(session, true)}
		if *events {
			rows := sessionsview.EventRows(stored)
			payload.Events = &rows
		}
		return writeJSONReport(stdout, stderr, "session show", payload)
	}
	printSessionDetail(stdout, session)
	if *events {
		printSessionEvents(stdout, stored)
	}
	return 0
}

func runSessionPrune(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("session prune", stderr)
	asJSON := fs.Bool("json", false, "print JSON")
	cfgPath := configFlag(fs)
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if len(positional) > 0 {
		fmt.Fprintf(stderr, "brain session prune: unexpected arguments: %s\n", strings.Join(positional, " "))
		return 2
	}
	cfg, application, closeApp, code := newIdeaApp(*cfgPath, stderr, "session prune")
	if code != 0 {
		return code
	}
	defer closeApp()
	removed, err := application.PruneSessionEvents(context.Background(), fsstore.NewSessionLog(sessionHookLogDir(cfg)))
	if err != nil {
		return reportError(stderr, "session prune", err)
	}
	if *asJSON {
		return writeJSONReport(stdout, stderr, "session prune", jsonSessionPrune{Pruned: removed})
	}
	fmt.Fprintf(stdout, "pruned %d session event %s older than %d days\n", removed,
		pluralWord(removed, "log", "logs"), cfg.EffectiveCapture().RetentionDays)
	return 0
}

// pluralWord picks the singular for one and the plural otherwise.
func pluralWord(count int, singular, plural string) string {
	if count == 1 {
		return singular
	}
	return plural
}

// printSessionList renders aligned rows, the PROBLEMS section and the
// truncation footer. total is the match count before --limit.
func printSessionList(w io.Writer, sessions []domain.Session, total int, problems []ports.RecordProblem, dataDir string) {
	if len(sessions) == 0 && len(problems) == 0 {
		fmt.Fprintln(w, "no sessions")
		return
	}
	printed := false
	if len(sessions) > 0 {
		printSessionRows(w, sessions)
		printed = true
	}
	if len(problems) > 0 {
		if printed {
			fmt.Fprintln(w)
		}
		printIdeaProblems(w, dataDir, problems)
		printed = true
	}
	if total > len(sessions) {
		if printed {
			fmt.Fprintln(w)
		}
		fmt.Fprintf(w, "showing %d of %d · --limit 0 for all\n", len(sessions), total)
	}
}

// printSessionRows renders status, start, harness, machine, project and id.
func printSessionRows(w io.Writer, sessions []domain.Session) {
	statusWidth, harnessWidth, machineWidth, projectWidth := 0, 0, 0, 0
	for _, session := range sessions {
		statusWidth = max(statusWidth, len(session.Status))
		harnessWidth = max(harnessWidth, len(session.Harness))
		machineWidth = max(machineWidth, len([]rune(session.Machine)))
		projectWidth = max(projectWidth, len(session.ProjectID))
	}
	for _, session := range sessions {
		line := "  " + padRight(string(session.Status), statusWidth) +
			"  " + session.StartedAt.UTC().Format("2006-01-02 15:04") +
			"  " + padRight(session.Harness, harnessWidth) +
			"  " + padRight(session.Machine, machineWidth) +
			"  " + padRight(session.ProjectID, projectWidth) +
			"  " + session.ID
		fmt.Fprintln(w, strings.TrimRight(line, " "))
	}
}

// printSessionDetail prints the metadata block and the summary of one session.
func printSessionDetail(w io.Writer, session domain.Session) {
	fmt.Fprintf(w, "id: %s\n", session.ID)
	fmt.Fprintf(w, "project: %s\n", session.ProjectID)
	fmt.Fprintf(w, "harness: %s\n", session.Harness)
	fmt.Fprintf(w, "session: %s\n", session.NativeID)
	fmt.Fprintf(w, "machine: %s (%s)\n", session.Machine, session.MachineID)
	if session.User != "" {
		fmt.Fprintf(w, "user: %s\n", session.User)
	}
	fmt.Fprintf(w, "status: %s\n", session.Status)
	fmt.Fprintf(w, "started: %s\n", session.StartedAt.UTC().Format(time.RFC3339))
	if !session.EndedAt.IsZero() {
		fmt.Fprintf(w, "ended: %s (%s)\n", session.EndedAt.UTC().Format(time.RFC3339), session.EndReason)
	}
	if git := session.Git; git.Branch != "" || git.HeadStart != "" || git.HeadEnd != "" {
		fmt.Fprintf(w, "git: %s %s..%s (%d commits)\n", git.Branch, git.HeadStart, git.HeadEnd, git.Commits)
	}
	c := session.Counters
	fmt.Fprintf(w, "counters: prompts %d, tool calls %d, tool errors %d, files %d, compactions %d, subagents %d, records %d\n",
		c.Prompts, c.ToolCalls, c.ToolErrors, c.FilesTouched, c.Compactions, c.Subagents, c.RecordsWritten)
	if session.Model != "" {
		fmt.Fprintf(w, "model: %s\n", session.Model)
	}
	fmt.Fprintf(w, "capture: %s\n", session.Capture)
	if session.Outcome != "" {
		fmt.Fprintf(w, "outcome: %s\n", session.Outcome)
	}
	if session.OutcomeNote != "" {
		fmt.Fprintf(w, "outcome note: %s\n", session.OutcomeNote)
	}
	fmt.Fprintf(w, "updated: %s\n", session.UpdatedAt.UTC().Format(time.RFC3339))
	fmt.Fprintf(w, "path: %s\n", sessionsview.StoragePath(session))
	if strings.TrimSpace(session.Summary) != "" {
		fmt.Fprintln(w)
		fmt.Fprintln(w, strings.TrimRight(session.Summary, "\n"))
	}
}

// printSessionEvents prints the stored events, one per line, in append order.
func printSessionEvents(w io.Writer, events []domain.SessionEvent) {
	fmt.Fprintln(w)
	fmt.Fprintf(w, "EVENTS (%d)\n", len(events))
	for _, event := range events {
		fmt.Fprintln(w, "  "+sessionEventLine(event))
	}
}

// sessionEventLine renders one stored event. Text, target and output appear
// only when the log holds them.
func sessionEventLine(event domain.SessionEvent) string {
	parts := []string{event.At.UTC().Format(time.RFC3339), string(event.Kind)}
	if event.Tool != "" {
		parts = append(parts, event.Tool)
	}
	if event.OK != nil {
		parts = append(parts, map[bool]string{true: "ok", false: "failed"}[*event.OK])
	}
	if event.DurationMS > 0 {
		parts = append(parts, fmt.Sprintf("%dms", event.DurationMS))
	}
	if event.Chars > 0 {
		parts = append(parts, fmt.Sprintf("%d chars", event.Chars))
	}
	if event.Trigger != "" {
		parts = append(parts, "trigger="+event.Trigger)
	}
	line := strings.Join(parts, " ")
	for _, text := range []string{event.Target, event.Text, event.Output} {
		if text != "" {
			line += " | " + strings.ReplaceAll(text, "\n", " ")
		}
	}
	return line
}
