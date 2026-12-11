package serverstore

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// The read routes of relations, takeaways and proposals (S4 §8) in the
// visibility route walk, on the memory store and PostgreSQL, with the actors
// and records of newWalkFixture:
//
//   - a relation is seen only when the actor sees both of its records, so a
//     relation to a private record of the owner never shows for "other";
//   - a project takeaway follows the knowledge rule (sees); a global one has
//     no project gate;
//   - a proposal is seen by its owner and an admin only.

// programWalkRoutes are the program read routes; runVisibilityRouteWalk
// counts them as decided.
var programWalkRoutes = map[string]bool{
	"GET /v1/relations":      true,
	"GET /v1/relations/{id}": true,
	"GET /v1/takeaways":      true,
	"GET /v1/takeaways/{id}": true,
	"GET /v1/proposals":      true,
	"GET /v1/proposals/{id}": true,
}

func TestProgramRouteWalkMemory(t *testing.T) {
	runProgramRouteWalk(t, httpapi.NewMemoryStore())
}

func TestProgramRouteWalkPostgres(t *testing.T) {
	runProgramRouteWalk(t, newTestStore(t))
}

type walkRelation struct {
	id     int64
	source walkRecord
	target walkRecord
}

type walkTakeaway struct {
	id         string
	global     bool
	visibility domain.Visibility
}

func runProgramRouteWalk(t *testing.T, store httpapi.Store) {
	// Arrange
	api, f := newWalkFixture(t, store)
	for route := range programWalkRoutes {
		if !slices.Contains(api.Routes(), route) {
			t.Fatalf("walk for %q, but the API no longer registers it", route)
		}
	}
	relations := f.createWalkRelations()
	takeaways := f.createWalkTakeaways()
	ownerID := f.userID("owner")
	proposalID := f.createWalkProposal()

	// Act + Assert: relations.
	for _, relation := range relations {
		for _, actor := range walkActors {
			want := actor != "outsider" && sees(actor, relation.source.visibility) && sees(actor, relation.target.visibility)
			name := fmt.Sprintf("relation %s(%s)->%s(%s)|%s", relation.source.kind, relation.source.visibility,
				relation.target.kind, relation.target.visibility, actor)
			status, payload := f.request(http.MethodGet, fmt.Sprintf("/v1/relations/%d", relation.id), nil, actor)
			if got := status == http.StatusOK; got != want || (status != http.StatusOK && status != http.StatusNotFound) {
				t.Errorf("%s: GET by id status %d, want found %v", name, status, want)
			}
			for _, query := range []string{"source=" + relation.source.id, "target=" + relation.target.id, ""} {
				status, payload = f.request(http.MethodGet, "/v1/relations?project="+walkProject+"&"+query, nil, actor)
				found := status == http.StatusOK && strings.Contains(string(payload), fmt.Sprintf(`"id":%d,`, relation.id))
				if found != want {
					t.Errorf("%s: list ?%s found = %v (status %d), want %v", name, query, found, status, want)
				}
				if !want && status == http.StatusOK && (strings.Contains(string(payload), relation.target.id) && !sees(actor, relation.target.visibility) ||
					strings.Contains(string(payload), relation.source.id) && !sees(actor, relation.source.visibility)) {
					t.Errorf("%s: list ?%s names a record the actor cannot see: %s", name, query, payload)
				}
			}
		}
	}

	// Act + Assert: takeaways.
	for _, takeaway := range takeaways {
		for _, actor := range walkActors {
			want := sees(actor, takeaway.visibility)
			if takeaway.global && takeaway.visibility != domain.VisibilityPrivate {
				want = true
			}
			name := fmt.Sprintf("takeaway global=%v %s|%s", takeaway.global, takeaway.visibility, actor)
			status, _ := f.request(http.MethodGet, "/v1/takeaways/"+takeaway.id, nil, actor)
			if got := status == http.StatusOK; got != want || (status != http.StatusOK && status != http.StatusNotFound) {
				t.Errorf("%s: GET status %d, want found %v", name, status, want)
			}
			status, payload := f.request(http.MethodGet, "/v1/takeaways?limit=500", nil, actor)
			if found := status == http.StatusOK && slices.Contains(itemField(t, payload, "id"), takeaway.id); found != want {
				t.Errorf("%s: list all found = %v (status %d), want %v", name, found, status, want)
			}
			wantProject := want && actor != "outsider"
			status, payload = f.request(http.MethodGet, "/v1/takeaways?includeGlobal=true&limit=500&project="+walkProject, nil, actor)
			if found := status == http.StatusOK && slices.Contains(itemField(t, payload, "id"), takeaway.id); found != wantProject {
				t.Errorf("%s: project list found = %v (status %d), want %v", name, found, status, wantProject)
			}
		}
	}

	// Act + Assert: proposals.
	for _, actor := range walkActors {
		want := actor == "owner" || actor == "admin"
		status, payload := f.request(http.MethodGet, "/v1/proposals?project="+walkProject+"&user="+ownerID, nil, actor)
		if found := status == http.StatusOK && slices.Contains(itemField(t, payload, "id"), proposalID); found != want {
			t.Errorf("proposal list as %s: found = %v (status %d), want %v", actor, found, status, want)
		}
		status, _ = f.request(http.MethodGet, "/v1/proposals/"+proposalID+"?project="+walkProject+"&user="+ownerID, nil, actor)
		if found := status == http.StatusOK; found != want {
			t.Errorf("proposal get as %s: status %d, want found %v", actor, status, want)
		}
		status, payload = f.request(http.MethodGet, "/v1/proposals?project="+walkProject, nil, actor)
		if found := status == http.StatusOK && slices.Contains(itemField(t, payload, "id"), proposalID); found != (actor == "owner") {
			t.Errorf("own proposal list as %s: found = %v (status %d)", actor, found, status)
		}
	}

	// Act + Assert: the owner's own data through tokens limited to projects.
	// Ownership lifts the visibility rule only: the allow-list and the ban
	// on global takeaways still apply.
	f.call(http.MethodPost, "/v1/projects", map[string]any{"id": walkProject + "_other", "name": walkProject + "_other"}, "admin", http.StatusCreated)
	f.tokens["owner-here"] = limitedWalkToken(t, store, ownerID, walkProject)
	f.tokens["owner-elsewhere"] = limitedWalkToken(t, store, ownerID, walkProject+"_other")
	for _, actor := range []string{"owner-here", "owner-elsewhere"} {
		here := actor == "owner-here"
		for _, relation := range relations {
			status, _ := f.request(http.MethodGet, fmt.Sprintf("/v1/relations/%d", relation.id), nil, actor)
			if (status == http.StatusOK) != here {
				t.Errorf("relation %d as %s: status %d, want found %v", relation.id, actor, status, here)
			}
		}
		status, payload := f.request(http.MethodGet, "/v1/relations?project="+walkProject, nil, actor)
		if found := status == http.StatusOK && len(itemField(t, payload, "toId")) > 0; found != here {
			t.Errorf("relation list as %s: found = %v (status %d)", actor, found, status)
		}
		for _, takeaway := range takeaways {
			want := here && !takeaway.global
			status, _ := f.request(http.MethodGet, "/v1/takeaways/"+takeaway.id, nil, actor)
			if (status == http.StatusOK) != want || (status != http.StatusOK && status != http.StatusNotFound) {
				t.Errorf("takeaway global=%v %s as %s: GET status %d, want found %v", takeaway.global, takeaway.visibility, actor, status, want)
			}
			for _, query := range []string{"", "&includeGlobal=true&project=" + walkProject, "&query=walk"} {
				status, payload := f.request(http.MethodGet, "/v1/takeaways?limit=500"+query, nil, actor)
				if found := status == http.StatusOK && slices.Contains(itemField(t, payload, "id"), takeaway.id); found != want {
					t.Errorf("takeaway global=%v %s as %s: list %q found = %v (status %d), want %v",
						takeaway.global, takeaway.visibility, actor, query, found, status, want)
				}
			}
		}
		status, payload = f.request(http.MethodGet, "/v1/proposals?project="+walkProject, nil, actor)
		if found := status == http.StatusOK && slices.Contains(itemField(t, payload, "id"), proposalID); found != here {
			t.Errorf("own proposal list as %s: found = %v (status %d)", actor, found, status)
		}
		status, _ = f.request(http.MethodGet, "/v1/proposals/"+proposalID+"?project="+walkProject, nil, actor)
		if (status == http.StatusOK) != here {
			t.Errorf("own proposal get as %s: status %d, want found %v", actor, status, here)
		}
	}
}

// limitedWalkToken issues a token of userID limited to one project.
func limitedWalkToken(t *testing.T, store httpapi.Store, userID, projectID string) string {
	t.Helper()
	raw, hash, display, err := auth.GenerateToken("brain_", 32)
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	if _, err := store.CreateAPIToken(context.Background(), httpapi.APITokenRecord{
		UserID: userID, Name: "walk-limited", Role: domain.RoleMember, Prefix: display, TokenHash: hash,
		ProjectIDs: []string{projectID}, CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("create limited token: %v", err)
	}
	return raw
}

// createWalkRelations links every walk record to a project note anchor and
// the anchor to every record of the other kinds, as the owner.
func (f *walkFixture) createWalkRelations() []walkRelation {
	var anchor walkRecord
	for _, record := range f.records {
		if record.kind == "note" && record.visibility == domain.VisibilityProject {
			anchor = record
		}
	}
	var out []walkRelation
	var anchorTargets []map[string]any
	for _, record := range f.records {
		if record.id == anchor.id {
			continue
		}
		payload := f.call(http.MethodPost, "/v1/relations", map[string]any{
			"projectId": walkProject, "id": record.id,
			"relations": []map[string]any{{"target": anchor.id, "relation": "relates_to"}},
		}, "owner", http.StatusOK)
		out = append(out, walkRelation{id: relationIDTo(f.t, payload, anchor.id), source: record, target: anchor})
		if record.kind != "note" {
			anchorTargets = append(anchorTargets, map[string]any{"target": record.id, "relation": "relates_to"})
		}
	}
	payload := f.call(http.MethodPost, "/v1/relations", map[string]any{
		"projectId": walkProject, "id": anchor.id, "relations": anchorTargets,
	}, "owner", http.StatusOK)
	for _, record := range f.records {
		if record.kind != "note" {
			out = append(out, walkRelation{id: relationIDTo(f.t, payload, record.id), source: anchor, target: record})
		}
	}
	return out
}

func relationIDTo(t *testing.T, payload []byte, target string) int64 {
	t.Helper()
	var body struct {
		Items []struct {
			ID   int64  `json:"id"`
			ToID string `json:"toId"`
		} `json:"items"`
	}
	if err := json.Unmarshal(payload, &body); err != nil {
		t.Fatalf("decode relations: %v; body = %s", err, payload)
	}
	for _, item := range body.Items {
		if item.ToID == target {
			return item.ID
		}
	}
	t.Fatalf("no relation to %s in %s", target, payload)
	return 0
}

// createWalkTakeaways creates project and global takeaways of every
// visibility as the owner (org through the admin's share).
func (f *walkFixture) createWalkTakeaways() []walkTakeaway {
	var out []walkTakeaway
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for i, global := range []bool{false, true} {
		for j, visibility := range walkVisibilities {
			if global && visibility == domain.VisibilityOrg {
				continue
			}
			project := walkProject
			if global {
				project = ""
			}
			takeaway := walkTakeawayBody(f.t, project, fmt.Sprintf("Use the walk check number %d%d", i, j), at)
			create := visibility
			if visibility == domain.VisibilityOrg {
				create = domain.VisibilityProject
			}
			body := map[string]any{}
			raw, _ := json.Marshal(takeaway)
			_ = json.Unmarshal(raw, &body)
			body["visibility"] = string(create)
			f.call(http.MethodPost, "/v1/takeaways", body, "owner", http.StatusCreated)
			if visibility == domain.VisibilityOrg {
				f.call(http.MethodPost, "/v1/takeaways/"+takeaway.ID+"/share", map[string]any{"visibility": "org"}, "admin", http.StatusOK)
			}
			out = append(out, walkTakeaway{id: takeaway.ID, global: global, visibility: visibility})
		}
	}
	return out
}

// walkTakeawayBody builds a valid human takeaway (synthetic text).
func walkTakeawayBody(t *testing.T, projectID, recommendation string, at time.Time) domain.Takeaway {
	t.Helper()
	scope := domain.TakeawayScopeProject
	if projectID == "" {
		scope = domain.TakeawayScopeGlobal
	}
	takeaway, err := domain.NewTakeaway(domain.TakeawayDraft{
		ProjectID: projectID, Polarity: domain.TakeawayPositive, Category: domain.TakeawayTooling, Scope: scope,
		Trigger: "When the walk runs", Recommendation: recommendation, Confidence: 0.7,
		Origin:   domain.TakeawayOriginHuman,
		Evidence: []domain.TakeawayEvidence{{Kind: domain.TakeawayEvidenceCommit, ID: "0123456789abcdef0123456789abcdef01234567"}},
	}, at)
	if err != nil {
		t.Fatalf("takeaway: %v", err)
	}
	return takeaway
}

// createWalkProposal puts one pending proposal as the owner.
func (f *walkFixture) createWalkProposal() string {
	proposal := domain.Proposal{
		SchemaVersion: domain.ProposalSchemaVersion, ProjectID: walkProject, Kind: domain.ProposalDecision,
		Rule: "closed-issue", Confidence: 0.8, ConnectionID: "gh-walk", ExternalID: "walk/repo#issue-1",
		Title: "Adopt a walk budget", Body: "Synthetic proposal.", Status: domain.ProposalPending,
	}
	proposal.ID = domain.ProposalID(proposal.ProjectID, proposal.ConnectionID, proposal.ExternalID)
	proposal.PayloadHash = proposal.ComputePayloadHash()
	f.call(http.MethodPut, "/v1/proposals/"+proposal.ID, proposal, "owner", http.StatusOK)
	return proposal.ID
}

// userID reads an actor's user id.
func (f *walkFixture) userID(actor string) string {
	payload := f.call(http.MethodGet, "/v1/auth/me", nil, actor, http.StatusOK)
	var me struct {
		ID   string `json:"id"`
		User struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	if err := json.Unmarshal(payload, &me); err != nil {
		f.t.Fatalf("decode me: %v", err)
	}
	if me.User.ID != "" {
		return me.User.ID
	}
	return me.ID
}
