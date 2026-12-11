package app

import (
	"context"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// GetTakeaway reads one takeaway for the surfaces (`brain takeaway show`).
// projectSelector is optional: empty looks in every project and in
// global/takeaways; a selector is resolved like the other takeaway use cases.
// An id that is not a takeaway id is refused with invalid_id; without a
// takeaway store, domain.ErrUnsupported.
func (a *App) GetTakeaway(ctx context.Context, projectSelector, id string) (domain.Takeaway, error) {
	store, err := a.takeawayStore()
	if err != nil {
		return domain.Takeaway{}, err
	}
	return a.readTakeaway(ctx, store, projectSelector, id)
}
