package ports

import (
	"context"
	"errors"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Machine enrolment from the client side (S4 §6.1). A server-mode CLI
// registers its machine and stores an API token bound to it; the server
// derives the machine of every later request from that token only.

// RFC 8628 polling outcomes of PollDeviceEnrollment.
var (
	// ErrDevicePending: the user has not decided yet; poll again after the
	// interval.
	ErrDevicePending = errors.New("device authorization pending")
	// ErrDeviceSlowDown: the client polled too fast; add 5 seconds to the
	// interval.
	ErrDeviceSlowDown = errors.New("device authorization polled too fast")
	// ErrDeviceExpired: the device code expired; start again.
	ErrDeviceExpired = errors.New("device code expired")
	// ErrDeviceDenied: the user denied the request.
	ErrDeviceDenied = errors.New("device authorization denied")
)

// MachineEnrollment is the machine a client asks to enrol. Machine.UserID is
// ignored: the server takes the owner from the credentials or the approver.
type MachineEnrollment struct {
	Machine domain.EnrolledMachine
	// Scopes asks for extra token scopes; only "admin" adds anything (read
	// and write are always granted, superadmin never).
	Scopes []string
}

// EnrolledCredential is the outcome of a successful enrolment. The API token
// itself never leaves the adapter: it goes straight to the secret store.
type EnrolledCredential struct {
	Machine     domain.EnrolledMachine
	User        domain.User
	TokenID     string
	Reactivated bool
	// Notices are best-effort cleanups that failed (for example a previous
	// login session that could not be logged out); the CLI prints them.
	Notices []string
}

// DeviceAuthorization is a started RFC 8628 flow. DeviceCode is a secret the
// client keeps in memory only to poll.
type DeviceAuthorization struct {
	DeviceCode              string
	UserCode                string
	VerificationURI         string
	VerificationURIComplete string
	ExpiresIn               time.Duration
	Interval                time.Duration
}

// MachineEnroller enrols this machine with a server and stores the resulting
// machine-bound credential.
type MachineEnroller interface {
	// EnrollWithPassword signs in with a password, enrols the machine and
	// stores its token; the password session is ended afterwards.
	EnrollWithPassword(ctx context.Context, credentials Credentials, enrollment MachineEnrollment) (EnrolledCredential, error)
	// StartDeviceEnrollment starts a device authorization flow.
	StartDeviceEnrollment(ctx context.Context, enrollment MachineEnrollment) (DeviceAuthorization, error)
	// PollDeviceEnrollment polls once. It returns one of the ErrDevice*
	// errors until the user approves, then stores the token.
	PollDeviceEnrollment(ctx context.Context, deviceCode string) (EnrolledCredential, error)
}
