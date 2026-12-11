package ports

import (
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// WorkSessionShare is one visibility change of a work session through the
// share route (S4 §5): the session moves between private and project, never
// org.
type WorkSessionShare struct {
	ID         string
	Visibility domain.Visibility
	// ExpectedUpdatedAt, when non-zero, must equal the stored updated_at
	// (compare-and-swap); otherwise ErrSessionStale.
	ExpectedUpdatedAt time.Time
	// Now is the server clock; a change moves updated_at like a PUT does.
	Now time.Time
}

// PlanWorkSessionShare decides what a share writes. Both stores call it
// inside their transaction. changed is false when the session already has
// the visibility (nothing is written).
func PlanWorkSessionShare(stored WorkSession, share WorkSessionShare) (result WorkSession, changed bool, err error) {
	if share.Visibility != domain.VisibilityPrivate && share.Visibility != domain.VisibilityProject {
		return WorkSession{}, false, domain.NewValidationError("visibility", "a session is private or project, never org")
	}
	if !share.ExpectedUpdatedAt.IsZero() && !share.ExpectedUpdatedAt.Equal(stored.UpdatedAt) {
		return WorkSession{}, false, ErrSessionStale
	}
	if stored.Visibility == share.Visibility {
		return stored, false, nil
	}
	next := stored
	next.Visibility = share.Visibility
	next.UpdatedAt = nextSessionUpdate(stored.UpdatedAt, share.Now)
	return next, true, nil
}
