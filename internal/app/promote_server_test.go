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

// TestConcurrentServerPromotesCreateOneRecord: two processes promote the same
// proposal against one server at the same time. The server's compare-and-set
// claim lets exactly one create the record; the other gets a clear conflict.
// The server holds the winner's record create until the loser has tried to
// claim, so the two promotions always overlap. The server answers the
// one-call promotion route with the plain 404 of a server that predates it,
// so this is also the client's fallback to the step-by-step flow.
func TestConcurrentServerPromotesCreateOneRecord(t *testing.T) {
	// Arrange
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
	var claims, promotionCalls atomic.Int64
	bothClaimed := make(chan struct{})
	var once sync.Once
	handler := api.Handler()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/promotion"):
			promotionCalls.Add(1)
			http.NotFound(w, r)
			return
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/claim"):
			handler.ServeHTTP(w, r)
			if claims.Add(1) == 2 {
				once.Do(func() { close(bothClaimed) })
			}
			return
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/notes"):
			select {
			case <-bothClaimed:
			case <-time.After(5 * time.Second):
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
	newProcess := func() (*app.App, *httpclient.Client) {
		client, err := httpclient.New(httpclient.Config{BaseURL: server.URL, Token: session.AccessToken, Timeout: 10 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		cfg := config.Default()
		cfg.Mode = config.ModeServer
		cfg.ServerURL = server.URL
		return app.New(cfg, app.Dependencies{Store: client, Proposals: client, Now: steppingClock()}), client
	}
	first, client := newProcess()
	second, _ := newProcess()
	proposal, err := client.Put(ctx, domain.Proposal{
		SchemaVersion: domain.ProposalSchemaVersion, ProjectID: "alpha", Kind: domain.ProposalNote, Rule: "readme",
		Confidence: 0.6, ConnectionID: "gh-example", ExternalID: "example/repo#7", Title: "Document the claim",
		Body: "Synthetic proposal body.",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Act
	errs := make([]error, 2)
	results := make([]app.PromoteResult, 2)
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
	won, lost := 0, 0
	for i, err := range errs {
		switch {
		case err == nil && results[i].Record.ID != "":
			won++
		case errors.Is(err, domain.ErrConflict) && strings.Contains(err.Error(), "being promoted by another process"):
			lost++
		default:
			t.Fatalf("promotion %d = %+v, %v", i, results[i], err)
		}
	}
	if won != 1 || lost != 1 {
		t.Fatalf("won %d, lost %d; want one of each (errors %v)", won, lost, errs)
	}
	notes, err := store.ListNotes(ports.WithRecordReader(ctx, domain.SystemReader()), httpapi.ListOptions{ProjectID: "alpha", Limit: 10})
	if err != nil || len(notes) != 1 {
		t.Fatalf("notes on the server = %d, %v; want exactly one", len(notes), err)
	}
	stored, err := client.Get(ctx, "alpha", proposal.ID)
	if err != nil || stored.Status != domain.ProposalPromoted || stored.PromotedRecordID != notes[0].ID {
		t.Fatalf("proposal = %+v, %v", stored, err)
	}
	// The claim was released: a later promote is an idempotent rerun.
	again, err := second.Promote(ctx, app.PromoteOptions{ProposalID: proposal.ID, ProjectID: "alpha", Yes: true})
	if err != nil || !again.Already || again.Record.ID != notes[0].ID {
		t.Fatalf("rerun = %+v, %v", again, err)
	}
	if promotionCalls.Load() != 3 {
		t.Fatalf("one-call route tried %d times, want 3 (each promote, then the fallback)", promotionCalls.Load())
	}
	// The rerun found the record through the server id prefix ("note_").
	if again.Record.Kind != domain.ProposalNote {
		t.Fatalf("rerun record kind = %q, want note", again.Record.Kind)
	}
}
