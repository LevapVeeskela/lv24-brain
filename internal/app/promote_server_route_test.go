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

// routeServer is a server with the one-call promotion route. intercept, when
// set, answers a request instead of the server (true when it did).
type routeServer struct {
	store      *httpapi.MemoryStore
	stepCalls  *atomic.Int64
	newProcess func() (*app.App, *httpclient.Client)
}

func newRouteServer(t *testing.T, intercept func(w http.ResponseWriter, r *http.Request) bool) routeServer {
	t.Helper()
	ctx := context.Background()
	params := auth.Argon2Params{Memory: 8 * 1024, Iterations: 1, Parallelism: 1}
	store := httpapi.NewMemoryStore()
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
		AccessTTL: 5 * time.Minute, RefreshTTL: time.Hour, TokenPrefix: "brain_",
		MaxBodyBytes: 1 << 20, PasswordParams: params, Now: time.Now,
	}, store)
	if err != nil {
		t.Fatal(err)
	}
	stepCalls := &atomic.Int64{}
	handler := api.Handler()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && (strings.HasSuffix(r.URL.Path, "/claim") || strings.HasSuffix(r.URL.Path, "/notes") ||
			strings.HasSuffix(r.URL.Path, "/promote")) {
			stepCalls.Add(1)
		}
		if intercept != nil && intercept(w, r) {
			return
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
	return routeServer{store: store, stepCalls: stepCalls, newProcess: func() (*app.App, *httpclient.Client) {
		client, err := httpclient.New(httpclient.Config{BaseURL: server.URL, Token: session.AccessToken, Timeout: 10 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		cfg := config.Default()
		cfg.Mode = config.ModeServer
		cfg.ServerURL = server.URL
		return app.New(cfg, app.Dependencies{Store: client, Proposals: client, Now: steppingClock()}), client
	}}
}

// TestServerPromoteUsesTheOneCallRoute: brain promote in server mode against
// a server with POST /v1/proposals/{id}/promotion promotes in one call (no
// claim, no record create from the client); two concurrent promotes create
// one record and the other answers it idempotently.
func TestServerPromoteUsesTheOneCallRoute(t *testing.T) {
	// Arrange
	ctx := context.Background()
	srv := newRouteServer(t, nil)
	first, client := srv.newProcess()
	second, _ := srv.newProcess()
	proposal, err := client.Put(ctx, domain.Proposal{
		SchemaVersion: domain.ProposalSchemaVersion, ProjectID: "alpha", Kind: domain.ProposalNote, Rule: "readme",
		Confidence: 0.6, ConnectionID: "gh-example", ExternalID: "example/repo#8", Title: "Document the route",
		Body: "Synthetic proposal body.",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Act
	results := make([]app.PromoteResult, 2)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i, uc := range []*app.App{first, second} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], errs[i] = uc.Promote(ctx, app.PromoteOptions{ProposalID: proposal.ID, ProjectID: "alpha", Yes: true})
		}()
	}
	wg.Wait()

	// Assert
	created := 0
	for i := range results {
		if errs[i] != nil {
			t.Fatalf("promotion %d: %v", i, errs[i])
		}
		if !results[i].Already {
			created++
		}
		if results[i].Record.ID != results[0].Record.ID || results[i].Record.Kind != domain.ProposalNote {
			t.Fatalf("promotion %d record = %+v, promotion 0 %+v", i, results[i].Record, results[0].Record)
		}
	}
	if created != 1 {
		t.Fatalf("%d promotions created a record, want 1", created)
	}
	if srv.stepCalls.Load() != 0 {
		t.Fatalf("the client ran %d step-by-step calls; want the one-call route only", srv.stepCalls.Load())
	}
	notes, err := srv.store.ListNotes(ports.WithRecordReader(ctx, domain.SystemReader()), httpapi.ListOptions{ProjectID: "alpha", Limit: 10})
	if err != nil || len(notes) != 1 {
		t.Fatalf("notes on the server = %d, %v; want exactly one", len(notes), err)
	}
	if prov := notes[0].Provenance; prov.Origin != domain.OriginConnector || !prov.Reviewed || prov.Trust != domain.TrustStated {
		t.Fatalf("provenance = %+v, want the server-set connector provenance of brain promote", prov)
	}
}

// TestServerPromoteDoesNotFallBackOnAJSONError: a server that has the route
// answers its refusals, 404 included, with a JSON error code; the CLI reports
// that error and does not run the step-by-step flow.
func TestServerPromoteDoesNotFallBackOnAJSONError(t *testing.T) {
	// Arrange
	ctx := context.Background()
	srv := newRouteServer(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/promotion") {
			return false
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"proposal not found"}}`))
		return true
	})
	uc, client := srv.newProcess()
	proposal, err := client.Put(ctx, domain.Proposal{
		SchemaVersion: domain.ProposalSchemaVersion, ProjectID: "alpha", Kind: domain.ProposalNote, Rule: "readme",
		Confidence: 0.6, ConnectionID: "gh-example", ExternalID: "example/repo#9", Title: "No fallback",
		Body: "Synthetic proposal body.",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Act
	_, err = uc.Promote(ctx, app.PromoteOptions{ProposalID: proposal.ID, ProjectID: "alpha", Yes: true})
	// Assert
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("err = %v, want the server's not found", err)
	}
	if srv.stepCalls.Load() != 0 {
		t.Fatalf("the client fell back: %d step-by-step calls", srv.stepCalls.Load())
	}
}
