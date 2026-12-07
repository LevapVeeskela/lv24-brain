package app_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

type fakeEnroller struct {
	fakeAuth
	polls      []error
	pollCalls  int
	password   ports.Credentials
	enrollment ports.MachineEnrollment
}

func (f *fakeEnroller) EnrollWithPassword(_ context.Context, credentials ports.Credentials, enrollment ports.MachineEnrollment) (ports.EnrolledCredential, error) {
	f.password, f.enrollment = credentials, enrollment
	return ports.EnrolledCredential{User: domain.User{Login: credentials.Login}, Machine: enrollment.Machine, Notices: []string{"previous session kept"}}, nil
}

func (f *fakeEnroller) StartDeviceEnrollment(_ context.Context, enrollment ports.MachineEnrollment) (ports.DeviceAuthorization, error) {
	f.enrollment = enrollment
	return ports.DeviceAuthorization{DeviceCode: "device-secret", UserCode: "BCDF-GHJK", VerificationURI: "https://brain.example.test/device", ExpiresIn: time.Minute, Interval: 5 * time.Second}, nil
}

func (f *fakeEnroller) PollDeviceEnrollment(context.Context, string) (ports.EnrolledCredential, error) {
	f.pollCalls++
	if len(f.polls) > 0 {
		err := f.polls[0]
		f.polls = f.polls[1:]
		if err != nil {
			return ports.EnrolledCredential{}, err
		}
	}
	return ports.EnrolledCredential{User: domain.User{Login: "approver"}, Machine: f.enrollment.Machine}, nil
}

var testMachine = domain.Machine{ID: "01jd0000000000000000000001", Name: "devbox", OS: "linux", Arch: "amd64"}

func TestLoginMachineWithPassword(t *testing.T) {
	enroller := &fakeEnroller{}
	useCase := app.New(config.Default(), app.Dependencies{Auth: enroller})
	result, err := useCase.LoginMachine(context.Background(), app.MachineLoginOptions{Login: " alice ", Password: "pw", Machine: testMachine, EngineVersion: "0.33.0"})
	if err != nil || result.User.Login != "alice" || enroller.enrollment.Machine.EngineVersion != "0.33.0" || enroller.enrollment.Machine.ID != testMachine.ID {
		t.Fatalf("result = %+v, %v; enrollment = %+v", result, err, enroller.enrollment)
	}
	if _, err := useCase.LoginMachine(context.Background(), app.MachineLoginOptions{Login: "alice", Machine: testMachine}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("missing password = %v", err)
	}
}

func TestLoginMachineDevicePollsWithSlowDown(t *testing.T) {
	// Arrange
	enroller := &fakeEnroller{polls: []error{ports.ErrDevicePending, ports.ErrDeviceSlowDown, ports.ErrDevicePending, nil}}
	useCase := app.New(config.Default(), app.Dependencies{Auth: enroller})
	var waits []time.Duration
	var prompt app.DevicePrompt
	// Act
	result, err := useCase.LoginMachine(context.Background(), app.MachineLoginOptions{
		Device: true, Machine: testMachine,
		Prompt: func(p app.DevicePrompt) { prompt = p },
		Sleep:  func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil },
	})
	// Assert
	if err != nil || result.User.Login != "approver" {
		t.Fatalf("result = %+v, %v", result, err)
	}
	want := []time.Duration{5 * time.Second, 5 * time.Second, 10 * time.Second, 10 * time.Second}
	if len(waits) != len(want) {
		t.Fatalf("waits = %v", waits)
	}
	for i := range want {
		if waits[i] != want[i] {
			t.Fatalf("waits = %v, want %v", waits, want)
		}
	}
	if prompt.UserCode != "BCDF-GHJK" || prompt.VerificationURI == "" {
		t.Fatalf("prompt = %+v", prompt)
	}
}

func TestLoginMachineDeviceStopsOnDenialAndExpiry(t *testing.T) {
	noWait := func(context.Context, time.Duration) error { return nil }
	denied := &fakeEnroller{polls: []error{ports.ErrDeviceDenied}}
	_, err := app.New(config.Default(), app.Dependencies{Auth: denied}).LoginMachine(context.Background(), app.MachineLoginOptions{Device: true, Machine: testMachine, Sleep: noWait})
	if !errors.Is(err, ports.ErrDeviceDenied) {
		t.Fatalf("denied = %v", err)
	}
	pending := make([]error, 100)
	for i := range pending {
		pending[i] = ports.ErrDevicePending
	}
	forever := &fakeEnroller{polls: pending}
	_, err = app.New(config.Default(), app.Dependencies{Auth: forever}).LoginMachine(context.Background(), app.MachineLoginOptions{Device: true, Machine: testMachine, Sleep: noWait})
	if !errors.Is(err, ports.ErrDeviceExpired) || forever.pollCalls != 12 {
		t.Fatalf("expiry = %v after %d polls", err, forever.pollCalls)
	}
}

func TestLoginMachineNeedsEnroller(t *testing.T) {
	useCase := app.New(config.Default(), app.Dependencies{Auth: &fakeAuth{}})
	_, err := useCase.LoginMachine(context.Background(), app.MachineLoginOptions{Login: "a", Password: "p", Machine: testMachine})
	var notImplemented *app.NotImplementedError
	if !errors.As(err, &notImplemented) {
		t.Fatalf("err = %v", err)
	}
}

func TestLoginMachinePassesScopesAndNotices(t *testing.T) {
	enroller := &fakeEnroller{}
	useCase := app.New(config.Default(), app.Dependencies{Auth: enroller})
	result, err := useCase.LoginMachine(context.Background(), app.MachineLoginOptions{Login: "alice", Password: "pw", Machine: testMachine, Scopes: []string{"admin"}})
	if err != nil || len(enroller.enrollment.Scopes) != 1 || enroller.enrollment.Scopes[0] != "admin" {
		t.Fatalf("enrollment = %+v, %v", enroller.enrollment, err)
	}
	if len(result.Notices) != 1 || result.Notices[0] != "previous session kept" {
		t.Fatalf("notices = %q", result.Notices)
	}
}
