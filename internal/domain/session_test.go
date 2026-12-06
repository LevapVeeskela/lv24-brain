package domain

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

const (
	testMachineA = "01jcs6abcdefghjkmnpqrstvwx"
	testMachineB = "01jcs6zyxwvtsrqpnmkjhgfedc"
	// Hand-computed with: printf '%s\0%s\0%s' claude native-1 <machine> | sha256sum
	testKeyA = "098f41d917b7eb94"
	testKeyB = "06477a69f23b6829"
)

var testSessionStart = time.Date(2026, 12, 6, 23, 30, 0, 0, time.UTC)

func testSession() Session {
	return Session{
		ID:            "ses-2026-12-06-claude-" + testKeyA,
		ProjectID:     "demo",
		SchemaVersion: SessionSchemaVersion,
		Harness:       "claude",
		NativeID:      "native-1",
		Machine:       "demo-host",
		MachineID:     testMachineA,
		User:          "demo",
		Status:        SessionOpen,
		StartedAt:     testSessionStart,
		Git:           SessionGit{Branch: "feat/x", HeadStart: "abc1234", Commits: 0},
		Capture:       CaptureMetadata,
		UpdatedAt:     testSessionStart.Add(time.Minute),
	}
}

func closedSession(s *Session) {
	s.Status = SessionClosed
	s.EndedAt = testSessionStart.Add(time.Hour)
	s.EndReason = SessionEndExit
	s.UpdatedAt = s.EndedAt
}

func TestSessionKeyVector(t *testing.T) {
	cases := []struct {
		name      string
		machineID string
		want      string
	}{
		{name: "machine a", machineID: testMachineA, want: testKeyA},
		{name: "machine b", machineID: testMachineB, want: testKeyB},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got := SessionKey("claude", "native-1", tc.machineID)

			// Assert
			if got != tc.want {
				t.Fatalf("key = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestNewSessionID(t *testing.T) {
	cases := []struct {
		name      string
		harness   string
		nativeID  string
		machineID string
		startedAt time.Time
		want      string
		field     string
	}{
		{name: "utc date", harness: "claude", nativeID: "native-1", machineID: testMachineA,
			startedAt: testSessionStart, want: "ses-2026-12-06-claude-" + testKeyA},
		{name: "local time uses utc date", harness: "claude", nativeID: "native-1", machineID: testMachineA,
			startedAt: testSessionStart.In(time.FixedZone("plus3", 3*3600)), want: "ses-2026-12-06-claude-" + testKeyA},
		{name: "same native id other machine", harness: "claude", nativeID: "native-1", machineID: testMachineB,
			startedAt: testSessionStart, want: "ses-2026-12-06-claude-" + testKeyB},
		{name: "dashed harness", harness: "gemini-cli", nativeID: "n", machineID: testMachineA,
			startedAt: testSessionStart, want: "ses-2026-12-06-gemini-cli-" + SessionKey("gemini-cli", "n", testMachineA)},
		{name: "empty harness", harness: "", nativeID: "n", machineID: testMachineA, startedAt: testSessionStart, field: "session.harness"},
		{name: "uppercase harness", harness: "Claude", nativeID: "n", machineID: testMachineA, startedAt: testSessionStart, field: "session.harness"},
		{name: "path harness", harness: "../x", nativeID: "n", machineID: testMachineA, startedAt: testSessionStart, field: "session.harness"},
		{name: "digit-first harness", harness: "1x", nativeID: "n", machineID: testMachineA, startedAt: testSessionStart, field: "session.harness"},
		{name: "trailing dash harness", harness: "x-", nativeID: "n", machineID: testMachineA, startedAt: testSessionStart, field: "session.harness"},
		{name: "long harness", harness: "a" + strings.Repeat("b", MaxSessionHarnessBytes), nativeID: "n", machineID: testMachineA, startedAt: testSessionStart, field: "session.harness"},
		{name: "empty native id", harness: "claude", nativeID: "", machineID: testMachineA, startedAt: testSessionStart, field: "session.session"},
		{name: "padded native id", harness: "claude", nativeID: " n", machineID: testMachineA, startedAt: testSessionStart, field: "session.session"},
		{name: "control native id", harness: "claude", nativeID: "a\x00b", machineID: testMachineA, startedAt: testSessionStart, field: "session.session"},
		{name: "long native id", harness: "claude", nativeID: strings.Repeat("n", MaxAttributionSessionBytes+1), machineID: testMachineA, startedAt: testSessionStart, field: "session.session"},
		{name: "bad machine id", harness: "claude", nativeID: "n", machineID: "demo-host", startedAt: testSessionStart, field: "session.machineId"},
		{name: "zero start", harness: "claude", nativeID: "n", machineID: testMachineA, field: "session.startedAt"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got, err := NewSessionID(tc.harness, tc.nativeID, tc.machineID, tc.startedAt)

			// Assert
			assertValidationField(t, err, tc.field)
			if tc.field == "" {
				if got != tc.want {
					t.Fatalf("id = %q, want %q", got, tc.want)
				}
				if !IsSessionID(got) {
					t.Fatalf("IsSessionID(%q) = false", got)
				}
			}
		})
	}
}

func TestSessionFileName(t *testing.T) {
	if got := SessionFileName("ses-2026-12-06-claude-" + testKeyA); got != "ses-2026-12-06-claude-"+testKeyA+".md" {
		t.Fatalf("file name = %q", got)
	}
}

func TestIsSessionID(t *testing.T) {
	cases := []struct {
		id   string
		want bool
	}{
		{"ses-2026-12-06-claude-" + testKeyA, true},
		{"ses-2026-12-06-gemini-cli-" + testKeyA, true},
		{"ses-2026-12-06-claude-" + strings.ToUpper(testKeyA), false},
		{"ses-2026-12-06-claude-" + testKeyA[:15], false},
		{"ses-2026-13-06-claude-" + testKeyA, false},
		{"ses-2026-12-06--" + testKeyA, false},
		{"ses-2026-12-06-Claude-" + testKeyA, false},
		{"memo-2026-12-06-claude-" + testKeyA, false},
		{"ses-2026-12-06-claude" + testKeyA, false},
		{"", false},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			if got := IsSessionID(tc.id); got != tc.want {
				t.Fatalf("IsSessionID(%q) = %v, want %v", tc.id, got, tc.want)
			}
		})
	}
}

func TestSessionValidate(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Session)
		field  string
	}{
		{name: "valid open", mutate: func(*Session) {}},
		{name: "valid closed", mutate: closedSession},
		{name: "abandoned without end", mutate: func(s *Session) { s.Status = SessionAbandoned }},
		{name: "abandoned with unknown end", mutate: func(s *Session) {
			s.Status = SessionAbandoned
			s.EndReason = SessionEndUnknown
			s.EndedAt = s.UpdatedAt
		}},
		{name: "every capture level", mutate: func(s *Session) { s.Capture = CaptureFull }},
		{name: "summary at limit", mutate: func(s *Session) { s.Summary = strings.Repeat("a", MaxSessionSummaryBytes) }},
		{name: "optional fields empty", mutate: func(s *Session) { s.User = ""; s.Git = SessionGit{} }},
		{name: "missing project", mutate: func(s *Session) { s.ProjectID = "" }, field: "session.projectId"},
		{name: "schema zero", mutate: func(s *Session) { s.SchemaVersion = 0 }, field: "session.schemaVersion"},
		{name: "schema two", mutate: func(s *Session) { s.SchemaVersion = 2 }, field: "session.schemaVersion"},
		{name: "id mismatch", mutate: func(s *Session) { s.ID = "ses-2026-12-06-claude-" + testKeyB }, field: "session.id"},
		{name: "id wrong date", mutate: func(s *Session) { s.StartedAt = s.StartedAt.Add(time.Hour) }, field: "session.id"},
		{name: "bad harness", mutate: func(s *Session) { s.Harness = "Claude" }, field: "session.harness"},
		{name: "missing native id", mutate: func(s *Session) { s.NativeID = "" }, field: "session.session"},
		{name: "bad machine id", mutate: func(s *Session) { s.MachineID = "x" }, field: "session.machineId"},
		{name: "missing start", mutate: func(s *Session) { s.StartedAt = time.Time{} }, field: "session.startedAt"},
		{name: "missing machine label", mutate: func(s *Session) { s.Machine = "" }, field: "session.machine"},
		{name: "control in machine label", mutate: func(s *Session) { s.Machine = "a\tb" }, field: "session.machine"},
		{name: "control in user", mutate: func(s *Session) { s.User = "a\nb" }, field: "session.user"},
		{name: "bad status", mutate: func(s *Session) { s.Status = "running" }, field: "session.status"},
		{name: "missing updated", mutate: func(s *Session) { s.UpdatedAt = time.Time{} }, field: "session.updatedAt"},
		{name: "updated before start", mutate: func(s *Session) { s.UpdatedAt = s.StartedAt.Add(-time.Second) }, field: "session.updatedAt"},
		{name: "ended before start", mutate: func(s *Session) { closedSession(s); s.EndedAt = s.StartedAt.Add(-time.Second) }, field: "session.endedAt"},
		{name: "bad end reason", mutate: func(s *Session) { closedSession(s); s.EndReason = "crash" }, field: "session.endReason"},
		{name: "open with end time", mutate: func(s *Session) { s.EndedAt = s.UpdatedAt }, field: "session.status"},
		{name: "open with end reason", mutate: func(s *Session) { s.EndReason = SessionEndExit }, field: "session.status"},
		{name: "closed without end time", mutate: func(s *Session) { closedSession(s); s.EndedAt = time.Time{} }, field: "session.endedAt"},
		{name: "closed without reason", mutate: func(s *Session) { closedSession(s); s.EndReason = "" }, field: "session.endReason"},
		{name: "capture off", mutate: func(s *Session) { s.Capture = CaptureOff }, field: "session.capture"},
		{name: "capture empty", mutate: func(s *Session) { s.Capture = "" }, field: "session.capture"},
		{name: "long model", mutate: func(s *Session) { s.Model = strings.Repeat("m", 257) }, field: "session.model"},
		{name: "long outcome", mutate: func(s *Session) { s.Outcome = strings.Repeat("o", 65) }, field: "session.outcome"},
		{name: "blank outcome", mutate: func(s *Session) { s.Outcome = " " }, field: "session.outcome"},
		{name: "outcome outside the set", mutate: func(s *Session) { s.Outcome = "unknown" }, field: "session.outcome"},
		{name: "outcome wrong case", mutate: func(s *Session) { s.Outcome = "Success" }, field: "session.outcome"},
		{name: "every outcome", mutate: func(s *Session) { s.Outcome = string(SessionOutcomeAbandoned) }},
		{name: "outcome with note", mutate: func(s *Session) {
			s.Outcome, s.OutcomeNote = string(SessionOutcomePartial), "Tests pass; the docs page is still missing."
		}},
		{name: "note at limit", mutate: func(s *Session) {
			s.Outcome, s.OutcomeNote = string(SessionOutcomeSuccess), strings.Repeat("n", MaxSessionOutcomeNoteBytes)
		}},
		{name: "note without outcome", mutate: func(s *Session) { s.OutcomeNote = "Done." }, field: "session.outcomeNote"},
		{name: "long note", mutate: func(s *Session) {
			s.Outcome, s.OutcomeNote = string(SessionOutcomeFailed), strings.Repeat("n", MaxSessionOutcomeNoteBytes+1)
		}, field: "session.outcomeNote"},
		{name: "multi-line note", mutate: func(s *Session) {
			s.Outcome, s.OutcomeNote = string(SessionOutcomeFailed), "first\nsecond"
		}, field: "session.outcomeNote"},
		{name: "blank note", mutate: func(s *Session) {
			s.Outcome, s.OutcomeNote = string(SessionOutcomeFailed), "  "
		}, field: "session.outcomeNote"},
		{name: "long summary", mutate: func(s *Session) { s.Summary = strings.Repeat("a", MaxSessionSummaryBytes+1) }, field: "session.summary"},
		{name: "invalid utf8 summary", mutate: func(s *Session) { s.Summary = "\xff" }, field: "session.summary"},
		{name: "nul summary", mutate: func(s *Session) { s.Summary = "a\x00" }, field: "session.summary"},
		{name: "control in branch", mutate: func(s *Session) { s.Git.Branch = "a\x1b" }, field: "session.git.branch"},
		{name: "short head", mutate: func(s *Session) { s.Git.HeadStart = "abc" }, field: "session.git.headStart"},
		{name: "non-hex head end", mutate: func(s *Session) { s.Git.HeadEnd = "xyz12345" }, field: "session.git.headEnd"},
		{name: "negative commits", mutate: func(s *Session) { s.Git.Commits = -1 }, field: "session.git.commits"},
		{name: "negative prompts", mutate: func(s *Session) { s.Counters.Prompts = -1 }, field: "session.counters.prompts"},
		{name: "negative tool calls", mutate: func(s *Session) { s.Counters.ToolCalls = -1 }, field: "session.counters.toolCalls"},
		{name: "negative tool errors", mutate: func(s *Session) { s.Counters.ToolErrors = -1 }, field: "session.counters.toolErrors"},
		{name: "negative files", mutate: func(s *Session) { s.Counters.FilesTouched = -1 }, field: "session.counters.filesTouched"},
		{name: "negative compactions", mutate: func(s *Session) { s.Counters.Compactions = -1 }, field: "session.counters.compactions"},
		{name: "negative subagents", mutate: func(s *Session) { s.Counters.Subagents = -1 }, field: "session.counters.subagents"},
		{name: "negative records", mutate: func(s *Session) { s.Counters.RecordsWritten = -1 }, field: "session.counters.recordsWritten"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			session := testSession()
			tc.mutate(&session)

			// Act
			err := session.Validate()

			// Assert
			assertValidationField(t, err, tc.field)
		})
	}
}

func TestSessionStatusTransitions(t *testing.T) {
	statuses := []SessionStatus{SessionOpen, SessionClosed, SessionAbandoned}
	allowed := map[[2]SessionStatus]bool{
		{SessionOpen, SessionClosed}:    true,
		{SessionOpen, SessionAbandoned}: true,
	}
	for _, from := range statuses {
		for _, to := range statuses {
			t.Run(string(from)+"->"+string(to), func(t *testing.T) {
				// Act
				got := from.CanTransitionTo(to)
				err := ValidateSessionTransition(from, to)

				// Assert
				want := allowed[[2]SessionStatus{from, to}]
				if got != want {
					t.Fatalf("CanTransitionTo = %v, want %v", got, want)
				}
				if want {
					assertValidationField(t, err, "")
				} else {
					assertValidationField(t, err, "session.status")
				}
			})
		}
	}
}

func TestSessionEnumsValid(t *testing.T) {
	if SessionStatus("x").Valid() || SessionEndReason("x").Valid() || CaptureLevel("x").Valid() {
		t.Fatal("unknown enum value accepted")
	}
	for _, reason := range []SessionEndReason{SessionEndExit, SessionEndClear, SessionEndLogout, SessionEndIdle, SessionEndCompact, SessionEndUnknown} {
		if !reason.Valid() {
			t.Fatalf("end reason %q rejected", reason)
		}
	}
	for _, level := range []CaptureLevel{CaptureMetadata, CapturePrompts, CaptureExcerpt, CaptureFull} {
		if !level.Valid() || !level.RecordsSession() {
			t.Fatalf("capture level %q not recording", level)
		}
	}
	if !CaptureOff.Valid() || CaptureOff.RecordsSession() {
		t.Fatal("capture off must be valid and not record a session")
	}
	if DefaultCaptureLevel != CaptureMetadata {
		t.Fatalf("default capture level = %q", DefaultCaptureLevel)
	}
}

func TestIsSessionAbandoned(t *testing.T) {
	start := testSessionStart
	cases := []struct {
		name    string
		status  SessionStatus
		updated time.Time
		now     time.Time
		want    bool
	}{
		{name: "exactly 24h after start", status: SessionOpen, updated: start, now: start.Add(SessionAbandonAfter), want: false},
		{name: "just past 24h", status: SessionOpen, updated: start, now: start.Add(SessionAbandonAfter + time.Nanosecond), want: true},
		{name: "recent update keeps it open", status: SessionOpen, updated: start.Add(10 * time.Hour), now: start.Add(30 * time.Hour), want: false},
		{name: "24h after last update", status: SessionOpen, updated: start.Add(10 * time.Hour), now: start.Add(34*time.Hour + time.Second), want: true},
		{name: "zero updated uses start", status: SessionOpen, now: start.Add(25 * time.Hour), want: true},
		{name: "closed never abandoned", status: SessionClosed, updated: start, now: start.Add(100 * time.Hour), want: false},
		{name: "already abandoned", status: SessionAbandoned, updated: start, now: start.Add(100 * time.Hour), want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			session := Session{Status: tc.status, StartedAt: start, UpdatedAt: tc.updated}

			// Act
			got := IsSessionAbandoned(session, tc.now)

			// Assert
			if got != tc.want {
				t.Fatalf("abandoned = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSessionOutcomeValid(t *testing.T) {
	cases := []struct {
		outcome SessionOutcome
		want    bool
	}{
		{SessionOutcomeSuccess, true},
		{SessionOutcomePartial, true},
		{SessionOutcomeFailed, true},
		{SessionOutcomeAbandoned, true},
		{"", false},
		{"unknown", false},
		{"SUCCESS", false},
	}
	for _, tc := range cases {
		t.Run(string(tc.outcome), func(t *testing.T) {
			// Act
			got := tc.outcome.Valid()

			// Assert
			if got != tc.want {
				t.Fatalf("Valid(%q) = %v, want %v", tc.outcome, got, tc.want)
			}
		})
	}
}

func TestSessionJSONWithoutOutcomeFields(t *testing.T) {
	// Arrange: a session written before S2 has neither outcome field.
	old := testSession()
	raw, err := json.Marshal(old)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	// Act
	var read Session
	unmarshalErr := json.Unmarshal(raw, &read)

	// Assert
	if unmarshalErr != nil {
		t.Fatalf("Unmarshal: %v", unmarshalErr)
	}
	if strings.Contains(string(raw), "outcome") {
		t.Fatalf("empty outcome fields must be omitted: %s", raw)
	}
	if read.Outcome != "" || read.OutcomeNote != "" {
		t.Fatalf("outcome = %q, note = %q, want both empty (unknown)", read.Outcome, read.OutcomeNote)
	}
	if err := read.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}
