package httpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Relations, takeaways and proposals from the client (S4 §8) against the real
// HTTP API over the memory store. Synthetic identities and text only.

func clientTakeaway(t *testing.T, projectID, recommendation string) domain.Takeaway {
	t.Helper()
	scope := domain.TakeawayScopeProject
	if projectID == "" {
		scope = domain.TakeawayScopeGlobal
	}
	takeaway, err := domain.NewTakeaway(domain.TakeawayDraft{
		ProjectID: projectID, Polarity: domain.TakeawayNegative, Category: domain.TakeawayTooling, Scope: scope,
		Trigger: "When the client runs", Recommendation: recommendation, Confidence: 0.6,
		Origin: domain.TakeawayOriginAgent, Session: "native-1", Harness: "claude",
		Evidence: []domain.TakeawayEvidence{{Kind: domain.TakeawayEvidenceCommit, ID: "0123456789abcdef0123456789abcdef01234567"}},
	}, time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("takeaway: %v", err)
	}
	return takeaway
}

func TestTakeawayStoreOverHTTP(t *testing.T) {
	// Arrange
	f := newSessionClientFixture(t, directURL)
	ctx := context.Background()
	takeaway := clientTakeaway(t, "demo", "Retry the flaky step once")
	global := clientTakeaway(t, "", "Prefer small commits")
	// Act
	created, err := f.client.CreateTakeaway(ctx, takeaway)
	_, dupErr := f.client.CreateTakeaway(ctx, takeaway)
	if _, err := f.client.CreateTakeaway(ctx, global); err != nil {
		t.Fatal(err)
	}
	// Assert
	if err != nil || created.ID != takeaway.ID {
		t.Fatalf("create = %+v, %v", created, err)
	}
	if dupErr != nil {
		// The client's keyed create is not a replay of the first one.
		if !errors.Is(dupErr, domain.ErrConflict) {
			t.Fatalf("duplicate create = %v, want ErrConflict", dupErr)
		}
	}
	got, err := f.client.GetTakeaway(ctx, "demo", takeaway.ID)
	if err != nil || got.Recommendation != takeaway.Recommendation {
		t.Fatalf("get = %+v, %v", got, err)
	}
	if _, err := f.client.GetTakeaway(ctx, "elsewhere", takeaway.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("get in another project = %v", err)
	}
	voted, err := f.client.MutateTakeaway(ctx, "demo", takeaway.ID, got.UpdatedAt, func(t *domain.Takeaway) error {
		t.Helpful.Up++
		return nil
	})
	if err != nil || voted.Helpful.Up != 1 || !voted.UpdatedAt.After(got.UpdatedAt) {
		t.Fatalf("vote = %+v, %v", voted, err)
	}
	_, err = f.client.MutateTakeaway(ctx, "demo", takeaway.ID, got.UpdatedAt, func(*domain.Takeaway) error { return nil })
	var conflict *domain.RevisionConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("stale mutate = %v, want revision conflict", err)
	}
	_, err = f.client.MutateTakeaway(ctx, "demo", takeaway.ID, time.Time{}, func(t *domain.Takeaway) error {
		t.Status = domain.TakeawayRetired
		return nil
	})
	var coded *domain.TakeawayError
	if !errors.As(err, &coded) || coded.Code != domain.TakeawayCodeInvalidTransition {
		t.Fatalf("invalid transition = %v, want a TakeawayError", err)
	}
	listed, problems, err := f.client.ListTakeaways(ctx, ports.TakeawayFilter{ProjectID: "demo", IncludeGlobal: true})
	if err != nil || len(problems) != 0 || len(listed) != 2 {
		t.Fatalf("list = %+v %v %v", listed, problems, err)
	}
	only, _, err := f.client.ListTakeaways(ctx, ports.TakeawayFilter{ProjectID: "demo", Limit: 1})
	if err != nil || len(only) != 1 || only[0].ID != takeaway.ID {
		t.Fatalf("limited list = %+v %v", only, err)
	}
	// The server searches the text (GET /v1/takeaways?query=).
	found, err := f.client.SearchTakeaways(ctx, ports.TakeawayFilter{ProjectID: "demo", IncludeGlobal: true}, "flaky or commits")
	if err != nil || len(found) != 2 {
		t.Fatalf("search = %+v, %v", found, err)
	}
	found, err = f.client.SearchTakeaways(ctx, ports.TakeawayFilter{ProjectID: "demo"}, "flaky step")
	if err != nil || len(found) != 1 || found[0].ID != takeaway.ID {
		t.Fatalf("search all words = %+v, %v", found, err)
	}
	if _, err := f.client.SearchTakeaways(ctx, ports.TakeawayFilter{ProjectID: "demo"}, "  "); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("empty search = %v", err)
	}
}

func TestProposalStoreOverHTTP(t *testing.T) {
	// Arrange
	f := newSessionClientFixture(t, directURL)
	ctx := context.Background()
	proposal := domain.Proposal{
		ProjectID: "demo", Kind: domain.ProposalNote, Rule: "readme", Confidence: 0.5,
		ConnectionID: "gh-example", ExternalID: "example/repo#1", Title: "Document the setup", Body: "Synthetic.",
	}
	// Act
	stored, err := f.client.Put(ctx, proposal)
	// Assert
	if err != nil || stored.ID == "" || stored.Status != domain.ProposalPending || stored.PayloadHash == "" {
		t.Fatalf("put = %+v, %v", stored, err)
	}
	again, err := f.client.Put(ctx, proposal)
	if err != nil || !again.UpdatedAt.Equal(stored.UpdatedAt) {
		t.Fatalf("repeat put = %+v, %v", again, err)
	}
	until := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	if snoozed, err := f.client.SetSnooze(ctx, "demo", stored.ID, until); err != nil || !snoozed.SnoozedUntil.Equal(until) {
		t.Fatalf("snooze = %+v, %v", snoozed, err)
	}
	listed, err := f.client.List(ctx, "demo", ports.ProposalListOptions{Statuses: []domain.ProposalStatus{domain.ProposalPending}})
	if err != nil || len(listed) != 1 {
		t.Fatalf("list = %+v, %v", listed, err)
	}
	revision, err := f.client.AppendNote(ctx, domain.Note{ProjectID: "demo", Title: "From the proposal", Body: "b"})
	if err != nil {
		t.Fatal(err)
	}
	notes, err := f.client.ListNotes(ctx, "demo")
	if err != nil || len(notes) != 1 {
		t.Fatalf("notes = %+v, %v (revision %v)", notes, err, revision)
	}
	promoted, err := f.client.SetStatus(ctx, "demo", stored.ID, domain.ProposalPromoted, notes[0].ID)
	if err != nil || promoted.Status != domain.ProposalPromoted || promoted.PromotedRecordID != notes[0].ID {
		t.Fatalf("promote = %+v, %v", promoted, err)
	}
	if _, err := f.client.DismissProposal(ctx, "demo", stored.ID, "late"); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("dismiss promoted = %v, want ErrConflict", err)
	}
	reopened, err := f.client.ReopenProposal(ctx, "demo", stored.ID, notes[0].ID)
	if err != nil || reopened.Status != domain.ProposalPending {
		t.Fatalf("reopen = %+v, %v", reopened, err)
	}
	dismissed, err := f.client.DismissProposal(ctx, "demo", stored.ID, "not needed")
	if err != nil || dismissed.Status != domain.ProposalDismissed || dismissed.DismissReason != "not needed" {
		t.Fatalf("dismiss = %+v, %v", dismissed, err)
	}
	if got, err := f.client.Get(ctx, "demo", stored.ID); err != nil || got.Status != domain.ProposalDismissed {
		t.Fatalf("get = %+v, %v", got, err)
	}
}

func TestRecordRelationsOverHTTP(t *testing.T) {
	// Arrange
	f := newSessionClientFixture(t, directURL)
	ctx := context.Background()
	if _, err := f.client.AppendNote(ctx, domain.Note{ProjectID: "demo", Title: "target", Body: "b"}); err != nil {
		t.Fatal(err)
	}
	notes, err := f.client.ListNotes(ctx, "demo")
	if err != nil || len(notes) != 1 {
		t.Fatalf("notes = %+v, %v", notes, err)
	}
	target := notes[0].ID
	// Act: a create carries its relations along.
	if _, err := f.client.AppendDecision(ctx, domain.Decision{ProjectID: "demo", Title: "Use the target",
		Status: domain.DecisionAccepted, Relations: domain.RelationList{{Target: target, Relation: domain.RelationDependsOn}}}); err != nil {
		t.Fatal(err)
	}
	decisions, err := f.client.ListDecisions(ctx, "demo")
	// Assert
	if err != nil || len(decisions) != 1 || len(decisions[0].Relations) != 1 || decisions[0].Relations[0].Target != target {
		t.Fatalf("decisions = %+v, %v", decisions, err)
	}
	changed, err := f.client.SetRecordRelations(ctx, "demo", "decision", decisions[0].ID, domain.RelationList{})
	if err != nil || !changed {
		t.Fatalf("clear = %v, %v", changed, err)
	}
	unchanged, err := f.client.SetRecordRelations(ctx, "demo", "decision", decisions[0].ID, nil)
	if err != nil || unchanged {
		t.Fatalf("clear again = %v, %v", unchanged, err)
	}
	if _, err := f.client.SetRecordRelations(ctx, "demo", "decision", decisions[0].ID,
		domain.RelationList{{Target: "note_00000000000000000000aaaa", Relation: domain.RelationRelatesTo}}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing target = %v, want ErrNotFound", err)
	}
}

func TestFetchPolicyMarksARefusedCredential(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		// Arrange
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":{"code":"denied","message":"denied"}}`))
		}))
		client, err := New(Config{BaseURL: server.URL, Token: "synthetic-token"})
		if err != nil {
			t.Fatal(err)
		}
		// Act
		_, fetchErr := client.FetchPolicy(context.Background())
		server.Close()
		// Assert
		if !errors.Is(fetchErr, ports.ErrPolicyAuth) {
			t.Fatalf("status %d: FetchPolicy = %v, want ports.ErrPolicyAuth", status, fetchErr)
		}
	}
}

func TestCreatedIDsAreABoundedLRU(t *testing.T) {
	// Arrange
	var ids createdIDs
	planned := func(i int) string { return fmt.Sprintf("note-2026-12-01-n%d", i) }
	server := func(i int) string { return fmt.Sprintf("note_%024x", i) }
	for i := range maxCreatedIDs {
		ids.remember(planned(i), server(i))
	}
	// Act: touch the oldest, then overflow by one.
	touched := ids.resolve(planned(0))
	ids.remember(planned(maxCreatedIDs), server(maxCreatedIDs))
	// Assert: the least recently used entry (1) went; a miss is the id itself.
	if touched != server(0) || ids.resolve(planned(0)) != server(0) {
		t.Fatalf("touched entry = %q", ids.resolve(planned(0)))
	}
	if got := ids.resolve(planned(1)); got != planned(1) {
		t.Fatalf("evicted entry = %q, want the id as given", got)
	}
	if got := ids.resolve(planned(maxCreatedIDs)); got != server(maxCreatedIDs) {
		t.Fatalf("newest entry = %q", got)
	}
	if ids.order.Len() != maxCreatedIDs || len(ids.ids) != maxCreatedIDs {
		t.Fatalf("size = %d/%d, want %d", ids.order.Len(), len(ids.ids), maxCreatedIDs)
	}
}

// TestRecordListingPagesThroughRelations: a project with more relations than
// one page is read in full, one relation listing per record kind, with the
// kind filter on the server and no hard cap.
func TestRecordListingPagesThroughRelations(t *testing.T) {
	// Arrange: one note relates to listPageSize+7 other notes.
	const total = listPageSize + 7
	source := fmt.Sprintf("note_%024x", 0)
	var relationRequests, requests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/projects/demo/notes":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{{"id": source, "projectId": "demo", "title": "t", "body": "b", "revision": 1}}})
		case "/v1/relations":
			relationRequests++
			if r.URL.Query().Get("sourceKind") != "note" {
				t.Errorf("relation listing without the kind filter: %s", r.URL.RawQuery)
			}
			var offset int
			_, _ = fmt.Sscan(r.URL.Query().Get("offset"), &offset)
			items := []map[string]any{}
			for i := offset; i < min(offset+listPageSize, total); i++ {
				items = append(items, map[string]any{"id": i + 1, "fromId": source, "toId": fmt.Sprintf("note_%024x", i+1),
					"relation": "relates_to", "status": "pending"})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	client, err := New(Config{BaseURL: server.URL, Token: "synthetic-token", Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	// Act
	notes, err := client.ListNotes(context.Background(), "demo")
	// Assert: two relation pages, one record page.
	if err != nil || len(notes) != 1 || len(notes[0].Relations) != total {
		t.Fatalf("notes = %d, %v", len(notes), err)
	}
	if relationRequests != 2 || requests != 3 {
		t.Fatalf("requests = %d (relations %d), want 3 (2)", requests, relationRequests)
	}
}
