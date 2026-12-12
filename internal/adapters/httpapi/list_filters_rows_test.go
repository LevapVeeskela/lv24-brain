package httpapi

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// agentTakeaway is a takeaway of an agent session (native id and harness).
func agentTakeaway(t *testing.T, projectID, recommendation, session, harness string) domain.Takeaway {
	t.Helper()
	takeaway, err := domain.NewTakeaway(domain.TakeawayDraft{
		ProjectID: projectID, Polarity: domain.TakeawayPositive, Category: domain.TakeawayTooling, Scope: domain.TakeawayScopeProject,
		Trigger: "When the build runs", Recommendation: recommendation, Confidence: 0.7, Origin: domain.TakeawayOriginAgent,
		Session: session, Harness: harness,
		Evidence: []domain.TakeawayEvidence{{Kind: domain.TakeawayEvidenceCommit, ID: "0123456789abcdef0123456789abcdef01234567"}},
	}, programClock)
	if err != nil {
		t.Fatalf("takeaway: %v", err)
	}
	return takeaway
}

// TestTakeawaySessionFilterReturnsOnlyThatSession seeds takeaways of two
// sessions and checks the ids the session (and harness) filter returns.
func TestTakeawaySessionFilterReturnsOnlyThatSession(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	first := agentTakeaway(t, "secret", "Pin the toolchain version", "native-1", "claude")
	second := agentTakeaway(t, "secret", "Cache the module downloads", "native-2", "claude")
	for _, takeaway := range []domain.Takeaway{first, second} {
		f.do(t, http.MethodPost, "/v1/takeaways", takeawayBody(takeaway, "project"), f.tokens["bob"], http.StatusCreated)
	}
	// Act
	bySession := itemIDs(t, f.do(t, http.MethodGet, "/v1/takeaways?project=secret&session=native-2", nil, f.tokens["bob"], http.StatusOK), "id")
	byHarness := itemIDs(t, f.do(t, http.MethodGet, "/v1/takeaways?project=secret&session=native-1&harness=Claude", nil, f.tokens["bob"], http.StatusOK), "id")
	otherHarness := itemIDs(t, f.do(t, http.MethodGet, "/v1/takeaways?project=secret&session=native-1&harness=codex", nil, f.tokens["bob"], http.StatusOK), "id")
	// Assert
	if !slices.Equal(bySession, []string{second.ID}) {
		t.Fatalf("session=native-2 = %v, want [%s]", bySession, second.ID)
	}
	if !slices.Equal(byHarness, []string{first.ID}) {
		t.Fatalf("session=native-1&harness=Claude = %v, want [%s]", byHarness, first.ID)
	}
	if len(otherHarness) != 0 {
		t.Fatalf("session=native-1&harness=codex = %v, want none", otherHarness)
	}
}

// TestSessionListUntilAndOutcomeReturnOnlyMatchingSessions seeds two
// sessions and checks the ids the until and outcome filters return.
func TestSessionListUntilAndOutcomeReturnOnlyMatchingSessions(t *testing.T) {
	// Arrange
	f := newSessionFixture(t, nil)
	early := sessionRecord(t, "native-early", machineA)
	early.Outcome = string(domain.SessionOutcomeSuccess)
	late := sessionRecord(t, "native-late", machineA)
	late.StartedAt = sessionStart.Add(48 * time.Hour)
	late.UpdatedAt = late.StartedAt
	late.ID = mustSessionID(t, "native-late", machineA, late.StartedAt)
	late.Outcome = string(domain.SessionOutcomeFailed)
	for _, session := range []domain.Session{early, late} {
		f.put(t, f.tokens["member-a"], session, nil, http.StatusCreated)
	}
	token := f.sessions["member"].AccessToken
	until := sessionStart.Add(time.Hour).Format(time.RFC3339)
	// Act
	byUntil := workSessionIDs(t, f.do(t, http.MethodGet, "/v1/sessions?until="+until, nil, token, http.StatusOK))
	byOutcome := workSessionIDs(t, f.do(t, http.MethodGet, "/v1/sessions?outcome=failed", nil, token, http.StatusOK))
	// Assert
	if !slices.Equal(byUntil, []string{early.ID}) {
		t.Fatalf("until = %v, want [%s]", byUntil, early.ID)
	}
	if !slices.Equal(byOutcome, []string{late.ID}) {
		t.Fatalf("outcome=failed = %v, want [%s]", byOutcome, late.ID)
	}
}

func mustSessionID(t *testing.T, native, machine string, started time.Time) string {
	t.Helper()
	id, err := domain.NewSessionID("claude", native, machine, started)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func workSessionIDs(t *testing.T, payload []byte) []string {
	t.Helper()
	var ids []string
	for _, item := range decodeWorkSessions(t, payload) {
		ids = append(ids, item.ID)
	}
	return ids
}

// TestTakeawaySessionFilterMatchesBothStoredForms: a takeaway stores its
// session as the work-session id when the engine knew it, else as the native
// id. One query by either form returns both; a session the caller cannot read
// adds nothing (the answer of an unknown session); an admin reading another
// user's private session through the filter leaves one audit row.
func TestTakeawaySessionFilterMatchesBothStoredForms(t *testing.T) {
	// Arrange
	f := newSessionFixture(t, nil)
	session := sessionRecord(t, "native-forms", machineA)
	f.put(t, f.tokens["member-a"], session, nil, http.StatusCreated)
	member := f.sessions["member"].AccessToken
	byWorkID := agentTakeaway(t, sessionProject, "Stored with the work-session id", session.ID, "claude")
	byNative := agentTakeaway(t, sessionProject, "Stored with the native id", "native-forms", "claude")
	otherHarness := agentTakeaway(t, sessionProject, "Same native id, other harness", "native-forms", "codex")
	for _, takeaway := range []domain.Takeaway{byWorkID, byNative, otherHarness} {
		f.do(t, http.MethodPost, "/v1/takeaways", takeawayBody(takeaway, "project"), member, http.StatusCreated)
	}
	both := slices.Sorted(slices.Values([]string{byWorkID.ID, byNative.ID}))
	list := func(token, query string) []string {
		t.Helper()
		return slices.Sorted(slices.Values(itemIDs(t, f.do(t, http.MethodGet, "/v1/takeaways?project="+sessionProject+query, nil, token, http.StatusOK), "id")))
	}
	// Act + Assert
	if got := list(member, "&session="+session.ID); !slices.Equal(got, both) {
		t.Fatalf("session=<work id> = %v, want %v", got, both)
	}
	if got := list(member, "&session=native-forms&harness=claude"); !slices.Equal(got, both) {
		t.Fatalf("session=<native>&harness=claude = %v, want %v", got, both)
	}
	if got := list(member, "&session=native-forms"); !slices.Equal(got, slices.Sorted(slices.Values([]string{byNative.ID, otherHarness.ID}))) {
		t.Fatalf("session=<native> without harness = %v, want the native form only", got)
	}
	// Another member cannot read the private session: only the stored form.
	other := f.sessions["other"].AccessToken
	if got := list(other, "&session="+session.ID); !slices.Equal(got, []string{byWorkID.ID}) {
		t.Fatalf("other member, session=<work id> = %v, want [%s]", got, byWorkID.ID)
	}
	if got := list(other, "&session=ses-2026-12-01-claude-ffffffffffffffff"); len(got) != 0 {
		t.Fatalf("unknown session = %v, want none", got)
	}
	// An admin reads the private session: both forms and one audit row.
	admin := f.sessions["admin"].AccessToken
	if got := list(admin, "&session="+session.ID); !slices.Equal(got, both) {
		t.Fatalf("admin, session=<work id> = %v, want %v", got, both)
	}
	rows := decodeAccessAudit(t, f.do(t, http.MethodGet, "/v1/access-audit?entityKind=session", nil, admin, http.StatusOK))
	if len(rows) != 1 || rows[0].EntityID != session.ID || rows[0].Count != 1 {
		t.Fatalf("session audit rows = %+v, want one for %s", rows, session.ID)
	}
}

// TestTakeawaySessionFilterResolvesAProjectSessionOfAnotherUser: a member
// reading another user's project-visible session gets both stored forms
// whichever form it asks by: both forms follow the read rule of
// GET /v1/sessions/{id}, not "own sessions only".
func TestTakeawaySessionFilterResolvesAProjectSessionOfAnotherUser(t *testing.T) {
	// Arrange
	f := newSessionFixture(t, nil)
	session := sessionRecord(t, "native-shared", machineA)
	f.put(t, f.tokens["member-a"], session, nil, http.StatusCreated)
	owner := f.sessions["member"].AccessToken
	f.do(t, http.MethodPost, "/v1/sessions/"+session.ID+"/share", map[string]any{"visibility": "project"}, owner, http.StatusOK)
	byWorkID := agentTakeaway(t, sessionProject, "Shared session, work-session form", session.ID, "claude")
	byNative := agentTakeaway(t, sessionProject, "Shared session, native form", "native-shared", "claude")
	for _, takeaway := range []domain.Takeaway{byWorkID, byNative} {
		f.do(t, http.MethodPost, "/v1/takeaways", takeawayBody(takeaway, "project"), owner, http.StatusCreated)
	}
	other := f.sessions["other"].AccessToken
	f.do(t, http.MethodGet, "/v1/sessions/"+session.ID, nil, other, http.StatusOK)
	both := slices.Sorted(slices.Values([]string{byWorkID.ID, byNative.ID}))
	list := func(query string) []string {
		t.Helper()
		return slices.Sorted(slices.Values(itemIDs(t, f.do(t, http.MethodGet, "/v1/takeaways?project="+sessionProject+query, nil, other, http.StatusOK), "id")))
	}
	// Act + Assert
	if got := list("&session=" + session.ID); !slices.Equal(got, both) {
		t.Fatalf("other member, session=<work id> = %v, want %v", got, both)
	}
	if got := list("&session=native-shared&harness=claude"); !slices.Equal(got, both) {
		t.Fatalf("other member, session=<native>&harness = %v, want %v", got, both)
	}
	// Back to private: the session adds nothing, as an unknown one.
	f.do(t, http.MethodPost, "/v1/sessions/"+session.ID+"/share", map[string]any{"visibility": "private"}, owner, http.StatusOK)
	if got := list("&session=native-shared&harness=claude"); !slices.Equal(got, []string{byNative.ID}) {
		t.Fatalf("private session by native id = %v, want only the native form", got)
	}
	if got := list("&session=" + session.ID); !slices.Equal(got, []string{byWorkID.ID}) {
		t.Fatalf("private session by work id = %v, want only the stored form", got)
	}
}
