package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// racingTakeawayStore lets another writer change a takeaway right before the
// first n compare-and-swap mutations, so they fail with a revision conflict.
// race is the other writer's change; nil adds one helpful.up vote.
type racingTakeawayStore struct {
	ports.TakeawayStore
	races int
	calls int
	race  func(*domain.Takeaway) error
}

func (s *racingTakeawayStore) MutateTakeaway(ctx context.Context, projectID, id string, expected time.Time,
	mutate func(*domain.Takeaway) error) (domain.Takeaway, error) {
	s.calls++
	if s.races > 0 {
		s.races--
		race := s.race
		if race == nil {
			race = func(t *domain.Takeaway) error { t.Helpful.Up++; return nil }
		}
		if _, err := s.TakeawayStore.MutateTakeaway(ctx, projectID, id, time.Time{}, race); err != nil {
			return domain.Takeaway{}, err
		}
	}
	return s.TakeawayStore.MutateTakeaway(ctx, projectID, id, expected, mutate)
}

func newFeedbackFixture(t *testing.T) (*reflectFixture, string) {
	t.Helper()
	f := newReflectFixture(t, nil)
	f.session(t, "n1", reflectClock)
	result := f.submit(t, "n1", f.item(domain.TakeawayNegative, pgTrigger, pgAdvice))
	return f, result.Items[0].ID
}

func TestTakeawayFeedbackCountsUpAndDown(t *testing.T) {
	// Arrange
	f, id := newFeedbackFixture(t)
	ctx := context.Background()
	// Act
	_, errUp := f.app.TakeawayFeedback(ctx, TakeawayFeedbackOptions{ID: id, Helpful: true, SessionID: "n2", Harness: "claude"})
	_, errUp2 := f.app.TakeawayFeedback(ctx, TakeawayFeedbackOptions{ProjectID: "demo", ID: id, Helpful: true})
	result, errDown := f.app.TakeawayFeedback(ctx, TakeawayFeedbackOptions{ID: id, Helpful: false})
	// Assert
	if errUp != nil || errUp2 != nil || errDown != nil {
		t.Fatalf("errors: %v, %v, %v", errUp, errUp2, errDown)
	}
	if result.Helpful != (domain.TakeawayHelpful{Up: 2, Down: 1}) || result.ProjectID != "demo" {
		t.Fatalf("result = %+v", result)
	}
	if stored := f.get(t, id); stored.Helpful != result.Helpful {
		t.Errorf("stored helpful = %+v", stored.Helpful)
	}
}

func TestTakeawayFeedbackRetriesOnRevisionConflict(t *testing.T) {
	// Arrange
	f, id := newFeedbackFixture(t)
	racing := &racingTakeawayStore{TakeawayStore: f.store, races: 1}
	f.app.deps.Takeaways = racing
	// Act
	result, err := f.app.TakeawayFeedback(context.Background(), TakeawayFeedbackOptions{ID: id, Helpful: false})
	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if racing.calls != 2 || result.Helpful != (domain.TakeawayHelpful{Up: 1, Down: 1}) {
		t.Fatalf("calls = %d, result = %+v", racing.calls, result)
	}
}

func TestTakeawayFeedbackGivesUpAfterBoundedRetries(t *testing.T) {
	f, id := newFeedbackFixture(t)
	racing := &racingTakeawayStore{TakeawayStore: f.store, races: takeawayCASAttempts}
	f.app.deps.Takeaways = racing
	_, err := f.app.TakeawayFeedback(context.Background(), TakeawayFeedbackOptions{ID: id, Helpful: true})
	var conflict *domain.RevisionConflictError
	if !errors.As(err, &conflict) || racing.calls != takeawayCASAttempts {
		t.Fatalf("err = %v after %d calls", err, racing.calls)
	}
}

func TestTakeawayFeedbackRefusesClosedTakeaways(t *testing.T) {
	for _, statuses := range [][]domain.TakeawayStatus{
		{domain.TakeawayRejected},
		{domain.TakeawayAccepted, domain.TakeawayRetired},
	} {
		// Arrange
		f, id := newFeedbackFixture(t)
		setTakeawayStatus(t, f, id, statuses...)
		// Act
		_, err := f.app.TakeawayFeedback(context.Background(), TakeawayFeedbackOptions{ID: id, Helpful: true})
		// Assert
		if code, ok := domain.TakeawayErrorCodeOf(err); !ok || code != domain.TakeawayCodeClosed {
			t.Errorf("%v: err = %v, want code closed", statuses, err)
		}
	}
}

func TestTakeawayFeedbackValidatesInput(t *testing.T) {
	f, _ := newFeedbackFixture(t)
	_, err := f.app.TakeawayFeedback(context.Background(), TakeawayFeedbackOptions{ID: "not-a-takeaway"})
	if code, _ := domain.TakeawayErrorCodeOf(err); code != domain.TakeawayCodeInvalidID {
		t.Errorf("err = %v, want invalid_id", err)
	}
	_, err = f.app.TakeawayFeedback(context.Background(), TakeawayFeedbackOptions{ID: "tk-x", Harness: "!!!"})
	if !errors.Is(err, domain.ErrValidation) {
		t.Errorf("err = %v, want a validation error for the harness", err)
	}
}

func TestTakeawayFeedbackSessionBinding(t *testing.T) {
	// Arrange
	f, id := newFeedbackFixture(t)
	claude := f.session(t, "voter", reflectClock)
	ctx := context.Background()
	// Act
	_, mismatch := f.app.TakeawayFeedback(ctx, TakeawayFeedbackOptions{ID: id, Helpful: true, SessionID: claude, Harness: "codex"})
	result, match := f.app.TakeawayFeedback(ctx, TakeawayFeedbackOptions{ID: id, Helpful: true, SessionID: claude, Harness: "claude"})
	// Assert
	if reflectCallCode(mismatch) != ReflectCodeSessionMismatch {
		t.Fatalf("err = %v, want session_mismatch", mismatch)
	}
	if match != nil || result.Helpful.Up != 1 {
		t.Fatalf("matching vote = %+v, %v", result, match)
	}
}
