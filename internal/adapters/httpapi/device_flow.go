package httpapi

import (
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Device authorization grant for machine enrolment (RFC 8628, S4 §6.1).
//
//  1. The CLI calls POST /v1/auth/device with its machine identity and gets a
//     device code (secret, 256 bits), a user code (XXXX-XXXX), a verification
//     URI, a lifetime and a polling interval.
//  2. The user, in a client that holds a login session, may look the request
//     up by user code (POST /v1/auth/device/lookup: machine, platform,
//     engine version, requester address, start and expiry) and then approves
//     or denies it (POST /v1/auth/device/approve), which binds the flow to
//     that user and login session.
//  3. The CLI polls POST /v1/auth/device/token. Until approval it gets
//     authorization_pending; polling faster than the interval gets slow_down
//     and a 5 s longer interval; after approval it gets a machine-bound API
//     token for the approving user, exactly once, provided the approving
//     session is still live and the account unchanged.
//
// Flows live in process memory, like pending OIDC logins: a restart drops
// them and the CLI starts over. Codes are kept only as SHA-256 digests and
// never logged or audited.

const (
	// deviceFlowTTL is the lifetime of a device code (S4 §12: 10 minutes).
	deviceFlowTTL = 10 * time.Minute
	// deviceFlowInterval is the minimum polling interval (S4 §12: 1 per 5 s).
	deviceFlowInterval = 5 * time.Second
	// deviceFlowSlowDown is added to the interval after a too-fast poll
	// (RFC 8628 §3.5).
	deviceFlowSlowDown = 5 * time.Second
	// maxDeviceFlows bounds pending flows so anonymous starts cannot grow
	// memory without limit.
	maxDeviceFlows = 1024
	// maxDeviceFlowsPerAddress bounds pending flows of one client address
	// (an IPv6 /64), so one source cannot fill the global table.
	maxDeviceFlowsPerAddress = 5
	// deviceVerificationPath is the console page that approves a user code.
	// The page ships with the console (S5); until then approval is the API
	// call POST /v1/auth/device/approve with a login session.
	deviceVerificationPath = "/device"
)

// RFC 8628 §3.5 error codes, returned in the error envelope's code.
const (
	deviceErrPending   = "authorization_pending"
	deviceErrSlowDown  = "slow_down"
	deviceErrExpired   = "expired_token"
	deviceErrDenied    = "access_denied"
	deviceErrBadGrant  = "invalid_grant"
	deviceStatePending = "pending"
	deviceStateApprove = "approved"
	deviceStateDenied  = "denied"
)

var (
	errDeviceFlowsFull    = errors.New("too many pending device authorizations")
	errDeviceAddressFull  = errors.New("too many pending device authorizations from this address")
	errDeviceUnknownCode  = errors.New("unknown user code")
	errDeviceExpiredCode  = errors.New("expired user code")
	errDeviceDecided      = errors.New("device authorization already decided")
	deviceNotFoundMessage = "unknown, expired or already decided user code"
)

// deviceApprover is the login session that approved a flow. Redeem re-checks
// it: the session must still be live and the account unchanged.
type deviceApprover struct {
	userID    string
	familyID  string
	sessionID string
	revision  int64
}

// deviceFlow is one pending device authorization. It holds code digests
// only.
type deviceFlow struct {
	deviceHash string
	userHash   string
	machine    domain.EnrolledMachine
	scopes     []string
	// requester is the client address as the server saw it (through
	// TrustedProxies); addressKey groups it for the per-address cap.
	requester  string
	addressKey string
	startedAt  time.Time
	expiresAt  time.Time
	interval   time.Duration
	lastPoll   time.Time
	state      string
	approver   deviceApprover
}

// deviceFlows is the in-memory store of pending device authorizations.
type deviceFlows struct {
	mu       sync.Mutex
	now      func() time.Time
	byDevice map[string]*deviceFlow
	byUser   map[string]*deviceFlow
}

func newDeviceFlows(now func() time.Time) *deviceFlows {
	return &deviceFlows{now: now, byDevice: map[string]*deviceFlow{}, byUser: map[string]*deviceFlow{}}
}

// deviceAddressKey groups client addresses for the per-address cap: an
// IPv4 address as is, an IPv6 address by its /64 prefix.
func deviceAddressKey(address string) string {
	addr, err := netip.ParseAddr(address)
	if err != nil {
		return address
	}
	addr = addr.Unmap()
	if addr.Is4() {
		return addr.String()
	}
	prefix, err := addr.Prefix(64)
	if err != nil {
		return addr.String()
	}
	return prefix.String()
}

// start registers a flow and returns its raw codes.
func (d *deviceFlows) start(machine domain.EnrolledMachine, scopes []string, requester string) (deviceCode, userCode string, flow deviceFlow, err error) {
	deviceCode, err = auth.NewDeviceCode()
	if err != nil {
		return "", "", deviceFlow{}, err
	}
	key := deviceAddressKey(requester)
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	d.pruneLocked(now)
	if d.countLocked(key) >= maxDeviceFlowsPerAddress {
		return "", "", deviceFlow{}, errDeviceAddressFull
	}
	if len(d.byDevice) >= maxDeviceFlows {
		return "", "", deviceFlow{}, errDeviceFlowsFull
	}
	// A user-code collision among live flows is retried, never shared.
	for {
		userCode, err = auth.NewUserCode()
		if err != nil {
			return "", "", deviceFlow{}, err
		}
		if _, taken := d.byUser[auth.HashToken(auth.NormalizeUserCode(userCode))]; !taken {
			break
		}
	}
	entry := &deviceFlow{
		deviceHash: auth.HashToken(deviceCode),
		userHash:   auth.HashToken(auth.NormalizeUserCode(userCode)),
		machine:    machine,
		scopes:     append([]string(nil), scopes...),
		requester:  requester,
		addressKey: key,
		startedAt:  now,
		expiresAt:  now.Add(deviceFlowTTL),
		interval:   deviceFlowInterval,
		state:      deviceStatePending,
	}
	d.byDevice[entry.deviceHash] = entry
	d.byUser[entry.userHash] = entry
	return deviceCode, userCode, *entry, nil
}

func (d *deviceFlows) countLocked(key string) int {
	count := 0
	for _, entry := range d.byDevice {
		if entry.addressKey == key {
			count++
		}
	}
	return count
}

// pendingLocked finds the pending flow of a user code. It distinguishes
// unknown, expired and decided codes for the audit trail; callers answer
// all three the same way.
func (d *deviceFlows) pendingLocked(userCode string) (*deviceFlow, error) {
	normalized := auth.NormalizeUserCode(userCode)
	if normalized == "" {
		return nil, errDeviceUnknownCode
	}
	entry, ok := d.byUser[auth.HashToken(normalized)]
	switch {
	case !ok:
		return nil, errDeviceUnknownCode
	case !d.now().Before(entry.expiresAt):
		return nil, errDeviceExpiredCode
	case entry.state != deviceStatePending:
		return nil, errDeviceDecided
	}
	return entry, nil
}

// lookup returns a copy of a pending flow for the read-only lookup.
func (d *deviceFlows) lookup(userCode string) (deviceFlow, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	entry, err := d.pendingLocked(userCode)
	if err != nil {
		return deviceFlow{}, err
	}
	return *entry, nil
}

// decide records the approval or denial of a pending user code.
func (d *deviceFlows) decide(userCode string, approver deviceApprover, approve bool) (deviceFlow, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	entry, err := d.pendingLocked(userCode)
	if err != nil {
		return deviceFlow{}, err
	}
	entry.approver = approver
	entry.state = deviceStateDenied
	if approve {
		entry.state = deviceStateApprove
	}
	return *entry, nil
}

// poll applies RFC 8628 polling to a device code. On approval it removes the
// flow (single use) and returns it; every other outcome is an RFC error code.
func (d *deviceFlows) poll(deviceCode string) (deviceFlow, string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	entry, ok := d.byDevice[auth.HashToken(strings.TrimSpace(deviceCode))]
	if !ok {
		return deviceFlow{}, deviceErrBadGrant
	}
	now := d.now()
	if !now.Before(entry.expiresAt) {
		d.removeLocked(entry)
		return deviceFlow{}, deviceErrExpired
	}
	tooFast := !entry.lastPoll.IsZero() && now.Sub(entry.lastPoll) < entry.interval
	entry.lastPoll = now
	switch {
	case entry.state == deviceStateDenied:
		d.removeLocked(entry)
		return deviceFlow{}, deviceErrDenied
	case tooFast:
		entry.interval += deviceFlowSlowDown
		return deviceFlow{}, deviceErrSlowDown
	case entry.state == deviceStatePending:
		return deviceFlow{}, deviceErrPending
	}
	d.removeLocked(entry)
	return *entry, ""
}

func (d *deviceFlows) removeLocked(entry *deviceFlow) {
	delete(d.byDevice, entry.deviceHash)
	delete(d.byUser, entry.userHash)
}

func (d *deviceFlows) pruneLocked(now time.Time) {
	for _, entry := range d.byDevice {
		if !now.Before(entry.expiresAt) {
			d.removeLocked(entry)
		}
	}
}

type deviceStartRequest struct {
	Machine       machineIdentity `json:"machine"`
	EngineVersion string          `json:"engineVersion,omitempty"`
	// Scopes requests extra token scopes (only "admin"); checked against the
	// approving account at redeem.
	Scopes []string `json:"scopes,omitempty"`
}

type deviceStartResponse struct {
	DeviceCode              string `json:"deviceCode"`
	UserCode                string `json:"userCode"`
	VerificationURI         string `json:"verificationUri"`
	VerificationURIComplete string `json:"verificationUriComplete"`
	ExpiresIn               int    `json:"expiresIn"`
	Interval                int    `json:"interval"`
}

// startDeviceAuthorization is POST /v1/auth/device (anonymous). It is rate
// limited per client address like login, and at most
// maxDeviceFlowsPerAddress flows of one address may be pending.
func (a *API) startDeviceAuthorization(w http.ResponseWriter, r *http.Request) {
	requester := clientIP(r, a.cfg.TrustedProxies)
	if !a.deviceLimit.allow(requester) {
		w.Header().Set("Retry-After", "60")
		writeErrorCode(w, http.StatusTooManyRequests, "rate_limited", "too many device authorizations")
		return
	}
	var body deviceStartRequest
	if err := a.decodeJSON(w, r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	machine := body.Machine.enrolled("device", body.EngineVersion)
	// The owner is unknown until approval; validate everything else now.
	if err := machine.ValidateEnrolment(); err != nil {
		a.writeError(w, r, err)
		return
	}
	// The approver is unknown yet: refuse what no account could grant (the
	// superadmin scope); the admin scope is checked against the approver at
	// redeem.
	if _, err := domain.MachineTokenScopes(body.Scopes, domain.RoleSuperadmin); err != nil {
		a.writeError(w, r, err)
		return
	}
	machine.UserID = ""
	deviceCode, userCode, flow, err := a.devices.start(machine, body.Scopes, requester)
	if err != nil {
		if errors.Is(err, errDeviceFlowsFull) || errors.Is(err, errDeviceAddressFull) {
			w.Header().Set("Retry-After", "60")
			writeErrorCode(w, http.StatusTooManyRequests, "rate_limited", err.Error())
			return
		}
		a.writeError(w, r, err)
		return
	}
	verification := a.publicOrigin(r) + deviceVerificationPath
	writeJSON(w, http.StatusOK, deviceStartResponse{
		DeviceCode:              deviceCode,
		UserCode:                userCode,
		VerificationURI:         verification,
		VerificationURIComplete: verification + "?user_code=" + url.QueryEscape(userCode),
		ExpiresIn:               int(deviceFlowTTL / time.Second),
		Interval:                int(flow.interval / time.Second),
	})
}

type deviceCodeRequest struct {
	UserCode string `json:"userCode"`
}

type deviceApproveRequest struct {
	UserCode string `json:"userCode"`
	// Deny refuses the request instead of approving it.
	Deny bool `json:"deny,omitempty"`
}

type deviceApproveResponse struct {
	Status  string          `json:"status"`
	Machine machineIdentity `json:"machine"`
}

// deviceLookupResponse is what a signed-in user sees before approving: the
// request as the server received it, so a code read out by someone else can
// be recognised as foreign.
type deviceLookupResponse struct {
	Machine          machineIdentity `json:"machine"`
	EngineVersion    string          `json:"engineVersion,omitempty"`
	Scopes           []string        `json:"scopes"`
	RequesterAddress string          `json:"requesterAddress"`
	StartedAt        time.Time       `json:"startedAt"`
	ExpiresAt        time.Time       `json:"expiresAt"`
}

// deviceSession admits a login session and charges the per-account budget
// shared by lookup, approve and deny. It writes the response and returns
// false when refused.
func (a *API) deviceSession(w http.ResponseWriter, r *http.Request) (bool, deviceApprover) {
	principal, ok := principalFrom(r.Context())
	if !ok || !requireLoginSession(w, principal) {
		return false, deviceApprover{}
	}
	if !a.accountLimit.allow(strings.ToLower(principal.User.Login)) {
		writeLoginRateLimited(w)
		return false, deviceApprover{}
	}
	current, err := a.store.GetUser(r.Context(), principal.User.ID)
	if err != nil {
		a.writeError(w, r, err)
		return false, deviceApprover{}
	}
	return true, deviceApprover{
		userID: current.ID, familyID: principal.FamilyID, sessionID: principal.SessionID, revision: current.Revision,
	}
}

// refuseDeviceCode answers an unknown, expired or decided user code with one
// 404 and audits the reason.
func (a *API) refuseDeviceCode(w http.ResponseWriter, r *http.Request, userID string, err error, operation string) {
	reason := "unknown"
	switch {
	case errors.Is(err, errDeviceExpiredCode):
		reason = "expired"
	case errors.Is(err, errDeviceDecided):
		reason = "decided"
	}
	a.audit(r, "", SecurityEvent{
		Action: AuditDeviceUnknownCode, EntityKind: auditEntityUser, EntityID: userID,
		Detail: map[string]any{"reason": reason, "operation": operation},
	})
	writeErrorCode(w, http.StatusNotFound, "not_found", deviceNotFoundMessage)
}

// lookupDeviceAuthorization is POST /v1/auth/device/lookup: a read-only view
// of a pending request for a login session (the code travels in the body,
// never in a URL).
func (a *API) lookupDeviceAuthorization(w http.ResponseWriter, r *http.Request) {
	ok, caller := a.deviceSession(w, r)
	if !ok {
		return
	}
	var body deviceCodeRequest
	if err := a.decodeJSON(w, r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	flow, err := a.devices.lookup(body.UserCode)
	if err != nil {
		a.refuseDeviceCode(w, r, caller.userID, err, "lookup")
		return
	}
	a.audit(r, "", SecurityEvent{
		Action: AuditDeviceLookup, EntityKind: auditEntityMachine, EntityID: flow.machine.ID,
		Detail: map[string]any{"user": caller.userID, "requester_address": flow.requester},
	})
	scopes := append([]string{}, flow.scopes...)
	writeJSON(w, http.StatusOK, deviceLookupResponse{
		Machine:          identityOf(flow.machine),
		EngineVersion:    flow.machine.EngineVersion,
		Scopes:           scopes,
		RequesterAddress: flow.requester,
		StartedAt:        flow.startedAt.UTC(),
		ExpiresAt:        flow.expiresAt.UTC(),
	})
}

// approveDeviceAuthorization is POST /v1/auth/device/approve. It needs a
// login session (a browser or the CLI of a signed-in user), never an API
// token, so a leaked token cannot enrol new machines; the per-account login
// budget bounds code guessing for approve and deny alike.
func (a *API) approveDeviceAuthorization(w http.ResponseWriter, r *http.Request) {
	ok, approver := a.deviceSession(w, r)
	if !ok {
		return
	}
	var body deviceApproveRequest
	if err := a.decodeJSON(w, r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	operation := "approve"
	if body.Deny {
		operation = "deny"
	}
	flow, err := a.devices.decide(body.UserCode, approver, !body.Deny)
	if err != nil {
		if errors.Is(err, errDeviceUnknownCode) || errors.Is(err, errDeviceExpiredCode) || errors.Is(err, errDeviceDecided) {
			a.refuseDeviceCode(w, r, approver.userID, err, operation)
			return
		}
		a.writeError(w, r, err)
		return
	}
	action := AuditDeviceApproved
	if flow.state == deviceStateDenied {
		action = AuditDeviceDenied
	}
	a.audit(r, "", SecurityEvent{
		Action: action, EntityKind: auditEntityMachine, EntityID: flow.machine.ID,
		Detail: map[string]any{"owner": approver.userID, "requester_address": flow.requester},
	})
	writeJSON(w, http.StatusOK, deviceApproveResponse{Status: flow.state, Machine: identityOf(flow.machine)})
}

type deviceTokenRequest struct {
	DeviceCode string `json:"deviceCode"`
}

// redeemDeviceAuthorization is POST /v1/auth/device/token (anonymous; the
// device code is the credential). Errors follow RFC 8628 §3.5 in the error
// envelope's code with status 400.
func (a *API) redeemDeviceAuthorization(w http.ResponseWriter, r *http.Request) {
	var body deviceTokenRequest
	if err := a.decodeJSON(w, r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	flow, code := a.devices.poll(body.DeviceCode)
	if code != "" {
		writeErrorCode(w, http.StatusBadRequest, code, deviceErrorMessage(code))
		return
	}
	owner, reason, err := a.approverStillValid(r, flow.approver)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if reason != "" {
		// The flow is already removed: a refused redeem cannot be retried.
		a.audit(r, "", SecurityEvent{
			Action: AuditDeviceRedeemRefused, EntityKind: auditEntityMachine, EntityID: flow.machine.ID,
			Detail: map[string]any{"owner": flow.approver.userID, "reason": reason, "requester_address": flow.requester},
		})
		writeErrorCode(w, http.StatusBadRequest, deviceErrDenied, deviceErrorMessage(deviceErrDenied))
		return
	}
	machine := flow.machine
	machine.UserID = owner.ID
	response, ok := a.enrollFor(w, r, owner, machine, enrollOptions{
		method: "device", scopes: flow.scopes,
		detail: map[string]any{"requester_address": flow.requester},
	})
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, response)
}

// approverStillValid re-checks the approving login session at redeem: the
// account must exist and be unchanged since approval (same revision: no
// password change, role change or other edit), and the session must not be
// logged out or revoked. reason names the failed check; err is an
// infrastructure failure.
func (a *API) approverStillValid(r *http.Request, approver deviceApprover) (domain.User, string, error) {
	current, err := a.store.GetUser(r.Context(), approver.userID)
	if errors.Is(err, domain.ErrNotFound) {
		return domain.User{}, "account_removed", nil
	}
	if err != nil {
		return domain.User{}, "", err
	}
	if current.Disabled() {
		return domain.User{}, "account_disabled", nil
	}
	if current.Revision != approver.revision {
		return domain.User{}, "account_changed", nil
	}
	if checker, ok := a.store.(auth.RevocationChecker); ok {
		revoked, err := checker.IsRevoked(r.Context(), approver.familyID, approver.sessionID)
		if err != nil {
			return domain.User{}, "", err
		}
		if revoked {
			return domain.User{}, "session_revoked", nil
		}
	}
	return current.User, "", nil
}

func deviceErrorMessage(code string) string {
	switch code {
	case deviceErrPending:
		return "the user has not approved the request yet"
	case deviceErrSlowDown:
		return "polling too fast; increase the interval by 5 seconds"
	case deviceErrExpired:
		return "the device code expired; start again"
	case deviceErrDenied:
		return "the request was denied"
	default:
		return "unknown or already used device code"
	}
}

// publicOrigin is the scheme and host for links the server hands out. A
// configured public URL wins; otherwise the request's own origin, where
// X-Forwarded-Proto and X-Forwarded-Host count only from a trusted proxy.
func (a *API) publicOrigin(r *http.Request) string {
	if public := strings.TrimRight(strings.TrimSpace(a.cfg.PublicURL), "/"); public != "" {
		return public
	}
	trusted := fromTrustedProxy(r, a.cfg.TrustedProxies)
	scheme := "http"
	if r.TLS != nil || (trusted && strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")) {
		scheme = "https"
	}
	host := r.Host
	if forwarded := strings.TrimSpace(r.Header.Get("X-Forwarded-Host")); trusted && forwarded != "" {
		host = forwarded
	}
	return scheme + "://" + host
}
