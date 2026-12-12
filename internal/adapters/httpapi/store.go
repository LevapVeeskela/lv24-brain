package httpapi

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// ListOptions narrows a project-scoped knowledge listing.
type ListOptions struct {
	ProjectID string
	// CreatedBy keeps only the records this user created; "" keeps all.
	CreatedBy string
	// ExcludeQuarantined drops records whose provenance is quarantined
	// (domain.Provenance.Quarantined) before LIMIT and OFFSET, so a page
	// holds only rows the caller gets.
	ExcludeQuarantined bool
	Limit              int
	Offset             int
}

// RevisionFilter narrows the server revision trail.
type RevisionFilter struct {
	AfterID    int64
	EntityKind string
	EntityID   string
	Ascending  bool
	// SkipAccess: the caller reads every record and needs neither the org
	// rule nor revision owners, so the store may skip resolving them. Ignored
	// when the reader of ctx filters private records.
	SkipAccess bool
	Limit      int
	Offset     int
}

// RevisionRecord is one row of the global server revision trail.
type RevisionRecord struct {
	ID         int64           `json:"id"`
	Kind       domain.SyncKind `json:"kind"`
	Actor      string          `json:"actor,omitempty"`
	EntityKind string          `json:"entityKind,omitempty"`
	EntityID   string          `json:"entityId,omitempty"`
	Action     string          `json:"action,omitempty"`
	Detail     map[string]any  `json:"detail,omitempty"`
	CreatedAt  time.Time       `json:"createdAt"`
	// Visibility is the effective visibility of the knowledge record the
	// revision belongs to, resolved by the store ("" for other entities). It
	// lets the org rule bypass the project ACL; it is never serialized.
	Visibility domain.Visibility `json:"-"`
	// Owner is the owner that Visibility was judged with ("" when unknown);
	// the private-read audit hook needs it. Never serialized.
	Owner string `json:"-"`
}

// UserRecord is the persisted principal. Auth fields never appear in JSON.
type UserRecord struct {
	domain.User
	PasswordHash string    `json:"-"`
	OIDCIssuer   string    `json:"-"`
	OIDCSubject  string    `json:"-"`
	Revision     int64     `json:"revision"`
	CreatedAt    time.Time `json:"createdAt"`
	UpdatedAt    time.Time `json:"updatedAt"`
	// DisabledAt is when the account was disabled; nil (omitted) while it is
	// enabled. A disabled account's credentials all refuse.
	DisabledAt *time.Time `json:"disabledAt,omitempty"`
}

// Disabled reports whether the account is disabled.
func (u UserRecord) Disabled() bool { return u.DisabledAt != nil }

// UserDisableResult is the outcome of Store.SetUserDisabled.
type UserDisableResult struct {
	User UserRecord
	// Revision is the revision of the change; zero when nothing changed.
	Revision domain.SyncRevision
	// Changed is false when the account already was in the asked state.
	Changed bool
	// SessionsRevoked counts the login families the change ended.
	SessionsRevoked int
}

// BootstrapResult reports the start-up account step (BootstrapSuperadmin of
// the memory and PostgreSQL stores).
type BootstrapResult struct {
	// Created is true when the bootstrap account was created as superadmin.
	Created bool
	// Promoted is the admin promoted to superadmin, or nil.
	Promoted *UserRecord
	// SuperadminExisted is true when a superadmin existed before the step.
	SuperadminExisted bool
}

// APITokenRecord is one scoped API token. TokenHash is never serialized.
type APITokenRecord struct {
	ID         string      `json:"id"`
	UserID     string      `json:"userId"`
	Name       string      `json:"name"`
	Role       domain.Role `json:"role"`
	Prefix     string      `json:"prefix"`
	TokenHash  string      `json:"-"`
	CreatedAt  time.Time   `json:"createdAt"`
	ExpiresAt  *time.Time  `json:"expiresAt,omitempty"`
	LastUsedAt *time.Time  `json:"lastUsedAt,omitempty"`
	RevokedAt  *time.Time  `json:"revokedAt,omitempty"`
	// Scopes narrows the token (read, write, admin). Empty means unscoped:
	// the token may do everything its role allows, as before scopes existed.
	Scopes []domain.TokenScope `json:"scopes,omitempty"`
	// ProjectIDs restricts the token to these projects. Empty means all.
	ProjectIDs []string `json:"projectIds,omitempty"`
	// MachineID binds the token to one enrolled machine (S4 §6.1); empty for
	// tokens minted through POST /v1/tokens. Revoking the machine revokes
	// the token, and requests with it keep the machine's last_seen current.
	MachineID string `json:"machineId,omitempty"`
	// MachineLastSeen is the bound machine's last_seen, set only by
	// FindAPITokenByHash for the idle-expiry check. Never serialized.
	MachineLastSeen *time.Time `json:"-"`
}

// MachineFilter narrows a machine listing. An empty UserID lists every
// machine (admins only; the HTTP layer decides).
type MachineFilter struct {
	UserID string
	Limit  int
	Offset int
}

// MachineStore persists enrolled machines (S4 §6.1). Machine revisions are
// per machine and never enter the server revision trail or the event
// stream: machines are credentials, not knowledge.
type MachineStore interface {
	// EnrollMachine registers machine for machine.UserID and stores token
	// bound to it, in one transaction. A machine id enrolled by another user
	// is domain.ErrMachineOwned. Enrolling an existing machine of the same
	// user keeps its name, refreshes its platform, engine version and
	// last_seen and reactivates it when revoked (reactivated is then true).
	EnrollMachine(ctx context.Context, machine domain.EnrolledMachine, token APITokenRecord, now time.Time) (enrolled domain.EnrolledMachine, stored APITokenRecord, reactivated bool, err error)
	GetMachine(ctx context.Context, id string) (domain.EnrolledMachine, error)
	// ListMachines returns machines newest-seen first.
	ListMachines(ctx context.Context, filter MachineFilter) ([]domain.EnrolledMachine, error)
	// RenameMachine changes the display name; expected zero skips the
	// revision check.
	RenameMachine(ctx context.Context, id, name string, expected int64) (domain.EnrolledMachine, error)
	// RevokeMachine marks the machine revoked and revokes every token bound
	// to it in the same transaction, returning how many tokens it revoked.
	// expected pins the machine revision (zero skips). ownerRevision, when
	// positive, pins the owner's account revision: a role change between
	// the caller's authorisation check and this write is a conflict, so an
	// admin cannot revoke a machine of a user promoted meanwhile.
	RevokeMachine(ctx context.Context, id string, expected, ownerRevision int64, revokedBy string, now time.Time) (domain.EnrolledMachine, int, error)
	// TouchMachine records last_seen and, when non-empty, the engine version
	// of an active machine, unless last_seen is already within
	// domain.MachineSeenInterval of now.
	TouchMachine(ctx context.Context, id, engineVersion string, now time.Time) error
}

// ProjectRecord is a project plus its current server revision.
type ProjectRecord struct {
	domain.Project
	Revision int64 `json:"revision"`
	// Restricted is set by the HTTP layer: true when only project members
	// and admins can access the project.
	Restricted bool `json:"restricted,omitempty"`
}

// ProjectAccessRecord is a project's access configuration. An open project
// (Restricted false) has no members and follows global roles.
type ProjectAccessRecord struct {
	ProjectID  string                 `json:"projectId"`
	Restricted bool                   `json:"restricted"`
	Members    []domain.ProjectMember `json:"items"`
}

// ProjectScope limits a search to readable projects. Only (when non-empty)
// keeps hits from these projects; Exclude drops hits from these projects.
// Records with visibility org bypass Only, Exclude and NoProjects (S4 §5)
// but stay inside OrgOnly, the caller's token project allow-list.
type ProjectScope struct {
	Only    []string
	Exclude []string
	// NoProjects means the project ACL admits no project at all (a
	// project-limited token none of whose projects is readable): only org
	// records can match.
	NoProjects bool
	// OrgOnly (when non-empty) keeps org records from these projects only.
	OrgOnly []string
	// CreatedBy (when set) keeps only records this user created, before
	// ranking and the limit (the createdBy search filter). Raw connector
	// items have no creator and never match it.
	CreatedBy string
	// PrivateRead, when set, is called once for every returned hit that is
	// another user's private record (an admin read), with the record owner,
	// so the HTTP layer can pass it to the private-read audit hook. It never
	// receives record content.
	PrivateRead func(kind, id, owner string)
}

// StateRecord is project state plus its current server revision.
type StateRecord struct {
	domain.State
	Revision int64 `json:"revision"`
}

// NoteRecord is a note plus its current server revision.
type NoteRecord struct {
	domain.Note
	Revision int64 `json:"revision"`
	// CreatedBy is the owning user's ID ("" for records created before
	// ownership was tracked; only admins may change those).
	CreatedBy string `json:"createdBy,omitempty"`
	// Visibility is who may read the record (S4 §5): private, project or
	// org. Records written before visibility existed are project.
	Visibility domain.Visibility `json:"visibility,omitempty"`
}

// DecisionRecord is a decision plus its current server revision.
type DecisionRecord struct {
	domain.Decision
	Revision int64 `json:"revision"`
	// CreatedBy is the owning user's ID ("" for records created before
	// ownership was tracked; only admins may change those).
	CreatedBy string `json:"createdBy,omitempty"`
	// Visibility is who may read the record (S4 §5): private, project or
	// org. Records written before visibility existed are project.
	Visibility domain.Visibility `json:"visibility,omitempty"`
}

// AttemptRecord is an attempt plus its current server revision.
type AttemptRecord struct {
	domain.Attempt
	Revision int64 `json:"revision"`
	// CreatedBy is the owning user's ID ("" for records created before
	// ownership was tracked; only admins may change those).
	CreatedBy string `json:"createdBy,omitempty"`
	// Visibility is who may read the record (S4 §5): private, project or
	// org. Records written before visibility existed are project.
	Visibility domain.Visibility `json:"visibility,omitempty"`
}

// HandoffRecord is a handoff plus its server revision.
type HandoffRecord struct {
	domain.Handoff
	Revision int64 `json:"revision"`
	// CreatedBy is the owning user's ID ("" for records created before
	// ownership was tracked; only admins may change those).
	CreatedBy string `json:"createdBy,omitempty"`
	// Visibility is who may read the record (S4 §5): private, project or
	// org. Records written before visibility existed are project.
	Visibility domain.Visibility `json:"visibility,omitempty"`
}

// ConnectorRunRecord is a connector run plus its current server revision.
type ConnectorRunRecord struct {
	domain.ConnectorRun
	Revision int64 `json:"revision"`
}

// ConnectorRunFilter narrows a connector run listing.
type ConnectorRunFilter struct {
	Source string
	Status domain.ConnectorStatus
	Limit  int
	Offset int
}

// ConnectorRunRequest selects one connector run from the HTTP API.
type ConnectorRunRequest struct {
	Name string `json:"name"`
	// ProjectID maps raw items to an existing brain project. Unmapped items
	// remain stored but are excluded from project-scoped server search.
	ProjectID string     `json:"projectId,omitempty"`
	Projects  []string   `json:"projects,omitempty"`
	Since     *time.Time `json:"since,omitempty"`
	Limit     int        `json:"limit,omitempty"`
	// Publish selects the connection's raw-zone policy: "shared" stores items
	// for project members, "local-only" runs without storing items in the
	// shared raw zone. Empty keeps the provider default (a provider whose
	// descriptor defaults to local-only still needs the explicit opt-in).
	Publish string `json:"publish,omitempty"`
	// AllowLocalOnly is the explicit admin opt-in a local-only connection
	// needs in server mode. Without it such a run is refused with 403 and an
	// audit event, because the server has no local-only raw zone.
	AllowLocalOnly bool `json:"allowLocalOnly,omitempty"`
}

// ConnectorRunner executes one connector and persists its run record. The
// returned run is a completed record even when the connector reported a
// failed/partial status; build and persistence errors are returned separately.
type ConnectorRunner interface {
	Run(ctx context.Context, req ConnectorRunRequest) (domain.ConnectorRun, error)
}

// ConflictError reports an optimistic concurrency failure and unwraps to
// domain.ErrConflict.
type ConflictError struct {
	Entity   string
	ID       string
	Expected int64
	Current  int64
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("%s %q: revision conflict: expected %d, current %d", e.Entity, e.ID, e.Expected, e.Current)
}

// Unwrap makes errors.Is(err, domain.ErrConflict) true.
func (e *ConflictError) Unwrap() error { return domain.ErrConflict }

// Store is the persistence contract required by the HTTP API. The in-memory
// implementation serves single-node deployments; a Postgres adapter can
// implement the same contract later without touching handlers.
//
// Visibility (S4 §5): every read of knowledge records (Get*, List*,
// Search*, ListRevisions) applies ports.RecordReaderFromContext itself, so a
// private record the reader may not see is absent (domain.ErrNotFound for a
// get), with or without the HTTP layer. Creates store
// ports.WriteVisibilityFromContext.
type Store interface {
	auth.SessionStore
	MachineStore
	WorkSessionStore
	WorkSessionShareStore
	SettingsStore
	AccessAuditStore
	ProgramStore
	DatasetJobStore

	Ping(ctx context.Context) error
	// CountMine counts the rows the filter's user created (GET /v1/stats/mine).
	CountMine(ctx context.Context, filter MyStatsFilter) (MyStats, error)

	CreateUser(ctx context.Context, user domain.User, passwordHash string) (UserRecord, domain.SyncRevision, error)
	GetUser(ctx context.Context, id string) (UserRecord, error)
	GetUserByLogin(ctx context.Context, login string) (UserRecord, error)
	GetUserByOIDC(ctx context.Context, issuer, subject string) (UserRecord, error)
	ListUsers(ctx context.Context) ([]UserRecord, error)
	UpdateUser(ctx context.Context, user domain.User, expected int64) (UserRecord, domain.SyncRevision, error)
	SetUserOIDC(ctx context.Context, id, issuer, subject string) (domain.SyncRevision, error)
	DeleteUser(ctx context.Context, id string, expected int64) (domain.SyncRevision, error)
	// SetUserDisabled disables or enables a user after allow accepted the
	// user's role, with the row locked: expected pins the revision (zero
	// skips); disabling the last enabled admin or superadmin is
	// domain.ErrLastAdmin / ErrLastSuperadmin. A change ends every login
	// family of the user and writes a revision and a user.disable or
	// user.enable audit row, in one transaction; the current state is a
	// no-op (Changed false).
	SetUserDisabled(ctx context.Context, id string, disabled bool, expected int64, allow AccountGuard) (UserDisableResult, error)
	// UpdateUserPasswordHash replaces a local account's stored hash. The hash
	// is opaque to the store; expected 0 skips the revision check.
	UpdateUserPasswordHash(ctx context.Context, id, passwordHash string, expected int64) (domain.SyncRevision, error)
	// RevokeUserSessions revokes every refresh-token family of a user except
	// exceptFamilyID (empty means all) and returns how many families it covered.
	RevokeUserSessions(ctx context.Context, userID, exceptFamilyID string, now time.Time) (int, error)
	// RevokeUserSessionsGuarded revokes all of userID's sessions after allow
	// accepted the user's role, atomically with that check (ErrNotFound,
	// ErrForbidden when refused).
	RevokeUserSessionsGuarded(ctx context.Context, userID string, now time.Time, allow AccountGuard) (int, error)

	CreateAPIToken(ctx context.Context, token APITokenRecord) (APITokenRecord, error)
	GetAPIToken(ctx context.Context, id string) (APITokenRecord, error)
	ListAPITokens(ctx context.Context, userID string) ([]APITokenRecord, error)
	RevokeAPIToken(ctx context.Context, id string, now time.Time) error
	// RevokeAPITokenGuarded revokes a token after allow accepted its owner's
	// role, atomically with that check; it returns the owner's id.
	RevokeAPITokenGuarded(ctx context.Context, id string, now time.Time, allow AccountGuard) (string, error)
	FindAPITokenByHash(ctx context.Context, hash string, now time.Time) (APITokenRecord, error)

	CreateProject(ctx context.Context, project domain.Project) (ProjectRecord, domain.SyncRevision, error)
	GetProject(ctx context.Context, id string) (ProjectRecord, error)
	ListProjects(ctx context.Context) ([]ProjectRecord, error)
	UpdateProject(ctx context.Context, project domain.Project, expected int64) (ProjectRecord, domain.SyncRevision, error)
	DeleteProject(ctx context.Context, id string, expected int64) (domain.SyncRevision, error)

	GetState(ctx context.Context, projectID string) (StateRecord, error)
	PutState(ctx context.Context, state domain.State, expected int64) (StateRecord, domain.SyncRevision, error)
	// CreateStateIfAbsent writes project state only when the project has
	// none: existing state is domain.ErrConflict (LvEF import, S4 §10).
	CreateStateIfAbsent(ctx context.Context, state domain.State) (StateRecord, domain.SyncRevision, error)

	CreateNote(ctx context.Context, note domain.Note) (NoteRecord, domain.SyncRevision, error)
	GetNote(ctx context.Context, id string) (NoteRecord, error)
	ListNotes(ctx context.Context, opts ListOptions) ([]NoteRecord, error)
	UpdateNote(ctx context.Context, note domain.Note, expected int64) (NoteRecord, domain.SyncRevision, error)
	DeleteNote(ctx context.Context, id string, expected int64) (domain.SyncRevision, error)

	CreateDecision(ctx context.Context, decision domain.Decision) (DecisionRecord, domain.SyncRevision, error)
	GetDecision(ctx context.Context, id string) (DecisionRecord, error)
	ListDecisions(ctx context.Context, opts ListOptions) ([]DecisionRecord, error)
	UpdateDecision(ctx context.Context, decision domain.Decision, expected int64) (DecisionRecord, domain.SyncRevision, error)
	DeleteDecision(ctx context.Context, id string, expected int64) (domain.SyncRevision, error)

	CreateAttempt(ctx context.Context, attempt domain.Attempt) (AttemptRecord, domain.SyncRevision, error)
	GetAttempt(ctx context.Context, id string) (AttemptRecord, error)
	ListAttempts(ctx context.Context, opts ListOptions) ([]AttemptRecord, error)
	UpdateAttempt(ctx context.Context, attempt domain.Attempt, expected int64) (AttemptRecord, domain.SyncRevision, error)
	DeleteAttempt(ctx context.Context, id string, expected int64) (domain.SyncRevision, error)

	CreateHandoff(ctx context.Context, handoff domain.Handoff) (HandoffRecord, domain.SyncRevision, error)
	GetHandoff(ctx context.Context, id string) (HandoffRecord, error)
	ListHandoffs(ctx context.Context, opts ListOptions) ([]HandoffRecord, error)
	DeleteHandoff(ctx context.Context, id string, expected int64) (domain.SyncRevision, error)

	// UpdateRecordProvenance rewrites only the provenance fields of one record
	// and bumps its revision. expected is the callers last seen revision;
	// zero skips the optimistic check.
	UpdateRecordProvenance(ctx context.Context, kind, id string, provenance domain.Provenance, expected int64) (domain.SyncRevision, error)
	// SetRecordVisibility changes the visibility of one knowledge record and
	// bumps its revision; expected zero skips the optimistic check. The
	// revision keeps the new visibility so a later trail filter still knows it.
	SetRecordVisibility(ctx context.Context, kind, id string, visibility domain.Visibility, expected int64) (domain.SyncRevision, error)

	Search(ctx context.Context, query ports.Query) ([]ports.Hit, error)
	// SearchScoped is Search limited by a project scope, applied before the
	// result limit.
	SearchScoped(ctx context.Context, query ports.Query, scope ProjectScope) ([]ports.Hit, error)

	// ProjectRestrictions maps every restricted project id to userID's role in
	// it ("" when not a member). Projects absent from the map are open.
	ProjectRestrictions(ctx context.Context, userID string) (map[string]domain.ProjectRole, error)
	// GetProjectAccess loads a project's restriction flag and members; a
	// missing project is domain.ErrNotFound.
	GetProjectAccess(ctx context.Context, projectID string) (ProjectAccessRecord, error)
	// PutProjectMember adds or updates a membership and restricts the project.
	// It returns the stored membership and the previous role ("" if new).
	PutProjectMember(ctx context.Context, member domain.ProjectMember) (domain.ProjectMember, domain.ProjectRole, error)
	// DeleteProjectMember removes a membership and returns its role. The
	// project stays restricted even without members.
	DeleteProjectMember(ctx context.Context, projectID, userID string) (domain.ProjectRole, error)
	// SetProjectRestricted restricts or reopens a project and reports whether
	// it changed. Reopening a project with members is domain.ErrConflict.
	SetProjectRestricted(ctx context.Context, projectID string, restricted bool) (bool, error)
	CurrentRevision(ctx context.Context) (domain.SyncRevision, error)
	ListRevisions(ctx context.Context, filter RevisionFilter) ([]RevisionRecord, error)

	// RecordSecurityEvent appends an audit event with no revision; it must not
	// appear in ListRevisions or the event stream.
	RecordSecurityEvent(ctx context.Context, event SecurityEvent) error
	// ListAuditEvents returns audit events (entity and security) newest first.
	ListAuditEvents(ctx context.Context, filter AuditFilter) ([]AuditEvent, error)

	CreateConnectorRun(ctx context.Context, run domain.ConnectorRun) (ConnectorRunRecord, domain.SyncRevision, error)
	FinishConnectorRun(ctx context.Context, id string, status domain.ConnectorStatus, counts map[string]int, errorMessage string, expected int64) (ConnectorRunRecord, domain.SyncRevision, error)
	GetConnectorRun(ctx context.Context, id string) (ConnectorRunRecord, error)
	ListConnectorRuns(ctx context.Context, filter ConnectorRunFilter) ([]ConnectorRunRecord, error)
}

// revisionValue converts a server revision into its numeric id.
func revisionValue(revision domain.SyncRevision) int64 {
	value, err := strconv.ParseInt(revision.Value, 10, 64)
	if err != nil {
		return 0
	}
	return value
}

// authBridge adapts Store to the auth service's narrow interfaces.
type authBridge struct {
	store Store
	now   func() time.Time
}

func (b authBridge) LookupUser(ctx context.Context, login string) (domain.User, string, error) {
	record, err := b.store.GetUserByLogin(ctx, login)
	if err != nil {
		return domain.User{}, "", err
	}
	if record.Disabled() {
		return domain.User{}, "", auth.ErrAccountDisabled
	}
	return record.User, record.PasswordHash, nil
}

func (b authBridge) FindUser(ctx context.Context, id string) (domain.User, error) {
	record, err := b.store.GetUser(ctx, id)
	if err != nil {
		return domain.User{}, err
	}
	if record.Disabled() {
		return domain.User{}, auth.ErrAccountDisabled
	}
	return record.User, nil
}

func (b authBridge) AuthenticateAPIToken(ctx context.Context, rawToken string) (domain.User, error) {
	user, _, err := b.authenticateAPIToken(ctx, rawToken)
	return user, err
}

// authenticateAPIToken validates a raw API token and returns the narrowed
// principal plus the token record (scopes, project allow-list, expiry).
// Unknown, revoked or expired tokens are auth.ErrInvalidToken; storage
// failures propagate so the caller answers 500.
func (b authBridge) authenticateAPIToken(ctx context.Context, rawToken string) (domain.User, APITokenRecord, error) {
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" {
		return domain.User{}, APITokenRecord{}, auth.ErrInvalidToken
	}
	now := time.Now
	if b.now != nil {
		now = b.now
	}
	record, err := b.store.FindAPITokenByHash(ctx, auth.HashToken(rawToken), now().UTC())
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return domain.User{}, APITokenRecord{}, auth.ErrInvalidToken
		}
		return domain.User{}, APITokenRecord{}, fmt.Errorf("authenticate api token: %w", err)
	}
	user, err := b.store.GetUser(ctx, record.UserID)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return domain.User{}, APITokenRecord{}, auth.ErrInvalidToken
		}
		// Database failures must surface as infrastructure errors, not as a
		// rejected credential.
		return domain.User{}, APITokenRecord{}, fmt.Errorf("authenticate api token: %w", err)
	}
	// A disabled account's tokens (API and machine tokens alike) refuse as an
	// unknown token would; they stay stored and work again after an enable.
	if user.Disabled() {
		return domain.User{}, APITokenRecord{}, auth.ErrInvalidToken
	}
	principal := user.User
	// A token can narrow but never raise its owner's current privilege.
	if record.Role.Rank() < principal.Role.Rank() {
		principal.Role = record.Role
	}
	// principal.AuthSource stays the account's source (local, oidc); the
	// caller's method, "api_token", is set on auth.Principal by authenticate.
	return principal, record, nil
}
