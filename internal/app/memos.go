package app

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// MaxMemoListLimit caps one memo list page: the spec lists at most 2 000 memos
// per project per page. A limit outside 1..MaxMemoListLimit is clamped.
const MaxMemoListLimit = 2000

// MemoInput is a new memo. ProjectID may be an id, an alias or a checkout
// path. Empty ProjectID with IdeaID uses the idea's project; empty both uses
// the personal project, which is created only when CreatePersonal is set.
type MemoInput struct {
	ProjectID string
	Title     string
	Body      string
	IdeaID    string
	RecordID  string
	Harness   string
	Source    string
	Author    domain.MemoAuthor
	Pinned    bool
	// CreatePersonal confirms creating the personal project when it does not
	// exist yet. The engine never creates it implicitly.
	CreatePersonal bool
}

// MemoListOptions narrows ListMemos. ProjectID empty lists every project.
// Limit is clamped to 1..MaxMemoListLimit (zero means the cap); Cursor is the
// opaque NextCursor of a previous page.
type MemoListOptions struct {
	ProjectID string
	IdeaID    string
	RecordID  string
	Query     string
	Pinned    *bool
	Trashed   bool
	Limit     int
	Cursor    string
}

// MemoListResult is one page of memos. Total counts every match before
// paging; NextCursor is empty on the last page. Problems are the memo files
// the store skipped; they are reported, never dropped or rewritten.
type MemoListResult struct {
	Memos      []domain.Memo
	Total      int
	Problems   []ports.RecordProblem
	NextCursor string
}

// MemoUpdateInput edits one memo. Nil means unchanged. Author is the caller
// and always becomes updated_by. ExpectedUpdatedAt is the revision the caller
// read: non-zero is a compare-and-swap; an agent editing a human memo must
// pass it.
type MemoUpdateInput struct {
	ID                string
	ExpectedUpdatedAt time.Time
	Title             *string
	Body              *string
	Pinned            *bool
	Author            domain.MemoAuthor
}

// redact uses the curated redactor ideas use on create.
func (in *MemoInput) redact() {
	redactAll(&in.Title, &in.Body, &in.Harness)
}

// redact uses the edit redactor ideas use on update.
func (in *MemoUpdateInput) redact() {
	if in.Title != nil {
		title := redactEditedText(*in.Title)
		in.Title = &title
	}
	if in.Body != nil {
		body := redactEditedText(*in.Body)
		in.Body = &body
	}
}

// memoStore returns the optional memo capability. A store without it (server
// mode) reports ErrUnsupported.
func (a *App) memoStore() (ports.MemoStore, error) {
	if err := a.requireStore(); err != nil {
		return nil, err
	}
	store, ok := a.deps.Store.(ports.MemoStore)
	if !ok {
		return nil, fmt.Errorf("%w: memos are not supported by this store yet (server mode)", domain.ErrUnsupported)
	}
	return store, nil
}

// resolveMemoProject picks the project of a new memo: an explicit selector
// (never created), else the anchored idea's project, else personal. Personal
// is created only on explicit confirmation. An idea anchor must name a live
// idea of the resolved project on both paths.
func (a *App) resolveMemoProject(ctx context.Context, input MemoInput) (domain.Project, error) {
	selector := strings.TrimSpace(input.ProjectID)
	explicit := selector != "" && selector != "auto"
	if ideaID := strings.TrimSpace(input.IdeaID); ideaID != "" {
		idea, err := a.memoAnchorIdea(ctx, ideaID)
		if err != nil {
			return domain.Project{}, err
		}
		if !explicit {
			return a.explicitIdeaProject(ctx, idea.ProjectID)
		}
		project, err := a.explicitIdeaProject(ctx, selector)
		if err != nil {
			return domain.Project{}, err
		}
		if project.ID != idea.ProjectID {
			return domain.Project{}, domain.NewValidationError("memo.links.idea",
				fmt.Sprintf("idea %s belongs to project %s, not %s", idea.ID, idea.ProjectID, project.ID))
		}
		return project, nil
	}
	if explicit {
		return a.explicitIdeaProject(ctx, selector)
	}
	personal, ok, err := a.LookupProject(ctx, personalProjectID)
	if err != nil {
		return domain.Project{}, err
	}
	if ok {
		return personal, nil
	}
	if !input.CreatePersonal {
		return domain.Project{}, domain.NewValidationError("memo.project", "personal project does not exist; confirm creation")
	}
	return a.ensureProject(ctx, personalProjectID, true)
}

// memoAnchorIdea loads the idea a new memo anchors to. A missing idea is a
// memo.links.idea validation error (the anchor is an argument of the memo),
// whether or not the project was explicit; other errors pass through.
func (a *App) memoAnchorIdea(ctx context.Context, ideaID string) (domain.Idea, error) {
	idea, err := a.GetIdea(ctx, ideaID)
	if errors.Is(err, domain.ErrNotFound) {
		return domain.Idea{}, domain.NewValidationError("memo.links.idea", fmt.Sprintf("idea %s does not exist", ideaID))
	}
	return idea, err
}

// memoProjectSelector is the literal selector checked before resolution: the
// explicit project, or personal when neither a project nor an idea is given
// (resolveMemoProject may create it). An idea-anchored memo resolves to an
// existing project, which the canonical check after resolution covers.
func memoProjectSelector(input MemoInput) string {
	if selector := strings.TrimSpace(input.ProjectID); selector != "" && selector != "auto" {
		return selector
	}
	if strings.TrimSpace(input.IdeaID) != "" {
		return ""
	}
	return personalProjectID
}

// AddMemo redacts, resolves the project, validates and writes one memo file.
// Nothing is written before every refusal point.
func (a *App) AddMemo(ctx context.Context, input MemoInput) (domain.Memo, error) {
	input.redact()
	store, err := a.memoStore()
	if err != nil {
		return domain.Memo{}, err
	}
	if !input.Author.Valid() {
		return domain.Memo{}, domain.NewValidationError("memo.author", fmt.Sprintf("must be human or agent, got %q", input.Author))
	}
	// The effective title (the first body line when the title is empty) is
	// the slug of the file name, so a title glob is caught before personal
	// can be created.
	effectiveTitle := domain.Memo{Title: input.Title, Body: input.Body}.EffectiveTitle()
	if err := a.checkProtectedSelector(memoProjectSelector(input), ports.RecordMemo, effectiveTitle, false); err != nil {
		return domain.Memo{}, err
	}
	project, err := a.resolveMemoProject(ctx, input)
	if err != nil {
		return domain.Memo{}, err
	}
	now := a.now().UTC().Truncate(time.Second)
	memo := domain.Memo{
		ProjectID: project.ID,
		Title:     strings.TrimSpace(input.Title),
		Body:      input.Body,
		Author:    input.Author,
		Harness:   strings.TrimSpace(input.Harness),
		Source:    domain.MemoSource(strings.TrimSpace(input.Source)),
		Links:     domain.MemoLinks{Idea: strings.TrimSpace(input.IdeaID), Record: strings.TrimSpace(input.RecordID)},
		Pinned:    input.Pinned,
		CreatedAt: now,
		UpdatedAt: now,
		UpdatedBy: input.Author,
	}
	if err := memo.Validate(); err != nil {
		return domain.Memo{}, err
	}
	if err := a.checkRecordWrite(project.ID, ports.RecordMemo,
		a.previewRecordFile(ports.RecordMemo, memo.EffectiveTitle()), memoWriteContent(memo), false); err != nil {
		return domain.Memo{}, err
	}
	stored, err := store.AppendMemo(ctx, memo)
	if err != nil {
		return a.writtenMemoFailure(ctx, stored, err)
	}
	if err := a.afterMemoWrite(ctx, stored); err != nil {
		return stored, err
	}
	return stored, nil
}

// ListMemos returns one page of memos with the problem rows of the listed
// projects. An explicit project is resolved without creating anything.
func (a *App) ListMemos(ctx context.Context, opts MemoListOptions) (MemoListResult, error) {
	store, err := a.memoStore()
	if err != nil {
		return MemoListResult{}, err
	}
	filter := ports.MemoFilter{
		IdeaID:   strings.TrimSpace(opts.IdeaID),
		RecordID: strings.TrimSpace(opts.RecordID),
		Query:    opts.Query,
		Pinned:   opts.Pinned,
		Trashed:  opts.Trashed,
		Limit:    clampMemoLimit(opts.Limit),
		Cursor:   strings.TrimSpace(opts.Cursor),
	}
	// nil problem scope is every project directory holding memos: a global
	// listing shows orphan memos, so it reports their problem rows too.
	var projectIDs []string
	if selector := strings.TrimSpace(opts.ProjectID); selector != "" && selector != "auto" {
		project, err := a.explicitIdeaProject(ctx, selector)
		if err != nil {
			return MemoListResult{}, err
		}
		filter.ProjectID = project.ID
		projectIDs = []string{project.ID}
	}
	memos, total, err := store.ListMemos(ctx, filter)
	if err != nil {
		return MemoListResult{}, err
	}
	result := MemoListResult{Memos: memos, Total: total}
	if offset, _ := strconv.Atoi(filter.Cursor); offset+len(memos) < total {
		result.NextCursor = strconv.Itoa(offset + len(memos))
	}
	if opts.Trashed {
		return result, nil
	}
	problems, err := a.kindProblems(ctx, projectIDs, ports.RecordMemo)
	if err != nil {
		return MemoListResult{}, err
	}
	result.Problems = problems
	return result, nil
}

func clampMemoLimit(limit int) int {
	if limit <= 0 || limit > MaxMemoListLimit {
		return MaxMemoListLimit
	}
	return limit
}

// TrashedRecordProject reports the project whose trash holds the idea or memo
// id. A store without trash lookup reports not found.
func (a *App) TrashedRecordProject(ctx context.Context, kind, id string) (string, bool, error) {
	if err := a.requireStore(); err != nil {
		return "", false, err
	}
	locator, ok := a.deps.Store.(ports.TrashLocator)
	if !ok {
		return "", false, nil
	}
	return locator.TrashedRecordProject(ctx, kind, strings.TrimSpace(id))
}

// GetMemo finds one live memo by its globally unique id. A problem file
// returns the typed domain.ProblemError.
func (a *App) GetMemo(ctx context.Context, id string) (domain.Memo, error) {
	store, err := a.memoStore()
	if err != nil {
		return domain.Memo{}, err
	}
	return store.GetMemo(ctx, strings.TrimSpace(id))
}

// UpdateMemo edits title, body or pin inside the store's atomic MutateMemo.
// The caller's author always becomes updated_by. An agent editing a human
// memo must pass the revision it read (no blind overwrite); a stale revision
// returns the store's domain.RevisionConflictError unchanged.
func (a *App) UpdateMemo(ctx context.Context, input MemoUpdateInput) (domain.Memo, error) {
	input.redact()
	store, err := a.memoStore()
	if err != nil {
		return domain.Memo{}, err
	}
	id := strings.TrimSpace(input.ID)
	if err := domain.ValidateRequired("memo.id", id); err != nil {
		return domain.Memo{}, err
	}
	if !input.Author.Valid() {
		return domain.Memo{}, domain.NewValidationError("memo.author", fmt.Sprintf("must be human or agent, got %q", input.Author))
	}
	memo, err := store.MutateMemo(ctx, id, input.ExpectedUpdatedAt, func(memo *domain.Memo) error {
		return a.applyMemoUpdate(memo, input)
	})
	if err != nil {
		return a.writtenMemoFailure(ctx, memo, err)
	}
	if err := a.afterMemoWrite(ctx, memo); err != nil {
		return memo, err
	}
	return memo, nil
}

// applyMemoUpdate runs under the store lock on the freshly read memo, so the
// human-memo guard sees the stored author and last writer, not a stale copy.
// A memo a human wrote or last edited is human text.
func (a *App) applyMemoUpdate(memo *domain.Memo, input MemoUpdateInput) error {
	humanText := memo.Author == domain.MemoAuthorHuman || memo.UpdatedBy == domain.MemoAuthorHuman
	if humanText && input.Author == domain.MemoAuthorAgent && input.ExpectedUpdatedAt.IsZero() {
		return domain.NewValidationError("memo.expected_updated_at", "required to edit a human memo")
	}
	if input.Title != nil {
		memo.Title = strings.TrimSpace(*input.Title)
	}
	if input.Body != nil {
		memo.Body = *input.Body
	}
	if input.Pinned != nil {
		memo.Pinned = *input.Pinned
	}
	memo.UpdatedBy = input.Author
	if err := memo.Validate(); err != nil {
		return err
	}
	return a.enforceUpdateLimits(memo.ProjectID, ports.RecordMemo, memo.ID, memoWriteContent(*memo))
}

// TrashMemo moves one memo to its project's trash. The id is global; an
// explicit project must match the stored memo.
func (a *App) TrashMemo(ctx context.Context, projectID, id string) (domain.Memo, error) {
	store, err := a.memoStore()
	if err != nil {
		return domain.Memo{}, err
	}
	memo, err := a.GetMemo(ctx, id)
	if err != nil {
		return domain.Memo{}, err
	}
	if selector := strings.TrimSpace(projectID); selector != "" && selector != "auto" && selector != memo.ProjectID {
		project, err := a.explicitIdeaProject(ctx, selector)
		if err != nil {
			return domain.Memo{}, err
		}
		if project.ID != memo.ProjectID {
			return domain.Memo{}, fmt.Errorf("memo %q belongs to project %s, not %s: %w",
				memo.ID, memo.ProjectID, project.ID, domain.ErrNotFound)
		}
	}
	if err := store.TrashMemo(ctx, memo.ProjectID, memo.ID); err != nil {
		return domain.Memo{}, err
	}
	if err := a.deleteIdeaIndexKey(ctx, memo.ProjectID, memo.ID); err != nil {
		return memo, fmt.Errorf("memo %s was trashed but the search index update failed: %w", memo.ID, err)
	}
	return memo, nil
}

// RestoreMemo brings a trashed memo back. Without an explicit project the
// registered projects are tried in registry order.
func (a *App) RestoreMemo(ctx context.Context, projectID, id string) (domain.Memo, error) {
	store, err := a.memoStore()
	if err != nil {
		return domain.Memo{}, err
	}
	id = strings.TrimSpace(id)
	if selector := strings.TrimSpace(projectID); selector != "" && selector != "auto" {
		project, err := a.explicitIdeaProject(ctx, selector)
		if err != nil {
			return domain.Memo{}, err
		}
		if err := store.RestoreMemo(ctx, project.ID, id); err != nil {
			return domain.Memo{}, err
		}
		return a.finishMemoRestore(ctx, id)
	}
	projects, err := a.deps.Store.ListProjects(ctx)
	if err != nil {
		return domain.Memo{}, err
	}
	for _, project := range projects {
		restoreErr := store.RestoreMemo(ctx, project.ID, id)
		if restoreErr == nil {
			return a.finishMemoRestore(ctx, id)
		}
		if !errors.Is(restoreErr, domain.ErrNotFound) {
			return domain.Memo{}, restoreErr
		}
	}
	return domain.Memo{}, fmt.Errorf("trashed memo %q: %w", id, domain.ErrNotFound)
}

func (a *App) finishMemoRestore(ctx context.Context, id string) (domain.Memo, error) {
	memo, err := a.GetMemo(ctx, id)
	if err != nil {
		return domain.Memo{}, err
	}
	if err := a.afterMemoWrite(ctx, memo); err != nil {
		return memo, err
	}
	return memo, nil
}

// writtenMemoFailure handles a store error. A non-zero memo means the store
// committed the write but could not read it back: the index is still
// refreshed from the written copy and the error is reported with it.
func (a *App) writtenMemoFailure(ctx context.Context, written domain.Memo, err error) (domain.Memo, error) {
	if written.ID == "" {
		return domain.Memo{}, err
	}
	// An index failure is secondary to the read-back failure reported here.
	_ = a.afterMemoWrite(ctx, written)
	return written, err
}

// afterMemoWrite projects a written memo into the search index, where only an
// explicit memo kind filter finds it. Like ideas, a failure reports "written
// but not indexed" and marks the projection dirty; the error never carries
// the memo body.
func (a *App) afterMemoWrite(ctx context.Context, memo domain.Memo) error {
	if a.deps.Index == nil {
		return nil
	}
	if err := a.upsertIndex(ctx, memoDocument(memo)); err != nil {
		return fmt.Errorf("memo %s was written but the search index update failed: %w", memo.ID, err)
	}
	return nil
}

// memoDocument projects one memo into the search index under kind memo.
// Default search and context exclude the kind (ports.RetrievalExcludedKinds).
func memoDocument(memo domain.Memo) ports.Document {
	updated := updatedOrCreated(memo.UpdatedAt, memo.CreatedAt)
	return ports.Document{
		ID:               indexKey(memo.ProjectID, memo.ID),
		ProjectID:        memo.ProjectID,
		Kind:             ports.RecordMemo,
		Title:            memo.EffectiveTitle(),
		Body:             memo.Body,
		Origin:           string(memo.Author),
		UpdatedAt:        updated,
		ContentUpdatedAt: updated,
		ValidFrom:        memo.CreatedAt,
		Pinned:           memo.Pinned,
	}
}

// indexMemos upserts every live memo of every project (orphan directories
// included), mirroring indexIdeas.
func (a *App) indexMemos(ctx context.Context, upsert func(ports.Document) error) (int, error) {
	store, ok := a.deps.Store.(ports.MemoStore)
	if !ok {
		return 0, nil
	}
	memos, _, err := store.ListMemos(ctx, ports.MemoFilter{})
	if err != nil {
		return 0, fmt.Errorf("list memos: %w", err)
	}
	for index, memo := range memos {
		if err := upsert(memoDocument(memo)); err != nil {
			return index, fmt.Errorf("index memo %s: %w", memo.ID, err)
		}
	}
	return len(memos), nil
}
