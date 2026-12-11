package httpapi

import (
	"context"
	"fmt"
	"slices"

	"github.com/levapveeskela/lv24-brain/internal/app/dataset"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// datasetSource is the dataset.RecordSource of a server dataset job (S6 §8).
// Every read goes through the store with the job requester's record reader
// in ctx, so a job sees exactly what its requester may read; projects are
// the job's frozen project set intersected with the requester's current
// access. It implements the optional OwnershipLister, TakeawayLister,
// SessionLister and EventReader.
//
// The core calls ListOwnership for every project before the record lists;
// the source reads each project once there and serves the lists from that
// read.
type datasetSource struct {
	store    Store
	userID   string
	projects []ProjectRecord
	allowed  map[string]bool

	records map[string]*datasetProjectRecords
}

type datasetProjectRecords struct {
	notes     []domain.Note
	decisions []domain.Decision
	attempts  []domain.Attempt
	handoffs  []domain.Handoff
	takeaways []domain.Takeaway
	ownership map[string]dataset.Ownership
}

func newDatasetSource(store Store, userID string, projects []ProjectRecord) *datasetSource {
	allowed := make(map[string]bool, len(projects))
	for _, p := range projects {
		allowed[p.ID] = true
	}
	return &datasetSource{store: store, userID: userID, projects: projects, allowed: allowed,
		records: map[string]*datasetProjectRecords{}}
}

// ListProjects returns the job's projects.
func (s *datasetSource) ListProjects(context.Context) ([]domain.Project, error) {
	out := make([]domain.Project, 0, len(s.projects))
	for _, p := range s.projects {
		out = append(out, p.Project)
	}
	return out, nil
}

// ListOwnership reads one project and returns owner and visibility per
// record. A record without an owner (written before ownership was tracked)
// is left out, so per-record consent excludes it.
func (s *datasetSource) ListOwnership(ctx context.Context, projectID string) (map[string]dataset.Ownership, error) {
	records, err := s.project(ctx, projectID)
	if err != nil {
		return nil, err
	}
	return records.ownership, nil
}

func (s *datasetSource) ListNotes(ctx context.Context, projectID string) ([]domain.Note, error) {
	records, err := s.project(ctx, projectID)
	if err != nil {
		return nil, err
	}
	return records.notes, nil
}

func (s *datasetSource) ListDecisions(ctx context.Context, projectID string) ([]domain.Decision, error) {
	records, err := s.project(ctx, projectID)
	if err != nil {
		return nil, err
	}
	return records.decisions, nil
}

func (s *datasetSource) ListAttempts(ctx context.Context, projectID string) ([]domain.Attempt, error) {
	records, err := s.project(ctx, projectID)
	if err != nil {
		return nil, err
	}
	return records.attempts, nil
}

func (s *datasetSource) ListHandoffs(ctx context.Context, projectID string) ([]domain.Handoff, error) {
	records, err := s.project(ctx, projectID)
	if err != nil {
		return nil, err
	}
	return records.handoffs, nil
}

// ListTakeaways returns the takeaways of the job's projects (never global
// ones: a dataset reads project data only).
func (s *datasetSource) ListTakeaways(ctx context.Context, _ ports.TakeawayFilter) ([]domain.Takeaway, []ports.RecordProblem, error) {
	var out []domain.Takeaway
	for _, p := range s.projects {
		records, err := s.project(ctx, p.ID)
		if err != nil {
			return nil, nil, err
		}
		out = append(out, records.takeaways...)
	}
	return out, nil, nil
}

// ListSessions returns the sessions of the job's projects the requester may
// read, and records their ownership.
func (s *datasetSource) ListSessions(ctx context.Context, _ ports.SessionFilter) ([]domain.Session, []ports.RecordProblem, error) {
	var out []domain.Session
	for _, p := range s.projects {
		records, err := s.project(ctx, p.ID)
		if err != nil {
			return nil, nil, err
		}
		sessions, err := datasetPages(func(offset int) ([]ports.WorkSession, error) {
			return s.store.ListWorkSessions(ctx, ports.WorkSessionFilter{ProjectID: p.ID, Limit: exchangePageSize, Offset: offset})
		}, func(x ports.WorkSession) string { return x.ID })
		if err != nil {
			return nil, nil, fmt.Errorf("list sessions of %s: %w", p.ID, err)
		}
		for _, x := range sessions {
			out = append(out, x.Session)
			own(records.ownership, dataset.RefSession(x.Session), x.UserID, x.Visibility)
		}
	}
	return out, nil, nil
}

// ReadSessionEvents reads the event log of a session the snapshot holds (the
// core refuses any other).
func (s *datasetSource) ReadSessionEvents(ctx context.Context, sessionID string, limit int) ([]domain.SessionEvent, error) {
	if limit <= 0 || limit > ports.MaxWorkSessionEvents {
		limit = ports.MaxWorkSessionEvents
	}
	events, err := s.store.ListWorkSessionEvents(ctx, sessionID, 0, limit)
	if err != nil {
		return nil, err
	}
	out := make([]domain.SessionEvent, 0, len(events))
	for _, e := range events {
		out = append(out, e.SessionEvent)
	}
	return out, nil
}

// project reads the curated records and takeaways of one project once.
func (s *datasetSource) project(ctx context.Context, projectID string) (*datasetProjectRecords, error) {
	if records, ok := s.records[projectID]; ok {
		return records, nil
	}
	if !s.allowed[projectID] {
		return nil, fmt.Errorf("dataset job: project %s is not in the job: %w", projectID, domain.ErrNotFound)
	}
	records := &datasetProjectRecords{ownership: map[string]dataset.Ownership{}}
	list := func(offset int) ListOptions {
		return ListOptions{ProjectID: projectID, Limit: exchangePageSize, Offset: offset}
	}
	notes, err := datasetPages(func(o int) ([]NoteRecord, error) { return s.store.ListNotes(ctx, list(o)) },
		func(x NoteRecord) string { return x.ID })
	if err != nil {
		return nil, fmt.Errorf("list notes of %s: %w", projectID, err)
	}
	for _, x := range notes {
		records.notes = append(records.notes, x.Note)
		own(records.ownership, dataset.RefNote(x.Note), x.CreatedBy, x.Visibility)
	}
	decisions, err := datasetPages(func(o int) ([]DecisionRecord, error) { return s.store.ListDecisions(ctx, list(o)) },
		func(x DecisionRecord) string { return x.ID })
	if err != nil {
		return nil, fmt.Errorf("list decisions of %s: %w", projectID, err)
	}
	for _, x := range decisions {
		records.decisions = append(records.decisions, x.Decision)
		own(records.ownership, dataset.RefDecision(x.Decision), x.CreatedBy, x.Visibility)
	}
	attempts, err := datasetPages(func(o int) ([]AttemptRecord, error) { return s.store.ListAttempts(ctx, list(o)) },
		func(x AttemptRecord) string { return x.ID })
	if err != nil {
		return nil, fmt.Errorf("list attempts of %s: %w", projectID, err)
	}
	for _, x := range attempts {
		records.attempts = append(records.attempts, x.Attempt)
		own(records.ownership, dataset.RefAttempt(x.Attempt), x.CreatedBy, x.Visibility)
	}
	handoffs, err := datasetPages(func(o int) ([]HandoffRecord, error) { return s.store.ListHandoffs(ctx, list(o)) },
		func(x HandoffRecord) string { return x.ID })
	if err != nil {
		return nil, fmt.Errorf("list handoffs of %s: %w", projectID, err)
	}
	for _, x := range handoffs {
		records.handoffs = append(records.handoffs, x.Handoff)
		own(records.ownership, dataset.RefHandoff(x.Handoff), x.CreatedBy, x.Visibility)
	}
	takeaways, err := datasetPages(func(offset int) ([]ports.ServerTakeaway, error) {
		return s.store.ListTakeaways(ctx, ports.ServerTakeawayFilter{CallerID: s.userID, ProjectID: projectID, NoGlobal: true,
			Allowed: []string{projectID}, Limit: exchangePageSize, Offset: offset})
	}, func(x ports.ServerTakeaway) string { return x.ID })
	if err != nil {
		return nil, fmt.Errorf("list takeaways of %s: %w", projectID, err)
	}
	for _, x := range takeaways {
		if x.ProjectID != projectID {
			continue
		}
		records.takeaways = append(records.takeaways, x.Takeaway)
		own(records.ownership, dataset.RefTakeaway(x.Takeaway), x.CreatedBy, x.Visibility)
	}
	s.records[projectID] = records
	return records, nil
}

// own records the ownership of one record. Records written before visibility
// existed are project records (S4 §5); records without an owner stay
// unknown.
func own(ownership map[string]dataset.Ownership, ref domain.DatasetSourceRef, owner string, visibility domain.Visibility) {
	if owner == "" {
		return
	}
	if visibility == "" {
		visibility = domain.VisibilityProject
	}
	ownership[ref.Key()] = dataset.Ownership{Owner: owner, Visibility: string(visibility)}
}

// datasetPages reads a listing to its end; an id seen on an earlier page (a
// record that moved during the walk) is kept once.
func datasetPages[T any](list func(offset int) ([]T, error), id func(T) string) ([]T, error) {
	seen := map[string]bool{}
	var out []T
	for offset := 0; ; offset += exchangePageSize {
		page, err := list(offset)
		if err != nil {
			return nil, err
		}
		for _, item := range page {
			if key := id(item); !seen[key] {
				seen[key] = true
				out = append(out, item)
			}
		}
		if len(page) < exchangePageSize {
			return slices.Clip(out), nil
		}
	}
}
