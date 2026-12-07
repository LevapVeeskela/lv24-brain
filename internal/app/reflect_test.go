package app

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// packMachine is the machine of the demo sessions.
func packMachine(string) (domain.Machine, error) {
	return domain.Machine{ID: sessionIndexMachine, Name: "demo-host"}, nil
}

// packRef names a session of project demo on the demo machine.
func packRef(sessionID, harness string) ReflectionSessionRef {
	return ReflectionSessionRef{ProjectID: "demo", SessionID: sessionID, Harness: harness, Machine: packMachine}
}

// fixedSessionStore serves one session record, with the times a test needs,
// to the lookups of a reflection call.
type fixedSessionStore struct {
	ports.SessionStore
	session domain.Session
}

func (s fixedSessionStore) GetSession(context.Context, string, string) (domain.Session, error) {
	return s.session, nil
}

func (s fixedSessionStore) FindSession(context.Context, string, string, string) (domain.Session, error) {
	return s.session, nil
}

// packEventLog is a read-only ports.SessionEventLog holding fixed events.
type packEventLog struct {
	events map[string][]domain.SessionEvent
}

func (l packEventLog) AppendSessionEvent(context.Context, string, domain.SessionEvent) error {
	return nil
}

func (l packEventLog) ReadSessionEvents(_ context.Context, sessionID string, _ int) ([]domain.SessionEvent, error) {
	return l.events[sessionID], nil
}

func (l packEventLog) SessionEventCounters(context.Context, string) (domain.SessionCounters, error) {
	return domain.SessionCounters{}, nil
}

func (l packEventLog) PruneSessionLogs(context.Context, time.Time) (int, error) { return 0, nil }

func (l packEventLog) DeleteSessionLog(context.Context, string) error { return nil }

// packJournal is an in-memory ports.Journal; Read returns newest first.
type packJournal struct {
	entries []ports.JournalEntry
}

func (j *packJournal) Append(_ context.Context, entry ports.JournalEntry) error {
	j.entries = append(j.entries, entry)
	return nil
}

func (j *packJournal) Read(_ context.Context, query ports.JournalQuery) ([]ports.JournalEntry, error) {
	out := make([]ports.JournalEntry, 0)
	for i := len(j.entries) - 1; i >= 0; i-- {
		entry := j.entries[i]
		if (query.Project != "" && entry.Project != query.Project) || (query.Event != "" && entry.Event != query.Event) ||
			(!query.Since.IsZero() && entry.Time.Before(query.Since)) ||
			(!query.Until.IsZero() && entry.Time.After(query.Until)) {
			continue
		}
		out = append(out, entry)
	}
	return out, nil
}

type packFixture struct {
	*takeawayIndexFixture
	clock   *time.Time
	journal *packJournal
}

func newPackFixture(t *testing.T) *packFixture {
	t.Helper()
	base := newTakeawayIndexFixture(t, nil)
	clock := sessionIndexClock
	journal := &packJournal{}
	base.app.deps.Now = func() time.Time { return clock }
	base.app.deps.Journal = journal
	return &packFixture{takeawayIndexFixture: base, clock: &clock, journal: journal}
}

func (f *packFixture) at(at time.Time) { *f.clock = at }

func (f *packFixture) session(t *testing.T, nativeID string, change func(*domain.Session)) domain.Session {
	t.Helper()
	session := demoSession(nativeID)
	stored, _, err := f.store.CreateSession(context.Background(), session)
	if err != nil {
		t.Fatal(err)
	}
	if change == nil {
		return stored
	}
	updated, err := f.store.MutateSession(context.Background(), "demo", stored.ID, time.Time{}, func(s *domain.Session) error {
		change(s)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return updated
}

func TestPrepareReflectionBuildsThePackOfASession(t *testing.T) {
	// Arrange
	f := newPackFixture(t)
	ctx := context.Background()
	failed, ok := false, true
	session := f.session(t, "native-1", func(s *domain.Session) {
		s.Capture = domain.CaptureExcerpt
		s.Summary = "work done\nDecision: keep the parser in one package"
		s.Counters.ToolCalls = 14
		s.Status, s.EndedAt, s.EndReason = domain.SessionClosed, sessionIndexClock.Add(2*time.Hour), domain.SessionEndExit
	})
	attributed := f.app.AutoCaptureProvenance("native-1", "Claude")
	f.at(sessionIndexClock.Add(-time.Hour))
	if _, err := f.app.Note(ctx, NoteInput{ProjectID: "demo", Title: "Before the session", Body: "older note"}); err != nil {
		t.Fatal(err)
	}
	f.at(sessionIndexClock.Add(10 * time.Minute))
	if _, err := f.app.Note(ctx, NoteInput{ProjectID: "demo", Title: "Window note", Body: "human note in the window"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.Attempt(ctx, AttemptInput{ProjectID: "demo", Title: "Parallel postgres tests",
		Hypothesis: "run in parallel", Result: "flaky", Reason: "shared database", Provenance: attributed}); err != nil {
		t.Fatal(err)
	}
	other := f.app.AutoCaptureProvenance("native-2", "claude")
	if _, err := f.app.Note(ctx, NoteInput{ProjectID: "demo", Title: "Other session note", Body: "another session", Provenance: other}); err != nil {
		t.Fatal(err)
	}
	f.at(sessionIndexClock.Add(30 * time.Minute))
	if _, err := f.app.Handoff(ctx, HandoffInput{ProjectID: "demo", Provenance: attributed,
		Summary: "[checkpoint] compaction 1\nDecision lines so far:\n- Decision: run postgres tests with -p 1\n- Decision: keep the parser in one package"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.Note(ctx, NoteInput{ProjectID: "demo", Title: "Quarantined window note", Body: "unreviewed external text",
		Provenance: domain.Provenance{Origin: domain.OriginConnector}}); err != nil {
		t.Fatal(err)
	}
	f.journal.entries = append(f.journal.entries,
		ports.JournalEntry{Time: sessionIndexClock.Add(-time.Minute), Event: JournalCommit, Project: "demo", Fields: map[string]string{"head": "aaaa111"}},
		ports.JournalEntry{Time: sessionIndexClock.Add(time.Hour), Event: JournalCommit, Project: "demo",
			Fields: map[string]string{"head": "bbbb222", "branch": "main", "subject": "fix the parser"}},
		ports.JournalEntry{Time: sessionIndexClock.Add(3 * time.Hour), Event: JournalCommit, Project: "demo", Fields: map[string]string{"head": "cccc333"}},
	)
	secret := "ghp_" + strings.Repeat("a", 36)
	log := packEventLog{events: map[string][]domain.SessionEvent{session.ID: {
		{At: sessionIndexClock.Add(time.Minute), Kind: domain.SessionEventTool, Tool: "Bash", Target: "go test ./...", OK: &ok},
		{At: sessionIndexClock.Add(2 * time.Minute), Kind: domain.SessionEventTool, Tool: "Bash",
			Target: "curl -H 'Authorization: token " + secret + "'", Output: "exit 1", OK: &failed},
	}}}

	// Act
	pack, err := f.app.PrepareReflection(ctx, ReflectionPackOptions{ReflectionSessionRef: packRef("native-1", "claude"), Events: log})

	// Assert
	if err != nil {
		t.Fatalf("PrepareReflection: %v", err)
	}
	if !pack.SessionFound || pack.Session == nil || pack.Session.ID != session.ID || pack.Session.Counters.ToolCalls != 14 {
		t.Fatalf("session part = %+v", pack.Session)
	}
	gotRecords := map[string]string{}
	for _, record := range pack.Records {
		gotRecords[record.Title] = record.Match
	}
	want := map[string]string{"Window note": ReflectionMatchWindow, "Parallel postgres tests": ReflectionMatchSession}
	for title, match := range want {
		if gotRecords[title] != match {
			t.Fatalf("records = %+v, want %q matched by %s", pack.Records, title, match)
		}
	}
	_, before := gotRecords["Before the session"]
	_, quarantined := gotRecords["Quarantined window note"]
	if before || quarantined || len(pack.Records) != 3 || pack.RecordsTotal != 3 {
		t.Fatalf("records = %+v, want window note, attempt and handoff only", pack.Records)
	}
	if !pack.EventsRead || pack.FailedCallsTotal != 1 || len(pack.FailedCalls) != 1 || pack.FailedCalls[0].Output != "exit 1" {
		t.Fatalf("failed calls = %+v", pack.FailedCalls)
	}
	if strings.Contains(pack.FailedCalls[0].Target, secret) {
		t.Fatalf("failed call target was not redacted: %q", pack.FailedCalls[0].Target)
	}
	if len(pack.Commits) != 1 || pack.Commits[0].Head != "bbbb222" || pack.Commits[0].Subject != "fix the parser" {
		t.Fatalf("commits = %+v, want the one commit inside the session", pack.Commits)
	}
	wantDecisions := []string{"Decision: keep the parser in one package", "Decision: run postgres tests with -p 1"}
	if !slices.Equal(pack.DecisionLines, wantDecisions) {
		t.Fatalf("decision lines = %q, want %q", pack.DecisionLines, wantDecisions)
	}
	if pack.Rubric != ReflectionRubric || pack.RubricVersion != 1 || pack.Limits.MaxPerSession != 5 {
		t.Fatalf("rubric/limits = %q %d %+v", pack.Rubric, pack.RubricVersion, pack.Limits)
	}
	if _, err := json.Marshal(pack); err != nil {
		t.Fatalf("pack does not marshal: %v", err)
	}
}

func TestPrepareReflectionByBrainSessionIDWithoutEventLog(t *testing.T) {
	// Arrange
	f := newPackFixture(t)
	session := f.session(t, "native-1", nil)

	// Act
	pack, err := f.app.PrepareReflection(context.Background(), ReflectionPackOptions{
		ReflectionSessionRef: ReflectionSessionRef{ProjectID: "demo", SessionID: session.ID}})
	emptyLog, emptyErr := f.app.PrepareReflection(context.Background(), ReflectionPackOptions{
		ReflectionSessionRef: ReflectionSessionRef{ProjectID: "demo", SessionID: session.ID}, Events: packEventLog{}})

	// Assert
	if err != nil || !pack.SessionFound || pack.Session.ID != session.ID {
		t.Fatalf("pack = %+v, %v", pack, err)
	}
	if pack.EventsRead || len(pack.FailedCalls) != 0 || pack.FailedCalls == nil {
		t.Fatalf("without a log the failed calls are empty and unread: %+v", pack)
	}
	if emptyErr != nil || emptyLog.EventsRead {
		t.Fatalf("a missing log file reads as EventsRead %v, %v; want false", emptyLog.EventsRead, emptyErr)
	}
}

func TestPrepareReflectionWithoutASessionRecordReturnsRubricOnly(t *testing.T) {
	// Arrange
	f := newPackFixture(t)

	// Act
	pack, err := f.app.PrepareReflection(context.Background(), ReflectionPackOptions{ReflectionSessionRef: packRef("never-started", "codex")})

	// Assert
	if err != nil {
		t.Fatalf("PrepareReflection: %v", err)
	}
	if pack.SessionFound || pack.Session != nil || len(pack.Records) != 0 || pack.Rubric != ReflectionRubric || len(pack.Schema) == 0 {
		t.Fatalf("pack without a session = %+v", pack)
	}
}

func TestPrepareReflectionValidatesInputAndModes(t *testing.T) {
	f := newPackFixture(t)
	ctx := context.Background()
	for name, ref := range map[string]ReflectionSessionRef{
		"no session id":         {ProjectID: "demo", Harness: "claude"},
		"no project":            {SessionID: "native-1", Harness: "claude"},
		"auto project":          {ProjectID: "auto", SessionID: "native-1", Harness: "claude"},
		"native id, no harness": {ProjectID: "demo", SessionID: "native-1"},
	} {
		if _, err := f.app.PrepareReflection(ctx, ReflectionPackOptions{ReflectionSessionRef: ref}); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("%s: err = %v, want a validation error", name, err)
		}
	}
	cfg := config.Default()
	cfg.Mode = config.ModeServer
	server := New(cfg, Dependencies{})
	if _, err := server.PrepareReflection(ctx, ReflectionPackOptions{ReflectionSessionRef: packRef("native-1", "claude")}); !errors.Is(err, domain.ErrUnsupported) {
		t.Fatalf("server mode = %v, want ErrUnsupported", err)
	}
	f.app.cfg.Reflection.Mode = config.ReflectionModeOff
	_, offErr := f.app.PrepareReflection(ctx, ReflectionPackOptions{ReflectionSessionRef: packRef("native-1", "claude")})
	if takeawayCode(offErr) != ReflectionCodeOff || !errors.Is(offErr, domain.ErrValidation) {
		t.Fatalf("mode off = %v, want %s", offErr, ReflectionCodeOff)
	}
}

func TestPrepareReflectionResolvesTheNativeIDOnThisMachine(t *testing.T) {
	// Arrange
	f := newPackFixture(t)
	ctx := context.Background()
	session := f.session(t, "native-1", nil)
	pointers := fsstore.NewSessionLog(f.app.cfg.DataDir)
	if err := pointers.WriteSessionPointer(ctx, "claude", "native-1", ports.SessionPointer{SessionID: session.ID, ProjectID: "demo"}); err != nil {
		t.Fatal(err)
	}
	stale := fsstore.NewSessionLog(t.TempDir())
	if err := stale.WriteSessionPointer(ctx, "claude", "native-1", ports.SessionPointer{SessionID: session.ID, ProjectID: "other"}); err != nil {
		t.Fatal(err)
	}
	otherMachine := func(string) (domain.Machine, error) {
		return domain.Machine{ID: "01jdxk2m3n4p5q6r7s8t9v0w1y", Name: "other-host"}, nil
	}
	byPointer, byKey, foreignPointer, onOtherMachine := packRef("native-1", "claude"), packRef("native-1", "claude"),
		packRef("native-1", "claude"), packRef("native-1", "claude")
	byPointer.Pointers, foreignPointer.Pointers, onOtherMachine.Machine = pointers, stale, otherMachine

	// Act
	viaPointer, pointerErr := f.app.PrepareReflection(ctx, ReflectionPackOptions{ReflectionSessionRef: byPointer})
	viaKey, keyErr := f.app.PrepareReflection(ctx, ReflectionPackOptions{ReflectionSessionRef: byKey})
	viaForeign, foreignErr := f.app.PrepareReflection(ctx, ReflectionPackOptions{ReflectionSessionRef: foreignPointer})
	elsewhere, elsewhereErr := f.app.PrepareReflection(ctx, ReflectionPackOptions{ReflectionSessionRef: onOtherMachine})

	// Assert
	for name, got := range map[string]struct {
		pack ReflectionPack
		err  error
	}{"pointer": {viaPointer, pointerErr}, "key": {viaKey, keyErr}, "pointer of another project": {viaForeign, foreignErr}} {
		if got.err != nil || !got.pack.SessionFound || got.pack.Session.ID != session.ID {
			t.Fatalf("%s: pack = %+v, %v", name, got.pack.Session, got.err)
		}
	}
	if elsewhereErr != nil || elsewhere.SessionFound {
		t.Fatalf("another machine found %+v, %v; want no session", elsewhere.Session, elsewhereErr)
	}
}

func TestPrepareReflectionWindowOfAnOpenSessionEndsAtItsLastActivity(t *testing.T) {
	// Arrange: an open session last updated 30 minutes after its start, last
	// event at 40 minutes, read ten days later.
	f := newPackFixture(t)
	ctx := context.Background()
	stored := f.session(t, "native-1", nil)
	open := stored
	open.UpdatedAt = sessionIndexClock.Add(30 * time.Minute)
	f.app.deps.Sessions = fixedSessionStore{SessionStore: f.store, session: open}
	for _, note := range []struct {
		title string
		at    time.Duration
	}{{"Inside the activity", 35 * time.Minute}, {"After the last event", 50 * time.Minute}} {
		f.at(sessionIndexClock.Add(note.at))
		if _, err := f.app.Note(ctx, NoteInput{ProjectID: "demo", Title: note.title, Body: "window check"}); err != nil {
			t.Fatal(err)
		}
	}
	f.at(sessionIndexClock.Add(10 * 24 * time.Hour))
	ok := true
	log := packEventLog{events: map[string][]domain.SessionEvent{open.ID: {
		{At: sessionIndexClock.Add(40 * time.Minute), Kind: domain.SessionEventTool, Tool: "Bash", OK: &ok},
	}}}

	// Act
	pack, err := f.app.PrepareReflection(ctx, ReflectionPackOptions{ReflectionSessionRef: packRef("native-1", "claude"), Events: log})

	// Assert
	if err != nil || len(pack.Records) != 1 || pack.Records[0].Title != "Inside the activity" || !pack.EventsRead {
		t.Fatalf("records = %+v, %v; want only the note before the last event", pack.Records, err)
	}
}

func TestReflectionWindowEnd(t *testing.T) {
	start := sessionIndexClock
	cases := []struct {
		name      string
		session   domain.Session
		lastEvent time.Time
		want      time.Time
	}{
		{"closed", domain.Session{StartedAt: start, EndedAt: start.Add(time.Hour), UpdatedAt: start.Add(2 * time.Hour)}, start.Add(3 * time.Hour), start.Add(time.Hour)},
		{"open, update is last", domain.Session{StartedAt: start, UpdatedAt: start.Add(2 * time.Hour)}, start.Add(time.Hour), start.Add(2 * time.Hour)},
		{"open, event is last", domain.Session{StartedAt: start, UpdatedAt: start.Add(time.Hour)}, start.Add(2 * time.Hour), start.Add(2 * time.Hour)},
		{"open, neither", domain.Session{StartedAt: start}, time.Time{}, start.Add(reflectionOpenWindow)},
	}
	for _, tc := range cases {
		if got := reflectionWindowEnd(tc.session, tc.lastEvent); !got.Equal(tc.want) {
			t.Fatalf("%s: end = %s, want %s", tc.name, got, tc.want)
		}
	}
}

func TestPrepareReflectionRedactsBeforeItCaps(t *testing.T) {
	// Arrange: the secret straddles every cap, so capping first would leave a
	// fragment the redaction no longer recognises.
	f := newPackFixture(t)
	ctx := context.Background()
	session := f.session(t, "native-1", func(s *domain.Session) {
		s.Status, s.EndedAt, s.EndReason = domain.SessionClosed, sessionIndexClock.Add(time.Hour), domain.SessionEndExit
	})
	secret := "ghp_" + strings.Repeat("c", 36)
	around := func(runes int) string { return strings.Repeat("x", runes-10) + " " + secret + " tail" }
	f.journal.entries = append(f.journal.entries, ports.JournalEntry{
		Time: sessionIndexClock.Add(time.Minute), Event: JournalCommit, Project: "demo",
		Fields: map[string]string{"head": "dddd444", "branch": around(reflectionNameRunes), "subject": around(promptLineRunes)},
	})
	failed := false
	log := packEventLog{events: map[string][]domain.SessionEvent{session.ID: {{
		At: sessionIndexClock.Add(2 * time.Minute), Kind: domain.SessionEventTool, OK: &failed,
		Tool: around(reflectionNameRunes), Target: around(reflectionTargetRunes), Output: around(reflectionOutputRunes),
	}}}}

	// Act
	pack, err := f.app.PrepareReflection(ctx, ReflectionPackOptions{ReflectionSessionRef: packRef("native-1", "claude"), Events: log})

	// Assert
	if err != nil || len(pack.Commits) != 1 || len(pack.FailedCalls) != 1 {
		t.Fatalf("pack = %+v, %v", pack, err)
	}
	commit, call := pack.Commits[0], pack.FailedCalls[0]
	for name, field := range map[string]struct {
		text  string
		limit int
	}{
		"branch": {commit.Branch, reflectionNameRunes}, "subject": {commit.Subject, promptLineRunes},
		"tool": {call.Tool, reflectionNameRunes}, "target": {call.Target, reflectionTargetRunes}, "output": {call.Output, reflectionOutputRunes},
	} {
		if strings.Contains(field.text, "ghp_") {
			t.Fatalf("%s leaks a secret fragment: %q", name, field.text)
		}
		if n := len([]rune(field.text)); n > field.limit+1 {
			t.Fatalf("%s has %d runes, want at most %d and the ellipsis", name, n, field.limit)
		}
	}
}

func TestDecisionLinesOfReadsPrefixedLinesAndCheckpointLists(t *testing.T) {
	text := "intro\n* decision: lower case counts\nDecision lines so far:\n- use the index\n- Decision: drop the cache\nafter the list\n- not a decision"

	got := decisionLinesOf(text)

	want := []string{"decision: lower case counts", "use the index", "Decision: drop the cache"}
	if !slices.Equal(got, want) {
		t.Fatalf("decision lines = %q, want %q", got, want)
	}
}

// TestTakeawayDraftSchemaMatchesTheDomain keeps the schema in the pack equal
// to the domain: every closed set lists exactly the valid values and the
// bounds equal the domain constants.
func TestTakeawayDraftSchemaMatchesTheDomain(t *testing.T) {
	// Arrange
	var schema struct {
		Required   []string `json:"required"`
		Properties map[string]struct {
			Enum      []string `json:"enum"`
			MinLength int      `json:"minLength"`
			MaxLength int      `json:"maxLength"`
			MinItems  int      `json:"minItems"`
			MaxItems  int      `json:"maxItems"`
			Items     struct {
				Properties map[string]struct {
					Enum []string `json:"enum"`
				} `json:"properties"`
			} `json:"items"`
		} `json:"properties"`
	}

	// Act
	err := json.Unmarshal([]byte(TakeawayDraftSchema), &schema)

	// Assert
	if err != nil {
		t.Fatalf("schema is not JSON: %v", err)
	}
	sets := map[string]struct {
		got   []string
		want  []string
		valid func(string) bool
	}{
		"polarity": {schema.Properties["polarity"].Enum, enumStrings(domain.TakeawayPolarities()),
			func(v string) bool { return domain.TakeawayPolarity(v).Valid() }},
		"category": {schema.Properties["category"].Enum, enumStrings(domain.TakeawayCategories()),
			func(v string) bool { return domain.TakeawayCategory(v).Valid() }},
		"scope": {schema.Properties["scope"].Enum, enumStrings(domain.TakeawayScopes()),
			func(v string) bool { return domain.TakeawayScope(v).Valid() }},
		"evidence kind": {schema.Properties["evidence"].Items.Properties["kind"].Enum, enumStrings(domain.TakeawayEvidenceKinds()),
			func(v string) bool { return domain.TakeawayEvidenceKind(v).Valid() }},
	}
	for name, set := range sets {
		for _, value := range set.got {
			if !set.valid(value) {
				t.Fatalf("%s: schema value %q is not valid in the domain", name, value)
			}
		}
		if !slices.Equal(sortedIDs(slices.Clone(set.got)...), sortedIDs(slices.Clone(set.want)...)) {
			t.Fatalf("%s: schema %v, domain %v", name, set.got, set.want)
		}
	}
	for _, field := range []string{"trigger", "recommendation"} {
		if p := schema.Properties[field]; p.MinLength != domain.MinTakeawayTextRunes || p.MaxLength != domain.MaxTakeawayTextRunes {
			t.Fatalf("%s bounds = %d..%d", field, p.MinLength, p.MaxLength)
		}
	}
	if schema.Properties["body"].MaxLength != domain.MaxTakeawayBodyRunes ||
		schema.Properties["evidence"].MinItems != 1 || schema.Properties["evidence"].MaxItems != domain.MaxTakeawayEvidence {
		t.Fatalf("body/evidence bounds = %+v / %+v", schema.Properties["body"], schema.Properties["evidence"])
	}
	if !slices.Contains(schema.Required, "evidence") || !slices.Contains(schema.Required, "polarity") {
		t.Fatalf("required = %v", schema.Required)
	}
}

// enumStrings converts a domain enumerator to the strings of a JSON enum.
func enumStrings[T ~string](values []T) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		out = append(out, string(value))
	}
	return out
}

func TestReflectionDueReasons(t *testing.T) {
	ctx := context.Background()
	intPtr := func(v int) *int { return &v }
	cases := []struct {
		name    string
		mode    config.ReflectionMode
		session func(*domain.Session)
		native  string
		want    ReflectionDueReason
	}{
		{"agent mode, enough calls", config.ReflectionModeAgent, func(s *domain.Session) { s.Counters.ToolCalls = 10 }, "native-1", ReflectionDueNow},
		{"both mode, enough calls", config.ReflectionModeBoth, func(s *domain.Session) { s.Counters.ToolCalls = 11 }, "native-1", ReflectionDueNow},
		{"default mode is agent", "", func(s *domain.Session) { s.Counters.ToolCalls = 10 }, "native-1", ReflectionDueNow},
		{"mode off", config.ReflectionModeOff, func(s *domain.Session) { s.Counters.ToolCalls = 50 }, "native-1", ReflectionNotDueModeOff},
		{"mode worker", config.ReflectionModeWorker, func(s *domain.Session) { s.Counters.ToolCalls = 50 }, "native-1", ReflectionNotDueModeOff},
		{"no session", config.ReflectionModeAgent, nil, "unknown-native", ReflectionNotDueNoSession},
		{"has outcome", config.ReflectionModeAgent, func(s *domain.Session) {
			s.Counters.ToolCalls, s.Outcome = 50, string(domain.SessionOutcomeSuccess)
		}, "native-1", ReflectionNotDueHasOutcome},
		{"below threshold", config.ReflectionModeAgent, func(s *domain.Session) { s.Counters.ToolCalls = 9 }, "native-1", ReflectionNotDueBelowThreshold},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := newPackFixture(t)
			f.app.cfg.Reflection = config.ReflectionConfig{Mode: tc.mode, MinToolCalls: intPtr(10)}
			if tc.session != nil {
				f.session(t, "native-1", tc.session)
			}

			// Act
			result, err := f.app.ReflectionDue(ctx, packRef(tc.native, "claude"))

			// Assert
			if err != nil {
				t.Fatalf("ReflectionDue: %v", err)
			}
			if result.Reason != tc.want || result.Due != (tc.want == ReflectionDueNow) || result.MinToolCalls != 10 {
				t.Fatalf("result = %+v, want %s", result, tc.want)
			}
		})
	}
}

func TestReflectionDueModeOffNeedsNoSessionStore(t *testing.T) {
	cfg := config.Default()
	cfg.Mode = config.ModeServer
	cfg.Reflection.Mode = config.ReflectionModeOff
	result, err := New(cfg, Dependencies{}).ReflectionDue(context.Background(), packRef("native-1", "claude"))
	if err != nil || result.Due || result.Reason != ReflectionNotDueModeOff {
		t.Fatalf("mode off in server mode = %+v, %v", result, err)
	}
}
