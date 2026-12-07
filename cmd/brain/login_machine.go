package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpclient"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
	"github.com/levapveeskela/lv24-brain/internal/version"
)

// brain login --server / --device (S4 §6.1): sign in and enrol this machine
// in one step. The server stores the machine; this machine stores an API
// token bound to it. Plain `brain login` without these flags is unchanged.

type machineLoginFlags struct {
	server        string
	device        bool
	login         string
	passwordStdin bool
	cfgPath       string
	// scopes are extra token scopes (only admin adds anything).
	scopes []string
}

func runMachineLogin(flags machineLoginFlags, stdin io.Reader, stdout, stderr io.Writer) int {
	cfg, err := loadRequiredConfig(flags.cfgPath)
	if err != nil {
		return reportError(stderr, "login", err)
	}
	if err := cfg.Validate(); err != nil {
		return reportError(stderr, "login", err)
	}
	if cfg.Mode != config.ModeServer {
		fmt.Fprintln(stderr, "brain login: server mode is required (set mode: server in brain.yaml)")
		return 1
	}
	if code := checkLoginServer(cfg.ServerURL, flags.server, stderr); code != 0 {
		return code
	}
	if staticServerTokenFromEnv() {
		fmt.Fprintln(stderr, "brain login: a static server token is set in the environment (BRAIN_TOKEN or BRAIN_SECRET_SERVER_TOKEN); unset it to log in with a user account")
		return 1
	}
	// The token command's scope parser; superadmin is refused here already,
	// admin is checked against the account by the server.
	if _, err := domain.MachineTokenScopes(flags.scopes, domain.RoleSuperadmin); err != nil {
		fmt.Fprintf(stderr, "brain login: %v\n", err)
		return 2
	}
	opts := app.MachineLoginOptions{Device: flags.device, EngineVersion: version.Version, Scopes: flags.scopes}
	if !flags.device {
		secret, code := machineLoginPassword(flags, stdin, stderr)
		if code != 0 {
			return code
		}
		opts.Login, opts.Password = strings.TrimSpace(flags.login), secret
	}
	warnPlainHTTPLogin(stderr, cfg.ServerURL)
	machine, err := resolveSessionMachine(cfg.MachineID)
	if err != nil {
		return reportError(stderr, "login", err)
	}
	opts.Machine = machine
	opts.Prompt = func(prompt app.DevicePrompt) { printDevicePrompt(stdout, prompt) }
	opts.Sleep = deviceSleep
	useCase, err := buildRuntime(cfg)
	if err != nil {
		return reportError(stderr, "login", err)
	}
	defer func() { _ = useCase.Close() }()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	result, err := useCase.App.LoginMachine(ctx, opts)
	if err != nil {
		return reportMachineLoginError(stderr, err)
	}
	state := "enrolled"
	if result.Reactivated {
		state = "re-enrolled"
	}
	fmt.Fprintf(stdout, "logged in as %s (%s); machine %s (%s) %s\n",
		result.User.Login, result.User.Role, result.Machine.Name, result.Machine.ID, state)
	printLoginNotices(stderr, result.Notices)
	return 0
}

// printDevicePrompt shows the user code and where to approve it. The
// verification page ships with the console; on a server without it the
// code is approved through the API with a login session.
func printDevicePrompt(stdout io.Writer, prompt app.DevicePrompt) {
	fmt.Fprintf(stdout, "Code: %s\n", prompt.UserCode)
	fmt.Fprintf(stdout, "Approve it, signed in as your account, at %s\n", prompt.VerificationURI)
	if prompt.VerificationURIComplete != "" {
		fmt.Fprintf(stdout, "  (direct link: %s)\n", prompt.VerificationURIComplete)
	}
	fmt.Fprintln(stdout, "If that page does not exist on this server, approve the code from a signed-in machine")
	fmt.Fprintln(stdout, "  with POST /v1/auth/device/approve and a login session (see docs/cli.md, brain login --device).")
	fmt.Fprintf(stdout, "The code expires in %d minutes. Waiting for approval (Ctrl+C cancels)...\n", int(prompt.ExpiresIn.Minutes()))
}

// printLoginNotices prints best-effort cleanups of earlier credentials that
// failed; the login itself succeeded.
func printLoginNotices(stderr io.Writer, notices []string) {
	for _, notice := range notices {
		fmt.Fprintf(stderr, "brain login: warning: %s\n", notice)
	}
}

// deviceSleep waits between device-flow polls; tests replace it.
var deviceSleep = func(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// checkLoginServer requires --server, when given, to name the configured
// server: the stored credential is bound to server_url, and every later
// command talks to it.
func checkLoginServer(configured, requested string, stderr io.Writer) int {
	configured = strings.TrimRight(strings.TrimSpace(configured), "/")
	requested = strings.TrimRight(strings.TrimSpace(requested), "/")
	switch {
	case configured == "" && requested != "":
		fmt.Fprintf(stderr, "brain login: config.server_url is empty; set server_url: %s in brain.yaml, then run brain login --server %s again\n", requested, requested)
		return 1
	case configured == "":
		fmt.Fprintln(stderr, "brain login: config.server_url is required")
		return 1
	case requested != "" && !strings.EqualFold(requested, configured):
		fmt.Fprintf(stderr, "brain login: --server %s does not match server_url %s in brain.yaml; change one of them\n", requested, configured)
		return 2
	}
	return 0
}

// machineLoginPassword reads the password for the password path. Without a
// login it asks for --device instead of prompting.
func machineLoginPassword(flags machineLoginFlags, stdin io.Reader, stderr io.Writer) (string, int) {
	if strings.TrimSpace(flags.login) == "" {
		fmt.Fprintln(stderr, "brain login: --login is required for a password login; use --device to approve this machine in the browser")
		return "", 2
	}
	secret := os.Getenv("BRAIN_PASSWORD")
	if flags.passwordStdin {
		value, err := readSecretValue(stdin)
		if err != nil {
			fmt.Fprintf(stderr, "brain login: %v\n", err)
			return "", 1
		}
		secret = value
	}
	if secret == "" {
		fmt.Fprintln(stderr, "brain login: a password is required; use --password-stdin, or --device")
		return "", 2
	}
	return secret, 0
}

func reportMachineLoginError(stderr io.Writer, err error) int {
	switch {
	case errors.Is(err, httpclient.ErrUnauthorized):
		fmt.Fprintln(stderr, "brain login: invalid login or password")
	case httpclient.ErrorCode(err) == "machine_owned":
		fmt.Fprintln(stderr, "brain login: this machine id is enrolled by another user; give this machine its own identity: remove its machine.json (the next brain command creates a new one), then run brain login --server again")
	case httpclient.ErrorCode(err) == "machine_revoked":
		fmt.Fprintln(stderr, "brain login: an administrator revoked this machine; give it a new identity: remove its machine.json (the next brain command creates a new one), then run brain login --server again")
	case errors.Is(err, ports.ErrDeviceDenied):
		fmt.Fprintln(stderr, "brain login: the request was denied in the browser")
	case errors.Is(err, ports.ErrDeviceExpired):
		fmt.Fprintln(stderr, "brain login: the code expired before it was approved; run brain login --device again")
	case errors.Is(err, context.Canceled):
		fmt.Fprintln(stderr, "brain login: cancelled")
	default:
		return reportError(stderr, "login", err)
	}
	return 1
}
