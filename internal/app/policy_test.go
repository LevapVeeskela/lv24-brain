package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// The client cache of the server policy (S4 §7). Fakes only; no network.

type fakePolicySource struct {
	server string
	policy domain.ServerPolicy
	err    error
	calls  int
}

func (f *fakePolicySource) FetchPolicy(context.Context) (domain.ServerPolicy, error) {
	f.calls++
	return f.policy, f.err
}

func (f *fakePolicySource) PolicyServer() string { return f.server }

type memPolicyCache struct {
	entry   ports.CachedPolicy
	ok      bool
	saveErr error
}

func (c *memPolicyCache) LoadPolicy() (ports.CachedPolicy, bool) { return c.entry, c.ok }

func (c *memPolicyCache) SavePolicy(entry ports.CachedPolicy) error {
	if c.saveErr != nil {
		return c.saveErr
	}
	c.entry, c.ok = entry, true
	return nil
}

func (c *memPolicyCache) RemovePolicy() error {
	c.entry, c.ok = ports.CachedPolicy{}, false
	return nil
}

var policyNow = time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)

func promptsPolicy() domain.ServerPolicy {
	return domain.ServerPolicy{
		Capture:    domain.CapturePolicySettings{Level: domain.CapturePrompts, Enforce: true},
		Reflection: domain.ReflectionPolicySettings{Mode: "agent"},
	}
}

func TestServerPoliciesRefreshCachesFreshPolicy(t *testing.T) {
	// Arrange
	source := &fakePolicySource{server: "https://brain.example.com/", policy: promptsPolicy()}
	cache := &memPolicyCache{}
	now := policyNow
	policies := NewServerPolicies(source, cache, func() time.Time { return now })
	// Act
	got, err := policies.Refresh(context.Background())
	// Assert
	if err != nil || got != promptsPolicy() {
		t.Fatalf("refresh = %+v, %v", got, err)
	}
	if cache.entry.Server != "https://brain.example.com" || !cache.entry.FetchedAt.Equal(policyNow) {
		t.Fatalf("cached = %+v", cache.entry)
	}
	if policies.Current() != promptsPolicy() || !policies.Available() {
		t.Fatal("fresh cache not applied")
	}
	// Expired after 24 h.
	now = policyNow.Add(PolicyCacheTTL + time.Minute)
	if policies.Current() != domain.FallbackPolicy() || policies.Available() {
		t.Fatal("expired cache applied")
	}
	// A clock behind the fetch time is not trusted either.
	now = policyNow.Add(-time.Hour)
	if policies.Available() {
		t.Fatal("future cache applied")
	}
}

func TestServerPoliciesFallbacks(t *testing.T) {
	fresh := ports.CachedPolicy{Server: "https://brain.example.com", FetchedAt: policyNow, Policy: promptsPolicy()}
	clock := func() time.Time { return policyNow.Add(time.Hour) }
	cases := []struct {
		name      string
		err       error
		server    string
		wantCache bool
		want      domain.ServerPolicy
	}{
		{"offline keeps the cache", errors.New("dial: connection refused"), "https://brain.example.com", true, promptsPolicy()},
		{"401 keeps the cache", errors.New("unauthorized"), "https://brain.example.com", true, promptsPolicy()},
		{"old server 404 drops the cache", domain.ErrNotFound, "https://brain.example.com", false, domain.FallbackPolicy()},
		{"other server ignores the cache", errors.New("offline"), "https://other.example.com", true, domain.FallbackPolicy()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cache := &memPolicyCache{entry: fresh, ok: true}
			policies := NewServerPolicies(&fakePolicySource{server: tc.server, err: tc.err}, cache, clock)
			got, err := policies.Refresh(context.Background())
			if err == nil || got != tc.want || cache.ok != tc.wantCache {
				t.Fatalf("refresh = %+v, %v; cache kept = %v", got, err, cache.ok)
			}
		})
	}
}

func TestServerPoliciesRejectsInvalidPolicyAndCorruptCache(t *testing.T) {
	bad := promptsPolicy()
	bad.Capture.Level = "loud"
	cache := &memPolicyCache{}
	policies := NewServerPolicies(&fakePolicySource{server: "https://brain.example.com", policy: bad}, cache, func() time.Time { return policyNow })
	if _, err := policies.Refresh(context.Background()); err == nil || cache.ok {
		t.Fatalf("invalid policy cached: %+v", cache.entry)
	}
	cache.entry, cache.ok = ports.CachedPolicy{Server: "https://brain.example.com", FetchedAt: policyNow, Policy: bad}, true
	if policies.Current() != domain.FallbackPolicy() {
		t.Fatal("invalid cached policy applied")
	}
	var none *ServerPolicies
	if none.Current() != domain.FallbackPolicy() || none.Available() {
		t.Fatal("nil policies not the fallback")
	}
}

// failurePolicyCache is memPolicyCache with the failure record.
type failurePolicyCache struct {
	memPolicyCache
	failure    ports.PolicyFailure
	hasFailure bool
}

func (c *failurePolicyCache) LoadPolicyFailure() (ports.PolicyFailure, bool) {
	return c.failure, c.hasFailure
}

func (c *failurePolicyCache) SavePolicyFailure(failure ports.PolicyFailure) error {
	c.failure, c.hasFailure = failure, true
	return nil
}

func (c *failurePolicyCache) ClearPolicyFailure() error {
	c.failure, c.hasFailure = ports.PolicyFailure{}, false
	return nil
}

func TestServerPoliciesBackOffAfterAFailedFetch(t *testing.T) {
	// Arrange
	source := &fakePolicySource{server: "https://brain.example.com", err: errors.New("offline")}
	cache := &failurePolicyCache{}
	now := policyNow
	policies := NewServerPolicies(source, cache, func() time.Time { return now })

	// Act: the first fetch fails and is remembered.
	if _, err := policies.Refresh(context.Background()); err == nil || errors.Is(err, ErrPolicyBackoff) {
		t.Fatalf("first refresh = %v, want the fetch error", err)
	}
	// Assert: within 10 minutes no second fetch.
	now = now.Add(PolicyFailureBackoff - time.Second)
	if _, err := policies.Refresh(context.Background()); !errors.Is(err, ErrPolicyBackoff) || source.calls != 1 {
		t.Fatalf("refresh in back-off = %v after %d calls", err, source.calls)
	}
	// Another server's failure does not count.
	cache.failure.Server = "https://other.example.com"
	if _, err := policies.Refresh(context.Background()); errors.Is(err, ErrPolicyBackoff) || source.calls != 2 {
		t.Fatalf("other server's failure applied: %v, %d calls", err, source.calls)
	}
	// After the window the server is asked again; success clears the record.
	now = now.Add(PolicyFailureBackoff)
	source.err, source.policy = nil, promptsPolicy()
	if _, err := policies.Refresh(context.Background()); err != nil || source.calls != 3 {
		t.Fatalf("refresh after the window = %v, %d calls", err, source.calls)
	}
	if cache.hasFailure {
		t.Fatalf("success kept the failure record %+v", cache.failure)
	}
}
