package ports

import (
	"context"
	"errors"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// The server policy on the client side (S4 §7). A server-mode CLI fetches the
// capture and reflection policy of its server and caches it in the per-user
// config directory, so the per-prompt hooks never wait for the network.

// PolicySource fetches the policy of the configured server. An older server
// without the policy route answers domain.ErrNotFound.
type PolicySource interface {
	FetchPolicy(ctx context.Context) (domain.ServerPolicy, error)
	// PolicyServer names the server the policy belongs to (its base URL), so
	// a cache never applies one server's policy to another.
	PolicyServer() string
}

// CachedPolicy is one cached policy.
type CachedPolicy struct {
	Server    string              `json:"server"`
	FetchedAt time.Time           `json:"fetchedAt"`
	Policy    domain.ServerPolicy `json:"policy"`
}

// PolicyCache stores the last fetched policy. Load returns false when nothing
// usable is cached (missing or unreadable file). Implementations write
// atomically with user-only permissions.
type PolicyCache interface {
	LoadPolicy() (CachedPolicy, bool)
	SavePolicy(CachedPolicy) error
	RemovePolicy() error
}

// PolicyFailure records the last failed policy fetch of a server, so an
// unreachable server is asked at most once per back-off window.
type PolicyFailure struct {
	Server   string    `json:"server"`
	FailedAt time.Time `json:"failedAt"`
}

// ErrPolicyAuth marks a policy fetch the server refused for the credential
// (401 or 403): the server is reachable, so the failure back-off does not
// apply; the next session start asks again (after brain login).
var ErrPolicyAuth = errors.New("policy: the server refused the credential")

// PolicyFailureStore keeps the last failed fetch beside the cache. Load
// returns false when none is recorded; Clear of a missing record is not an
// error. Implementations write atomically with user-only permissions.
type PolicyFailureStore interface {
	LoadPolicyFailure() (PolicyFailure, bool)
	SavePolicyFailure(PolicyFailure) error
	ClearPolicyFailure() error
}
