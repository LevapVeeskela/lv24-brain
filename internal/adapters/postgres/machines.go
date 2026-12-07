package postgres

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Machine registry (S4 §6.1, migration 0014). Machine revisions are a
// per-row counter, not the global revision trail: machines are credentials,
// not knowledge, and never reach the event stream.

const machineColumns = `id, user_id, name, os, arch, engine_version, status, revoked_by, first_seen, last_seen, revision`

// MachineFilter narrows ListMachines. An empty UserID lists every machine.
type MachineFilter struct {
	UserID string
	Limit  int
	Offset int
}

// EnrollMachine registers machine for machine.UserID, or refreshes it when
// the same user enrolls it again, and stores token bound to it, in one
// transaction. A machine id enrolled by another user is
// domain.ErrMachineOwned. A re-enrolment keeps the machine's name, updates
// platform, engine version and last_seen, revokes the tokens bound to the
// machine before (one live credential per machine), and reactivates a
// machine its owner revoked (reactivated is then true). A machine revoked by
// someone else is domain.ErrMachineRevoked.
func (s *Store) EnrollMachine(ctx context.Context, machine domain.EnrolledMachine, token APITokenRecord, now time.Time) (domain.EnrolledMachine, APITokenRecord, bool, error) {
	if err := machine.ValidateEnrolment(); err != nil {
		return domain.EnrolledMachine{}, APITokenRecord{}, false, err
	}
	if token.UserID != machine.UserID {
		return domain.EnrolledMachine{}, APITokenRecord{}, false, domain.NewValidationError("token.userId", "must be the machine owner")
	}
	token, err := s.prepareAPIToken(token)
	if err != nil {
		return domain.EnrolledMachine{}, APITokenRecord{}, false, err
	}
	at := databaseTime(now)
	var (
		enrolled    domain.EnrolledMachine
		stored      APITokenRecord
		reactivated bool
	)
	err = s.withTx(ctx, func(tx pgx.Tx) error {
		if _, err := getUser(ctx, tx, machine.UserID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
			INSERT INTO machines (id, user_id, name, os, arch, engine_version, status, revision, first_seen, last_seen)
			VALUES ($1, $2, $3, $4, $5, $6, 'active', 1, $7, $7)
			ON CONFLICT (id) DO NOTHING`,
			machine.ID, machine.UserID, machine.Name, machine.OS, machine.Arch, machine.EngineVersion, at)
		if err != nil {
			return mapPgError("insert machine", err)
		}
		current, err := scanMachine(tx.QueryRow(ctx, `SELECT `+machineColumns+` FROM machines WHERE id = $1 FOR UPDATE`, machine.ID))
		if err != nil {
			return mapPgError("lock machine", err)
		}
		if current.UserID != machine.UserID {
			return domain.ErrMachineOwned
		}
		if tag.RowsAffected() == 0 {
			if current.Status == domain.MachineRevoked && current.RevokedBy != "" && current.RevokedBy != machine.UserID {
				return domain.ErrMachineRevoked
			}
			reactivated = current.Status == domain.MachineRevoked
			current, err = scanMachine(tx.QueryRow(ctx, `
				UPDATE machines
				SET os = $2, arch = $3,
				    engine_version = CASE WHEN $4 <> '' THEN $4 ELSE engine_version END,
				    status = 'active', revoked_by = '', last_seen = $5, revision = revision + 1
				WHERE id = $1
				RETURNING `+machineColumns,
				machine.ID, machine.OS, machine.Arch, machine.EngineVersion, at))
			if err != nil {
				return mapPgError("refresh machine", err)
			}
			if _, err := tx.Exec(ctx,
				`UPDATE api_tokens SET revoked_at = $2 WHERE machine_id = $1 AND revoked_at IS NULL`,
				current.ID, at); err != nil {
				return mapPgError("revoke previous machine tokens", err)
			}
		}
		enrolled = current
		token.MachineID = current.ID
		stored, err = insertAPIToken(ctx, tx, token)
		return err
	})
	if err != nil {
		return domain.EnrolledMachine{}, APITokenRecord{}, false, err
	}
	return enrolled, stored, reactivated, nil
}

// GetMachine loads one machine.
func (s *Store) GetMachine(ctx context.Context, id string) (domain.EnrolledMachine, error) {
	if err := ctx.Err(); err != nil {
		return domain.EnrolledMachine{}, err
	}
	machine, err := scanMachine(s.pool.QueryRow(ctx, `SELECT `+machineColumns+` FROM machines WHERE id = $1`, id))
	if err != nil {
		return domain.EnrolledMachine{}, mapPgError("read machine", err)
	}
	return machine, nil
}

// ListMachines returns machines newest-seen first.
func (s *Store) ListMachines(ctx context.Context, filter MachineFilter) ([]domain.EnrolledMachine, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	limit, offset := clampLimit(filter.Limit), max(filter.Offset, 0)
	rows, err := s.pool.Query(ctx, `
		SELECT `+machineColumns+` FROM machines
		WHERE ($1 = '' OR user_id = $1)
		ORDER BY last_seen DESC, id
		LIMIT $2 OFFSET $3`, strings.TrimSpace(filter.UserID), limit, offset)
	if err != nil {
		return nil, mapPgError("list machines", err)
	}
	defer rows.Close()
	machines := make([]domain.EnrolledMachine, 0)
	for rows.Next() {
		machine, err := scanMachine(rows)
		if err != nil {
			return nil, mapPgError("scan machine", err)
		}
		machines = append(machines, machine)
	}
	if err := rows.Err(); err != nil {
		return nil, mapPgError("list machines", err)
	}
	return machines, nil
}

// RenameMachine changes the display name; expected zero skips the check.
func (s *Store) RenameMachine(ctx context.Context, id, name string, expected int64) (domain.EnrolledMachine, error) {
	name = strings.TrimSpace(name)
	if err := domain.ValidateMachineName(name); err != nil {
		return domain.EnrolledMachine{}, err
	}
	var updated domain.EnrolledMachine
	err := s.withTx(ctx, func(tx pgx.Tx) error {
		current, err := lockMachine(ctx, tx, id, expected)
		if err != nil {
			return err
		}
		updated, err = scanMachine(tx.QueryRow(ctx, `
			UPDATE machines SET name = $2, revision = revision + 1 WHERE id = $1
			RETURNING `+machineColumns, current.ID, name))
		return mapPgError("rename machine", err)
	})
	if err != nil {
		return domain.EnrolledMachine{}, err
	}
	return updated, nil
}

// RevokeMachine marks the machine revoked by revokedBy and revokes every
// token bound to it in the same transaction, returning how many tokens it
// revoked.
// ownerRevision, when positive, must equal the owner's account revision; the
// owner row is share-locked so a concurrent role change waits for this
// transaction or makes it fail with a conflict.
func (s *Store) RevokeMachine(ctx context.Context, id string, expected, ownerRevision int64, revokedBy string, now time.Time) (domain.EnrolledMachine, int, error) {
	var (
		revoked domain.EnrolledMachine
		count   int
	)
	err := s.withTx(ctx, func(tx pgx.Tx) error {
		current, err := lockMachine(ctx, tx, id, expected)
		if err != nil {
			return err
		}
		if ownerRevision > 0 {
			var revision int64
			if err := tx.QueryRow(ctx, `SELECT revision FROM users WHERE id = $1 FOR SHARE`, current.UserID).Scan(&revision); err != nil {
				return mapPgError("lock machine owner", err)
			}
			if revision != ownerRevision {
				return &RevisionConflictError{Entity: "user", ID: current.UserID, Expected: ownerRevision, Current: revision}
			}
		}
		revoked = current
		if current.Status != domain.MachineRevoked {
			revoked, err = scanMachine(tx.QueryRow(ctx, `
				UPDATE machines SET status = 'revoked', revoked_by = $2, revision = revision + 1 WHERE id = $1
				RETURNING `+machineColumns, current.ID, revokedBy))
			if err != nil {
				return mapPgError("revoke machine", err)
			}
		}
		tag, err := tx.Exec(ctx,
			`UPDATE api_tokens SET revoked_at = $2 WHERE machine_id = $1 AND revoked_at IS NULL`,
			current.ID, databaseTime(now))
		if err != nil {
			return mapPgError("revoke machine tokens", err)
		}
		count = int(tag.RowsAffected())
		return nil
	})
	if err != nil {
		return domain.EnrolledMachine{}, 0, err
	}
	return revoked, count, nil
}

// TouchMachine records last_seen and, when non-empty, the engine version of
// an active machine, unless last_seen is already within
// domain.MachineSeenInterval of now. It writes at most one row.
func (s *Store) TouchMachine(ctx context.Context, id, engineVersion string, now time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	at := databaseTime(now)
	_, err := s.pool.Exec(ctx, `
		UPDATE machines
		SET last_seen = $2, engine_version = CASE WHEN $3 <> '' THEN $3 ELSE engine_version END
		WHERE id = $1 AND status = 'active' AND last_seen <= $4`,
		id, at, engineVersion, at.Add(-domain.MachineSeenInterval))
	return mapPgError("touch machine", err)
}

// lockMachine locks one machine row and applies the optimistic check.
func lockMachine(ctx context.Context, tx pgx.Tx, id string, expected int64) (domain.EnrolledMachine, error) {
	current, err := scanMachine(tx.QueryRow(ctx, `SELECT `+machineColumns+` FROM machines WHERE id = $1 FOR UPDATE`, id))
	if err != nil {
		return domain.EnrolledMachine{}, mapPgError("lock machine", err)
	}
	if expected > 0 && current.Revision != expected {
		return domain.EnrolledMachine{}, &RevisionConflictError{Entity: "machine", ID: id, Expected: expected, Current: current.Revision}
	}
	return current, nil
}

func scanMachine(row rowScanner) (domain.EnrolledMachine, error) {
	var (
		machine domain.EnrolledMachine
		status  string
	)
	err := row.Scan(&machine.ID, &machine.UserID, &machine.Name, &machine.OS, &machine.Arch,
		&machine.EngineVersion, &status, &machine.RevokedBy, &machine.FirstSeen, &machine.LastSeen, &machine.Revision)
	if err != nil {
		return domain.EnrolledMachine{}, err
	}
	machine.Status = domain.MachineStatus(status)
	machine.FirstSeen = machine.FirstSeen.UTC()
	machine.LastSeen = machine.LastSeen.UTC()
	return machine, nil
}
