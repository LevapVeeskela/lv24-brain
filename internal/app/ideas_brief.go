package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Idea brief limits from the contract: at most three items and 700 characters
// in the session block. The caller may ask for fewer or more (1..10) items, but
// the character budget is fixed so the block never crowds out the handoff.
const (
	DefaultIdeaBriefMax      = 3
	MaxIdeaBriefMax          = 10
	IdeaBriefMaxCharacters   = 700
	IdeaPointerMaxCharacters = 400
	IdeaBriefScopeCurrent    = "current"
	IdeaBriefScopeAll        = "all"
	ideaBriefFooterHint      = "brain idea list"
	ideaGreetingStateDir     = "agent"
	ideaGreetingStateFile    = "ideas.json"
	ideaGreetingIgnoreEntry  = "*\n"
)

// ideaGreetingState is the machine-local mute file. It is never published and
// never enters a record or the index.
type ideaGreetingState struct {
	GreetingMutedUntil *time.Time `json:"greeting_muted_until"`
}

// IdeaBriefOptions selects the brief scope and size. Scope is "all" (default)
// or "current"; ProjectID narrows an "all" brief to the project that receives
// the first items and, with "current", selects the only project.
type IdeaBriefOptions struct {
	ProjectID string
	Scope     string
	Max       int
}

// IdeaBriefResult is the one session block every surface prints: CLI, MCP
// brief, the local API and the session hook. Text never contains a body.
type IdeaBriefResult struct {
	Text     string
	Ideas    []domain.Idea
	Open     int
	DueToday int
	Muted    bool
	// ProjectOpen counts the actionable ideas of the project the block was
	// ordered for; ProjectIdeas are its items in store order, capped at Max.
	// Both are zero when the brief has no ordering project (a workspace root).
	ProjectOpen  int
	ProjectIdeas []domain.Idea
}

// IdeaBrief renders the capped session block. The same function serves the
// CLI, MCP, the API and the session hook, so the text cannot drift between
// surfaces. It never includes a body. The block covers actionable ideas only:
// open and doing. Someday is parked in the icebox and does not inflate the
// greeting counts; `brain idea list --status someday` and the desktop Ideas
// page still show it.
func (a *App) IdeaBrief(ctx context.Context, opts IdeaBriefOptions) (IdeaBriefResult, error) {
	scope := strings.TrimSpace(opts.Scope)
	switch scope {
	case "":
		scope = IdeaBriefScopeAll
	case IdeaBriefScopeAll, IdeaBriefScopeCurrent:
	default:
		return IdeaBriefResult{}, domain.NewValidationError("scope",
			fmt.Sprintf("unknown scope %q (current or all)", opts.Scope))
	}
	max := opts.Max
	if max == 0 {
		max = DefaultIdeaBriefMax
	}
	if max < 1 || max > MaxIdeaBriefMax {
		return IdeaBriefResult{}, domain.NewValidationError("max",
			fmt.Sprintf("must be between 1 and %d", MaxIdeaBriefMax))
	}
	// The session block is for actionable ideas: open and doing. Someday is
	// parked (the icebox) and stays available through `brain idea list
	// --status someday` and the desktop Ideas page, but it is not part of the
	// greeting's open/due-today counts.
	statuses := []domain.IdeaStatus{domain.IdeaOpen, domain.IdeaDoing}
	result := IdeaBriefResult{Ideas: []domain.Idea{}}
	currentProjectID := ""
	if scope == IdeaBriefScopeCurrent {
		project, _, err := a.resolveIdeaProject(ctx, opts.ProjectID)
		if err != nil {
			return IdeaBriefResult{}, err
		}
		currentProjectID = project.ID
		list, err := a.ListIdeas(ctx, IdeaListOptions{
			ProjectID:    project.ID,
			Statuses:     statuses,
			SkipProblems: true,
		})
		if err != nil {
			return IdeaBriefResult{}, err
		}
		result.Ideas = list.Ideas
	} else {
		if selector := strings.TrimSpace(opts.ProjectID); selector != "" && selector != "auto" {
			project, _, err := a.resolveIdeaProject(ctx, selector)
			if err != nil {
				return IdeaBriefResult{}, err
			}
			currentProjectID = project.ID
		} else {
			project, _, err := a.resolveIdeaProject(ctx, "")
			switch {
			case err == nil:
				currentProjectID = project.ID
			case errors.Is(err, domain.ErrValidation):
				// The working directory is not registered and there is no
				// personal project: the global brief still works, it just has no
				// project to order first.
			default:
				return IdeaBriefResult{}, err
			}
		}
		list, err := a.ListIdeas(ctx, IdeaListOptions{
			All:          true,
			Statuses:     statuses,
			SkipProblems: true,
		})
		if err != nil {
			return IdeaBriefResult{}, err
		}
		result.Ideas = list.Ideas
	}
	now := a.now()
	sortIdeaBriefOrder(result.Ideas)
	result.Open = len(result.Ideas)
	result.DueToday = ideaDueTodayCount(result.Ideas, now)
	if currentProjectID != "" {
		for _, idea := range result.Ideas {
			if idea.ProjectID == currentProjectID {
				result.ProjectIdeas = append(result.ProjectIdeas, idea)
			}
		}
		result.ProjectOpen = len(result.ProjectIdeas)
		if len(result.ProjectIdeas) > max {
			result.ProjectIdeas = result.ProjectIdeas[:max]
		}
	}
	if until := a.IdeaGreetingMutedUntil(); !until.IsZero() {
		result.Muted = true
		result.Ideas = []domain.Idea{}
		result.Text = fmt.Sprintf("ideas: %d open (greeting muted)", result.Open)
		return result, nil
	}
	selected := selectIdeaBriefItems(result.Ideas, currentProjectID, max, now)
	result.Text, result.Ideas = renderIdeaBriefText(selected, result.Open, result.DueToday, now)
	return result, nil
}

// IdeaPointer is the `brain open` view of ideas: one line with the project and
// global counts, plus the project's top items when the character budget allows.
type IdeaPointer struct {
	Text        string
	ProjectOpen int
	Open        int
	DueToday    int
}

// IdeaPointer renders the project-scoped `brain open` pointer. It is bounded by
// IdeaPointerMaxCharacters and never includes a body; an empty project still
// reports the global count. The greeting mute does not hide this block: it is
// project context the caller asked for, not a session greeting.
func (a *App) IdeaPointer(ctx context.Context, projectID string, max int) (IdeaPointer, error) {
	if max <= 0 {
		max = DefaultIdeaBriefMax
	}
	brief, err := a.IdeaBrief(ctx, IdeaBriefOptions{
		ProjectID: projectID,
		Scope:     IdeaBriefScopeAll,
		Max:       max,
	})
	if err != nil {
		return IdeaPointer{}, err
	}
	pointer := IdeaPointer{
		ProjectOpen: brief.ProjectOpen,
		Open:        brief.Open,
		DueToday:    brief.DueToday,
	}
	line := fmt.Sprintf("ideas: %d open in this project · %d open overall", pointer.ProjectOpen, pointer.Open)
	if pointer.DueToday > 0 {
		line += fmt.Sprintf(", %d due today", pointer.DueToday)
	}
	now := a.now()
	lines := []string{line}
	for _, idea := range brief.ProjectIdeas {
		if len(lines) > max {
			break
		}
		candidate := ideaPointerLine(idea, now)
		if utf8.RuneCountInString(strings.Join(append(lines, candidate), "\n")) > IdeaPointerMaxCharacters {
			break
		}
		lines = append(lines, candidate)
	}
	pointer.Text = strings.Join(lines, "\n")
	return pointer, nil
}

// ideaPointerLine renders one project item of the `brain open` pointer without
// the project chip: the line already names the project.
func ideaPointerLine(idea domain.Idea, now time.Time) string {
	line := "- " + IdeaMarker(idea, now)
	if label, ok := IdeaDueLabel(idea, now); ok && label != "" {
		line += " " + label
	}
	return line + " — " + idea.Title
}

// selectIdeaBriefItems picks the block items in the contract order: up to two
// from the current project, then one global overdue/today item (another
// project first), then the next items in brief order until max. Duplicates are
// never picked twice.
func selectIdeaBriefItems(ideas []domain.Idea, currentProjectID string, max int, now time.Time) []domain.Idea {
	selected := make([]domain.Idea, 0, max)
	used := make(map[string]bool, max)
	take := func(idea domain.Idea) {
		if len(selected) >= max || used[idea.ID] {
			return
		}
		selected = append(selected, idea)
		used[idea.ID] = true
	}
	if currentProjectID != "" {
		fromCurrent := 0
		for _, idea := range ideas {
			if fromCurrent >= 2 || len(selected) >= max {
				break
			}
			if idea.ProjectID != currentProjectID {
				continue
			}
			take(idea)
			fromCurrent++
		}
	}
	// The global slot prefers an overdue/today item of another project, so a
	// current project that dominates the order cannot hide the rest of the
	// workspace; only when no other project qualifies does it fall back.
	takeGlobal := func(skipCurrent bool) bool {
		for _, idea := range ideas {
			if len(selected) >= max {
				return true
			}
			if used[idea.ID] || (skipCurrent && idea.ProjectID == currentProjectID) {
				continue
			}
			if ideaDueOnOrBeforeToday(idea, now) {
				take(idea)
				return true
			}
		}
		return false
	}
	if !takeGlobal(currentProjectID != "") && currentProjectID != "" {
		takeGlobal(false)
	}
	for _, idea := range ideas {
		if len(selected) >= max {
			break
		}
		take(idea)
	}
	return selected
}

// renderIdeaBriefText builds the header, item lines and footer, and trims items
// until the block fits the 700-character budget. It returns the items that were
// actually rendered so the JSON payload and the text cannot disagree.
func renderIdeaBriefText(ideas []domain.Idea, open, dueToday int, now time.Time) (string, []domain.Idea) {
	for {
		header := fmt.Sprintf("## Ideas — %d open", open)
		if dueToday > 0 {
			header += fmt.Sprintf(" · %d due today", dueToday)
		}
		lines := make([]string, 0, len(ideas)+2)
		lines = append(lines, header)
		for _, idea := range ideas {
			lines = append(lines, ideaBriefLine(idea, now))
		}
		if remaining := open - len(ideas); remaining > 0 {
			lines = append(lines, fmt.Sprintf("+%d more · %s", remaining, ideaBriefFooterHint))
		}
		text := strings.Join(lines, "\n")
		if utf8.RuneCountInString(text) <= IdeaBriefMaxCharacters || len(ideas) == 0 {
			return text, ideas
		}
		ideas = ideas[:len(ideas)-1]
	}
}

// IdeaItemLine renders one idea in the same marker/due/title/project form as
// the session block. Surfaces outside this package (MCP, API) use it so the
// wording cannot drift from the brief.
func IdeaItemLine(idea domain.Idea, now time.Time) string {
	return ideaBriefLine(idea, now)
}

// ideaBriefLine renders one item: marker, due or priority chip, title and
// project. The body is never included.
func ideaBriefLine(idea domain.Idea, now time.Time) string {
	line := "- " + IdeaMarker(idea, now)
	if label, ok := IdeaDueLabel(idea, now); ok && label != "" {
		line += " " + label
	}
	line += " — " + idea.Title
	if idea.ProjectID != "" {
		line += " (" + idea.ProjectID + ")"
	}
	return line
}

// ideaBriefStatusRank and ideaBriefPriorityRank mirror the store's list order.
var (
	ideaBriefStatusRank = map[domain.IdeaStatus]int{
		domain.IdeaOpen: 0, domain.IdeaDoing: 1, domain.IdeaSomeday: 2, domain.IdeaDone: 3, domain.IdeaDropped: 4,
	}
	ideaBriefPriorityRank = map[domain.IdeaPriority]int{
		domain.IdeaPriorityHigh: 0, domain.IdeaPriorityNormal: 1, "": 1, domain.IdeaPriorityLow: 2,
	}
)

// sortIdeaBriefOrder is the deterministic brief order: the store's status, due
// and priority order, with ties broken by created_at (oldest first) and then
// the id. updated_at, which a bulk import or a sync makes arbitrary, never
// decides the order of the greeting.
func sortIdeaBriefOrder(ideas []domain.Idea) {
	sort.SliceStable(ideas, func(i, j int) bool {
		left, right := ideas[i], ideas[j]
		if ideaBriefStatusRank[left.Status] != ideaBriefStatusRank[right.Status] {
			return ideaBriefStatusRank[left.Status] < ideaBriefStatusRank[right.Status]
		}
		leftDue, leftDated := ideaBriefDueInstant(left)
		rightDue, rightDated := ideaBriefDueInstant(right)
		if leftDated != rightDated {
			return leftDated
		}
		if leftDated && !leftDue.Equal(rightDue) {
			return leftDue.Before(rightDue)
		}
		if ideaBriefPriorityRank[left.Priority] != ideaBriefPriorityRank[right.Priority] {
			return ideaBriefPriorityRank[left.Priority] < ideaBriefPriorityRank[right.Priority]
		}
		if !left.CreatedAt.Equal(right.CreatedAt) {
			return left.CreatedAt.Before(right.CreatedAt)
		}
		return left.ID < right.ID
	})
}

// ideaBriefDueInstant is the effective due instant of the store order: the
// timed instant, or 09:00 local on an all-day date.
func ideaBriefDueInstant(idea domain.Idea) (time.Time, bool) {
	if idea.DueAt != nil && !idea.DueAt.IsZero() {
		return *idea.DueAt, true
	}
	if idea.DueDate == "" {
		return time.Time{}, false
	}
	date, err := time.ParseInLocation(domain.IdeaDateLayout, idea.DueDate, time.Local)
	if err != nil {
		return time.Time{}, false
	}
	return time.Date(date.Year(), date.Month(), date.Day(), 9, 0, 0, 0, time.Local), true
}

// ideaDueTodayCount counts non-terminal ideas whose effective due falls on the
// machine's local calendar date.
func ideaDueTodayCount(ideas []domain.Idea, now time.Time) int {
	count := 0
	for _, idea := range ideas {
		if IdeaDueToday(idea, now) {
			count++
		}
	}
	return count
}

// IdeaDueToday reports whether an idea is due on the local date of now. A timed
// due is compared in local time; an all-day due is the stored local date.
func IdeaDueToday(idea domain.Idea, now time.Time) bool {
	today := localIdeaDate(now)
	if idea.DueAt != nil && !idea.DueAt.IsZero() {
		return localIdeaDate(*idea.DueAt) == today
	}
	return idea.DueDate != "" && idea.DueDate == today
}

// ideaDueOnOrBeforeToday reports whether an idea is overdue or due today, the
// second selection bucket of the brief.
func ideaDueOnOrBeforeToday(idea domain.Idea, now time.Time) bool {
	today := localIdeaDate(now)
	if idea.DueAt != nil && !idea.DueAt.IsZero() {
		return localIdeaDate(*idea.DueAt) <= today
	}
	return idea.DueDate != "" && idea.DueDate <= today
}

// IdeaMarker renders the checkbox of the contract: [!] overdue, [x] done,
// [~] dropped and [ ] otherwise. A parked someday idea is never [!].
func IdeaMarker(idea domain.Idea, now time.Time) string {
	switch idea.Status {
	case domain.IdeaDone:
		return "[x]"
	case domain.IdeaDropped:
		return "[~]"
	}
	if ideaOverdue(idea, now) {
		return "[!]"
	}
	return "[ ]"
}

// IdeaDueLabel renders the compact due or priority chip of the list and brief:
// "today 18:00", "tomorrow", "Fri", "2026-12-03", "overdue 2d", "high" or
// "low". The second result is false when the idea has no chip.
func IdeaDueLabel(idea domain.Idea, now time.Time) (string, bool) {
	if idea.Status.Terminal() {
		return "", false
	}
	now = now.In(time.Local)
	today := localIdeaDate(now)
	// A parked someday idea keeps its date but is never labelled overdue.
	parked := idea.Status == domain.IdeaSomeday
	if idea.DueAt != nil && !idea.DueAt.IsZero() {
		due := idea.DueAt.In(time.Local)
		if due.Before(now) && !parked {
			return overdueIdeaLabel(due, now), true
		}
		return futureIdeaLabel(due, today, true), true
	}
	if idea.DueDate != "" {
		date, err := time.ParseInLocation(domain.IdeaDateLayout, idea.DueDate, time.Local)
		if err == nil {
			if idea.DueDate < today && !parked {
				return overdueIdeaLabel(date, now), true
			}
			return futureIdeaLabel(date, today, false), true
		}
	}
	switch idea.Priority {
	case domain.IdeaPriorityHigh, domain.IdeaPriorityLow:
		return string(idea.Priority), true
	}
	return "", false
}

// futureIdeaLabel names a due on the local calendar: today, tomorrow, a weekday
// within the next week, or the full date. Timed values also show HH:MM; an
// all-day value is a date and has no time.
func futureIdeaLabel(due time.Time, today string, timed bool) string {
	date := localIdeaDate(due)
	offset := ideaDateOffset(today, date)
	var base string
	switch {
	case offset == 0:
		base = "today"
	case offset == 1:
		base = "tomorrow"
	case offset > 1 && offset < 7:
		base = due.Format("Mon")
	default:
		base = due.Format(domain.IdeaDateLayout)
	}
	if timed {
		base += " " + due.Format("15:04")
	}
	return base
}

// overdueIdeaLabel counts whole local calendar days between the due date and
// now: "overdue 2d", or "overdue" when the due is today but the instant passed.
func overdueIdeaLabel(due time.Time, now time.Time) string {
	days := ideaDateOffset(localIdeaDate(due), localIdeaDate(now))
	if days <= 0 {
		return "overdue"
	}
	return fmt.Sprintf("overdue %dd", days)
}

// ideaOverdue reports whether a non-terminal idea is past its effective due.
// An all-day idea due today is not overdue; a timed idea due earlier today is.
// A someday idea is parked (the icebox) and is never overdue.
func ideaOverdue(idea domain.Idea, now time.Time) bool {
	if idea.Status.Terminal() || idea.Status == domain.IdeaSomeday {
		return false
	}
	if idea.DueAt != nil && !idea.DueAt.IsZero() {
		return idea.DueAt.Before(now)
	}
	if idea.DueDate != "" {
		return idea.DueDate < localIdeaDate(now)
	}
	return false
}

// localIdeaDate renders the local calendar date of an instant.
func localIdeaDate(at time.Time) string {
	return at.In(time.Local).Format(domain.IdeaDateLayout)
}

// ideaDateOffset is the signed number of days from one YYYY-MM-DD date to
// another in the machine's local calendar.
func ideaDateOffset(from, to string) int {
	return ideaDateOffsetIn(from, to, time.Local)
}

// ideaDateOffsetIn is ideaDateOffset with an explicit zone, so the DST behavior
// is testable. The dates are parsed in loc for validation, then rebuilt as UTC
// midnights: subtracting two local midnights would count a DST transition as a
// 23- or 25-hour day, so a two-day gap could be labelled "tomorrow".
func ideaDateOffsetIn(from, to string, loc *time.Location) int {
	fromDate, err := time.ParseInLocation(domain.IdeaDateLayout, from, loc)
	if err != nil {
		return 0
	}
	toDate, err := time.ParseInLocation(domain.IdeaDateLayout, to, loc)
	if err != nil {
		return 0
	}
	fromUTC := time.Date(fromDate.Year(), fromDate.Month(), fromDate.Day(), 0, 0, 0, 0, time.UTC)
	toUTC := time.Date(toDate.Year(), toDate.Month(), toDate.Day(), 0, 0, 0, 0, time.UTC)
	return int(toUTC.Sub(fromUTC).Hours() / 24)
}

// IdeaGreetingMutedUntil returns the machine-local mute deadline, or the zero
// time when the greeting is not muted. A missing or unreadable file is not
// muted: the brief is best-effort and must never fail because of local state.
func (a *App) IdeaGreetingMutedUntil() time.Time {
	path, err := a.ideaGreetingStatePath()
	if err != nil {
		return time.Time{}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return time.Time{}
	}
	var state ideaGreetingState
	if err := json.Unmarshal(raw, &state); err != nil || state.GreetingMutedUntil == nil {
		return time.Time{}
	}
	until := state.GreetingMutedUntil.UTC()
	if !until.After(a.now()) {
		return time.Time{}
	}
	return until
}

// SetIdeaGreetingMute writes the machine-local mute file, or clears it when
// until is nil. The file is 0600 and lives in the self-ignored agent directory,
// so it is never published. It returns the effective deadline, zero when
// cleared.
func (a *App) SetIdeaGreetingMute(until *time.Time) (time.Time, error) {
	path, err := a.ideaGreetingStatePath()
	if err != nil {
		return time.Time{}, err
	}
	state := ideaGreetingState{}
	if until != nil && !until.IsZero() {
		deadline := until.UTC()
		state.GreetingMutedUntil = &deadline
	}
	raw, err := json.Marshal(state)
	if err != nil {
		return time.Time{}, fmt.Errorf("ideas: encode greeting state: %w", err)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return time.Time{}, fmt.Errorf("ideas: create agent directory: %w", err)
	}
	ignorePath := filepath.Join(dir, ".gitignore")
	if err := ensureIdeaIgnoreFile(ignorePath); err != nil {
		return time.Time{}, fmt.Errorf("ideas: %w", err)
	}
	if err := writeIdeaLocalFile(path, append(raw, '\n')); err != nil {
		return time.Time{}, err
	}
	if state.GreetingMutedUntil == nil {
		return time.Time{}, nil
	}
	return *state.GreetingMutedUntil, nil
}

// ensureIdeaIgnoreFile creates the self-ignoring agent file only when it is
// absent. The background daemon owns that file and may already have written a
// stricter policy; the mute command must not overwrite it.
func ensureIdeaIgnoreFile(path string) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("create agent ignore file: %w", err)
	}
	if _, err := file.WriteString(ideaGreetingIgnoreEntry); err != nil {
		_ = file.Close()
		return fmt.Errorf("write agent ignore file: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close agent ignore file: %w", err)
	}
	return nil
}

// ideaGreetingStatePath is <data-dir>/agent/ideas.json. Server mode has no data
// directory, so the mute state cannot be stored there.
func (a *App) ideaGreetingStatePath() (string, error) {
	dataDir := strings.TrimSpace(a.cfg.DataDir)
	if dataDir == "" {
		return "", domain.NewValidationError("data_dir", "the greeting mute needs a local data directory")
	}
	return filepath.Join(dataDir, ideaGreetingStateDir, ideaGreetingStateFile), nil
}

// writeIdeaLocalFile atomically replaces one machine-local file with 0600
// permissions. It is not a record write: no redaction, index or git applies.
func writeIdeaLocalFile(path string, raw []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".ideas-*.tmp")
	if err != nil {
		return fmt.Errorf("ideas: create temporary state file: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("ideas: secure temporary state file: %w", err)
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("ideas: write temporary state file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("ideas: close temporary state file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("ideas: replace %s: %w", path, err)
	}
	return nil
}
