package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// TakeawayFeedbackOptions is the input of TakeawayFeedback: a later session
// reports that a takeaway helped (Helpful true) or misled it.
type TakeawayFeedbackOptions struct {
	// ReflectionSessionRef names the project and the voting session, resolved
	// exactly as the other reflection use cases resolve it. ProjectID is
	// required; the takeaway is looked up in that project, then among the
	// global takeaways. SessionID is optional: when it names a session record,
	// the record must belong to Harness (session_mismatch otherwise); an id
	// without a record is accepted. The voter is not stored in the takeaway
	// file (it has no per-session vote list, spec S2 §11.4); Events bounds it.
	ReflectionSessionRef
	ID      string
	Helpful bool
	// Events is the machine-local session event log. When it is set and the
	// voting session has a record, one session votes on one takeaway at most
	// once: a second vote is refused with the stable code already_voted and
	// changes nothing. The check and the marker (a takeaway_feedback event
	// carrying the hash of the takeaway id) run inside the takeaway mutation,
	// under the takeaway's lock: marker absent, append the marker, then count
	// the vote. If the takeaway write fails after the marker, the vote is lost
	// and the session cannot vote again (the safe direction: never twice).
	// Nil keeps the unbounded behaviour (tests, and callers without a log), and
	// so does a session id without a record. Surfaces always pass the log.
	Events ports.SessionEventLog
}

// ReflectCodeAlreadyVoted refuses a feedback vote of a session that already
// voted on the same takeaway (the marker in the machine-local event log).
const ReflectCodeAlreadyVoted ReflectRefusalCode = "already_voted"

// feedbackMarkerReadLimit reads the whole event log when looking for a vote
// marker: markers may sit past domain.MaxSessionEvents (the adapter stores
// them past the hook-event limits) and a read is bounded by size anyway.
const feedbackMarkerReadLimit = 1 << 30

// TakeawayFeedbackResult is the takeaway after the vote.
type TakeawayFeedbackResult struct {
	ID        string
	ProjectID string
	Helpful   domain.TakeawayHelpful
}

// TakeawayFeedback adds one helpful.up or helpful.down vote under
// compare-and-swap with a bounded retry. A proposed or accepted takeaway takes
// votes; a rejected or retired one is a label after its verdict and is
// refused with domain.TakeawayCodeClosed. Local and git mode only.
func (a *App) TakeawayFeedback(ctx context.Context, opts TakeawayFeedbackOptions) (TakeawayFeedbackResult, error) {
	store, err := a.takeawayStore()
	if err != nil {
		return TakeawayFeedbackResult{}, err
	}
	project, err := a.reflectionProject(ctx, opts.ProjectID)
	if err != nil {
		return TakeawayFeedbackResult{}, err
	}
	id := strings.TrimSpace(opts.ID)
	if !domain.IsTakeawayID(id) {
		return TakeawayFeedbackResult{}, &domain.TakeawayError{Code: domain.TakeawayCodeInvalidID,
			Field: "takeaway.id", Message: "is not a takeaway id"}
	}
	voter, err := a.checkFeedbackSession(ctx, project.ID, opts.ReflectionSessionRef)
	if err != nil {
		return TakeawayFeedbackResult{}, err
	}
	vote := func(t *domain.Takeaway) error {
		if err := addTakeawayVote(t, opts.Helpful); err != nil {
			return err
		}
		return claimVote(ctx, opts.Events, voter, id, a.now())
	}
	current, err := feedbackTakeaway(ctx, store, project.ID, id)
	for attempt := 0; err == nil; attempt++ {
		var stored domain.Takeaway
		stored, err = store.MutateTakeaway(ctx, current.ProjectID, current.ID, current.UpdatedAt, vote)
		if stored.ID != "" {
			result := TakeawayFeedbackResult{ID: stored.ID, ProjectID: stored.ProjectID, Helpful: stored.Helpful}
			return result, err
		}
		var conflict *domain.RevisionConflictError
		if !errors.As(err, &conflict) || attempt+1 >= takeawayCASAttempts {
			break
		}
		current, err = store.GetTakeaway(ctx, current.ProjectID, current.ID)
	}
	return TakeawayFeedbackResult{}, fmt.Errorf("takeaway feedback %s: %w", id, err)
}

// feedbackTakeaway reads the takeaway in the project, then among the global
// takeaways; another project's takeaway is domain.ErrNotFound.
func feedbackTakeaway(ctx context.Context, store ports.TakeawayStore, projectID, id string) (domain.Takeaway, error) {
	current, err := store.GetTakeaway(ctx, projectID, id)
	if !errors.Is(err, domain.ErrNotFound) {
		return current, err
	}
	current, err = store.GetTakeaway(ctx, "", id)
	if err == nil && current.ProjectID != "" {
		return domain.Takeaway{}, fmt.Errorf("takeaway %s: %w", id, domain.ErrNotFound)
	}
	return current, err
}

// checkFeedbackSession binds the voting session to the harness when the id
// names a session record, found with the resolver of the other reflection
// use cases (sessionInProject), and returns that record's id. An id without a
// record is accepted and returns "": such a vote is not bounded per session.
func (a *App) checkFeedbackSession(ctx context.Context, projectID string, ref ReflectionSessionRef) (string, error) {
	if strings.TrimSpace(ref.SessionID) == "" {
		return "", nil
	}
	if !validNativeID(strings.TrimSpace(ref.SessionID)) {
		return "", domain.NewValidationError("session.id", "must be valid UTF-8 without control characters")
	}
	sessions, err := a.sessionStore()
	if err != nil {
		return "", err
	}
	session, found, err := a.sessionInProject(ctx, sessions, projectID, ref)
	if err != nil || !found {
		return "", err
	}
	if session.Harness != reflectHarness(ref.Harness) {
		return "", reflectCallError(ReflectCodeSessionMismatch, "session.id",
			"belongs to another harness than the one given")
	}
	return session.ID, nil
}

// claimVote runs inside the takeaway mutation, under the takeaway's lock. It
// refuses with ReflectCodeAlreadyVoted when the event log of the voting
// session holds a feedback marker for the takeaway, and otherwise appends the
// marker before the vote is written. A read or append failure refuses the
// vote. No log or no session record means no bound.
func claimVote(ctx context.Context, events ports.SessionEventLog, sessionID, takeawayID string, now time.Time) error {
	if events == nil || sessionID == "" {
		return nil
	}
	logged, err := events.ReadSessionEvents(ctx, sessionID, feedbackMarkerReadLimit)
	if err != nil {
		return fmt.Errorf("takeaway feedback: read the session event log: %w", err)
	}
	if domain.HasSessionMarker(logged, domain.SessionEventTakeawayFeedback, takeawayID) {
		return reflectCallError(ReflectCodeAlreadyVoted, "takeaway.id",
			"this session already gave feedback on this takeaway")
	}
	err = events.AppendSessionEvent(ctx, sessionID, domain.SessionEvent{
		At: now.UTC(), Kind: domain.SessionEventTakeawayFeedback,
		Hash: domain.SessionTextHash(takeawayID),
	})
	if err != nil {
		return fmt.Errorf("takeaway feedback: the session marker could not be written, the vote is not counted: %w", err)
	}
	return nil
}

// addTakeawayVote counts one vote on a live takeaway.
func addTakeawayVote(t *domain.Takeaway, helpful bool) error {
	if !isLiveTakeaway(*t) {
		return &domain.TakeawayError{Code: domain.TakeawayCodeClosed, Field: "takeaway.status",
			Message: fmt.Sprintf("a %s takeaway takes no feedback", t.Status)}
	}
	if helpful {
		t.Helpful.Up++
	} else {
		t.Helpful.Down++
	}
	return nil
}
