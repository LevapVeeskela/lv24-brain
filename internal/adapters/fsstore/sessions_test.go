package fsstore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

const (
	sessionMachineA = "01jdxk2m3n4p5q6r7s8t9v0w1x"
	sessionMachineB = "01jdxk2m3n4p5q6r7s8t9v0w1y"
)

var sessionStart = time.Date(2026, 12, 6, 23, 59, 30, 0, time.UTC)

// sessionClock is a settable store clock for session tests.
type sessionClock struct{ at time.Time }

func (c *sessionClock) now() time.Time { return c.at }

func newSessionStore(t *testing.T) (*Store, *sessionClock, string) {
	t.Helper()
	store := newTestStore(t)
	clock := &sessionClock{at: sessionStart}
	store.now = clock.now
	return store, clock, seedProject(t, store).ID
}

func newOpenSession(projectID, nativeID, machineID string, startedAt time.Time) domain.Session {
	return domain.Session{
		ProjectID: projectID,
		Harness:   "claude",
		NativeID:  nativeID,
		Machine:   "demo-host",
		MachineID: machineID,
		StartedAt: startedAt,
		Capture:   domain.CaptureMetadata,
	}
}

func createSession(t *testing.T, store *Store, session domain.Session) domain.Session {
	t.Helper()
	stored, created, err := store.CreateSession(context.Background(), session)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if !created {
		t.Fatalf("CreateSession created = false for a new session")
	}
	return stored
}

func sessionFilePath(store *Store, projectID, id string) string {
	return filepath.Join(store.Root(), "projects", projectID, "sessions", id+".md")
}

func TestCreateGetFindSessionAcrossDateChange(t *testing.T) {
	// Arrange
	store, clock, projectID := newSessionStore(t)
	ctx := context.Background()
	stored := createSession(t, store, newOpenSession(projectID, "native-1", sessionMachineA, sessionStart))
	clock.at = sessionStart.Add(time.Hour) // the next UTC day
	key := domain.SessionKey("claude", "native-1", sessionMachineA)

	// Act
	found, findErr := store.FindSession(ctx, projectID, "claude", key)
	got, getErr := store.GetSession(ctx, "", stored.ID)

	// Assert
	if findErr != nil || getErr != nil {
		t.Fatalf("FindSession = %v, GetSession = %v", findErr, getErr)
	}
	if !strings.HasPrefix(stored.ID, "ses-2026-12-06-claude-") || stored.Status != domain.SessionOpen {
		t.Fatalf("stored = %+v, want an open session dated by its start", stored)
	}
	if !reflect.DeepEqual(found, stored) || !reflect.DeepEqual(got, stored) {
		t.Fatalf("found/got differ from stored:\n%+v\n%+v\n%+v", found, got, stored)
	}
	if _, err := os.Stat(sessionFilePath(store, projectID, stored.ID)); err != nil {
		t.Fatalf("session file: %v", err)
	}
	if _, err := store.FindSession(ctx, projectID, "claude", domain.SessionKey("claude", "other", sessionMachineA)); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("FindSession of an unknown key = %v, want ErrNotFound", err)
	}
}

func TestCreateSessionTwiceReturnsTheFirst(t *testing.T) {
	// Arrange
	store, clock, projectID := newSessionStore(t)
	first := createSession(t, store, newOpenSession(projectID, "native-1", sessionMachineA, sessionStart))
	clock.at = sessionStart.Add(2 * time.Hour)
	again := newOpenSession(projectID, "native-1", sessionMachineA, clock.at)
	again.Summary = "must not replace the first"

	// Act
	stored, created, err := store.CreateSession(context.Background(), again)

	// Assert
	if err != nil || created {
		t.Fatalf("second CreateSession = created %v, err %v; want the existing session", created, err)
	}
	if !reflect.DeepEqual(stored, first) {
		t.Fatalf("second CreateSession = %+v, want the first %+v", stored, first)
	}
	files := globFiles(t, filepath.Join(store.Root(), "projects", projectID, "sessions", "*.md"))
	if len(files) != 1 {
		t.Fatalf("session files = %v, want one", files)
	}
}

func TestCreateSessionRefusesInvalidInput(t *testing.T) {
	store, _, projectID := newSessionStore(t)
	cases := []struct {
		name   string
		mutate func(*domain.Session)
	}{
		{"closed status", func(s *domain.Session) { s.Status = domain.SessionClosed }},
		{"bad harness", func(s *domain.Session) { s.Harness = "Claude Code" }},
		{"machine id not a ulid", func(s *domain.Session) { s.MachineID = "demo-host" }},
		{"id not derived", func(s *domain.Session) { s.ID = "ses-2026-12-06-claude-0000000000000000" }},
		{"no capture", func(s *domain.Session) { s.Capture = "" }},
		{"unknown project", func(s *domain.Session) { s.ProjectID = "missing" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			session := newOpenSession(projectID, "native-1", sessionMachineA, sessionStart)
			tc.mutate(&session)
			if _, _, err := store.CreateSession(context.Background(), session); err == nil {
				t.Fatal("CreateSession = nil error, want a refusal")
			}
		})
	}
}

func TestMutateSessionCompareAndSwap(t *testing.T) {
	// Arrange
	store, _, projectID := newSessionStore(t)
	ctx := context.Background()
	stored := createSession(t, store, newOpenSession(projectID, "native-1", sessionMachineA, sessionStart))
	bump := func(s *domain.Session) error { s.Counters.Prompts++; return nil }

	// Act: the clock does not move, the revision still must.
	first, err := store.MutateSession(ctx, projectID, stored.ID, stored.UpdatedAt, bump)
	if err != nil {
		t.Fatalf("MutateSession: %v", err)
	}
	_, staleErr := store.MutateSession(ctx, projectID, stored.ID, stored.UpdatedAt, bump)

	// Assert
	if !first.UpdatedAt.After(stored.UpdatedAt) || first.Counters.Prompts != 1 {
		t.Fatalf("first write = %+v, want prompts 1 and a later revision than %v", first, stored.UpdatedAt)
	}
	var conflict *domain.RevisionConflictError
	if !errors.As(staleErr, &conflict) || !errors.Is(staleErr, domain.ErrConflict) {
		t.Fatalf("stale write = %v, want RevisionConflictError", staleErr)
	}
	current, err := store.GetSession(ctx, projectID, stored.ID)
	if err != nil || current.Counters.Prompts != 1 {
		t.Fatalf("after the stale write = %+v, %v; want prompts 1", current, err)
	}
}

func TestMutateSessionRefusesIdentityChangesAndBadTransitions(t *testing.T) {
	store, _, projectID := newSessionStore(t)
	ctx := context.Background()
	open := createSession(t, store, newOpenSession(projectID, "native-open", sessionMachineA, sessionStart))
	closed := createSession(t, store, newOpenSession(projectID, "native-closed", sessionMachineA, sessionStart))
	closed, err := store.MutateSession(ctx, projectID, closed.ID, time.Time{}, func(s *domain.Session) error {
		s.Status, s.EndedAt, s.EndReason = domain.SessionClosed, sessionStart.Add(time.Minute), domain.SessionEndExit
		return nil
	})
	if err != nil || closed.Status != domain.SessionClosed {
		t.Fatalf("close = %+v, %v", closed, err)
	}
	cases := []struct {
		name   string
		id     string
		mutate func(*domain.Session)
	}{
		{"harness", open.ID, func(s *domain.Session) { s.Harness = "codex" }},
		{"native id", open.ID, func(s *domain.Session) { s.NativeID = "native-other" }},
		{"machine id", open.ID, func(s *domain.Session) { s.MachineID = sessionMachineB }},
		{"start date", open.ID, func(s *domain.Session) { s.StartedAt = s.StartedAt.Add(-48 * time.Hour) }},
		{"project", open.ID, func(s *domain.Session) { s.ProjectID = "other" }},
		{"id", open.ID, func(s *domain.Session) { s.ID = closed.ID }},
		{"closed to open", closed.ID, func(s *domain.Session) { s.Status, s.EndedAt, s.EndReason = domain.SessionOpen, time.Time{}, "" }},
		{"closed to abandoned", closed.ID, func(s *domain.Session) { s.Status = domain.SessionAbandoned }},
		{"open closed without end", open.ID, func(s *domain.Session) { s.Status = domain.SessionClosed }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before, err := os.ReadFile(sessionFilePath(store, projectID, tc.id))
			if err != nil {
				t.Fatal(err)
			}
			_, err = store.MutateSession(ctx, projectID, tc.id, time.Time{}, func(s *domain.Session) error { tc.mutate(s); return nil })
			var validation *domain.ValidationError
			if !errors.As(err, &validation) {
				t.Fatalf("MutateSession = %v, want a validation error", err)
			}
			after, _ := os.ReadFile(sessionFilePath(store, projectID, tc.id))
			if string(before) != string(after) {
				t.Fatal("a refused mutation changed the file")
			}
		})
	}
	abandoned, err := store.MutateSession(ctx, projectID, open.ID, time.Time{}, func(s *domain.Session) error {
		s.Status = domain.SessionAbandoned
		return nil
	})
	if err != nil || abandoned.Status != domain.SessionAbandoned {
		t.Fatalf("open -> abandoned = %+v, %v; want allowed", abandoned, err)
	}
}

func TestTwoMachinesWithOneNativeIDWriteTwoFiles(t *testing.T) {
	// Arrange
	store, _, projectID := newSessionStore(t)

	// Act
	a := createSession(t, store, newOpenSession(projectID, "same-native", sessionMachineA, sessionStart))
	b := createSession(t, store, newOpenSession(projectID, "same-native", sessionMachineB, sessionStart))

	// Assert
	if a.ID == b.ID {
		t.Fatalf("two machines share id %q", a.ID)
	}
	files := globFiles(t, filepath.Join(store.Root(), "projects", projectID, "sessions", "*.md"))
	if len(files) != 2 {
		t.Fatalf("session files = %v, want two", files)
	}
}

func TestListSessionsFiltersAndOrder(t *testing.T) {
	// Arrange
	store, _, projectID := newSessionStore(t)
	ctx := context.Background()
	if err := store.PutProject(ctx, domain.Project{ID: "demo", Name: "Demo", Kind: domain.ProjectKindRepository,
		CreatedAt: sessionStart}); err != nil {
		t.Fatal(err)
	}
	oldest := createSession(t, store, newOpenSession(projectID, "n1", sessionMachineA, sessionStart.Add(-72*time.Hour)))
	middle := createSession(t, store, newOpenSession("demo", "n2", sessionMachineB, sessionStart.Add(-24*time.Hour)))
	codex := newOpenSession(projectID, "n3", sessionMachineA, sessionStart)
	codex.Harness = "codex"
	newest := createSession(t, store, codex)
	if _, err := store.MutateSession(ctx, projectID, oldest.ID, time.Time{}, func(s *domain.Session) error {
		s.Status, s.EndedAt, s.EndReason = domain.SessionClosed, s.StartedAt.Add(time.Hour), domain.SessionEndExit
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		filter ports.SessionFilter
		want   []string
	}{
		{"all newest first", ports.SessionFilter{}, []string{newest.ID, middle.ID, oldest.ID}},
		{"project", ports.SessionFilter{ProjectID: "demo"}, []string{middle.ID}},
		{"harness", ports.SessionFilter{Harness: "codex"}, []string{newest.ID}},
		{"machine", ports.SessionFilter{MachineID: sessionMachineA}, []string{newest.ID, oldest.ID}},
		{"status", ports.SessionFilter{Status: domain.SessionClosed}, []string{oldest.ID}},
		{"since", ports.SessionFilter{Since: sessionStart.Add(-24 * time.Hour)}, []string{newest.ID, middle.ID}},
		{"limit", ports.SessionFilter{Limit: 1}, []string{newest.ID}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			sessions, problems, err := store.ListSessions(ctx, tc.filter)

			// Assert
			if err != nil || len(problems) != 0 {
				t.Fatalf("ListSessions = %v, problems %v", err, problems)
			}
			got := make([]string, 0, len(sessions))
			for _, session := range sessions {
				got = append(got, session.ID)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ids = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestListSessionsSkipsAndReportsAnInvalidFile(t *testing.T) {
	// Arrange
	store, _, projectID := newSessionStore(t)
	ctx := context.Background()
	good := createSession(t, store, newOpenSession(projectID, "n1", sessionMachineA, sessionStart))
	badID := "ses-2026-12-05-claude-0123456789abcdef"
	badPath := sessionFilePath(store, projectID, badID)
	bad := "---\nproject_id: " + projectID + "\nkind: session\nschema_version: 1\nid: " + badID + "\nstatus: open\n---\n"
	if err := os.WriteFile(badPath, []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	sessions, problems, err := store.ListSessions(ctx, ports.SessionFilter{})

	// Assert
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(sessions) != 1 || sessions[0].ID != good.ID {
		t.Fatalf("sessions = %+v, want only the valid one", sessions)
	}
	if len(problems) != 1 || problems[0].Path != badPath || problems[0].Kind != ports.RecordSession || problems[0].Reason == "" {
		t.Fatalf("problems = %+v, want the invalid file with a reason", problems)
	}
	if raw, err := os.ReadFile(badPath); err != nil || string(raw) != bad {
		t.Fatalf("invalid file was changed or removed: %v", err)
	}
	var problem *domain.ProblemError
	if _, err := store.GetSession(ctx, projectID, badID); !errors.As(err, &problem) || problem.Path != badPath {
		t.Fatalf("GetSession of the invalid file = %v, want ProblemError with its path", err)
	}
}

func TestSessionFrontMatterRoundTrip(t *testing.T) {
	// Arrange
	store, clock, projectID := newSessionStore(t)
	ctx := context.Background()
	input := newOpenSession(projectID, "0f3c-native", sessionMachineA, sessionStart)
	input.User = "demo"
	input.Model = "demo-model"
	input.Git = domain.SessionGit{Branch: "feat/x", HeadStart: "abc1234", Commits: 0}
	input.Summary = "First line\r\n\r\nSecond line\n"
	stored := createSession(t, store, input)
	clock.at = sessionStart.Add(90 * time.Minute)

	// Act
	closed, err := store.MutateSession(ctx, projectID, stored.ID, stored.UpdatedAt, func(s *domain.Session) error {
		s.Status, s.EndedAt, s.EndReason = domain.SessionClosed, clock.at.Add(500*time.Millisecond), domain.SessionEndClear
		s.Git.HeadEnd, s.Git.Commits = "def5678", 3
		s.Counters = domain.SessionCounters{Prompts: 14, ToolCalls: 212, ToolErrors: 9, FilesTouched: 17,
			Compactions: 1, Subagents: 4, RecordsWritten: 6}
		s.Outcome = "partial"
		s.OutcomeNote = "The index landed; the CLI flag is still missing"
		return nil
	})
	if err != nil {
		t.Fatalf("MutateSession: %v", err)
	}
	reread, err := store.GetSession(ctx, projectID, stored.ID)

	// Assert
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	want := input
	want.ID, want.SchemaVersion, want.Status = stored.ID, domain.SessionSchemaVersion, domain.SessionClosed
	want.EndedAt, want.EndReason = clock.at, domain.SessionEndClear
	want.Git = domain.SessionGit{Branch: "feat/x", HeadStart: "abc1234", HeadEnd: "def5678", Commits: 3}
	want.Counters = closed.Counters
	want.Outcome = "partial"
	want.OutcomeNote = "The index landed; the CLI flag is still missing"
	want.UpdatedAt = clock.at
	want.Summary = "First line\n\nSecond line"
	if !reflect.DeepEqual(reread, want) || !reflect.DeepEqual(closed, want) {
		t.Fatalf("round trip:\n got %+v\nwant %+v", reread, want)
	}
	raw, err := os.ReadFile(sessionFilePath(store, projectID, stored.ID))
	if err != nil {
		t.Fatal(err)
	}
	keys := []string{"project_id:", "kind: session", "schema_version: 1", "id: ", "harness: claude", "session: 0f3c-native",
		"machine: demo-host", "machine_id: " + sessionMachineA, "user: demo", "status: closed", "started_at:", "ended_at:",
		"end_reason: clear", "git:", "    branch: feat/x", "    head_start: abc1234", "    head_end: def5678", "    commits: 3",
		"counters:", "    prompts: 14", "    tool_calls: 212", "    tool_errors: 9", "    files_touched: 17", "    compactions: 1",
		"    subagents: 4", "    records_written: 6", "model: demo-model", "capture: metadata", "outcome: partial",
		"outcome_note: The index landed; the CLI flag is still missing", "updated_at:"}
	position := 0
	for _, key := range keys {
		next := strings.Index(string(raw[position:]), key)
		if next < 0 {
			t.Fatalf("front matter misses %q in order:\n%s", key, raw)
		}
		position += next + len(key)
	}
}

func TestSessionFileOmitsEmptyOptionalKeysAndToleratesUnknownOnes(t *testing.T) {
	// Arrange
	store, _, projectID := newSessionStore(t)
	ctx := context.Background()
	stored := createSession(t, store, newOpenSession(projectID, "n1", sessionMachineA, sessionStart))
	path := sessionFilePath(store, projectID, stored.ID)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, absent := range []string{"outcome:", "outcome_note:", "ended_at:", "end_reason:", "model:", "user:"} {
		if strings.Contains(string(raw), absent) {
			t.Fatalf("an open session without %s wrote it:\n%s", absent, raw)
		}
	}
	extended := strings.Replace(string(raw), "kind: session\n", "kind: session\nfuture_field: {nested: true}\n", 1)
	if err := os.WriteFile(path, []byte(extended), 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	got, err := store.GetSession(ctx, projectID, stored.ID)

	// Assert
	if err != nil || !reflect.DeepEqual(got, stored) {
		t.Fatalf("GetSession with an unknown key = %+v, %v; want %+v", got, err, stored)
	}
}

func TestSessionOutcomeWithoutNoteOmitsTheNoteKey(t *testing.T) {
	// Arrange
	store, _, projectID := newSessionStore(t)
	ctx := context.Background()
	stored := createSession(t, store, newOpenSession(projectID, "n-outcome", sessionMachineA, sessionStart))

	// Act
	updated, err := store.MutateSession(ctx, projectID, stored.ID, stored.UpdatedAt, func(s *domain.Session) error {
		s.Outcome = string(domain.SessionOutcomeSuccess)
		return nil
	})
	if err != nil {
		t.Fatalf("MutateSession: %v", err)
	}
	raw, readErr := os.ReadFile(sessionFilePath(store, projectID, stored.ID))
	reread, getErr := store.GetSession(ctx, projectID, stored.ID)

	// Assert
	if readErr != nil || getErr != nil {
		t.Fatalf("read back: %v, %v", readErr, getErr)
	}
	if !strings.Contains(string(raw), "outcome: success") || strings.Contains(string(raw), "outcome_note:") {
		t.Fatalf("front matter with an outcome and no note:\n%s", raw)
	}
	if reread.Outcome != "success" || reread.OutcomeNote != "" || !reflect.DeepEqual(reread, updated) {
		t.Fatalf("reread = %+v, want the outcome without a note", reread)
	}
}
