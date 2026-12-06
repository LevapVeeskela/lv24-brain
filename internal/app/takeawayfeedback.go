package app

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// TakeawayFeedbackOptions is the input of TakeawayFeedback: a later session
// reports that a takeaway helped (Helpful true) or misled it.
type TakeawayFeedbackOptions struct {
	// ProjectID is an optional project id or alias; empty looks in every
	// project and in global/takeaways.
	ProjectID string
	ID        string
	Helpful   bool
	// SessionID and Harness name the voting session. A brain session id
	// (ses-…) with a record must belong to Harness (session_mismatch
	// otherwise). They are not stored: the takeaway file has no per-session
	// vote list (spec S2 §11.4), so one session can vote more than once and
	// the surface must bound votes per session.
	SessionID string
	Harness   string
}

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
	projectID, err := a.takeawayFeedbackProject(ctx, opts)
	if err != nil {
		return TakeawayFeedbackResult{}, err
	}
	id := strings.TrimSpace(opts.ID)
	if !domain.IsTakeawayID(id) {
		return TakeawayFeedbackResult{}, &domain.TakeawayError{Code: domain.TakeawayCodeInvalidID,
			Field: "takeaway.id", Message: "is not a takeaway id"}
	}
	current, err := store.GetTakeaway(ctx, projectID, id)
	if err == nil {
		if err := a.checkFeedbackSession(ctx, current.ProjectID, opts); err != nil {
			return TakeawayFeedbackResult{}, err
		}
	}
	for attempt := 0; err == nil; attempt++ {
		var stored domain.Takeaway
		stored, err = store.MutateTakeaway(ctx, current.ProjectID, current.ID, current.UpdatedAt,
			func(t *domain.Takeaway) error { return addTakeawayVote(t, opts.Helpful) })
		if stored.ID != "" {
			return TakeawayFeedbackResult{ID: stored.ID, ProjectID: stored.ProjectID, Helpful: stored.Helpful}, err
		}
		var conflict *domain.RevisionConflictError
		if !errors.As(err, &conflict) || attempt+1 >= takeawayCASAttempts {
			break
		}
		current, err = store.GetTakeaway(ctx, current.ProjectID, current.ID)
	}
	return TakeawayFeedbackResult{}, fmt.Errorf("takeaway feedback %s: %w", id, err)
}

// takeawayFeedbackProject validates the voter and resolves the optional
// project selector to a project id.
func (a *App) takeawayFeedbackProject(ctx context.Context, opts TakeawayFeedbackOptions) (string, error) {
	if session := strings.TrimSpace(opts.SessionID); session != "" && !validNativeID(session) {
		return "", domain.NewValidationError("feedback.session", "must be valid UTF-8 without control characters")
	}
	if harness := strings.TrimSpace(opts.Harness); harness != "" {
		if _, ok := SessionHarnessSlug(harness); !ok {
			return "", domain.NewValidationError("feedback.harness", "is not a harness name")
		}
	}
	selector := strings.TrimSpace(opts.ProjectID)
	if selector == "" || selector == "auto" {
		return "", nil
	}
	project, err := a.explicitIdeaProject(ctx, selector)
	if err != nil {
		return "", err
	}
	return project.ID, nil
}

// checkFeedbackSession binds the voting session to the harness when the id
// names a session record (the rule of SubmitReflection). A harness id cannot
// name another harness's record, and an id without a record is accepted.
func (a *App) checkFeedbackSession(ctx context.Context, projectID string, opts TakeawayFeedbackOptions) error {
	sessionID := strings.TrimSpace(opts.SessionID)
	if !domain.IsSessionID(sessionID) {
		return nil
	}
	sessions, err := a.sessionStore()
	if err != nil {
		return nil // server mode has no session records to bind to
	}
	session, err := sessions.GetSession(ctx, projectID, sessionID)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("takeaway feedback: read session %s: %w", sessionID, err)
	}
	if session.Harness != reflectHarness(opts.Harness) {
		return reflectCallError(ReflectCodeSessionMismatch, "feedback.session",
			"belongs to another harness than the one given")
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
