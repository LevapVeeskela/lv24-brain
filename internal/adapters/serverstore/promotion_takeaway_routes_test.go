package serverstore

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// The takeaway session filter and the one-call promotion route over HTTP,
// against the memory store and PostgreSQL: the session aliases follow the
// read rule of GET /v1/sessions/{id} and an admin's read of a private
// session is audited; a promotion writes one proposal.promote audit row
// with ids only.

func TestTakeawaySessionAliasRoutesMemory(t *testing.T) {
	runTakeawaySessionAliasRoutes(t, httpapi.NewMemoryStore())
}

func TestTakeawaySessionAliasRoutesPostgres(t *testing.T) {
	runTakeawaySessionAliasRoutes(t, newTestStore(t))
}

// sessionTakeawayBody is a takeaway an agent recorded in a session, as the
// JSON body of POST /v1/takeaways.
func sessionTakeawayBody(t *testing.T, recommendation, session string) (string, map[string]any) {
	t.Helper()
	takeaway, err := domain.NewTakeaway(domain.TakeawayDraft{
		ProjectID: walkProject, Polarity: domain.TakeawayPositive, Category: domain.TakeawayTooling, Scope: domain.TakeawayScopeProject,
		Trigger: "When the walk runs", Recommendation: recommendation, Confidence: 0.7, Origin: domain.TakeawayOriginAgent,
		Session: session, Harness: "claude",
		Evidence: []domain.TakeawayEvidence{{Kind: domain.TakeawayEvidenceCommit, ID: "0123456789abcdef0123456789abcdef01234567"}},
	}, time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("takeaway: %v", err)
	}
	body := map[string]any{}
	raw, _ := json.Marshal(takeaway)
	_ = json.Unmarshal(raw, &body)
	body["visibility"] = "project"
	return takeaway.ID, body
}

func runTakeawaySessionAliasRoutes(t *testing.T, store httpapi.Store) {
	// Arrange: member A's private session 0 and project session 1, each with
	// a takeaway in the work-session form and one in the native form.
	f, sessions := newSessionWalk(t, store)
	both := map[string][]string{}
	for i, session := range sessions[:2] {
		native := []string{"walk-native-0", "walk-native-1"}[i]
		for _, form := range []string{session.id, native} {
			id, body := sessionTakeawayBody(t, "Walk lesson of "+form, form)
			f.call(http.MethodPost, "/v1/takeaways", body, "member-a", http.StatusCreated)
			both[session.id] = append(both[session.id], id)
		}
		slices.Sort(both[session.id])
	}
	list := func(actor, query string) []string {
		t.Helper()
		return slices.Sorted(slices.Values(itemField(t, f.call(http.MethodGet, "/v1/takeaways?project="+walkProject+"&limit=500"+query, nil, actor, http.StatusOK), "id")))
	}
	project, private := sessions[1], sessions[0]

	// Act + Assert: member B reads the project session in both forms.
	for _, query := range []string{"&session=" + project.id, "&session=walk-native-1&harness=claude"} {
		if got := list("member-b", query); !slices.Equal(got, both[project.id]) {
			t.Errorf("member-b %s = %v, want %v", query, got, both[project.id])
		}
	}
	// Member B cannot read the private session: each form matches only the
	// takeaways stored under it, as for an unknown session.
	if got := list("member-b", "&session="+private.id); len(got) != 1 {
		t.Errorf("member-b, private work id = %v, want the one stored form", got)
	}
	// An admin reads the private session in both forms; the read is audited.
	if got := list("admin", "&session=walk-native-0&harness=claude"); !slices.Equal(got, both[private.id]) {
		t.Errorf("admin, private native id = %v, want %v", got, both[private.id])
	}
	if !slices.Contains(f.accessAuditIDs("admin"), private.id) {
		t.Errorf("no access-audit row for the admin's read of %s", private.id)
	}
}

// TestProposalPromotionRouteAuditPostgres: the route writes one
// proposal.promote row naming the project, record kind and id, with no
// proposal text.
func TestProposalPromotionRouteAuditPostgres(t *testing.T) {
	// Arrange
	store := newTestStore(t)
	_, f := newWalkFixture(t, store)
	proposalID := f.createWalkProposal()
	// Act
	payload := f.call(http.MethodPost, "/v1/proposals/"+proposalID+"/promotion", map[string]any{"projectId": walkProject}, "owner", http.StatusCreated)
	f.call(http.MethodPost, "/v1/proposals/"+proposalID+"/promotion", map[string]any{"projectId": walkProject}, "owner", http.StatusOK)
	// Assert
	var answer struct {
		Record struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"record"`
	}
	if err := json.Unmarshal(payload, &answer); err != nil || answer.Record.ID == "" {
		t.Fatalf("promotion answer = %s, %v", payload, err)
	}
	events, err := store.ListAuditEvents(context.Background(), httpapi.AuditFilter{Action: "proposal.promote", Limit: 10})
	if err != nil || len(events) != 1 {
		t.Fatalf("proposal.promote rows = %+v, %v; want one (the replay writes none)", events, err)
	}
	event := events[0]
	want := map[string]any{"project": walkProject, "recordKind": answer.Record.Kind, "recordId": answer.Record.ID}
	if event.EntityKind != "proposal" || event.EntityID != proposalID || len(event.Detail) != len(want) {
		t.Fatalf("audit row = %+v, want proposal %s with %v", event, proposalID, want)
	}
	for key, value := range want {
		if event.Detail[key] != value {
			t.Errorf("detail[%s] = %v, want %v", key, event.Detail[key], value)
		}
	}
	raw, _ := json.Marshal(event)
	for _, text := range []string{"Adopt a walk budget", "Synthetic proposal"} {
		if strings.Contains(string(raw), text) {
			t.Errorf("the audit row carries proposal text %q: %s", text, raw)
		}
	}
}
