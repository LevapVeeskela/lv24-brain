package app

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// A refused credential on GET /v1/policy and a successful login (S4 §7, WP6
// follow-up): neither leaves a failure back-off behind. Fakes only.

func TestServerPoliciesRefusedCredentialDoesNotBackOff(t *testing.T) {
	// Arrange
	source := &fakePolicySource{server: "https://brain.example.com",
		err: fmt.Errorf("%w: httpclient: authentication required", ports.ErrPolicyAuth)}
	cache := &failurePolicyCache{}
	policies := NewServerPolicies(source, cache, func() time.Time { return policyNow })
	// Act
	_, first := policies.Refresh(context.Background())
	_, second := policies.Refresh(context.Background())
	// Assert: both fetches ran; nothing was recorded.
	if !errors.Is(first, ports.ErrPolicyAuth) || !errors.Is(second, ports.ErrPolicyAuth) || source.calls != 2 {
		t.Fatalf("refreshes = %v, %v after %d calls", first, second, source.calls)
	}
	if cache.hasFailure {
		t.Fatalf("a refused credential started the back-off: %+v", cache.failure)
	}
}

type policyLoginAuth struct{ err error }

func (f policyLoginAuth) Login(context.Context, ports.Credentials) (ports.Session, error) {
	if f.err != nil {
		return ports.Session{}, f.err
	}
	return ports.Session{AccessToken: "access", User: domain.User{ID: "user_1", Login: "alice", Role: domain.RoleMember}}, nil
}

func (policyLoginAuth) Refresh(context.Context, string) (ports.Session, error) {
	return ports.Session{}, domain.ErrUnsupported
}

func (policyLoginAuth) Logout(context.Context, string) error { return nil }

func (policyLoginAuth) Principal(context.Context, string) (domain.User, error) {
	return domain.User{}, domain.ErrUnsupported
}

func TestLoginClearsThePolicyFailure(t *testing.T) {
	for _, tc := range []struct {
		name      string
		server    string
		err       error
		wantClear bool
	}{
		{name: "success", server: "https://brain.example.com/", wantClear: true},
		{name: "refused", server: "https://brain.example.com", err: errors.New("invalid credentials"), wantClear: false},
		// A login to another server keeps this server's back-off.
		{name: "another server", server: "https://other.example.com", wantClear: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: a failure recorded a minute ago.
			cache := &failurePolicyCache{hasFailure: true,
				failure: ports.PolicyFailure{Server: "https://brain.example.com", FailedAt: policyNow.Add(-time.Minute)}}
			cfg := config.Default()
			cfg.ServerURL = tc.server
			useCase := New(cfg, Dependencies{Auth: policyLoginAuth{err: tc.err}, PolicyCache: cache})
			// Act
			_, err := useCase.Login(context.Background(), LoginOptions{Login: "alice", Password: "pw"})
			// Assert
			if (err == nil) != (tc.err == nil) {
				t.Fatalf("Login = %v", err)
			}
			if cache.hasFailure == tc.wantClear {
				t.Fatalf("failure record kept = %v, want cleared = %v", cache.hasFailure, tc.wantClear)
			}
		})
	}
}
