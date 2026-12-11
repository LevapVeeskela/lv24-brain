package serverstore

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
)

// Program writes through the HTTP API on the memory store and PostgreSQL:
// the verdict of a relation list write is the server's, and deleting a
// project takes its takeaways, proposals and relations along. Synthetic
// identities and text only.

func TestRelationListVerdictsAreStampedMemory(t *testing.T) {
	runRelationListVerdictStamp(t, httpapi.NewMemoryStore())
}

func TestRelationListVerdictsAreStampedPostgres(t *testing.T) {
	runRelationListVerdictStamp(t, newTestStore(t))
}

type stampedRelation struct {
	ToID      string    `json:"toId"`
	Relation  string    `json:"relation"`
	Status    string    `json:"status"`
	JudgedAt  time.Time `json:"judgedAt"`
	VerdictBy string    `json:"verdictBy"`
}

func runRelationListVerdictStamp(t *testing.T, store httpapi.Store) {
	// Arrange: three records of the owner.
	_, f := newWalkFixture(t, store)
	var records []string
	for _, record := range f.records {
		if record.kind != "note" {
			records = append(records, record.id)
		}
	}
	source, accepted, pending := records[0], records[1], records[2]
	forged := "2020-01-01T00:00:00Z"
	post := func(relations []map[string]any) map[string]stampedRelation {
		t.Helper()
		payload := f.call(http.MethodPost, "/v1/relations", map[string]any{"projectId": walkProject, "id": source, "relations": relations}, "owner", http.StatusOK)
		var body struct {
			Items []stampedRelation `json:"items"`
		}
		if err := json.Unmarshal(payload, &body); err != nil {
			t.Fatalf("decode: %v", err)
		}
		out := map[string]stampedRelation{}
		for _, item := range body.Items {
			out[item.ToID] = item
		}
		return out
	}
	start := time.Now().UTC().Add(-time.Minute)

	// Act: a client claims an old human verdict (a pending row with a verdict
	// is refused by the domain rule already).
	first := post([]map[string]any{
		{"target": accepted, "relation": "relates_to", "status": "accepted", "verdictBy": "human", "judgedAt": forged},
		{"target": pending, "relation": "relates_to", "status": "pending"},
	})
	// The same list again, and then an agent-declared verdict.
	again := post([]map[string]any{
		{"target": accepted, "relation": "relates_to", "status": "accepted", "verdictBy": "human", "judgedAt": forged},
		{"target": pending, "relation": "relates_to", "status": "pending"},
	})
	agent := post([]map[string]any{
		{"target": accepted, "relation": "relates_to", "status": "rejected", "verdictBy": "agent", "judgedAt": forged},
		{"target": pending, "relation": "relates_to", "status": "pending"},
	})

	// Assert: the server's clock and the caller decide the verdict.
	if got := first[accepted]; got.VerdictBy != "human" || got.JudgedAt.Before(start) {
		t.Fatalf("accepted row = %+v, want the server's time", got)
	}
	if got := first[pending]; got.VerdictBy != "" || !got.JudgedAt.IsZero() {
		t.Fatalf("pending row = %+v, want no verdict", got)
	}
	if got := again[accepted]; !got.JudgedAt.Equal(first[accepted].JudgedAt) || got.VerdictBy != "human" {
		t.Fatalf("unchanged row = %+v, want the stored verdict kept", got)
	}
	if got := agent[accepted]; got.Status != "rejected" || got.VerdictBy != "agent" || got.JudgedAt.Before(start) {
		t.Fatalf("agent verdict = %+v", got)
	}
	f.call(http.MethodPost, "/v1/relations", map[string]any{"projectId": walkProject, "id": source, "relations": []map[string]any{
		{"target": accepted, "relation": "relates_to", "status": "accepted", "verdictBy": "robot"},
	}}, "owner", http.StatusBadRequest)
}

func TestProjectDeleteTakesItsProgramAlongMemory(t *testing.T) {
	runProjectDeleteTakesProgram(t, httpapi.NewMemoryStore())
}

func TestProjectDeleteTakesItsProgramAlongPostgres(t *testing.T) {
	runProjectDeleteTakesProgram(t, newTestStore(t))
}

func runProjectDeleteTakesProgram(t *testing.T, store httpapi.Store) {
	// Arrange: the restricted walk project with a project takeaway, a
	// relation and a proposal; outsider is a member without access to it.
	_, f := newWalkFixture(t, store)
	f.createWalkRelations()
	takeaway := walkTakeawayBody(t, walkProject, "Keep the restricted lesson inside", time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	body := map[string]any{}
	raw, _ := json.Marshal(takeaway)
	_ = json.Unmarshal(raw, &body)
	body["visibility"] = "project"
	f.call(http.MethodPost, "/v1/takeaways", body, "owner", http.StatusCreated)
	proposalID := f.createWalkProposal()
	listed := func(actor, path string) []string {
		t.Helper()
		status, payload := f.request(http.MethodGet, path, nil, actor)
		if status != http.StatusOK {
			return nil
		}
		return itemField(t, payload, "id")
	}
	if slices.Contains(listed("outsider", "/v1/takeaways?limit=500"), takeaway.ID) {
		t.Fatal("outsider sees the restricted takeaway before the delete")
	}

	// Act: the admin deletes the project.
	f.call(http.MethodDelete, "/v1/projects/"+walkProject, nil, "admin", http.StatusNoContent)

	// Assert: nothing of it is listed to anyone, before or after the id is
	// used again.
	for _, actor := range []string{"outsider", "owner", "admin"} {
		if slices.Contains(listed(actor, "/v1/takeaways?limit=500"), takeaway.ID) {
			t.Fatalf("%s sees the deleted project's takeaway", actor)
		}
	}
	f.call(http.MethodPost, "/v1/projects", map[string]any{"id": walkProject, "name": walkProject}, "admin", http.StatusCreated)
	for _, actor := range []string{"outsider", "owner", "admin"} {
		if slices.Contains(listed(actor, "/v1/takeaways?limit=500&includeGlobal=true&project="+walkProject), takeaway.ID) {
			t.Fatalf("%s sees an old takeaway under the re-created id", actor)
		}
		if ids := listed(actor, "/v1/relations?project="+walkProject); len(ids) != 0 {
			t.Fatalf("%s sees %d old relations under the re-created id", actor, len(ids))
		}
	}
	if ids := listed("owner", "/v1/proposals?project="+walkProject); slices.Contains(ids, proposalID) {
		t.Fatal("the owner's old proposal came back under the re-created id")
	}
}
