package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

const userColumns = `id, login, display_name, role, auth_source, password_hash, oidc_issuer, oidc_subject, revision, created_at, updated_at, disabled_at`

// UserRecord is the persisted server principal. It carries the password hash
// and OIDC link that are intentionally absent from domain.User. Auth fields
// never appear in JSON output.
type UserRecord struct {
	domain.User
	PasswordHash string    `json:"-"`
	OIDCIssuer   string    `json:"-"`
	OIDCSubject  string    `json:"-"`
	Revision     int64     `json:"revision"`
	CreatedAt    time.Time `json:"createdAt"`
	UpdatedAt    time.Time `json:"updatedAt"`
	// DisabledAt is when the account was disabled; nil while it is enabled
	// (migration 0022).
	DisabledAt *time.Time `json:"disabledAt,omitempty"`
}

// Domain returns the public projection of the user.
func (u UserRecord) Domain() domain.User { return u.User }

// RoleRecord is one row of the roles reference table.
type RoleRecord struct {
	Name        domain.Role `json:"name"`
	Description string      `json:"description,omitempty"`
}

// CreateUser inserts a local or OIDC-linked user. passwordHash is supplied by
// the auth layer (Argon2id) and is stored verbatim; an empty value means the
// account has no local password. An empty role defaults to member and an empty
// auth source defaults to local.
func (s *Store) CreateUser(ctx context.Context, user domain.User, passwordHash string) (UserRecord, domain.SyncRevision, error) {
	user, err := prepareNewUser(user)
	if err != nil {
		return UserRecord{}, domain.SyncRevision{}, err
	}
	var record UserRecord
	err = s.withTx(ctx, func(tx pgx.Tx) error {
		created, err := s.insertUserTx(ctx, tx, user, passwordHash)
		record = created
		return err
	})
	if err != nil {
		return UserRecord{}, domain.SyncRevision{}, err
	}
	return record, RevisionFromValue(record.Revision, record.CreatedAt), nil
}

// prepareNewUser assigns an id when missing and applies the new-user defaults
// and validation.
func prepareNewUser(user domain.User) (domain.User, error) {
	if user.ID == "" {
		id, err := newID("user")
		if err != nil {
			return domain.User{}, err
		}
		user.ID = id
	}
	return normalizeNewUser(user)
}

// insertUserTx inserts a prepared user with its revision and audit row.
func (s *Store) insertUserTx(ctx context.Context, tx pgx.Tx, user domain.User, passwordHash string) (UserRecord, error) {
	at := s.nowUTC()
	actor := ActorFromContext(ctx)
	record := UserRecord{User: user, PasswordHash: passwordHash, CreatedAt: at, UpdatedAt: at}
	revisionID, err := insertRevisionTx(ctx, tx, actor, "user", user.ID, map[string]any{"role": string(user.Role)}, at)
	if err != nil {
		return UserRecord{}, err
	}
	record.Revision = revisionID
	if _, err := tx.Exec(
		ctx,
		`INSERT INTO users
		 (id, login, display_name, role, auth_source, password_hash, oidc_issuer, oidc_subject, revision, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		user.ID, user.Login, user.DisplayName, string(user.Role), user.AuthSource, passwordHash, "", "", revisionID, at, at,
	); err != nil {
		return UserRecord{}, mapPgError("create user", err)
	}
	if err := insertAuditTx(ctx, tx, auditEntry{
		Revision: revisionID, Actor: actor, Action: "user.create",
		EntityKind: "user", EntityID: user.ID,
		Detail: map[string]any{"role": string(user.Role)}, At: at,
	}); err != nil {
		return UserRecord{}, err
	}
	return record, nil
}

// GetUser loads a user by ID.
func (s *Store) GetUser(ctx context.Context, id string) (UserRecord, error) {
	if err := domain.ValidateRequired("user.id", id); err != nil {
		return UserRecord{}, err
	}
	return getUser(ctx, s.pool, id)
}

// GetUserByLogin loads a user by case-insensitive login.
func (s *Store) GetUserByLogin(ctx context.Context, login string) (UserRecord, error) {
	login = strings.TrimSpace(login)
	if err := domain.ValidateRequired("user.login", login); err != nil {
		return UserRecord{}, err
	}
	record, err := scanUser(s.pool.QueryRow(ctx, `SELECT `+userColumns+` FROM users WHERE lower(login) = lower($1)`, login))
	if err != nil {
		return UserRecord{}, mapPgError("get user by login", err)
	}
	return record, nil
}

// GetUserByOIDC loads a user by issuer and subject. Both values are required.
func (s *Store) GetUserByOIDC(ctx context.Context, issuer, subject string) (UserRecord, error) {
	issuer = strings.TrimSpace(issuer)
	subject = strings.TrimSpace(subject)
	if err := ValidateOIDCPair(issuer, subject); err != nil {
		return UserRecord{}, err
	}
	if issuer == "" {
		return UserRecord{}, domain.NewValidationError("user.oidcSubject", "is required")
	}
	record, err := scanUser(s.pool.QueryRow(
		ctx,
		`SELECT `+userColumns+` FROM users WHERE oidc_issuer = $1 AND oidc_subject = $2`,
		issuer, subject,
	))
	if err != nil {
		return UserRecord{}, mapPgError("get user by oidc", err)
	}
	return record, nil
}

// ListUsers returns every user ordered by login.
func (s *Store) ListUsers(ctx context.Context) ([]UserRecord, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+userColumns+` FROM users ORDER BY lower(login), id`)
	if err != nil {
		return nil, mapPgError("list users", err)
	}
	return collectRows(rows, scanUser)
}

// ListRoles returns the role reference rows.
func (s *Store) ListRoles(ctx context.Context) ([]RoleRecord, error) {
	rows, err := s.pool.Query(ctx, `SELECT name, description FROM roles ORDER BY name`)
	if err != nil {
		return nil, mapPgError("list roles", err)
	}
	defer rows.Close()
	var roles []RoleRecord
	for rows.Next() {
		var name, description string
		if err := rows.Scan(&name, &description); err != nil {
			return nil, mapPgError("scan role", err)
		}
		roles = append(roles, RoleRecord{Name: domain.Role(name), Description: description})
	}
	if err := rows.Err(); err != nil {
		return nil, mapPgError("read roles", err)
	}
	return roles, nil
}

// UpdateUser updates display name, role and auth source. The password hash and
// OIDC link are changed through their dedicated methods. expected is the
// caller's last seen revision; zero skips the optimistic check.
func (s *Store) UpdateUser(ctx context.Context, user domain.User, expected int64) (UserRecord, domain.SyncRevision, error) {
	if err := domain.ValidateRequired("user.id", user.ID); err != nil {
		return UserRecord{}, domain.SyncRevision{}, err
	}
	user, err := normalizeUser(user)
	if err != nil {
		return UserRecord{}, domain.SyncRevision{}, err
	}

	at := s.nowUTC()
	actor := ActorFromContext(ctx)
	var record UserRecord
	var revision domain.SyncRevision

	err = s.withTx(ctx, func(tx pgx.Tx) error {
		if err := lockAdminGuard(ctx, tx); err != nil {
			return err
		}
		if err := ensureAdminRemains(ctx, tx, user.ID, user.Role); err != nil {
			return err
		}
		revisionID, err := insertRevisionTx(ctx, tx, actor, "user", user.ID, map[string]any{"role": string(user.Role)}, at)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(
			ctx,
			`UPDATE users
			 SET display_name = $1, role = $2, auth_source = $3, revision = $4, updated_at = $5
			 WHERE id = $6 AND ($7 = 0 OR revision = $7)`,
			user.DisplayName, string(user.Role), user.AuthSource, revisionID, at, user.ID, expected,
		)
		if err != nil {
			return mapPgError("update user", err)
		}
		if tag.RowsAffected() == 0 {
			return revisionConflict(ctx, tx, "users", user.ID, expected)
		}
		updated, err := getUser(ctx, tx, user.ID)
		if err != nil {
			return err
		}
		record = updated
		if err := insertAuditTx(ctx, tx, auditEntry{
			Revision: revisionID, Actor: actor, Action: "user.update",
			EntityKind: "user", EntityID: user.ID,
			Detail: map[string]any{"role": string(user.Role)}, At: at,
		}); err != nil {
			return err
		}
		revision = RevisionFromValue(revisionID, at)
		return nil
	})
	if err != nil {
		return UserRecord{}, domain.SyncRevision{}, err
	}
	return record, revision, nil
}

// UpdateUserRole changes only the role. It loads the current user first and
// then applies UpdateUser with the caller's expected revision.
func (s *Store) UpdateUserRole(ctx context.Context, id string, role domain.Role, expected int64) (UserRecord, domain.SyncRevision, error) {
	if !role.Valid() {
		return UserRecord{}, domain.SyncRevision{}, domain.NewValidationError("user.role", fmt.Sprintf("unknown role %q", role))
	}
	current, err := s.GetUser(ctx, id)
	if err != nil {
		return UserRecord{}, domain.SyncRevision{}, err
	}
	user := current.User
	user.Role = role
	return s.UpdateUser(ctx, user, expected)
}

// UpdateUserPasswordHash replaces or clears the stored password hash. The
// adapter never hashes or inspects the value; the auth layer owns Argon2id.
func (s *Store) UpdateUserPasswordHash(ctx context.Context, id, passwordHash string, expected int64) (domain.SyncRevision, error) {
	if err := domain.ValidateRequired("user.id", id); err != nil {
		return domain.SyncRevision{}, err
	}
	at := s.nowUTC()
	actor := ActorFromContext(ctx)
	var revision domain.SyncRevision

	err := s.withTx(ctx, func(tx pgx.Tx) error {
		revisionID, err := insertRevisionTx(ctx, tx, actor, "user", id, nil, at)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(
			ctx,
			`UPDATE users SET password_hash = $1, revision = $2, updated_at = $3
			 WHERE id = $4 AND ($5 = 0 OR revision = $5)`,
			passwordHash, revisionID, at, id, expected,
		)
		if err != nil {
			return mapPgError("update user password", err)
		}
		if tag.RowsAffected() == 0 {
			return revisionConflict(ctx, tx, "users", id, expected)
		}
		if err := insertAuditTx(ctx, tx, auditEntry{
			Revision: revisionID, Actor: actor, Action: "user.password",
			EntityKind: "user", EntityID: id, At: at,
		}); err != nil {
			return err
		}
		revision = RevisionFromValue(revisionID, at)
		return nil
	})
	if err != nil {
		return domain.SyncRevision{}, err
	}
	return revision, nil
}

// SetUserOIDC links a user to an OIDC issuer/subject pair. Passing empty
// strings clears the link. Subjects are not copied into audit details.
func (s *Store) SetUserOIDC(ctx context.Context, id, issuer, subject string, expected int64) (domain.SyncRevision, error) {
	if err := domain.ValidateRequired("user.id", id); err != nil {
		return domain.SyncRevision{}, err
	}
	issuer = strings.TrimSpace(issuer)
	subject = strings.TrimSpace(subject)
	if err := ValidateOIDCPair(issuer, subject); err != nil {
		return domain.SyncRevision{}, err
	}

	at := s.nowUTC()
	actor := ActorFromContext(ctx)
	var revision domain.SyncRevision

	err := s.withTx(ctx, func(tx pgx.Tx) error {
		revisionID, err := insertRevisionTx(ctx, tx, actor, "user", id, nil, at)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(
			ctx,
			`UPDATE users SET oidc_issuer = $1, oidc_subject = $2, revision = $3, updated_at = $4
			 WHERE id = $5 AND ($6 = 0 OR revision = $6)`,
			issuer, subject, revisionID, at, id, expected,
		)
		if err != nil {
			return mapPgError("set user oidc", err)
		}
		if tag.RowsAffected() == 0 {
			return revisionConflict(ctx, tx, "users", id, expected)
		}
		if err := insertAuditTx(ctx, tx, auditEntry{
			Revision: revisionID, Actor: actor, Action: "user.oidc",
			EntityKind: "user", EntityID: id, At: at,
		}); err != nil {
			return err
		}
		revision = RevisionFromValue(revisionID, at)
		return nil
	})
	if err != nil {
		return domain.SyncRevision{}, err
	}
	return revision, nil
}

// DeleteUser removes a user. Expected revision semantics are the same as for
// updates.
func (s *Store) DeleteUser(ctx context.Context, id string, expected int64) (domain.SyncRevision, error) {
	if err := domain.ValidateRequired("user.id", id); err != nil {
		return domain.SyncRevision{}, err
	}
	at := s.nowUTC()
	actor := ActorFromContext(ctx)
	var revision domain.SyncRevision

	err := s.withTx(ctx, func(tx pgx.Tx) error {
		if err := lockAdminGuard(ctx, tx); err != nil {
			return err
		}
		if err := ensureAdminRemains(ctx, tx, id, ""); err != nil {
			return err
		}
		revisionID, err := insertRevisionTx(ctx, tx, actor, "user", id, nil, at)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM users WHERE id = $1 AND ($2 = 0 OR revision = $2)`, id, expected)
		if err != nil {
			return mapPgError("delete user", err)
		}
		if tag.RowsAffected() == 0 {
			return revisionConflict(ctx, tx, "users", id, expected)
		}
		if err := insertAuditTx(ctx, tx, auditEntry{
			Revision: revisionID, Actor: actor, Action: "user.delete",
			EntityKind: "user", EntityID: id, At: at,
		}); err != nil {
			return err
		}
		revision = RevisionFromValue(revisionID, at)
		return nil
	})
	if err != nil {
		return domain.SyncRevision{}, err
	}
	return revision, nil
}

// adminGuardLockSQL serializes every change that can remove an admin. The
// lock is transaction-scoped; the admin count is read only after it is held,
// and READ COMMITTED gives that read a fresh snapshot, so two concurrent
// demotions or deletions cannot both see another admin still in place.
const adminGuardLockSQL = `SELECT pg_advisory_xact_lock(hashtextextended('users:admin-guard', 0))`

func lockAdminGuard(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, adminGuardLockSQL); err != nil {
		return mapPgError("lock admin guard", err)
	}
	return nil
}

// ensureAdminRemains applies domain.CheckRoleRemoval to changing user id to
// role next ("" for a delete or a disable): it returns
// domain.ErrLastSuperadmin or domain.ErrLastAdmin when the change would leave
// no enabled superadmin or no enabled admin-or-higher account. A disabled
// account does not count as remaining: it cannot sign in. It must run under
// lockAdminGuard. A missing user passes through so the caller's own
// not-found and revision handling still applies.
func ensureAdminRemains(ctx context.Context, tx pgx.Tx, id string, next domain.Role) error {
	var role string
	err := tx.QueryRow(ctx, `SELECT role FROM users WHERE id = $1`, id).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return mapPgError("read user role", err)
	}
	current := domain.Role(role)
	if !current.IsAdmin() {
		return nil
	}
	var admins, superadmins int
	if err := tx.QueryRow(
		ctx,
		`SELECT count(*) FILTER (WHERE role IN ('admin', 'superadmin')),
		        count(*) FILTER (WHERE role = 'superadmin')
		 FROM users WHERE id <> $1 AND disabled_at IS NULL`,
		id,
	).Scan(&admins, &superadmins); err != nil {
		return mapPgError("count other admins", err)
	}
	return domain.CheckRoleRemoval(current, next, admins, superadmins)
}

// BootstrapResult reports the start-up account step.
type BootstrapResult struct {
	// Created is true when the bootstrap account was created as superadmin.
	Created bool
	// Promoted is the admin promoted to superadmin, or nil.
	Promoted *UserRecord
	// SuperadminExisted is true when a superadmin existed before the step.
	SuperadminExisted bool
}

// BootstrapSuperadmin runs the start-up account step in one transaction under
// the admin-guard lock, so concurrent starts decide once: it creates the
// bootstrap account as superadmin when account.Login is set and no user has
// that login, then, if still no superadmin exists, promotes the bootstrap
// account when it is an admin, otherwise the oldest admin (by creation time,
// then id), with a revision and an audit row (user.superadmin_promoted).
// Once a superadmin exists it promotes nobody.
func (s *Store) BootstrapSuperadmin(ctx context.Context, account domain.User, passwordHash string) (BootstrapResult, error) {
	login := strings.TrimSpace(account.Login)
	if login != "" {
		account.Role = domain.RoleSuperadmin
		prepared, err := prepareNewUser(account)
		if err != nil {
			return BootstrapResult{}, err
		}
		account = prepared
	}
	var result BootstrapResult
	err := s.withTx(ctx, func(tx pgx.Tx) error {
		result = BootstrapResult{}
		if err := lockAdminGuard(ctx, tx); err != nil {
			return err
		}
		existed, err := superadminExistsTx(ctx, tx)
		if err != nil {
			return err
		}
		result.SuperadminExisted = existed
		preferred := ""
		if login != "" {
			err := tx.QueryRow(ctx, `SELECT id FROM users WHERE lower(login) = lower($1)`, login).Scan(&preferred)
			switch {
			case errors.Is(err, pgx.ErrNoRows):
				if _, err := s.insertUserTx(ctx, tx, account, passwordHash); err != nil {
					return err
				}
				result.Created = true
				return nil
			case err != nil:
				return mapPgError("find bootstrap account", err)
			}
		}
		if existed {
			return nil
		}
		promoted, err := s.promoteToSuperadminTx(ctx, tx, preferred)
		result.Promoted = promoted
		return err
	})
	if err != nil {
		return BootstrapResult{}, err
	}
	return result, nil
}

// superadminExistsTx reports an enabled superadmin. A disabled one does not
// count, so a hand-edited database whose only superadmin is disabled cannot
// block the bootstrap promotion.
func superadminExistsTx(ctx context.Context, tx pgx.Tx) (bool, error) {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE role = 'superadmin' AND disabled_at IS NULL)`).Scan(&exists); err != nil {
		return false, mapPgError("check superadmin", err)
	}
	return exists, nil
}

// promoteToSuperadminTx promotes preferred when it is an enabled admin,
// otherwise the oldest enabled admin (S4 §4); nil when there is none. It must run under lockAdminGuard.
func (s *Store) promoteToSuperadminTx(ctx context.Context, tx pgx.Tx, preferred string) (*UserRecord, error) {
	var id string
	err := tx.QueryRow(
		ctx,
		`SELECT id FROM users WHERE role = 'admin' AND disabled_at IS NULL
		 ORDER BY (id = $1) DESC, created_at, id LIMIT 1`,
		preferred,
	).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, mapPgError("find admin to promote", err)
	}
	at := s.nowUTC()
	actor := ActorFromContext(ctx)
	detail := map[string]any{"role": string(domain.RoleSuperadmin), "from": string(domain.RoleAdmin)}
	revisionID, err := insertRevisionTx(ctx, tx, actor, "user", id, detail, at)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(
		ctx,
		`UPDATE users SET role = 'superadmin', revision = $1, updated_at = $2 WHERE id = $3`,
		revisionID, at, id,
	); err != nil {
		return nil, mapPgError("promote superadmin", err)
	}
	if err := insertAuditTx(ctx, tx, auditEntry{
		Revision: revisionID, Actor: actor, Action: domain.AuditSuperadminPromoted,
		EntityKind: "user", EntityID: id, Detail: detail, At: at,
	}); err != nil {
		return nil, err
	}
	updated, err := getUser(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	return &updated, nil
}

// ValidateOIDCPair checks that issuer and subject are either both empty or both
// set.
func ValidateOIDCPair(issuer, subject string) error {
	issuer = strings.TrimSpace(issuer)
	subject = strings.TrimSpace(subject)
	switch {
	case issuer == "" && subject == "":
		return nil
	case issuer == "":
		return domain.NewValidationError("user.oidcIssuer", "is required when a subject is set")
	case subject == "":
		return domain.NewValidationError("user.oidcSubject", "is required when an issuer is set")
	default:
		return nil
	}
}

func normalizeNewUser(user domain.User) (domain.User, error) {
	if user.Role == "" {
		user.Role = domain.RoleMember
	}
	if strings.TrimSpace(user.AuthSource) == "" {
		user.AuthSource = "local"
	}
	return normalizeUser(user)
}

func normalizeUser(user domain.User) (domain.User, error) {
	user.Login = strings.TrimSpace(user.Login)
	user.AuthSource = strings.TrimSpace(user.AuthSource)
	if user.Role == "" {
		return domain.User{}, domain.NewValidationError("user.role", "is required")
	}
	if user.AuthSource == "" {
		return domain.User{}, domain.NewValidationError("user.authSource", "is required")
	}
	if err := user.Validate(); err != nil {
		return domain.User{}, err
	}
	return user, nil
}

func getUser(ctx context.Context, q dbQuerier, id string) (UserRecord, error) {
	record, err := scanUser(q.QueryRow(ctx, `SELECT `+userColumns+` FROM users WHERE id = $1`, id))
	if err != nil {
		return UserRecord{}, mapPgError("get user", err)
	}
	return record, nil
}

func scanUser(row rowScanner) (UserRecord, error) {
	var record UserRecord
	var role string
	if err := row.Scan(
		&record.ID, &record.Login, &record.DisplayName, &role, &record.AuthSource,
		&record.PasswordHash, &record.OIDCIssuer, &record.OIDCSubject,
		&record.Revision, &record.CreatedAt, &record.UpdatedAt, &record.DisabledAt,
	); err != nil {
		return UserRecord{}, err
	}
	record.Role = domain.Role(role)
	record.CreatedAt = record.CreatedAt.UTC()
	record.UpdatedAt = record.UpdatedAt.UTC()
	if record.DisabledAt != nil {
		at := record.DisabledAt.UTC()
		record.DisabledAt = &at
	}
	return record, nil
}

// UserDisableResult is the outcome of SetUserDisabled.
type UserDisableResult struct {
	User UserRecord
	// Revision is the revision of the change; zero when nothing changed.
	Revision domain.SyncRevision
	// Changed is false when the account already was in the asked state.
	Changed bool
	// SessionsRevoked counts the login families the change ended.
	SessionsRevoked int
}

// SetUserDisabled disables (disabled true) or enables a user in one
// transaction under the admin guard: allow decides on the user's role with
// the row locked (domain.ErrForbidden when refused), expected pins the
// revision (zero skips), and disabling the last enabled admin or superadmin
// is domain.ErrLastAdmin / domain.ErrLastSuperadmin. A change ends every
// login family of the user (both directions: a sign-in that raced a disable
// cannot survive the enable) and writes a revision and a user.disable or
// user.enable audit row. Asking for the current state changes nothing.
func (s *Store) SetUserDisabled(ctx context.Context, id string, disabled bool, expected int64, allow func(role domain.Role, exists bool) bool) (UserDisableResult, error) {
	if err := domain.ValidateRequired("user.id", id); err != nil {
		return UserDisableResult{}, err
	}
	at := s.nowUTC()
	actor := ActorFromContext(ctx)
	var result UserDisableResult
	err := s.withTx(ctx, func(tx pgx.Tx) error {
		result = UserDisableResult{}
		if err := lockAdminGuard(ctx, tx); err != nil {
			return err
		}
		role, exists, err := lockUserRole(ctx, tx, id)
		if err != nil {
			return err
		}
		if !exists {
			return domain.ErrNotFound
		}
		if !allow(role, true) {
			return domain.ErrForbidden
		}
		current, err := getUser(ctx, tx, id)
		if err != nil {
			return err
		}
		if expected != 0 && current.Revision != expected {
			return revisionConflict(ctx, tx, "users", id, expected)
		}
		if (current.DisabledAt != nil) == disabled {
			result.User = current
			return nil
		}
		if disabled {
			if err := ensureAdminRemains(ctx, tx, id, ""); err != nil {
				return err
			}
		}
		action := "user.enable"
		var disabledAt *time.Time
		if disabled {
			action, disabledAt = "user.disable", &at
		}
		revisionID, err := insertRevisionTx(ctx, tx, actor, "user", id, map[string]any{"disabled": disabled}, at)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`UPDATE users SET disabled_at = $1, revision = $2, updated_at = $3 WHERE id = $4`,
			disabledAt, revisionID, at, id); err != nil {
			return mapPgError("set user disabled", err)
		}
		revoked, err := revokeUserSessionsTx(ctx, tx, id, "", at)
		if err != nil {
			return err
		}
		if err := insertAuditTx(ctx, tx, auditEntry{
			Revision: revisionID, Actor: actor, Action: action,
			EntityKind: "user", EntityID: id,
			Detail: map[string]any{"sessions": revoked}, At: at,
		}); err != nil {
			return err
		}
		updated, err := getUser(ctx, tx, id)
		if err != nil {
			return err
		}
		result = UserDisableResult{
			User: updated, Revision: RevisionFromValue(revisionID, at), Changed: true, SessionsRevoked: revoked,
		}
		return nil
	})
	if err != nil {
		return UserDisableResult{}, err
	}
	return result, nil
}
