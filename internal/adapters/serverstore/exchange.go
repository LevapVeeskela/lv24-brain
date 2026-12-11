package serverstore

import (
	"context"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// CreateStateIfAbsent writes project state only when the project has none
// (LvEF import, S4 §10).
func (s *Store) CreateStateIfAbsent(ctx context.Context, state domain.State) (httpapi.StateRecord, domain.SyncRevision, error) {
	record, revision, err := s.pg.CreateStateIfAbsent(ctx, state)
	if err != nil {
		return httpapi.StateRecord{}, domain.SyncRevision{}, mapError(err)
	}
	return toStateRecord(record), revision, nil
}
