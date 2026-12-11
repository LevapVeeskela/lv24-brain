package app

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// PolicyCacheTTL is how long a fetched server policy is applied before it
// counts as unavailable (S4 §7: the CLI caches it for 24 hours).
const PolicyCacheTTL = 24 * time.Hour

// PolicyFetchTimeout bounds one policy fetch at session start, so a slow
// server never delays the hook noticeably.
const PolicyFetchTimeout = 3 * time.Second

// PolicyFailureBackoff is how long a failed fetch suppresses the next one,
// so an unreachable server costs at most one PolicyFetchTimeout per window.
const PolicyFailureBackoff = 10 * time.Minute

// ErrPolicyBackoff: Refresh skipped the fetch because the last one failed
// less than PolicyFailureBackoff ago.
var ErrPolicyBackoff = errors.New("policy: last fetch failed recently; not retried yet")

// ServerPolicies is the client side of the server policy (S4 §7): Refresh
// fetches it at session start in server mode and caches it; Current reads the
// cache. Without a fresh policy for the configured server the client applies
// domain.FallbackPolicy (metadata, no transcripts). Neither method prints or
// fails a hook: Refresh returns its error for the caller to log or ignore.
type ServerPolicies struct {
	source ports.PolicySource
	cache  ports.PolicyCache
	now    func() time.Time
}

// NewServerPolicies wires a policy source and cache. A nil source makes
// Refresh a no-op; a nil now uses time.Now.
func NewServerPolicies(source ports.PolicySource, cache ports.PolicyCache, now func() time.Time) *ServerPolicies {
	if now == nil {
		now = time.Now
	}
	return &ServerPolicies{source: source, cache: cache, now: now}
}

// Refresh fetches the policy and caches it. An older server that has no
// policy route (domain.ErrNotFound) removes the cached policy of that server,
// so the client falls back to metadata; any other failure (offline, 401)
// keeps the cache as it is. A refused credential (ports.ErrPolicyAuth: 401 or
// 403) does not start the failure back-off: the server answered, and a
// brain login must not wait out the window.
func (p *ServerPolicies) Refresh(ctx context.Context) (domain.ServerPolicy, error) {
	if p == nil || p.source == nil || p.cache == nil {
		return domain.FallbackPolicy(), errors.New("policy: no server configured")
	}
	if p.inBackoff() {
		return p.Current(), ErrPolicyBackoff
	}
	ctx, cancel := context.WithTimeout(ctx, PolicyFetchTimeout)
	defer cancel()
	policy, err := p.source.FetchPolicy(ctx)
	if err != nil {
		if !errors.Is(err, ports.ErrPolicyAuth) {
			p.recordFailure()
		}
		if errors.Is(err, domain.ErrNotFound) {
			if cached, ok := p.cache.LoadPolicy(); ok && cached.Server == p.server() {
				_ = p.cache.RemovePolicy()
			}
		}
		return p.Current(), err
	}
	if err := policy.Validate(); err != nil {
		return p.Current(), err
	}
	entry := ports.CachedPolicy{Server: p.server(), FetchedAt: p.now().UTC(), Policy: policy}
	_ = ClearPolicyFailure(p.cache, p.server())
	if err := p.cache.SavePolicy(entry); err != nil {
		return policy, err
	}
	return policy, nil
}

// inBackoff reports whether the last fetch of this server failed less than
// PolicyFailureBackoff ago. A record of another server or from the future
// does not count.
func (p *ServerPolicies) inBackoff() bool {
	failures, ok := p.cache.(ports.PolicyFailureStore)
	if !ok {
		return false
	}
	failure, ok := failures.LoadPolicyFailure()
	if !ok || failure.Server != p.server() {
		return false
	}
	age := p.now().Sub(failure.FailedAt)
	return age >= 0 && age < PolicyFailureBackoff
}

// ClearPolicyFailure forgets a recorded failed fetch of server, so the next
// session start asks that server again; brain login calls it after a
// successful login. A failure recorded for another server is kept: that
// server's back-off still holds. A missing record or a cache without failure
// records is not an error.
func ClearPolicyFailure(cache ports.PolicyCache, server string) error {
	failures, ok := cache.(ports.PolicyFailureStore)
	if !ok {
		return nil
	}
	failure, ok := failures.LoadPolicyFailure()
	if !ok || policyServerKey(failure.Server) != policyServerKey(server) {
		return nil
	}
	return failures.ClearPolicyFailure()
}

// policyServerKey is the form a server URL is recorded and compared in.
func policyServerKey(server string) string {
	return strings.TrimRight(strings.TrimSpace(server), "/")
}

// recordFailure remembers a failed fetch; a write error only means the next
// session start tries again.
func (p *ServerPolicies) recordFailure() {
	if failures, ok := p.cache.(ports.PolicyFailureStore); ok {
		_ = failures.SavePolicyFailure(ports.PolicyFailure{Server: p.server(), FailedAt: p.now().UTC()})
	}
}

// Current returns the cached policy of the configured server when it is
// valid and younger than PolicyCacheTTL, else domain.FallbackPolicy. It never
// touches the network.
func (p *ServerPolicies) Current() domain.ServerPolicy {
	policy, ok := p.cached()
	if !ok {
		return domain.FallbackPolicy()
	}
	return policy
}

// Fresh returns the cached policy of the configured server when it is valid
// and younger than PolicyCacheTTL.
func (p *ServerPolicies) Fresh() (domain.ServerPolicy, bool) {
	return p.cached()
}

// Available reports whether a fresh policy of the configured server is
// cached.
func (p *ServerPolicies) Available() bool {
	_, ok := p.cached()
	return ok
}

func (p *ServerPolicies) cached() (domain.ServerPolicy, bool) {
	if p == nil || p.cache == nil {
		return domain.ServerPolicy{}, false
	}
	entry, ok := p.cache.LoadPolicy()
	if !ok || entry.Server == "" || entry.Server != p.server() {
		return domain.ServerPolicy{}, false
	}
	age := p.now().Sub(entry.FetchedAt)
	if age < 0 || age > PolicyCacheTTL {
		return domain.ServerPolicy{}, false
	}
	if entry.Policy.Validate() != nil {
		return domain.ServerPolicy{}, false
	}
	return entry.Policy, true
}

func (p *ServerPolicies) server() string {
	if p.source == nil {
		return ""
	}
	return policyServerKey(p.source.PolicyServer())
}
