package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Takeaway review, relation judging and proposal promotion work against a
// server (S4 §8, §13 acceptance 7): the CLI talks to the real HTTP API over
// the memory store through the server-mode config. Synthetic data only.

func serverTakeaway(t *testing.T, projectID, recommendation string) map[string]any {
	t.Helper()
	takeaway, err := domain.NewTakeaway(domain.TakeawayDraft{
		ProjectID: projectID, Polarity: domain.TakeawayPositive, Category: domain.TakeawayTooling,
		Scope: domain.TakeawayScopeProject, Trigger: "When the CLI runs", Recommendation: recommendation,
		Confidence: 0.7, Origin: domain.TakeawayOriginHuman,
		Evidence: []domain.TakeawayEvidence{{Kind: domain.TakeawayEvidenceCommit, ID: "0123456789abcdef0123456789abcdef01234567"}},
	}, time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(takeaway)
	body := map[string]any{}
	_ = json.Unmarshal(raw, &body)
	body["visibility"] = "project"
	return body
}

func TestTakeawayReviewAgainstServer(t *testing.T) {
	// Arrange
	server := newOutboxServer(t)
	cli := newOutboxCLI(t, server)
	takeaway := serverTakeaway(t, "demo", "Pin the formatter version")
	server.call(http.MethodPost, "/v1/takeaways", takeaway, nil)
	id := takeaway["id"].(string)
	// Act
	listCode, listOut, listErr := runForTest(t, "takeaway", "list", "--project", "demo", "--config", cli.cfgPath)
	acceptCode, _, acceptErr := runForTest(t, "takeaway", "accept", id, "--config", cli.cfgPath)
	promoteCode, _, promoteErr := runForTest(t, "takeaway", "promote", id, "--global", "--config", cli.cfgPath)
	// Assert
	if listCode != 0 || !strings.Contains(listOut, id) {
		t.Fatalf("takeaway list = %d %q %q", listCode, listOut, listErr)
	}
	if acceptCode != 0 || promoteCode != 0 {
		t.Fatalf("accept = %d %q; promote = %d %q", acceptCode, acceptErr, promoteCode, promoteErr)
	}
	var stored struct {
		Status string `json:"status"`
	}
	server.call(http.MethodGet, "/v1/takeaways/"+id, nil, &stored)
	if stored.Status != "accepted" {
		t.Fatalf("status on the server = %q, want accepted", stored.Status)
	}
	var global struct {
		Items []struct {
			Scope     string `json:"scope"`
			CreatedBy string `json:"createdBy"`
		} `json:"items"`
	}
	server.call(http.MethodGet, "/v1/takeaways?scope=global", nil, &global)
	if len(global.Items) != 1 || global.Items[0].CreatedBy == "" {
		t.Fatalf("global copies = %+v", global.Items)
	}
}

func TestRelationJudgeAgainstServer(t *testing.T) {
	// Arrange: a decision with a pending relation to a note.
	server := newOutboxServer(t)
	cli := newOutboxCLI(t, server)
	var note, decision struct {
		ID string `json:"id"`
	}
	server.call(http.MethodPost, "/v1/projects/demo/notes", map[string]any{"title": "Cache layout", "body": "b", "visibility": "project"}, &note)
	server.call(http.MethodPost, "/v1/projects/demo/decisions", map[string]any{"title": "Use the cache", "visibility": "project"}, &decision)
	server.call(http.MethodPost, "/v1/relations", map[string]any{"projectId": "demo", "id": decision.ID,
		"relations": []map[string]any{{"target": note.ID, "relation": "depends_on", "status": "pending"}}}, nil)
	// Act
	listCode, listOut, listErr := runForTest(t, "relation", "list", "demo", "--pending", "--config", cli.cfgPath)
	judgeCode, _, judgeErr := runForTest(t, "relation", "judge", decision.ID, note.ID, "--verdict", "depends_on",
		"--reason", "checked by hand", "--project", "demo", "--config", cli.cfgPath)
	// Assert
	if listCode != 0 || !strings.Contains(listOut, note.ID) {
		t.Fatalf("relation list = %d %q %q", listCode, listOut, listErr)
	}
	if judgeCode != 0 {
		t.Fatalf("relation judge = %d %q", judgeCode, judgeErr)
	}
	var relations struct {
		Items []struct {
			Status string `json:"status"`
		} `json:"items"`
	}
	server.call(http.MethodGet, "/v1/relations?project=demo&source="+decision.ID, nil, &relations)
	if len(relations.Items) != 1 || relations.Items[0].Status != "accepted" {
		t.Fatalf("relations on the server = %+v", relations.Items)
	}
}

func TestProposalPromoteAgainstServer(t *testing.T) {
	// Arrange: a pending proposal of the logged-in user.
	server := newOutboxServer(t)
	cli := newOutboxCLI(t, server)
	proposal := domain.Proposal{
		SchemaVersion: domain.ProposalSchemaVersion, ProjectID: "demo", Kind: domain.ProposalNote, Rule: "readme",
		Confidence: 0.6, ConnectionID: "gh-example", ExternalID: "example/repo#3", Title: "Document the cache",
		Body: "Synthetic proposal body.", Status: domain.ProposalPending,
	}
	proposal.ID = domain.ProposalID(proposal.ProjectID, proposal.ConnectionID, proposal.ExternalID)
	proposal.PayloadHash = proposal.ComputePayloadHash()
	server.call(http.MethodPut, "/v1/proposals/"+proposal.ID, proposal, nil)
	// Act
	code, stdout, stderr := runForTest(t, "promote", proposal.ID, "--project", "demo", "--yes", "--config", cli.cfgPath)
	// Assert
	if code != 0 {
		t.Fatalf("promote = %d %q %q", code, stdout, stderr)
	}
	var stored domain.Proposal
	server.call(http.MethodGet, "/v1/proposals/"+proposal.ID+"?project=demo", nil, &stored)
	if stored.Status != domain.ProposalPromoted || stored.PromotedRecordID == "" {
		t.Fatalf("proposal on the server = %+v", stored)
	}
	var notes struct {
		Items []struct {
			ID         string `json:"id"`
			Title      string `json:"title"`
			CreatedBy  string `json:"createdBy"`
			Visibility string `json:"visibility"`
		} `json:"items"`
	}
	server.call(http.MethodGet, "/v1/projects/demo/notes", nil, &notes)
	if len(notes.Items) != 1 || notes.Items[0].ID != stored.PromotedRecordID || notes.Items[0].CreatedBy == "" || notes.Items[0].Visibility == "" {
		t.Fatalf("promoted notes = %+v", notes.Items)
	}
	// The id promote printed is the server's, so a second process (a new
	// client with an empty id map) can use it.
	if !domain.IsServerRecordID(stored.PromotedRecordID) || !strings.Contains(stdout, stored.PromotedRecordID) {
		t.Fatalf("promote printed %q, want the server id %s", stdout, stored.PromotedRecordID)
	}
	showCode, showOut, showErr := runForTest(t, "record", "show", stored.PromotedRecordID, "--project", "demo", "--config", cli.cfgPath)
	if showCode != 0 || !strings.Contains(showOut, "Document the cache") {
		t.Fatalf("record show in a second process = %d %q %q", showCode, showOut, showErr)
	}
}

func TestMCPReflectAndJudgeAgainstServer(t *testing.T) {
	// Arrange: a takeaway and a pending relation on the server.
	server := newOutboxServer(t)
	cli := newOutboxCLI(t, server)
	takeaway := serverTakeaway(t, "demo", "Read the pack before submitting")
	server.call(http.MethodPost, "/v1/takeaways", takeaway, nil)
	var note, decision struct {
		ID string `json:"id"`
	}
	server.call(http.MethodPost, "/v1/projects/demo/notes", map[string]any{"title": "Pack layout", "body": "b", "visibility": "project"}, &note)
	server.call(http.MethodPost, "/v1/projects/demo/decisions", map[string]any{"title": "Use the pack", "visibility": "project"}, &decision)
	server.call(http.MethodPost, "/v1/relations", map[string]any{"projectId": "demo", "id": decision.ID,
		"relations": []map[string]any{{"target": note.ID, "relation": "depends_on", "status": "pending"}}}, nil)
	// Act
	code, responses, stderr := runMCPForTest(t, cli.cfgPath,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`,
		mcpToolCall(2, "brain_reflect", `{"action":"list","project":"demo"}`),
		mcpToolCall(3, "brain_judge", `{"action":"list","project":"demo","status":"pending"}`),
	)
	// Assert: stdout holds only protocol messages (runMCPForTest parses every line).
	if code != 0 || len(responses) != 3 {
		t.Fatalf("mcp = %d, %d responses, stderr %q", code, len(responses), stderr)
	}
	for i, id := range []string{takeaway["id"].(string), note.ID} {
		result := mcpResult(t, responses[i+1])
		raw, _ := json.Marshal(result)
		if result["isError"] == true || !strings.Contains(string(raw), id) {
			t.Fatalf("tool %d = %s", i+2, raw)
		}
	}
}
