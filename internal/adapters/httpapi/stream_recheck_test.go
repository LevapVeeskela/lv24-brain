package httpapi

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Open streams re-check their credential on every heartbeat (fail closed),
// so a disable, a demotion or a store outage ends them even when the change
// event never reaches the stream. Heartbeats tick on demand; no sleeps.

// manualHeartbeat hands every stream the same unbuffered tick channel: a
// send returns once a stream's loop has taken the tick.
type manualHeartbeat struct {
	ticks chan time.Time
}

func newManualHeartbeat() *manualHeartbeat {
	return &manualHeartbeat{ticks: make(chan time.Time)}
}

func (h *manualHeartbeat) start() (<-chan time.Time, func()) {
	return h.ticks, func() {}
}

// tick delivers one heartbeat to the open stream.
func (h *manualHeartbeat) tick(t *testing.T) {
	t.Helper()
	select {
	case h.ticks <- time.Now():
	case <-time.After(5 * time.Second):
		t.Fatal("no stream took the heartbeat")
	}
}

func newRecheckFixture(t *testing.T) (*machineFixture, *manualHeartbeat) {
	t.Helper()
	heartbeat := newManualHeartbeat()
	f := newMachineFixtureWith(t, func(cfg *Config) {
		cfg.StreamHeartbeat = heartbeat.start
		cfg.Logs = &fakeLogs{}
	})
	return f, heartbeat
}

// requireFrame reads frames until one starts with prefix.
func requireFrame(t *testing.T, stream *sseStream, prefix string) {
	t.Helper()
	for {
		frame, ok := stream.NextFrame(5 * time.Second)
		if !ok {
			t.Fatalf("stream ended or stalled before a %q frame", prefix)
		}
		if strings.HasPrefix(frame, prefix) {
			return
		}
	}
}

// requireEnded asserts the stream closes without writing another heartbeat.
func requireEnded(t *testing.T, stream *sseStream) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case frame, open := <-stream.frames:
			if !open {
				return
			}
			if strings.HasPrefix(frame, ": heartbeat") {
				t.Fatalf("the stream wrote a heartbeat after the re-check should have ended it")
			}
		case <-deadline:
			t.Fatal("the stream stayed open")
		}
	}
}

func disableInStore(t *testing.T, f *machineFixture, key string) {
	t.Helper()
	allow := func(domain.Role, bool) bool { return true }
	if _, err := f.store.SetUserDisabled(context.Background(), f.users[key].ID, true, 0, allow); err != nil {
		t.Fatalf("disable %s: %v", key, err)
	}
}

// TestEventStreamEndsWithinOneHeartbeatWhenTheChangeEventIsLost: the
// account is disabled without its change event reaching the stream (as when
// the broker drops it for a full subscriber buffer); the next heartbeat
// ends the stream. An enabled reader's stream keeps its heartbeats.
func TestEventStreamEndsWithinOneHeartbeatWhenTheChangeEventIsLost(t *testing.T) {
	// Arrange
	f, heartbeat := newRecheckFixture(t)
	stream := openSSE(t, f.ts.URL, f.sessions["member"].AccessToken, "")
	defer stream.Close()
	requireFrame(t, stream, "event: ready")
	heartbeat.tick(t)
	requireFrame(t, stream, ": heartbeat")
	// Act: the store changes the account; nothing is published.
	disableInStore(t, f, "member")
	heartbeat.tick(t)
	// Assert
	requireEnded(t, stream)
}

// TestLogStreamEndsOnDisableAndOnDemotion: an admin's log stream ends at
// the first heartbeat after the account is disabled or demoted to member.
func TestLogStreamEndsOnDisableAndOnDemotion(t *testing.T) {
	cases := map[string]func(t *testing.T, f *machineFixture){
		"disable": func(t *testing.T, f *machineFixture) { disableInStore(t, f, "admin") },
		"demotion to member": func(t *testing.T, f *machineFixture) {
			user := f.users["admin"].User
			user.Role = domain.RoleMember
			if _, _, err := f.store.UpdateUser(context.Background(), user, 0); err != nil {
				t.Fatalf("demote: %v", err)
			}
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			// Arrange
			f, heartbeat := newRecheckFixture(t)
			stream := openSSEAt(t, f.ts.URL+"/v1/logs/stream", f.sessions["admin"].AccessToken, "")
			defer stream.Close()
			requireFrame(t, stream, "retry:")
			heartbeat.tick(t)
			requireFrame(t, stream, ": heartbeat")
			// Act
			change(t, f)
			heartbeat.tick(t)
			// Assert
			requireEnded(t, stream)
		})
	}
}

// TestStreamsEndWhenTheCredentialCannotBeRechecked: a store failure during
// the heartbeat re-check ends both streams (fail closed).
func TestStreamsEndWhenTheCredentialCannotBeRechecked(t *testing.T) {
	paths := map[string]string{"events": "/v1/events", "logs": "/v1/logs/stream"}
	for name, path := range paths {
		t.Run(name, func(t *testing.T) {
			// Arrange
			f, heartbeat := newRecheckFixture(t)
			stream := openSSEAt(t, f.ts.URL+path, f.sessions["admin"].AccessToken, "")
			defer stream.Close()
			requireFrame(t, stream, "retry:")
			// Act
			f.store.failUsers.Store(true)
			heartbeat.tick(t)
			// Assert
			requireEnded(t, stream)
			if !strings.Contains(f.logs.String(), "the credential cannot be re-checked") {
				t.Fatalf("the outage was not logged: %s", f.logs.String())
			}
		})
	}
}

// TestStreamOfARevokedTokenEndsAtTheHeartbeat: revoking the API token a
// stream was opened with ends it at the next heartbeat.
func TestStreamOfARevokedTokenEndsAtTheHeartbeat(t *testing.T) {
	// Arrange
	f, heartbeat := newRecheckFixture(t)
	minted := f.do(t, "POST", "/v1/tokens", map[string]any{"name": "stream"}, f.sessions["member"].AccessToken, 201)
	token := strings.Split(strings.Split(string(minted), `"token":"`)[1], `"`)[0]
	id := strings.Split(strings.Split(string(minted), `"id":"`)[1], `"`)[0]
	stream := openSSE(t, f.ts.URL, token, "")
	defer stream.Close()
	requireFrame(t, stream, "event: ready")
	// Act: revoked in the store, no event published.
	if err := f.store.RevokeAPIToken(context.Background(), id, time.Now()); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	heartbeat.tick(t)
	// Assert
	requireEnded(t, stream)
}
