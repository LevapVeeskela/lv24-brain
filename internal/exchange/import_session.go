package exchange

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Sessions are an opt-in export kind (brain export --include-sessions). Import
// stores them through the optional SessionStore with the create-only model of
// the other kinds. The store owns updated_at (it is set on every write), so a
// re-imported session is compared without it: the same record imported twice
// is unchanged, and any other difference under the id is a conflict.

// sessionImportable reports whether dst can store the line and the line is a
// valid session record.
func sessionImportable(dst Source, re RecordEntry) bool {
	if _, ok := any(dst).(ports.SessionStore); !ok || re.Session == nil {
		return false
	}
	return entryToSession(re).Validate() == nil
}

// findExistingSession renders the stored session of the line like export
// does. A session id is unique per project; the same id in another project,
// a problem file, or the same harness session (same key) stored under another
// start date is a conflict.
func findExistingSession(ctx context.Context, dst Source, re RecordEntry) (*RecordEntry, error) {
	store, ok := any(dst).(ports.SessionStore)
	if !ok || re.Session == nil {
		return nil, nil
	}
	session, err := store.GetSession(ctx, "", re.ID)
	var problem *domain.ProblemError
	switch {
	case errors.As(err, &problem), errors.Is(err, domain.ErrConflict):
		marker := conflictMarker
		return &marker, nil
	case errors.Is(err, domain.ErrNotFound):
		return findSessionByKey(ctx, store, re)
	case err != nil:
		return nil, err
	}
	if session.ProjectID != re.ProjectID {
		marker := conflictMarker
		return &marker, nil
	}
	entry := sessionToEntry(session)
	entry.Key = recordKey(entry.ProjectID, entry.Kind, entry.ID)
	return &entry, nil
}

// findSessionByKey reports a conflict when the project already holds the same
// harness session under another id. A project that does not exist yet holds
// nothing.
func findSessionByKey(ctx context.Context, store ports.SessionStore, re RecordEntry) (*RecordEntry, error) {
	fields := re.Session
	key := domain.SessionKey(fields.Harness, fields.NativeID, fields.MachineID)
	_, err := store.FindSession(ctx, re.ProjectID, fields.Harness, key)
	if err == nil {
		marker := conflictMarker
		return &marker, nil
	}
	if errors.Is(err, domain.ErrNotFound) || errors.Is(err, domain.ErrValidation) {
		return nil, nil
	}
	var problem *domain.ProblemError
	if errors.As(err, &problem) {
		marker := conflictMarker
		return &marker, nil
	}
	return nil, err
}

// createSession writes an imported session: created open, then moved to its
// stored status in one mutation. The store sets updated_at on both writes.
func createSession(ctx context.Context, dst Source, re RecordEntry) error {
	store, ok := any(dst).(ports.SessionStore)
	if !ok {
		return fmt.Errorf("%w: the destination store has no sessions", domain.ErrUnsupported)
	}
	session := entryToSession(re)
	open := session
	open.Status, open.EndedAt, open.EndReason = domain.SessionOpen, time.Time{}, ""
	stored, created, err := store.CreateSession(ctx, open)
	if err != nil {
		return err
	}
	if !created {
		return fmt.Errorf("session %s: another session with the same key exists: %w", session.ID, domain.ErrConflict)
	}
	if session.Status == domain.SessionOpen {
		return nil
	}
	_, err = store.MutateSession(ctx, stored.ProjectID, stored.ID, stored.UpdatedAt, func(target *domain.Session) error {
		target.Status, target.EndedAt, target.EndReason = session.Status, session.EndedAt, session.EndReason
		return nil
	})
	return err
}

func entryToSession(re RecordEntry) domain.Session {
	session := domain.Session{
		ID:        re.ID,
		ProjectID: re.ProjectID,
		Summary:   re.Summary,
		UpdatedAt: re.UpdatedAt,
	}
	if fields := re.Session; fields != nil {
		session.SchemaVersion = fields.SchemaVersion
		session.Harness = fields.Harness
		session.NativeID = fields.NativeID
		session.Machine = fields.Machine
		session.MachineID = fields.MachineID
		session.User = fields.User
		session.Status = fields.Status
		session.StartedAt = fields.StartedAt
		session.EndedAt = fields.EndedAt
		session.EndReason = fields.EndReason
		session.Git = fields.Git
		session.Counters = fields.Counters
		session.Model = fields.Model
		session.Capture = fields.Capture
		session.Outcome = fields.Outcome
		session.OutcomeNote = fields.OutcomeNote
	}
	return session
}

// withoutStoreRevision drops the fields the session store sets itself, so a
// stored session and its bundle line compare by content.
func withoutStoreRevision(e RecordEntry) RecordEntry {
	e.UpdatedAt = time.Time{}
	return e
}
