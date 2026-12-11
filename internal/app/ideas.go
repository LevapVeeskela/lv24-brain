package app

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// How an idea's project was chosen. The value is reported to every surface so
// an agent can correct a wrong guess with one follow-up.
const (
	IdeaProjectExplicit = "explicit"
	IdeaProjectCWD      = "cwd"
	IdeaProjectDefault  = "default"
)

// personalProjectID is the existing project untagged ideas fall back to. The
// engine never creates it: an explicit unknown id is rejected.
const personalProjectID = "personal"

// IdeaInput is a new idea. ProjectID may be an id, an alias or a checkout
// path; empty resolves the working directory and then the personal project.
type IdeaInput struct {
	ProjectID           string
	Title               string
	Body                string
	Status              domain.IdeaStatus
	Priority            domain.IdeaPriority
	DueAt               *time.Time
	DueDate             string
	RemindBeforeMinutes *int
	Tags                []string
	Source              *domain.IdeaSource
	CompletionNote      string
	Provenance          domain.Provenance
	// ID pins the record id. It must already be a valid idea id; retries
	// allocate a fresh ULID instead of adding a numeric suffix.
	ID string
	// AllowProtected overrides the protected project and glob refusal. MCP
	// never sets it; the explicit CLI flag does.
	AllowProtected bool
	// ParseDue extracts a trailing natural-language due from Title ("Call
	// Bob fri 9:00") when no explicit due is set; an explicit due wins and
	// the title stays as typed. See domain.ExtractIdeaWhen.
	ParseDue bool
	// fromProposal marks the accept path of an idea proposal, the only
	// writer allowed to set a proposal source.
	fromProposal bool
	// deferred is the marker of an agent's deferred idea (S9). Only
	// DeferIdea sets it; add never writes the backlog keys.
	deferred *domain.IdeaDeferred
}

// IdeaResult identifies an appended idea and how its project was chosen.
type IdeaResult struct {
	Idea          domain.Idea
	Revision      domain.SyncRevision
	ProjectSource string
}

// IdeaListOptions narrows ListIdeas. All lists every registered project (and
// orphan project idea directories); otherwise ProjectID resolves like a write:
// explicit selector, then cwd, then personal.
type IdeaListOptions struct {
	ProjectID string
	All       bool
	Statuses  []domain.IdeaStatus
	Tags      []string
	DueBefore time.Time
	DueAfter  time.Time
	Query     string
	Limit     int
	// SkipProblems omits the problem-row scan. The session brief sets it so a
	// hook never runs a full problem scan and a problem-report failure cannot
	// break the greeting. `brain idea list` and the API keep the scan.
	SkipProblems bool
}

// IdeaListResult is a filtered idea listing. Problems are the idea files the
// store skipped (conflicted or unparsable); they are reported, never dropped or
// rewritten.
type IdeaListResult struct {
	Ideas         []domain.Idea
	Problems      []ports.RecordProblem
	ProjectSource string
}

// IdeaUpdateInput edits one stored idea. Nil means "unchanged"; the Clear flags
// are the only way to remove a due, a reminder lead or the tags.
type IdeaUpdateInput struct {
	ID string
	// ExpectedUpdatedAt is the revision the caller read. When non-zero, a
	// stored revision that differs returns domain.RevisionConflictError and
	// writes nothing; zero keeps last-write-wins.
	ExpectedUpdatedAt time.Time
	// ProjectID moves the idea when non-empty and different from the stored
	// project. It must resolve to a registered project.
	ProjectID           string
	Title               *string
	Body                *string
	Status              *domain.IdeaStatus
	Priority            *domain.IdeaPriority
	DueAt               *time.Time
	DueDate             *string
	ClearDue            bool
	RemindBeforeMinutes *int
	ClearReminder       bool
	Tags                *[]string
	ClearTags           bool
	CompletionNote      *string
	// Actor is the caller. For an agent, a status change or a move of an
	// idea another holder has a live claim on is refused (GuardIdeaClaim);
	// the zero value is the owner.
	Actor IdeaActor
}

// IdeaUpdateResult is the rewritten idea. ProjectSource is set only when the
// request moved the idea.
type IdeaUpdateResult struct {
	Idea          domain.Idea
	Moved         bool
	ProjectSource string
}

func (in *IdeaInput) redact() {
	redactAll(&in.Title, &in.Body, &in.CompletionNote)
	in.Tags = redactCopy(in.Tags)
	if in.Source != nil {
		source := *in.Source
		redactAll(&source.ID, &source.Harness)
		in.Source = &source
	}
}

func (in *IdeaUpdateInput) redact() {
	if in.Title != nil {
		title := redactEditedText(*in.Title)
		in.Title = &title
	}
	if in.Body != nil {
		body := redactEditedText(*in.Body)
		in.Body = &body
	}
	if in.Tags != nil {
		tags := redactEditedTags(*in.Tags)
		in.Tags = &tags
	}
	if in.CompletionNote != nil {
		note := redactEditedText(*in.CompletionNote)
		in.CompletionNote = &note
	}
}

// ideaStore returns the optional idea capability. A store without it (server
// mode) reports ErrUnsupported instead of pretending there are no ideas.
func (a *App) ideaStore() (ports.IdeaStore, error) {
	if err := a.requireStore(); err != nil {
		return nil, err
	}
	store, ok := a.deps.Store.(ports.IdeaStore)
	if !ok {
		return nil, fmt.Errorf("%w: ideas are not supported by this store yet (server mode)", domain.ErrUnsupported)
	}
	return store, nil
}

// projectIdeas loads the live ideas of one project. Knowledge retrieval never
// calls it, so ideas stay out of `brain context`. A store without the optional
// IdeaStore (server mode) has no ideas: record listing still works and simply
// omits them, while the dedicated idea use cases return ErrUnsupported.
func (a *App) projectIdeas(ctx context.Context, projectID string) ([]domain.Idea, error) {
	store, ok := a.deps.Store.(ports.IdeaStore)
	if !ok {
		return nil, nil
	}
	return store.ListIdeas(ctx, ports.IdeaFilter{ProjectID: projectID})
}

// resolveIdeaProject resolves a write/read scope:
//
//  1. an explicit selector is matched as id, alias or checkout path and an
//     unknown id is rejected with candidates;
//  2. an empty selector uses the working directory's project;
//  3. when the working directory is not a registered project, the existing
//     personal project is used;
//  4. when even personal is absent, the call fails: the engine never invents
//     or registers a project.
func (a *App) resolveIdeaProject(ctx context.Context, selector string) (domain.Project, string, error) {
	selector = strings.TrimSpace(selector)
	if selector != "" && selector != "auto" {
		project, err := a.explicitIdeaProject(ctx, selector)
		if err != nil {
			return domain.Project{}, "", err
		}
		return project, IdeaProjectExplicit, nil
	}
	resolved, err := a.ResolveSelector(ctx, "")
	if err == nil {
		return resolved.Project, IdeaProjectCWD, nil
	}
	if !errors.Is(err, domain.ErrValidation) {
		return domain.Project{}, "", err
	}
	personal, ok, lookupErr := a.LookupProject(ctx, personalProjectID)
	if lookupErr != nil {
		return domain.Project{}, "", lookupErr
	}
	if !ok {
		return domain.Project{}, "", domain.NewValidationError("project",
			fmt.Sprintf("the working directory is not a registered project and no %q project exists; pass --project", personalProjectID))
	}
	return personal, IdeaProjectDefault, nil
}

// explicitIdeaProject resolves an explicit selector without creating anything:
// id and alias go through the existing ensureProject, a checkout path through
// ResolveSelector. An unknown selector is rejected with candidates.
func (a *App) explicitIdeaProject(ctx context.Context, selector string) (domain.Project, error) {
	if !looksLikePath(selector) {
		project, err := a.ensureProject(ctx, selector, false)
		if err == nil {
			return project, nil
		}
		if !errors.Is(err, domain.ErrValidation) {
			return domain.Project{}, err
		}
		return a.unknownIdeaProject(ctx, selector)
	}
	if resolved, err := a.ResolveSelector(ctx, selector); err == nil {
		return resolved.Project, nil
	}
	return a.unknownIdeaProject(ctx, selector)
}

// unknownIdeaProject builds the rejection of an explicit selector: the engine
// never invents or registers a project, and the error names candidates.
func (a *App) unknownIdeaProject(ctx context.Context, selector string) (domain.Project, error) {
	candidates, err := a.ideaProjectCandidates(ctx, selector)
	if err != nil {
		return domain.Project{}, err
	}
	message := fmt.Sprintf("%q is not a registered project id, alias or checkout path", selector)
	if len(candidates) > 0 {
		message += "; candidates: " + strings.Join(candidates, ", ")
	}
	return domain.Project{}, domain.NewValidationError("project", message)
}

// ideaProjectCandidates returns up to five ids to show in an unknown-project
// error: ids or aliases containing the selector, else the first registered ids.
func (a *App) ideaProjectCandidates(ctx context.Context, selector string) ([]string, error) {
	projects, err := a.deps.Store.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	needle := strings.ToLower(strings.TrimSpace(selector))
	var matches, all []string
	for _, project := range projects {
		all = append(all, project.ID)
		if strings.Contains(strings.ToLower(project.ID), needle) {
			matches = append(matches, project.ID)
			continue
		}
		for _, alias := range project.Aliases {
			if strings.Contains(strings.ToLower(alias), needle) {
				matches = append(matches, project.ID)
				break
			}
		}
	}
	candidates := matches
	if len(candidates) == 0 {
		candidates = all
	}
	sort.Strings(candidates)
	if len(candidates) > 5 {
		candidates = candidates[:5]
	}
	return candidates, nil
}

// afterIdeaWrite projects a written idea into the search index. A write never
// depends on the index: a failure is reported as "written but not indexed" and
// marks the projection dirty, so the next search repairs it and the idea file
// is never lost. A store without an index (or a nil one) is a no-op.
//
// Index updates run after the store has released the record's file lock: the
// lock serializes the Markdown writes only, so two concurrent writers can
// upsert in either order and the row may briefly hold the older copy until the
// next write. That is acceptable because the index is derived state, never the
// source of truth: a failed update marks it dirty and the next search rebuilds
// it from the Markdown files, and `brain index` rebuilds it on demand.
func (a *App) afterIdeaWrite(ctx context.Context, idea domain.Idea) error {
	if a.deps.Index == nil {
		return nil
	}
	if err := a.upsertIndex(ctx, ideaDocument(idea)); err != nil {
		return fmt.Errorf("idea %s was written but the search index update failed: %w", idea.ID, err)
	}
	return nil
}

// deleteIdeaIndexKey drops one idea row from the search projection. It returns
// the adapter error unwrapped: the caller states whether the file was written,
// trashed or moved, so a failed index update never looks like a failed write.
// A failure marks the projection dirty, and the next search rebuilds the rows
// from Markdown.
func (a *App) deleteIdeaIndexKey(ctx context.Context, projectID, id string) error {
	if a.deps.Index == nil {
		return nil
	}
	if err := a.deps.Index.Delete(ctx, indexKey(projectID, id)); err != nil {
		a.markIndexDirty()
		return err
	}
	return nil
}

// afterIdeaTrash removes a trashed idea from the search index. The file is
// already in trash, so a failed delete only marks the index dirty; the next
// reindex drops the row because the live file is gone.
func (a *App) afterIdeaTrash(ctx context.Context, idea domain.Idea) error {
	if err := a.deleteIdeaIndexKey(ctx, idea.ProjectID, idea.ID); err != nil {
		return fmt.Errorf("idea %s was trashed but the search index update failed: %w", idea.ID, err)
	}
	return nil
}

// AddIdea resolves the project, redacts, validates the limits, allocates the
// id and writes one idea file. Nothing is written before every refusal point.
func (a *App) AddIdea(ctx context.Context, input IdeaInput) (IdeaResult, error) {
	if input.Source != nil && strings.TrimSpace(input.Source.Type) == domain.IdeaSourceProposal && !input.fromProposal {
		return IdeaResult{}, domain.NewValidationError("idea.source.type",
			"proposal is reserved for accepting an idea proposal; propose the idea instead")
	}
	input.redact()
	store, err := a.ideaStore()
	if err != nil {
		return IdeaResult{}, err
	}
	if err := a.checkProtectedSelector(input.ProjectID, ports.RecordIdea, strings.TrimSpace(input.Title), input.AllowProtected); err != nil {
		return IdeaResult{}, err
	}
	project, source, err := a.resolveIdeaProject(ctx, input.ProjectID)
	if err != nil {
		return IdeaResult{}, err
	}
	status := input.Status
	if status == "" {
		status = domain.IdeaOpen
	}
	if !status.Valid() {
		return IdeaResult{}, domain.NewValidationError("idea.status", fmt.Sprintf("unknown status %q", status))
	}
	priority := input.Priority
	if priority == "" {
		priority = domain.IdeaPriorityNormal
	}
	if !priority.Valid() {
		return IdeaResult{}, domain.NewValidationError("idea.priority", fmt.Sprintf("unknown priority %q", priority))
	}
	if input.ParseDue && input.DueAt == nil && strings.TrimSpace(input.DueDate) == "" {
		if rest, when, ok := domain.ExtractIdeaWhen(input.Title, a.now(), time.Local); ok {
			input.Title, input.DueAt, input.DueDate = rest, when.DueAt, when.DueDate
		}
	}
	// The file stores RFC3339 second precision; truncating here keeps the
	// returned row, the CLI JSON and the reopened file the same revision.
	now := a.now().UTC().Truncate(time.Second)
	idea := domain.Idea{
		ProjectID:           project.ID,
		Title:               strings.TrimSpace(input.Title),
		Body:                input.Body,
		Status:              status,
		Priority:            priority,
		DueAt:               input.DueAt,
		DueDate:             strings.TrimSpace(input.DueDate),
		RemindBeforeMinutes: input.RemindBeforeMinutes,
		Tags:                input.Tags,
		Source:              input.Source,
		CompletionNote:      input.CompletionNote,
		Deferred:            input.deferred,
		Provenance:          input.Provenance.Normalized(),
		CreatedAt:           now,
		UpdatedAt:           now,
	}
	if idea.DueAt != nil && idea.DueDate != "" {
		return IdeaResult{}, domain.NewValidationError("idea.due", "due_at and due_date are mutually exclusive")
	}
	if idea.Status == domain.IdeaDone {
		// done is a writer action even on create: completed_at records when.
		completed := now
		idea.CompletedAt = &completed
		idea.Completion = &domain.IdeaCompletion{By: domain.IdeaCompletedByOwner, Confirmed: true}
	}
	if err := idea.Validate(); err != nil {
		return IdeaResult{}, err
	}
	if err := a.enforceCreateLimits(project.ID, ports.RecordIdea, ideaWriteContent(idea), input.AllowProtected); err != nil {
		return IdeaResult{}, err
	}
	pinned := strings.TrimSpace(input.ID)
	if pinned != "" && !domain.IsRecordID(ports.RecordIdea, pinned) {
		return IdeaResult{}, domain.NewValidationError("idea.id", fmt.Sprintf("%q is not an idea id", input.ID))
	}
	for try := 0; try < maxRecordIDAttempts; try++ {
		id := pinned
		if try > 0 {
			id = ""
		}
		if id == "" {
			allocated, err := domain.NewIdeaID(idea.CreatedAt, idea.Title)
			if err != nil {
				return IdeaResult{}, err
			}
			id = allocated
		}
		idea.ID = id
		revision, appendErr := store.AppendIdea(ctx, idea)
		if appendErr == nil {
			if err := a.afterIdeaWrite(ctx, idea); err != nil {
				return IdeaResult{Idea: idea, Revision: revision, ProjectSource: source}, err
			}
			return IdeaResult{Idea: idea, Revision: revision, ProjectSource: source}, nil
		}
		if !errors.Is(appendErr, domain.ErrTargetExists) {
			return IdeaResult{}, appendErr
		}
	}
	return IdeaResult{}, fmt.Errorf("idea: %w: no free record id", domain.ErrConflict)
}

// ListIdeas lists ideas with the contract filters. A single project is
// resolved like a write; All lists every registered project and keeps orphan
// idea directories visible, and has no single ProjectSource.
func (a *App) ListIdeas(ctx context.Context, opts IdeaListOptions) (IdeaListResult, error) {
	store, err := a.ideaStore()
	if err != nil {
		return IdeaListResult{}, err
	}
	if opts.All && strings.TrimSpace(opts.ProjectID) != "" {
		return IdeaListResult{}, domain.NewValidationError("project", "all and project are mutually exclusive")
	}
	for _, status := range opts.Statuses {
		if !status.Valid() {
			return IdeaListResult{}, domain.NewValidationError("idea.status", fmt.Sprintf("unknown status %q", status))
		}
	}
	filter := ports.IdeaFilter{
		Statuses:  opts.Statuses,
		Tags:      opts.Tags,
		DueBefore: opts.DueBefore,
		DueAfter:  opts.DueAfter,
		Query:     opts.Query,
		Limit:     opts.Limit,
	}
	result := IdeaListResult{}
	// nil problem scope is every project directory holding ideas: an
	// all-projects listing shows orphan ideas, so it reports their problem
	// rows (and orphan duplicates) too.
	var projectIDs []string
	if !opts.All {
		// All is not a project resolution: there is no single project_source,
		// so ProjectSource stays empty and the JSON omits it.
		project, source, err := a.resolveIdeaProject(ctx, opts.ProjectID)
		if err != nil {
			return IdeaListResult{}, err
		}
		filter.ProjectID = project.ID
		result.ProjectSource = source
		projectIDs = []string{project.ID}
	}
	ideas, err := store.ListIdeas(ctx, filter)
	if err != nil {
		return IdeaListResult{}, err
	}
	result.Ideas = ideas
	if opts.SkipProblems {
		return result, nil
	}
	problems, err := a.kindProblems(ctx, projectIDs, ports.RecordIdea)
	if err != nil {
		return IdeaListResult{}, err
	}
	result.Problems = problems
	return result, nil
}

// kindProblems returns the idea or memo problem rows of the listed projects;
// nil means every project directory holding that kind, orphans included. A
// store with a kind-only reporter is asked once, so a listing (polled by the
// desktop reminders, every Notes keystroke) never scans notes, decisions,
// attempts or handoffs and computes duplicate ids once. The full per-project
// reporter is the fallback over the registered projects; a store without
// either reports none.
func (a *App) kindProblems(ctx context.Context, projectIDs []string, kind string) ([]ports.RecordProblem, error) {
	if kind == ports.RecordIdea {
		if reporter, ok := a.deps.Store.(ports.IdeaProblemReporter); ok {
			return reporter.IdeaProblems(ctx, projectIDs)
		}
	}
	if kind == ports.RecordMemo {
		if reporter, ok := a.deps.Store.(ports.MemoProblemReporter); ok {
			return reporter.MemoProblems(ctx, projectIDs)
		}
	}
	reporter, ok := a.deps.Store.(ports.ProblemReporter)
	if !ok {
		return nil, nil
	}
	if projectIDs == nil {
		projects, err := a.deps.Store.ListProjects(ctx)
		if err != nil {
			return nil, err
		}
		for _, project := range projects {
			projectIDs = append(projectIDs, project.ID)
		}
	}
	out := make([]ports.RecordProblem, 0)
	for _, projectID := range projectIDs {
		problems, err := reporter.Problems(ctx, projectID)
		if err != nil {
			return nil, err
		}
		for _, problem := range problems {
			if problem.Kind == kind {
				out = append(out, problem)
			}
		}
	}
	return out, nil
}

// GetIdea finds one idea by its globally unique id. A problem file returns the
// typed domain.ProblemError (path + reason), never a zero idea.
func (a *App) GetIdea(ctx context.Context, id string) (domain.Idea, error) {
	store, err := a.ideaStore()
	if err != nil {
		return domain.Idea{}, err
	}
	return store.GetIdea(ctx, strings.TrimSpace(id))
}

// UpdateIdea edits one stored idea: mutable fields, the status transition, the
// completion fields and an optional project move. Omitted fields are
// unchanged. The whole read-check-modify-write runs inside the store's atomic
// MutateIdea, so the expected_updated_at compare-and-swap and field-level
// edits are safe against concurrent writers in this and other processes.
func (a *App) UpdateIdea(ctx context.Context, input IdeaUpdateInput) (IdeaUpdateResult, error) {
	input.redact()
	store, err := a.ideaStore()
	if err != nil {
		return IdeaUpdateResult{}, err
	}
	id := strings.TrimSpace(input.ID)
	if err := domain.ValidateRequired("idea.id", id); err != nil {
		return IdeaUpdateResult{}, err
	}
	if input.ClearDue && (input.DueAt != nil || input.DueDate != nil) {
		return IdeaUpdateResult{}, domain.NewValidationError("idea.due", "clear and set are mutually exclusive")
	}
	if input.DueAt != nil && input.DueDate != nil {
		return IdeaUpdateResult{}, domain.NewValidationError("idea.due", "due_at and due_date are mutually exclusive")
	}
	if input.ClearReminder && input.RemindBeforeMinutes != nil {
		return IdeaUpdateResult{}, domain.NewValidationError("idea.remindBeforeMinutes", "clear and set are mutually exclusive")
	}
	if input.ClearTags && input.Tags != nil {
		return IdeaUpdateResult{}, domain.NewValidationError("idea.tags", "clear and set are mutually exclusive")
	}
	var (
		originalProjectID string
		moved             bool
		projectSource     string
	)
	idea, err := store.MutateIdea(ctx, id, input.ExpectedUpdatedAt, func(idea *domain.Idea) error {
		originalProjectID = idea.ProjectID
		statusChange := input.Status != nil && *input.Status != idea.Status
		move := strings.TrimSpace(input.ProjectID) != "" && strings.TrimSpace(input.ProjectID) != idea.ProjectID
		if statusChange || move {
			if err := checkIdeaClaimGuard(*idea, input.Actor, a.now().UTC(), ideaUpdateGuardAction(*idea, input, move)); err != nil {
				return err
			}
		}
		var mutateErr error
		moved, projectSource, mutateErr = a.applyIdeaUpdate(ctx, idea, input)
		return mutateErr
	})
	if err != nil {
		if idea.ID == "" {
			return IdeaUpdateResult{}, err
		}
		// The store committed the write but could not read it back: the
		// returned idea is the written copy. Refresh the index from it so the
		// projection does not stay stale, and still report the failure.
		// An index failure is secondary to the read-back failure reported here.
		_ = a.refreshIdeaIndex(ctx, originalProjectID, idea, moved)
		return IdeaUpdateResult{Idea: idea, Moved: moved, ProjectSource: projectSource}, err
	}
	result := IdeaUpdateResult{Idea: idea, Moved: moved, ProjectSource: projectSource}
	if err := a.refreshIdeaIndex(ctx, originalProjectID, idea, moved); err != nil {
		return result, err
	}
	return result, nil
}

// refreshIdeaIndex projects an updated idea into the search index: the old
// project's key is dropped when the idea moved, then the row is upserted.
func (a *App) refreshIdeaIndex(ctx context.Context, originalProjectID string, idea domain.Idea, moved bool) error {
	if moved {
		// The store renamed the file into the new project; the old project's
		// index key would otherwise keep returning the idea and a later trash
		// would leave it behind.
		if err := a.deleteIdeaIndexKey(ctx, originalProjectID, idea.ID); err != nil {
			return fmt.Errorf("idea %s was moved but the search index update failed: %w", idea.ID, err)
		}
	}
	return a.afterIdeaWrite(ctx, idea)
}

// applyIdeaUpdate applies input to the freshly stored idea under the store
// lock: field edits, the status transition and completion fields, the project
// move, validation, update limits and write protection. It reports whether
// the idea moves and how the new project was resolved.
func (a *App) applyIdeaUpdate(ctx context.Context, idea *domain.Idea, input IdeaUpdateInput) (bool, string, error) {
	originalProjectID := idea.ProjectID
	wasTerminal := idea.Status.Terminal()
	if input.Title != nil {
		idea.Title = strings.TrimSpace(*input.Title)
	}
	if input.Body != nil {
		idea.Body = *input.Body
	}
	if input.Priority != nil {
		priority, err := domain.ParseIdeaPriority(string(*input.Priority))
		if err != nil {
			return false, "", err
		}
		idea.Priority = priority
	}
	if err := applyIdeaSchedule(idea, input); err != nil {
		return false, "", err
	}
	switch {
	case input.ClearTags:
		idea.Tags = nil
	case input.Tags != nil:
		idea.Tags = append([]string(nil), (*input.Tags)...)
	}
	if input.CompletionNote != nil {
		idea.CompletionNote = *input.CompletionNote
	}
	if input.Status != nil {
		next, err := domain.ParseIdeaStatus(string(*input.Status))
		if err != nil {
			return false, "", err
		}
		from := idea.Status
		if from == "" {
			from = domain.IdeaOpen
		}
		if !domain.CanTransition(from, next) {
			return false, "", domain.NewValidationError("idea.status",
				fmt.Sprintf("cannot move an idea from %s to %s", from, next))
		}
		if err := checkAgentStatusEdit(input.Actor, next); err != nil {
			return false, "", err
		}
		idea.Status = next
	}
	now := a.now().UTC().Truncate(time.Second)
	clearStaleBacklogKeys(idea)
	switch {
	case idea.Status == domain.IdeaDone:
		if idea.CompletedAt == nil {
			idea.CompletedAt = &now
		}
		if idea.Completion == nil {
			// A status edit is the owner's path (CLI without a session, the
			// desktop app, the local API): the completion is confirmed.
			idea.Completion = &domain.IdeaCompletion{By: domain.IdeaCompletedByOwner, Confirmed: true}
		}
	case idea.Status == domain.IdeaOpen && wasTerminal:
		// Reopening is the only edge out of done/dropped: clear both the
		// completion instant and the note, as the contract requires.
		idea.CompletedAt = nil
		idea.CompletionNote = ""
	default:
		idea.CompletedAt = nil
	}
	moved := false
	projectSource := ""
	if selector := strings.TrimSpace(input.ProjectID); selector != "" && selector != "auto" {
		project, source, err := a.resolveIdeaProject(ctx, selector)
		if err != nil {
			return false, "", err
		}
		if project.ID != idea.ProjectID {
			idea.ProjectID = project.ID
			moved = true
			projectSource = source
		}
	}
	if err := idea.Validate(); err != nil {
		return false, "", err
	}
	if err := a.enforceUpdateLimits(originalProjectID, ports.RecordIdea, idea.ID, ideaWriteContent(*idea)); err != nil {
		return false, "", err
	}
	if moved {
		if err := a.checkWriteProtection(idea.ProjectID, recordDataPath(idea.ProjectID, ports.RecordIdea, idea.ID+".md"), false); err != nil {
			return false, "", err
		}
	}
	return moved, projectSource, nil
}

// applyIdeaSchedule applies the due and reminder fields of input.
func applyIdeaSchedule(idea *domain.Idea, input IdeaUpdateInput) error {
	switch {
	case input.ClearDue:
		idea.DueAt = nil
		idea.DueDate = ""
	case input.DueAt != nil:
		if input.DueAt.IsZero() {
			return domain.NewValidationError("idea.dueAt", "must be a real timestamp")
		}
		due := *input.DueAt
		idea.DueAt = &due
		idea.DueDate = ""
	case input.DueDate != nil:
		dueDate := strings.TrimSpace(*input.DueDate)
		if dueDate == "" {
			return domain.NewValidationError("idea.dueDate", "must not be empty; use clear_due")
		}
		if _, err := time.Parse(domain.IdeaDateLayout, dueDate); err != nil {
			return domain.NewValidationError("idea.dueDate",
				fmt.Sprintf("%q is not a %s date", dueDate, domain.IdeaDateLayout))
		}
		idea.DueDate = dueDate
		idea.DueAt = nil
	}
	switch {
	case input.ClearReminder:
		idea.RemindBeforeMinutes = nil
	case input.RemindBeforeMinutes != nil:
		remind := *input.RemindBeforeMinutes
		idea.RemindBeforeMinutes = &remind
	}
	return nil
}

// SnoozeIdea moves the due of one live idea to until (a natural-language
// phrase, an ISO date or RFC3339) and keeps its shape: an all-day idea stays
// all-day, a timed idea stays timed and keeps its time of day when until
// carries none, an idea without a due takes the parsed shape. Done and
// dropped ideas are refused; open, doing and someday keep their status. A
// non-zero expected is the compare-and-swap revision. It never completes an
// idea and leaves the reminder lead untouched.
func (a *App) SnoozeIdea(ctx context.Context, id, until string, expected time.Time) (domain.Idea, error) {
	store, err := a.ideaStore()
	if err != nil {
		return domain.Idea{}, err
	}
	id = strings.TrimSpace(id)
	if err := domain.ValidateRequired("idea.id", id); err != nil {
		return domain.Idea{}, err
	}
	when, err := domain.ParseIdeaUntil(until, a.now(), time.Local)
	if err != nil {
		return domain.Idea{}, err
	}
	idea, err := store.MutateIdea(ctx, id, expected, func(idea *domain.Idea) error {
		if idea.Status.Terminal() {
			return domain.NewValidationError("idea.status",
				fmt.Sprintf("cannot snooze a %s idea; reopen it first", idea.Status))
		}
		if err := applyIdeaSnooze(idea, when, time.Local); err != nil {
			return err
		}
		if err := idea.Validate(); err != nil {
			return err
		}
		// Same protection and legacy-size checks as UpdateIdea.
		return a.enforceUpdateLimits(idea.ProjectID, ports.RecordIdea, idea.ID, ideaWriteContent(*idea))
	})
	if err != nil {
		if idea.ID != "" {
			// Written but not read back, exactly as in UpdateIdea.
			_ = a.afterIdeaWrite(ctx, idea)
		}
		return idea, err
	}
	if err := a.afterIdeaWrite(ctx, idea); err != nil {
		return idea, err
	}
	return idea, nil
}

// applyIdeaSnooze writes the parsed due onto idea under the shape rule.
func applyIdeaSnooze(idea *domain.Idea, when domain.IdeaWhen, loc *time.Location) error {
	switch {
	case idea.DueDate != "":
		// All-day stays all-day: a timed target contributes its local date.
		if when.DueAt != nil {
			idea.DueDate = when.DueAt.In(loc).Format(domain.IdeaDateLayout)
		} else {
			idea.DueDate = when.DueDate
		}
	case idea.DueAt != nil && when.DueAt == nil:
		// Timed stays timed: the new date keeps the old local time of day.
		old := idea.DueAt.In(loc)
		day, err := time.ParseInLocation(domain.IdeaDateLayout, when.DueDate, loc)
		if err != nil {
			return domain.NewValidationError("idea.until", fmt.Sprintf("%q is not a %s date", when.DueDate, domain.IdeaDateLayout))
		}
		moved := time.Date(day.Year(), day.Month(), day.Day(), old.Hour(), old.Minute(), 0, 0, loc)
		idea.DueAt = &moved
	default:
		idea.DueAt, idea.DueDate = when.DueAt, when.DueDate
	}
	return nil
}

// TrashIdea moves one idea to its project's trash. The id is global; an empty
// project, or the project the stored idea names, uses the stored idea as the
// authority. A different explicit project still resolves through the registry
// and must match the idea.
func (a *App) TrashIdea(ctx context.Context, projectID, id string) (domain.Idea, error) {
	store, err := a.ideaStore()
	if err != nil {
		return domain.Idea{}, err
	}
	idea, err := a.GetIdea(ctx, id)
	if err != nil {
		return domain.Idea{}, err
	}
	if selector := strings.TrimSpace(projectID); selector != "" && selector != "auto" && selector != idea.ProjectID {
		project, _, err := a.resolveIdeaProject(ctx, selector)
		if err != nil {
			return domain.Idea{}, err
		}
		if project.ID != idea.ProjectID {
			return domain.Idea{}, fmt.Errorf("idea %q belongs to project %s, not %s: %w",
				idea.ID, idea.ProjectID, project.ID, domain.ErrNotFound)
		}
	}
	if err := store.TrashIdea(ctx, idea.ProjectID, idea.ID); err != nil {
		return domain.Idea{}, err
	}
	if err := a.afterIdeaTrash(ctx, idea); err != nil {
		return idea, err
	}
	return idea, nil
}

// RestoreIdea brings a trashed idea back. The id is global: without an explicit
// project the registered projects are tried in registry order until the trash
// holding the id is found.
func (a *App) RestoreIdea(ctx context.Context, projectID, id string) (domain.Idea, error) {
	store, err := a.ideaStore()
	if err != nil {
		return domain.Idea{}, err
	}
	id = strings.TrimSpace(id)
	if selector := strings.TrimSpace(projectID); selector != "" && selector != "auto" {
		project, _, err := a.resolveIdeaProject(ctx, selector)
		if err != nil {
			return domain.Idea{}, err
		}
		if err := store.RestoreIdea(ctx, project.ID, id); err != nil {
			return domain.Idea{}, err
		}
		return a.finishIdeaRestore(ctx, id)
	}
	projects, err := a.deps.Store.ListProjects(ctx)
	if err != nil {
		return domain.Idea{}, err
	}
	for _, project := range projects {
		restoreErr := store.RestoreIdea(ctx, project.ID, id)
		if restoreErr == nil {
			return a.finishIdeaRestore(ctx, id)
		}
		if errors.Is(restoreErr, domain.ErrNotFound) {
			continue
		}
		return domain.Idea{}, restoreErr
	}
	return domain.Idea{}, fmt.Errorf("trashed idea %q: %w", id, domain.ErrNotFound)
}

func (a *App) finishIdeaRestore(ctx context.Context, id string) (domain.Idea, error) {
	idea, err := a.GetIdea(ctx, id)
	if err != nil {
		return domain.Idea{}, err
	}
	if err := a.afterIdeaWrite(ctx, idea); err != nil {
		return idea, err
	}
	return idea, nil
}

// ideaUpdateGuardAction names a guarded update after what it does, so a claim
// conflict says "drop", "reopen" or "move" rather than "update": `brain idea
// drop` and `reopen` reach the guard through UpdateIdea.
func ideaUpdateGuardAction(idea domain.Idea, input IdeaUpdateInput, move bool) string {
	if input.Status == nil || *input.Status == idea.Status {
		if move {
			return "move"
		}
		return "update"
	}
	switch *input.Status {
	case domain.IdeaDropped:
		return "drop"
	case domain.IdeaOpen:
		return "reopen"
	}
	return "update"
}
