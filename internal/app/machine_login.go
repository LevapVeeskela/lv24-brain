package app

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Machine login (S4 §6.1): brain login --server signs the user in and
// enrols this machine in one step, by password or by the RFC 8628 device
// flow. The adapter stores the machine-bound token; this use case only
// orchestrates and never sees it.

const deviceSlowDownStep = 5 * time.Second

// DevicePrompt is what the user needs to approve a device login. It never
// carries the device code.
type DevicePrompt struct {
	UserCode                string
	VerificationURI         string
	VerificationURIComplete string
	ExpiresIn               time.Duration
}

// MachineLoginOptions selects the enrolment path.
type MachineLoginOptions struct {
	// Login and Password select the password path; Device selects the
	// device flow and ignores them.
	Login    string
	Password string
	Device   bool
	// Machine is this machine's identity; EngineVersion is recorded with it.
	Machine       domain.Machine
	EngineVersion string
	// Scopes asks for extra token scopes (only "admin" adds anything).
	Scopes []string
	// Prompt is called once with the user code when the device flow starts.
	Prompt func(DevicePrompt)
	// Sleep waits between polls; nil uses a timer. Tests inject it.
	Sleep func(ctx context.Context, d time.Duration) error
}

// MachineLoginResult is the signed-in user and the enrolled machine.
type MachineLoginResult struct {
	User        domain.User
	Machine     domain.EnrolledMachine
	Reactivated bool
	// Notices are warnings about best-effort cleanup of earlier credentials.
	Notices []string
}

// LoginMachine enrols this machine with the configured server.
func (a *App) LoginMachine(ctx context.Context, opts MachineLoginOptions) (MachineLoginResult, error) {
	enroller, ok := a.deps.Auth.(ports.MachineEnroller)
	if a.deps.Auth == nil || !ok {
		return MachineLoginResult{}, notImplemented("login --server")
	}
	if err := opts.Machine.Validate(); err != nil {
		return MachineLoginResult{}, err
	}
	enrollment := ports.MachineEnrollment{Machine: domain.EnrolledMachine{
		ID: opts.Machine.ID, Name: opts.Machine.Name, OS: opts.Machine.OS, Arch: opts.Machine.Arch,
		EngineVersion: strings.TrimSpace(opts.EngineVersion),
	}, Scopes: opts.Scopes}
	var (
		credential ports.EnrolledCredential
		err        error
	)
	if opts.Device {
		credential, err = a.deviceLogin(ctx, enroller, enrollment, opts)
	} else {
		login := strings.TrimSpace(opts.Login)
		if login == "" {
			return MachineLoginResult{}, domain.NewValidationError("login.login", "is required")
		}
		if opts.Password == "" {
			return MachineLoginResult{}, domain.NewValidationError("login.password", "is required")
		}
		credential, err = enroller.EnrollWithPassword(ctx, ports.Credentials{Login: login, Password: opts.Password}, enrollment)
	}
	if err != nil {
		return MachineLoginResult{}, err
	}
	a.clearPolicyFailure()
	return MachineLoginResult{
		User: credential.User, Machine: credential.Machine,
		Reactivated: credential.Reactivated, Notices: credential.Notices,
	}, nil
}

// deviceLogin starts a device flow and polls it at the server's interval,
// slowing down when told to, until approval, denial or expiry.
func (a *App) deviceLogin(ctx context.Context, enroller ports.MachineEnroller, enrollment ports.MachineEnrollment, opts MachineLoginOptions) (ports.EnrolledCredential, error) {
	started, err := enroller.StartDeviceEnrollment(ctx, enrollment)
	if err != nil {
		return ports.EnrolledCredential{}, err
	}
	if opts.Prompt != nil {
		opts.Prompt(DevicePrompt{
			UserCode:                started.UserCode,
			VerificationURI:         started.VerificationURI,
			VerificationURIComplete: started.VerificationURIComplete,
			ExpiresIn:               started.ExpiresIn,
		})
	}
	sleep := opts.Sleep
	if sleep == nil {
		sleep = sleepContext
	}
	interval := started.Interval
	// The poll budget is counted in waits, so an injected Sleep needs no
	// wall clock: the flow ends after its lifetime worth of intervals.
	remaining := started.ExpiresIn
	for {
		if remaining <= 0 {
			return ports.EnrolledCredential{}, ports.ErrDeviceExpired
		}
		if err := sleep(ctx, interval); err != nil {
			return ports.EnrolledCredential{}, err
		}
		remaining -= interval
		credential, err := enroller.PollDeviceEnrollment(ctx, started.DeviceCode)
		switch {
		case err == nil:
			return credential, nil
		case errors.Is(err, ports.ErrDevicePending):
		case errors.Is(err, ports.ErrDeviceSlowDown):
			interval += deviceSlowDownStep
		default:
			return ports.EnrolledCredential{}, err
		}
	}
}

func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
