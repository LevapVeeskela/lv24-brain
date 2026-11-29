package fsstore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/markdown"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// memosDir is the per-project directory of memo files
// (projects/<id>/memos/<memo-id>.md). Trashed memos live in
// projects/<id>/trash/memos/.
const memosDir = "memos"

// memoMutateAttempts bounds how often MutateMemo re-locates a memo whose file
// vanished between the lookup and the lock. Memos never move between
// projects, so only a concurrent trash and restore can cause it.
const memoMutateAttempts = ideaMutateAttempts

var _ ports.MemoStore = (*Store)(nil)

// memoLinksFrontmatter is the on-disk form of domain.MemoLinks.
type memoLinksFrontmatter struct {
	Idea   string `yaml:"idea,omitempty"`
	Record string `yaml:"record,omitempty"`
}

// memoFrontmatter is the on-disk form of one memo (spec §5.2). The body is the
// Markdown after the frontmatter. Memo bodies are personal text: the store
// never logs them, and error messages name the path and id, not the content.
type memoFrontmatter struct {
	markdown.Frontmatter `yaml:",inline"`
	ID                   string                `yaml:"id"`
	Title                string                `yaml:"title,omitempty"`
	Author               domain.MemoAuthor     `yaml:"author"`
	Harness              string                `yaml:"harness,omitempty"`
	Source               domain.MemoSource     `yaml:"source"`
	Links                *memoLinksFrontmatter `yaml:"links,omitempty"`
	Pinned               bool                  `yaml:"pinned"`
	CreatedAt            time.Time             `yaml:"created_at"`
	UpdatedBy            domain.MemoAuthor     `yaml:"updated_by"`
}

func memoProblem(path, reason string) error {
	return recordProblem(ports.RecordMemo, path, reason)
}

func memoIDError(id string) error {
	return domain.NewValidationError("memo.id", fmt.Sprintf("%q is not a memo id", id))
}

// renderMemo writes the frontmatter of the contract plus the body.
func renderMemo(memo domain.Memo) ([]byte, error) {
	frontmatter := memoFrontmatter{
		Frontmatter: markdown.Frontmatter{
			ProjectID:     memo.ProjectID,
			Kind:          ports.RecordMemo,
			UpdatedAt:     memo.UpdatedAt.UTC(),
			SchemaVersion: SchemaVersion,
		},
		ID:        memo.ID,
		Title:     memo.Title,
		Author:    memo.Author,
		Harness:   memo.Harness,
		Source:    memo.Source,
		Pinned:    memo.Pinned,
		CreatedAt: memo.CreatedAt.UTC(),
		UpdatedBy: memo.UpdatedBy,
	}
	if !memo.Links.IsZero() {
		frontmatter.Links = &memoLinksFrontmatter{Idea: memo.Links.Idea, Record: memo.Links.Record}
	}
	body := strings.TrimRight(memo.Body, "\n")
	if body != "" {
		body += "\n"
	}
	raw, err := markdown.Render(frontmatter, body)
	if err != nil {
		return nil, fmt.Errorf("fsstore: render memo %q: %w", memo.ID, err)
	}
	return raw, nil
}

// readMemoFile parses one memo file found in the directory of projectID. A
// trashed file may carry the "<id>-N" suffix of a repeated trash.
func readMemoFile(path, projectID string, trashed bool) (domain.Memo, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return domain.Memo{}, err
	}
	if reason := conflictMarkerReason(raw); reason != "" {
		return domain.Memo{}, memoProblem(path, reason)
	}
	var frontmatter memoFrontmatter
	body, err := markdown.Parse(raw, &frontmatter)
	if err != nil {
		return domain.Memo{}, memoProblem(path, err.Error())
	}
	// validateRecordFrontmatter refuses another kind and a newer schema; it
	// tolerates a missing kind (legacy notes), which a memo file never is.
	if err := validateRecordFrontmatter(path, frontmatter.Frontmatter, ports.RecordMemo); err != nil {
		return domain.Memo{}, memoProblem(path, err.Error())
	}
	if frontmatter.Kind == "" {
		return domain.Memo{}, memoProblem(path, fmt.Sprintf("kind is required (expected %q)", ports.RecordMemo))
	}
	if err := checkProjectMatch(path, frontmatter.ProjectID, projectID); err != nil {
		return domain.Memo{}, memoProblem(path, err.Error())
	}
	id := strings.TrimSpace(frontmatter.ID)
	if !domain.IsRecordID(ports.RecordMemo, id) {
		return domain.Memo{}, memoProblem(path, fmt.Sprintf("%q is not a memo id", id))
	}
	stem := strings.TrimSuffix(filepath.Base(path), ".md")
	if stem != id && !(trashed && trashStemMatches(stem, id)) {
		return domain.Memo{}, memoProblem(path, fmt.Sprintf("file name %q does not match id %q", stem, id))
	}
	memo := domain.Memo{
		ID:        id,
		ProjectID: strings.TrimSpace(frontmatter.ProjectID),
		Title:     frontmatter.Title,
		Body:      strings.TrimRight(body, "\n"),
		Author:    frontmatter.Author,
		Harness:   frontmatter.Harness,
		Source:    frontmatter.Source,
		Pinned:    frontmatter.Pinned,
		CreatedAt: frontmatter.CreatedAt.UTC(),
		// Whole seconds, like the RFC3339 revision token (see readIdeaFileAs).
		UpdatedAt: frontmatter.UpdatedAt.UTC().Truncate(time.Second),
		UpdatedBy: frontmatter.UpdatedBy,
	}
	if frontmatter.Links != nil {
		memo.Links = domain.MemoLinks{Idea: frontmatter.Links.Idea, Record: frontmatter.Links.Record}
	}
	if memo.UpdatedBy == "" {
		memo.UpdatedBy = memo.Author
	}
	if memo.ProjectID == "" {
		return domain.Memo{}, memoProblem(path, "project_id is required")
	}
	if err := memo.Validate(); err != nil {
		return domain.Memo{}, memoProblem(path, err.Error())
	}
	return memo, nil
}

// memoKindDir is the directory of live or trashed memos, relative to a
// project directory.
func memoKindDir(trashed bool) string {
	if trashed {
		return filepath.Join(trashDir, memosDir)
	}
	return memosDir
}

// scanMemos reads every live or trashed memo of one project. Unparsable files
// are skipped and returned as problems. The project id is a directory name,
// not a registry lookup, so a memo of a removed project stays readable. An id
// listed in duplicates is a problem row in every project holding it and is
// never returned as a memo; trash listings pass nil (a trash copy is not live).
func (s *Store) scanMemos(ctx context.Context, projectID string, trashed bool, duplicates map[string][]string) ([]domain.Memo, []Problem, error) {
	if err := contextError(ctx); err != nil {
		return nil, nil, err
	}
	projectPath, err := s.projectDir(projectID)
	if err != nil {
		return nil, nil, err
	}
	scan := singleFileScan[domain.Memo]{
		kind:     ports.RecordMemo,
		precheck: duplicatePrecheck(duplicates),
		read:     func(path string) (domain.Memo, error) { return readMemoFile(path, projectID, trashed) },
	}
	if trashed {
		// A memo trashed twice has <id>.md and <id>-N.md; the listing shows
		// the id once, as the copy restore brings back.
		scan.keepPaths = newestTrashPaths(ports.RecordMemo)
	}
	return scanRecordFiles(ctx, filepath.Join(projectPath, memoKindDir(trashed)), scan)
}

// AppendMemo writes projects/<project>/memos/<memo-id>.md create-only and
// returns the memo as stored.
func (s *Store) AppendMemo(ctx context.Context, memo domain.Memo) (domain.Memo, error) {
	if err := contextError(ctx); err != nil {
		return domain.Memo{}, err
	}
	now := s.nowUTC()
	createdSupplied := !memo.CreatedAt.IsZero()
	memo.CreatedAt = utcOrNow(memo.CreatedAt, now)
	memo.UpdatedAt = utcOrNow(memo.UpdatedAt, now)
	if memo.UpdatedBy == "" {
		memo.UpdatedBy = memo.Author
	}
	memo.ID = strings.TrimSpace(memo.ID)
	if memo.ID == "" {
		memo.ID = domain.NewMemoID(memo.CreatedAt, memo.EffectiveTitle())
	}
	if !domain.IsRecordID(ports.RecordMemo, memo.ID) {
		return domain.Memo{}, memoIDError(memo.ID)
	}
	// A caller-supplied id with a supplied created_at (an import) must carry
	// the UTC date of created_at, as NewMemoID does. A mismatch is refused,
	// never regenerated: a pinned id must not silently change.
	if date, _ := domain.RecordIDDate(ports.RecordMemo, memo.ID); createdSupplied && date != memo.CreatedAt.Format(domain.IdeaDateLayout) {
		return domain.Memo{}, domain.NewValidationError("memo.id", fmt.Sprintf(
			"%q carries the date %s, but created_at is on %s", memo.ID, date, memo.CreatedAt.Format(domain.IdeaDateLayout)))
	}
	if err := memo.Validate(); err != nil {
		return domain.Memo{}, err
	}
	if err := s.requireProject(memo.ProjectID); err != nil {
		return domain.Memo{}, err
	}
	dir, err := s.projectDir(memo.ProjectID)
	if err != nil {
		return domain.Memo{}, err
	}
	raw, err := renderMemo(memo)
	if err != nil {
		return domain.Memo{}, err
	}
	liveDir := filepath.Join(dir, memosDir)
	if err := publishRecordBytesExact(liveDir, ports.RecordMemo, memo.ID, raw); err != nil {
		return domain.Memo{}, fmt.Errorf("fsstore: write memo %q: %w", memo.ID, err)
	}
	return readWrittenMemo(filepath.Join(liveDir, memo.ID+".md"), memo)
}

// utcOrNow returns at in UTC (now when zero) truncated to whole seconds: rows
// format revisions as RFC3339 seconds, so a stored fraction (a bundle line)
// would make every later compare-and-swap fail.
func utcOrNow(at, now time.Time) time.Time {
	if at.IsZero() {
		return now.Truncate(time.Second)
	}
	return at.UTC().Truncate(time.Second)
}

// readWrittenMemo returns a memo as stored, so callers and CAS clients see
// the real revision and the parsed form, exactly what GetMemo would return. A
// failed read-back returns memo, the written copy, with the error: the write
// is committed and the caller must still refresh its index.
func readWrittenMemo(path string, memo domain.Memo) (domain.Memo, error) {
	if recordReadBackHook != nil {
		recordReadBackHook(path)
	}
	written, err := readMemoFile(path, memo.ProjectID, false)
	if err != nil {
		return memo, fmt.Errorf("fsstore: memo %q was written but could not be read back: %w", memo.ID, err)
	}
	return written, nil
}

// ListMemos returns the page of memos matching filter and the total number of
// matches.
func (s *Store) ListMemos(ctx context.Context, filter ports.MemoFilter) ([]domain.Memo, int, error) {
	if err := contextError(ctx); err != nil {
		return nil, 0, err
	}
	offset, err := parseMemoCursor(filter.Cursor)
	if err != nil {
		return nil, 0, err
	}
	projectIDs, err := s.memoProjectIDs(ctx, filter)
	if err != nil {
		return nil, 0, err
	}
	var duplicates map[string][]string
	if !filter.Trashed {
		if duplicates, err = s.duplicateMemoIDs(ctx); err != nil {
			return nil, 0, err
		}
	}
	matched := make([]domain.Memo, 0)
	for _, projectID := range projectIDs {
		memos, _, err := s.scanMemos(ctx, projectID, filter.Trashed, duplicates)
		if err != nil {
			return nil, 0, err
		}
		for _, memo := range memos {
			if memoMatchesFilter(memo, filter) {
				matched = append(matched, memo)
			}
		}
	}
	sortMemos(matched)
	total := len(matched)
	if offset >= total {
		return []domain.Memo{}, total, nil
	}
	page := matched[offset:]
	if filter.Limit > 0 && len(page) > filter.Limit {
		page = page[:filter.Limit]
	}
	return page, total, nil
}

// duplicateMemoIDs maps every live memo id stored in more than one project
// directory to the sorted project ids holding it.
func (s *Store) duplicateMemoIDs(ctx context.Context) (map[string][]string, error) {
	return s.duplicateRecordIDs(ctx, memosDir, ports.RecordMemo)
}

// MemoProblems reports the memo problem rows of the given projects only:
// unreadable, conflicted or malformed memo files and ids duplicated in another
// project. Unlike Problems it never scans notes, decisions, attempts, handoffs
// or ideas, and it computes the duplicate ids once for all projects. An empty
// projectIDs means every lookup project, orphan memo directories included,
// matching a global ListMemos.
func (s *Store) MemoProblems(ctx context.Context, projectIDs []string) ([]Problem, error) {
	return s.singleFileProblems(ctx, projectIDs, memosDir, s.duplicateMemoIDs,
		func(projectID string, duplicates map[string][]string) ([]Problem, error) {
			_, problems, err := s.scanMemos(ctx, projectID, false, duplicates)
			return problems, err
		})
}

var _ ports.MemoProblemReporter = (*Store)(nil)

// memoProjectIDs resolves the project scope of a filter. An explicit project
// stays registry-validated so a typo never creates a scope; a global list keeps
// orphan memo directories visible.
func (s *Store) memoProjectIDs(ctx context.Context, filter ports.MemoFilter) ([]string, error) {
	if strings.TrimSpace(filter.ProjectID) != "" {
		return s.registeredOrAllProjectIDs(ctx, filter.ProjectID)
	}
	return s.lookupProjectIDs(ctx, memoKindDir(filter.Trashed))
}

// parseMemoCursor reads the decimal offset cursor of ports.MemoFilter.
func parseMemoCursor(cursor string) (int, error) {
	cursor = strings.TrimSpace(cursor)
	if cursor == "" {
		return 0, nil
	}
	offset, err := strconv.Atoi(cursor)
	if err != nil || offset < 0 {
		return 0, domain.NewValidationError("memo.cursor", fmt.Sprintf("%q is not a list cursor", cursor))
	}
	return offset, nil
}

// memoMatchesFilter applies the filter semantics of ports.MemoFilter.
func memoMatchesFilter(memo domain.Memo, filter ports.MemoFilter) bool {
	if idea := strings.TrimSpace(filter.IdeaID); idea != "" && memo.Links.Idea != idea {
		return false
	}
	if record := strings.TrimSpace(filter.RecordID); record != "" && memo.Links.Record != record {
		return false
	}
	if filter.Pinned != nil && memo.Pinned != *filter.Pinned {
		return false
	}
	query := strings.ToLower(strings.TrimSpace(filter.Query))
	if query == "" {
		return true
	}
	return strings.Contains(strings.ToLower(memo.Title), query) ||
		strings.Contains(strings.ToLower(memo.Body), query)
}

// sortMemos orders pinned first, then updated_at descending, then id.
func sortMemos(memos []domain.Memo) {
	sort.SliceStable(memos, func(i, j int) bool {
		left, right := memos[i], memos[j]
		if left.Pinned != right.Pinned {
			return left.Pinned
		}
		if !left.UpdatedAt.Equal(right.UpdatedAt) {
			return left.UpdatedAt.After(right.UpdatedAt)
		}
		return left.ID < right.ID
	})
}

// GetMemo finds a live memo by its globally unique id.
func (s *Store) GetMemo(ctx context.Context, id string) (domain.Memo, error) {
	if err := contextError(ctx); err != nil {
		return domain.Memo{}, err
	}
	id = strings.TrimSpace(id)
	if !domain.IsRecordID(ports.RecordMemo, id) {
		return domain.Memo{}, memoIDError(id)
	}
	projectID, path, err := s.findMemoFile(ctx, id)
	if err != nil {
		return domain.Memo{}, err
	}
	info, statErr := os.Stat(path)
	if os.IsNotExist(statErr) {
		return domain.Memo{}, notFound(ports.RecordMemo, id)
	}
	if statErr != nil {
		return domain.Memo{}, fmt.Errorf("fsstore: stat memo %q: %w", id, statErr)
	}
	if info.Size() == 0 {
		return domain.Memo{}, memoProblem(path, interruptedWriteReason)
	}
	memo, err := readMemoFile(path, projectID, false)
	if err != nil {
		return domain.Memo{}, fmt.Errorf("fsstore: memo %q: %w", id, err)
	}
	return memo, nil
}

// findMemoFile returns the project and path of a live memo file by id. An id
// found in two project directories (a git merge of two machines) is a typed
// ProblemError naming both projects, never the first hit. Memos never move, so
// unlike ideas there is no in-flight move to wait for.
func (s *Store) findMemoFile(ctx context.Context, id string) (string, string, error) {
	hits, err := s.recordFileHits(ctx, memosDir, ports.RecordMemo, id)
	if err != nil {
		return "", "", err
	}
	switch len(hits) {
	case 0:
		return "", "", notFound(ports.RecordMemo, id)
	case 1:
		return hits[0].projectID, hits[0].path, nil
	}
	owners := make([]string, 0, len(hits))
	for _, hit := range hits {
		owners = append(owners, hit.projectID)
	}
	sort.Strings(owners)
	return "", "", memoProblem(hits[0].path, duplicateIDReason(owners))
}

// MutateMemo is the atomic read-modify-write of one memo. It uses the same
// interprocess file lock and compare-and-swap as MutateIdea, so concurrent
// writers (goroutines, the CLI, MCP and the desktop app) serialize and one
// compare-and-swap wins.
func (s *Store) MutateMemo(ctx context.Context, id string, expectedUpdatedAt time.Time, mutate func(*domain.Memo) error) (domain.Memo, error) {
	if err := contextError(ctx); err != nil {
		return domain.Memo{}, err
	}
	id = strings.TrimSpace(id)
	if !domain.IsRecordID(ports.RecordMemo, id) {
		return domain.Memo{}, memoIDError(id)
	}
	if mutate == nil {
		return domain.Memo{}, domain.NewValidationError("memo.mutate", "is required")
	}
	return mutateRecordFile(ctx, ports.RecordMemo, id, memoMutateAttempts,
		func() (string, string, error) { return s.findMemoFile(ctx, id) },
		func(projectID, path string) (domain.Memo, error) {
			current, err := readMemoFile(path, projectID, false)
			if err != nil {
				return domain.Memo{}, fmt.Errorf("fsstore: memo %q: %w", id, err)
			}
			return s.mutateLockedMemo(ctx, current, path, expectedUpdatedAt, mutate)
		})
}

// mutateLockedMemo applies one mutation to the freshly read current memo and
// writes it in place. The caller holds the lock of path.
func (s *Store) mutateLockedMemo(ctx context.Context, current domain.Memo, path string,
	expectedUpdatedAt time.Time, mutate func(*domain.Memo) error) (domain.Memo, error) {
	if err := checkRecordRevision(ports.RecordMemo, current.ID, current.UpdatedAt, expectedUpdatedAt); err != nil {
		return domain.Memo{}, err
	}
	memo := current
	if err := mutate(&memo); err != nil {
		return domain.Memo{}, err
	}
	if err := contextError(ctx); err != nil {
		return domain.Memo{}, err
	}
	if memo.ProjectID != current.ProjectID {
		return domain.Memo{}, domain.NewValidationError("memo.projectId", "a memo cannot move to another project")
	}
	// Creation facts are immutable: who made the memo, through which surface,
	// and when. updated_by is the only author field an edit changes.
	memo.ID = current.ID
	memo.Author = current.Author
	memo.Harness = current.Harness
	memo.Source = current.Source
	memo.CreatedAt = current.CreatedAt
	if memo.UpdatedBy == "" {
		memo.UpdatedBy = current.UpdatedBy
	}
	memo.UpdatedAt = nextRecordRevision(s.nowUTC(), current.UpdatedAt)
	if err := memo.Validate(); err != nil {
		return domain.Memo{}, err
	}
	raw, err := renderMemo(memo)
	if err != nil {
		return domain.Memo{}, err
	}
	if err := writeFileAtomic(path, raw); err != nil {
		return domain.Memo{}, fmt.Errorf("fsstore: write memo %q: %w", memo.ID, err)
	}
	return readWrittenMemo(path, memo)
}

// TrashMemo moves one live memo file to projects/<project>/trash/memos/ byte
// for byte. A problem file is never moved: it stays for manual resolution and
// the typed error names its path and reason.
func (s *Store) TrashMemo(ctx context.Context, projectID, id string) error {
	if err := contextError(ctx); err != nil {
		return err
	}
	id = strings.TrimSpace(id)
	if !domain.IsRecordID(ports.RecordMemo, id) {
		return memoIDError(id)
	}
	projectDir, err := s.projectDir(projectID)
	if err != nil {
		return err
	}
	path := filepath.Join(projectDir, memosDir, id+".md")
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return notFound(ports.RecordMemo, id)
		}
		return fmt.Errorf("fsstore: stat memo %q: %w", id, err)
	}
	// A problem file is never moved: an id stored in a second project is such
	// a problem too, exactly as TrashIdea refuses it.
	var problem *domain.ProblemError
	if _, _, err := s.findMemoFile(ctx, id); errors.As(err, &problem) {
		return err
	}
	if _, err := readMemoFile(path, projectID, false); err != nil {
		return err
	}
	return trashRecordFile(ctx, path, filepath.Join(projectDir, memoKindDir(true)), ports.RecordMemo, id)
}

// RestoreMemo moves a trashed memo back. A live file with the same id is never
// overwritten.
func (s *Store) RestoreMemo(ctx context.Context, projectID, id string) error {
	if err := contextError(ctx); err != nil {
		return err
	}
	id = strings.TrimSpace(id)
	if !domain.IsRecordID(ports.RecordMemo, id) {
		return memoIDError(id)
	}
	if err := s.requireProject(projectID); err != nil {
		return err
	}
	projectDir, err := s.projectDir(projectID)
	if err != nil {
		return err
	}
	guard := s.restoreGuard(ctx, memosDir, ports.RecordMemo, projectID, id, func(path string) error {
		_, err := readMemoFile(path, projectID, true)
		return err
	})
	return restoreRecordFile(filepath.Join(projectDir, memoKindDir(true)), filepath.Join(projectDir, memosDir), ports.RecordMemo, id, guard)
}
