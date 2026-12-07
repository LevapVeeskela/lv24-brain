package app

import (
	"context"
	"fmt"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// sessionStore returns the session store wrapped so every committed write is
// projected into the search index. Server mode has no session store and
// reports domain.ErrUnsupported.
func (a *App) sessionStore() (ports.SessionStore, error) {
	if a.deps.Sessions == nil {
		return nil, fmt.Errorf("session records: %w (local and git mode only)", domain.ErrUnsupported)
	}
	return indexedSessionStore{app: a, store: a.deps.Sessions}, nil
}

// indexedSessionStore is the session store as the use cases see it: reads
// pass through, and a committed create or mutation upserts the session
// document. A failed upsert marks the index dirty (the next search repairs it)
// and is reported as "written but not indexed", never as a failed write.
type indexedSessionStore struct {
	app   *App
	store ports.SessionStore
}

var _ ports.SessionStore = indexedSessionStore{}

func (s indexedSessionStore) CreateSession(ctx context.Context, session domain.Session) (domain.Session, bool, error) {
	stored, created, err := s.store.CreateSession(ctx, session)
	if !created || stored.ID == "" {
		return stored, created, err
	}
	if indexErr := s.app.afterSessionWrite(ctx, stored); err == nil && indexErr != nil {
		return stored, created, indexErr
	}
	return stored, created, err
}

func (s indexedSessionStore) GetSession(ctx context.Context, projectID, id string) (domain.Session, error) {
	return s.store.GetSession(ctx, projectID, id)
}

func (s indexedSessionStore) FindSession(ctx context.Context, projectID, harness, key string) (domain.Session, error) {
	return s.store.FindSession(ctx, projectID, harness, key)
}

func (s indexedSessionStore) MutateSession(ctx context.Context, projectID, id string, expectedUpdatedAt time.Time, mutate func(*domain.Session) error) (domain.Session, error) {
	stored, err := s.store.MutateSession(ctx, projectID, id, expectedUpdatedAt, mutate)
	if stored.ID == "" {
		return stored, err
	}
	if indexErr := s.app.afterSessionWrite(ctx, stored); err == nil && indexErr != nil {
		return stored, indexErr
	}
	return stored, err
}

func (s indexedSessionStore) ListSessions(ctx context.Context, filter ports.SessionFilter) ([]domain.Session, []ports.RecordProblem, error) {
	return s.store.ListSessions(ctx, filter)
}

// afterSessionWrite projects a written session into the search index, where
// only an explicit session kind filter finds it. The error never carries the
// summary.
func (a *App) afterSessionWrite(ctx context.Context, session domain.Session) error {
	if a.deps.Index == nil {
		return nil
	}
	if err := a.upsertIndex(ctx, sessionDocument(session)); err != nil {
		return fmt.Errorf("session %s was written but the search index update failed: %w", session.ID, err)
	}
	return nil
}

// sessionDocument projects one session into the search index under kind
// session: title = harness and start time, body = summary, plus the machine,
// status and time-range columns. Default search and context exclude the kind
// (ports.RetrievalExcludedKinds).
func sessionDocument(session domain.Session) ports.Document {
	return ports.Document{
		ID:               indexKey(session.ProjectID, session.ID),
		ProjectID:        session.ProjectID,
		Kind:             ports.RecordSession,
		Title:            session.Harness + " " + session.StartedAt.UTC().Format(time.RFC3339),
		Body:             session.Summary,
		UpdatedAt:        session.UpdatedAt,
		ContentUpdatedAt: session.UpdatedAt,
		ValidFrom:        session.StartedAt,
		Status:           string(session.Status),
		Machine:          session.Machine,
		StartedAt:        session.StartedAt,
		EndedAt:          session.EndedAt,
	}
}

// indexSessions upserts every readable session of every project (orphan
// directories included). Problem files are skipped, never indexed or deleted.
func (a *App) indexSessions(ctx context.Context, upsert func(ports.Document) error) (int, error) {
	if a.deps.Sessions == nil {
		return 0, nil
	}
	sessions, _, err := a.deps.Sessions.ListSessions(ctx, ports.SessionFilter{})
	if err != nil {
		return 0, fmt.Errorf("list sessions: %w", err)
	}
	for index, session := range sessions {
		if err := upsert(sessionDocument(session)); err != nil {
			return index, fmt.Errorf("index session %s: %w", session.ID, err)
		}
	}
	return len(sessions), nil
}
