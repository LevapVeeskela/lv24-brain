package app_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
	"github.com/levapveeskela/lv24-brain/internal/adapters/httpclient"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// TestSlowPromoteAfterItsLeaseLeavesNoRecord: a promoter slower than the
// claim lease creates its record after another process took the expired
// claim and promoted the proposal. The server refuses the slow holder's
// status write (its claim is gone) and the client removes the record it
// created, so exactly one record remains. The server clock is fake: it
// jumps past the lease while the slow holder's record create is in flight.
func TestSlowPromoteAfterItsLeaseLeavesNoRecord(t *testing.T) {
	runSlowPromoteAfterLease(t, false)
}

// TestLostPromoteKeepsAConcurrentUnrelatedCreate: while the slow promotion
// holds its claim, the same (shared) client creates an unrelated note, as an
// MCP server does for a parallel tool call. When the promotion loses its
// claim only its own record is removed: the unrelated note was created
// without the promotion's context and survives.
func TestLostPromoteKeepsAConcurrentUnrelatedCreate(t *testing.T) {
	runSlowPromoteAfterLease(t, true)
}

func runSlowPromoteAfterLease(t *testing.T, unrelatedCreate bool) {
	t.Helper()
	// Arrange
	ctx := context.Background()
	var clockMu sync.Mutex
	clock := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	now := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return clock
	}
	params := auth.Argon2Params{Memory: 8 * 1024, Iterations: 1, Parallelism: 1}
	store := httpapi.NewMemoryStore()
	store.SetClock(now)
	hash, err := auth.HashPassword(linksServerPassword, params)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.CreateUser(ctx, domain.User{Login: linksServerLogin, DisplayName: "Admin", Role: domain.RoleAdmin, AuthSource: "local"}, hash); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.CreateProject(ctx, domain.Project{ID: "alpha", Name: "Alpha", Kind: domain.ProjectKindApp}); err != nil {
		t.Fatal(err)
	}
	api, err := httpapi.New(httpapi.Config{
		Secret: []byte(strings.Repeat("k", 32)), Issuer: "test", Audience: "test",
		AccessTTL: time.Hour, RefreshTTL: 2 * time.Hour, TokenPrefix: "brain_",
		MaxBodyBytes: 1 << 20, PasswordParams: params, Now: now,
	}, store)
	if err != nil {
		t.Fatal(err)
	}
	runFast := make(chan struct{})
	fastDone := make(chan struct{})
	var slowHeld atomic.Bool
	handler := api.Handler()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The lease is a property of the step-by-step flow: answer the
		// one-call promotion route as a server that predates it.
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/promotion") {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/notes") && r.Header.Get("X-Test-Process") == "slow" &&
			slowHeld.CompareAndSwap(false, true) {
			clockMu.Lock()
			clock = clock.Add(3 * time.Minute)
			clockMu.Unlock()
			close(runFast)
			select {
			case <-fastDone:
			case <-time.After(10 * time.Second):
			}
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(func() {
		server.Close()
		api.Close()
	})
	login, err := httpclient.New(httpclient.Config{BaseURL: server.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	authClient, err := httpclient.NewAuth(login, memorySecrets{})
	if err != nil {
		t.Fatal(err)
	}
	session, err := authClient.Login(ctx, ports.Credentials{Login: linksServerLogin, Password: linksServerPassword})
	if err != nil {
		t.Fatal(err)
	}
	newProcess := func(name string) (*app.App, *httpclient.Client) {
		client, err := httpclient.New(httpclient.Config{BaseURL: server.URL, Token: session.AccessToken, Timeout: 20 * time.Second,
			HTTPClient: &http.Client{Transport: processHeader{name: name, next: http.DefaultTransport}}})
		if err != nil {
			t.Fatal(err)
		}
		cfg := config.Default()
		cfg.Mode = config.ModeServer
		cfg.ServerURL = server.URL
		return app.New(cfg, app.Dependencies{Store: client, Proposals: client, Now: steppingClock()}), client
	}
	slow, client := newProcess("slow")
	fast, _ := newProcess("fast")
	proposal, err := client.Put(ctx, domain.Proposal{
		SchemaVersion: domain.ProposalSchemaVersion, ProjectID: "alpha", Kind: domain.ProposalNote, Rule: "readme",
		Confidence: 0.6, ConnectionID: "gh-example", ExternalID: "example/repo#8", Title: "Document the lease",
		Body: "Synthetic proposal body.",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Act: the fast process runs while the slow one's record create waits.
	var fastResult app.PromoteResult
	var fastErr, unrelatedErr error
	go func() {
		<-runFast
		if unrelatedCreate {
			_, unrelatedErr = client.AppendNote(ctx, domain.Note{ProjectID: "alpha", Title: "Unrelated note", Body: "Synthetic unrelated body."})
		}
		fastResult, fastErr = fast.Promote(ctx, app.PromoteOptions{ProposalID: proposal.ID, ProjectID: "alpha", Yes: true})
		close(fastDone)
	}()
	_, slowErr := slow.Promote(ctx, app.PromoteOptions{ProposalID: proposal.ID, ProjectID: "alpha", Yes: true})
	<-fastDone

	// Assert
	if unrelatedErr != nil {
		t.Fatalf("unrelated create = %v", unrelatedErr)
	}
	if fastErr != nil || fastResult.Record.ID == "" {
		t.Fatalf("fast promote = %+v, %v", fastResult, fastErr)
	}
	if !errors.Is(slowErr, httpclient.ErrProposalClaimLost) || !strings.Contains(slowErr.Error(), "removed again") {
		t.Fatalf("slow promote = %v, want a lost claim and its record removed", slowErr)
	}
	notes, err := store.ListNotes(ports.WithRecordReader(ctx, domain.SystemReader()), httpapi.ListOptions{ProjectID: "alpha", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	var fastKept, unrelatedKept int
	for _, note := range notes {
		switch {
		case note.ID == fastResult.Record.ID:
			fastKept++
		case note.Title == "Unrelated note":
			unrelatedKept++
		}
	}
	want := 1
	if unrelatedCreate {
		want = 2
	}
	if len(notes) != want || fastKept != 1 || (unrelatedCreate && unrelatedKept != 1) {
		t.Fatalf("notes on the server = %+v; want the fast record and, when made, the unrelated note", notes)
	}
	stored, err := client.Get(ctx, "alpha", proposal.ID)
	if err != nil || stored.PromotedRecordID != fastResult.Record.ID {
		t.Fatalf("proposal = %+v, %v; want promoted to the fast record", stored, err)
	}
}

// processHeader names the process a request comes from, so the test server
// can hold the slow one.
type processHeader struct {
	name string
	next http.RoundTripper
}

func (p processHeader) RoundTrip(r *http.Request) (*http.Response, error) {
	clone := r.Clone(r.Context())
	clone.Header.Set("X-Test-Process", p.name)
	return p.next.RoundTrip(clone)
}
