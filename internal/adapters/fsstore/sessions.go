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

// sessionsDir is the per-project directory of session records
// (projects/<id>/sessions/<session-id>.md). Each file is written only by the
// machine that hosts the session, so two machines never write one file and a
// git sync of two machines adds files instead of merging them.
const sessionsDir = "sessions"

// sessionMutateAttempts bounds how often MutateSession re-locates a session
// whose file vanished between the lookup and the lock. Sessions never move,
// so only a manual delete can cause it.
const sessionMutateAttempts = 2

var _ ports.SessionStore = (*Store)(nil)

// sessionGitFrontmatter is the on-disk form of domain.SessionGit.
type sessionGitFrontmatter struct {
	Branch    string `yaml:"branch,omitempty"`
	HeadStart string `yaml:"head_start,omitempty"`
	HeadEnd   string `yaml:"head_end,omitempty"`
	Commits   int    `yaml:"commits"`
}

// sessionCountersFrontmatter is the on-disk form of domain.SessionCounters.
type sessionCountersFrontmatter struct {
	Prompts        int `yaml:"prompts"`
	ToolCalls      int `yaml:"tool_calls"`
	ToolErrors     int `yaml:"tool_errors"`
	FilesTouched   int `yaml:"files_touched"`
	Compactions    int `yaml:"compactions"`
	Subagents      int `yaml:"subagents"`
	RecordsWritten int `yaml:"records_written"`
}

// sessionFrontmatter is the on-disk form of one session (spec S1 §4.2), in
// the documented key order. The body is the session summary. Unknown keys are
// ignored on read, so a newer engine may add fields without breaking this one.
type sessionFrontmatter struct {
	ProjectID     string                     `yaml:"project_id"`
	Kind          string                     `yaml:"kind"`
	SchemaVersion int                        `yaml:"schema_version"`
	ID            string                     `yaml:"id"`
	Harness       string                     `yaml:"harness"`
	Session       string                     `yaml:"session"`
	Machine       string                     `yaml:"machine"`
	MachineID     string                     `yaml:"machine_id"`
	User          string                     `yaml:"user,omitempty"`
	Status        domain.SessionStatus       `yaml:"status"`
	StartedAt     time.Time                  `yaml:"started_at"`
	EndedAt       *time.Time                 `yaml:"ended_at,omitempty"`
	EndReason     domain.SessionEndReason    `yaml:"end_reason,omitempty"`
	Git           sessionGitFrontmatter      `yaml:"git"`
	Counters      sessionCountersFrontmatter `yaml:"counters"`
	Model         string                     `yaml:"model,omitempty"`
	Capture       domain.CaptureLevel        `yaml:"capture"`
	Outcome       string                     `yaml:"outcome,omitempty"`
	OutcomeNote   string                     `yaml:"outcome_note,omitempty"`
	UpdatedAt     time.Time                  `yaml:"updated_at"`
}

func sessionProblem(path, reason string) error {
	return recordProblem(ports.RecordSession, path, reason)
}

func sessionIDError(id string) error {
	return domain.NewValidationError("session.id", fmt.Sprintf("%q is not a session id", id))
}

// normalizeSessionText stores the summary the way a read returns it: LF line
// ends and no trailing newline, so a write round-trips exactly.
func normalizeSessionText(summary string) string {
	summary = strings.ReplaceAll(summary, "\r\n", "\n")
	summary = strings.ReplaceAll(summary, "\r", "\n")
	return strings.TrimRight(summary, "\n")
}

// wholeSecondUTC is the stored form of a session instant.
func wholeSecondUTC(at time.Time) time.Time {
	if at.IsZero() {
		return time.Time{}
	}
	return at.UTC().Truncate(time.Second)
}

// normalizeSession puts every instant in UTC with whole seconds and the
// summary in its stored form.
func normalizeSession(session *domain.Session) {
	session.ID = strings.TrimSpace(session.ID)
	session.ProjectID = strings.TrimSpace(session.ProjectID)
	session.StartedAt = wholeSecondUTC(session.StartedAt)
	session.EndedAt = wholeSecondUTC(session.EndedAt)
	session.UpdatedAt = wholeSecondUTC(session.UpdatedAt)
	session.Summary = normalizeSessionText(session.Summary)
}

// renderSession writes the front matter of the contract plus the summary.
func renderSession(session domain.Session) ([]byte, error) {
	frontmatter := sessionFrontmatter{
		ProjectID:     session.ProjectID,
		Kind:          ports.RecordSession,
		SchemaVersion: session.SchemaVersion,
		ID:            session.ID,
		Harness:       session.Harness,
		Session:       session.NativeID,
		Machine:       session.Machine,
		MachineID:     session.MachineID,
		User:          session.User,
		Status:        session.Status,
		StartedAt:     session.StartedAt.UTC(),
		EndReason:     session.EndReason,
		Git: sessionGitFrontmatter{
			Branch: session.Git.Branch, HeadStart: session.Git.HeadStart,
			HeadEnd: session.Git.HeadEnd, Commits: session.Git.Commits,
		},
		Counters: sessionCountersFrontmatter{
			Prompts: session.Counters.Prompts, ToolCalls: session.Counters.ToolCalls,
			ToolErrors: session.Counters.ToolErrors, FilesTouched: session.Counters.FilesTouched,
			Compactions: session.Counters.Compactions, Subagents: session.Counters.Subagents,
			RecordsWritten: session.Counters.RecordsWritten,
		},
		Model:       session.Model,
		Capture:     session.Capture,
		Outcome:     session.Outcome,
		OutcomeNote: session.OutcomeNote,
		UpdatedAt:   session.UpdatedAt.UTC(),
	}
	if !session.EndedAt.IsZero() {
		ended := session.EndedAt.UTC()
		frontmatter.EndedAt = &ended
	}
	raw, err := markdown.Render(frontmatter, session.Summary)
	if err != nil {
		return nil, fmt.Errorf("fsstore: render session %q: %w", session.ID, err)
	}
	return raw, nil
}

// readSessionFile parses one session file of projectID. A file that is not a
// valid session is a ProblemError naming its path; it is never rewritten.
func readSessionFile(path, projectID string) (domain.Session, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return domain.Session{}, err
	}
	if reason := conflictMarkerReason(raw); reason != "" {
		return domain.Session{}, sessionProblem(path, reason)
	}
	var frontmatter sessionFrontmatter
	body, err := markdown.Parse(raw, &frontmatter)
	if err != nil {
		return domain.Session{}, sessionProblem(path, err.Error())
	}
	if frontmatter.Kind != ports.RecordSession {
		return domain.Session{}, sessionProblem(path, fmt.Sprintf("kind must be %q, found %q", ports.RecordSession, frontmatter.Kind))
	}
	if frontmatter.SchemaVersion > domain.SessionSchemaVersion {
		return domain.Session{}, sessionProblem(path, fmt.Sprintf(
			"session schema %d requires a newer engine (this engine supports %d)", frontmatter.SchemaVersion, domain.SessionSchemaVersion))
	}
	if err := checkProjectMatch(path, frontmatter.ProjectID, projectID); err != nil {
		return domain.Session{}, sessionProblem(path, err.Error())
	}
	session := sessionFromFrontmatter(frontmatter, body)
	if stem := strings.TrimSuffix(filepath.Base(path), ".md"); stem != session.ID {
		return domain.Session{}, sessionProblem(path, fmt.Sprintf("file name %q does not match id %q", stem, session.ID))
	}
	if err := session.Validate(); err != nil {
		return domain.Session{}, sessionProblem(path, err.Error())
	}
	return session, nil
}

func sessionFromFrontmatter(frontmatter sessionFrontmatter, body string) domain.Session {
	session := domain.Session{
		ID:            frontmatter.ID,
		ProjectID:     frontmatter.ProjectID,
		SchemaVersion: frontmatter.SchemaVersion,
		Harness:       frontmatter.Harness,
		NativeID:      frontmatter.Session,
		Machine:       frontmatter.Machine,
		MachineID:     frontmatter.MachineID,
		User:          frontmatter.User,
		Status:        frontmatter.Status,
		StartedAt:     frontmatter.StartedAt,
		EndReason:     frontmatter.EndReason,
		Git: domain.SessionGit{
			Branch: frontmatter.Git.Branch, HeadStart: frontmatter.Git.HeadStart,
			HeadEnd: frontmatter.Git.HeadEnd, Commits: frontmatter.Git.Commits,
		},
		Counters: domain.SessionCounters{
			Prompts: frontmatter.Counters.Prompts, ToolCalls: frontmatter.Counters.ToolCalls,
			ToolErrors: frontmatter.Counters.ToolErrors, FilesTouched: frontmatter.Counters.FilesTouched,
			Compactions: frontmatter.Counters.Compactions, Subagents: frontmatter.Counters.Subagents,
			RecordsWritten: frontmatter.Counters.RecordsWritten,
		},
		Model:       frontmatter.Model,
		Capture:     frontmatter.Capture,
		Outcome:     frontmatter.Outcome,
		OutcomeNote: frontmatter.OutcomeNote,
		UpdatedAt:   frontmatter.UpdatedAt,
		Summary:     body,
	}
	if frontmatter.EndedAt != nil {
		session.EndedAt = *frontmatter.EndedAt
	}
	normalizeSession(&session)
	return session
}

// sessionDir is the sessions directory of a project.
func (s *Store) sessionDir(projectID string) (string, error) {
	dir, err := s.projectDir(projectID)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, sessionsDir), nil
}

// CreateSession writes a new open session create-only, or returns the
// session the project already holds for the same harness and key.
func (s *Store) CreateSession(ctx context.Context, session domain.Session) (domain.Session, bool, error) {
	if err := contextError(ctx); err != nil {
		return domain.Session{}, false, err
	}
	session, err := s.prepareNewSession(session)
	if err != nil {
		return domain.Session{}, false, err
	}
	if err := s.requireProject(session.ProjectID); err != nil {
		return domain.Session{}, false, err
	}
	dir, err := s.sessionDir(session.ProjectID)
	if err != nil {
		return domain.Session{}, false, err
	}
	key := domain.SessionKey(session.Harness, session.NativeID, session.MachineID)
	var stored domain.Session
	created := false
	// The key lock serializes two start hooks of one session even when their
	// start instants fall on different dates (two different ids).
	err = withFileLock(ctx, filepath.Join(dir, session.Harness+"-"+key), func() error {
		existing, findErr := findSessionByKey(dir, session.ProjectID, session.Harness, key)
		if findErr == nil {
			stored = existing
			return nil
		}
		if !errors.Is(findErr, domain.ErrNotFound) {
			return findErr
		}
		raw, renderErr := renderSession(session)
		if renderErr != nil {
			return renderErr
		}
		if publishErr := publishRecordBytesExact(dir, ports.RecordSession, session.ID, raw); publishErr != nil {
			return fmt.Errorf("fsstore: write session %q: %w", session.ID, publishErr)
		}
		created = true
		stored, findErr = readWrittenSession(filepath.Join(dir, domain.SessionFileName(session.ID)), session)
		return findErr
	})
	if err != nil {
		if created {
			return stored, true, err
		}
		return domain.Session{}, false, err
	}
	return stored, created, nil
}

// prepareNewSession fills the create defaults and validates the result.
func (s *Store) prepareNewSession(session domain.Session) (domain.Session, error) {
	normalizeSession(&session)
	now := s.nowUTC()
	if session.StartedAt.IsZero() {
		session.StartedAt = now
	}
	if session.Status == "" {
		session.Status = domain.SessionOpen
	}
	if session.Status != domain.SessionOpen {
		return domain.Session{}, domain.NewValidationError("session.status", fmt.Sprintf("a new session must be open, got %q", session.Status))
	}
	if session.SchemaVersion == 0 {
		session.SchemaVersion = domain.SessionSchemaVersion
	}
	if session.ID == "" {
		id, err := domain.NewSessionID(session.Harness, session.NativeID, session.MachineID, session.StartedAt)
		if err != nil {
			return domain.Session{}, err
		}
		session.ID = id
	}
	session.UpdatedAt = now
	if session.UpdatedAt.Before(session.StartedAt) {
		// A start instant ahead of the store clock (another clock) must not
		// make the record invalid: the revision is never before the start.
		session.UpdatedAt = session.StartedAt
	}
	if err := session.Validate(); err != nil {
		return domain.Session{}, err
	}
	return session, nil
}

// readWrittenSession returns a session as stored. A failed read-back returns
// the written copy with the error: the write is committed.
func readWrittenSession(path string, session domain.Session) (domain.Session, error) {
	if recordReadBackHook != nil {
		recordReadBackHook(path)
	}
	written, err := readSessionFile(path, session.ProjectID)
	if err != nil {
		return session, fmt.Errorf("fsstore: session %q was written but could not be read back: %w", session.ID, err)
	}
	return written, nil
}

// findSessionByKey returns the session of dir whose file is
// ses-<date>-<harness>-<key>.md. Two such files (one session started on two
// dates) are a ProblemError naming the first; nothing is guessed.
func findSessionByKey(dir, projectID, harness, key string) (domain.Session, error) {
	paths, err := recordPaths(dir)
	if err != nil {
		return domain.Session{}, fmt.Errorf("fsstore: read sessions of %s: %w", projectID, err)
	}
	var matches []string
	for _, path := range paths {
		if sessionStemHasKey(strings.TrimSuffix(filepath.Base(path), ".md"), harness, key) {
			matches = append(matches, path)
		}
	}
	switch len(matches) {
	case 0:
		return domain.Session{}, notFound(ports.RecordSession, harness+"-"+key)
	case 1:
		return readSessionFile(matches[0], projectID)
	}
	names := make([]string, 0, len(matches))
	for _, path := range matches {
		names = append(names, filepath.Base(path))
	}
	return domain.Session{}, sessionProblem(matches[0], "the session key is stored in more than one file: "+strings.Join(names, ", "))
}

// sessionStemHasKey reports whether stem is exactly ses-<date>-<harness>-<key>.
func sessionStemHasKey(stem, harness, key string) bool {
	if !domain.IsSessionID(stem) {
		return false
	}
	suffix := "-" + harness + "-" + key
	return strings.HasSuffix(stem, suffix) && len(stem) == len("ses-2006-01-02")+len(suffix)
}

// FindSession returns the session of projectID with the given harness and key.
func (s *Store) FindSession(ctx context.Context, projectID, harness, key string) (domain.Session, error) {
	if err := contextError(ctx); err != nil {
		return domain.Session{}, err
	}
	if err := domain.ValidateSessionHarness(harness); err != nil {
		return domain.Session{}, err
	}
	if len(key) != domain.SessionKeyLength || !domain.IsSessionID("ses-2006-01-02-"+harness+"-"+key) {
		return domain.Session{}, domain.NewValidationError("session.key", fmt.Sprintf("%q is not a session key", key))
	}
	if err := s.requireProject(projectID); err != nil {
		return domain.Session{}, err
	}
	dir, err := s.sessionDir(projectID)
	if err != nil {
		return domain.Session{}, err
	}
	return findSessionByKey(dir, projectID, harness, key)
}

// GetSession reads one session by id, in projectID or, when it is empty, in
// whichever project holds it.
func (s *Store) GetSession(ctx context.Context, projectID, id string) (domain.Session, error) {
	if err := contextError(ctx); err != nil {
		return domain.Session{}, err
	}
	projectID, path, err := s.locateSession(ctx, projectID, id)
	if err != nil {
		return domain.Session{}, err
	}
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return domain.Session{}, notFound(ports.RecordSession, id)
	}
	if err != nil {
		return domain.Session{}, fmt.Errorf("fsstore: stat session %q: %w", id, err)
	}
	if info.Size() == 0 {
		return domain.Session{}, sessionProblem(path, interruptedWriteReason)
	}
	return readSessionFile(path, projectID)
}

// locateSession resolves the project and path of a session id. An explicit
// project must be registered; an empty one searches every lookup project and
// refuses an id found in two.
func (s *Store) locateSession(ctx context.Context, projectID, id string) (string, string, error) {
	id = strings.TrimSpace(id)
	if !domain.IsSessionID(id) {
		return "", "", sessionIDError(id)
	}
	if projectID = strings.TrimSpace(projectID); projectID != "" {
		if err := s.requireProject(projectID); err != nil {
			return "", "", err
		}
		dir, err := s.sessionDir(projectID)
		if err != nil {
			return "", "", err
		}
		return projectID, filepath.Join(dir, domain.SessionFileName(id)), nil
	}
	hits, err := s.recordFileHits(ctx, sessionsDir, ports.RecordSession, id)
	if err != nil {
		return "", "", err
	}
	switch len(hits) {
	case 0:
		return "", "", notFound(ports.RecordSession, id)
	case 1:
		return hits[0].projectID, hits[0].path, nil
	}
	owners := make([]string, 0, len(hits))
	for _, hit := range hits {
		owners = append(owners, hit.projectID)
	}
	sort.Strings(owners)
	return "", "", fmt.Errorf("fsstore: session %q is stored in projects %s; name the project: %w",
		id, strings.Join(owners, ", "), domain.ErrConflict)
}

// MutateSession is the atomic read-modify-write of one session.
func (s *Store) MutateSession(ctx context.Context, projectID, id string, expectedUpdatedAt time.Time, mutate func(*domain.Session) error) (domain.Session, error) {
	if err := contextError(ctx); err != nil {
		return domain.Session{}, err
	}
	if mutate == nil {
		return domain.Session{}, domain.NewValidationError("session.mutate", "is required")
	}
	id = strings.TrimSpace(id)
	return mutateRecordFile(ctx, ports.RecordSession, id, sessionMutateAttempts,
		func() (string, string, error) {
			owner, path, err := s.locateSession(ctx, projectID, id)
			if err != nil {
				return "", "", err
			}
			if _, statErr := os.Stat(path); os.IsNotExist(statErr) {
				return "", "", notFound(ports.RecordSession, id)
			}
			return owner, path, nil
		},
		func(owner, path string) (domain.Session, error) {
			current, err := readSessionFile(path, owner)
			if err != nil {
				return domain.Session{}, err
			}
			return s.mutateLockedSession(ctx, current, path, expectedUpdatedAt, mutate)
		})
}

// mutateLockedSession applies one mutation to the freshly read current session
// and writes it in place. The caller holds the lock of path.
func (s *Store) mutateLockedSession(ctx context.Context, current domain.Session, path string,
	expectedUpdatedAt time.Time, mutate func(*domain.Session) error) (domain.Session, error) {
	if err := checkRecordRevision(ports.RecordSession, current.ID, current.UpdatedAt, expectedUpdatedAt); err != nil {
		return domain.Session{}, err
	}
	session := current
	if err := mutate(&session); err != nil {
		return domain.Session{}, err
	}
	if err := contextError(ctx); err != nil {
		return domain.Session{}, err
	}
	normalizeSession(&session)
	if err := checkSessionIdentity(current, session); err != nil {
		return domain.Session{}, err
	}
	if session.Status != current.Status {
		if err := domain.ValidateSessionTransition(current.Status, session.Status); err != nil {
			return domain.Session{}, err
		}
	}
	session.UpdatedAt = nextRecordRevision(s.nowUTC(), current.UpdatedAt)
	if err := session.Validate(); err != nil {
		return domain.Session{}, err
	}
	raw, err := renderSession(session)
	if err != nil {
		return domain.Session{}, err
	}
	if err := writeFileAtomic(path, raw); err != nil {
		return domain.Session{}, fmt.Errorf("fsstore: write session %q: %w", session.ID, err)
	}
	return readWrittenSession(path, session)
}

// checkSessionIdentity refuses a change of the fields the id and the file
// location derive from. They are fixed at the first write.
func checkSessionIdentity(current, next domain.Session) error {
	fields := []struct {
		name          string
		before, after string
	}{
		{"session.id", current.ID, next.ID},
		{"session.projectId", current.ProjectID, next.ProjectID},
		{"session.harness", current.Harness, next.Harness},
		{"session.session", current.NativeID, next.NativeID},
		{"session.machineId", current.MachineID, next.MachineID},
	}
	for _, field := range fields {
		if field.before != field.after {
			return domain.NewValidationError(field.name, "cannot change after the session was created")
		}
	}
	if !current.StartedAt.Equal(next.StartedAt) {
		return domain.NewValidationError("session.startedAt", "cannot change after the session was created")
	}
	if current.SchemaVersion != next.SchemaVersion {
		return domain.NewValidationError("session.schemaVersion", "cannot change after the session was created")
	}
	return nil
}

// ListSessions returns the sessions matching filter, newest start first, and
// the problem files it skipped.
func (s *Store) ListSessions(ctx context.Context, filter ports.SessionFilter) ([]domain.Session, []ports.RecordProblem, error) {
	if err := contextError(ctx); err != nil {
		return nil, nil, err
	}
	var projectIDs []string
	var err error
	if strings.TrimSpace(filter.ProjectID) != "" {
		projectIDs, err = s.registeredOrAllProjectIDs(ctx, filter.ProjectID)
	} else {
		projectIDs, err = s.lookupProjectIDs(ctx, sessionsDir)
	}
	if err != nil {
		return nil, nil, err
	}
	matched := make([]domain.Session, 0)
	problems := make([]ports.RecordProblem, 0)
	for _, projectID := range projectIDs {
		dir, err := s.sessionDir(projectID)
		if err != nil {
			return nil, nil, err
		}
		owner := projectID
		sessions, found, err := scanRecordFiles(ctx, dir, singleFileScan[domain.Session]{
			kind: ports.RecordSession,
			read: func(path string) (domain.Session, error) { return readSessionFile(path, owner) },
		})
		if err != nil {
			return nil, nil, fmt.Errorf("fsstore: read sessions of %s: %w", projectID, err)
		}
		problems = append(problems, found...)
		for _, session := range sessions {
			if sessionMatchesFilter(session, filter) {
				matched = append(matched, session)
			}
		}
	}
	sort.SliceStable(matched, func(i, j int) bool {
		if !matched[i].StartedAt.Equal(matched[j].StartedAt) {
			return matched[i].StartedAt.After(matched[j].StartedAt)
		}
		return matched[i].ID < matched[j].ID
	})
	if filter.Limit > 0 && len(matched) > filter.Limit {
		matched = matched[:filter.Limit]
	}
	return matched, problems, nil
}

// sessionMatchesFilter applies the predicates of ports.SessionFilter.
func sessionMatchesFilter(session domain.Session, filter ports.SessionFilter) bool {
	if harness := strings.TrimSpace(filter.Harness); harness != "" && session.Harness != harness {
		return false
	}
	if machineID := strings.TrimSpace(filter.MachineID); machineID != "" && session.MachineID != machineID {
		return false
	}
	if filter.Status != "" && session.Status != filter.Status {
		return false
	}
	return filter.Since.IsZero() || !session.StartedAt.Before(filter.Since)
}
