package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Relations, takeaways and proposals (S4 §8) over the memory store: the role
// matrix, the visibility and read audit rules, votes, idempotency, stale
// writes and body limits. Synthetic users, projects and text only.

var programClock = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// programTakeaway builds a valid human takeaway of projectID ("" = global).
func programTakeaway(t *testing.T, projectID, recommendation string, origin domain.TakeawayOrigin) domain.Takeaway {
	t.Helper()
	scope := domain.TakeawayScopeProject
	if projectID == "" {
		scope = domain.TakeawayScopeGlobal
	}
	draft := domain.TakeawayDraft{
		ProjectID: projectID, Polarity: domain.TakeawayPositive, Category: domain.TakeawayTooling, Scope: scope,
		Trigger: "When the build runs", Recommendation: recommendation, Confidence: 0.7, Origin: origin,
		Evidence: []domain.TakeawayEvidence{{Kind: domain.TakeawayEvidenceCommit, ID: "0123456789abcdef0123456789abcdef01234567"}},
	}
	if origin != domain.TakeawayOriginHuman {
		draft.Session, draft.Harness = "native-1", "claude"
	}
	takeaway, err := domain.NewTakeaway(draft, programClock)
	if err != nil {
		t.Fatalf("takeaway: %v", err)
	}
	return takeaway
}

// takeawayBody is the create body of takeaway with an optional visibility.
func takeawayBody(takeaway domain.Takeaway, visibility string) map[string]any {
	raw, _ := json.Marshal(takeaway)
	body := map[string]any{}
	_ = json.Unmarshal(raw, &body)
	if visibility != "" {
		body["visibility"] = visibility
	}
	return body
}

// rawRequest sends body with extra headers and returns status, headers and
// payload.
func rawRequest(t *testing.T, url, method, path string, body any, token string, headers map[string]string) (int, http.Header, []byte) {
	t.Helper()
	var reader io.Reader
	switch value := body.(type) {
	case nil:
	case []byte:
		reader = bytes.NewReader(value)
	default:
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, url+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, payload
}

func decodeServerTakeaway(t *testing.T, payload []byte) (domain.Takeaway, string) {
	t.Helper()
	var body struct {
		domain.Takeaway
		Visibility string `json:"visibility"`
	}
	if err := json.Unmarshal(payload, &body); err != nil {
		t.Fatalf("decode takeaway: %v; %s", err, payload)
	}
	return body.Takeaway, body.Visibility
}

func TestProgramRoleMatrix(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	takeaway := programTakeaway(t, "secret", "Pin the toolchain version", domain.TakeawayOriginHuman)
	note := f.note(t, "bob", "source", "project")
	// Act + Assert: a viewer reads, a member writes.
	f.do(t, http.MethodPost, "/v1/takeaways", takeawayBody(takeaway, ""), f.tokens["vera"], http.StatusForbidden)
	f.do(t, http.MethodPost, "/v1/takeaways", takeawayBody(takeaway, ""), f.tokens["bob"], http.StatusCreated)
	f.do(t, http.MethodGet, "/v1/takeaways?project=secret", nil, f.tokens["vera"], http.StatusOK)
	f.do(t, http.MethodPost, "/v1/relations", map[string]any{"projectId": "secret", "id": note, "relations": []any{}},
		f.tokens["vera"], http.StatusForbidden)
	f.do(t, http.MethodGet, "/v1/relations?project=secret", nil, f.tokens["vera"], http.StatusOK)
	proposal := programProposal("secret", "issue-1")
	f.do(t, http.MethodPut, "/v1/proposals/"+proposal.ID, proposal, f.tokens["vera"], http.StatusForbidden)
	f.do(t, http.MethodGet, "/v1/proposals?project=secret", nil, f.tokens["vera"], http.StatusOK)
	f.do(t, http.MethodGet, "/v1/relations", nil, f.tokens["vera"], http.StatusBadRequest)
	f.do(t, http.MethodGet, "/v1/takeaways", nil, "", http.StatusUnauthorized)
}

func TestTakeawayVisibilityDefaultShareAndUnshare(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	takeaway := programTakeaway(t, "secret", "Cache the module downloads", domain.TakeawayOriginHuman)
	// Act: the default is the setting visibility.takeaways (private).
	payload := f.do(t, http.MethodPost, "/v1/takeaways", takeawayBody(takeaway, ""), f.tokens["bob"], http.StatusCreated)
	// Assert
	if _, visibility := decodeServerTakeaway(t, payload); visibility != "private" {
		t.Fatalf("default visibility = %q, want private", visibility)
	}
	f.do(t, http.MethodGet, "/v1/takeaways/"+takeaway.ID, nil, f.tokens["alice"], http.StatusNotFound)
	if strings.Contains(string(f.do(t, http.MethodGet, "/v1/takeaways?project=secret", nil, f.tokens["alice"], http.StatusOK)), takeaway.ID) {
		t.Fatal("alice lists bob's private takeaway")
	}
	// A maintainer that is not the owner cannot share it (it cannot even see it).
	f.do(t, http.MethodPost, "/v1/takeaways/"+takeaway.ID+"/share", map[string]any{"visibility": "project"}, f.tokens["alice"], http.StatusNotFound)
	// The owner shares and unshares; a member cannot give org.
	f.do(t, http.MethodPost, "/v1/takeaways/"+takeaway.ID+"/share", map[string]any{"visibility": "org"}, f.tokens["bob"], http.StatusForbidden)
	f.do(t, http.MethodPost, "/v1/takeaways/"+takeaway.ID+"/share", map[string]any{"visibility": "project"}, f.tokens["bob"], http.StatusOK)
	f.do(t, http.MethodGet, "/v1/takeaways/"+takeaway.ID, nil, f.tokens["alice"], http.StatusOK)
	f.do(t, http.MethodPost, "/v1/takeaways/"+takeaway.ID+"/share", map[string]any{"visibility": "private"}, f.tokens["alice"], http.StatusForbidden)
	f.do(t, http.MethodPost, "/v1/takeaways/"+takeaway.ID+"/share", map[string]any{"visibility": "private"}, f.tokens["bob"], http.StatusOK)
	f.do(t, http.MethodGet, "/v1/takeaways/"+takeaway.ID, nil, f.tokens["alice"], http.StatusNotFound)
	// The setting changes the default for new takeaways.
	f.putSetting(t, f.super, domain.SettingVisibilityTakeaways, "project", http.StatusOK)
	second := programTakeaway(t, "secret", "Run the linters before pushing", domain.TakeawayOriginHuman)
	payload = f.do(t, http.MethodPost, "/v1/takeaways", takeawayBody(second, ""), f.tokens["bob"], http.StatusCreated)
	if _, visibility := decodeServerTakeaway(t, payload); visibility != "project" {
		t.Fatalf("visibility with the setting = %q, want project", visibility)
	}
}

func TestTakeawayVotesOncePerUser(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	takeaway := programTakeaway(t, "secret", "Keep fixtures synthetic", domain.TakeawayOriginHuman)
	f.do(t, http.MethodPost, "/v1/takeaways", takeawayBody(takeaway, "project"), f.tokens["bob"], http.StatusCreated)
	path := "/v1/takeaways/" + takeaway.ID + "/feedback"
	// Act
	f.do(t, http.MethodPost, path, map[string]any{"helpful": true}, f.tokens["bob"], http.StatusOK)
	again := f.do(t, http.MethodPost, path, map[string]any{"helpful": false}, f.tokens["bob"], http.StatusConflict)
	payload := f.do(t, http.MethodPost, path, map[string]any{"helpful": true}, f.tokens["alice"], http.StatusOK)
	// Assert
	requireErrorCode(t, again, takeawayCodeAlreadyVoted)
	stored, _ := decodeServerTakeaway(t, payload)
	if stored.Helpful.Up != 2 || stored.Helpful.Down != 0 {
		t.Fatalf("helpful = %+v, want 2 up", stored.Helpful)
	}
	// A PUT may carry one vote only, and the voter's vote counts once.
	next := stored
	next.Helpful.Up += 2
	requireErrorCode(t, f.do(t, http.MethodPut, "/v1/takeaways/"+takeaway.ID,
		map[string]any{"takeaway": next, "expectedUpdatedAt": stored.UpdatedAt}, f.tokens["alice"], http.StatusBadRequest), "invalid_argument")
	next.Helpful.Up = stored.Helpful.Up + 1
	f.do(t, http.MethodPut, "/v1/takeaways/"+takeaway.ID,
		map[string]any{"takeaway": next, "expectedUpdatedAt": stored.UpdatedAt}, f.tokens["bob"], http.StatusConflict)
}

func TestTakeawayCompareAndSwapAndLifecycle(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	takeaway := programTakeaway(t, "secret", "Write the test first", domain.TakeawayOriginHuman)
	// A client-chosen future time is ignored: the server stamps both times.
	future := programClock.Add(24 * 365 * time.Hour)
	takeaway.CreatedAt, takeaway.UpdatedAt = future, future
	created, _ := decodeServerTakeaway(t, f.do(t, http.MethodPost, "/v1/takeaways", takeawayBody(takeaway, "project"), f.tokens["bob"], http.StatusCreated))
	if !created.CreatedAt.Before(future) || !created.UpdatedAt.Equal(created.CreatedAt) {
		t.Fatalf("created times = %v / %v, want the server's", created.CreatedAt, created.UpdatedAt)
	}
	path := "/v1/takeaways/" + takeaway.ID
	// Act + Assert: a stale write is 409 takeaway_stale with the current revision.
	stale := created
	stale.Confidence = 0.9
	stale.UpdatedAt = future
	requireErrorCode(t, f.do(t, http.MethodPut, path,
		map[string]any{"takeaway": stale, "expectedUpdatedAt": created.UpdatedAt.Add(-time.Hour)}, f.tokens["bob"], http.StatusConflict), takeawayCodeStale)
	payload := f.do(t, http.MethodPut, path, map[string]any{"takeaway": stale, "expectedUpdatedAt": created.UpdatedAt}, f.tokens["bob"], http.StatusOK)
	stored, _ := decodeServerTakeaway(t, payload)
	if stored.Confidence != 0.9 || !stored.UpdatedAt.After(created.UpdatedAt) || !stored.UpdatedAt.Before(future) {
		t.Fatalf("stored = %+v; the client's updatedAt must be ignored", stored)
	}
	// Identity fields are fixed; an invalid transition is coded.
	moved := stored
	moved.ProjectID = "open"
	f.do(t, http.MethodPut, path, map[string]any{"takeaway": moved, "expectedUpdatedAt": stored.UpdatedAt}, f.tokens["bob"], http.StatusBadRequest)
	retired := stored
	retired.Status = domain.TakeawayRetired
	requireErrorCode(t, f.do(t, http.MethodPut, path, map[string]any{"takeaway": retired, "expectedUpdatedAt": stored.UpdatedAt},
		f.tokens["bob"], http.StatusBadRequest), string(domain.TakeawayCodeInvalidTransition))
	// The status route records the trail.
	f.do(t, http.MethodPost, path+"/status", map[string]any{"status": "accepted", "reason": "verified twice"}, f.tokens["alice"], http.StatusOK)
	trail := f.store.takeawayStatusTrail(takeaway.ID)
	if len(trail) != 1 || trail[0].From != domain.TakeawayProposed || trail[0].To != domain.TakeawayAccepted || trail[0].Reason != "verified twice" {
		t.Fatalf("trail = %+v", trail)
	}
}

func TestTakeawayCreateIdempotencyAndLimits(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	takeaway := programTakeaway(t, "secret", "Name the idempotency key", domain.TakeawayOriginHuman)
	key := map[string]string{IdempotencyKeyHeader: "create-1"}
	// Act
	first, _, _ := rawRequest(t, f.url, http.MethodPost, "/v1/takeaways", takeawayBody(takeaway, "project"), f.tokens["bob"], key)
	second, header, _ := rawRequest(t, f.url, http.MethodPost, "/v1/takeaways", takeawayBody(takeaway, "project"), f.tokens["bob"], key)
	stolen, _, _ := rawRequest(t, f.url, http.MethodPost, "/v1/takeaways", takeawayBody(takeaway, "project"), f.tokens["alice"], key)
	unkeyed, _, _ := rawRequest(t, f.url, http.MethodPost, "/v1/takeaways", takeawayBody(takeaway, "project"), f.tokens["bob"], nil)
	huge, _, _ := rawRequest(t, f.url, http.MethodPost, "/v1/takeaways", []byte(`{"id":"`+strings.Repeat("a", 2<<20)+`"}`), f.tokens["bob"], nil)
	// Assert
	if first != http.StatusCreated || second != http.StatusOK || header.Get("Idempotent-Replay") != "true" {
		t.Fatalf("first = %d, second = %d (%v)", first, second, header)
	}
	if stolen != http.StatusConflict || unkeyed != http.StatusConflict {
		t.Fatalf("another user's replay = %d, unkeyed repeat = %d; want 409", stolen, unkeyed)
	}
	// The key is bound to the body: the same key with another body is
	// refused, even for a new takeaway id.
	other := programTakeaway(t, "secret", "Name another idempotency key", domain.TakeawayOriginHuman)
	status, _, payload := rawRequest(t, f.url, http.MethodPost, "/v1/takeaways", takeawayBody(other, "project"), f.tokens["bob"], key)
	if status != http.StatusConflict {
		t.Fatalf("reused key with another body = %d %s", status, payload)
	}
	requireErrorCode(t, payload, idempotencyConflictCode)
	f.do(t, http.MethodGet, "/v1/takeaways/"+other.ID, nil, f.tokens["bob"], http.StatusNotFound)
	if huge != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body = %d", huge)
	}
}

func TestTakeawayReflectionModeOff(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	f.putSetting(t, f.super, domain.SettingReflectionMode, "off", http.StatusOK)
	agent := programTakeaway(t, "secret", "Reflect on the failing step", domain.TakeawayOriginAgent)
	human := programTakeaway(t, "secret", "Reflect by hand", domain.TakeawayOriginHuman)
	// Act + Assert
	requireErrorCode(t, f.do(t, http.MethodPost, "/v1/takeaways", takeawayBody(agent, ""), f.tokens["bob"], http.StatusForbidden), takeawayCodeReflectOff)
	f.do(t, http.MethodPost, "/v1/takeaways", takeawayBody(human, ""), f.tokens["bob"], http.StatusCreated)
}

func TestRelationToAnUnseenRecordLeaksNothing(t *testing.T) {
	// Arrange: bob links his project note to his private note.
	f := newWP6Fixture(t, nil)
	shared := f.note(t, "bob", "shared source", "project")
	private := f.note(t, "bob", "private target", "private")
	aliceNote := f.note(t, "alice", "alice target", "project")
	payload := f.do(t, http.MethodPost, "/v1/relations", map[string]any{"projectId": "secret", "id": shared,
		"relations": []map[string]any{{"target": private, "relation": "relates_to"}}}, f.tokens["bob"], http.StatusOK)
	var created struct {
		Items []struct {
			ID int64 `json:"id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(payload, &created); err != nil || len(created.Items) != 1 {
		t.Fatalf("created = %s", payload)
	}
	relationPath := fmt.Sprintf("/v1/relations/%d", created.Items[0].ID)
	// Act + Assert: alice sees neither the relation nor the record.
	for _, query := range []string{"", "&source=" + shared, "&target=" + private} {
		list := f.do(t, http.MethodGet, "/v1/relations?project=secret"+query, nil, f.tokens["alice"], http.StatusOK)
		if strings.Contains(string(list), private) || strings.Contains(string(list), `"id"`) {
			t.Fatalf("alice list %q = %s", query, list)
		}
	}
	hidden := f.do(t, http.MethodGet, relationPath, nil, f.tokens["alice"], http.StatusNotFound)
	missing := f.do(t, http.MethodGet, "/v1/relations/999999", nil, f.tokens["alice"], http.StatusNotFound)
	if !bytes.Equal(hidden, missing) {
		t.Fatalf("hidden relation answer %s differs from a missing one %s", hidden, missing)
	}
	// A write naming the hidden record answers like a missing record.
	toHidden := f.do(t, http.MethodPost, "/v1/relations", map[string]any{"projectId": "secret", "id": shared,
		"relations": []map[string]any{{"target": private, "relation": "depends_on"}}}, f.tokens["alice"], http.StatusNotFound)
	toMissing := f.do(t, http.MethodPost, "/v1/relations", map[string]any{"projectId": "secret", "id": shared,
		"relations": []map[string]any{{"target": "note_0000000000000000000000ff", "relation": "depends_on"}}}, f.tokens["alice"], http.StatusNotFound)
	if !bytes.Equal(toHidden, toMissing) {
		t.Fatalf("hidden target answer %s differs from a missing one %s", toHidden, toMissing)
	}
	// alice replaces the relations she sees; bob's hidden one stays.
	f.do(t, http.MethodPost, "/v1/relations", map[string]any{"projectId": "secret", "id": shared,
		"relations": []map[string]any{{"target": aliceNote, "relation": "relates_to"}}}, f.tokens["alice"], http.StatusOK)
	mine := f.do(t, http.MethodGet, "/v1/relations?project=secret&source="+shared, nil, f.tokens["bob"], http.StatusOK)
	if !strings.Contains(string(mine), private) || !strings.Contains(string(mine), aliceNote) {
		t.Fatalf("bob's relations after alice's replace = %s", mine)
	}
}

func TestRelationJudgeAndCycle(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	a := f.note(t, "bob", "a", "project")
	b := f.note(t, "bob", "b", "project")
	payload := f.do(t, http.MethodPost, "/v1/relations", map[string]any{"projectId": "secret", "id": a,
		"relations": []map[string]any{{"target": b, "relation": "supersedes"}}}, f.tokens["bob"], http.StatusOK)
	var created struct {
		Changed bool `json:"changed"`
		Items   []struct {
			ID int64 `json:"id"`
		} `json:"items"`
	}
	_ = json.Unmarshal(payload, &created)
	if !created.Changed || len(created.Items) != 1 {
		t.Fatalf("created = %s", payload)
	}
	id := created.Items[0].ID
	// Act
	judged := f.do(t, http.MethodPost, fmt.Sprintf("/v1/relations/%d/judge", id), map[string]any{"verdict": "accepted"}, f.tokens["alice"], http.StatusOK)
	// Assert: the verdict is stored on the same row.
	var relation struct {
		ID        int64  `json:"id"`
		Status    string `json:"status"`
		VerdictBy string `json:"verdictBy"`
	}
	_ = json.Unmarshal(judged, &relation)
	if relation.ID != id || relation.Status != "accepted" || relation.VerdictBy != "human" {
		t.Fatalf("judged = %s", judged)
	}
	// The reverse accepted supersede is a cycle.
	f.do(t, http.MethodPost, "/v1/relations", map[string]any{"projectId": "secret", "id": b,
		"relations": []map[string]any{{"target": a, "relation": "supersedes", "status": "accepted", "verdictBy": "human",
			"judgedAt": programClock}}}, f.tokens["bob"], http.StatusBadRequest)
	// Repeating the same list changes nothing.
	again := f.do(t, http.MethodPost, "/v1/relations", map[string]any{"projectId": "secret", "id": a,
		"relations": []map[string]any{{"target": b, "relation": "supersedes", "status": "accepted", "verdictBy": "human",
			"judgedAt": relationJudgedAt(t, f, a)}}}, f.tokens["bob"], http.StatusOK)
	if strings.Contains(string(again), `"changed":true`) {
		t.Fatalf("repeat = %s", again)
	}
}

func TestRelationJudgeTouchesOnlyTheJudgedVerb(t *testing.T) {
	// Arrange: a -> b as relates_to and supersedes, both pending.
	f := newWP6Fixture(t, nil)
	a := f.note(t, "bob", "a", "project")
	b := f.note(t, "bob", "b", "project")
	payload := f.do(t, http.MethodPost, "/v1/relations", map[string]any{"projectId": "secret", "id": a,
		"relations": []map[string]any{
			{"target": b, "relation": "relates_to", "status": "pending"},
			{"target": b, "relation": "supersedes", "status": "pending"},
		}}, f.tokens["bob"], http.StatusOK)
	var created struct {
		Items []struct {
			ID       int64  `json:"id"`
			Relation string `json:"relation"`
		} `json:"items"`
	}
	_ = json.Unmarshal(payload, &created)
	var supersedes int64
	for _, item := range created.Items {
		if item.Relation == "supersedes" {
			supersedes = item.ID
		}
	}
	if len(created.Items) != 2 || supersedes == 0 {
		t.Fatalf("created = %s", payload)
	}
	// Act: an agent-declared rejection.
	judged := f.do(t, http.MethodPost, fmt.Sprintf("/v1/relations/%d/judge", supersedes),
		map[string]any{"verdict": "rejected", "by": "agent"}, f.tokens["bob"], http.StatusOK)
	// Assert: both rows remain; only the judged one changed.
	if !strings.Contains(string(judged), `"verdictBy":"agent"`) {
		t.Fatalf("judged = %s", judged)
	}
	listed := f.do(t, http.MethodGet, "/v1/relations?project=secret&source="+a, nil, f.tokens["bob"], http.StatusOK)
	var after struct {
		Items []struct {
			Relation string `json:"relation"`
			Status   string `json:"status"`
		} `json:"items"`
	}
	_ = json.Unmarshal(listed, &after)
	if len(after.Items) != 2 {
		t.Fatalf("after the judge = %s; want both verbs", listed)
	}
	for _, item := range after.Items {
		if (item.Relation == "supersedes") != (item.Status == "rejected") {
			t.Fatalf("after the judge = %s", listed)
		}
	}
	// A judge naming an unknown judge is refused.
	f.do(t, http.MethodPost, fmt.Sprintf("/v1/relations/%d/judge", supersedes),
		map[string]any{"verdict": "accepted", "by": "robot"}, f.tokens["bob"], http.StatusBadRequest)
}

func relationJudgedAt(t *testing.T, f wp6Fixture, source string) time.Time {
	t.Helper()
	var body struct {
		Items []struct {
			JudgedAt time.Time `json:"judgedAt"`
		} `json:"items"`
	}
	_ = json.Unmarshal(f.do(t, http.MethodGet, "/v1/relations?project=secret&source="+source, nil, f.tokens["bob"], http.StatusOK), &body)
	if len(body.Items) != 1 {
		t.Fatalf("relations of %s = %+v", source, body)
	}
	return body.Items[0].JudgedAt
}

func programProposal(projectID, external string) domain.Proposal {
	proposal := domain.Proposal{
		SchemaVersion: domain.ProposalSchemaVersion, ProjectID: projectID, Kind: domain.ProposalDecision,
		Rule: "closed-issue", Confidence: 0.8, ConnectionID: "gh-example", ExternalID: "example/repo#" + external,
		Title: "Adopt a retry budget", Body: "Synthetic proposal.", Status: domain.ProposalPending,
	}
	proposal.ID = domain.ProposalID(proposal.ProjectID, proposal.ConnectionID, proposal.ExternalID)
	proposal.PayloadHash = proposal.ComputePayloadHash()
	return proposal
}

func TestProposalsAreOwnedAndPromoted(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	proposal := programProposal("secret", "issue-7")
	f.do(t, http.MethodPut, "/v1/proposals/"+proposal.ID, proposal, f.tokens["bob"], http.StatusOK)
	record := f.note(t, "bob", "promoted note", "project")
	hiddenRecord := f.note(t, "alice", "alice private", "private")
	path := "/v1/proposals/" + proposal.ID
	// Act + Assert: alice has no such proposal, and cannot read bob's.
	if strings.Contains(string(f.do(t, http.MethodGet, "/v1/proposals?project=secret", nil, f.tokens["alice"], http.StatusOK)), proposal.ID) {
		t.Fatal("alice lists bob's proposal")
	}
	f.do(t, http.MethodGet, path+"?project=secret", nil, f.tokens["alice"], http.StatusNotFound)
	f.do(t, http.MethodGet, path+"?project=secret&user="+f.users["bob"].ID, nil, f.tokens["alice"], http.StatusForbidden)
	f.do(t, http.MethodPost, path+"/promote", map[string]any{"projectId": "secret", "recordId": record}, f.tokens["alice"], http.StatusNotFound)
	// A promotion names a record bob can see.
	f.do(t, http.MethodPost, path+"/promote", map[string]any{"projectId": "secret", "recordId": hiddenRecord}, f.tokens["bob"], http.StatusNotFound)
	payload := f.do(t, http.MethodPost, path+"/promote", map[string]any{"projectId": "secret", "recordId": record}, f.tokens["bob"], http.StatusOK)
	var promoted domain.Proposal
	_ = json.Unmarshal(payload, &promoted)
	if promoted.Status != domain.ProposalPromoted || promoted.PromotedRecordID != record {
		t.Fatalf("promoted = %+v", promoted)
	}
	requireErrorCode(t, f.do(t, http.MethodPost, path+"/reject", map[string]any{"projectId": "secret", "reason": "late"}, f.tokens["bob"], http.StatusConflict), "conflict")
	payload = f.do(t, http.MethodPost, path+"/reopen", map[string]any{"projectId": "secret", "recordId": record}, f.tokens["bob"], http.StatusOK)
	var reopened domain.Proposal
	_ = json.Unmarshal(payload, &reopened)
	if reopened.Status != domain.ProposalPending || reopened.PromotedRecordID != "" {
		t.Fatalf("reopened = %+v", reopened)
	}
	// Put of the same payload is idempotent; another project's path is 404.
	f.do(t, http.MethodPut, path, proposal, f.tokens["bob"], http.StatusOK)
	f.do(t, http.MethodPost, path+"/snooze", map[string]any{"projectId": "open", "until": programClock}, f.tokens["bob"], http.StatusNotFound)
}

func TestProgramAdminReadsAreAudited(t *testing.T) {
	// Arrange: bob's private note, takeaway and proposal.
	f := newWP6Fixture(t, nil)
	shared := f.note(t, "bob", "shared", "project")
	private := f.note(t, "bob", "private", "private")
	f.do(t, http.MethodPost, "/v1/relations", map[string]any{"projectId": "secret", "id": shared,
		"relations": []map[string]any{{"target": private, "relation": "relates_to"}}}, f.tokens["bob"], http.StatusOK)
	takeaway := programTakeaway(t, "secret", "Audit the admin reads", domain.TakeawayOriginHuman)
	f.do(t, http.MethodPost, "/v1/takeaways", takeawayBody(takeaway, "private"), f.tokens["bob"], http.StatusCreated)
	proposal := programProposal("secret", "issue-9")
	f.do(t, http.MethodPut, "/v1/proposals/"+proposal.ID, proposal, f.tokens["bob"], http.StatusOK)
	// Act
	f.do(t, http.MethodGet, "/v1/relations?project=secret", nil, f.admin, http.StatusOK)
	f.do(t, http.MethodGet, "/v1/takeaways/"+takeaway.ID, nil, f.admin, http.StatusOK)
	f.do(t, http.MethodGet, "/v1/proposals?project=secret&user="+f.users["bob"].ID, nil, f.admin, http.StatusOK)
	// Assert
	seen := map[string]string{}
	for _, row := range f.allAccessAudit(t, "") {
		if row.SubjectUserID == f.users["bob"].ID {
			seen[row.EntityKind] = row.Action
		}
	}
	if seen["note"] != "list" || seen["takeaway"] != "read" || seen["proposal"] != "list" {
		t.Fatalf("audit rows by kind = %v", seen)
	}
	// Fail closed: without the audit, the admin's reads of private data stop.
	f.faults.failAudit.Store(true)
	requireErrorCode(t, f.do(t, http.MethodGet, "/v1/relations?project=secret", nil, f.admin, http.StatusServiceUnavailable), accessAuditUnavailableCode)
	requireErrorCode(t, f.do(t, http.MethodGet, "/v1/takeaways/"+takeaway.ID, nil, f.admin, http.StatusServiceUnavailable), accessAuditUnavailableCode)
	requireErrorCode(t, f.do(t, http.MethodGet, "/v1/proposals?project=secret&user="+f.users["bob"].ID, nil, f.admin, http.StatusServiceUnavailable), accessAuditUnavailableCode)
	f.do(t, http.MethodGet, "/v1/takeaways/"+takeaway.ID, nil, f.tokens["bob"], http.StatusOK)
}

func TestTakeawayQuerySearch(t *testing.T) {
	// Arrange: bob's project and private takeaways with distinct words.
	f := newWP6Fixture(t, nil)
	cache := programTakeaway(t, "secret", "Warm the cache before the benchmark", domain.TakeawayOriginHuman)
	lint := programTakeaway(t, "secret", "Run the linter before the commit", domain.TakeawayOriginHuman)
	hidden := programTakeaway(t, "secret", "Warm the private cache quietly", domain.TakeawayOriginHuman)
	f.do(t, http.MethodPost, "/v1/takeaways", takeawayBody(cache, "project"), f.tokens["bob"], http.StatusCreated)
	f.do(t, http.MethodPost, "/v1/takeaways", takeawayBody(lint, "project"), f.tokens["bob"], http.StatusCreated)
	f.do(t, http.MethodPost, "/v1/takeaways", takeawayBody(hidden, "private"), f.tokens["bob"], http.StatusCreated)
	ids := func(payload []byte) []string {
		var body struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}
		_ = json.Unmarshal(payload, &body)
		out := []string{}
		for _, item := range body.Items {
			out = append(out, item.ID)
		}
		slices.Sort(out)
		return out
	}
	want := func(values ...string) []string {
		slices.Sort(values)
		return values
	}
	// Act + Assert: every word, any word, an exclusion, visibility.
	if got := ids(f.do(t, http.MethodGet, "/v1/takeaways?project=secret&query=warm+cache", nil, f.tokens["bob"], http.StatusOK)); !slices.Equal(got, want(cache.ID, hidden.ID)) {
		t.Fatalf("owner all-words = %v", got)
	}
	if got := ids(f.do(t, http.MethodGet, "/v1/takeaways?project=secret&query=warm+cache", nil, f.tokens["alice"], http.StatusOK)); !slices.Equal(got, want(cache.ID)) {
		t.Fatalf("member all-words = %v; a private takeaway leaked", got)
	}
	if got := ids(f.do(t, http.MethodGet, "/v1/takeaways?project=secret&query=benchmark+or+linter", nil, f.tokens["alice"], http.StatusOK)); !slices.Equal(got, want(cache.ID, lint.ID)) {
		t.Fatalf("any-word = %v", got)
	}
	if got := ids(f.do(t, http.MethodGet, "/v1/takeaways?project=secret&query=cache+-benchmark", nil, f.tokens["bob"], http.StatusOK)); !slices.Equal(got, want(hidden.ID)) {
		t.Fatalf("exclusion = %v", got)
	}
	if got := ids(f.do(t, http.MethodGet, "/v1/takeaways?project=secret&query=nothing", nil, f.tokens["bob"], http.StatusOK)); len(got) != 0 {
		t.Fatalf("no match = %v", got)
	}
	f.do(t, http.MethodGet, "/v1/takeaways?project=secret&query="+strings.Repeat("a", 1025), nil, f.tokens["bob"], http.StatusBadRequest)
	// An admin's search that returns another user's private takeaway is a
	// private read: audited, and refused when the audit is down.
	f.do(t, http.MethodGet, "/v1/takeaways?project=secret&query=private", nil, f.admin, http.StatusOK)
	audited := false
	for _, row := range f.allAccessAudit(t, "") {
		audited = audited || (row.SubjectUserID == f.users["bob"].ID && row.EntityKind == "takeaway" && row.Action == "list")
	}
	if !audited {
		t.Fatal("the admin's search of a private takeaway was not audited")
	}
	f.faults.failAudit.Store(true)
	requireErrorCode(t, f.do(t, http.MethodGet, "/v1/takeaways?project=secret&query=private", nil, f.admin, http.StatusServiceUnavailable), accessAuditUnavailableCode)
}

func TestTakeawayWriteAuthorization(t *testing.T) {
	// Arrange: bob owns a project takeaway in secret; alice maintains secret;
	// carol is a plain member of it; vera is a global viewer.
	f := newWP6Fixture(t, nil)
	f.do(t, http.MethodPut, "/v1/projects/secret/members/carol", map[string]any{"role": "member"}, f.admin, http.StatusCreated)
	takeaway := programTakeaway(t, "secret", "Keep the release notes short", domain.TakeawayOriginHuman)
	current, _ := decodeServerTakeaway(t, f.do(t, http.MethodPost, "/v1/takeaways", takeawayBody(takeaway, "project"), f.tokens["bob"], http.StatusCreated))
	path := "/v1/takeaways/" + takeaway.ID
	put := func(token string, change func(*domain.Takeaway), want int) {
		t.Helper()
		next := current
		change(&next)
		payload := f.do(t, http.MethodPut, path, map[string]any{"takeaway": next, "expectedUpdatedAt": current.UpdatedAt}, token, want)
		if want == http.StatusOK {
			current, _ = decodeServerTakeaway(t, payload)
		}
	}
	reword := func(text string) func(*domain.Takeaway) {
		return func(t *domain.Takeaway) { t.Recommendation = text }
	}

	// Act + Assert: the text belongs to the owner and admins.
	put(f.tokens["carol"], reword("Keep the notes very short"), http.StatusForbidden)
	put(f.tokens["alice"], reword("Keep the notes very short"), http.StatusForbidden)
	put(f.tokens["bob"], reword("Keep the notes very short"), http.StatusOK)
	put(f.admin, reword("Keep the release notes brief"), http.StatusOK)
	// A project writer may reinforce by one step only: one new session,
	// seen up by one, evidence only added. Anything more is the owner's.
	otherCommit := domain.TakeawayEvidence{Kind: domain.TakeawayEvidenceCommit, ID: "fedcba9876543210fedcba9876543210fedcba98"}
	put(f.tokens["carol"], func(t *domain.Takeaway) { t.Seen = 1000000 }, http.StatusForbidden)
	put(f.tokens["carol"], func(t *domain.Takeaway) { t.Seen++ }, http.StatusForbidden)
	put(f.tokens["carol"], func(t *domain.Takeaway) {
		t.Seen += 2
		t.ReinforcedBy = append(slices.Clone(t.ReinforcedBy), "carol-session-1", "carol-session-2")
	}, http.StatusForbidden)
	put(f.tokens["carol"], func(t *domain.Takeaway) { t.Evidence = []domain.TakeawayEvidence{otherCommit} }, http.StatusForbidden)
	put(f.tokens["carol"], func(t *domain.Takeaway) {
		t.Seen++
		t.ReinforcedBy = append(slices.Clone(t.ReinforcedBy), "carol-session-1")
		t.Evidence = append(slices.Clone(t.Evidence), otherCommit)
	}, http.StatusOK)
	if current.Seen != 1 || !slices.Contains(current.ReinforcedBy, "carol-session-1") || len(current.Evidence) != 2 {
		t.Fatalf("reinforced = seen %d by %v evidence %v", current.Seen, current.ReinforcedBy, current.Evidence)
	}
	// The same session does not count twice.
	put(f.tokens["carol"], func(t *domain.Takeaway) { t.Seen++ }, http.StatusForbidden)
	// The owner and an admin are not bound.
	put(f.tokens["bob"], func(t *domain.Takeaway) { t.Seen = 7 }, http.StatusOK)
	put(f.tokens["carol"], func(t *domain.Takeaway) { t.Helpful.Up++ }, http.StatusOK)
	// Status: the owner, a maintainer or an admin; not a plain member.
	f.do(t, http.MethodPost, path+"/status", map[string]any{"status": "accepted"}, f.tokens["carol"], http.StatusForbidden)
	put(f.tokens["carol"], func(t *domain.Takeaway) { t.Status = domain.TakeawayAccepted; t.Reviewed = true }, http.StatusForbidden)
	accepted, _ := decodeServerTakeaway(t, f.do(t, http.MethodPost, path+"/status", map[string]any{"status": "accepted"}, f.tokens["alice"], http.StatusOK))
	if !accepted.Reviewed || accepted.Trust != domain.TrustVerified {
		t.Fatalf("a person's accept = reviewed %v trust %q", accepted.Reviewed, accepted.Trust)
	}
	current = accepted
	// Feedback: anyone who sees it, once.
	f.do(t, http.MethodPost, path+"/feedback", map[string]any{"helpful": true}, f.tokens["alice"], http.StatusOK)
	requireErrorCode(t, f.do(t, http.MethodPost, path+"/feedback", map[string]any{"helpful": false}, f.tokens["alice"], http.StatusConflict), takeawayCodeAlreadyVoted)
	f.do(t, http.MethodPost, path+"/feedback", map[string]any{"helpful": true}, f.tokens["vera"], http.StatusForbidden)
	// A takeaway the caller cannot see is 404 on every write.
	private := programTakeaway(t, "secret", "Keep a private checklist", domain.TakeawayOriginHuman)
	f.do(t, http.MethodPost, "/v1/takeaways", takeawayBody(private, "private"), f.tokens["bob"], http.StatusCreated)
	f.do(t, http.MethodPost, "/v1/takeaways/"+private.ID+"/status", map[string]any{"status": "accepted"}, f.tokens["carol"], http.StatusNotFound)
	f.do(t, http.MethodPost, "/v1/takeaways/"+private.ID+"/feedback", map[string]any{"helpful": true}, f.tokens["carol"], http.StatusNotFound)
	f.do(t, http.MethodPut, "/v1/takeaways/"+private.ID, map[string]any{"takeaway": private, "expectedUpdatedAt": programClock}, f.tokens["carol"], http.StatusNotFound)
}

func TestTakeawayReviewStampComesFromTheServer(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	auto := programTakeaway(t, "secret", "Stamp the auto accept", domain.TakeawayOriginHuman)
	forged := programTakeaway(t, "secret", "Stamp the forged review", domain.TakeawayOriginHuman)
	f.do(t, http.MethodPost, "/v1/takeaways", takeawayBody(auto, "project"), f.tokens["bob"], http.StatusCreated)
	stored, _ := decodeServerTakeaway(t, f.do(t, http.MethodPost, "/v1/takeaways", takeawayBody(forged, "project"), f.tokens["bob"], http.StatusCreated))
	// Act: a declared auto-accept, and a PUT that claims a verified review
	// on a reject.
	declared, _ := decodeServerTakeaway(t, f.do(t, http.MethodPost, "/v1/takeaways/"+auto.ID+"/status",
		map[string]any{"status": "accepted", "reviewer": "auto"}, f.tokens["bob"], http.StatusOK))
	next := stored
	next.Status, next.Reviewed, next.Trust = domain.TakeawayRejected, false, domain.TrustVerified
	rejected, _ := decodeServerTakeaway(t, f.do(t, http.MethodPut, "/v1/takeaways/"+forged.ID,
		map[string]any{"takeaway": next, "expectedUpdatedAt": stored.UpdatedAt}, f.tokens["bob"], http.StatusOK))
	// Assert: auto lowers the stamp; a person's reject is reviewed and keeps
	// the trust it had (never the client's).
	if declared.Reviewed || declared.Trust != domain.TrustInferred {
		t.Fatalf("declared auto = reviewed %v trust %q", declared.Reviewed, declared.Trust)
	}
	if !rejected.Reviewed || rejected.Trust != stored.Trust {
		t.Fatalf("reject = reviewed %v trust %q, want reviewed and trust %q", rejected.Reviewed, rejected.Trust, stored.Trust)
	}
	requireErrorCode(t, f.do(t, http.MethodPost, "/v1/takeaways/"+forged.ID+"/status",
		map[string]any{"status": "proposed", "reviewer": "robot"}, f.tokens["bob"], http.StatusBadRequest), string(domain.TakeawayCodeInvalidReviewer))
	trail := f.store.takeawayStatusTrail(auto.ID)
	if len(trail) != 1 || trail[0].ActorID != f.users["bob"].ID {
		t.Fatalf("trail = %+v, want bob as the actor", trail)
	}
}
