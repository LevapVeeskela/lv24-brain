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
	"github.com/levapveeskela/lv24-brain/internal/ports"
	"github.com/levapveeskela/lv24-brain/internal/takeawayfile"
)

const (
	// takeawaysDir holds one file per takeaway:
	// projects/<id>/takeaways/<takeaway-id>.md, or under globalDir for scope
	// global. Unlike a session file, two machines may write the same
	// takeaway; the git merge driver lv24-takeaways merges them.
	takeawaysDir = "takeaways"
	// globalDir is the root directory of records that belong to no project.
	globalDir = "global"
	// takeawayMutateAttempts bounds how often MutateTakeaway re-locates a
	// takeaway whose file vanished between the lookup and the lock. Takeaways
	// never move, so only a manual delete can cause it.
	takeawayMutateAttempts = 2
)

var _ ports.TakeawayStore = (*Store)(nil)

// takeawayPlace is one directory that holds takeaways: a project's, or the
// global one (projectID empty).
type takeawayPlace struct {
	projectID string
	dir       string
}

func (p takeawayPlace) name() string {
	if p.projectID == "" {
		return globalDir
	}
	return "project " + p.projectID
}

func takeawayProblem(path, reason string) error {
	return recordProblem(ports.RecordTakeaway, path, reason)
}

func takeawayIDError(id string) error {
	return &domain.TakeawayError{Code: domain.TakeawayCodeInvalidID, Field: "takeaway.id",
		Message: fmt.Sprintf("%q is not a takeaway id", id)}
}

// takeawayPlaceOf returns the directory of a project's takeaways, or of the
// global ones for an empty project id. The project id is validated, so the
// path never leaves the data directory.
func (s *Store) takeawayPlaceOf(projectID string) (takeawayPlace, error) {
	if projectID == "" {
		dir, err := s.ensureInsideRoot(filepath.Join(s.root, globalDir, takeawaysDir))
		return takeawayPlace{dir: dir}, err
	}
	dir, err := s.projectDir(projectID)
	if err != nil {
		return takeawayPlace{}, err
	}
	return takeawayPlace{projectID: projectID, dir: filepath.Join(dir, takeawaysDir)}, nil
}

// readTakeawayFile reads one takeaway file of place. A file that is not a
// valid takeaway of that place is a ProblemError naming its path; it is never
// rewritten or deleted.
func readTakeawayFile(path string, place takeawayPlace) (domain.Takeaway, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return domain.Takeaway{}, err
	}
	takeaway, err := takeawayfile.Decode(raw)
	if err != nil {
		return domain.Takeaway{}, takeawayProblem(path, problemReasonOf(err))
	}
	if takeaway.ProjectID != place.projectID {
		return domain.Takeaway{}, takeawayProblem(path, fmt.Sprintf(
			"project_id %q does not belong in %s", takeaway.ProjectID, place.name()))
	}
	if stem := strings.TrimSuffix(filepath.Base(path), ".md"); stem != takeaway.ID {
		return domain.Takeaway{}, takeawayProblem(path, fmt.Sprintf("file name %q does not match id %q", stem, takeaway.ID))
	}
	return takeaway, nil
}

// problemReasonOf is the reason of a codec format error, or the error text.
func problemReasonOf(err error) string {
	var formatErr *takeawayfile.FormatError
	if errors.As(err, &formatErr) {
		return formatErr.Reason
	}
	return err.Error()
}

// readWrittenTakeaway returns a takeaway as stored. A failed read-back
// returns the written copy with the error: the write is committed.
func readWrittenTakeaway(path string, place takeawayPlace, takeaway domain.Takeaway) (domain.Takeaway, error) {
	if recordReadBackHook != nil {
		recordReadBackHook(path)
	}
	written, err := readTakeawayFile(path, place)
	if err != nil {
		return takeaway, fmt.Errorf("fsstore: takeaway %q was written but could not be read back: %w", takeaway.ID, err)
	}
	return written, nil
}

// CreateTakeaway writes a new takeaway create-only.
func (s *Store) CreateTakeaway(ctx context.Context, takeaway domain.Takeaway) (domain.Takeaway, error) {
	if err := contextError(ctx); err != nil {
		return domain.Takeaway{}, err
	}
	takeaway = s.prepareNewTakeaway(takeaway)
	raw, err := takeawayfile.Encode(takeaway)
	if err != nil {
		return domain.Takeaway{}, err
	}
	if takeaway.ProjectID != "" {
		if err := s.requireProject(takeaway.ProjectID); err != nil {
			return domain.Takeaway{}, err
		}
	}
	place, err := s.takeawayPlaceOf(takeaway.ProjectID)
	if err != nil {
		return domain.Takeaway{}, err
	}
	// An existing file is a *domain.TargetExistsError, which is also a
	// domain.ErrConflict; wrapping keeps both.
	if err := publishRecordBytesExact(place.dir, ports.RecordTakeaway, takeaway.ID, raw); err != nil {
		return domain.Takeaway{}, fmt.Errorf("fsstore: write takeaway %q: %w", takeaway.ID, err)
	}
	return readWrittenTakeaway(filepath.Join(place.dir, domain.TakeawayFileName(takeaway.ID)), place, takeaway)
}

// prepareNewTakeaway fills a zero created_at or updated_at with the store
// clock. A revision is never before the creation instant, so a created_at
// ahead of the store clock (another clock) does not make the record invalid.
func (s *Store) prepareNewTakeaway(takeaway domain.Takeaway) domain.Takeaway {
	takeaway = takeawayfile.Canonical(takeaway)
	now := s.nowUTC()
	if takeaway.CreatedAt.IsZero() {
		takeaway.CreatedAt = now
	}
	if takeaway.UpdatedAt.IsZero() {
		takeaway.UpdatedAt = now
		if takeaway.UpdatedAt.Before(takeaway.CreatedAt) {
			takeaway.UpdatedAt = takeaway.CreatedAt
		}
	}
	return takeaway
}

// GetTakeaway reads one takeaway by id, in projectID or, when it is empty,
// in whichever project or the global directory holds it.
func (s *Store) GetTakeaway(ctx context.Context, projectID, id string) (domain.Takeaway, error) {
	if err := contextError(ctx); err != nil {
		return domain.Takeaway{}, err
	}
	place, path, err := s.locateTakeaway(ctx, projectID, id)
	if err != nil {
		return domain.Takeaway{}, err
	}
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return domain.Takeaway{}, notFound(ports.RecordTakeaway, id)
	}
	if err != nil {
		return domain.Takeaway{}, fmt.Errorf("fsstore: stat takeaway %q: %w", id, err)
	}
	if info.Size() == 0 {
		return domain.Takeaway{}, takeawayProblem(path, interruptedWriteReason)
	}
	return readTakeawayFile(path, place)
}

// locateTakeaway resolves the place and path of a takeaway id. An explicit
// project must be registered and is the only place looked at; an empty one
// searches every lookup project and the global directory and refuses an id
// found in more than one place.
func (s *Store) locateTakeaway(ctx context.Context, projectID, id string) (takeawayPlace, string, error) {
	id = strings.TrimSpace(id)
	if !domain.IsTakeawayID(id) {
		return takeawayPlace{}, "", takeawayIDError(id)
	}
	if projectID = strings.TrimSpace(projectID); projectID != "" {
		if err := s.requireProject(projectID); err != nil {
			return takeawayPlace{}, "", err
		}
		place, err := s.takeawayPlaceOf(projectID)
		if err != nil {
			return takeawayPlace{}, "", err
		}
		return place, filepath.Join(place.dir, domain.TakeawayFileName(id)), nil
	}
	places, err := s.allTakeawayPlaces(ctx)
	if err != nil {
		return takeawayPlace{}, "", err
	}
	var found []takeawayPlace
	for _, place := range places {
		path := filepath.Join(place.dir, domain.TakeawayFileName(id))
		if _, err := os.Stat(path); err == nil {
			found = append(found, place)
		} else if !os.IsNotExist(err) {
			return takeawayPlace{}, "", fmt.Errorf("fsstore: stat takeaway %q: %w", id, err)
		}
	}
	switch len(found) {
	case 0:
		return takeawayPlace{}, "", notFound(ports.RecordTakeaway, id)
	case 1:
		return found[0], filepath.Join(found[0].dir, domain.TakeawayFileName(id)), nil
	}
	names := make([]string, 0, len(found))
	for _, place := range found {
		names = append(names, place.name())
	}
	sort.Strings(names)
	return takeawayPlace{}, "", fmt.Errorf("fsstore: takeaway %q is stored in %s; name the project: %w",
		id, strings.Join(names, ", "), domain.ErrConflict)
}

// allTakeawayPlaces is every registered project, every orphan
// projects/*/takeaways directory and the global directory, in that order.
func (s *Store) allTakeawayPlaces(ctx context.Context) ([]takeawayPlace, error) {
	projectIDs, err := s.lookupProjectIDs(ctx, takeawaysDir)
	if err != nil {
		return nil, err
	}
	return s.takeawayPlaces(projectIDs, true)
}

func (s *Store) takeawayPlaces(projectIDs []string, includeGlobal bool) ([]takeawayPlace, error) {
	places := make([]takeawayPlace, 0, len(projectIDs)+1)
	for _, projectID := range projectIDs {
		place, err := s.takeawayPlaceOf(projectID)
		if err != nil {
			return nil, err
		}
		places = append(places, place)
	}
	if includeGlobal {
		global, err := s.takeawayPlaceOf("")
		if err != nil {
			return nil, err
		}
		places = append(places, global)
	}
	return places, nil
}

// MutateTakeaway is the atomic read-modify-write of one takeaway.
func (s *Store) MutateTakeaway(ctx context.Context, projectID, id string, expectedUpdatedAt time.Time,
	mutate func(*domain.Takeaway) error) (domain.Takeaway, error) {
	if err := contextError(ctx); err != nil {
		return domain.Takeaway{}, err
	}
	if mutate == nil {
		return domain.Takeaway{}, domain.NewValidationError("takeaway.mutate", "is required")
	}
	id = strings.TrimSpace(id)
	var place takeawayPlace
	return mutateRecordFile(ctx, ports.RecordTakeaway, id, takeawayMutateAttempts,
		func() (string, string, error) {
			found, path, err := s.locateTakeaway(ctx, projectID, id)
			if err != nil {
				return "", "", err
			}
			if _, statErr := os.Stat(path); os.IsNotExist(statErr) {
				return "", "", notFound(ports.RecordTakeaway, id)
			}
			place = found
			return found.projectID, path, nil
		},
		func(_, path string) (domain.Takeaway, error) {
			current, err := readTakeawayFile(path, place)
			if err != nil {
				return domain.Takeaway{}, err
			}
			return s.mutateLockedTakeaway(ctx, current, place, path, expectedUpdatedAt, mutate)
		})
}

// mutateLockedTakeaway applies one mutation to the freshly read current
// takeaway and writes it in place. The caller holds the lock of path.
func (s *Store) mutateLockedTakeaway(ctx context.Context, current domain.Takeaway, place takeawayPlace, path string,
	expectedUpdatedAt time.Time, mutate func(*domain.Takeaway) error) (domain.Takeaway, error) {
	if err := checkRecordRevision(ports.RecordTakeaway, current.ID, current.UpdatedAt, expectedUpdatedAt); err != nil {
		return domain.Takeaway{}, err
	}
	next := cloneTakeaway(current)
	if err := mutate(&next); err != nil {
		return domain.Takeaway{}, err
	}
	if err := contextError(ctx); err != nil {
		return domain.Takeaway{}, err
	}
	next = takeawayfile.Canonical(next)
	if err := checkTakeawayIdentity(current, next); err != nil {
		return domain.Takeaway{}, err
	}
	if next.Status != current.Status && !current.Status.CanTransitionTo(next.Status) {
		return domain.Takeaway{}, &domain.TakeawayError{Code: domain.TakeawayCodeInvalidTransition, Field: "takeaway.status",
			Message: fmt.Sprintf("cannot move from %q to %q", current.Status, next.Status)}
	}
	if !next.UpdatedAt.After(current.UpdatedAt) {
		next.UpdatedAt = nextRecordRevision(s.nowUTC(), current.UpdatedAt)
	}
	raw, err := takeawayfile.Encode(next)
	if err != nil {
		return domain.Takeaway{}, err
	}
	if err := writeFileAtomic(path, raw); err != nil {
		return domain.Takeaway{}, fmt.Errorf("fsstore: write takeaway %q: %w", next.ID, err)
	}
	return readWrittenTakeaway(path, place, next)
}

// cloneTakeaway copies the lists, so a mutation that edits them in place
// cannot change the stored value it is compared with.
func cloneTakeaway(takeaway domain.Takeaway) domain.Takeaway {
	takeaway.Evidence = append([]domain.TakeawayEvidence(nil), takeaway.Evidence...)
	takeaway.ReinforcedBy = append([]string(nil), takeaway.ReinforcedBy...)
	return takeaway
}

// checkTakeawayIdentity refuses a change of the fields the id, the file
// location and the attribution derive from. They are fixed at creation.
func checkTakeawayIdentity(current, next domain.Takeaway) error {
	fields := []struct {
		name          string
		before, after string
	}{
		{"takeaway.id", current.ID, next.ID},
		{"takeaway.projectId", current.ProjectID, next.ProjectID},
		{"takeaway.scope", string(current.Scope), string(next.Scope)},
		{"takeaway.origin", string(current.Origin), string(next.Origin)},
		{"takeaway.session", current.Session, next.Session},
		{"takeaway.harness", current.Harness, next.Harness},
	}
	for _, field := range fields {
		if field.before != field.after {
			return domain.NewValidationError(field.name, "cannot change after the takeaway was created")
		}
	}
	if !current.CreatedAt.Equal(next.CreatedAt) {
		return domain.NewValidationError("takeaway.createdAt", "cannot change after the takeaway was created")
	}
	return nil
}

// ListTakeaways returns the takeaways matching filter, latest revision
// first, and the problem files it skipped.
func (s *Store) ListTakeaways(ctx context.Context, filter ports.TakeawayFilter) ([]domain.Takeaway, []ports.RecordProblem, error) {
	if err := contextError(ctx); err != nil {
		return nil, nil, err
	}
	places, err := s.listTakeawayPlaces(ctx, filter)
	if err != nil {
		return nil, nil, err
	}
	matched := make([]domain.Takeaway, 0)
	problems := make([]ports.RecordProblem, 0)
	for _, place := range places {
		owner := place
		takeaways, found, err := scanRecordFiles(ctx, place.dir, singleFileScan[domain.Takeaway]{
			kind: ports.RecordTakeaway,
			read: func(path string) (domain.Takeaway, error) { return readTakeawayFile(path, owner) },
		})
		if err != nil {
			return nil, nil, fmt.Errorf("fsstore: read takeaways of %s: %w", place.name(), err)
		}
		problems = append(problems, found...)
		for _, takeaway := range takeaways {
			if takeawayMatchesFilter(takeaway, filter) {
				matched = append(matched, takeaway)
			}
		}
	}
	sort.SliceStable(matched, func(i, j int) bool {
		if !matched[i].UpdatedAt.Equal(matched[j].UpdatedAt) {
			return matched[i].UpdatedAt.After(matched[j].UpdatedAt)
		}
		return matched[i].ID < matched[j].ID
	})
	if filter.Limit > 0 && len(matched) > filter.Limit {
		matched = matched[:filter.Limit]
	}
	return matched, problems, nil
}

// listTakeawayPlaces resolves the directories of a filter; see
// ports.TakeawayFilter.
func (s *Store) listTakeawayPlaces(ctx context.Context, filter ports.TakeawayFilter) ([]takeawayPlace, error) {
	projectID := strings.TrimSpace(filter.ProjectID)
	switch {
	case projectID != "":
		if err := s.requireProject(projectID); err != nil {
			return nil, err
		}
		return s.takeawayPlaces([]string{projectID}, filter.IncludeGlobal)
	case filter.Scope == domain.TakeawayScopeGlobal:
		return s.takeawayPlaces(nil, true)
	default:
		return s.allTakeawayPlaces(ctx)
	}
}

// takeawayMatchesFilter applies the exact-match predicates of
// ports.TakeawayFilter.
func takeawayMatchesFilter(takeaway domain.Takeaway, filter ports.TakeawayFilter) bool {
	if filter.Scope != "" && takeaway.Scope != filter.Scope {
		return false
	}
	if filter.Polarity != "" && takeaway.Polarity != filter.Polarity {
		return false
	}
	return filter.Status == "" || takeaway.Status == filter.Status
}
