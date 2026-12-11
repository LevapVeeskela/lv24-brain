package app

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Weekly review limits: an idea is stale after StaleDays without an update
// (default 14, range 1..365). A someday idea is old after a fixed 30 days.
const (
	DefaultIdeaReviewStaleDays = 14
	MinIdeaReviewStaleDays     = 1
	MaxIdeaReviewStaleDays     = 365
	// IdeaReviewSomedayDays is the untouched age of an old someday idea.
	IdeaReviewSomedayDays = 30
)

// IdeaReviewOptions selects the weekly review scope. An empty ProjectID reviews
// every registered project; otherwise the selector resolves like a listing.
// StaleDays 0 means DefaultIdeaReviewStaleDays.
type IdeaReviewOptions struct {
	ProjectID string
	StaleDays int
}

// IdeaReview is the weekly review. Each idea appears only in the first section
// it matches, in this order: Overdue, Stale, Undated, OldSomeday. Done and
// dropped ideas never appear. Problems are the idea files the store skipped.
//
// Order inside a section is stable: Overdue by due instant (oldest first);
// every other section by updated_at (oldest first). Ties break on created_at,
// then id.
type IdeaReview struct {
	StaleDays  int
	Overdue    []domain.Idea
	Stale      []domain.Idea
	Undated    []domain.Idea
	OldSomeday []domain.Idea
	Problems   []ports.RecordProblem
	// The backlog sections (S9) are independent of the four above: an idea
	// may appear in one of those and here. FromAgents are deferred ideas the
	// owner has not accepted; DropCandidates are those of them untouched for
	// IdeaDeferredDropDays. Unconfirmed are done ideas an agent completed;
	// StuckClaims are doing ideas whose claim is stale. Nothing is changed.
	FromAgents     []domain.Idea
	DropCandidates []domain.Idea
	Unconfirmed    []domain.Idea
	StuckClaims    []domain.Idea
}

// ReviewIdeas builds the read-only weekly review. It never changes a status:
// moving an idea out of a section is an explicit snooze, someday, drop or
// reopen by the owner.
func (a *App) ReviewIdeas(ctx context.Context, opts IdeaReviewOptions) (IdeaReview, error) {
	staleDays := opts.StaleDays
	if staleDays == 0 {
		staleDays = DefaultIdeaReviewStaleDays
	}
	if staleDays < MinIdeaReviewStaleDays || staleDays > MaxIdeaReviewStaleDays {
		return IdeaReview{}, domain.NewValidationError("stale_days",
			"must be between 1 and 365")
	}
	project := strings.TrimSpace(opts.ProjectID)
	list, err := a.ListIdeas(ctx, IdeaListOptions{
		ProjectID: project,
		All:       project == "",
		Statuses:  []domain.IdeaStatus{domain.IdeaOpen, domain.IdeaDoing, domain.IdeaSomeday},
	})
	if err != nil {
		return IdeaReview{}, err
	}
	now := a.now()
	review := classifyIdeaReview(list.Ideas, now, staleDays)
	review.Problems = list.Problems
	done, err := a.ListIdeas(ctx, IdeaListOptions{
		ProjectID:    project,
		All:          project == "",
		Statuses:     []domain.IdeaStatus{domain.IdeaDone},
		SkipProblems: true,
	})
	if err != nil {
		return IdeaReview{}, err
	}
	classifyIdeaBacklogReview(&review, list.Ideas, done.Ideas, now)
	return review, nil
}

// classifyIdeaBacklogReview fills the backlog sections, oldest first.
func classifyIdeaBacklogReview(review *IdeaReview, active, done []domain.Idea, now time.Time) {
	review.FromAgents, review.DropCandidates = []domain.Idea{}, []domain.Idea{}
	review.Unconfirmed, review.StuckClaims = []domain.Idea{}, []domain.Idea{}
	dropCutoff := now.Add(-IdeaDeferredDropDays * 24 * time.Hour)
	for _, idea := range active {
		if idea.AwaitingAcceptance() {
			review.FromAgents = append(review.FromAgents, idea)
			if ideaUntouchedSince(idea, dropCutoff) {
				review.DropCandidates = append(review.DropCandidates, idea)
			}
		}
		if claim := idea.LiveClaim(); claim != nil && claim.Stale(now) {
			review.StuckClaims = append(review.StuckClaims, idea)
		}
	}
	for _, idea := range done {
		if idea.AwaitingConfirmation() {
			review.Unconfirmed = append(review.Unconfirmed, idea)
		}
	}
	for _, section := range [][]domain.Idea{review.FromAgents, review.DropCandidates, review.Unconfirmed} {
		sortIdeaReview(section, ideaLastTouched)
	}
	sortIdeaReview(review.StuckClaims, func(idea domain.Idea) time.Time { return idea.Claim.At })
}

// classifyIdeaReview sorts ideas into the exclusive review sections.
func classifyIdeaReview(ideas []domain.Idea, now time.Time, staleDays int) IdeaReview {
	review := IdeaReview{
		StaleDays:  staleDays,
		Overdue:    []domain.Idea{},
		Stale:      []domain.Idea{},
		Undated:    []domain.Idea{},
		OldSomeday: []domain.Idea{},
	}
	staleCutoff := now.Add(-time.Duration(staleDays) * 24 * time.Hour)
	somedayCutoff := now.Add(-IdeaReviewSomedayDays * 24 * time.Hour)
	for _, idea := range ideas {
		switch idea.Status {
		case domain.IdeaOpen, domain.IdeaDoing:
			switch {
			case domain.IdeaDueStateAt(idea, now, time.Local) == domain.IdeaDueOverdue:
				review.Overdue = append(review.Overdue, idea)
			case ideaUntouchedSince(idea, staleCutoff):
				review.Stale = append(review.Stale, idea)
			case !ideaHasDue(idea):
				review.Undated = append(review.Undated, idea)
			}
		case domain.IdeaSomeday:
			if ideaUntouchedSince(idea, somedayCutoff) {
				review.OldSomeday = append(review.OldSomeday, idea)
			}
		}
	}
	sortIdeaReview(review.Overdue, func(idea domain.Idea) time.Time {
		due, _ := domain.IdeaDueInstant(idea, time.Local)
		return due
	})
	for _, section := range [][]domain.Idea{review.Stale, review.Undated, review.OldSomeday} {
		sortIdeaReview(section, ideaLastTouched)
	}
	return review
}

// ideaLastTouched is updated_at, falling back to created_at when a record has
// no revision stamp.
func ideaLastTouched(idea domain.Idea) time.Time {
	if !idea.UpdatedAt.IsZero() {
		return idea.UpdatedAt
	}
	return idea.CreatedAt
}

// ideaUntouchedSince reports whether the idea was last touched at or before
// cutoff. An idea with no timestamps at all is never reported: its age is
// unknown, and the review does not guess.
func ideaUntouchedSince(idea domain.Idea, cutoff time.Time) bool {
	touched := ideaLastTouched(idea)
	return !touched.IsZero() && !touched.After(cutoff)
}

// ideaHasDue reports whether the idea carries any due value.
func ideaHasDue(idea domain.Idea) bool {
	return (idea.DueAt != nil && !idea.DueAt.IsZero()) || idea.DueDate != ""
}

// sortIdeaReview orders one section by key (oldest first), then created_at,
// then id, so the order never depends on the store's listing order.
func sortIdeaReview(ideas []domain.Idea, key func(domain.Idea) time.Time) {
	sort.SliceStable(ideas, func(i, j int) bool {
		left, right := ideas[i], ideas[j]
		if leftKey, rightKey := key(left), key(right); !leftKey.Equal(rightKey) {
			return leftKey.Before(rightKey)
		}
		if !left.CreatedAt.Equal(right.CreatedAt) {
			return left.CreatedAt.Before(right.CreatedAt)
		}
		return left.ID < right.ID
	})
}
