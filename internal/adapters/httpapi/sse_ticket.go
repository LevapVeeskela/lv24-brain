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

const (
	// sseTicketTTL bounds how long an unused event-stream ticket is valid.
	sseTicketTTL = time.Minute
	// sseTicketMax bounds outstanding tickets so the store cannot grow
	// without limit.
	sseTicketMax = 4096
	// sseTicketPrefix makes tickets recognisable and distinct from JWTs and
	// API tokens.
	sseTicketPrefix = "sset_"
)

var errTooManySSETickets = errors.New("too many outstanding event-stream tickets")

// sseTickets holds short-lived, single-use credentials for GET /v1/events.
// EventSource cannot send an Authorization header, and a long-lived access
// token in the URL ends up in proxy logs and browser history; a ticket is
// useless once redeemed or after sseTicketTTL.
type sseTickets struct {
	mu      sync.Mutex
	now     func() time.Time
	tickets map[string]sseTicket
}

type sseTicket struct {
	principal auth.Principal
	grant     *tokenGrant
	expires   time.Time
}

func newSSETickets(now func() time.Time) *sseTickets {
	if now == nil {
		now = time.Now
	}
	return &sseTickets{now: now, tickets: make(map[string]sseTicket)}
}

func (s *sseTickets) issue(principal auth.Principal) (string, time.Time, error) {
	return s.issueGrant(principal, nil)
}

// issueGrant issues a ticket carrying the caller's API token grant, so a
// stream opened with it keeps the token's scopes and project allow-list.
func (s *sseTickets) issueGrant(principal auth.Principal, grant *tokenGrant) (string, time.Time, error) {
	raw, err := auth.RandomToken(32)
	if err != nil {
		return "", time.Time{}, err
	}
	ticket := sseTicketPrefix + raw
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for key, existing := range s.tickets {
		if !now.Before(existing.expires) {
			delete(s.tickets, key)
		}
	}
	if len(s.tickets) >= sseTicketMax {
		return "", time.Time{}, errTooManySSETickets
	}
	expires := now.Add(sseTicketTTL)
	s.tickets[ticket] = sseTicket{principal: principal, grant: grant, expires: expires}
	return ticket, expires, nil
}

// redeem consumes a ticket and returns its principal.
func (s *sseTickets) redeem(ticket string) (auth.Principal, bool) {
	principal, _, ok := s.redeemGrant(ticket)
	return principal, ok
}

// redeemGrant consumes a ticket and returns its principal and token grant.
func (s *sseTickets) redeemGrant(ticket string) (auth.Principal, *tokenGrant, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.tickets[ticket]
	if !ok {
		return auth.Principal{}, nil, false
	}
	delete(s.tickets, ticket)
	if !s.now().Before(entry.expires) {
		return auth.Principal{}, nil, false
	}
	return entry.principal, entry.grant, true
}

func (a *API) createEventTicket(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFrom(r.Context())
	if !ok {
		writeAuthError(w)
		return
	}
	ticket, expires, err := a.sseTickets.issueGrant(principal, grantFrom(r.Context()))
	if errors.Is(err, errTooManySSETickets) {
		writeErrorCode(w, http.StatusTooManyRequests, "rate_limited", "too many outstanding event-stream tickets")
		return
	}
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"ticket": ticket, "expiresAt": expires.UTC()})
}

// eventStreamPrincipal authenticates GET /v1/events: an Authorization header,
// or a single-use ticket from POST /v1/events/ticket in the query string.
func (a *API) eventStreamPrincipal(r *http.Request) (auth.Principal, *tokenGrant, error) {
	if bearerToken(r) != "" {
		return a.authenticate(r)
	}
	ticket := strings.TrimSpace(r.URL.Query().Get("ticket"))
	if ticket == "" {
		return auth.Principal{}, nil, auth.ErrInvalidToken
	}
	principal, grant, ok := a.sseTickets.redeemGrant(ticket)
	if !ok {
		return auth.Principal{}, nil, auth.ErrInvalidToken
	}
	if err := a.ticketCredentialLive(r, principal, grant); err != nil {
		return auth.Principal{}, nil, err
	}
	return principal, grant, nil
}

// ticketCredentialLive re-checks, at redeem, the credential a ticket was
// issued for: a token revoked (alone or with its machine) or expired since,
// or a login session logged out or revoked since, makes the ticket useless.
func (a *API) ticketCredentialLive(r *http.Request, principal auth.Principal, grant *tokenGrant) error {
	_, err := a.credentialRole(r, principal, grant)
	return err
}

// credentialRole re-reads the credential a principal was authenticated
// with and returns the role it holds now: the account's stored role,
// narrowed by an API token's role. A deleted or disabled account, a token
// revoked (alone or with its machine) or expired, and a login session
// logged out or revoked are auth.ErrInvalidToken; a storage failure is
// returned as is.
func (a *API) credentialRole(r *http.Request, principal auth.Principal, grant *tokenGrant) (domain.Role, error) {
	// The account itself: a disabled or deleted account's tickets, links
	// and streams refuse whatever credential minted them.
	owner, err := a.store.GetUser(r.Context(), principal.User.ID)
	if errors.Is(err, domain.ErrNotFound) {
		return "", auth.ErrInvalidToken
	}
	if err != nil {
		return "", err
	}
	if owner.Disabled() {
		return "", auth.ErrInvalidToken
	}
	role := owner.Role
	if grant != nil && grant.tokenID != "" {
		record, err := a.store.GetAPIToken(r.Context(), grant.tokenID)
		if errors.Is(err, domain.ErrNotFound) {
			return "", auth.ErrInvalidToken
		}
		if err != nil {
			return "", err
		}
		if record.RevokedAt != nil || (record.ExpiresAt != nil && !a.cfg.Now().Before(*record.ExpiresAt)) {
			return "", auth.ErrInvalidToken
		}
		// A token can narrow but never raise its owner's current role.
		if record.Role.Rank() < role.Rank() {
			role = record.Role
		}
		return role, nil
	}
	checker, ok := a.store.(auth.RevocationChecker)
	if !ok || principal.FamilyID == "" {
		return role, nil
	}
	revoked, err := checker.IsRevoked(r.Context(), principal.FamilyID, principal.SessionID)
	if err != nil {
		return "", err
	}
	if revoked {
		return "", auth.ErrInvalidToken
	}
	return role, nil
}

// streamStillAuthorized re-decides, on each heartbeat of an open stream,
// what withAuth would decide for a new request with the same credential:
// the account exists and is enabled, the token or login session is not
// revoked or expired, and the role it holds now still passes the route's
// role (capability) check. Token scopes cannot change, so they are not
// re-read. It fails closed: a storage failure ends the stream too, and the
// client reconnects through withAuth.
func (a *API) streamStillAuthorized(r *http.Request) bool {
	principal, ok := principalFrom(r.Context())
	if !ok {
		return false
	}
	allowed, ok := r.Context().Value(routeRoleContextKey{}).(func(domain.Role) bool)
	if !ok {
		return false
	}
	role, err := a.credentialRole(r, principal, grantFrom(r.Context()))
	if err != nil {
		if !isCredentialError(err) {
			a.logger.Warn("stream ends: the credential cannot be re-checked",
				"request_id", requestIDFrom(r.Context()), "path", r.URL.Path, "error", err)
		}
		return false
	}
	return allowed(role)
}

// newHeartbeat returns the heartbeat ticks of one open stream and the
// function that stops them (Config.StreamHeartbeat in tests).
func (a *API) newHeartbeat() (<-chan time.Time, func()) {
	if a.cfg.StreamHeartbeat != nil {
		return a.cfg.StreamHeartbeat()
	}
	ticker := time.NewTicker(a.cfg.SSEHeartbeat)
	return ticker.C, ticker.Stop
}

// streamAccountActive reports whether an open event stream may go on after
// a change of account userID: false when it is the reader's own account and
// that account is gone or disabled, or cannot be read (fail closed).
func (a *API) streamAccountActive(r *http.Request, userID string) bool {
	principal, ok := principalFrom(r.Context())
	if !ok || principal.User.ID != userID {
		return true
	}
	record, err := a.store.GetUser(r.Context(), userID)
	return err == nil && !record.Disabled()
}
