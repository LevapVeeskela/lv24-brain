package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ideasview"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// memoCLIPageLimit is the page size used when `list --limit 0` follows the
// cursor to the end. It equals the engine cap.
const memoCLIPageLimit = app.MaxMemoListLimit

// runMemo dispatches `brain memo <action>`. Memos are personal scratch notes:
// the CLI always writes as the human author through the cli source. Bodies
// are printed only by `show` (and by --json writes), never logged.
func runMemo(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printMemoUsage(stderr)
		return 2
	}
	action, rest := args[0], args[1:]
	switch action {
	case "help", "-h", "--help":
		printMemoUsage(stdout)
		return 0
	case "add":
		return runMemoAdd(rest, stdin, stdout, stderr)
	case "list":
		return runMemoList(rest, stdout, stderr)
	case "show":
		return runMemoShow(rest, stdout, stderr)
	case "edit":
		return runMemoEdit(rest, stdin, stdout, stderr)
	case "rm":
		return runMemoRemove(rest, stdout, stderr)
	case "restore":
		return runMemoRestore(rest, stdout, stderr)
	case "pin":
		return runMemoPin(rest, true, stdout, stderr)
	case "unpin":
		return runMemoPin(rest, false, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "brain memo: unknown action %q\n\n", action)
		printMemoUsage(stderr)
		return 2
	}
}

func printMemoUsage(w io.Writer) {
	fmt.Fprint(w, `Capture and manage memos (personal scratch notes, excluded from search by default).

Usage:
  brain memo <action> [flags]

Actions:
  add      Capture a memo (text, --body-file <path> or - for stdin)
  list     List memos
  show     Show one memo and its body
  edit     Edit a memo's title or body
  rm       Move a memo to trash
  restore  Restore a trashed memo
  pin      Pin a memo
  unpin    Unpin a memo

Run "brain memo <action> --help" for its flags.
`)
}

// ---------------------------------------------------------------------------
// JSON rows

// jsonMemoRow is the snake_case memo row. Body is present only where the
// contract includes it (show and writes).
type jsonMemoRow struct {
	ID             string        `json:"id"`
	ProjectID      string        `json:"project_id"`
	Title          string        `json:"title"`
	EffectiveTitle string        `json:"effective_title"`
	Body           *string       `json:"body,omitempty"`
	Author         string        `json:"author"`
	Harness        string        `json:"harness"`
	Source         string        `json:"source"`
	Links          jsonMemoLinks `json:"links"`
	Pinned         bool          `json:"pinned"`
	CreatedAt      *string       `json:"created_at"`
	UpdatedAt      *string       `json:"updated_at"`
	UpdatedBy      string        `json:"updated_by"`
	Path           string        `json:"path"`
}

type jsonMemoLinks struct {
	Idea   string `json:"idea"`
	Record string `json:"record"`
}

type jsonMemoList struct {
	Memos    []jsonMemoRow       `json:"memos"`
	Problems []ideasview.Problem `json:"problems"`
	Total    int                 `json:"total"`
}

type jsonMemoWrite struct {
	Memo jsonMemoRow `json:"memo"`
}

type jsonMemoRemoved struct {
	ID      string `json:"id"`
	Trashed bool   `json:"trashed"`
}

// memoStoragePath is the stable logical path of a memo, independent of the
// data directory and the machine's separator.
func memoStoragePath(memo domain.Memo, trashed bool) string {
	dir := "memos"
	if trashed {
		dir = "trash/memos"
	}
	return "projects/" + memo.ProjectID + "/" + dir + "/" + memo.ID + ".md"
}

func toJSONMemoRow(memo domain.Memo, withBody, trashed bool) jsonMemoRow {
	var body *string
	if withBody {
		body = &memo.Body
	}
	return jsonMemoRow{
		ID:             memo.ID,
		ProjectID:      memo.ProjectID,
		Title:          memo.Title,
		EffectiveTitle: memo.EffectiveTitle(),
		Body:           body,
		Author:         string(memo.Author),
		Harness:        memo.Harness,
		Source:         string(memo.Source),
		Links:          jsonMemoLinks{Idea: memo.Links.Idea, Record: memo.Links.Record},
		Pinned:         memo.Pinned,
		CreatedAt:      ideasview.Time(memo.CreatedAt),
		UpdatedAt:      ideasview.Time(memo.UpdatedAt),
		UpdatedBy:      string(memo.UpdatedBy),
		Path:           memoStoragePath(memo, trashed),
	}
}

// ---------------------------------------------------------------------------
// Human output

// printMemoRows renders aligned rows: pin marker, label, project, id. The
// label is the title, or the first body line when the title is empty; the
// body itself is never printed by a list.
func printMemoRows(w io.Writer, memos []domain.Memo) {
	titleWidth, projectWidth := 0, 0
	for _, memo := range memos {
		titleWidth = max(titleWidth, len([]rune(memo.EffectiveTitle())))
		projectWidth = max(projectWidth, len(memo.ProjectID))
	}
	for _, memo := range memos {
		marker := " "
		if memo.Pinned {
			marker = "*"
		}
		line := "  " + marker + " " + padRight(memo.EffectiveTitle(), titleWidth) +
			"  " + padRight(memo.ProjectID, projectWidth) + "  " + memo.ID
		fmt.Fprintln(w, strings.TrimRight(line, " "))
	}
}

// printMemoList renders the rows, the PROBLEMS section and the truncation
// footer. total is the match count before --limit.
func printMemoList(w io.Writer, memos []domain.Memo, total int, problems []ports.RecordProblem, dataDir string) {
	if len(memos) == 0 && len(problems) == 0 {
		fmt.Fprintln(w, "no memos")
		return
	}
	printed := false
	if len(memos) > 0 {
		printMemoRows(w, memos)
		printed = true
	}
	if len(problems) > 0 {
		if printed {
			fmt.Fprintln(w)
		}
		printIdeaProblems(w, dataDir, problems)
		printed = true
	}
	if total > len(memos) {
		if printed {
			fmt.Fprintln(w)
		}
		fmt.Fprintf(w, "showing %d of %d · --limit 0 for all\n", len(memos), total)
	}
}

// printMemoDetail prints the metadata block and the body of one memo.
func printMemoDetail(w io.Writer, memo domain.Memo) {
	fmt.Fprintf(w, "id: %s\n", memo.ID)
	if memo.Title != "" {
		fmt.Fprintf(w, "title: %s\n", memo.Title)
	}
	fmt.Fprintf(w, "project: %s\n", memo.ProjectID)
	fmt.Fprintf(w, "author: %s\n", memo.Author)
	if memo.Harness != "" {
		fmt.Fprintf(w, "harness: %s\n", memo.Harness)
	}
	fmt.Fprintf(w, "source: %s\n", memo.Source)
	if memo.Pinned {
		fmt.Fprintln(w, "pinned: yes")
	}
	if memo.Links.Idea != "" {
		fmt.Fprintf(w, "idea: %s\n", memo.Links.Idea)
	}
	if memo.Links.Record != "" {
		fmt.Fprintf(w, "record: %s\n", memo.Links.Record)
	}
	fmt.Fprintf(w, "created: %s\n", memo.CreatedAt.UTC().Format(time.RFC3339))
	fmt.Fprintf(w, "updated: %s (by %s)\n", memo.UpdatedAt.UTC().Format(time.RFC3339), memo.UpdatedBy)
	fmt.Fprintf(w, "path: %s\n", memoStoragePath(memo, false))
	if strings.TrimSpace(memo.Body) != "" {
		fmt.Fprintln(w)
		fmt.Fprintln(w, strings.TrimRight(memo.Body, "\n"))
	}
}

// reportMemoError adds the actionable hint of the two typed refusals on top of
// the usual problem-file and generic reporting. No path of it prints a body.
func reportMemoError(stderr io.Writer, command, dataDir string, err error) int {
	var validation *domain.ValidationError
	if errors.As(err, &validation) && validation.Field == "memo.project" {
		fmt.Fprintf(stderr, "brain %s: %v; pass --create-personal to create the personal project\n", command, err)
		return 1
	}
	var conflict *domain.RevisionConflictError
	if errors.As(err, &conflict) {
		fmt.Fprintf(stderr, "brain %s: %v; re-read it and retry with --expected-updated-at %s\n",
			command, err, conflict.CurrentRevision())
		return 1
	}
	return reportIdeaError(stderr, command, dataDir, err)
}

// ---------------------------------------------------------------------------
// Actions

// memoBodyInput resolves the body of `add`: positional text, --body-file, or a
// lone - for stdin. Text and --body-file together are refused.
func memoBodyInput(bodyFile string, positional []string, stdin io.Reader) (string, error) {
	if bodyFile != "" && len(positional) > 0 {
		return "", errors.New("pass the text or --body-file, not both")
	}
	if bodyFile != "" {
		return readRecordEditBody(bodyFile, stdin)
	}
	if len(positional) == 1 && positional[0] == "-" {
		return readRecordEditBody("-", stdin)
	}
	return strings.Join(positional, " "), nil
}

func runMemoAdd(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := newFlagSet("memo add", stderr)
	project := fs.String("project", "", "project id, alias or checkout path (default: the idea's project, else personal)")
	ideaID := fs.String("idea", "", "anchor the memo to this idea id")
	recordID := fs.String("record", "", "anchor the memo to this record id")
	title := fs.String("title", "", "optional title (default: the first body line)")
	pin := fs.Bool("pin", false, "pin the memo")
	createPersonal := fs.Bool("create-personal", false, "create the personal project when it does not exist")
	bodyFile := fs.String("body-file", "", "read the body from this file; - reads stdin")
	asJSON := fs.Bool("json", false, "print JSON")
	cfgPath := configFlag(fs)
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	selector, _, err := ideaProjectSelector(*project, false)
	if err != nil {
		fmt.Fprintf(stderr, "brain memo add: %v\n", err)
		return 2
	}
	body, err := memoBodyInput(*bodyFile, positional, stdin)
	if err != nil {
		fmt.Fprintf(stderr, "brain memo add: %v\n", err)
		return 2
	}
	if strings.TrimSpace(body) == "" && strings.TrimSpace(*title) == "" {
		fmt.Fprintln(stderr, "brain memo add: expected text, --body-file <path>, - for stdin or --title")
		return 2
	}
	cfg, application, closeApp, code := newIdeaApp(*cfgPath, stderr, "memo add")
	if code != 0 {
		return code
	}
	defer closeApp()
	memo, err := application.AddMemo(context.Background(), app.MemoInput{
		ProjectID:      selector,
		Title:          *title,
		Body:           body,
		IdeaID:         *ideaID,
		RecordID:       *recordID,
		Source:         string(domain.MemoSourceCLI),
		Author:         domain.MemoAuthorHuman,
		Pinned:         *pin,
		CreatePersonal: *createPersonal,
	})
	if err != nil {
		return reportMemoError(stderr, "memo add", cfg.DataDir, err)
	}
	if *asJSON {
		return writeJSONReport(stdout, stderr, "memo add", jsonMemoWrite{Memo: toJSONMemoRow(memo, true, false)})
	}
	fmt.Fprintf(stdout, "added memo %s\n", memo.ID)
	return 0
}

func runMemoList(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("memo list", stderr)
	project := fs.String("project", "", "project id, alias, checkout path, auto or all")
	ideaID := fs.String("idea", "", "only memos anchored to this idea id")
	recordID := fs.String("record", "", "only memos anchored to this record id")
	pinned := fs.Bool("pinned", false, "only pinned memos")
	trashed := fs.Bool("trashed", false, "list the trash instead of live memos")
	query := fs.String("query", "", "case-insensitive substring of title or body")
	limit := fs.Int("limit", 100, "maximum rows; 0 means no cap")
	asJSON := fs.Bool("json", false, "print JSON")
	cfgPath := configFlag(fs)
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if len(positional) > 0 {
		fmt.Fprintf(stderr, "brain memo list: unexpected arguments: %s\n", strings.Join(positional, " "))
		return 2
	}
	if *limit < 0 || *limit > app.MaxMemoListLimit {
		fmt.Fprintf(stderr, "brain memo list: --limit must be between 0 and %d\n", app.MaxMemoListLimit)
		return 2
	}
	selector, _, err := ideaProjectSelector(*project, true)
	if err != nil {
		fmt.Fprintf(stderr, "brain memo list: %v\n", err)
		return 2
	}
	cfg, application, closeApp, code := newIdeaApp(*cfgPath, stderr, "memo list")
	if code != 0 {
		return code
	}
	defer closeApp()
	opts := app.MemoListOptions{
		ProjectID: selector,
		IdeaID:    *ideaID,
		RecordID:  *recordID,
		Query:     *query,
		Trashed:   *trashed,
		Limit:     *limit,
	}
	if *pinned {
		opts.Pinned = pinned
	}
	result, err := listMemoPages(context.Background(), application, opts, *limit == 0)
	if err != nil {
		return reportMemoError(stderr, "memo list", cfg.DataDir, err)
	}
	if *asJSON {
		rows := make([]jsonMemoRow, 0, len(result.Memos))
		for _, memo := range result.Memos {
			rows = append(rows, toJSONMemoRow(memo, false, *trashed))
		}
		return writeJSONReport(stdout, stderr, "memo list", jsonMemoList{
			Memos:    rows,
			Problems: ideasview.Problems(cfg.DataDir, result.Problems),
			Total:    result.Total,
		})
	}
	printMemoList(stdout, result.Memos, result.Total, result.Problems, cfg.DataDir)
	return 0
}

// listMemoPages returns one page, or with all set every page by following the
// cursor. Problems come from the first page only: the engine repeats them.
func listMemoPages(ctx context.Context, application *app.App, opts app.MemoListOptions, all bool) (app.MemoListResult, error) {
	if all {
		opts.Limit = memoCLIPageLimit
	}
	result, err := application.ListMemos(ctx, opts)
	if err != nil || !all {
		return result, err
	}
	for result.NextCursor != "" {
		opts.Cursor = result.NextCursor
		page, err := application.ListMemos(ctx, opts)
		if err != nil {
			return app.MemoListResult{}, err
		}
		result.Memos = append(result.Memos, page.Memos...)
		result.NextCursor = page.NextCursor
	}
	return result, nil
}

func runMemoShow(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("memo show", stderr)
	asJSON := fs.Bool("json", false, "print JSON")
	cfgPath := configFlag(fs)
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if !expectArgs("memo show", positional, 1, "<id>", stderr) {
		return 2
	}
	cfg, application, closeApp, code := newIdeaApp(*cfgPath, stderr, "memo show")
	if code != 0 {
		return code
	}
	defer closeApp()
	memo, err := application.GetMemo(context.Background(), positional[0])
	if err != nil {
		return reportMemoError(stderr, "memo show", cfg.DataDir, err)
	}
	if *asJSON {
		return writeJSONReport(stdout, stderr, "memo show", jsonMemoWrite{Memo: toJSONMemoRow(memo, true, false)})
	}
	printMemoDetail(stdout, memo)
	return 0
}

func runMemoEdit(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := newFlagSet("memo edit", stderr)
	var title string
	titleSet := false
	fs.Func("title", "new title (empty clears it)", func(value string) error {
		title, titleSet = value, true
		return nil
	})
	bodyFile := fs.String("body-file", "", "read the new body from this file; - reads stdin")
	expected := fs.String("expected-updated-at", "", "refuse the edit unless the memo still has this updated_at (RFC3339)")
	asJSON := fs.Bool("json", false, "print JSON")
	cfgPath := configFlag(fs)
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if !expectArgs("memo edit", positional, 1, "<id> [flags]", stderr) {
		return 2
	}
	if !titleSet && *bodyFile == "" {
		fmt.Fprintln(stderr, "brain memo edit: nothing to change; pass --title or --body-file")
		return 2
	}
	update := app.MemoUpdateInput{ID: positional[0], Author: domain.MemoAuthorHuman}
	if *expected != "" {
		revision, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(*expected))
		if err != nil {
			fmt.Fprintf(stderr, "brain memo edit: --expected-updated-at %q: want RFC3339\n", *expected)
			return 2
		}
		update.ExpectedUpdatedAt = revision
	}
	if titleSet {
		update.Title = &title
	}
	if *bodyFile != "" {
		body, err := readRecordEditBody(*bodyFile, stdin)
		if err != nil {
			fmt.Fprintf(stderr, "brain memo edit: %v\n", err)
			return 2
		}
		update.Body = &body
	}
	cfg, application, closeApp, code := newIdeaApp(*cfgPath, stderr, "memo edit")
	if code != 0 {
		return code
	}
	defer closeApp()
	memo, err := application.UpdateMemo(context.Background(), update)
	if err != nil {
		return reportMemoError(stderr, "memo edit", cfg.DataDir, err)
	}
	if *asJSON {
		return writeJSONReport(stdout, stderr, "memo edit", jsonMemoWrite{Memo: toJSONMemoRow(memo, true, false)})
	}
	fmt.Fprintf(stdout, "updated memo %s\n", memo.ID)
	return 0
}

// runMemoPin sets the pin flag. It is a human edit without a revision guard.
func runMemoPin(args []string, pinned bool, stdout, stderr io.Writer) int {
	command := "memo unpin"
	if pinned {
		command = "memo pin"
	}
	fs := newFlagSet(command, stderr)
	asJSON := fs.Bool("json", false, "print JSON")
	cfgPath := configFlag(fs)
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if !expectArgs(command, positional, 1, "<id>", stderr) {
		return 2
	}
	cfg, application, closeApp, code := newIdeaApp(*cfgPath, stderr, command)
	if code != 0 {
		return code
	}
	defer closeApp()
	memo, err := application.UpdateMemo(context.Background(), app.MemoUpdateInput{
		ID:     positional[0],
		Pinned: &pinned,
		Author: domain.MemoAuthorHuman,
	})
	if err != nil {
		return reportMemoError(stderr, command, cfg.DataDir, err)
	}
	if *asJSON {
		return writeJSONReport(stdout, stderr, command, jsonMemoWrite{Memo: toJSONMemoRow(memo, true, false)})
	}
	fmt.Fprintf(stdout, "updated memo %s\n", memo.ID)
	return 0
}

func runMemoRemove(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("memo rm", stderr)
	asJSON := fs.Bool("json", false, "print JSON")
	cfgPath := configFlag(fs)
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if !expectArgs("memo rm", positional, 1, "<id>", stderr) {
		return 2
	}
	cfg, application, closeApp, code := newIdeaApp(*cfgPath, stderr, "memo rm")
	if code != 0 {
		return code
	}
	defer closeApp()
	memo, err := application.TrashMemo(context.Background(), "", positional[0])
	if err != nil {
		return reportMemoError(stderr, "memo rm", cfg.DataDir, err)
	}
	if *asJSON {
		return writeJSONReport(stdout, stderr, "memo rm", jsonMemoRemoved{ID: memo.ID, Trashed: true})
	}
	fmt.Fprintf(stdout, "trashed memo %s\n", memo.ID)
	return 0
}

func runMemoRestore(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("memo restore", stderr)
	asJSON := fs.Bool("json", false, "print JSON")
	cfgPath := configFlag(fs)
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if !expectArgs("memo restore", positional, 1, "<id>", stderr) {
		return 2
	}
	cfg, application, closeApp, code := newIdeaApp(*cfgPath, stderr, "memo restore")
	if code != 0 {
		return code
	}
	defer closeApp()
	memo, err := application.RestoreMemo(context.Background(), "", positional[0])
	if err != nil {
		return reportMemoError(stderr, "memo restore", cfg.DataDir, err)
	}
	if *asJSON {
		return writeJSONReport(stdout, stderr, "memo restore", jsonMemoWrite{Memo: toJSONMemoRow(memo, true, false)})
	}
	fmt.Fprintf(stdout, "restored memo %s\n", memo.ID)
	return 0
}
