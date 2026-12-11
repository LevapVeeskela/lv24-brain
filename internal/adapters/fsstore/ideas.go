package fsstore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/markdown"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// ideasDir is the per-project directory of idea files. Ideas are one file each
// (projects/<id>/ideas/<idea-id>.md), unlike notes, which share a daily file.
const ideasDir = "ideas"

var _ ports.IdeaStore = (*Store)(nil)

// ideaSourceFrontmatter is the on-disk form of domain.IdeaSource. It is
// intentionally smaller than sourceRefFrontmatter: an idea source has no
// project and no external item fields.
type ideaSourceFrontmatter struct {
	Type    string `yaml:"type"`
	ID      string `yaml:"id,omitempty"`
	Harness string `yaml:"harness,omitempty"`
}

// ideaFrontmatter is the on-disk form of one idea. due_at and completed_at are
// strings, not timestamps: due_at must keep the supplied offset (a YAML
// timestamp can be coerced to UTC), and completed_at must be omitted cleanly
// when unset. due_date is a string so no date coercion can shift a local
// calendar date.
type ideaFrontmatter struct {
	markdown.Frontmatter  `yaml:",inline"`
	provenanceFrontmatter `yaml:",inline"`
	validityFrontmatter   `yaml:",inline"`
	relationsFrontmatter  `yaml:",inline"`
	mergeFrontmatter      `yaml:",inline"`
	reviewFrontmatter     `yaml:",inline"`
	taxonomyFrontmatter   `yaml:",inline"`
	ID                    string                 `yaml:"id,omitempty"`
	Title                 string                 `yaml:"title,omitempty"`
	Status                domain.IdeaStatus      `yaml:"status,omitempty"`
	Priority              domain.IdeaPriority    `yaml:"priority,omitempty"`
	DueAt                 string                 `yaml:"due_at,omitempty"`
	DueDate               string                 `yaml:"due_date,omitempty"`
	RemindBeforeMinutes   *int                   `yaml:"remind_before_minutes,omitempty"`
	Tags                  []string               `yaml:"tags,omitempty"`
	Source                *ideaSourceFrontmatter `yaml:"source,omitempty"`
	CompletedAt           string                 `yaml:"completed_at,omitempty"`
	CompletionNote        string                 `yaml:"completion_note,omitempty"`
	// claim, completion and deferred are the optional S9 backlog keys. They
	// are nested mappings under new top-level keys: an engine up to 0.32
	// decodes the frontmatter without KnownFields and skips them.
	Claim      *ideaClaimFrontmatter      `yaml:"claim,omitempty"`
	Completion *ideaCompletionFrontmatter `yaml:"completion,omitempty"`
	Deferred   *ideaDeferredFrontmatter   `yaml:"deferred,omitempty"`
	CreatedAt  time.Time                  `yaml:"created_at,omitempty"`
}

func ideaSourceToFrontmatter(source *domain.IdeaSource) *ideaSourceFrontmatter {
	if source == nil {
		return nil
	}
	return &ideaSourceFrontmatter{Type: source.Type, ID: source.ID, Harness: source.Harness}
}

func ideaSourceFromFrontmatter(source *ideaSourceFrontmatter) *domain.IdeaSource {
	if source == nil {
		return nil
	}
	return &domain.IdeaSource{Type: source.Type, ID: source.ID, Harness: source.Harness}
}

// formatIdeaDueAt keeps the offset of a timed due. A zero time is omitted: an
// idea with no due has neither due_at nor due_date.
func formatIdeaDueAt(at *time.Time) string {
	if at == nil || at.IsZero() {
		return ""
	}
	return at.Format(time.RFC3339Nano)
}

func formatIdeaTime(at *time.Time) string {
	if at == nil || at.IsZero() {
		return ""
	}
	return at.UTC().Format(time.RFC3339Nano)
}

func parseIdeaDueAt(raw string) (*time.Time, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return nil, nil
	}
	at, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return nil, domain.NewValidationError("idea.dueAt", fmt.Sprintf("%q is not an RFC3339 timestamp", raw))
	}
	if at.IsZero() {
		return nil, nil
	}
	return &at, nil
}

func parseIdeaCompletedAt(raw string) (*time.Time, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return nil, nil
	}
	at, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return nil, domain.NewValidationError("idea.completedAt", fmt.Sprintf("%q is not an RFC3339 timestamp", raw))
	}
	if at.IsZero() {
		return nil, nil
	}
	utc := at.UTC()
	return &utc, nil
}

func normalizedIdeaStatus(status domain.IdeaStatus) domain.IdeaStatus {
	if status == "" {
		return domain.IdeaOpen
	}
	return status
}

func normalizedIdeaPriority(priority domain.IdeaPriority) domain.IdeaPriority {
	if priority == "" {
		return domain.IdeaPriorityNormal
	}
	return priority
}

// renderIdea writes the frontmatter of the contract plus the body verbatim.
// The title stays in the frontmatter and is not repeated in the body.
func renderIdea(idea domain.Idea, updatedAt time.Time) ([]byte, error) {
	frontmatter := ideaFrontmatter{
		Frontmatter: markdown.Frontmatter{
			ProjectID:     idea.ProjectID,
			Kind:          ports.RecordIdea,
			UpdatedAt:     updatedAt.UTC(),
			SchemaVersion: SchemaVersion,
		},
		provenanceFrontmatter: provenanceToFrontmatter(idea.Provenance),
		validityFrontmatter:   validityToFrontmatter(idea.Validity, idea.CreatedAt),
		relationsFrontmatter:  relationsToFrontmatter(idea.Relations),
		mergeFrontmatter:      mergeToFrontmatter(idea.MergeInfo),
		reviewFrontmatter:     reviewToFrontmatter(idea.ReviewSchedule),
		taxonomyFrontmatter:   taxonomyToFrontmatter(idea.Taxonomy),
		ID:                    idea.ID,
		Title:                 idea.Title,
		Status:                normalizedIdeaStatus(idea.Status),
		Priority:              normalizedIdeaPriority(idea.Priority),
		DueAt:                 formatIdeaDueAt(idea.DueAt),
		DueDate:               idea.DueDate,
		RemindBeforeMinutes:   idea.RemindBeforeMinutes,
		Tags:                  nonNilStrings(idea.Tags),
		Source:                ideaSourceToFrontmatter(idea.Source),
		CompletedAt:           formatIdeaTime(idea.CompletedAt),
		CompletionNote:        idea.CompletionNote,
		Claim:                 ideaClaimToFrontmatter(idea.Claim),
		Completion:            ideaCompletionToFrontmatter(idea.Completion),
		Deferred:              ideaDeferredToFrontmatter(idea.Deferred),
		CreatedAt:             idea.CreatedAt.UTC(),
	}
	body := strings.TrimRight(idea.Body, "\n")
	if body != "" {
		body += "\n"
	}
	raw, err := markdown.Render(frontmatter, body)
	if err != nil {
		return nil, fmt.Errorf("fsstore: render idea %q: %w", idea.ID, err)
	}
	return raw, nil
}

// ideaProblem builds the typed error for an idea file that cannot be read as a
// valid record. Callers must never rewrite or delete such a file; it stays in
// git for manual resolution.
func ideaProblem(path, reason string) error {
	return recordProblem(ports.RecordIdea, path, reason)
}

// readIdeaFile parses one live idea file. projectID is the directory the file
// was found in; an idea whose frontmatter project differs is a problem, not a
// record that could silently move to another project on the next update.
func readIdeaFile(path, projectID string) (domain.Idea, error) {
	return readIdeaFileAs(path, projectID, false)
}

// readIdeaFileAs parses one live or trashed idea file. A trashed file may
// carry the "<id>-N" suffix of a repeated trash.
func readIdeaFileAs(path, projectID string, trashed bool) (domain.Idea, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return domain.Idea{}, err
	}
	return decodeIdeaFile(raw, path, projectID, trashed, true)
}

// ValidateIdeaFile applies every rule the idea reader applies to the bytes of
// one idea file, so a writer outside the store (the lv24-ideas merge driver)
// can refuse to leave a file the reader would report as a problem. path is
// the repository-relative %P path; when it is empty the file-name check is
// skipped. A path of the form projects/<id>/ideas/<file> also names the
// project the file must belong to.
func ValidateIdeaFile(raw []byte, path string) error {
	check := strings.TrimSpace(path) != ""
	if !check {
		path = "idea.md"
	}
	_, err := decodeIdeaFile(raw, path, ideaPathProject(path), false, check)
	return err
}

// ideaPathProject returns <id> of a projects/<id>/ideas/<file> path, or "".
func ideaPathProject(path string) string {
	parts := strings.Split(filepath.ToSlash(path), "/")
	if len(parts) < 4 {
		return ""
	}
	tail := parts[len(parts)-4:]
	if tail[0] != "projects" || tail[2] != "ideas" || tail[1] == "" {
		return ""
	}
	return tail[1]
}

// decodeIdeaFile is the pure part of the reader: raw bytes to a validated
// idea. checkStem compares the file name with the id.
func decodeIdeaFile(raw []byte, path, projectID string, trashed, checkStem bool) (domain.Idea, error) {
	if reason := conflictMarkerReason(raw); reason != "" {
		return domain.Idea{}, ideaProblem(path, reason)
	}
	var frontmatter ideaFrontmatter
	body, err := markdown.Parse(raw, &frontmatter)
	if err != nil {
		return domain.Idea{}, ideaProblem(path, err.Error())
	}
	if err := validateRecordFrontmatter(path, frontmatter.Frontmatter, ports.RecordIdea); err != nil {
		return domain.Idea{}, ideaProblem(path, err.Error())
	}
	if frontmatter.Kind != ports.RecordIdea {
		return domain.Idea{}, ideaProblem(path,
			fmt.Sprintf("expected kind %q, found %q", ports.RecordIdea, frontmatter.Kind))
	}
	if err := checkProjectMatch(path, frontmatter.ProjectID, projectID); err != nil {
		return domain.Idea{}, ideaProblem(path, err.Error())
	}
	id := strings.TrimSpace(frontmatter.ID)
	if id == "" {
		return domain.Idea{}, ideaProblem(path, "id is required")
	}
	if !domain.IsRecordID(ports.RecordIdea, id) {
		return domain.Idea{}, ideaProblem(path, fmt.Sprintf("%q is not an idea id", id))
	}
	if stem := strings.TrimSuffix(filepath.Base(path), ".md"); checkStem && stem != id && !(trashed && trashStemMatches(stem, id)) {
		return domain.Idea{}, ideaProblem(path,
			fmt.Sprintf("file name %q does not match id %q", stem, id))
	}
	dueAt, err := parseIdeaDueAt(frontmatter.DueAt)
	if err != nil {
		return domain.Idea{}, ideaProblem(path, err.Error())
	}
	completedAt, err := parseIdeaCompletedAt(frontmatter.CompletedAt)
	if err != nil {
		return domain.Idea{}, ideaProblem(path, err.Error())
	}
	validity, err := validityFromFrontmatter(frontmatter.validityFrontmatter, frontmatter.CreatedAt.UTC())
	if err != nil {
		return domain.Idea{}, ideaProblem(path, err.Error())
	}
	relations, err := relationsFromFrontmatter(frontmatter.relationsFrontmatter, "idea.relations", id)
	if err != nil {
		return domain.Idea{}, ideaProblem(path, err.Error())
	}
	merge, err := mergeFromFrontmatter(frontmatter.mergeFrontmatter, "idea.merge", id)
	if err != nil {
		return domain.Idea{}, ideaProblem(path, err.Error())
	}
	review, err := reviewFromFrontmatter(frontmatter.reviewFrontmatter)
	if err != nil {
		return domain.Idea{}, ideaProblem(path, err.Error())
	}
	taxonomy, err := taxonomyFromFrontmatter(frontmatter.taxonomyFrontmatter)
	if err != nil {
		return domain.Idea{}, ideaProblem(path, err.Error())
	}
	claim, completion, deferred, err := ideaBacklogFromFrontmatter(frontmatter)
	if err != nil {
		return domain.Idea{}, ideaProblem(path, err.Error())
	}
	idea := domain.Idea{
		ID:                  id,
		ProjectID:           strings.TrimSpace(frontmatter.ProjectID),
		Title:               frontmatter.Title,
		Body:                strings.TrimRight(body, "\n"),
		Status:              normalizedIdeaStatus(frontmatter.Status),
		Priority:            normalizedIdeaPriority(frontmatter.Priority),
		DueAt:               dueAt,
		DueDate:             strings.TrimSpace(frontmatter.DueDate),
		RemindBeforeMinutes: frontmatter.RemindBeforeMinutes,
		Tags:                nonNilStrings(frontmatter.Tags),
		Source:              ideaSourceFromFrontmatter(frontmatter.Source),
		CompletedAt:         completedAt,
		CompletionNote:      frontmatter.CompletionNote,
		Claim:               claim,
		Completion:          completion,
		Deferred:            deferred,
		Provenance:          provenanceFromFrontmatter(frontmatter.provenanceFrontmatter),
		Validity:            validity,
		MergeInfo:           merge,
		Taxonomy:            taxonomy,
		ReviewSchedule:      review,
		Relations:           relations,
		CreatedAt:           frontmatter.CreatedAt.UTC(),
		// The revision is whole seconds, like the RFC3339 token clients read
		// back: a fraction in an older or hand-written file would make every
		// compare-and-swap fail.
		UpdatedAt: frontmatter.UpdatedAt.UTC().Truncate(time.Second),
	}
	idea.Provenance = idea.Provenance.Normalized()
	if idea.ProjectID == "" {
		return domain.Idea{}, ideaProblem(path, "project_id is required")
	}
	if err := idea.Validate(); err != nil {
		return domain.Idea{}, ideaProblem(path, err.Error())
	}
	return idea, nil
}

// duplicateIdeaIDs maps every idea id whose file exists in more than one
// project directory (registered or orphan) to the sorted project ids holding
// it. An id is globally unique by contract; a second file (a git merge of a
// move on one machine and an edit on another) must surface as a problem, never
// be silently shadowed. It costs one directory read per project.
func (s *Store) duplicateIdeaIDs(ctx context.Context) (map[string][]string, error) {
	return s.duplicateRecordIDs(ctx, ideasDir, ports.RecordIdea)
}

// IdeaProblems reports the idea problem rows of the given projects only:
// unreadable, conflicted or malformed idea files and ids duplicated in another
// project. Unlike Problems it never scans notes, decisions, attempts, handoffs
// or memos, and it computes the duplicate ids once for all projects, so an
// idea listing stays O(ideas). An empty projectIDs means every lookup project,
// orphan idea directories included, matching a global ListIdeas.
func (s *Store) IdeaProblems(ctx context.Context, projectIDs []string) ([]Problem, error) {
	return s.singleFileProblems(ctx, projectIDs, ideasDir, s.duplicateIdeaIDs,
		func(projectID string, duplicates map[string][]string) ([]Problem, error) {
			_, problems, err := s.scanIdeas(ctx, projectID, duplicates)
			return problems, err
		})
}

var _ ports.IdeaProblemReporter = (*Store)(nil)

// scanIdeas reads every idea file of one project. Unparsable files are skipped
// and returned as problems, so one conflicted idea cannot hide the others. The
// project id is a directory name, not a registry lookup: an idea of a removed
// project stays readable. An id listed in duplicates is a problem row in every
// project holding it and is never returned as an idea.
func (s *Store) scanIdeas(ctx context.Context, projectID string, duplicates map[string][]string) ([]domain.Idea, []Problem, error) {
	if err := contextError(ctx); err != nil {
		return nil, nil, err
	}
	projectPath, err := s.projectDir(projectID)
	if err != nil {
		return nil, nil, err
	}
	return scanRecordFiles(ctx, filepath.Join(projectPath, ideasDir), singleFileScan[domain.Idea]{
		kind:     ports.RecordIdea,
		precheck: duplicatePrecheck(duplicates),
		read:     func(path string) (domain.Idea, error) { return readIdeaFile(path, projectID) },
	})
}

var _ ports.TrashedIdeaLister = (*Store)(nil)

// ListTrashedIdeas reads projects/<id>/trash/ideas/: one idea per id (the most
// recent trash copy). Unparsable trash files are skipped. The project id is a
// directory name, so an orphan project's trash stays readable.
func (s *Store) ListTrashedIdeas(ctx context.Context, projectID string) ([]domain.Idea, error) {
	if err := contextError(ctx); err != nil {
		return nil, err
	}
	projectPath, err := s.projectDir(projectID)
	if err != nil {
		return nil, err
	}
	ideas, _, err := scanRecordFiles(ctx, filepath.Join(projectPath, trashDir, ideasDir), singleFileScan[domain.Idea]{
		kind:      ports.RecordIdea,
		read:      func(path string) (domain.Idea, error) { return readIdeaFileAs(path, projectID, true) },
		keepPaths: newestTrashPaths(ports.RecordIdea),
	})
	return ideas, err
}

// ideaLookupProjectIDs is every registered project plus orphan
// projects/*/ideas directories: an idea of a project removed from the registry
// must stay readable and is never deleted because a registry entry changed.
func (s *Store) ideaLookupProjectIDs(ctx context.Context) ([]string, error) {
	return s.lookupProjectIDs(ctx, ideasDir)
}

// AppendIdea writes projects/<project>/ideas/<idea-id>.md create-only.
func (s *Store) AppendIdea(ctx context.Context, idea domain.Idea) (domain.SyncRevision, error) {
	if err := contextError(ctx); err != nil {
		return domain.SyncRevision{}, err
	}
	now := s.nowUTC()
	idea.Status = normalizedIdeaStatus(idea.Status)
	idea.Priority = normalizedIdeaPriority(idea.Priority)
	idea.Provenance = idea.Provenance.Normalized()
	if idea.Status == domain.IdeaDone && idea.CompletedAt == nil {
		// A create with status done is an explicit writer action; no done
		// record is stored without its completion instant.
		completed := now
		idea.CompletedAt = &completed
	}
	// Whole seconds, like every row's RFC3339 revision: a stored fraction (a
	// bundle line) would make every later compare-and-swap fail.
	idea.CreatedAt = utcOrNow(idea.CreatedAt, now)
	idea.UpdatedAt = utcOrNow(idea.UpdatedAt, now)
	if idea.ID == "" {
		id, err := domain.NewIdeaID(idea.CreatedAt, idea.Title)
		if err != nil {
			return domain.SyncRevision{}, err
		}
		idea.ID = id
	}
	if !domain.IsRecordID(ports.RecordIdea, idea.ID) {
		return domain.SyncRevision{}, domain.NewValidationError("idea.id",
			fmt.Sprintf("%q is not an idea id", idea.ID))
	}
	if err := idea.Validate(); err != nil {
		return domain.SyncRevision{}, err
	}
	if err := s.requireProject(idea.ProjectID); err != nil {
		return domain.SyncRevision{}, err
	}
	dir, err := s.projectDir(idea.ProjectID)
	if err != nil {
		return domain.SyncRevision{}, err
	}
	raw, err := renderIdea(idea, idea.UpdatedAt)
	if err != nil {
		return domain.SyncRevision{}, err
	}
	if err := publishRecordBytesExact(filepath.Join(dir, ideasDir), ports.RecordIdea, idea.ID, raw); err != nil {
		return domain.SyncRevision{}, fmt.Errorf("fsstore: write idea %q: %w", idea.ID, err)
	}
	return revisionAfterWrite(s, ctx)
}

// ListIdeas returns the ideas matching filter in the contract order.
func (s *Store) ListIdeas(ctx context.Context, filter ports.IdeaFilter) ([]domain.Idea, error) {
	if err := contextError(ctx); err != nil {
		return nil, err
	}
	projectIDs, err := s.registeredOrAllProjectIDs(ctx, filter.ProjectID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(filter.ProjectID) == "" {
		// A global list keeps orphan ideas visible; an explicit project filter
		// stays registry-validated so a typo never creates a scope.
		projectIDs, err = s.ideaLookupProjectIDs(ctx)
		if err != nil {
			return nil, err
		}
	}
	duplicates, err := s.duplicateIdeaIDs(ctx)
	if err != nil {
		return nil, err
	}
	ideas := make([]domain.Idea, 0)
	for _, projectID := range projectIDs {
		projectIdeas, _, err := s.scanIdeas(ctx, projectID, duplicates)
		if err != nil {
			return nil, err
		}
		for _, idea := range projectIdeas {
			if ideaMatchesFilter(idea, filter) {
				ideas = append(ideas, idea)
			}
		}
	}
	sortIdeas(ideas)
	if filter.Limit > 0 && len(ideas) > filter.Limit {
		ideas = ideas[:filter.Limit]
	}
	return ideas, nil
}

// GetIdea finds an idea by its globally unique id. The id is the file name
// stem, so the lookup is one stat per registered project plus the orphan
// project directories that still hold idea files.
func (s *Store) GetIdea(ctx context.Context, id string) (domain.Idea, error) {
	if err := contextError(ctx); err != nil {
		return domain.Idea{}, err
	}
	id = strings.TrimSpace(id)
	if !domain.IsRecordID(ports.RecordIdea, id) {
		return domain.Idea{}, domain.NewValidationError("idea.id", fmt.Sprintf("%q is not an idea id", id))
	}
	projectID, path, err := s.findIdeaFile(ctx, id)
	if err != nil {
		return domain.Idea{}, err
	}
	info, statErr := os.Stat(path)
	if os.IsNotExist(statErr) {
		return domain.Idea{}, notFound(ports.RecordIdea, id)
	}
	if statErr != nil {
		return domain.Idea{}, fmt.Errorf("fsstore: stat idea %q: %w", id, statErr)
	}
	if info.Size() == 0 {
		return domain.Idea{}, ideaProblem(path, interruptedWriteReason)
	}
	idea, readErr := readIdeaFile(path, projectID)
	if readErr != nil {
		return domain.Idea{}, fmt.Errorf("fsstore: idea %q: %w", id, readErr)
	}
	return idea, nil
}

// Test-only hooks; nil in production. ideaMoveGapHook runs inside a
// cross-project move between publishing the target file and removing the old
// one. ideaDuplicateSettleHook runs when a lookup sees an id in several
// projects, before it waits for in-flight writers.
var (
	ideaMoveGapHook         func()
	ideaDuplicateSettleHook func()
)

// findIdeaFile returns the project and path of a live idea file by id. Every
// lookup project is checked: an id found in two project directories is a
// typed ProblemError (a conflict) naming both projects, never the first hit,
// so get, update and trash cannot silently act on one copy.
//
// A cross-project move publishes the target file before it removes the old
// one, holding the old file's lock, so for a moment the id exists twice.
// Before reporting a duplicate the lookup waits on every hit's lock and
// re-scans: an in-flight move settles to one file, and only files that still
// coexist with no writer holding them are a duplicate. The wait never creates
// a lock file, so a read (GetIdea) stays read-only.
func (s *Store) findIdeaFile(ctx context.Context, id string) (string, string, error) {
	hits, err := s.ideaFileHits(ctx, id)
	if err != nil {
		return "", "", err
	}
	if len(hits) > 1 {
		if ideaDuplicateSettleHook != nil {
			ideaDuplicateSettleHook()
		}
		for _, hit := range hits {
			if err := waitFileUnlocked(ctx, hit.path); err != nil {
				return "", "", err
			}
		}
		if hits, err = s.ideaFileHits(ctx, id); err != nil {
			return "", "", err
		}
	}
	switch len(hits) {
	case 0:
		return "", "", notFound(ports.RecordIdea, id)
	case 1:
		return hits[0].projectID, hits[0].path, nil
	}
	owners := make([]string, 0, len(hits))
	for _, hit := range hits {
		owners = append(owners, hit.projectID)
	}
	sort.Strings(owners)
	return "", "", ideaProblem(hits[0].path, duplicateIDReason(owners))
}

// ideaFileHits stats id.md in every lookup project, in lookup order.
func (s *Store) ideaFileHits(ctx context.Context, id string) ([]recordFileHit, error) {
	return s.recordFileHits(ctx, ideasDir, ports.RecordIdea, id)
}

// ideaMutateAttempts bounds how often MutateIdea re-locates an idea whose file
// moved away (a concurrent project move or trash) between the lookup and the
// lock. A file that keeps vanishing is reported as a conflict, not looped on.
const ideaMutateAttempts = 8

// UpdateIdea rewrites one idea in place, or moves the file when the project
// changes. created_at and the id are preserved; updated_at is the write time.
// It is MutateIdea without a revision check, replacing the whole stored idea.
func (s *Store) UpdateIdea(ctx context.Context, idea domain.Idea) error {
	_, err := s.MutateIdea(ctx, idea.ID, time.Time{}, func(stored *domain.Idea) error {
		*stored = idea
		return nil
	})
	return err
}

// MutateIdea is the atomic read-modify-write of one idea. The interprocess
// lock of the idea's current file is held across the re-read, the revision
// check, the mutation and the write, so concurrent writers (goroutines, the
// CLI, MCP and the desktop app) serialize: one compare-and-swap wins and a
// field-level edit always starts from the latest stored copy.
func (s *Store) MutateIdea(ctx context.Context, id string, expectedUpdatedAt time.Time, mutate func(*domain.Idea) error) (domain.Idea, error) {
	if err := contextError(ctx); err != nil {
		return domain.Idea{}, err
	}
	id = strings.TrimSpace(id)
	if !domain.IsRecordID(ports.RecordIdea, id) {
		return domain.Idea{}, domain.NewValidationError("idea.id", fmt.Sprintf("%q is not an idea id", id))
	}
	if mutate == nil {
		return domain.Idea{}, domain.NewValidationError("idea.mutate", "is required")
	}
	return mutateRecordFile(ctx, ports.RecordIdea, id, ideaMutateAttempts,
		func() (string, string, error) { return s.findIdeaFile(ctx, id) },
		func(currentProject, currentPath string) (domain.Idea, error) {
			// The same checks and errors as GetIdea, so a caller that used to
			// read first sees identical problem-file refusals.
			current, err := readIdeaFile(currentPath, currentProject)
			if err != nil {
				return domain.Idea{}, fmt.Errorf("fsstore: idea %q: %w", id, err)
			}
			return s.mutateLockedIdea(ctx, current, currentProject, currentPath, expectedUpdatedAt, mutate)
		})
}

// mutateLockedIdea applies one mutation to the freshly read current idea and
// writes it. The caller holds the lock of currentPath.
func (s *Store) mutateLockedIdea(ctx context.Context, current domain.Idea, currentProject, currentPath string,
	expectedUpdatedAt time.Time, mutate func(*domain.Idea) error) (domain.Idea, error) {
	if err := checkRecordRevision(ports.RecordIdea, current.ID, current.UpdatedAt, expectedUpdatedAt); err != nil {
		return domain.Idea{}, err
	}
	idea := current
	if err := mutate(&idea); err != nil {
		return domain.Idea{}, err
	}
	if err := contextError(ctx); err != nil {
		return domain.Idea{}, err
	}
	id := current.ID
	idea.ID = id
	idea.Status = normalizedIdeaStatus(idea.Status)
	idea.Priority = normalizedIdeaPriority(idea.Priority)
	idea.Provenance = idea.Provenance.Normalized()
	idea.CreatedAt = current.CreatedAt
	idea.UpdatedAt = nextRecordRevision(s.nowUTC(), current.UpdatedAt)
	if idea.ProjectID == "" {
		return domain.Idea{}, domain.NewValidationError("idea.projectId", "is required")
	}
	if err := idea.Validate(); err != nil {
		return domain.Idea{}, err
	}
	// An in-place edit of an idea whose project was removed from the registry
	// stays possible; only a move to a different project needs a registered id.
	if idea.ProjectID != currentProject {
		if err := s.requireProject(idea.ProjectID); err != nil {
			return domain.Idea{}, err
		}
	}
	raw, err := renderIdea(idea, idea.UpdatedAt)
	if err != nil {
		return domain.Idea{}, err
	}
	finalPath := currentPath
	if currentProject == idea.ProjectID {
		if err := writeFileAtomic(currentPath, raw); err != nil {
			return domain.Idea{}, fmt.Errorf("fsstore: write idea %q: %w", id, err)
		}
	} else {
		targetDir, err := s.projectDir(idea.ProjectID)
		if err != nil {
			return domain.Idea{}, err
		}
		targetDir = filepath.Join(targetDir, ideasDir)
		if err := publishRecordBytesExact(targetDir, ports.RecordIdea, id, raw); err != nil {
			return domain.Idea{}, fmt.Errorf("fsstore: move idea %q to project %s: %w", id, idea.ProjectID, err)
		}
		finalPath = filepath.Join(targetDir, id+".md")
		if ideaMoveGapHook != nil {
			ideaMoveGapHook()
		}
		if err := removeFile(currentPath); err != nil {
			return domain.Idea{}, fmt.Errorf("fsstore: idea %q was written to %s but the old file %s could not be removed: %w",
				id, finalPath, currentPath, err)
		}
	}
	// Return the record as stored so callers and CAS clients see the real
	// revision and the parsed form, exactly what GetIdea would return. A
	// failed read-back returns the written copy with the error: the write is
	// committed and the caller must still refresh its index.
	if recordReadBackHook != nil {
		recordReadBackHook(finalPath)
	}
	written, err := readIdeaFile(finalPath, idea.ProjectID)
	if err != nil {
		return idea, fmt.Errorf("fsstore: idea %q was written but could not be read back: %w", id, err)
	}
	return written, nil
}

// TrashIdea moves one live idea file to projects/<project>/trash/ideas/. The
// file is kept byte for byte; a name already present in the trash gains the
// usual numeric suffix.
func (s *Store) TrashIdea(ctx context.Context, projectID, id string) error {
	if err := contextError(ctx); err != nil {
		return err
	}
	id = strings.TrimSpace(id)
	if !domain.IsRecordID(ports.RecordIdea, id) {
		return domain.NewValidationError("idea.id", fmt.Sprintf("%q is not an idea id", id))
	}
	// The stored project is authoritative for an orphan idea: it stays
	// readable and can be trashed through its directory after the registry
	// forgot it. The app still resolves and validates an explicit project that
	// differs from the stored one.
	projectDir, err := s.projectDir(projectID)
	if err != nil {
		return err
	}
	path := filepath.Join(projectDir, ideasDir, id+".md")
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return notFound(ports.RecordIdea, id)
		}
		return fmt.Errorf("fsstore: stat idea %q: %w", id, err)
	}
	// A problem file is never moved or rewritten: it stays in git for manual
	// resolution and the typed error names its path and reason. An id stored
	// in a second project is such a problem too.
	var problem *domain.ProblemError
	if _, _, err := s.findIdeaFile(ctx, id); errors.As(err, &problem) {
		return err
	}
	if _, err := readIdeaFile(path, projectID); err != nil {
		return err
	}
	return trashRecordFile(ctx, path, filepath.Join(projectDir, trashDir, ideasDir), ports.RecordIdea, id)
}

// RestoreIdea moves a trashed idea back. The live name is claimed with the
// same create-only publish a new record uses, so a live idea written after the
// trash is never overwritten.
func (s *Store) RestoreIdea(ctx context.Context, projectID, id string) error {
	if err := contextError(ctx); err != nil {
		return err
	}
	id = strings.TrimSpace(id)
	if !domain.IsRecordID(ports.RecordIdea, id) {
		return domain.NewValidationError("idea.id", fmt.Sprintf("%q is not an idea id", id))
	}
	if err := s.requireProject(projectID); err != nil {
		return err
	}
	projectDir, err := s.projectDir(projectID)
	if err != nil {
		return err
	}
	guard := s.restoreGuard(ctx, ideasDir, ports.RecordIdea, projectID, id, func(path string) error {
		_, err := readIdeaFileAs(path, projectID, true)
		return err
	})
	return restoreRecordFile(filepath.Join(projectDir, trashDir, ideasDir), filepath.Join(projectDir, ideasDir), ports.RecordIdea, id, guard)
}

// ideaMatchesFilter applies the filter semantics of ports.IdeaFilter.
func ideaMatchesFilter(idea domain.Idea, filter ports.IdeaFilter) bool {
	if len(filter.Statuses) > 0 {
		found := false
		for _, status := range filter.Statuses {
			if normalizedIdeaStatus(idea.Status) == status {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	if !ideaMatchesDueWindow(idea, filter.DueAfter, filter.DueBefore) {
		return false
	}
	if !ideaHasTags(idea, filter.Tags) {
		return false
	}
	if query := strings.ToLower(strings.TrimSpace(filter.Query)); query != "" {
		if !strings.Contains(strings.ToLower(idea.Title), query) &&
			!strings.Contains(strings.ToLower(idea.Body), query) {
			matched := false
			for _, tag := range idea.Tags {
				if strings.Contains(strings.ToLower(tag), query) {
					matched = true
					break
				}
			}
			if !matched {
				return false
			}
		}
	}
	return true
}

// ideaHasTags reports whether an idea carries every wanted tag. Matching is
// case-insensitive and exact (not a substring), and an empty want list keeps
// every idea.
func ideaHasTags(idea domain.Idea, wanted []string) bool {
	if len(wanted) == 0 {
		return true
	}
	for _, want := range wanted {
		want = strings.TrimSpace(want)
		if want == "" {
			continue
		}
		found := false
		for _, tag := range idea.Tags {
			if strings.EqualFold(strings.TrimSpace(tag), want) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// ideaMatchesDueWindow applies the half-open due window of the contract. A
// timed idea compares its instant; an all-day idea compares its local calendar
// date to the bound's local date. An undated idea is excluded when a bound is
// set.
func ideaMatchesDueWindow(idea domain.Idea, after, before time.Time) bool {
	if after.IsZero() && before.IsZero() {
		return true
	}
	if idea.DueAt != nil && !idea.DueAt.IsZero() {
		due := *idea.DueAt
		if !after.IsZero() && due.Before(after) {
			return false
		}
		if !before.IsZero() && !due.Before(before) {
			return false
		}
		return true
	}
	if idea.DueDate == "" {
		return false
	}
	if !after.IsZero() && idea.DueDate < after.In(time.Local).Format(domain.IdeaDateLayout) {
		return false
	}
	if !before.IsZero() && idea.DueDate >= before.In(time.Local).Format(domain.IdeaDateLayout) {
		return false
	}
	return true
}

// sortIdeas applies the deterministic order of the contract: the shared
// status, due and priority order, then updated_at descending, then the id.
func sortIdeas(ideas []domain.Idea) {
	domain.SortIdeas(ideas, time.Local, func(left, right domain.Idea) bool {
		if !left.UpdatedAt.Equal(right.UpdatedAt) {
			return left.UpdatedAt.After(right.UpdatedAt)
		}
		return left.ID < right.ID
	})
}
