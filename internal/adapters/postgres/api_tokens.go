package postgres

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// APITokenRecord is a hashed API token owned by a user. It mirrors the HTTP
// record type without importing the HTTP adapter.
type APITokenRecord struct {
	ID         string
	UserID     string
	Name       string
	Role       domain.Role
	Prefix     string
	TokenHash  string
	CreatedAt  time.Time
	ExpiresAt  *time.Time
	LastUsedAt *time.Time
	RevokedAt  *time.Time
	// Scopes narrows what the token may do (read, write, admin); empty means
	// unscoped, the behaviour of every token minted before scopes existed.
	Scopes []string
	// ProjectIDs restricts the token to these projects; empty means all.
	ProjectIDs []string
	// MachineID binds the token to an enrolled machine (migration 0014);
	// empty for ordinary tokens.
	MachineID string
	// MachineLastSeen is the bound machine's last_seen, filled only by
	// FindAPITokenByHash for the idle-expiry check; nil otherwise.
	MachineLastSeen *time.Time
}

const apiTokenColumns = `id, user_id, name, prefix, token_hash, role, created_at, expires_at, last_used_at, revoked_at, scopes, project_ids, COALESCE(machine_id, '')`

// CreateAPIToken validates and stores a hashed API token. A user id that does
// not exist is reported as domain.ErrNotFound, matching the in-memory adapter
// behavior this replaces.
func (s *Store) CreateAPIToken(ctx context.Context, token APITokenRecord) (APITokenRecord, error) {
	if err := ctx.Err(); err != nil {
		return APITokenRecord{}, err
	}
	token, err := s.prepareAPIToken(token)
	if err != nil {
		return APITokenRecord{}, err
	}
	if _, err := s.GetUser(ctx, token.UserID); err != nil {
		return APITokenRecord{}, err
	}
	return insertAPIToken(ctx, s.pool, token)
}

// prepareAPIToken validates a new token and fills its id and creation time.
func (s *Store) prepareAPIToken(token APITokenRecord) (APITokenRecord, error) {
	if strings.TrimSpace(token.UserID) == "" {
		return APITokenRecord{}, domain.NewValidationError("token.userId", "is required")
	}
	if strings.TrimSpace(token.Name) == "" {
		return APITokenRecord{}, domain.NewValidationError("token.name", "is required")
	}
	if !token.Role.Valid() {
		return APITokenRecord{}, domain.NewValidationError("token.role", "unknown role")
	}
	if token.TokenHash == "" {
		return APITokenRecord{}, domain.NewValidationError("token.hash", "is required")
	}
	if token.ID == "" {
		id, err := newID("token")
		if err != nil {
			return APITokenRecord{}, err
		}
		token.ID = id
	}
	if token.CreatedAt.IsZero() {
		token.CreatedAt = s.nowUTC()
	}
	return token, nil
}

// insertAPIToken writes a prepared token through q (the pool or a
// transaction). An empty MachineID stores NULL.
func insertAPIToken(ctx context.Context, q dbQuerier, token APITokenRecord) (APITokenRecord, error) {
	var machineID *string
	if token.MachineID != "" {
		machineID = &token.MachineID
	}
	record, err := scanAPIToken(q.QueryRow(ctx, `
		INSERT INTO api_tokens (id, user_id, name, prefix, token_hash, role, created_at, expires_at, scopes, project_ids, machine_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		RETURNING `+apiTokenColumns,
		token.ID, token.UserID, token.Name, token.Prefix, token.TokenHash, string(token.Role), token.CreatedAt,
		databaseTimePtr(token.ExpiresAt), nonNilStrings(token.Scopes), nonNilStrings(token.ProjectIDs), machineID,
	))
	if err != nil {
		return APITokenRecord{}, mapPgError("insert api token", err)
	}
	return record, nil
}

// GetAPIToken loads one API token record by id.
func (s *Store) GetAPIToken(ctx context.Context, id string) (APITokenRecord, error) {
	if err := ctx.Err(); err != nil {
		return APITokenRecord{}, err
	}
	record, err := scanAPIToken(s.pool.QueryRow(ctx,
		`SELECT `+apiTokenColumns+` FROM api_tokens WHERE id = $1`, id))
	if err != nil {
		return APITokenRecord{}, mapPgError("read api token", err)
	}
	return record, nil
}

// ListAPITokens returns tokens for one user, or every token when userID is
// empty, newest first.
func (s *Store) ListAPITokens(ctx context.Context, userID string) ([]APITokenRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var rows pgx.Rows
	var err error
	if strings.TrimSpace(userID) == "" {
		rows, err = s.pool.Query(ctx,
			`SELECT `+apiTokenColumns+` FROM api_tokens ORDER BY created_at DESC, id`)
	} else {
		rows, err = s.pool.Query(ctx,
			`SELECT `+apiTokenColumns+` FROM api_tokens WHERE user_id = $1 ORDER BY created_at DESC, id`, userID)
	}
	if err != nil {
		return nil, mapPgError("list api tokens", err)
	}
	defer rows.Close()

	tokens := make([]APITokenRecord, 0)
	for rows.Next() {
		record, err := scanAPIToken(rows)
		if err != nil {
			return nil, mapPgError("scan api token", err)
		}
		tokens = append(tokens, record)
	}
	if err := rows.Err(); err != nil {
		return nil, mapPgError("list api tokens", err)
	}
	return tokens, nil
}

// RevokeAPIToken marks a token unusable. Repeated revocation is a no-op.
func (s *Store) RevokeAPIToken(ctx context.Context, id string, now time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var revoked string
	err := s.pool.QueryRow(ctx, `
		UPDATE api_tokens SET revoked_at = COALESCE(revoked_at, $2)
		WHERE id = $1
		RETURNING id`, id, databaseTime(now)).Scan(&revoked)
	if err != nil {
		return mapPgError("revoke api token", err)
	}
	return nil
}

// RevokeAPITokenGuarded revokes a token after allow accepted the role of its
// owner (exists false when the owner is gone), in one transaction that locks
// the owner's row first: a role change or a delete of the owner cannot land
// between the check and the revocation. It returns the owner's id.
func (s *Store) RevokeAPITokenGuarded(ctx context.Context, id string, now time.Time, allow func(role domain.Role, exists bool) bool) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	var owner string
	err := s.withTx(ctx, func(tx pgx.Tx) error {
		// The owner of a token never changes, so it is read without a lock;
		// the user row is locked before the token row, the order a user
		// delete takes.
		if err := tx.QueryRow(ctx, `SELECT user_id FROM api_tokens WHERE id = $1`, id).Scan(&owner); err != nil {
			return mapPgError("read api token", err)
		}
		role, exists, err := lockUserRole(ctx, tx, owner)
		if err != nil {
			return err
		}
		if !allow(role, exists) {
			return domain.ErrForbidden
		}
		_, err = tx.Exec(ctx, `UPDATE api_tokens SET revoked_at = COALESCE(revoked_at, $2) WHERE id = $1`, id, databaseTime(now))
		return mapPgError("revoke api token", err)
	})
	if err != nil {
		return "", err
	}
	return owner, nil
}

// FindAPITokenByHash resolves an active token and records its last use. The
// lookup and the last-used update are separate statements: a failure to record
// usage must not reject an otherwise valid token. An absent, revoked or expired
// token (expires_at <= now) is reported as domain.ErrNotFound.
func (s *Store) FindAPITokenByHash(ctx context.Context, hash string, now time.Time) (APITokenRecord, error) {
	if err := ctx.Err(); err != nil {
		return APITokenRecord{}, err
	}
	nowDB := databaseTime(now)
	// The bound machine's last_seen comes in the same statement (a scalar
	// subquery), so the idle-expiry check costs no extra round trip.
	var lastSeen *time.Time
	record, err := scanAPITokenWith(s.pool.QueryRow(ctx,
		`SELECT `+apiTokenColumns+`, (SELECT m.last_seen FROM machines m WHERE m.id = api_tokens.machine_id)
		FROM api_tokens
		WHERE token_hash = $1 AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > $2)`, hash, nowDB), &lastSeen)
	if lastSeen != nil {
		seen := lastSeen.UTC()
		record.MachineLastSeen = &seen
	}
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return APITokenRecord{}, domain.ErrNotFound
		}
		return APITokenRecord{}, mapPgError("find api token", err)
	}
	usedAt := nowDB
	// Best effort: usage telemetry must never turn a valid token into a 401.
	if _, updateErr := s.pool.Exec(ctx,
		`UPDATE api_tokens SET last_used_at = $2 WHERE token_hash = $1 AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > $2)`,
		hash, usedAt); updateErr == nil {
		record.LastUsedAt = &usedAt
	}
	return record, nil
}

func scanAPIToken(row rowScanner) (APITokenRecord, error) {
	return scanAPITokenWith(row)
}

// scanAPITokenWith scans apiTokenColumns followed by extra destinations.
func scanAPITokenWith(row rowScanner, extra ...any) (APITokenRecord, error) {
	var (
		record APITokenRecord
		role   string
	)
	dest := []any{
		&record.ID, &record.UserID, &record.Name, &record.Prefix, &record.TokenHash,
		&role, &record.CreatedAt, &record.ExpiresAt, &record.LastUsedAt, &record.RevokedAt,
		&record.Scopes, &record.ProjectIDs, &record.MachineID,
	}
	err := row.Scan(append(dest, extra...)...)
	if err != nil {
		return APITokenRecord{}, err
	}
	record.Role = domain.Role(role)
	return record, nil
}
