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

// feedback votes with explicit options; an empty project or machine is the
// fixture's.
func (f *reflectFixture) feedback(opts TakeawayFeedbackOptions) (TakeawayFeedbackResult, error) {
	if opts.ProjectID == "" {
		opts.ProjectID = "demo"
	}
	if opts.Machine == nil {
		opts.Machine = reflectMachineOf
	}
	return f.app.TakeawayFeedback(context.Background(), opts)
}

func TestTakeawayFeedbackCountsUpAndDown(t *testing.T) {
	// Arrange
	f, id := newFeedbackFixture(t)
	// Act
	_, errUp := f.feedback(TakeawayFeedbackOptions{ID: id, Helpful: true, SessionID: "n2", Harness: "claude"})
	_, errUp2 := f.feedback(TakeawayFeedbackOptions{ProjectID: "demo", ID: id, Helpful: true})
	result, errDown := f.feedback(TakeawayFeedbackOptions{ID: id, Helpful: false})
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
	result, err := f.feedback(TakeawayFeedbackOptions{ID: id, Helpful: false})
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
	_, err := f.feedback(TakeawayFeedbackOptions{ID: id, Helpful: true})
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
		_, err := f.feedback(TakeawayFeedbackOptions{ID: id, Helpful: true})
		// Assert
		if code, ok := domain.TakeawayErrorCodeOf(err); !ok || code != domain.TakeawayCodeClosed {
			t.Errorf("%v: err = %v, want code closed", statuses, err)
		}
	}
}

func TestTakeawayFeedbackValidatesInput(t *testing.T) {
	f, id := newFeedbackFixture(t)
	_, err := f.feedback(TakeawayFeedbackOptions{ID: "not-a-takeaway"})
	if code, _ := domain.TakeawayErrorCodeOf(err); code != domain.TakeawayCodeInvalidID {
		t.Errorf("err = %v, want invalid_id", err)
	}
	for name, opts := range map[string]TakeawayFeedbackOptions{
		"bad harness":  {ID: id, SessionID: "voter", Harness: "!!!"},
		"auto project": {ReflectionSessionRef: ReflectionSessionRef{ProjectID: "auto"}, ID: id},
	} {
		if _, err := f.feedback(opts); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: err = %v, want a validation error", name, err)
		}
	}
}

func TestTakeawayFeedbackSessionBinding(t *testing.T) {
	// Arrange
	f, id := newFeedbackFixture(t)
	claude := f.session(t, "voter", reflectClock)
	// Act
	_, mismatch := f.feedback(TakeawayFeedbackOptions{ID: id, Helpful: true, SessionID: claude, Harness: "codex"})
	result, match := f.feedback(TakeawayFeedbackOptions{ID: id, Helpful: true, SessionID: claude, Harness: "claude"})
	_, native := f.feedback(TakeawayFeedbackOptions{ID: id, Helpful: true, SessionID: "voter", Harness: "claude"})
	// The claude session's own id under codex names no codex record: accepted.
	_, otherHarness := f.feedback(TakeawayFeedbackOptions{ID: id, Helpful: true, SessionID: "voter", Harness: "codex"})
	// Assert
	if reflectCallCode(mismatch) != ReflectCodeSessionMismatch {
		t.Fatalf("err = %v, want session_mismatch", mismatch)
	}
	if match != nil || result.Helpful.Up != 1 || native != nil || otherHarness != nil {
		t.Fatalf("votes = %+v, %v, %v, %v", result, match, native, otherHarness)
	}
	if got := f.get(t, id).Helpful.Up; got != 3 {
		t.Errorf("helpful.up = %d, want 3", got)
	}
}

func TestTakeawayFeedbackProjectAndGlobal(t *testing.T) {
	// Arrange
	f := newReflectFixture(t, nil)
	f.session(t, "n1", reflectClock)
	global := f.item(domain.TakeawayNegative, pgTrigger, pgAdvice)
	global.Scope = domain.TakeawayScopeGlobal
	result := f.submit(t, "n1", global)
	ctx := context.Background()
	if err := f.store.PutProject(ctx, domain.Project{ID: "other", Name: "Other",
		Kind: domain.ProjectKindOther, CreatedAt: reflectClock}); err != nil {
		t.Fatal(err)
	}
	other := f.item(domain.TakeawayPositive, "Running the formatter on a checkout with core.autocrlf enabled",
		"Normalise line endings to LF before running gofmt -l")
	other.Evidence = []domain.TakeawayEvidence{{Kind: domain.TakeawayEvidenceCommit, ID: "abc1234"}}
	foreign, err := f.submitErr(ReflectSubmitOptions{ReflectionSessionRef: ReflectionSessionRef{ProjectID: "other",
		SessionID: "x1"}, Takeaways: []TakeawaySubmission{other}})
	if err != nil || len(foreign.Items) != 1 || foreign.Items[0].Status != ReflectItemCreated {
		t.Fatalf("foreign submit = %+v, %v", foreign, err)
	}
	// Act
	vote, globalErr := f.feedback(TakeawayFeedbackOptions{ID: result.Items[0].ID, Helpful: true})
	_, missing := f.feedback(TakeawayFeedbackOptions{ID: foreign.Items[0].ID, Helpful: true})
	// Assert
	if globalErr != nil || vote.ProjectID != "" || vote.Helpful.Up != 1 {
		t.Fatalf("global vote = %+v, %v", vote, globalErr)
	}
	if !errors.Is(missing, domain.ErrNotFound) {
		t.Errorf("err = %v, want not found", missing)
	}
}
