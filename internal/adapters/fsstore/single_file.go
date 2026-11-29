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
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Shared primitives of the one-file-per-record kinds (ideas and memos): each
// record is projects/<id>/<kindDir>/<record-id>.md with a globally unique
// ULID id, edited under the interprocess lock of its file and trashed to
// projects/<id>/trash/<kindDir>/.

// recordProblem builds the typed error for a record file that cannot be read
// as a valid record. Callers must never rewrite or delete such a file; it
// stays in git for manual resolution.
func recordProblem(kind, path, reason string) error {
	return &domain.ProblemError{Path: path, Kind: kind, Reason: reason}
}

// conflictMarkerReason reports git conflict markers. A conflicted file must
// never be parsed into a half-merged record; it stays in git for manual
// resolution.
func conflictMarkerReason(raw []byte) string {
	text := strings.TrimPrefix(string(raw), "\ufeff")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	for _, line := range strings.Split(text, "\n") {
		for _, marker := range []string{"<<<<<<<", "=======", ">>>>>>>"} {
			if strings.HasPrefix(line, marker) {
				return "git conflict markers"
			}
		}
	}
	return ""
}

// problemReason is the reason of a problem error, or the error text.
func problemReason(err error) string {
	var problem *domain.ProblemError
	if errors.As(err, &problem) {
		return problem.Reason
	}
	return err.Error()
}

// registeredOrAllProjectIDs resolves the project scope of a filter. An
// explicit id must be registered; an empty one means every registered project.
func (s *Store) registeredOrAllProjectIDs(ctx context.Context, projectID string) ([]string, error) {
	projectID = strings.TrimSpace(projectID)
	if projectID != "" {
		if err := s.requireProject(projectID); err != nil {
			return nil, err
		}
		return []string{projectID}, nil
	}
	projects, err := s.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(projects))
	for _, project := range projects {
		ids = append(ids, project.ID)
	}
	return ids, nil
}

// lookupProjectIDs is every registered project plus orphan
// projects/*/<kindDir> directories: a record of a project removed from the
// registry must stay readable and is never deleted because a registry entry
// changed. Orphan ids are returned as stored directory names; no project is
// registered or invented.
func (s *Store) lookupProjectIDs(ctx context.Context, kindDir string) ([]string, error) {
	ids, err := s.registeredOrAllProjectIDs(ctx, "")
	if err != nil {
		return nil, err
	}
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		seen[id] = struct{}{}
	}
	entries, err := os.ReadDir(filepath.Join(s.root, projectsDir))
	if err != nil {
		if os.IsNotExist(err) {
			return ids, nil
		}
		return nil, fmt.Errorf("fsstore: read projects dir: %w", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() {
			continue
		}
		if err := validateProjectID(name); err != nil {
			// A stray directory is not a project; it must not break lookups
			// of every other record.
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		if _, err := os.Stat(filepath.Join(s.root, projectsDir, name, kindDir)); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("fsstore: stat %s dir of %s: %w", kindDir, name, err)
		}
		ids = append(ids, name)
		seen[name] = struct{}{}
	}
	return ids, nil
}

// duplicateRecordIDs maps every id of kind whose file exists under kindDir in
// more than one project directory (registered or orphan) to the sorted
// project ids holding it. An id is globally unique by contract; a second file
// (a git merge of two machines) must surface as a problem in every project
// holding it, never be silently shadowed. It costs one directory read per
// project.
func (s *Store) duplicateRecordIDs(ctx context.Context, kindDir, kind string) (map[string][]string, error) {
	projectIDs, err := s.lookupProjectIDs(ctx, kindDir)
	if err != nil {
		return nil, err
	}
	owners := make(map[string][]string)
	for _, projectID := range projectIDs {
		if err := contextError(ctx); err != nil {
			return nil, err
		}
		dir, err := s.projectDir(projectID)
		if err != nil {
			return nil, err
		}
		paths, err := recordPaths(filepath.Join(dir, kindDir))
		if err != nil {
			return nil, fmt.Errorf("fsstore: read %s of %s: %w", kindDir, projectID, err)
		}
		for _, path := range paths {
			id := strings.TrimSuffix(filepath.Base(path), ".md")
			if domain.IsRecordID(kind, id) {
				owners[id] = append(owners[id], projectID)
			}
		}
	}
	duplicates := make(map[string][]string)
	for id, projects := range owners {
		if len(projects) > 1 {
			sort.Strings(projects)
			duplicates[id] = projects
		}
	}
	return duplicates, nil
}

// singleFileProblems is the kind-only problem report of ideas and memos. An
// explicit project id must be registered; an empty list scans every lookup
// project of kindDir, orphan directories included. The duplicate ids are
// computed once for the whole call, not once per project.
func (s *Store) singleFileProblems(ctx context.Context, projectIDs []string, kindDir string,
	duplicateIDs func(context.Context) (map[string][]string, error),
	scan func(projectID string, duplicates map[string][]string) ([]Problem, error)) ([]Problem, error) {
	if err := contextError(ctx); err != nil {
		return nil, err
	}
	if len(projectIDs) == 0 {
		lookup, err := s.lookupProjectIDs(ctx, kindDir)
		if err != nil {
			return nil, err
		}
		projectIDs = lookup
	} else {
		for _, projectID := range projectIDs {
			if err := s.requireProject(projectID); err != nil {
				return nil, err
			}
		}
	}
	duplicates, err := duplicateIDs(ctx)
	if err != nil {
		return nil, err
	}
	problems := make([]Problem, 0)
	for _, projectID := range projectIDs {
		found, err := scan(projectID, duplicates)
		if err != nil {
			return nil, err
		}
		problems = append(problems, found...)
	}
	return problems, nil
}

// duplicateIDReason is the problem reason of a record id (idea or memo) stored
// in more than one project directory. projects is sorted.
func duplicateIDReason(projects []string) string {
	return "duplicate id in projects " + strings.Join(projects, ", ")
}

// duplicatePrecheck is the scanRecordFiles precheck that turns a file whose id
// is listed in duplicates into a problem row instead of a record.
func duplicatePrecheck(duplicates map[string][]string) func(path string) string {
	return func(path string) string {
		if projects, ok := duplicates[strings.TrimSuffix(filepath.Base(path), ".md")]; ok {
			return duplicateIDReason(projects)
		}
		return ""
	}
}

// recordFileHit is one live file of a record id: the project directory it was
// found in and its path.
type recordFileHit struct {
	projectID string
	path      string
}

// recordFileHits stats <id>.md under kindDir in every lookup project, in
// lookup order.
func (s *Store) recordFileHits(ctx context.Context, kindDir, kind, id string) ([]recordFileHit, error) {
	projectIDs, err := s.lookupProjectIDs(ctx, kindDir)
	if err != nil {
		return nil, err
	}
	var hits []recordFileHit
	for _, projectID := range projectIDs {
		dir, err := s.projectDir(projectID)
		if err != nil {
			return nil, err
		}
		path := filepath.Join(dir, kindDir, id+".md")
		if _, err := os.Stat(path); err == nil {
			hits = append(hits, recordFileHit{projectID: projectID, path: path})
		} else if !os.IsNotExist(err) {
			return nil, fmt.Errorf("fsstore: stat %s %q: %w", kind, id, err)
		}
	}
	return hits, nil
}

var _ ports.TrashLocator = (*Store)(nil)

// TrashedRecordProject reports the project whose trash holds the idea or memo
// id: projects/<id>/trash/<kindDir>/<id>.md or <id>-N.md, registered or orphan
// projects alike. It only reads directory listings.
func (s *Store) TrashedRecordProject(ctx context.Context, kind, id string) (string, bool, error) {
	var kindDir string
	switch kind {
	case ports.RecordIdea:
		kindDir = ideasDir
	case ports.RecordMemo:
		kindDir = memosDir
	default:
		return "", false, nil
	}
	if !domain.IsRecordID(kind, id) {
		return "", false, nil
	}
	trashKindDir := filepath.Join(trashDir, kindDir)
	projectIDs, err := s.lookupProjectIDs(ctx, trashKindDir)
	if err != nil {
		return "", false, err
	}
	for _, projectID := range projectIDs {
		dir, err := s.projectDir(projectID)
		if err != nil {
			return "", false, err
		}
		if _, err := findTrashedRecord(filepath.Join(dir, trashKindDir), kind, id); err == nil {
			return projectID, true, nil
		} else if !errors.Is(err, domain.ErrNotFound) {
			return "", false, err
		}
	}
	return "", false, nil
}

// singleFileScan configures scanRecordFiles for one kind.
type singleFileScan[T any] struct {
	kind string
	// precheck returns a problem reason for a path that must not be parsed
	// (for example a duplicated id); "" parses it.
	precheck func(path string) string
	read     func(path string) (T, error)
	// keepPaths, when set, narrows the directory listing before any file is
	// read (the trash keeps one copy per id).
	keepPaths func(paths []string) []string
}

// scanRecordFiles reads every record file of dir. Unparsable files are skipped
// and returned as problems, so one conflicted record cannot hide the others.
// A zero-byte file is an interrupted write: reported, never parsed or deleted.
func scanRecordFiles[T any](ctx context.Context, dir string, scan singleFileScan[T]) ([]T, []Problem, error) {
	paths, err := recordPaths(dir)
	if err != nil {
		return nil, nil, err
	}
	if scan.keepPaths != nil {
		paths = scan.keepPaths(paths)
	}
	items := make([]T, 0, len(paths))
	problems := make([]Problem, 0)
	for _, path := range paths {
		if err := contextError(ctx); err != nil {
			return nil, nil, err
		}
		info, statErr := os.Stat(path)
		if statErr != nil {
			if os.IsNotExist(statErr) {
				continue
			}
			problems = append(problems, Problem{Path: path, Kind: scan.kind, Reason: statErr.Error()})
			continue
		}
		if info.Size() == 0 {
			problems = append(problems, Problem{Path: path, Kind: scan.kind, Reason: emptyRecordReason(info.ModTime())})
			continue
		}
		if scan.precheck != nil {
			if reason := scan.precheck(path); reason != "" {
				problems = append(problems, Problem{Path: path, Kind: scan.kind, Reason: reason})
				continue
			}
		}
		item, readErr := scan.read(path)
		if readErr != nil {
			problems = append(problems, Problem{Path: path, Kind: scan.kind, Reason: problemReason(readErr)})
			continue
		}
		items = append(items, item)
	}
	return items, problems, nil
}

// recordReadBackHook is a test-only hook, nil in production. It runs after a
// committed write of an idea or memo, before the file is read back.
var recordReadBackHook func(path string)

// interruptedWriteReason is the problem reason of a zero-byte record file
// found by a direct lookup.
const interruptedWriteReason = "empty file (interrupted write); not deleted automatically"

// mutateRecordFile is the lock loop of an atomic read-modify-write of one
// record file. locate returns the record's current project and path; apply
// runs under the interprocess lock of that path once the file is confirmed
// present and non-empty, and reads, checks, mutates and writes it. A file
// that vanished between the lookup and the lock (a concurrent move or trash)
// is located again, at most attempts times, and then reported as a conflict.
func mutateRecordFile[T any](ctx context.Context, kind, id string, attempts int,
	locate func() (string, string, error), apply func(projectID, path string) (T, error)) (T, error) {
	var zero T
	for attempt := 0; attempt < attempts; attempt++ {
		projectID, path, err := locate()
		if err != nil {
			return zero, err
		}
		var stored T
		vanished := false
		err = withFileLock(ctx, path, func() error {
			info, statErr := os.Stat(path)
			if errors.Is(statErr, os.ErrNotExist) {
				vanished = true
				return nil
			}
			if statErr != nil {
				return fmt.Errorf("fsstore: stat %s %q: %w", kind, id, statErr)
			}
			if info.Size() == 0 {
				return recordProblem(kind, path, interruptedWriteReason)
			}
			var applyErr error
			stored, applyErr = apply(projectID, path)
			return applyErr
		})
		if err != nil {
			// stored is non-zero only when apply committed the write and then
			// failed to read it back; the caller still sees the written copy.
			return stored, err
		}
		if !vanished {
			return stored, nil
		}
	}
	return zero, fmt.Errorf("fsstore: %s %q kept moving while it was being updated: %w", kind, id, domain.ErrConflict)
}

// nextRecordRevision is the updated_at of a write over a record stored at
// revision stored. updated_at is the record revision: every write must move
// it. The store clock has second precision, so two writes in one second (or a
// stored revision ahead of the wall clock) would otherwise keep the same value
// and a compare-and-swap could not detect the stale reader. It advances at
// least one second past the stored revision (unlike nextRecordUpdatedAt of the
// note/decision edits, which advances one nanosecond), so the revision stays
// a whole-second value.
func nextRecordRevision(now, stored time.Time) time.Time {
	if !now.After(stored) {
		return stored.Add(time.Second)
	}
	return now
}

// trashRecordFile moves path to trashKindDir under the lock of path. The file
// is kept byte for byte; a name already present in the trash gains the usual
// numeric suffix.
func trashRecordFile(ctx context.Context, path, trashKindDir, kind, id string) error {
	return withFileLock(ctx, path, func() error {
		if err := os.MkdirAll(trashKindDir, 0o755); err != nil {
			return fmt.Errorf("fsstore: create trash %s: %w", trashKindDir, err)
		}
		target, err := freeTrashPath(trashKindDir, id+".md")
		if err != nil {
			return err
		}
		if err := renameFile(path, target); err != nil {
			return fmt.Errorf("fsstore: trash %s %q: %w", kind, id, err)
		}
		return nil
	})
}

// restoreRecordFile moves a trashed record of trashKindDir back to liveDir.
// The live name is claimed with the same create-only publish a new record
// uses, so a live record written after the trash is never overwritten and a
// collision leaves both files untouched. guard runs on the found trash file
// before anything is published; an error from it (a problem file, an id live
// in another project) leaves the trash copy untouched.
func restoreRecordFile(trashKindDir, liveDir, kind, id string, guard func(trashedPath string) error) error {
	trashed, err := findTrashedRecord(trashKindDir, kind, id)
	if err != nil {
		return err
	}
	if err := guard(trashed); err != nil {
		return err
	}
	livePath := filepath.Join(liveDir, id+".md")
	if _, err := os.Stat(livePath); err == nil {
		return domain.NewTargetExistsError(kind, id, livePath)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("fsstore: stat %s %q: %w", kind, id, err)
	}
	raw, err := os.ReadFile(trashed)
	if err != nil {
		if os.IsNotExist(err) {
			return notFound(kind, id)
		}
		return fmt.Errorf("fsstore: read trashed %s %q: %w", kind, id, err)
	}
	if err := os.MkdirAll(liveDir, 0o755); err != nil {
		return fmt.Errorf("fsstore: create %s: %w", liveDir, err)
	}
	if err := publishRecordBytesExact(liveDir, kind, id, raw); err != nil {
		return err
	}
	if err := removeFile(trashed); err != nil {
		return fmt.Errorf("fsstore: restored %s %q but the trash copy could not be removed: %w", kind, id, err)
	}
	return nil
}

// restoreGuard is the guard of restoreRecordFile for ideas and memos. It
// refuses an id that is live in another project (restoring would make it a
// cross-project duplicate) and a trash file that does not parse as a valid
// record of projectID; both are ProblemErrors on the trash file.
func (s *Store) restoreGuard(ctx context.Context, kindDir, kind, projectID, id string, read func(path string) error) func(string) error {
	return func(trashedPath string) error {
		hits, err := s.recordFileHits(ctx, kindDir, kind, id)
		if err != nil {
			return err
		}
		for _, hit := range hits {
			if hit.projectID != projectID {
				return recordProblem(kind, trashedPath, fmt.Sprintf(
					"id is live in project %s; restoring it into %s would duplicate it", hit.projectID, projectID))
			}
		}
		return read(trashedPath)
	}
}

// findTrashedRecord returns the trashed file of id. A repeated trash of the
// same record gains a numeric suffix, so the plain name and "<id>-N" are both
// valid; the most recent copy (the highest suffix) wins, the same copy the
// trash listing shows.
func findTrashedRecord(dir, kind, id string) (string, error) {
	paths, err := recordPaths(dir)
	if err != nil {
		return "", err
	}
	found, best := "", 0
	for _, path := range paths {
		stem := strings.TrimSuffix(filepath.Base(path), ".md")
		if n := trashStemSuffix(stem, id); n > best {
			found, best = path, n
		}
	}
	if found == "" {
		return "", notFound(kind, id)
	}
	return found, nil
}

// trashStemMatches reports whether a trash file stem is id or "<id>-N".
func trashStemMatches(stem, id string) bool {
	return trashStemSuffix(stem, id) > 0
}

// trashStemSuffix is the trash generation of a stem: 1 for id itself, N for
// "<id>-N", and 0 when the stem is not a trash name of id.
func trashStemSuffix(stem, id string) int {
	if stem == id {
		return 1
	}
	rest, ok := strings.CutPrefix(stem, id+"-")
	if !ok || rest == "" {
		return 0
	}
	n, err := strconv.Atoi(rest)
	if err != nil || n < 1 {
		return 0
	}
	return n
}

// newestTrashPaths keeps one trash file per record id of kind: the most
// recent copy, the highest "-N" suffix. A name that is not a trash name of a
// record id is kept, so it is still read and reported as a problem.
func newestTrashPaths(kind string) func(paths []string) []string {
	return func(paths []string) []string {
		type copyRef struct {
			index int
			n     int
		}
		newest := make(map[string]copyRef)
		for index, path := range paths {
			id, n := trashRecordID(kind, strings.TrimSuffix(filepath.Base(path), ".md"))
			if n == 0 {
				continue
			}
			if current, ok := newest[id]; !ok || n > current.n {
				newest[id] = copyRef{index: index, n: n}
			}
		}
		kept := make([]string, 0, len(paths))
		for index, path := range paths {
			id, n := trashRecordID(kind, strings.TrimSuffix(filepath.Base(path), ".md"))
			if n == 0 || newest[id].index == index {
				kept = append(kept, path)
			}
		}
		return kept
	}
}

// trashRecordID splits a trash stem into the record id of kind and its trash
// generation; n is 0 when the stem is not a trash name of a record id.
func trashRecordID(kind, stem string) (string, int) {
	if domain.IsRecordID(kind, stem) {
		return stem, 1
	}
	cut := strings.LastIndex(stem, "-")
	if cut <= 0 {
		return "", 0
	}
	id := stem[:cut]
	if !domain.IsRecordID(kind, id) {
		return "", 0
	}
	return id, trashStemSuffix(stem, id)
}
