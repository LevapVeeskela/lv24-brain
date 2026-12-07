package httpapi

import (
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Machines (S4 §6.1). A machine is enrolled by its owner with a login
// session (password) or through the device flow; enrolment stores a
// machine-bound API token. The machine id is the client's own ULID and is
// trusted only through that binding: the server never reads a machine id
// from a request header.

// EngineVersionHeader carries the client's engine version on authenticated
// requests. It is informational: recorded as the machine's engine version
// (validated, at most once a minute), never used for a decision.
const EngineVersionHeader = "X-Brain-Engine-Version"

// Machine audit actions. Details carry ids only: no codes, no tokens.
const (
	AuditMachineEnrolled      = "machine.enrolled"
	AuditMachineOwnedRefused  = "machine.owned_refused"
	AuditMachineRenamed       = "machine.renamed"
	AuditMachineRevoked       = "machine.revoked"
	AuditMachineRevokedRefuse = "machine.revoked_refused"
	AuditDeviceApproved       = "auth.device.approved"
	AuditDeviceDenied         = "auth.device.denied"
	AuditDeviceUnknownCode    = "auth.device.unknown_code"
	AuditDeviceLookup         = "auth.device.lookup"
	AuditDeviceRedeemRefused  = "auth.device.redeem_refused"
	auditEntityMachine        = "machine"
	maxMachineTokenNameLength = 100
)

// machineIdentity is the client-supplied machine description.
type machineIdentity struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	OS   string `json:"os"`
	Arch string `json:"arch"`
}

func (m machineIdentity) enrolled(userID, engineVersion string) domain.EnrolledMachine {
	return domain.EnrolledMachine{
		ID: strings.TrimSpace(m.ID), UserID: userID, Name: strings.TrimSpace(m.Name),
		OS: strings.TrimSpace(m.OS), Arch: strings.TrimSpace(m.Arch),
		EngineVersion: strings.TrimSpace(engineVersion),
	}
}

func identityOf(machine domain.EnrolledMachine) machineIdentity {
	return machineIdentity{ID: machine.ID, Name: machine.Name, OS: machine.OS, Arch: machine.Arch}
}

type enrollMachineRequest struct {
	machineIdentity
	EngineVersion string `json:"engineVersion,omitempty"`
	// Scopes requests token scopes beyond read and write; only "admin" is
	// accepted, and only for an admin account (domain.MachineTokenScopes).
	Scopes []string `json:"scopes,omitempty"`
}

// machineTokenForbiddenCode is the error code of a credential-management
// request made with a machine-bound token (S4 §6.1): such a token may not
// mint, extend or revoke other credentials, so revoking the machine revokes
// everything that was reachable through it.
const machineTokenForbiddenCode = "machine_token_forbidden"

// refuseMachineToken writes 403 machine_token_forbidden and returns true
// when the request is authenticated by a machine-bound token.
func refuseMachineToken(w http.ResponseWriter, r *http.Request) bool {
	if MachineFromContext(r.Context()) == "" {
		return false
	}
	writeErrorCode(w, http.StatusForbidden, machineTokenForbiddenCode,
		"a machine token cannot manage credentials; use a login session")
	return true
}

// enrollMachineResponse carries the raw machine token exactly once.
type enrollMachineResponse struct {
	Token       string                 `json:"token"`
	APIToken    APITokenRecord         `json:"apiToken"`
	Machine     domain.EnrolledMachine `json:"machine"`
	User        domain.User            `json:"user"`
	Reactivated bool                   `json:"reactivated,omitempty"`
}

// enrollMachine is POST /v1/machines: the password path of brain login
// --server. It needs a login session, so an API token cannot mint machine
// tokens.
func (a *API) enrollMachine(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFrom(r.Context())
	if !ok || !requireLoginSession(w, principal) {
		return
	}
	var body enrollMachineRequest
	if err := a.decodeJSON(w, r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	response, ok := a.enrollFor(w, r, principal.User, body.enrolled(principal.User.ID, body.EngineVersion), enrollOptions{method: "password", scopes: body.Scopes})
	if !ok {
		return
	}
	writeJSON(w, http.StatusCreated, response)
}

// enrollOptions are the per-path inputs of enrollFor.
type enrollOptions struct {
	// method is "password" or "device" for the audit trail.
	method string
	// scopes are the requested extra token scopes.
	scopes []string
	// detail is merged into the enrolment audit event.
	detail map[string]any
}

// enrollFor registers machine for owner and mints its bound token: scopes
// read and write, plus admin when requested and allowed, never superadmin.
// It writes the error and returns false on failure.
func (a *API) enrollFor(w http.ResponseWriter, r *http.Request, owner domain.User, machine domain.EnrolledMachine, opts enrollOptions) (enrollMachineResponse, bool) {
	method := opts.method
	if err := machine.ValidateEnrolment(); err != nil {
		a.writeError(w, r, err)
		return enrollMachineResponse{}, false
	}
	// The stored account is authoritative for the token role and scopes.
	current, err := a.store.GetUser(r.Context(), owner.ID)
	if err != nil {
		a.writeError(w, r, err)
		return enrollMachineResponse{}, false
	}
	scopes, err := domain.MachineTokenScopes(opts.scopes, current.Role)
	if err != nil {
		a.writeError(w, r, err)
		return enrollMachineResponse{}, false
	}
	raw, hash, display, err := auth.GenerateToken(a.cfg.TokenPrefix, 32)
	if err != nil {
		a.writeError(w, r, err)
		return enrollMachineResponse{}, false
	}
	now := a.cfg.Now().UTC()
	enrolled, token, reactivated, err := a.store.EnrollMachine(r.Context(), machine, APITokenRecord{
		UserID:    current.ID,
		Name:      machineTokenName(machine.Name),
		Role:      current.Role,
		Prefix:    display,
		TokenHash: hash,
		CreatedAt: now,
		Scopes:    scopes,
	}, now)
	if errors.Is(err, domain.ErrMachineOwned) {
		a.audit(r, current.Login, SecurityEvent{
			Action: AuditMachineOwnedRefused, EntityKind: auditEntityMachine, EntityID: machine.ID,
			Detail: map[string]any{"user": current.ID, "method": method},
		})
		writeErrorCode(w, http.StatusConflict, "machine_owned", "this machine id is enrolled by another user")
		return enrollMachineResponse{}, false
	}
	if errors.Is(err, domain.ErrMachineRevoked) {
		a.audit(r, current.Login, SecurityEvent{
			Action: AuditMachineRevokedRefuse, EntityKind: auditEntityMachine, EntityID: machine.ID,
			Detail: map[string]any{"user": current.ID, "method": method},
		})
		writeErrorCode(w, http.StatusConflict, "machine_revoked",
			"an administrator revoked this machine; give it a new machine identity to enrol it again")
		return enrollMachineResponse{}, false
	}
	if err != nil {
		a.writeError(w, r, err)
		return enrollMachineResponse{}, false
	}
	detail := map[string]any{
		"owner": current.ID, "token_id": token.ID, "method": method, "reactivated": reactivated,
		"scopes": auditScopes(token.Scopes),
	}
	for key, value := range opts.detail {
		detail[key] = value
	}
	a.audit(r, current.Login, SecurityEvent{
		Action: AuditMachineEnrolled, EntityKind: auditEntityMachine, EntityID: enrolled.ID, Detail: detail,
	})
	return enrollMachineResponse{Token: raw, APIToken: token, Machine: enrolled, User: current.User, Reactivated: reactivated}, true
}

// machineTokenName names a machine token after the machine, within the
// token-name limit.
func machineTokenName(machineName string) string {
	name := "machine " + machineName
	if len(name) <= maxMachineTokenNameLength {
		return name
	}
	cut := maxMachineTokenNameLength
	for cut > 0 && !utf8RuneStart(name[cut]) {
		cut--
	}
	return name[:cut]
}

func utf8RuneStart(b byte) bool { return b&0xC0 != 0x80 }

// listMachines is GET /v1/machines: the caller's own machines. A caller who
// may manage users (admin role and admin scope) sees every machine and may
// filter by userId; anyone else is always filtered to self, whatever userId
// says (like sessions, S4 §13 item 3).
func (a *API) listMachines(w http.ResponseWriter, r *http.Request) {
	principal, _ := principalFrom(r.Context())
	limit, offset := limitOffset(r)
	filter := MachineFilter{UserID: principal.User.ID, Limit: limit, Offset: offset}
	if callerCan(r.Context(), domain.CapManageUsers) {
		filter.UserID = queryString(r, "userId")
	}
	machines, err := a.store.ListMachines(r.Context(), filter)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": machines})
}

type renameMachineRequest struct {
	Name     string `json:"name"`
	Revision int64  `json:"revision"`
}

// renameMachine is PATCH /v1/machines/{id}.
func (a *API) renameMachine(w http.ResponseWriter, r *http.Request) {
	var body renameMachineRequest
	if err := a.decodeJSON(w, r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	machine, _, ok := a.machineForChange(w, r)
	if !ok {
		return
	}
	updated, err := a.store.RenameMachine(r.Context(), machine.ID, body.Name, pinnedRevision(body.Revision, machine.Revision))
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	a.audit(r, "", SecurityEvent{
		Action: AuditMachineRenamed, EntityKind: auditEntityMachine, EntityID: updated.ID,
		Detail: map[string]any{"owner": updated.UserID},
	})
	writeJSON(w, http.StatusOK, updated)
}

// revokeMachine is POST /v1/machines/{id}/revoke. It revokes every token
// bound to the machine in the same transaction. An optional ?revision=
// pins the machine revision; without it the write is pinned to the revision
// the authorisation read, and an admin's revoke is also pinned to the
// owner's account revision.
func (a *API) revokeMachine(w http.ResponseWriter, r *http.Request) {
	machine, ownerRevision, ok := a.machineForChange(w, r)
	if !ok {
		return
	}
	principal, _ := principalFrom(r.Context())
	revoked, tokens, err := a.store.RevokeMachine(r.Context(), machine.ID,
		pinnedRevision(queryInt64(r, "revision"), machine.Revision), ownerRevision, principal.User.ID, a.cfg.Now().UTC())
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	scope := "self"
	if machine.UserID != principal.User.ID {
		scope = "admin"
	}
	a.machinesSeen.forget(machine.ID)
	a.audit(r, "", SecurityEvent{
		Action: AuditMachineRevoked, EntityKind: auditEntityMachine, EntityID: revoked.ID,
		Detail: map[string]any{"owner": revoked.UserID, "tokens_revoked": tokens, "scope": scope},
	})
	writeJSON(w, http.StatusOK, revoked)
}

// machineForChange loads the machine of the path and applies the change
// rule: the owner needs machines.manage_own (write scope); anyone else needs
// users.manage for the owner's role (admins.manage for an admin or
// superadmin owner). A caller whose role cannot manage users gets 404, so
// another user's machine looks like a missing id. ownerRevision is the
// owner's account revision for an admin change (0 for the owner's own). It
// writes the response and returns false when refused.
func (a *API) machineForChange(w http.ResponseWriter, r *http.Request) (domain.EnrolledMachine, int64, bool) {
	principal, _ := principalFrom(r.Context())
	machine, err := a.store.GetMachine(r.Context(), r.PathValue("id"))
	if err != nil {
		a.writeError(w, r, err)
		return domain.EnrolledMachine{}, 0, false
	}
	if machine.UserID == principal.User.ID {
		if !requireCapability(w, r, domain.CapManageOwnMachines, "insufficient role") {
			return domain.EnrolledMachine{}, 0, false
		}
		return machine, 0, true
	}
	if !principal.User.Role.Can(domain.CapManageUsers) {
		writeErrorCode(w, http.StatusNotFound, "not_found", "resource not found")
		return domain.EnrolledMachine{}, 0, false
	}
	if !requireCapability(w, r, domain.CapManageUsers, "insufficient role") {
		return domain.EnrolledMachine{}, 0, false
	}
	owner, err := a.store.GetUser(r.Context(), machine.UserID)
	if err != nil {
		a.writeError(w, r, err)
		return domain.EnrolledMachine{}, 0, false
	}
	if !canManageAccount(r.Context(), owner.Role) {
		refuseAccountChange(w, owner.Role)
		return domain.EnrolledMachine{}, 0, false
	}
	return machine, owner.Revision, true
}

// noteMachineSeen records a machine-bound request: at most once per
// domain.MachineSeenInterval per machine it writes last_seen and the
// reported engine version. A failure is logged and never fails the request.
func (a *API) noteMachineSeen(r *http.Request, machineID string) {
	if machineID == "" || !a.machinesSeen.due(machineID) {
		return
	}
	version := strings.TrimSpace(r.Header.Get(EngineVersionHeader))
	if domain.ValidateEngineVersion(version) != nil {
		version = ""
	}
	if err := a.store.TouchMachine(r.Context(), machineID, version, a.cfg.Now().UTC()); err != nil {
		a.logger.Warn("machine last_seen update failed",
			"request_id", requestIDFrom(r.Context()), "machine_id", machineID, "error", err)
	}
}

// machineSeen throttles last_seen writes in process: a request with a
// machine-bound token causes no store write when the same machine was
// written less than interval ago. The store applies the same bound, so
// several processes still write at most once per interval each.
type machineSeen struct {
	mu       sync.Mutex
	now      func() time.Time
	interval time.Duration
	max      int
	last     map[string]time.Time
}

func newMachineSeen(now func() time.Time) *machineSeen {
	return &machineSeen{now: now, interval: domain.MachineSeenInterval, max: 10000, last: map[string]time.Time{}}
}

// due reports whether machineID should be written now and, if so, records
// the write time.
func (s *machineSeen) due(machineID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if last, ok := s.last[machineID]; ok && now.Sub(last) < s.interval {
		return false
	}
	if len(s.last) >= s.max {
		for id, last := range s.last {
			if now.Sub(last) >= s.interval {
				delete(s.last, id)
			}
		}
		if len(s.last) >= s.max {
			s.last = map[string]time.Time{}
		}
	}
	s.last[machineID] = now
	return true
}

// forget drops a machine from the throttle (after revocation).
func (s *machineSeen) forget(machineID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.last, machineID)
}
