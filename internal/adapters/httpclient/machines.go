package httpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Machine enrolment (S4 §6.1): brain login --server registers this machine
// and stores an API token bound to it in the session bundle.

var _ ports.MachineEnroller = (*Auth)(nil)

type machineIdentityBody struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	OS   string `json:"os"`
	Arch string `json:"arch"`
}

type enrollBody struct {
	machineIdentityBody
	EngineVersion string   `json:"engineVersion,omitempty"`
	Scopes        []string `json:"scopes,omitempty"`
}

type enrolledPayload struct {
	Token    string `json:"token"`
	APIToken struct {
		ID        string `json:"id"`
		MachineID string `json:"machineId"`
	} `json:"apiToken"`
	Machine     domain.EnrolledMachine `json:"machine"`
	User        domain.User            `json:"user"`
	Reactivated bool                   `json:"reactivated"`
}

type deviceStartPayload struct {
	DeviceCode              string `json:"deviceCode"`
	UserCode                string `json:"userCode"`
	VerificationURI         string `json:"verificationUri"`
	VerificationURIComplete string `json:"verificationUriComplete"`
	ExpiresIn               int    `json:"expiresIn"`
	Interval                int    `json:"interval"`
}

func identityBody(machine domain.EnrolledMachine) machineIdentityBody {
	return machineIdentityBody{
		ID:   strings.TrimSpace(machine.ID),
		Name: strings.TrimSpace(machine.Name),
		OS:   strings.TrimSpace(machine.OS),
		Arch: strings.TrimSpace(machine.Arch),
	}
}

// EnrollWithPassword signs in, enrols the machine with the short-lived login
// session, stores the machine token and then ends the login session. The
// password is sent once, in the login body, and is never stored.
func (a *Auth) EnrollWithPassword(ctx context.Context, credentials ports.Credentials, enrollment ports.MachineEnrollment) (ports.EnrolledCredential, error) {
	login := strings.TrimSpace(credentials.Login)
	if login == "" {
		return ports.EnrolledCredential{}, domain.NewValidationError("auth.login", "is required")
	}
	if credentials.Password == "" {
		return ports.EnrolledCredential{}, domain.NewValidationError("auth.password", "is required")
	}
	var session sessionPayload
	if err := a.client.doAnonymous(ctx, http.MethodPost, "/v1/auth/login", nil, struct {
		Login    string `json:"login"`
		Password string `json:"password"`
	}{Login: login, Password: credentials.Password}, &session); err != nil {
		return ports.EnrolledCredential{}, err
	}
	access := strings.TrimSpace(session.AccessToken)
	if access == "" {
		return ports.EnrolledCredential{}, domain.NewValidationError("auth.accessToken", "server returned an empty access token")
	}
	var payload enrolledPayload
	enrollErr := a.client.doWithToken(ctx, http.MethodPost, "/v1/machines", nil, enrollBody{
		machineIdentityBody: identityBody(enrollment.Machine),
		EngineVersion:       strings.TrimSpace(enrollment.Machine.EngineVersion),
		Scopes:              enrollment.Scopes,
	}, &payload, access)
	// The login session was only the bridge to the machine token; end it
	// either way. A failure here leaves a session that expires on its own.
	_ = a.logoutAccess(ctx, access)
	if enrollErr != nil {
		return ports.EnrolledCredential{}, enrollErr
	}
	return a.storeEnrolment(ctx, payload)
}

// StartDeviceEnrollment starts an RFC 8628 device authorization.
func (a *Auth) StartDeviceEnrollment(ctx context.Context, enrollment ports.MachineEnrollment) (ports.DeviceAuthorization, error) {
	var payload deviceStartPayload
	err := a.client.doAnonymous(ctx, http.MethodPost, "/v1/auth/device", nil, struct {
		Machine       machineIdentityBody `json:"machine"`
		EngineVersion string              `json:"engineVersion,omitempty"`
		Scopes        []string            `json:"scopes,omitempty"`
	}{
		Machine: identityBody(enrollment.Machine), EngineVersion: strings.TrimSpace(enrollment.Machine.EngineVersion),
		Scopes: enrollment.Scopes,
	}, &payload)
	if err != nil {
		return ports.DeviceAuthorization{}, err
	}
	if strings.TrimSpace(payload.DeviceCode) == "" || strings.TrimSpace(payload.UserCode) == "" {
		return ports.DeviceAuthorization{}, errors.New("httpclient: server returned an incomplete device authorization")
	}
	if err := a.checkVerificationURI(payload.VerificationURI); err != nil {
		return ports.DeviceAuthorization{}, err
	}
	interval := time.Duration(payload.Interval) * time.Second
	if interval < 5*time.Second {
		interval = 5 * time.Second
	}
	return ports.DeviceAuthorization{
		DeviceCode:              strings.TrimSpace(payload.DeviceCode),
		UserCode:                strings.TrimSpace(payload.UserCode),
		VerificationURI:         payload.VerificationURI,
		VerificationURIComplete: payload.VerificationURIComplete,
		ExpiresIn:               time.Duration(payload.ExpiresIn) * time.Second,
		Interval:                interval,
	}, nil
}

// PollDeviceEnrollment polls the token endpoint once.
func (a *Auth) PollDeviceEnrollment(ctx context.Context, deviceCode string) (ports.EnrolledCredential, error) {
	code := strings.TrimSpace(deviceCode)
	if code == "" {
		return ports.EnrolledCredential{}, domain.NewValidationError("auth.deviceCode", "is required")
	}
	var payload enrolledPayload
	err := a.client.doAnonymous(ctx, http.MethodPost, "/v1/auth/device/token", nil, struct {
		DeviceCode string `json:"deviceCode"`
	}{DeviceCode: code}, &payload)
	if err != nil {
		return ports.EnrolledCredential{}, deviceError(err)
	}
	return a.storeEnrolment(ctx, payload)
}

// deviceError maps RFC 8628 error codes onto the port sentinels.
func deviceError(err error) error {
	switch ErrorCode(err) {
	case "authorization_pending":
		return ports.ErrDevicePending
	case "slow_down":
		return ports.ErrDeviceSlowDown
	case "expired_token", "invalid_grant":
		return ports.ErrDeviceExpired
	case "access_denied":
		return ports.ErrDeviceDenied
	}
	return err
}

// checkVerificationURI refuses a verification URI whose origin (scheme,
// host and port) differs from the configured server, so a tampered response
// or a spoofed forwarded header cannot send the user to a look-alike page or
// downgrade the link to plain http.
func (a *Auth) checkVerificationURI(raw string) error {
	verification, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || verification.Host == "" {
		return errors.New("httpclient: server returned an invalid verification URI")
	}
	server, err := url.Parse(a.serverBinding())
	if err != nil {
		return err
	}
	got, want := originOf(verification), originOf(server)
	if got != want {
		return fmt.Errorf("httpclient: verification URI %s does not match the configured server %s", got, want)
	}
	return nil
}

// originOf is scheme://host:port in lower case with the default port made
// explicit, so https://h and https://h:443 compare equal.
func originOf(u *url.URL) string {
	scheme := strings.ToLower(u.Scheme)
	port := u.Port()
	if port == "" {
		switch scheme {
		case "https":
			port = "443"
		case "http":
			port = "80"
		}
	}
	return scheme + "://" + strings.ToLower(u.Hostname()) + ":" + port
}

// storeEnrolment writes the machine token as the session bundle and then
// ends the credential it replaces on the same server, best effort: a plain
// login session is logged out, and a machine token of another machine
// identity revokes itself. (The server already revoked earlier tokens of the
// same machine at enrolment.) Failures become notices.
func (a *Auth) storeEnrolment(ctx context.Context, payload enrolledPayload) (ports.EnrolledCredential, error) {
	token := strings.TrimSpace(payload.Token)
	tokenID := strings.TrimSpace(payload.APIToken.ID)
	machineID := strings.TrimSpace(payload.APIToken.MachineID)
	if token == "" || tokenID == "" || machineID == "" {
		return ports.EnrolledCredential{}, errors.New("httpclient: server returned an incomplete machine enrolment")
	}
	release, err := a.acquireRefreshLock(ctx)
	if err != nil {
		return ports.EnrolledCredential{}, err
	}
	previous, _ := a.readBundle(ctx)
	raw, err := json.Marshal(sessionBundle{
		ServerURL:   a.serverBinding(),
		AccessToken: token,
		MachineID:   machineID,
		TokenID:     tokenID,
	})
	if err == nil {
		err = a.secrets.Set(ctx, SecretSession, string(raw))
	}
	release()
	if err != nil {
		// The server issued a token this machine cannot keep: revoke it.
		_ = a.client.doWithToken(ctx, http.MethodDelete, "/v1/tokens/"+url.PathEscape(tokenID), nil, nil, nil, token)
		return ports.EnrolledCredential{}, fmt.Errorf("httpclient: store machine credential: %w", err)
	}
	var notices []string
	if previous != nil && a.checkBundleServer(previous) == nil {
		switch {
		case previous.TokenID == "":
			if err := a.endPreviousSession(ctx, previous); err != nil {
				notices = append(notices, "the previous login session on this server could not be logged out ("+err.Error()+
					"); it expires on its own, or end it now with brain logout --all from a signed-in session")
			}
		case previous.MachineID != machineID && previous.TokenID != tokenID:
			if err := a.revokeOwnToken(ctx, previous); err != nil {
				notices = append(notices, previousTokenNotice(previous, err))
			}
		}
	}
	return ports.EnrolledCredential{
		Machine:     payload.Machine,
		User:        payload.User,
		TokenID:     tokenID,
		Reactivated: payload.Reactivated,
		Notices:     notices,
	}, nil
}

// revokeOwnToken revokes a stored machine token with itself (a machine
// token may revoke only itself). A token the server already rejects needs
// no revoke.
func (a *Auth) revokeOwnToken(ctx context.Context, bundle *sessionBundle) error {
	err := a.client.doWithToken(ctx, http.MethodDelete, "/v1/tokens/"+url.PathEscape(bundle.TokenID), nil, nil, nil, bundle.AccessToken)
	if err == nil || errors.Is(err, ErrUnauthorized) || errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	return err
}

// previousTokenNotice tells the user how to revoke a machine token that a
// later login replaced locally but could not revoke on the server.
func previousTokenNotice(bundle *sessionBundle, err error) string {
	return fmt.Sprintf("the previous machine token %s could not be revoked on the server (%v); revoke it with brain token revoke %s, or revoke machine %s with POST /v1/machines/%s/revoke",
		bundle.TokenID, err, bundle.TokenID, bundle.MachineID, bundle.MachineID)
}

// endPreviousSession logs out a replaced login session. A live access token
// ends its session family directly; an expired one is rotated once through
// its refresh token and the result logged out. A family the server already
// rejects needs nothing.
func (a *Auth) endPreviousSession(ctx context.Context, bundle *sessionBundle) error {
	err := a.client.doWithToken(ctx, http.MethodPost, "/v1/auth/logout", nil, nil, nil, bundle.AccessToken)
	if err == nil || !errors.Is(err, ErrUnauthorized) || bundle.RefreshToken == "" {
		if errors.Is(err, ErrUnauthorized) {
			return nil
		}
		return err
	}
	var payload sessionPayload
	err = a.client.doAnonymous(ctx, http.MethodPost, "/v1/auth/refresh", nil, struct {
		RefreshToken string `json:"refreshToken"`
	}{RefreshToken: bundle.RefreshToken}, &payload)
	if errors.Is(err, ErrUnauthorized) {
		return nil
	}
	if err != nil {
		return err
	}
	return a.logoutAccess(ctx, strings.TrimSpace(payload.AccessToken))
}

// logoutMachine revokes the stored machine token on the server and clears
// local credentials. A token the server already rejects needs no revoke; a
// transient failure keeps the bundle for a retry and says how to revoke the
// token later.
func (a *Auth) logoutMachine(ctx context.Context, bundle *sessionBundle) error {
	if err := a.revokeOwnToken(ctx, bundle); err != nil {
		return fmt.Errorf("httpclient: the server-side machine token %s could not be revoked, so local credentials were kept: run brain logout again when the server is reachable, or revoke it from another signed-in session with brain token revoke %s (or POST /v1/machines/%s/revoke): %w",
			bundle.TokenID, bundle.TokenID, bundle.MachineID, err)
	}
	return a.clear(ctx)
}
