package serverstore

import (
	"context"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
	"github.com/levapveeskela/lv24-brain/internal/adapters/postgres"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Machine registry passthroughs (S4 §6.1, migration 0014). The PostgreSQL
// store owns the transactions; this adapter only converts token records and
// revision conflicts.

// EnrollMachine registers or refreshes a machine and stores its bound token.
func (s *Store) EnrollMachine(ctx context.Context, machine domain.EnrolledMachine, token httpapi.APITokenRecord, now time.Time) (domain.EnrolledMachine, httpapi.APITokenRecord, bool, error) {
	enrolled, stored, reactivated, err := s.pg.EnrollMachine(ctx, machine, fromHTTPAPIToken(token), now)
	if err != nil {
		return domain.EnrolledMachine{}, httpapi.APITokenRecord{}, false, mapError(err)
	}
	return enrolled, toHTTPAPIToken(stored), reactivated, nil
}

// GetMachine loads one machine.
func (s *Store) GetMachine(ctx context.Context, id string) (domain.EnrolledMachine, error) {
	machine, err := s.pg.GetMachine(ctx, id)
	return machine, mapError(err)
}

// ListMachines returns machines newest-seen first.
func (s *Store) ListMachines(ctx context.Context, filter httpapi.MachineFilter) ([]domain.EnrolledMachine, error) {
	machines, err := s.pg.ListMachines(ctx, postgres.MachineFilter{UserID: filter.UserID, Limit: filter.Limit, Offset: filter.Offset})
	return machines, mapError(err)
}

// RenameMachine changes the display name.
func (s *Store) RenameMachine(ctx context.Context, id, name string, expected int64) (domain.EnrolledMachine, error) {
	machine, err := s.pg.RenameMachine(ctx, id, name, expected)
	return machine, mapError(err)
}

// RevokeMachine revokes the machine and its tokens in one transaction.
func (s *Store) RevokeMachine(ctx context.Context, id string, expected, ownerRevision int64, revokedBy string, now time.Time) (domain.EnrolledMachine, int, error) {
	machine, count, err := s.pg.RevokeMachine(ctx, id, expected, ownerRevision, revokedBy, now)
	return machine, count, mapError(err)
}

// TouchMachine records last_seen and the engine version of an active machine.
func (s *Store) TouchMachine(ctx context.Context, id, engineVersion string, now time.Time) error {
	return mapError(s.pg.TouchMachine(ctx, id, engineVersion, now))
}
